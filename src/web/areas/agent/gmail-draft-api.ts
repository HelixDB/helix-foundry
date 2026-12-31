import type { QueryClient } from "@tanstack/react-query";
import { useQueryClient } from "@tanstack/react-query";
import { useCallback, useMemo, useSyncExternalStore } from "react";
import type {
  CloseFoundryGmailDraftRequest,
  FoundryGmailDraftEdit,
  FoundryGmailDraftResponse,
  SendFoundryGmailDraftRequest,
} from "../../../shared/wfe";
import { api, ApiError } from "../../api";
import { trackEvent } from "../../analytics";
import {
  emailIn,
  heldBy,
  readMailDraft,
  sendFailure,
  SETTLES_MS,
  type Email,
  type Kept,
  type MailDraft,
} from "./gmail-drafts";
import {
  forgetEdits,
  keptEdit,
  keptIn,
  keptOf,
  steeredIn,
  subscribeEdits,
  type Steer,
} from "./gmail-draft-edits";

// An email Founder drafted: its WFE calls and what this page last read of it,
// in memory only. A Send is never repeated: whatever became of it is read.

const enc = encodeURIComponent,
  at = (ws: string, id: string) =>
    `/v1/workspaces/${enc(ws)}/foundry/agent/gmail-drafts/${enc(id)}`;

/** What reading a draft gave: it, or that it is gone, with its chat or its 30 days. */
export type MailDraftRead = MailDraft | "gone";

const under = (ws: string, threadId: string) => [
  ws,
  "agent",
  "gmail-draft",
  threadId,
];
const keyOf = (ws: string, threadId: string, id: string) => [
  ...under(ws, threadId),
  id,
];

/**
 * `next` with who is in its thread as `prev` had it once it is no longer
 * said (a draft being sent, or sent), so its card keeps its title.
 */
const named = (prev: MailDraftRead | undefined, next: MailDraft): MailDraft =>
  prev && prev !== "gone" && next.state.kind !== "open" && !next.people.size
    ? { ...next, people: prev.people, lines: prev.lines }
    : next;

function taken(
  qc: QueryClient,
  ws: string,
  threadId: string,
  r: FoundryGmailDraftResponse,
): MailDraft {
  const next = readMailDraft(r.draft);
  if (!next)
    throw new Error("This email couldn’t be shown. Reload to update Foundry.");
  return named(qc.getQueryData(keyOf(ws, threadId, next.id)), next);
}

/** One draft, read often while a Send of it isn't settled. */
export const mailDraftQuery = (
  qc: QueryClient,
  ws: string,
  threadId: string,
  id: string,
) => ({
  queryKey: keyOf(ws, threadId, id),
  queryFn: async (): Promise<MailDraftRead> => {
    try {
      return taken(
        qc,
        ws,
        threadId,
        await api<FoundryGmailDraftResponse>(at(ws, id)),
      );
    } catch (e) {
      if (e instanceof ApiError && e.status === 404) return "gone";
      throw e;
    }
  },
  staleTime: 0,
  refetchInterval: (q: { state: { data?: MailDraftRead } }) => {
    const d = q.state.data;
    return d && d !== "gone" && d.state.kind === "sending"
      ? Date.now() - d.updatedAt > SETTLES_MS
        ? 15_000
        : 2_000
      : (false as const);
  },
});

/**
 * Sends a draft, or answers what Google asks about it, and shows what became
 * of it. A failure is thrown as it came, once reported.
 */
export async function sendMailDraft(
  qc: QueryClient,
  ws: string,
  d: MailDraft,
  body: SendFoundryGmailDraftRequest,
): Promise<MailDraft> {
  try {
    const next = taken(
      qc,
      ws,
      d.threadId,
      await api<FoundryGmailDraftResponse>(`${at(ws, d.id)}:send`, body),
    );
    qc.setQueryData(keyOf(ws, d.threadId, d.id), next);
    if (next.state.kind === "sent")
      trackEvent("gmail_draft_sent", { kind: d.reply ? "reply" : "new" });
    else if (next.state.kind === "open" && next.state.refusal)
      trackEvent("gmail_draft_not_sent", { reason: next.state.refusal });
    return next;
  } catch (e) {
    trackEvent("gmail_draft_not_sent", { reason: sendFailure(e) });
    throw e;
  }
}

/**
 * Shows a Send whose answer never came, of `email`, as one no one knows the
 * end of: it is read until the WFE says, and nothing offers to send it again.
 */
export function sendingMail(
  qc: QueryClient,
  ws: string,
  d: MailDraft,
  email: Email,
) {
  const next: MailDraft = {
    ...d,
    email,
    state: { kind: "sending" },
    updatedAt: Date.now(),
  };
  qc.setQueryData(keyOf(ws, d.threadId, d.id), next);
}

/** Finishes with a draft, unsent, as its card holds it. */
export async function closeMailDraft(
  qc: QueryClient,
  ws: string,
  d: MailDraft,
  email: Email,
): Promise<MailDraft> {
  const next = taken(
    qc,
    ws,
    d.threadId,
    await api<FoundryGmailDraftResponse>(`${at(ws, d.id)}:close`, {
      revision: d.revision,
      email,
    } satisfies CloseFoundryGmailDraftRequest),
  );
  qc.setQueryData(keyOf(ws, d.threadId, d.id), next);
  if (next.state.kind === "done") trackEvent("gmail_draft_closed");
  return next;
}

/**
 * The turns of a chat whose email Google asks about now: Founder's words of
 * them wait, as concealedTurns says.
 */
export function useAskingMailTurns(
  ws: string,
  threadId: string | undefined,
): ReadonlySet<string> {
  const qc = useQueryClient(),
    subscribe = useCallback(
      (fn: () => void) => qc.getQueryCache().subscribe(fn),
      [qc],
    );
  // Joined, so it changes only when they do.
  const ids = useSyncExternalStore(
    subscribe,
    () =>
      threadId
        ? openMail(qc, ws, threadId)
            .flatMap((d) => (d.state.kind === "asking" ? [d.turnId] : []))
            .join(" ")
        : "",
    () => "",
  );
  return useMemo(() => new Set(ids ? ids.split(" ") : []), [ids]);
}

/** The chat's drafts this page has read that may still change. */
const openMail = (qc: QueryClient, ws: string, threadId: string) =>
  qc
    .getQueriesData<MailDraftRead>({ queryKey: under(ws, threadId) })
    .flatMap(([, d]) =>
      d &&
      d !== "gone" &&
      (d.state.kind === "open" || d.state.kind === "asking")
        ? [d]
        : [],
    );

/**
 * The emails a message of the chat brings: each open one as its card holds
 * it, so Founder goes on from what its person sees, one Google asks about
 * too. An edited one whose card this page hasn't drawn is read first. At most
 * three, as the WFE takes: a chat has no more open.
 */
export async function mailBrought(
  qc: QueryClient,
  ws: string,
  threadId: string,
  userId: string,
  about: Steer | undefined,
): Promise<FoundryGmailDraftEdit[]> {
  await Promise.all(
    keptIn(userId, threadId)
      .filter(([id]) => !qc.getQueryData(keyOf(ws, threadId, id)))
      .map(([id]) => qc.fetchQuery(mailDraftQuery(qc, ws, threadId, id))),
  );
  const kept = new Map(keptIn(userId, threadId));
  return openMail(qc, ws, threadId)
    .slice(0, 3)
    .map((d) => ({
      id: d.id,
      revision: d.revision,
      email: emailIn(d, heldBy(d, kept.get(d.id)).fields),
      ...(about?.draftId === d.id ? { steer: true } : {}),
    }));
}

/**
 * Drops the person's edits of drafts that are gone, once a sign-in may have
 * replaced another account's, whose chats and drafts went with it.
 */
export async function forgetGoneMail(
  qc: QueryClient,
  ws: string,
  userId: string,
) {
  await Promise.all(
    keptOf(userId, ws).map(async ({ id, threadId }) => {
      const read = await qc
        .fetchQuery({ ...mailDraftQuery(qc, ws, threadId, id), retry: 2 })
        .catch(() => undefined);
      if (read === "gone") forgetEdits({ ids: [id] });
    }),
  );
}

/**
 * Shows the emails a message brought as they went, which the WFE keeps now,
 * until each is read again: another email than Google asks about is open.
 */
export function mailTaken(
  qc: QueryClient,
  ws: string,
  threadId: string,
  brought: readonly FoundryGmailDraftEdit[],
) {
  for (const b of brought)
    qc.setQueryData<MailDraftRead>(keyOf(ws, threadId, b.id), (d) =>
      d && d !== "gone"
        ? {
            ...d,
            before: undefined,
            email: b.email,
            ...(d.state.kind === "asking" &&
            JSON.stringify(d.email) !== JSON.stringify(b.email)
              ? { state: { kind: "open" as const } }
              : {}),
          }
        : d,
    );
}

/** Reads a chat's drafts again. */
export const rereadMail = (qc: QueryClient, ws: string, threadId: string) =>
  qc.invalidateQueries({ queryKey: under(ws, threadId) });

/** The person's unsent edit of a draft, as it changes. */
export const useKeptEdit = (userId: string, id: string): Kept | undefined =>
  useSyncExternalStore(
    subscribeEdits,
    () => keptEdit(userId, id),
    () => undefined,
  );

/** What the chat's composer is steering, if anything, as it changes. */
export const useSteer = (threadId: string): Steer | undefined =>
  useSyncExternalStore(
    subscribeEdits,
    () => steeredIn(threadId),
    () => undefined,
  );
