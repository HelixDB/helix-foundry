import type {
  CreateOntologyRequest,
  FoundryOntology,
  ListOntologiesResponse,
  OntologyResponse,
} from "../../src/shared/wfe";
import {
  fail,
  id,
  now,
  ok,
  type MockReply,
  type MockGrantee,
  type MockGranteeLoad,
  type MockRequest,
  type MockRoute,
} from "../http";
import {
  config,
  isReply,
  membership,
  onReset,
  type Membership,
} from "../state";
import { liveTenant } from "./databases";
import { livePlanOf } from "./ontology-plans";
import { documentCount } from "./documents";
import { ontologyDeleted, ontologyLoads } from "./loads";
import {
  currentVersionOf,
  splitSubgraphsOn,
  versionSubgraphs,
} from "./ontology";
import { manages } from "./workspaces";

// A workspace's ontologies, as the backend's foundry_ontologies table
// holds them: each bound to one live database (a tenant) of the workspace,
// one ontology per database. Deleting one soft-deletes Foundry's rows and
// deletes its loads from the database (./loads.ts); the database's other
// data stays. Acme starts with "Customer contracts" on its Production
// project's contracts database, "Sales graph" (its people, enriched) on
// sales, and "Renewals" on its subscriptions database, older, whose current
// version reads the General document set too.

export type StoredOntology = {
  id: string;
  workspaceId: string;
  name: string;
  projectId: string;
  tenantId: string;
  databaseName: string;
  clientToken: string;
  createdAt: string;
  deletedAt: string | null;
};

const state = { ontologies: [] as StoredOntology[] };
// `{"ontologyDatabaseHidden": true}` answers as the WFE does a member who
// can't read the database's project: no project, tenant or database name.
// `{"queryLimit": {requestsPerSecond, burst}}` is every database's read limit
// (QUERY_LIMIT until set), and null leaves it out, as the WFE does one it
// doesn't know.
const knobs = config as typeof config & {
  ontologyDatabaseHidden?: boolean;
  queryLimit?: FoundryOntology["queryLimit"] | null;
};
const QUERY_LIMIT = { requestsPerSecond: 5, burst: 10 };
export const SEED_ONTOLOGY = "ont_acme_contracts",
  SALES_ONTOLOGY = "ont_acme_sales",
  RENEWALS = "ont_acme_renewals";
onReset(() => {
  delete knobs.ontologyDatabaseHidden;
  delete knobs.queryLimit;
  state.ontologies = [
    {
      id: SEED_ONTOLOGY,
      workspaceId: "ws_acme",
      name: "Customer contracts",
      projectId: "prj_acme_prod",
      tenantId: "ten_acme_contracts",
      databaseName: "contracts",
      clientToken: "seed",
      createdAt: "2026-10-02T09:30:00.000Z",
      deletedAt: null,
    },
    {
      id: SALES_ONTOLOGY,
      workspaceId: "ws_acme",
      name: "Sales graph",
      projectId: "prj_acme_prod",
      tenantId: "ten_acme_sales",
      databaseName: "sales",
      clientToken: "seed-sales",
      createdAt: "2026-10-01T09:30:00.000Z",
      deletedAt: null,
    },
    {
      id: RENEWALS,
      workspaceId: "ws_acme",
      name: "Renewals",
      projectId: "prj_acme_prod",
      tenantId: "ten_acme_subscriptions",
      databaseName: "subscriptions",
      clientToken: "seed-renewals",
      createdAt: "2026-09-28T09:30:00.000Z",
      deletedAt: null,
    },
  ];
});

/** Adds a fixture's ontology, for seeds that span areas (../fixtures/subgraphs.ts). */
export function seedOntology(o: StoredOntology) {
  state.ontologies.push(o);
}

/** A live ontology by id, for other mocks. */
export const ontologyById = (ontologyId: string) =>
  state.ontologies.find((o) => o.id === ontologyId && !o.deletedAt);
/** A workspace's live ontologies, newest first, for other mocks. */
export const workspaceOntologies = (workspaceId: string) =>
  state.ontologies
    .filter((o) => o.workspaceId === workspaceId && !o.deletedAt)
    .sort(
      (a, b) =>
        b.createdAt.localeCompare(a.createdAt) || b.id.localeCompare(a.id),
    );

/**
 * The caller's membership and the live ontology a request under
 * .../ontologies/{ontologyId} names, or the WFE's refusal. `manage` asks for
 * owner or admin (workspace.ontology.manage).
 */
export function ontologyOf(
  req: MockRequest,
  manage = false,
): { m: Membership; o: StoredOntology } | MockReply {
  const m = membership(req.params.workspaceId!, req.principal.user.id);
  if (isReply(m)) return m;
  if (manage && !manages(m))
    return fail("PERMISSION_DENIED", "permission denied");
  const o = state.ontologies.find(
    (x) =>
      x.id === req.params.ontologyId &&
      x.workspaceId === m.workspaceId &&
      !x.deletedAt,
  );
  return o ? { m, o } : fail("NOT_FOUND", "ontology not found");
}
export const isScope = (
  x: { m: Membership; o: StoredOntology } | MockReply,
): x is { m: Membership; o: StoredOntology } => "o" in x;

const toOntology = (o: StoredOntology): FoundryOntology => ({
  id: o.id,
  name: o.name,
  ...(knobs.ontologyDatabaseHidden
    ? { projectId: "", tenantId: "", databaseName: "" }
    : {
        projectId: o.projectId,
        tenantId: o.tenantId,
        databaseName: o.databaseName,
        ...(knobs.queryLimit === null
          ? {}
          : { queryLimit: knobs.queryLimit ?? QUERY_LIMIT }),
      }),
  currentVersionId: currentVersionOf(o.id) || "",
  // Its current version's subgraphs: none for one that declares none.
  subgraphs: versionSubgraphs(o.id, currentVersionOf(o.id) || ""),
  // Whether its questions may choose where they read: the deployment's
  // flag, on every ontology as the WFE's builders set it.
  ...(splitSubgraphsOn() ? { subgraphScopes: true } : {}),
  // Its live subgraph plan, only while it has one.
  ...(livePlanOf(o.id) ? { livePlan: livePlanOf(o.id) } : {}),
  createdAt: o.createdAt,
  ...(o.deletedAt ? {} : ontologyLoads(o.id)),
  counts: { documents: documentCount(o.workspaceId, o.id) },
});

/**
 * An ontology as a grantee sees it (./access.ts): its name and the load its
 * grants hold, without its database, versions, jobs or counts. One who holds
 * the whole load is told the subgraphs of the version it is read at; one
 * who holds part of it only those its subgraph grants give anything of
 * (granteeVersionSubgraphs), since a subgraph's name and description may be of
 * what is withheld: none with source grants alone.
 */
const granteeOntology = (
  o: StoredOntology,
  grantee: MockGrantee,
  load: MockGranteeLoad | undefined,
): FoundryOntology => {
  const told = new Set(load?.partial ? grantee.subgraphs(o.id) : []),
    subgraphs = load
      ? versionSubgraphs(o.id, load.versionId).filter(
          (sg) => !load.partial || told.has(sg.name || ""),
        )
      : [];
  return {
    id: o.id,
    name: o.name,
    createdAt: o.createdAt,
    currentLoad: ontologyLoads(o.id).currentLoad,
    ...(load?.partial ? { partialAccess: true } : {}),
    ...(subgraphs.length ? { subgraphs } : {}),
    ...(splitSubgraphsOn() ? { subgraphScopes: true } : {}),
  };
};

const BASE = "/v1/workspaces/{workspaceId}/foundry/ontologies" as const;
const PAGE = 50;

export const ontologiesRoutes: MockRoute[] = [
  {
    method: "GET",
    path: BASE,
    handle: ({ params, query, principal: { user }, grantee }) => {
      const m = membership(params.workspaceId!, user.id);
      if (isReply(m)) return m;
      // A grantee's: those its grants cover, all on one page.
      if (grantee)
        return ok({
          ontologies: workspaceOntologies(m.workspaceId)
            .filter((o) => grantee.covered.has(o.id))
            .map((o) => granteeOntology(o, grantee, grantee.covered.get(o.id))),
          nextPageToken: "",
        } satisfies ListOntologiesResponse);
      const all = workspaceOntologies(m.workspaceId);
      const from = Number(query.get("pageToken") || 0) || 0;
      return ok({
        ontologies: all.slice(from, from + PAGE).map(toOntology),
        nextPageToken: from + PAGE < all.length ? String(from + PAGE) : "",
        subgraphPlans: splitSubgraphsOn(),
      } satisfies ListOntologiesResponse);
    },
  },
  {
    method: "POST",
    path: BASE,
    handle: ({ params, body, principal: { user } }) => {
      const m = membership(params.workspaceId!, user.id);
      if (isReply(m)) return m;
      if (!manages(m)) return fail("PERMISSION_DENIED", "permission denied");
      const req = (body || {}) as Partial<CreateOntologyRequest>;
      const name = (req.name || "").trim(),
        clientToken = req.clientToken || "";
      if (!name || [...name].length > 100)
        return fail("INVALID_ARGUMENT", "name must be 1 to 100 characters");
      if (!clientToken || clientToken.length > 128)
        return fail(
          "INVALID_ARGUMENT",
          "clientToken must be 1 to 128 characters",
        );
      const again = state.ontologies.find(
        (o) => o.workspaceId === m.workspaceId && o.clientToken === clientToken,
      );
      if (again) return ok({ ontology: toOntology(again) });
      const t = liveTenant(m.workspaceId, req.tenantId || "");
      if (!t) return fail("NOT_FOUND", "tenant not found");
      const bound = state.ontologies.find(
        (o) => o.tenantId === t.id && !o.deletedAt,
      );
      if (bound)
        return fail(
          "ALREADY_EXISTS",
          "another ontology already uses this database; choose or create another",
        );
      const o: StoredOntology = {
        id: id("ont"),
        workspaceId: m.workspaceId,
        name,
        projectId: t.projectId,
        tenantId: t.id,
        databaseName: t.name,
        clientToken,
        createdAt: now(),
        deletedAt: null,
      };
      state.ontologies.push(o);
      return ok({ ontology: toOntology(o) } satisfies OntologyResponse);
    },
  },
  {
    method: "GET",
    path: `${BASE}/{ontologyId}`,
    handle: (req) => {
      const s = ontologyOf(req);
      if (!isScope(s)) return s;
      return ok({
        ontology: req.grantee
          ? granteeOntology(s.o, req.grantee, req.grantee.load)
          : toOntology(s.o),
      } satisfies OntologyResponse);
    },
  },
  {
    method: "DELETE",
    path: `${BASE}/{ontologyId}`,
    handle: (req) => {
      const s = ontologyOf(req, true);
      if (!isScope(s)) return s;
      // Its live job stops and its loads leave the database; the
      // database's other data stays.
      ontologyDeleted(s.o.id);
      s.o.deletedAt = now();
      return ok({ ontology: toOntology(s.o) } satisfies OntologyResponse);
    },
  },
];
