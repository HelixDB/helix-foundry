import type {
  AdviseOntologyPlanRequest,
  OntologyPlanReason,
  PlanAdvice,
} from "../../src/shared/wfe";
import { fail, ok, type MockReply, type MockRoute } from "../http";
import { isReply, membership } from "../state";
import { foundryPrecondition } from "./ai";
import { isScope, ontologyOf } from "./ontologies";
import { splitSubgraphsOn } from "./ontology";
import { manages } from "./workspaces";

// Subgraph plans' routes (contract 4.49.0; wfe.ts "Ontology: subgraphs"),
// in the WFE's order of checks: the ontology (NOT_FOUND), the deployment's
// flag (`subgraphSplit: false`: FAILED_PRECONDITION with reason
// FOUNDRY_SUBGRAPH_SPLIT_OFF on every route), then an owner or admin for
// every write. A grantee never reaches them (./access.ts has no rule for
// them, as the WFE's access rules deny them).
//
// So far the mock stores no plan: a plan's GET, PATCH and :run are
// NOT_FOUND, the advice is always one draft (the WFE's answer whenever it
// has no advice), and the routes that propose, create or verify answer
// UNIMPLEMENTED until the mock drafts subgraph plans.

const ONTOLOGY = "/v1/workspaces/{workspaceId}/foundry/ontologies/{ontologyId}";
const MAX_GOAL = 2000;

/** The WFE's refusal while the deployment doesn't split, or null. */
const splitOff = (ws: string): MockReply | null =>
  splitSubgraphsOn()
    ? null
    : foundryPrecondition(
        ws,
        "FOUNDRY_SUBGRAPH_SPLIT_OFF" satisfies OntologyPlanReason,
        "splitting an ontology into subgraphs is off in this deployment",
      );

/** An ontology route's checks, then `then` with the plan route's answer. */
const planRoute =
  (write: boolean, then: () => MockReply): MockRoute["handle"] =>
  (req) => {
    const scope = ontologyOf(req);
    if (!isScope(scope)) return scope;
    const off = splitOff(scope.m.workspaceId);
    if (off) return off;
    if (write && !manages(scope.m))
      return fail("PERMISSION_DENIED", "permission denied");
    return then();
  };

const unimplemented = () =>
  fail("UNIMPLEMENTED", "the mock doesn't draft subgraph plans yet");
const noPlan = () => fail("NOT_FOUND", "plan not found");

export const ontologyPlanRoutes: MockRoute[] = [
  {
    method: "POST",
    path: `${ONTOLOGY}/plans:propose`,
    handle: planRoute(true, unimplemented),
  },
  {
    method: "POST",
    path: `${ONTOLOGY}/versions/{versionId}/subgraphs:propose`,
    handle: planRoute(true, unimplemented),
  },
  {
    method: "POST",
    path: `${ONTOLOGY}/plans`,
    handle: planRoute(true, unimplemented),
  },
  {
    method: "GET",
    path: `${ONTOLOGY}/plans/{planId}`,
    handle: planRoute(false, noPlan),
  },
  {
    method: "PATCH",
    path: `${ONTOLOGY}/plans/{planId}`,
    handle: planRoute(true, noPlan),
  },
  {
    method: "POST",
    path: `${ONTOLOGY}/plans/{planId}:run`,
    handle: planRoute(true, noPlan),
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
      return ok({
        suggest: "ONTOLOGY_PLAN_SUGGESTION_ONE_DRAFT",
        reason: "",
      } satisfies PlanAdvice);
    },
  },
];
