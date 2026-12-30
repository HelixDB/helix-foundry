import { readFileSync } from "node:fs";
import { describe, expect, it } from "vitest";
import {
  allowedMethods,
  findPapiRoute,
  papiRoutes,
} from "@/server/papi-allowlist";
import { matchTemplate } from "@/shared/route-template";
import { routes as mockRoutes } from "../../mock/routes";

type Paths = Record<string, Record<string, unknown>>;
const read = (name: string) =>
  (
    JSON.parse(
      readFileSync(new URL(`../../contract/${name}`, import.meta.url), "utf8"),
    ) as { paths: Paths }
  ).paths;
// Foundry's own routes are FoundryService's; the rest are the WFE's. A path
// is in one contract or the other, never both.
const foundry = read("foundry.swagger.json");
const wfe = read("wfe.swagger.json");
const swagger = { paths: { ...wfe, ...foundry } as Paths };
// A standalone install's own directory, which serves a team build's people
// routes at the WFE's paths.
const directory = read("directory.swagger.json");

describe("papi allowlist", () => {
  it.each(papiRoutes.map((r) => [r.method, r.path] as const))(
    "%s %s is a WFE or Foundry route",
    (method, path) => {
      expect(swagger.paths[path], path).toBeDefined();
      expect(Object.keys(swagger.paths[path]!)).toContain(method.toLowerCase());
    },
  );

  it("finds each path in one contract", () => {
    const both = Object.keys(foundry).filter((p) => p in wfe);
    expect(both).toEqual([]);
    for (const p of Object.keys(foundry))
      expect(p, p).toMatch(
        /^\/v1\/(foundry\/|foundry$|workspaces\/\{workspaceId\}\/foundry(\/|$))/,
      );
  });

  // scripts/trim-wfe-contract.mjs keeps the rest of hosted Helix's API out.
  it("vendors only the WFE routes and methods the site calls", () => {
    const allowed = new Set(
      [...papiRoutes, ...mockRoutes].map((r) => `${r.method} ${r.path}`),
    );
    for (const [path, methods] of Object.entries(wfe))
      for (const m of Object.keys(methods))
        expect(allowed, `${m} ${path}`).toContain(`${m.toUpperCase()} ${path}`);
  });

  it("lists each route once", () => {
    const keys = papiRoutes.map((r) => `${r.method} ${r.path}`);
    expect(new Set(keys).size).toBe(keys.length);
  });

  it("never lets the site reach sign-in or SSO", () => {
    for (const r of papiRoutes) {
      expect(r.path).not.toMatch(/^\/v1\/auth\//);
      expect(r.path).not.toMatch(/\/sso/);
      expect(r.path).not.toMatch(/\/report-keys/);
    }
  });

  // Members: role changes, removal and pending invitations, nothing of
  // members' own invitations or SSO.
  it("reaches members and invitations only as Settings › Members does", () => {
    expect(
      papiRoutes
        .filter((r) =>
          /^\/v1\/workspaces\/\{workspaceId\}\/(members|invitations)(\/|:|$)/.test(
            r.path,
          ),
        )
        .map((r) => `${r.method} ${r.path}`)
        .sort(),
    ).toEqual([
      "DELETE /v1/workspaces/{workspaceId}/invitations/{invitationId}",
      "DELETE /v1/workspaces/{workspaceId}/members/{userId}",
      "GET /v1/workspaces/{workspaceId}/invitations",
      "GET /v1/workspaces/{workspaceId}/members",
      "PATCH /v1/workspaces/{workspaceId}/members/{userId}",
      "POST /v1/workspaces/{workspaceId}/invitations/{invitationId}:resend",
      "POST /v1/workspaces/{workspaceId}/members:invite",
    ]);
  });

  // Agents' keys are listed, made and revoked to grant them sources; their
  // project grants (read by id, changed) stay in the dashboard.
  it("reaches service credentials only to list, make and revoke them", () => {
    expect(
      papiRoutes
        .filter((r) => r.path.includes("/service-credentials"))
        .map((r) => `${r.method} ${r.path}`)
        .sort(),
    ).toEqual([
      "DELETE /v1/workspaces/{workspaceId}/service-credentials/{id}",
      "GET /v1/workspaces/{workspaceId}/service-credentials",
      "POST /v1/workspaces/{workspaceId}/service-credentials",
    ]);
  });

  // Proposed, written, run and verified through the Ontology area; never
  // deleted, and nothing lists a workspace's plans.
  it("reaches subgraph plans through their eight routes", () => {
    const O = "/v1/workspaces/{workspaceId}/foundry/ontologies/{ontologyId}";
    expect(
      papiRoutes
        .filter((r) => /\/plans|subgraphs[/:]|ontology-plans/.test(r.path))
        .map((r) => `${r.area} ${r.method} ${r.path}`)
        .sort(),
    ).toEqual(
      [
        `GET ${O}/plans/{planId}`,
        `PATCH ${O}/plans/{planId}`,
        `POST ${O}/plans`,
        `POST ${O}/plans/{planId}:run`,
        `POST ${O}/plans:propose`,
        `POST ${O}/versions/{versionId}/subgraphs/{name}:verify`,
        `POST ${O}/versions/{versionId}/subgraphs:propose`,
        "POST /v1/workspaces/{workspaceId}/foundry/ontology-plans:advise",
      ]
        .map((r) => `ontology ${r}`)
        .sort(),
    );
    const plan = "/v1/workspaces/ws_1/foundry/ontologies/ont_1/plans/pln_1";
    expect(allowedMethods(plan)).toEqual(["GET", "PATCH"]);
    expect(findPapiRoute("POST", `${plan}:run`)?.path).toBe(
      `${O}/plans/{planId}:run`,
    );
    for (const path of [`${plan}:delete`, `${plan}/steps`, `${plan}:run/x`])
      expect(findPapiRoute("POST", path), path).toBeUndefined();
    const verify = findPapiRoute(
      "POST",
      "/v1/workspaces/ws_1/foundry/ontologies/ont_1/versions/ver_1/subgraphs/sales:verify",
    );
    expect(
      verify &&
        matchTemplate(
          verify.compiled,
          "/v1/workspaces/ws_1/foundry/ontologies/ont_1/versions/ver_1/subgraphs/sales:verify",
        ),
    ).toEqual({
      workspaceId: "ws_1",
      ontologyId: "ont_1",
      versionId: "ver_1",
      name: "sales",
    });
    expect(findPapiRoute("DELETE", plan)).toBeUndefined();
    expect(
      findPapiRoute(
        "GET",
        "/v1/workspaces/ws_1/foundry/ontologies/ont_1/plans",
      ),
    ).toBeUndefined();
  });

  // Reloading subgraphs of the current load in place: one POST on a load.
  it("reaches subgraph reloads through one route", () => {
    const O = "/v1/workspaces/{workspaceId}/foundry/ontologies/{ontologyId}";
    expect(
      papiRoutes
        .filter((r) => r.path.endsWith(":reload"))
        .map((r) => `${r.area} ${r.method} ${r.path}`),
    ).toEqual([`ontology POST ${O}/loads/{id}:reload`]);
    const load = "/v1/workspaces/ws_1/foundry/ontologies/ont_1/loads/load_1";
    expect(findPapiRoute("POST", `${load}:reload`)?.path).toBe(
      `${O}/loads/{id}:reload`,
    );
    expect(findPapiRoute("GET", `${load}:reload`)).toBeUndefined();
    expect(findPapiRoute("POST", `${load}/x:reload`)).toBeUndefined();
  });

  // Continuing a load that failed or stopped at its budget: one POST on it.
  it("reaches a load's continue through one route", () => {
    const O = "/v1/workspaces/{workspaceId}/foundry/ontologies/{ontologyId}";
    const load = "/v1/workspaces/ws_1/foundry/ontologies/ont_1/loads/load_1";
    expect(findPapiRoute("POST", `${load}:retry`)?.path).toBe(
      `${O}/loads/{id}:retry`,
    );
    expect(findPapiRoute("GET", `${load}:retry`)).toBeUndefined();
  });

  it("matches one segment per parameter and nothing else", () => {
    expect(findPapiRoute("GET", "/v1/whoami")?.path).toBe("/v1/whoami");
    expect(findPapiRoute("get", "/v1/workspaces/ws_1")?.path).toBe(
      "/v1/workspaces/{id}",
    );
    for (const path of [
      "/v1/whoami/",
      "/v1/whoamix",
      "/v1/workspaces/ws_1/members/u_1",
      "/v1/workspaces/a/b",
      "/v1/workspaces/..",
      "/v1/workspaces/.",
      "/v1/workspaces/ws_1:delete",
      "/v1/clusters",
      "/v1/databases:query-write",
      "/v1/auth/login:start",
      "/api/workspaces",
    ])
      expect(findPapiRoute("GET", path), path).toBeUndefined();
    expect(findPapiRoute("DELETE", "/v1/workspaces/ws_1")).toBeUndefined();
  });

  it("names the methods a path allows", () => {
    expect(allowedMethods("/v1/workspaces")).toEqual(["GET", "POST"]);
    expect(allowedMethods("/v1/workspaces/ws_1")).toEqual(["GET"]);
    expect(allowedMethods("/v1/clusters")).toEqual([]);
  });

  it("is served by the mock, route for route", () => {
    const mock = new Set(mockRoutes.map((r) => `${r.method} ${r.path}`));
    for (const r of papiRoutes)
      expect(mock.has(`${r.method} ${r.path}`), `${r.method} ${r.path}`).toBe(
        true,
      );
  });

  it("mocks only WFE and Foundry routes", () => {
    for (const r of mockRoutes)
      expect(
        Object.keys(swagger.paths[r.path] || {}),
        `${r.method} ${r.path}`,
      ).toContain(r.method.toLowerCase());
  });
});

// A team build takes the same allowlist: its install's directory serves the
// people routes the Members page calls there, every one but :resend (a team
// install sends no email).
describe("a team build's people routes", () => {
  it("are the install directory's too", () => {
    const people = papiRoutes.filter(
      (r) =>
        /^\/v1\/workspaces\/\{workspaceId\}\/(members|invitations)(\/|:|$)/.test(
          r.path,
        ) && !r.path.endsWith(":resend"),
    );
    expect(people).toHaveLength(6);
    for (const r of people)
      expect(
        Object.keys(directory[r.path] || {}),
        `${r.method} ${r.path}`,
      ).toContain(r.method.toLowerCase());
  });

  it("takes role changes and removal as the hosted site does", () => {
    const remove = "/v1/workspaces/ws_1/members/usr_1";
    expect(findPapiRoute("DELETE", remove)?.path).toBe(
      "/v1/workspaces/{workspaceId}/members/{userId}",
    );
    expect(findPapiRoute("GET", remove)).toBeUndefined();
    expect(allowedMethods(remove)).toEqual(["DELETE", "PATCH"]);
    expect(
      findPapiRoute("POST", "/v1/workspaces/ws_1/invitations/inv_1:resend")
        ?.path,
    ).toBe("/v1/workspaces/{workspaceId}/invitations/{invitationId}:resend");
  });
});
