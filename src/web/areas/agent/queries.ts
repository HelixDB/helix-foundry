import type { QueryClient } from "@tanstack/react-query";
import type {
  AgentActionResponse,
  AgentRuntime,
  AgentThreadGroupResponse,
  AgentThreadSettings,
  AgentThreadUpdateResponse,
  CreateAgentThreadGroupRequest,
  UpdateAgentThreadGroupRequest,
  FoundryAgentHostPairingResponse,
  FoundryAgentHostResponse,
  FoundryAgentRuntimeResponse,
  UpdateFoundryAgentRuntimeRequest,
  AgentThreadResponse,
  AgentTurnResponse,
  EditAgentTurnRequest,
  FoundryAgentAction,
  ListAgentThreadsResponse,
  ListAgentTurnEventsResponse,
  SendAgentMessageRequest,
} from "../../../shared/wfe";
import { ApiError, api, refusalOf } from "../../api";
import { validZone } from "../automations/model";
import {
  founderAsked,
  jobSeen,
  jobStarted,
  trackEvent,
  type AgentOperationName,
  type AgentSection,
} from "../../analytics";
import { deleteDashboard } from "../dashboards/queries";
import { readHeld, readMore } from "../../more-pages";
import {
  agentRefusal,
  isAgentOperation,
  isLiveTurn,
  parseAgentEvent,
  reduceTurnEvents,
  type TurnStream,
} from "./model";
import { forgetEdits } from "./gmail-draft-edits";
import {
  applyThreadChange,
  type ThreadChange,
} from "../ontology/thread-organize";

// Founder's WFE calls (src/shared/wfe.ts "Agent"), and the analytics
// each reports: never the text, a name or a payload.

const enc = encodeURIComponent;
const at = (ws: string) => `/v1/workspaces/${enc(ws)}/foundry/agent`;

/** A live turn's events, as Ask's are polled. */
export const EVENTS_POLL_MS = 500;
/**
 * The thread, while a turn of it is live, an action of it runs or a message
 * of it waits held (the WFE queues the oldest once the thread is free).
 */
export const THREAD_POLL_MS = 1500;

const operationOf = (a: FoundryAgentAction): AgentOperationName =>
  isAgentOperation(a.operation || "")
    ? (a.operation as AgentOperationName)
    : "other";

/** Whether the thread changes on its own: a live turn, or an action running. */
export const threadBusy = (t?: AgentThreadResponse) =>
  !!t &&
  ((t.turns || []).some(isLiveTurn) ||
    (t.actions || []).some((a) => a.status === "executing"));

/** The runtime and its helpers, while a helper is awaited or offline. */
export const RUNTIME_POLL_MS = 3000;

const threadsPage = (ws: string) => (pageToken: string) =>
  api<ListAgentThreadsResponse>(
    `${at(ws)}/threads` + (pageToken ? `?pageToken=${enc(pageToken)}` : ""),
  );

export const agentQueries = {
  // Where the workspace's new threads run, and the install's helpers: a
  // local install's owner's only (hosted refuses it); "off" where the WFE
  // has Founder off, as data so it holds through a refetch (as threads).
  runtime: (ws: string) => ({
    queryKey: [ws, "agent", "runtime"],
    queryFn: () =>
      api<FoundryAgentRuntimeResponse>(`${at(ws)}/runtime`)
        .then((r) => r.runtime ?? {})
        .catch((e: unknown) =>
          agentRefusal(e) === "FOUNDRY_AGENT_DISABLED"
            ? ("off" as const)
            : Promise.reject(e),
        ),
  }),
  // The caller's threads, newest first: the newest 50 and the pages
  // moreThreads read after them, read again whole each time, or "off" where
  // the WFE has Founder off. The refusal is data, not an error, so it holds
  // while the threads are read again (a refetch of a query with no data
  // clears its error): the pages that show the Analyst's in Founder's place
  // neither flicker nor remount, dropping what is typed, on each refetch.
  threads: (ws: string) => ({
    queryKey: [ws, "agent", "threads"],
    queryFn: ({ client }: { client: QueryClient }) => {
      const held = client.getQueryData<ThreadsData>([ws, "agent", "threads"]);
      return readHeld(
        threadsPage(ws),
        "threads",
        held === "off" ? undefined : held,
      ).catch((e: unknown) =>
        agentRefusal(e) === "FOUNDRY_AGENT_DISABLED"
          ? ("off" as const)
          : Promise.reject(e),
      );
    },
  }),
  // One thread, its turns and actions, polled while it changes on its own.
  thread: (ws: string, id: string) => ({
    queryKey: [ws, "agent", "thread", id],
    queryFn: async () => {
      const r = await api<AgentThreadResponse>(`${at(ws)}/threads/${enc(id)}`);
      jobSeen("agent_turn", r.turns || []);
      return r;
    },
    refetchInterval: (q: { state: { data?: AgentThreadResponse } }) =>
      threadBusy(q.state.data) ||
      (q.state.data?.turns || []).some((t) => t.status === "held")
        ? THREAD_POLL_MS
        : false,
  }),
};

/**
 * A turn's events after `prev`, folded in. A card that shows while the turn
 * runs reports its preparing, and an action that ran at once (`auto`) how
 * it ended; a turn read once it ended reports nothing. Each Analyst question
 * the turn asked (helix_foundry_ask) is a question this browser follows when
 * it started the turn (founderAsked).
 */
export async function turnEvents(
  ws: string,
  turnId: string,
  prev: TurnStream,
): Promise<TurnStream> {
  const page = await api<ListAgentTurnEventsResponse>(
    `${at(ws)}/turns/${enc(turnId)}/events?afterSeq=${prev.lastSeq}`,
  );
  const live = prev.lastSeq > 0 || isLiveTurn(page);
  for (const e of page.events || []) {
    const ev = e.seq > prev.lastSeq ? parseAgentEvent(e.eventJson) : undefined;
    if (
      ev?.type === "tool_result" &&
      ev.name === "helix_foundry_ask" &&
      ev.question
    )
      founderAsked(turnId, ev.question.id);
    if (live && ev?.type === "action_card" && !ev.auto)
      trackEvent("agent_action_prepared", {
        operation: isAgentOperation(ev.operation) ? ev.operation : "other",
        target_named_by_user: ev.target_named_by_user,
      });
    if (
      live &&
      ev?.type === "action_result" &&
      ev.auto &&
      (ev.status === "succeeded" ||
        ev.status === "failed" ||
        ev.status === "unknown")
    )
      trackEvent("agent_action_auto_ran", {
        operation: isAgentOperation(ev.operation) ? ev.operation : "other",
        outcome: ev.status,
      });
  }
  return reduceTurnEvents(prev, page);
}

/**
 * Sends a message: a new thread's first without `threadId`. The same client
 * token is the same turn. Every turn carries the browser's time zone, when
 * it names one, for the Assistant's schedules.
 */
export async function sendAgentMessage(
  ws: string,
  body: SendAgentMessageRequest,
  section: AgentSection,
) {
  const zone = Intl.DateTimeFormat().resolvedOptions().timeZone;
  const sent: SendAgentMessageRequest = validZone(zone)
    ? { ...body, pageContext: { ...body.pageContext, timeZone: zone } }
    : body;
  const r = await api<AgentTurnResponse>(`${at(ws)}/turns`, sent).catch(
    (e: unknown) => {
      trackEvent("agent_turn_refused", { reason: refusalOf(e) });
      throw e;
    },
  );
  // Sent while the thread was busy, it waits in the thread's queue: its
  // turn starts once Founder takes it (jobSeen), if it isn't removed first.
  const held = r.turn.status === "held";
  jobStarted(
    {
      job: "agent_turn",
      section,
      runtime: r.thread.runtime ?? "api",
      ...(held ? { held: true as const } : {}),
    },
    r.turn.id,
    !held,
  );
  if (held) trackEvent("agent_message_queued", { section });
  return r;
}

/** Stops a queued or running turn, or removes a held one. */
export const cancelAgentTurn = (ws: string, turnId: string) =>
  api<AgentTurnResponse>(`${at(ws)}/turns/${enc(turnId)}:cancel`, {});

/**
 * A queued message's new text, while its turn is still held (else
 * FOUNDRY_AGENT_TURN_NOT_HELD: it already started).
 */
export async function editQueuedMessage(
  ws: string,
  turnId: string,
  text: string,
) {
  const body: EditAgentTurnRequest = { text };
  const r = await api<AgentTurnResponse>(
    `${at(ws)}/turns/${enc(turnId)}:edit`,
    body,
  ).catch((e: unknown) => {
    trackEvent("agent_queued_message_edited", {
      outcome:
        agentRefusal(e) === "FOUNDRY_AGENT_TURN_NOT_HELD" ? "started" : "error",
    });
    throw e;
  });
  trackEvent("agent_queued_message_edited", { outcome: "saved" });
  return r;
}

/** gRPC's FAILED_PRECONDITION: a :cancel of a turn that already ended. */
const FAILED_PRECONDITION = 9;

/**
 * Takes a queued message out of the queue (:cancel of its held turn). A
 * turn that already ended is refused (FAILED_PRECONDITION), and one the WFE
 * queued meanwhile stops: either way it is no longer waiting.
 */
export async function removeQueuedMessage(ws: string, turnId: string) {
  const r = await cancelAgentTurn(ws, turnId).catch((e: unknown) => {
    trackEvent("agent_queued_message_removed", {
      outcome:
        e instanceof ApiError && e.code === FAILED_PRECONDITION
          ? "started"
          : "error",
    });
    throw e;
  });
  trackEvent("agent_queued_message_removed", { outcome: "removed" });
  return r;
}

/** Reads the caller's next 50 older threads into the list. */
export const moreThreads = (qc: QueryClient, ws: string) =>
  readMore(qc, agentQueries.threads(ws).queryKey, threadsPage(ws), "threads");

/**
 * Deletes one of the caller's threads; a live turn of it stops, and what they
 * changed on an email it drafted goes with it.
 */
export async function deleteAgentThread(ws: string, id: string) {
  await api(`${at(ws)}/threads/${enc(id)}`, undefined, "DELETE");
  forgetEdits({ threadId: id });
}

/** The WFE call that makes a change to how the caller keeps their threads. */
const threadCall = (ws: string, c: ThreadChange) => {
  switch (c.kind) {
    case "thread":
      return api<AgentThreadUpdateResponse>(
        `${at(ws)}/threads/${enc(c.id)}`,
        c.patch,
        "PATCH",
      );
    case "renameGroup":
      return api<AgentThreadGroupResponse>(
        `${at(ws)}/thread-groups/${enc(c.id)}`,
        { name: c.name } satisfies UpdateAgentThreadGroupRequest,
        "PATCH",
      );
    case "deleteGroup":
      return api(`${at(ws)}/thread-groups/${enc(c.id)}`, undefined, "DELETE");
    case "autoSettle":
      return api<AgentThreadSettings>(
        `${at(ws)}/thread-settings`,
        { autoSettle: c.autoSettle } satisfies AgentThreadSettings,
        "PUT",
      );
  }
};

/**
 * Makes a change to how the caller keeps their threads (a pin, a group, a
 * settle mark, a group renamed or deleted, the auto-settle setting): shown
 * in the cached list at once, put back as it was when the WFE refuses it
 * (the refusal is thrown), and read again either way.
 */
export async function changeThreads(
  qc: QueryClient,
  ws: string,
  c: ThreadChange,
) {
  const { queryKey } = agentQueries.threads(ws);
  await qc.cancelQueries({ queryKey });
  const before = qc.getQueryData<ThreadsData>(queryKey);
  qc.setQueryData<ThreadsData>(queryKey, (d) =>
    d && d !== "off" ? applyThreadChange(d, c, new Date().toISOString()) : d,
  );
  try {
    await threadCall(ws, c);
  } catch (e) {
    qc.setQueryData(queryKey, before);
    throw e;
  } finally {
    void qc.invalidateQueries({ queryKey });
  }
}
type ThreadsData = ListAgentThreadsResponse | "off";

/**
 * Makes one of the caller's groups of threads (its own client token, so the
 * WFE makes it once) and adds it last to the cached list once made.
 */
export async function createThreadGroup(
  qc: QueryClient,
  ws: string,
  name: string,
) {
  const { group } = await api<AgentThreadGroupResponse>(
    `${at(ws)}/thread-groups`,
    {
      name,
      clientToken: crypto.randomUUID(),
    } satisfies CreateAgentThreadGroupRequest,
  );
  qc.setQueryData<ThreadsData>(agentQueries.threads(ws).queryKey, (d) =>
    d && d !== "off"
      ? {
          ...d,
          groups: [...(d.groups || []).filter((g) => g.id !== group.id), group],
        }
      : d,
  );
  return group;
}

/**
 * Runs the action as shown: its payload's hash. The agent goes on from it in
 * `continuation`, a turn this browser follows as its own, so the questions
 * it asks count (founderAsked).
 */
export async function executeAgentAction(ws: string, a: FoundryAgentAction) {
  const r = await api<AgentActionResponse>(
    `${at(ws)}/actions/${enc(a.id)}:execute`,
    { payloadHash: a.payloadHash || "" },
  ).catch((e: unknown) => {
    trackEvent("agent_action_refused", { reason: refusalOf(e) });
    throw e;
  });
  const status = r.action.status;
  if (status === "succeeded" || status === "failed" || status === "unknown")
    trackEvent("agent_action_executed", {
      operation: operationOf(a),
      outcome: status,
      target_named_by_user: !!a.targetNamedByUser,
    });
  jobStarted({ job: "agent_turn", continued: true }, r.continuation?.id, false);
  return r;
}

/** Sets where the workspace's new threads run: a helper need not be online. */
/**
 * Sets where the workspace's new threads run: codex with confirmCodex the
 * first time (the owner confirmed what it runs with).
 */
export async function setAgentRuntime(
  ws: string,
  runtime: AgentRuntime,
  confirmCodex = false,
) {
  const body: UpdateFoundryAgentRuntimeRequest = {
    runtime,
    ...(confirmCodex && { confirmCodex }),
  };
  const r = await api<FoundryAgentRuntimeResponse>(
    `${at(ws)}/runtime`,
    body,
    "PATCH",
  );
  trackEvent("agent_runtime_set", { runtime });
  return r.runtime ?? {};
}

/** A one-time code, ten minutes, and the command that pairs a helper with it. */
export async function pairAgentHelper(ws: string) {
  const r = await api<FoundryAgentHostPairingResponse>(
    `${at(ws)}/host-pairings`,
    {},
  );
  trackEvent("agent_helper_pairing_made");
  return r;
}

/** Unpairs a helper: its token and its turns' stop working at once. */
export async function revokeAgentHelper(ws: string, id: string) {
  const r = await api<FoundryAgentHostResponse>(
    `${at(ws)}/hosts/${enc(id)}:revoke`,
    {},
  );
  trackEvent("agent_helper_revoked");
  return r;
}

/**
 * Undoes a dashboard Founder made at once (its card's Undo): deletes it, as
 * its page's Delete does.
 */
export async function undoAgentDashboard(ws: string, id: string) {
  await deleteDashboard(ws, id);
  trackEvent("agent_action_undone", { operation: "create_dashboard" });
}

/** Prepares an expired action again, as the person is now, with no model call. */
export const refreshAgentAction = (ws: string, id: string) =>
  api<AgentActionResponse>(`${at(ws)}/actions/${enc(id)}:refresh`, {});

/** The person's no: nothing runs and no turn starts. */
export async function dismissAgentAction(ws: string, a: FoundryAgentAction) {
  const r = await api<AgentActionResponse>(
    `${at(ws)}/actions/${enc(a.id)}:dismiss`,
    {},
  );
  trackEvent("agent_action_dismissed", {
    operation: operationOf(a),
    target_named_by_user: !!a.targetNamedByUser,
  });
  return r;
}
