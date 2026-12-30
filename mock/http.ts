import type { HttpMethod, RouteTemplate } from "../src/shared/route-template";
import type { FoundryAccessTarget } from "../src/shared/wfe";
import type { Visibility } from "./graph/view";
import type { MockUser } from "./state";

// What a mock WFE route sees and returns. Routes are registered in
// mock/routes/index.ts; each area keeps its routes in a module of its own.

export type Principal = { user: MockUser; sessionId: string };

export type MockRequest = {
  method: HttpMethod;
  path: string;
  // The {params} of the route's template.
  params: Record<string, string>;
  query: URLSearchParams;
  // Parsed JSON body (camelCase, as the swagger names fields), or undefined.
  body: any;
  // The signed-in caller. Always set unless the route is `public`.
  principal: Principal;
  // Set when the caller reads only through source grants (./routes/access.ts
  // admitted it, as the backend's access check does): handlers answer only
  // what its grants cover.
  grantee?: MockGrantee;
};

/** A current load a grantee's grants hold: `partial` when only some of it. */
export type MockGranteeLoad = {
  loadId: string;
  versionId: string;
  partial: boolean;
};

/** The ontologies a principal is limited to, and when it last lost one. */
export type MockOntologyLimit = {
  ontologyIds: readonly string[];
  narrowedAt: string;
};

/**
 * A caller admitted only through source grants, as the backend's
 * access.Grantee: who it is (a principal key, "KIND_USER:usr_eve"), the
 * current loads its grants hold any of by ontology, the one an ontology's
 * route was admitted on, whether its grants read a document (Grants.Reads:
 * its set is given, and its connector's source, when that reports its
 * permissions, shares its item with the grantee), whether a load they hold
 * holds a document they read (of `ontologyId`'s, or any), what they hold of
 * an ontology's current load, for the agent, and whether they still hold
 * what an answer read (Grants.Keeps); and the ontologies it is limited to.
 */
export type MockGrantee = {
  principal: string;
  // The targets its grants give now, and whether they give at least every
  // one of `targets` (Grants.Holds): a restricted member's Founder thread
  // reads only while they hold every target it ran under.
  targets: readonly FoundryAccessTarget[];
  holdsAll: (targets: readonly FoundryAccessTarget[]) => boolean;
  // The channels its sources share with it now (Grants.VisibleItems), and
  // whether every one of `items` still is (Grants.SeesItems): a thread is
  // theirs only while each channel it ran under is.
  items: () => { connectorId: string; item: string }[];
  seesItems: (
    items: readonly { connectorId: string; item: string }[],
  ) => boolean;
  covered: Map<string, MockGranteeLoad>;
  // Its ontology limit, when it has one (access.OntologyLimit); `covered`
  // names no other ontology.
  limit?: MockOntologyLimit;
  load?: MockGranteeLoad;
  reads: (documentId: string) => boolean;
  holds: (documentId: string, ontologyId?: string) => boolean;
  visibility: (ontologyId: string) => Visibility;
  // The subgraphs of an ontology its subgraph grants (its own and its
  // teams') give anything of now: those it is told of while it holds part
  // of the ontology's load (granteeVersionSubgraphs).
  subgraphs: (ontologyId: string) => string[];
  // The part of the admitted ontology's load it holds, to keep with a
  // question; whether its grants still hold such a part.
  seen: (ontologyId: string) => MockSeen;
  stillSees: (seen: MockSeen) => boolean;
};

/**
 * What a grantee held of a load when it read it (access.Inputs), and the
 * channels its documents were of (access.Part.Items).
 */
export type MockSeen = {
  tables: { connectorId: string; table: string }[];
  sets: { setId: string; connectorId: string }[];
  // The sets of the documents the value decisions it read came from
  // (access.Part.DecisionSets): its answer carries those values.
  decisionSets: { setId: string; connectorId: string }[];
  enrichment: boolean;
  uncoverable: boolean;
  items: { connectorId: string; item: string }[];
};

export type MockReply = {
  status: number;
  body?: unknown;
  headers?: Record<string, string>;
};

export type MockRoute = {
  method: HttpMethod;
  // Written exactly as in contract/wfe.swagger.json or contract/foundry.swagger.json.
  path: RouteTemplate;
  // No bearer token needed (sign-in endpoints only).
  public?: boolean;
  handle: (req: MockRequest) => MockReply | Promise<MockReply>;
};

export const ok = (body: unknown = {}): MockReply => ({ status: 200, body });

// gRPC status codes and how grpc-gateway maps them to HTTP.
const grpc = {
  INVALID_ARGUMENT: [3, 400],
  NOT_FOUND: [5, 404],
  ALREADY_EXISTS: [6, 409],
  PERMISSION_DENIED: [7, 403],
  RESOURCE_EXHAUSTED: [8, 429],
  FAILED_PRECONDITION: [9, 400],
  UNIMPLEMENTED: [12, 501],
  INTERNAL: [13, 500],
  UNAVAILABLE: [14, 503],
  UNAUTHENTICATED: [16, 401],
} as const;
export type GrpcCode = keyof typeof grpc;

/** A WFE error: { code, message, details } with grpc-gateway's HTTP status. */
export function fail(code: GrpcCode, message: string): MockReply {
  const [number, status] = grpc[code];
  return { status, body: { code: number, message, details: [] } };
}

export const now = () => new Date().toISOString();

let counter = 0;
/** A fresh ID with a readable prefix, e.g. id("ws") → "ws_01k…". */
export function id(prefix: string) {
  counter += 1;
  return `${prefix}_${Date.now().toString(36)}${counter.toString(36).padStart(4, "0")}`;
}
