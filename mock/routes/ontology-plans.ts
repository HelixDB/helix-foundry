import type {
  AdviseOntologyPlanRequest,
  DraftPlan,
  FoundryOntologyLivePlan,
  HoldReason,
  OntologyPartition,
  OntologyPlan,
  OntologyPlanReason,
  OntologyPlanResponse,
  PlanAdvice,
  PlanEstimate,
  PlanSourceRef,
  PlanStep,
  PlanStepMode,
  PlanWanted,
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
import {
  config,
  db,
  isReply,
  membership,
  onReset,
  LOCAL_TOKEN,
} from "../state";
import {
  aiUsedUp,
  allowanceDecides,
  allowanceRefusal,
  usedUpWords,
} from "../allowance";
import { aiRefusal, foundryPrecondition } from "./ai";
import { isScope, ontologyOf } from "./ontologies";
import {
  cancelPlanSteps,
  generationLive,
  makeCurrentAndLoad,
  newestFinishedVersionOf,
  ontologyVersion,
  planStepPartition,
  planStepRefusal,
  planStepsOf,
  planStepWanted,
  queuePlanStep,
  queueProposal,
  queueSplitProposal,
  splitProposalRefusal,
  splitSubgraphsOn,
  verifySubgraph,
  versionPlanBase,
  type PlanStepOutcome,
} from "./ontology";
import { exportsPartition } from "./plan-steps";
import { manages } from "./workspaces";

// Subgraph plans' routes (contract 4.49.0; wfe.ts "Ontology: subgraphs"),
// in the WFE's order of checks: the ontology (NOT_FOUND), the deployment's
// flag (`subgraphSplit: false`: FAILED_PRECONDITION with reason
// FOUNDRY_SUBGRAPH_SPLIT_OFF on every route but reading a plan, pausing
// and cancelling one, so a plan made while it was on can always be seen
// and ended, as its ontology's livePlan still shows it), then an owner or admin for
// every write. A grantee never reaches them (./access.ts has no rule for
// them, as the WFE's access rules deny them).
//
// The mock stores plans (state.ontologyPlans): the agent's proposal for an
// ontology with no finished version (plans:propose queues a planning
// generation in ./ontology.ts, which stores its plan, proposed, when it
// succeeds: storeProposedPlan), and a person's plan over a split newest finished version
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
// backend's sweep moves it (nextOf, the backend's draftplan.Next): each
// entry's step is a generation of its own sources (./ontology.ts
// queuePlanStep) whose version (./plan-steps.ts) is the next one's base
// (its head: the newest that finished); it holds for review after its
// first entry (reviewAfterFirst), for a failed or cancelled step, one
// stopped at its cap (capped: Continue carries it on), what a step wanted
// of other subgraphs (exports_wanted: Continue applies it, a revision of
// the head adding the exports and uses, then redrafts the entry, or skips
// it), a pause, the ceiling, a driver who no longer manages the workspace
// (driver_gone; any owner or admin's Continue takes it over), and a step
// that can't be built (refused: the workspace's AI, or an own source gone
// or with nothing to read, in the backend's StepInput words; too_large).
// Confirm and Continue refuse such a step FAILED_PRECONDITION in its words
// instead, leaving the plan as it was. Continue is the resume: it clears a
// pause asked for, and a move that leads to another hold (a review past
// the ceiling) writes that hold; only the same hold again is refused. While
// the workspace's AI is used up (../allowance.ts), confirm and continue are
// refused, and a running plan holds with reason allowance until there is
// more, 45 days at most, then goes on by itself. A step spends its units at the
// default rate, as the estimate says. Done, with loadWhenDone, its last
// version is made current and loaded. A holding plan expires after 14
// days.
//
// Test knobs (POST /__mock/config, cleared on reset): `planStepMs` paces a
// plan's generations (else `ontologyStepMs`); `planOutcome` is what the
// next step it builds does, once: "fail", "capped" (stops at its cap),
// "exports" (wants what its cut added of the subgraphs before it: a step
// whose cut crosses none wants nothing), "needs_input" (asks its
// questions first, waiting for :answer), or a refusal to build it,
// "refused" (no AI provider) or "too_large"; `planDriverGone: true` finds
// the driver gone at the next step the sweep queues, once;
// `planExpire: true` expires every proposed or holding plan as it is read.
//
// subgraphs:propose queues a planning generation of kind split
// (./ontology.ts queueSplitProposal) after the version checks the backend
// makes, whose success leaves the mock agent's cut in its `proposal`
// (./ontology-agent.ts proposeSplit). :verify records a person's review of
// a subgraph's digest (./ontology.ts verifySubgraph), which every version's
// subgraphs read from then on (`review`: verified at that digest, changed
// for the same name at another).

/**
 * What the next step a plan builds does (`planOutcome`), once: a step's
 * own outcome (PlanStepOutcome), or a refusal to build it, as the
 * backend's StepInput refuses (`refused`: the workspace's AI isn't set up;
 * `too_large`: the head is too large for one more scoped step).
 */
type PlanOutcome = PlanStepOutcome | "refused" | "too_large";
type Knobs = {
  planAdvice?: "plan" | "one_draft";
  planOutcome?: PlanOutcome;
  // The next driver check of a running plan finds its driver gone, once.
  planDriverGone?: boolean;
  // Every proposed or holding plan is past its expiry.
  planExpire?: boolean;
};
const knobs = config as typeof config & Knobs;

const ONTOLOGY = "/v1/workspaces/{workspaceId}/foundry/ontologies/{ontologyId}";
const MAX_GOAL = 2000,
  // The backend's default rates (O1), with no draft measured, and the unit
  // cap they give under the mock's caps on one draft ($10, 2400 s).
  RATE_USD_MICROS = 250_000,
  RATE_SECS = 45,
  UNIT_CAP = 30,
  // 0, as the backend says no cap, on an install.
  MAX_TABLES = LOCAL_TOKEN ? 0 : 200,
  PROPOSED_DAYS = 7,
  HOLDING_DAYS = 14,
  // Longer than any period the AI a plan includes is counted in.
  ALLOWANCE_DAYS = 45;
const DAY_MS = 24 * 60 * 60 * 1000;

const PLAN_STALE_MESSAGE =
    "this plan changed since you read it: reload it and try again",
  DRAFT_LIVE_MESSAGE =
    "a draft is running on this ontology: wait for it to end or cancel it",
  NOT_PROPOSED = "only a proposed plan can be edited or confirmed",
  // The backend's driverGone, the hold's detail.
  DRIVER_GONE =
    "the person driving this plan is no longer an owner or admin of the workspace: continue it to take it over",
  NO_EXPORTS_STEP =
    "this plan has no step whose version can take the exports it wanted",
  // The size the mock pretends a head is under `planOutcome: "too_large"`,
  // and the backend's cap on a scoped step's base (maxScopedBaseBytes).
  TOO_LARGE_KIB = 700,
  MAX_SCOPED_BASE_KIB = 640;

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
  delete knobs.planOutcome;
  delete knobs.planDriverGone;
  delete knobs.planExpire;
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
    (knobs.planExpire || (p.expiresAt && Date.parse(p.expiresAt) <= Date.now()))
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

/** What a running plan does next (the backend's draftplan.Next). */
type Next =
  | { kind: "wait" }
  | {
      kind: "hold";
      reason: HoldReason;
      entry: number;
      detail?: string;
      wanted?: PlanWanted;
    }
  | {
      kind: "enqueue";
      entry: number;
      mode: PlanStepMode;
      // An exports step's partition of the head.
      partition?: OntologyPartition;
    }
  | { kind: "done" };

const LIVE_STEP = new Set([
  "ONTOLOGY_GENERATION_STATUS_QUEUED",
  "ONTOLOGY_GENERATION_STATUS_RUNNING",
  "ONTOLOGY_GENERATION_STATUS_NEEDS_INPUT",
]);

/**
 * The backend's Next, rule for rule: a live step waits; the last step's
 * failure, cancel or early stop holds; a succeeded exports revision
 * redrafts its entry; what the last step wanted holds once (unless a
 * Continue skipped it, or its entry had its exports step); the first
 * entry, drafted, holds for review once; every entry finished is done;
 * then a pause, the ceiling, and else the first entry not finished.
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
    const wanted = planStepWanted(last.generationId);
    if (
      wanted &&
      !acknowledged &&
      !steps.some((s) => (s.entry ?? 0) === entry && s.mode === "exports")
    )
      return { kind: "hold", reason: "exports_wanted", entry, wanted };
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

/**
 * A plan's steps and what follows from them: its spend and its head, the
 * newest version a step made that finished (one stopped at its cap is
 * skipped, as the backend's head check skips it), else its base.
 */
function withSteps(p: Pick<StoredPlan, "id" | "baseVersionId">) {
  const steps = planStepsOf(p.id);
  const head =
    steps.findLast(
      (s) =>
        s.status === "ONTOLOGY_GENERATION_STATUS_SUCCEEDED" &&
        s.finished &&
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

/** What queuing a step came to. */
type Queued =
  | { kind: "queued" }
  // Another generation of the ontology is live: the plan waits.
  | { kind: "busy" }
  // The step can't be built (the backend's StepInput Refusal).
  | { kind: "refused"; reason: "refused" | "too_large"; message: string };

/**
 * Why a draft or redraft step of `p`'s `entry` over `head` can't be built:
 * `planOutcome` "refused" or "too_large" first (spent here), then the
 * workspace's AI and the entry's sources (./ontology.ts planStepRefusal).
 */
function stepRefusal(
  p: StoredPlan,
  entry: number,
  head: string,
): Extract<Queued, { kind: "refused" }> | null {
  const knob = knobs.planOutcome;
  if (knob === "refused" || knob === "too_large") delete knobs.planOutcome;
  if (knob === "too_large") {
    const version = head && ontologyVersion(p.ontologyId!, head)?.version;
    return {
      kind: "refused",
      reason: "too_large",
      message: version
        ? `version ${version}'s items and files are ${TOO_LARGE_KIB} KiB, and a step drafts over at most ${MAX_SCOPED_BASE_KIB} KiB: this ontology is too large to draft one more subgraph in a step`
        : "this ontology is too large to draft one more subgraph in a step",
    };
  }
  const message =
    knob === "refused"
      ? "No AI provider is set up. An owner can choose one in Settings › AI models."
      : planStepRefusal(p.workspaceId, p.plan!.entries[entry]!);
  return message ? { kind: "refused", reason: "refused", message } : null;
}

/**
 * Queues `entry`'s step of `p` in `mode` over its head, driven by its
 * driver, as the backend builds and queues it: a draft or redraft is
 * checked first (stepRefusal). The step ends as `planOutcome` says, which
 * it spends.
 */
function enqueue(
  p: StoredPlan,
  entry: number,
  mode: PlanStepMode,
  partition?: OntologyPartition,
): Queued {
  const { head } = withSteps(p);
  if (mode === "draft" || mode === "redraft") {
    const refused = stepRefusal(p, entry, head);
    if (refused) return refused;
  }
  const knob = knobs.planOutcome,
    outcome = knob === "refused" || knob === "too_large" ? undefined : knob;
  const g = queuePlanStep(
    p.driverUserId || p.createdByUserId || "",
    p.workspaceId,
    p.ontologyId!,
    head,
    p.plan?.goal || "",
    {
      planId: p.id,
      entries: structuredClone(p.plan?.entries ?? []),
      entry,
      mode,
      fromScratch: !p.baseVersionId,
      ...(outcome ? { outcome } : {}),
      ...(partition ? { partition } : {}),
    },
  );
  if (!g) return { kind: "busy" };
  if (outcome) delete knobs.planOutcome;
  return { kind: "queued" };
}

/** The plan holding, as the backend's Hold sets it. */
const hold = (
  p: StoredPlan,
  reason: HoldReason,
  entry: number,
  detail = "",
  wanted: PlanWanted | null = null,
) =>
  write(p, {
    state: "holding",
    holdReason: reason,
    holdEntry: entry,
    holdDetail: detail,
    wanted,
    expiresAt: new Date(
      Date.now() +
        (reason === "allowance" ? ALLOWANCE_DAYS : HOLDING_DAYS) * DAY_MS,
    ).toISOString(),
  } as Partial<OntologyPlan>);

/**
 * A running plan moved on, as the backend's sweep moves it: what Next says,
 * with the driver checked before a step is queued, again after each step it
 * queues. A step another generation keeps from starting waits for the next
 * read. With the workspace's AI used up it holds (allowance), and goes on by
 * itself once there is more.
 */
function advance(p: StoredPlan) {
  if (
    p.state === "holding" &&
    p.holdReason === "allowance" &&
    !aiUsedUp(p.workspaceId)
  )
    write(p, { state: "running", expiresAt: null, ...NO_HOLD });
  if (p.state !== "running") return;
  const next = nextOf(p, planStepsOf(p.id));
  switch (next.kind) {
    case "wait":
      return;
    case "hold":
      hold(p, next.reason, next.entry, next.detail, next.wanted);
      return;
    case "done": {
      write(p, { state: "done", expiresAt: null, ...NO_HOLD });
      const { head } = withSteps(p);
      if (p.loadWhenDone && head)
        makeCurrentAndLoad(p.ontologyId!, head, "plan-done:" + p.id);
      return;
    }
    case "enqueue": {
      if (knobs.planDriverGone || !drives(p)) {
        delete knobs.planDriverGone;
        hold(p, "driver_gone", next.entry, DRIVER_GONE);
        return;
      }
      if (aiUsedUp(p.workspaceId)) {
        hold(p, "allowance", next.entry, usedUpWords(p.workspaceId));
        return;
      }
      const queued = enqueue(p, next.entry, next.mode, next.partition);
      if (queued.kind === "refused") {
        hold(p, queued.reason, next.entry, queued.message);
        return;
      }
      // A step that has already ended (a pace of 0) moves the plan on in
      // the same read, as the next sweep would.
      if (queued.kind === "queued") {
        write(p, {});
        advance(p);
      }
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
    // Whether the route needs the flag (reading a plan and :run don't;
    // :run checks it for confirm and continue).
    flagged = true,
  ): MockRoute["handle"] =>
  (req) => {
    const scope = ontologyOf(req);
    if (!isScope(scope)) return scope;
    const off = flagged && splitOff(scope.m.workspaceId);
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
  if (
    (newestFinishedVersionOf(p.ontologyId!)?.id || "") !==
    (p.baseVersionId || "")
  )
    return fail(
      "FAILED_PRECONDITION",
      "this plan isn't over the newest finished version: start a new plan on that one",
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
  const queued = enqueue(working, next.entry, next.mode);
  if (queued.kind !== "queued")
    return fail(
      "FAILED_PRECONDITION",
      queued.kind === "refused" ? queued.message : DRAFT_LIVE_MESSAGE,
    );
  Object.assign(p, {
    driverUserId: working.driverUserId,
    reviewAfterFirst: working.reviewAfterFirst,
    loadWhenDone: working.loadWhenDone,
    maxUsdMicros: working.maxUsdMicros,
  });
  write(p, {
    state: "running",
    confirmedAt: now(),
    expiresAt: null,
  });
  return null;
}

/**
 * What a Continue of `p`, holding, queues, by its hold (the backend's
 * continuePlan): an exports Apply, the exports step the last step's
 * wanted makes of the head; a failed step's entry again (an exports
 * step with its partition, else a draft or redraft by whether the head
 * declares it); a stopped step carried on; anything else where Next says
 * from `working` (which must not hold again). A string is a refusal.
 */
function continued(
  p: StoredPlan,
  working: StoredPlan,
  steps: PlanStep[],
  c: NonNullable<RunOntologyPlanRequest["continue"]>,
): Next | MockReply {
  const reason = p.holdReason,
    entry = p.holdEntry ?? 0,
    last = steps.at(-1),
    name = p.plan?.entries[entry]?.name ?? "";
  const { head } = withSteps(p);
  if (
    reason === "exports_wanted" &&
    c.exports === "ONTOLOGY_PLAN_EXPORTS_APPLY"
  ) {
    const version = head && ontologyVersion(p.ontologyId!, head);
    if (!last || !version) return fail("FAILED_PRECONDITION", NO_EXPORTS_STEP);
    const wanted = planStepWanted(last.generationId);
    const made = exportsPartition(version.definition, name, wanted);
    if ("error" in made) return fail("FAILED_PRECONDITION", made.error);
    // The entry uses what its step wanted to, from now on.
    const own = working.plan!.entries[entry]!;
    own.uses = [
      ...(own.uses ?? []),
      ...(wanted?.uses ?? []).filter(
        (u) => u !== own.name && !(own.uses ?? []).includes(u),
      ),
    ];
    return {
      kind: "enqueue",
      entry,
      mode: "exports",
      partition: made.partition,
    };
  }
  if (reason === "failed") {
    const partition =
      last?.mode === "exports" && planStepPartition(last.generationId);
    if (partition)
      return { kind: "enqueue", entry, mode: "exports", partition };
    const declared =
      !!head &&
      !!ontologyVersion(p.ontologyId!, head)?.subgraphs.some(
        (s) => s.name === name,
      );
    return { kind: "enqueue", entry, mode: declared ? "redraft" : "draft" };
  }
  if (reason === "capped") return { kind: "enqueue", entry, mode: "continue" };
  return nextOf(working, steps);
}

/**
 * RunOntologyPlan's continue, by the plan's hold: the caller drives it
 * from then on. A step that can't be queued leaves the plan holding as it
 * was.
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
  const reason = p.holdReason;
  if (c.exports && reason !== "exports_wanted")
    return fail(
      "INVALID_ARGUMENT",
      "exports is for a plan that holds for what its step wanted",
    );
  const { steps, spent } = withSteps(p);
  if (c.maxUsdMicros !== undefined && !(Number(c.maxUsdMicros) > spent))
    return fail(
      "INVALID_ARGUMENT",
      "max_usd_micros must exceed what the plan has spent",
    );
  let { maxUsdMicros } = c;
  if (reason === "ceiling" && maxUsdMicros === undefined) {
    if (!allowanceDecides())
      return fail(
        "INVALID_ARGUMENT",
        "raise max_usd_micros above what the plan has spent to continue",
      );
    // Nobody is told what it spent: half as much again.
    const ceiling = Math.max(Number(p.maxUsdMicros || 0), spent);
    maxUsdMicros = String(ceiling + Math.floor(ceiling / 2) + 1);
  }
  if (
    reason === "exports_wanted" &&
    c.exports !== "ONTOLOGY_PLAN_EXPORTS_SKIP" &&
    c.exports !== "ONTOLOGY_PLAN_EXPORTS_APPLY"
  )
    return fail(
      "INVALID_ARGUMENT",
      "choose whether to add what this step wanted: exports APPLY or SKIP",
    );
  const last = steps.at(-1);
  const working: StoredPlan = {
    ...p,
    plan: structuredClone(p.plan),
    driverUserId: userId,
    acknowledged:
      last &&
      (reason === "review" ||
        (reason === "exports_wanted" &&
          c.exports === "ONTOLOGY_PLAN_EXPORTS_SKIP"))
        ? [...p.acknowledged, last.generationId]
        : p.acknowledged,
    // Continue is the resume: a pause asked for while a step ran is cleared.
    pauseRequested: false,
    maxUsdMicros: maxUsdMicros ?? p.maxUsdMicros,
  };
  if (generationLive(p.ontologyId!))
    return fail("FAILED_PRECONDITION", DRAFT_LIVE_MESSAGE);
  const next = continued(p, working, steps, c);
  if ("status" in next) return next;
  if (
    next.kind === "hold" &&
    next.reason === reason &&
    next.entry === (p.holdEntry ?? 0) &&
    (next.detail || "") === (p.holdDetail || "")
  )
    return fail(
      "FAILED_PRECONDITION",
      next.detail ||
        `the plan would hold (${next.reason}) on entry ${next.entry + 1}`,
    );
  if (next.kind === "enqueue") {
    const queued = enqueue(working, next.entry, next.mode, next.partition);
    if (queued.kind !== "queued")
      return fail(
        "FAILED_PRECONDITION",
        queued.kind === "refused" ? queued.message : DRAFT_LIVE_MESSAGE,
      );
  }
  Object.assign(p, {
    plan: working.plan,
    driverUserId: working.driverUserId,
    acknowledged: working.acknowledged,
    pauseRequested: working.pauseRequested,
    maxUsdMicros: working.maxUsdMicros,
  });
  // What this continue settled leads to another hold: written with it.
  if (next.kind === "hold") {
    hold(p, next.reason, next.entry, next.detail, next.wanted);
    return null;
  }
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
      const unset =
        aiRefusal(m.workspaceId) || allowanceRefusal(m.workspaceId, req);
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
      const newest = newestFinishedVersionOf(o.id);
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
      const unset =
        aiRefusal(m.workspaceId) || allowanceRefusal(m.workspaceId, req);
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
      const newest = newestFinishedVersionOf(o.id);
      if (!newest)
        return fail(
          "FAILED_PRECONDITION",
          "this ontology has no finished version yet: have the agent propose a plan, or draft it whole",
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
    handle: planRoute(
      false,
      ({ o }, req) => {
        const p = planIn(o.id, req.params.planId!);
        return p
          ? ok({ plan: planOut(p) } satisfies OntologyPlanResponse)
          : fail("NOT_FOUND", "plan not found");
      },
      false,
    ),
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
    handle: planRoute(
      true,
      ({ m, o }, req) => {
        const body = (req.body || {}) as Partial<RunOntologyPlanRequest>;
        const off = (body.confirm || body.continue) && splitOff(m.workspaceId);
        if (off) return off;
        const p = planIn(o.id, req.params.planId!);
        if (!p) return fail("NOT_FOUND", "plan not found");
        const stale = atRevision(p, m.workspaceId, body.revision);
        if (stale) return stale;
        if (body.confirm || body.continue) {
          const used = allowanceRefusal(m.workspaceId, req);
          if (used) return used;
        }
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
        return (
          refused ?? ok({ plan: planOut(p) } satisfies OntologyPlanResponse)
        );
      },
      false,
    ),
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
              reason: "The goal spans sales, support and staffing.",
            }
          : {
              suggest: "ONTOLOGY_PLAN_SUGGESTION_ONE_DRAFT",
              reason: "",
            }) satisfies PlanAdvice,
      );
    },
  },
];
