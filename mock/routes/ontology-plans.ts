import type {
  AdviseOntologyPlanRequest,
  DraftPlan,
  FoundryOntologyLivePlan,
  OntologyPlan,
  OntologyPlanReason,
  OntologyPlanResponse,
  PlanAdvice,
  PlanEstimate,
  PlanSourceRef,
  ProposeOntologyPlanRequest,
} from "../../src/shared/wfe";
import {
  expandPlan,
  validatePlanDraft,
  type PlanBase,
} from "../../src/web/areas/ontology/plan-model";
import { fail, id, now, ok, type MockReply, type MockRoute } from "../http";
import { config, isReply, membership, onReset } from "../state";
import { aiRefusal, foundryPrecondition } from "./ai";
import { isScope, ontologyOf } from "./ontologies";
import {
  newestVersionOf,
  queueProposal,
  splitSubgraphsOn,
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
// for every goal. Running plans (PATCH, :run) and the split proposal are
// still NOT_FOUND or UNIMPLEMENTED here.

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
  PROPOSED_DAYS = 7;

type StoredPlan = OntologyPlan & { workspaceId: string };
const state = { ontologyPlans: new Map<string, StoredPlan>() };
onReset(() => {
  state.ontologyPlans.clear();
  delete knobs.planAdvice;
});

const LIVE_STATES = new Set(["proposed", "running", "holding"]);
/** A proposed plan past its expiry is expired, as the backend reads it. */
const expire = (p: StoredPlan) => {
  if (p.state === "proposed" && Date.parse(p.expiresAt!) <= Date.now())
    Object.assign(p, { state: "expired", updatedAt: now() });
  return p;
};
/** An ontology's live plan (proposed, running or holding), if it has one. */
const liveOf = (ontologyId: string) =>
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
        entryName: "",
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

// A plan as the WFE answers it: every field, the hold's empty without one.
const planOut = (p: StoredPlan): OntologyPlan => {
  const { workspaceId: _, ...plan } = p;
  return structuredClone(plan);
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

const unimplemented = () =>
  fail("UNIMPLEMENTED", "the mock doesn't run subgraph plans yet");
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
    handle: planRoute(true, unimplemented),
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
    handle: planRoute(true, ({ o }, req) =>
      planIn(o.id, req.params.planId!)
        ? unimplemented()
        : fail("NOT_FOUND", "plan not found"),
    ),
  },
  {
    method: "POST",
    path: `${ONTOLOGY}/plans/{planId}:run`,
    handle: planRoute(true, ({ o }, req) =>
      planIn(o.id, req.params.planId!)
        ? unimplemented()
        : fail("NOT_FOUND", "plan not found"),
    ),
  },
  {
    method: "POST",
    path: `${ONTOLOGY}/versions/{versionId}/subgraphs/{name}:verify`,
    handle: planRoute(true, unimplemented),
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
