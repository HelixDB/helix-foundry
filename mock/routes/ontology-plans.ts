import type {
  AdviseOntologyPlanRequest,
  DraftPlan,
  FoundryOntologyLivePlan,
  HoldReason,
  OntologyPlan,
  OntologyPlanReason,
  OntologyPlanResponse,
  PlanAdvice,
  PlanEstimate,
  PlanSourceRef,
  PlanStep,
  PlanStepMode,
  ProposeOntologyPlanRequest,
  RunOntologyPlanRequest,
  UpdateOntologyPlanRequest,
  VerifyOntologySubgraphRequest,
} from "../../src/shared/wfe";
import {
  expandPlan,
  validatePlanDraft,
  type PlanBase,
} from "../../src/web/areas/ontology/plan-model";
import { fail, id, now, ok, type MockReply, type MockRoute } from "../http";
import { config, db, isReply, membership, onReset } from "../state";
import { aiRefusal, foundryPrecondition } from "./ai";
import { isScope, ontologyOf } from "./ontologies";
import {
  cancelPlanSteps,
  generationLive,
  makeCurrentAndLoad,
  newestVersionOf,
  planStepsOf,
  queuePlanStep,
  queueProposal,
  queueSplitProposal,
  splitProposalRefusal,
  splitSubgraphsOn,
  verifySubgraph,
  versionPlanBase,
} from "./ontology";
import { manages } from "./workspaces";

// Subgraph plans' routes (contract 4.49.0; wfe.ts "Ontology: subgraphs"),
// in the WFE's order of checks: the ontology (NOT_FOUND), the deployment's
// flag (`subgraphSplit: false`: FAILED_PRECONDITION with reason
// FOUNDRY_SUBGRAPH_SPLIT_OFF on every route), then an owner or admin for
// every write. A grantee never reaches them (./access.ts has no rule for
// them, as the WFE's access rules deny them).
//
// The mock stores plans (state.ontologyPlans): the agent's proposal for an
// ontology with no version (plans:propose queues a planning generation in
// ./ontology.ts, which stores its plan, proposed, when it succeeds:
// storeProposedPlan), and a person's plan over a split newest version
// (Add or Redraft, POST .../plans), checked as the backend checks it
// (expanded, then validated: the first problem is INVALID_ARGUMENT in its
// words) and estimated at the default rates (the mock measures none). A
// new plan replaces a proposed one; a running or holding one refuses it
// (FOUNDRY_SUBGRAPH_PLAN_LIVE). A proposed plan expires after 7 days. The
// advice suggests one draft, or with `{"planAdvice": "plan"}` planning,
// for every goal.
//
// A proposed plan is edited (PATCH, checked as a new one is, at its
// revision: FOUNDRY_SUBGRAPH_PLAN_STALE otherwise) and run (:run, at its
// revision): confirm, continue, pause and cancel, refused as the backend
// refuses them. A running plan moves on whenever it is read, as the
// backend's sweep moves it (nextOf, the backend's ontologyplan.Next): each
// entry's step is a generation of its own sources (./ontology.ts
// queuePlanStep) whose version (./plan-steps.ts) is the next one's base;
// it holds for review after its first entry (reviewAfterFirst), for a
// failed or cancelled step, a pause, the ceiling, and a driver who no
// longer manages the workspace (driver_gone; any owner or admin's Continue
// takes it over). A step spends its units at the default rate, as the
// estimate says. Done, with loadWhenDone, its last version is made current
// and loaded. A holding plan expires after 14 days.
//
// subgraphs:propose queues a planning generation of kind split
// (./ontology.ts queueSplitProposal) after the version checks the backend
// makes, whose success leaves the mock agent's cut in its `proposal`
// (./ontology-agent.ts proposeSplit). :verify records a person's review of
// a subgraph's digest (./ontology.ts verifySubgraph), which every version's
// subgraphs read from then on (`review`: verified at that digest, changed
// for the same name at another).

type Knobs = { planAdvice?: "plan" | "one_draft" };
const knobs = config as typeof config & Knobs;

const ONTOLOGY = "/v1/workspaces/{workspaceId}/foundry/ontologies/{ontologyId}";
const MAX_GOAL = 2000,
  // The backend's default rates (O1), with no draft measured, and the unit
  // cap they give under the mock's caps on one draft ($10, 2400 s).
  RATE_USD_MICROS = 250_000,
  RATE_SECS = 45,
  UNIT_CAP = 30,
  MAX_TABLES = 200,
  PROPOSED_DAYS = 7,
  HOLDING_DAYS = 14;
const DAY_MS = 24 * 60 * 60 * 1000;

const PLAN_STALE_MESSAGE =
    "this plan changed since you read it: reload it and try again",
  DRAFT_LIVE_MESSAGE =
    "a draft is running on this ontology: wait for it to end or cancel it",
  NOT_PROPOSED = "only a proposed plan can be edited or confirmed";

// A plan as the mock keeps it: its workspace, and the steps whose hold a
// Continue cleared (the backend's `acknowledged`).
type StoredPlan = OntologyPlan & {
  workspaceId: string;
  acknowledged: string[];
};
const state = { ontologyPlans: new Map<string, StoredPlan>() };
onReset(() => {
  state.ontologyPlans.clear();
  delete knobs.planAdvice;
});

const LIVE_STATES = new Set(["proposed", "running", "holding"]);
/**
 * A plan brought up to now: a running one moved on (advance), and a
 * proposed or holding one past its expiry expired, as the backend's sweep
 * does.
 */
const expire = (p: StoredPlan) => {
  advance(p);
  if (
    (p.state === "proposed" || p.state === "holding") &&
    p.expiresAt &&
    Date.parse(p.expiresAt) <= Date.now()
  )
    write(p, { state: "expired", expiresAt: null, ...NO_HOLD });
  return p;
};

const NO_HOLD = {
  holdReason: "",
  holdEntry: 0,
  holdDetail: "",
  wanted: null,
} as const;

/** A write to a plan: its revision moves on, as every write's does. */
function write(p: StoredPlan, change: Partial<OntologyPlan>) {
  Object.assign(p, change, {
    revision: (p.revision ?? 0) + 1,
    updatedAt: now(),
  });
}

// ---------------------------------------------------------------- Running

/** What a running plan does next (the backend's ontologyplan.Next). */
type Next =
  | { kind: "wait" }
  | { kind: "hold"; reason: HoldReason; entry: number; detail?: string }
  | { kind: "enqueue"; entry: number; mode: PlanStepMode }
  | { kind: "done" };

const LIVE_STEP = new Set([
  "ONTOLOGY_GENERATION_STATUS_QUEUED",
  "ONTOLOGY_GENERATION_STATUS_RUNNING",
  "ONTOLOGY_GENERATION_STATUS_NEEDS_INPUT",
]);

/**
 * The backend's Next, rule for rule: a live step waits; the last step's
 * failure, cancel or early stop holds; a succeeded exports revision
 * redrafts its entry; the first entry, drafted, holds for review once;
 * every entry finished is done; then a pause, the ceiling, and else the
 * first entry not finished.
 */
function nextOf(
  p: Pick<
    StoredPlan,
    | "plan"
    | "acknowledged"
    | "reviewAfterFirst"
    | "pauseRequested"
    | "maxUsdMicros"
  >,
  steps: PlanStep[],
): Next {
  const entries = p.plan?.entries ?? [];
  if (steps.some((s) => LIVE_STEP.has(s.status || ""))) return { kind: "wait" };
  const finished = entries.map((_, i) =>
    steps.some(
      (s) =>
        (s.entry ?? 0) === i &&
        s.status === "ONTOLOGY_GENERATION_STATUS_SUCCEEDED" &&
        s.mode !== "exports" &&
        s.finished,
    ),
  );
  const spent = steps.reduce((n, s) => n + Number(s.spentUsdMicros || 0), 0);
  const last = steps.at(-1);
  if (last) {
    const entry = last.entry ?? 0,
      acknowledged = p.acknowledged.includes(last.generationId);
    if (last.status === "ONTOLOGY_GENERATION_STATUS_FAILED")
      return { kind: "hold", reason: "failed", entry, detail: last.error };
    if (last.status === "ONTOLOGY_GENERATION_STATUS_CANCELLED")
      return {
        kind: "hold",
        reason: "failed",
        entry,
        detail: "this step was cancelled",
      };
    if (last.mode === "exports")
      return { kind: "enqueue", entry, mode: "redraft" };
    if (!last.finished) return { kind: "hold", reason: "capped", entry };
    if (
      entry === 0 &&
      p.reviewAfterFirst &&
      !acknowledged &&
      entries.length > 1
    )
      return { kind: "hold", reason: "review", entry: 0 };
  }
  const next = finished.indexOf(false);
  if (next < 0) return { kind: "done" };
  if (p.pauseRequested) return { kind: "hold", reason: "paused", entry: next };
  if (spent > 0 && spent >= Number(p.maxUsdMicros || 0))
    return { kind: "hold", reason: "ceiling", entry: next };
  return {
    kind: "enqueue",
    entry: next,
    mode: entries[next]!.mode === "redraft" ? "redraft" : "draft",
  };
}

/** A plan's steps and what follows from them: its spend and its head. */
function withSteps(p: StoredPlan) {
  const steps = planStepsOf(p.id);
  const head =
    steps.findLast(
      (s) =>
        s.status === "ONTOLOGY_GENERATION_STATUS_SUCCEEDED" &&
        !!s.resultVersionId,
    )?.resultVersionId ||
    p.baseVersionId ||
    "";
  return {
    steps,
    head,
    spent: steps.reduce((n, s) => n + Number(s.spentUsdMicros || 0), 0),
  };
}

/** Whether the person driving a plan still manages its workspace. */
const drives = (p: StoredPlan) => {
  const m = db.memberships.find(
    (x) => x.workspaceId === p.workspaceId && x.userId === p.driverUserId,
  );
  return !!m && manages(m);
};

/**
 * Queues `entry`'s step of `p` in `mode` over its head, driven by its
 * driver: false when another generation of the ontology is live.
 */
function enqueue(p: StoredPlan, entry: number, mode: PlanStepMode) {
  const g = queuePlanStep(
    p.driverUserId || p.createdByUserId || "",
    p.workspaceId,
    p.ontologyId!,
    withSteps(p).head,
    p.plan?.goal || "",
    {
      planId: p.id,
      entries: structuredClone(p.plan?.entries ?? []),
      entry,
      mode,
      fromScratch: !p.baseVersionId,
    },
  );
  return !!g;
}

/** The plan holding, as the backend's Hold sets it. */
const hold = (p: StoredPlan, reason: HoldReason, entry: number, detail = "") =>
  write(p, {
    state: "holding",
    holdReason: reason,
    holdEntry: entry,
    holdDetail: detail,
    wanted: null,
    expiresAt: new Date(Date.now() + HOLDING_DAYS * DAY_MS).toISOString(),
  } as Partial<OntologyPlan>);

/**
 * A running plan moved on, as the backend's sweep moves it: what Next says,
 * with the driver checked before a step is queued, again after each step it
 * queues. A step another generation keeps from starting waits for the next
 * read.
 */
function advance(p: StoredPlan) {
  if (p.state !== "running") return;
  const next = nextOf(p, planStepsOf(p.id));
  switch (next.kind) {
    case "wait":
      return;
    case "hold":
      hold(p, next.reason, next.entry, next.detail);
      return;
    case "done": {
      write(p, { state: "done", expiresAt: null, ...NO_HOLD });
      const { head } = withSteps(p);
      if (p.loadWhenDone && head)
        makeCurrentAndLoad(p.ontologyId!, head, "plan-done:" + p.id);
      return;
    }
    case "enqueue":
      if (!drives(p)) {
        hold(p, "driver_gone", next.entry);
        return;
      }
      // A step that has already ended (a pace of 0) moves the plan on in
      // the same read, as the next sweep would.
      if (enqueue(p, next.entry, next.mode)) {
        write(p, {});
        advance(p);
      }
  }
}
/** An ontology's live plan (proposed, running or holding), if it has one. */
const liveOf = (ontologyId: string): StoredPlan | undefined =>
  [...state.ontologyPlans.values()]
    .map(expire)
    .find((p) => p.ontologyId === ontologyId && LIVE_STATES.has(p.state));

/** The ontology's live plan as its FoundryOntology carries it, or undefined. */
export function livePlanOf(
  ontologyId: string,
): FoundryOntologyLivePlan | undefined {
  if (!splitSubgraphsOn()) return undefined;
  const p = liveOf(ontologyId);
  if (!p) return undefined;
  return p.state === "holding"
    ? {
        id: p.id,
        state: "holding",
        holdReason: p.holdReason,
        entryName: p.plan?.entries[p.holdEntry || 0]?.name || "",
      }
    : {
        id: p.id,
        state: p.state as "proposed" | "running",
        // While it runs, its newest step's.
        entryName:
          p.state === "running"
            ? p.plan?.entries[planStepsOf(p.id).at(-1)?.entry ?? 0]?.name || ""
            : "",
      };
}

/** Whether a plan of the ontology runs or holds, which refuses other writers. */
export const planRuns = (ontologyId: string) => {
  const p = liveOf(ontologyId);
  return p?.state === "running" || p?.state === "holding";
};

/** The WFE's refusal while a plan runs or holds. */
export const planLive = (ws: string) =>
  foundryPrecondition(
    ws,
    "FOUNDRY_SUBGRAPH_PLAN_LIVE" satisfies OntologyPlanReason,
    "a subgraph plan is running on this ontology: pause or cancel it first",
  );

/** A plan's estimate at the default rates: 1.5 times its cost is its ceiling. */
function estimate(plan: DraftPlan): PlanEstimate {
  const entries = plan.entries.map((e) => ({
    units: e.sources.length,
    usdMicros: String(e.sources.length * RATE_USD_MICROS),
    secs: String(e.sources.length * RATE_SECS),
  }));
  const units = entries.reduce((n, e) => n + e.units, 0);
  return {
    entries,
    usdMicros: String(units * RATE_USD_MICROS),
    secs: String(units * RATE_SECS),
    ceilingUsdMicros: String(Math.round(units * RATE_USD_MICROS * 1.5)),
    usdMicrosPerUnit: String(RATE_USD_MICROS),
    secsPerUnit: String(RATE_SECS),
    samples: 0,
    measured: false,
  };
}

/**
 * Stores `plan` proposed for the ontology, replacing its proposed plan, as
 * the backend's CreateOntologyPlan; null when one runs or holds.
 */
function storePlan(
  workspaceId: string,
  ontologyId: string,
  plan: DraftPlan,
  by: string,
  base: { versionId: string; proposedBy: string },
): StoredPlan | null {
  const live = liveOf(ontologyId);
  if (live && live.state !== "proposed") return null;
  if (live) Object.assign(live, { state: "cancelled", updatedAt: now() });
  const at = now();
  const stored: StoredPlan = {
    id: id("plan"),
    workspaceId,
    ontologyId,
    state: "proposed",
    revision: 0,
    plan,
    baseVersionId: base.versionId,
    proposedByGenerationId: base.proposedBy,
    reviewAfterFirst: true,
    pauseRequested: false,
    maxUsdMicros: "0",
    loadWhenDone: false,
    estimate: estimate(plan),
    driverUserId: "",
    createdByUserId: by,
    confirmedAt: null,
    expiresAt: new Date(
      Date.parse(at) + PROPOSED_DAYS * 24 * 60 * 60 * 1000,
    ).toISOString(),
    createdAt: at,
    updatedAt: at,
    acknowledged: [],
    steps: [],
    spentUsdMicros: "0",
    headVersionId: base.versionId,
    unitCap: UNIT_CAP,
    maxTables: MAX_TABLES,
    holdReason: "",
    holdEntry: 0,
    holdDetail: "",
    wanted: null,
  };
  state.ontologyPlans.set(stored.id, stored);
  return stored;
}

/**
 * A planning generation's success: the plan the agent proposed (its
 * sources already the plan's references), checked as the backend checks a
 * proposal over no version, then stored proposed with `loadWhenDone`. A
 * plan that fails the checks, or a plan running meanwhile, fails it for
 * good in the backend's words.
 */
export function storeProposedPlan(
  g: { id: string; workspaceId: string; ontologyId: string; by: string },
  plan: DraftPlan,
  loadWhenDone: boolean,
): { planId: string } | { error: string } {
  const expanded = expandPlan(plan, null);
  const [problem] = validatePlanDraft(expanded, null, {
    unitCap: UNIT_CAP,
    maxTables: MAX_TABLES,
  });
  if (problem)
    return {
      error: `the ontology agent proposed a plan Helix can't run: ${problem.message}`,
    };
  const stored = storePlan(g.workspaceId, g.ontologyId, expanded, g.by, {
    versionId: "",
    proposedBy: g.id,
  });
  if (!stored)
    return {
      error:
        "a subgraph plan is running on this ontology: pause or cancel it first",
    };
  stored.loadWhenDone = loadWhenDone;
  return { planId: stored.id };
}

/** The draft-mode unit cap the mock's proposals are fitted under. */
export const PLAN_UNIT_CAP = UNIT_CAP;

// A plan as the WFE answers it: every field, the hold's empty without one,
// with its steps, what they spent and its head.
const planOut = (p: StoredPlan): OntologyPlan => {
  const { workspaceId: _, acknowledged: __, ...plan } = p;
  const { steps, head, spent } = withSteps(p);
  return structuredClone({
    ...plan,
    steps,
    headVersionId: head,
    spentUsdMicros: String(spent),
  });
};

/** The WFE's refusal while the deployment doesn't split, or null. */
const splitOff = (ws: string): MockReply | null =>
  splitSubgraphsOn()
    ? null
    : foundryPrecondition(
        ws,
        "FOUNDRY_SUBGRAPH_SPLIT_OFF" satisfies OntologyPlanReason,
        "splitting an ontology into subgraphs is off in this deployment",
      );

type Scope = Exclude<ReturnType<typeof ontologyOf>, MockReply>;
/** An ontology route's checks, then `then` with the plan route's answer. */
const planRoute =
  (
    write: boolean,
    then: (scope: Scope, req: Parameters<MockRoute["handle"]>[0]) => MockReply,
  ): MockRoute["handle"] =>
  (req) => {
    const scope = ontologyOf(req);
    if (!isScope(scope)) return scope;
    const off = splitOff(scope.m.workspaceId);
    if (off) return off;
    if (write && !manages(scope.m))
      return fail("PERMISSION_DENIED", "permission denied");
    return then(scope, req);
  };

/** The plan route's checks of a write's revision: the plan as read, or the refusal. */
const atRevision = (p: StoredPlan, ws: string, revision: unknown) =>
  Number(revision) === (p.revision ?? 0)
    ? null
    : foundryPrecondition(
        ws,
        "FOUNDRY_SUBGRAPH_PLAN_STALE" satisfies OntologyPlanReason,
        PLAN_STALE_MESSAGE,
      );

/** A plan's base: its version's subgraphs, or null for none. */
const baseOf = (p: StoredPlan): PlanBase =>
  p.baseVersionId ? versionPlanBase(p.ontologyId!, p.baseVersionId) : null;

/**
 * RunOntologyPlan's confirm: the checks the backend makes, then the first
 * step queued; any refusal leaves the plan proposed.
 */
function confirm(
  p: StoredPlan,
  userId: string,
  c: NonNullable<RunOntologyPlanRequest["confirm"]>,
): MockReply | null {
  if (p.state !== "proposed") return fail("FAILED_PRECONDITION", NOT_PROPOSED);
  if (c.maxUsdMicros !== undefined && !(Number(c.maxUsdMicros) > 0))
    return fail("INVALID_ARGUMENT", "max_usd_micros must be positive");
  if (generationLive(p.ontologyId!))
    return fail("FAILED_PRECONDITION", DRAFT_LIVE_MESSAGE);
  if ((newestVersionOf(p.ontologyId!)?.id || "") !== (p.baseVersionId || ""))
    return fail(
      "FAILED_PRECONDITION",
      "a newer version exists; reopen the plan on it",
    );
  const working: StoredPlan = {
    ...p,
    driverUserId: userId,
    reviewAfterFirst: c.reviewAfterFirst ?? true,
    loadWhenDone: !!c.loadWhenDone,
    maxUsdMicros:
      c.maxUsdMicros ?? p.estimate?.ceilingUsdMicros ?? p.maxUsdMicros,
  };
  const next = nextOf(working, []);
  if (next.kind !== "enqueue")
    return fail("FAILED_PRECONDITION", "this plan has nothing left to draft");
  Object.assign(p, {
    driverUserId: working.driverUserId,
    reviewAfterFirst: working.reviewAfterFirst,
    loadWhenDone: working.loadWhenDone,
    maxUsdMicros: working.maxUsdMicros,
  });
  if (!enqueue(p, next.entry, next.mode))
    return fail("FAILED_PRECONDITION", DRAFT_LIVE_MESSAGE);
  write(p, {
    state: "running",
    confirmedAt: now(),
    expiresAt: null,
  });
  return null;
}

/**
 * RunOntologyPlan's continue, by the plan's hold: the caller drives it
 * from then on.
 */
function resume(
  p: StoredPlan,
  userId: string,
  c: NonNullable<RunOntologyPlanRequest["continue"]>,
): MockReply | null {
  if (p.state !== "holding")
    return fail(
      "FAILED_PRECONDITION",
      "only a plan that holds can be continued",
    );
  const reason = p.holdReason,
    entry = p.holdEntry ?? 0;
  if (c.exports && reason !== "exports_wanted")
    return fail(
      "INVALID_ARGUMENT",
      "exports is for a plan that holds for what its step wanted",
    );
  const { steps, spent } = withSteps(p);
  if (c.maxUsdMicros !== undefined && !(Number(c.maxUsdMicros) > spent))
    return fail(
      "INVALID_ARGUMENT",
      `max_usd_micros must exceed what the plan has spent (${spent} micro-USD)`,
    );
  if (reason === "ceiling" && c.maxUsdMicros === undefined)
    return fail(
      "INVALID_ARGUMENT",
      "raise max_usd_micros above what the plan has spent to continue",
    );
  if (reason === "exports_wanted")
    if (c.exports !== "ONTOLOGY_PLAN_EXPORTS_SKIP")
      // The mock's steps want nothing: only a skip goes on.
      return fail(
        "INVALID_ARGUMENT",
        "choose whether to add what this step wanted: exports APPLY or SKIP",
      );
  const last = steps.at(-1);
  const working: StoredPlan = {
    ...p,
    driverUserId: userId,
    acknowledged:
      last && (reason === "review" || reason === "exports_wanted")
        ? [...p.acknowledged, last.generationId]
        : p.acknowledged,
    pauseRequested: reason === "paused" ? false : p.pauseRequested,
    maxUsdMicros: c.maxUsdMicros ?? p.maxUsdMicros,
  };
  if (generationLive(p.ontologyId!))
    return fail("FAILED_PRECONDITION", DRAFT_LIVE_MESSAGE);
  // A failed step's entry is drafted again, a stopped one's carried on;
  // anything else goes where Next says, which must not hold again.
  const next: Next =
    reason === "failed"
      ? {
          kind: "enqueue",
          entry,
          mode:
            p.plan?.entries[entry]?.mode === "redraft" ? "redraft" : "draft",
        }
      : reason === "capped"
        ? { kind: "enqueue", entry, mode: "continue" }
        : nextOf(working, steps);
  if (next.kind === "hold")
    return fail(
      "FAILED_PRECONDITION",
      next.detail ||
        `the plan would hold (${next.reason}) on entry ${next.entry + 1}`,
    );
  Object.assign(p, {
    driverUserId: working.driverUserId,
    acknowledged: working.acknowledged,
    pauseRequested: working.pauseRequested,
    maxUsdMicros: working.maxUsdMicros,
  });
  if (next.kind === "enqueue" && !enqueue(p, next.entry, next.mode))
    return fail("FAILED_PRECONDITION", DRAFT_LIVE_MESSAGE);
  write(p, { state: "running", expiresAt: null, ...NO_HOLD });
  // Nothing left to draft (a review of the last entry): done at once.
  advance(p);
  return null;
}

const planIn = (ontologyId: string, planId: string) => {
  const p = state.ontologyPlans.get(planId);
  return p && p.ontologyId === ontologyId ? expire(p) : undefined;
};

export const ontologyPlanRoutes: MockRoute[] = [
  {
    method: "POST",
    path: `${ONTOLOGY}/plans:propose`,
    handle: planRoute(true, ({ m, o }, req) => {
      const unset = aiRefusal(m.workspaceId);
      if (unset) return unset;
      const body = (req.body || {}) as Partial<ProposeOntologyPlanRequest>;
      if ([...(body.goal || "")].length > MAX_GOAL)
        return fail(
          "INVALID_ARGUMENT",
          `goal is longer than ${MAX_GOAL} characters`,
        );
      if (body.noConnectors && body.connectorIds?.length)
        return fail(
          "INVALID_ARGUMENT",
          "connector_ids must be empty with no_connectors",
        );
      const newest = newestVersionOf(o.id);
      if (newest && !newest.subgraphs.length)
        return foundryPrecondition(
          m.workspaceId,
          "FOUNDRY_SUBGRAPH_BASE_UNSPLIT" satisfies OntologyPlanReason,
          "split this version into subgraphs first",
        );
      if (newest)
        return foundryPrecondition(
          m.workspaceId,
          "FOUNDRY_SUBGRAPH_BASE_SPLIT" satisfies OntologyPlanReason,
          "this ontology is split: add or redraft a subgraph",
        );
      if (planRuns(o.id)) return planLive(m.workspaceId);
      return queueProposal(req.principal.user.id, m.workspaceId, o.id, {
        goal: body.goal,
        connectorIds: body.connectorIds,
        documentSetIds: body.documentSetIds,
        noConnectors: body.noConnectors,
        eventSources: body.eventSources,
        loadWhenDone: !!body.loadWhenDone,
      });
    }),
  },
  {
    method: "POST",
    path: `${ONTOLOGY}/versions/{versionId}/subgraphs:propose`,
    handle: planRoute(true, ({ m, o }, req) => {
      const unset = aiRefusal(m.workspaceId);
      if (unset) return unset;
      const versionId = req.params.versionId!;
      const refused = splitProposalRefusal(o.id, versionId);
      if (refused) return refused;
      if (planRuns(o.id)) return planLive(m.workspaceId);
      return queueSplitProposal(
        req.principal.user.id,
        m.workspaceId,
        o.id,
        versionId,
      );
    }),
  },
  {
    method: "POST",
    path: `${ONTOLOGY}/plans`,
    handle: planRoute(true, ({ m, o }, req) => {
      const body = (req.body || {}) as { plan?: DraftPlan };
      const plan = body.plan;
      if (!plan || !Array.isArray(plan.entries))
        return fail("INVALID_ARGUMENT", "plan is required");
      const newest = newestVersionOf(o.id);
      if (!newest)
        return fail(
          "FAILED_PRECONDITION",
          "this ontology has no version yet: have the agent propose a plan, or draft it whole",
        );
      if (!newest.subgraphs.length)
        return foundryPrecondition(
          m.workspaceId,
          "FOUNDRY_SUBGRAPH_BASE_UNSPLIT" satisfies OntologyPlanReason,
          "split this version into subgraphs first",
        );
      const base: PlanBase = versionPlanBase(o.id, newest.id);
      const expanded = expandPlan(plan, base);
      const [problem] = validatePlanDraft(expanded, base, {
        unitCap: UNIT_CAP,
        maxTables: MAX_TABLES,
      });
      if (problem) return fail("INVALID_ARGUMENT", problem.message);
      const stored = storePlan(
        m.workspaceId,
        o.id,
        {
          ...expanded,
          entries: expanded.entries.map((e) => ({
            ...e,
            uses: [...(e.uses || [])],
            sources: e.sources.map((s): PlanSourceRef => ({ ...s })),
          })),
        },
        req.principal.user.id,
        { versionId: newest.id, proposedBy: "" },
      );
      if (!stored) return planLive(m.workspaceId);
      return ok({ plan: planOut(stored) } satisfies OntologyPlanResponse);
    }),
  },
  {
    method: "GET",
    path: `${ONTOLOGY}/plans/{planId}`,
    handle: planRoute(false, ({ o }, req) => {
      const p = planIn(o.id, req.params.planId!);
      return p
        ? ok({ plan: planOut(p) } satisfies OntologyPlanResponse)
        : fail("NOT_FOUND", "plan not found");
    }),
  },
  {
    method: "PATCH",
    path: `${ONTOLOGY}/plans/{planId}`,
    handle: planRoute(true, ({ m, o }, req) => {
      const body = (req.body || {}) as Partial<UpdateOntologyPlanRequest>;
      const plan = body.plan;
      if (!plan || !Array.isArray(plan.entries))
        return fail("INVALID_ARGUMENT", "plan is required");
      const p = planIn(o.id, req.params.planId!);
      if (!p) return fail("NOT_FOUND", "plan not found");
      if (p.state !== "proposed")
        return fail("FAILED_PRECONDITION", NOT_PROPOSED);
      const base = baseOf(p),
        expanded = expandPlan(plan, base);
      const [problem] = validatePlanDraft(expanded, base, {
        unitCap: p.unitCap,
        maxTables: p.maxTables,
      });
      if (problem) return fail("INVALID_ARGUMENT", problem.message);
      const stale = atRevision(p, m.workspaceId, body.revision);
      if (stale) return stale;
      const stored = structuredClone(expanded);
      write(p, { plan: stored, estimate: estimate(stored) });
      return ok({ plan: planOut(p) } satisfies OntologyPlanResponse);
    }),
  },
  {
    method: "POST",
    path: `${ONTOLOGY}/plans/{planId}:run`,
    handle: planRoute(true, ({ m, o }, req) => {
      const body = (req.body || {}) as Partial<RunOntologyPlanRequest>;
      const p = planIn(o.id, req.params.planId!);
      if (!p) return fail("NOT_FOUND", "plan not found");
      const stale = atRevision(p, m.workspaceId, body.revision);
      if (stale) return stale;
      const userId = req.principal.user.id;
      let refused: MockReply | null;
      if (body.confirm) refused = confirm(p, userId, body.confirm);
      else if (body.continue) refused = resume(p, userId, body.continue);
      else if (body.pause) {
        if (p.state !== "running")
          return fail(
            "FAILED_PRECONDITION",
            "only a running plan can be paused",
          );
        write(p, { pauseRequested: true });
        advance(p);
        refused = null;
      } else if (body.cancel) {
        if (!LIVE_STATES.has(p.state))
          return fail("FAILED_PRECONDITION", "this plan already ended");
        write(p, { state: "cancelled", expiresAt: null, ...NO_HOLD });
        cancelPlanSteps(p.id);
        refused = null;
      } else
        return fail(
          "INVALID_ARGUMENT",
          "choose confirm, continue, pause or cancel",
        );
      return refused ?? ok({ plan: planOut(p) } satisfies OntologyPlanResponse);
    }),
  },
  {
    method: "POST",
    path: `${ONTOLOGY}/versions/{versionId}/subgraphs/{name}:verify`,
    handle: planRoute(true, ({ o }, req) =>
      verifySubgraph(
        o.id,
        req.params.versionId!,
        req.params.name!,
        ((req.body || {}) as Partial<VerifyOntologySubgraphRequest>).digest,
        req.principal.user.id,
      ),
    ),
  },
  {
    method: "POST",
    path: "/v1/workspaces/{workspaceId}/foundry/ontology-plans:advise",
    handle: ({ params, principal, body }) => {
      const m = membership(params.workspaceId!, principal.user.id);
      if (isReply(m)) return m;
      const off = splitOff(m.workspaceId);
      if (off) return off;
      if (!manages(m))
        return fail(
          "PERMISSION_DENIED",
          "only the workspace's owners and admins set up ontologies",
        );
      const { goal } = (body || {}) as Partial<
        Record<keyof AdviseOntologyPlanRequest, unknown>
      >;
      const trimmed = typeof goal === "string" ? goal.trim() : "";
      if (!trimmed) return fail("INVALID_ARGUMENT", "goal is required");
      if ([...trimmed].length > MAX_GOAL)
        return fail(
          "INVALID_ARGUMENT",
          `goal is longer than ${MAX_GOAL} characters`,
        );
      return ok(
        (knobs.planAdvice === "plan"
          ? {
              suggest: "ONTOLOGY_PLAN_SUGGESTION_PLAN",
              reason: "sales, support and staffing",
            }
          : {
              suggest: "ONTOLOGY_PLAN_SUGGESTION_ONE_DRAFT",
              reason: "",
            }) satisfies PlanAdvice,
      );
    },
  },
];
