import {
  afterEach,
  beforeAll,
  beforeEach,
  describe,
  expect,
  it,
  vi,
} from "vitest";
import type { HttpMethod } from "@/shared/route-template";
import { compileTemplate, matchTemplate } from "@/shared/route-template";
import type * as wfe from "@/shared/wfe";
import type { MockReply } from "../../mock/http";
import { routes } from "../../mock/routes";
import { setFoundryPlan } from "../../mock/routes/billing";
import { config, db, resetState } from "../../mock/state";
import {
  AREAS_ONTOLOGY,
  AREAS_SPLIT,
  seedSubgraphFixture,
} from "../../mock/fixtures/subgraphs";

// The mock's audit log behaves as the backend's ListFoundryAuditEvents and
// ExportFoundryAuditEvents (backend/server/api/audit_list.go over
// backend/store/foundry_audit.go): owners and admins only, single-value
// filters, free text, keyset pages whose token carries the filter, a scan
// window that stops a filtered page short, Free's 30 days and Pro-only
// export, and the changes it records as they happen.

const compiled = routes.map((r) => ({ ...r, c: compileTemplate(r.path) }));
async function call(
  method: HttpMethod,
  path: string,
  body?: unknown,
  userId = "usr_ada",
): Promise<MockReply & { body: any }> {
  const url = new URL(path, "http://mock");
  for (const r of compiled) {
    const params = r.method === method && matchTemplate(r.c, url.pathname);
    if (!params) continue;
    return (await r.handle({
      method,
      path: url.pathname,
      params,
      query: url.searchParams,
      body,
      principal: { user: db.users.get(userId)!, sessionId: "s" },
    })) as MockReply & { body: any };
  }
  throw new Error(`no mock route for ${method} ${path}`);
}

const W = "/v1/workspaces/ws_acme/foundry";
type Page = wfe.ListFoundryAuditEventsResponse;
const list = async (
  params: Record<string, string | string[]> = {},
  userId = "usr_ada",
  route = "audit-events",
) => {
  const q = new URLSearchParams();
  for (const [k, v] of Object.entries(params))
    for (const one of [v].flat()) q.append(k, one);
  return call("GET", `${W}/${route}?${q}`, undefined, userId);
};
/** Every event of a filter, following its pages (and scan windows). */
async function all(params: Record<string, string | string[]> = {}) {
  const out: wfe.FoundryAuditEvent[] = [];
  let pageToken = "",
    pages = 0;
  do {
    const r = await list({ ...params, ...(pageToken ? { pageToken } : {}) });
    expect(r.status, JSON.stringify(r.body)).toBe(200);
    const page = r.body as Page;
    out.push(...(page.events ?? []));
    pageToken = page.nextPageToken ?? "";
    expect(++pages).toBeLessThan(500);
  } while (pageToken);
  return out;
}
const reason = (r: MockReply & { body: any }) => r.body.details?.[0]?.reason;
const DAY = 86_400_000;

beforeEach(() => {
  vi.useFakeTimers({ toFake: ["Date"] });
  vi.setSystemTime(new Date("2026-11-14T12:00:00Z"));
  resetState();
});
afterEach(() => {
  vi.useRealTimers();
  vi.unstubAllEnvs();
});

describe("mock audit log", () => {
  it("serves Acme's seed newest first, 50 a page", async () => {
    const first = (await list()).body as Page;
    expect(first.events).toHaveLength(50);
    expect(first.nextPageToken).toBeTruthy();
    expect(first.historyStartsAt).toBeUndefined();
    const events = await all();
    // Hosted, the project and database a local directory made are Helix's
    // (LOCAL_ONLY), and the WFE alone updates a key (HOSTED_ONLY).
    expect(events).toHaveLength(95);
    const actions = new Set(events.map((e) => e.action));
    for (const a of [
      "FOUNDRY_AUDIT_ACTION_MEMBER_INVITED",
      "FOUNDRY_AUDIT_ACTION_MEMBER_REMOVED",
      "FOUNDRY_AUDIT_ACTION_MEMBER_ROLE_CHANGED",
      "FOUNDRY_AUDIT_ACTION_AGENT_KEY_CREATED",
      "FOUNDRY_AUDIT_ACTION_AGENT_KEY_UPDATED",
      "FOUNDRY_AUDIT_ACTION_AGENT_KEY_REVOKED",
    ] as const)
      expect(actions).toContain(a);
    expect(actions).not.toContain("FOUNDRY_AUDIT_ACTION_PROJECT_CREATED");
    expect(actions).not.toContain("FOUNDRY_AUDIT_ACTION_DATABASE_CREATED");
    const ids = events.map((e) => e.id);
    expect(ids).toEqual([...ids].sort().reverse());
    expect(new Set(ids).size).toBe(ids.length);
    for (const e of events) expect(e.id).toMatch(/^[0-9A-HJKMNP-TV-Z]{26}$/);
    const times = events.map((e) => Date.parse(e.time!));
    expect(Math.min(...times)).toBeGreaterThan(Date.now() - 61 * DAY);
    // Every area but the directory's, every actor kind and source shows.
    expect(new Set(events.map((e) => e.area))).toEqual(
      new Set([
        "FOUNDRY_AUDIT_AREA_BILLING",
        "FOUNDRY_AUDIT_AREA_CONNECTORS",
        "FOUNDRY_AUDIT_AREA_DOCUMENTS",
        "FOUNDRY_AUDIT_AREA_ONTOLOGY",
        "FOUNDRY_AUDIT_AREA_REVIEWS",
        "FOUNDRY_AUDIT_AREA_ANALYST",
        "FOUNDRY_AUDIT_AREA_FOUNDER",
        "FOUNDRY_AUDIT_AREA_DASHBOARDS",
        "FOUNDRY_AUDIT_AREA_AUTOMATIONS",
        "FOUNDRY_AUDIT_AREA_WORKFLOWS",
        "FOUNDRY_AUDIT_AREA_ACCESS",
        "FOUNDRY_AUDIT_AREA_SLACK",
        "FOUNDRY_AUDIT_AREA_SETTINGS",
        "FOUNDRY_AUDIT_AREA_AUDIT",
      ]),
    );
    expect(new Set(events.map((e) => e.actor?.kind)).size).toBe(4);
    expect(new Set(events.map((e) => e.actor?.source)).size).toBe(7);
    // An action a newer backend wrote reads as UNSPECIFIED, never hidden.
    expect(
      events.filter((e) => e.action === "FOUNDRY_AUDIT_ACTION_UNSPECIFIED"),
    ).toHaveLength(1);
    const run = events.find(
      (e) => e.actor?.kind === "FOUNDRY_AUDIT_ACTOR_KIND_AUTOMATION",
    )!;
    expect(run.actor).toMatchObject({
      id: "aut_acme_digest",
      source: "FOUNDRY_AUDIT_SOURCE_AUTOMATION",
      onBehalfOfUserId: "usr_ada",
      automationRunId: expect.stringMatching(/^run_/),
    });
    const syncs = events.find(
      (e) => e.action === "FOUNDRY_AUDIT_ACTION_CONNECTOR_SYNCS_SCHEDULED",
    )!;
    expect(syncs).toMatchObject({
      actor: {
        kind: "FOUNDRY_AUDIT_ACTOR_KIND_SYSTEM",
        id: "scheduler",
        source: "FOUNDRY_AUDIT_SOURCE_WORKER",
      },
      count: 2,
      ids: ["conn_acme_stripe", "conn_acme_shop"],
    });
    // A workspace the caller isn't in is refused.
    expect(
      (await call("GET", "/v1/workspaces/ws_none/foundry/audit-events")).status,
    ).toBe(403);
  });

  it("is for owners and admins only", async () => {
    expect((await list({}, "usr_alan")).status).toBe(403);
    expect((await list({}, "usr_alan", "audit-events:export")).status).toBe(
      403,
    );
    // Eve reads through source grants: refused before the route.
    expect((await list({}, "usr_eve")).status).toBe(403);
    Object.assign(config, { alanRole: "WORKSPACE_ROLE_ADMIN" });
    expect((await list({}, "usr_alan")).status).toBe(200);
  });

  it("filters by one value of each", async () => {
    const access = await all({ area: "FOUNDRY_AUDIT_AREA_ACCESS" });
    expect(access.length).toBeGreaterThan(3);
    expect(access.every((e) => e.area === "FOUNDRY_AUDIT_AREA_ACCESS")).toBe(
      true,
    );
    const scheduler = await all({
      actorKind: "FOUNDRY_AUDIT_ACTOR_KIND_SYSTEM",
      actorId: "scheduler",
    });
    expect(scheduler).toHaveLength(16);
    expect(scheduler.every((e) => e.actor?.id === "scheduler")).toBe(true);
    const founder = await all({ source: "FOUNDRY_AUDIT_SOURCE_FOUNDER" });
    expect(founder.length).toBeGreaterThan(2);
    expect(
      founder.every((e) => e.actor?.source === "FOUNDRY_AUDIT_SOURCE_FOUNDER"),
    ).toBe(true);
    const stripe = await all({
      resourceType: "FOUNDRY_AUDIT_RESOURCE_TYPE_CONNECTOR",
      resourceId: "conn_acme_stripe",
    });
    expect(stripe.map((e) => e.action)).toEqual([
      "FOUNDRY_AUDIT_ACTION_CONNECTOR_UPDATED",
      "FOUNDRY_AUDIT_ACTION_CONNECTOR_ACCOUNT_BROKEN",
      "FOUNDRY_AUDIT_ACTION_CONNECTOR_SYNC_STARTED",
      "FOUNDRY_AUDIT_ACTION_CONNECTOR_CREATED",
    ]);
    const teams = await all({
      action: "FOUNDRY_AUDIT_ACTION_TEAM_CREATED",
      actorKind: "FOUNDRY_AUDIT_ACTOR_KIND_USER",
    });
    expect(teams.map((e) => e.resource?.name)).toEqual(["Finance"]);
    // Dates: the start is inclusive, the end exclusive.
    const week = await all({
      startTime: new Date(Date.now() - 7 * DAY).toISOString(),
      endTime: new Date(Date.now() - 2 * DAY).toISOString(),
    });
    expect(week.length).toBeGreaterThan(0);
    for (const e of week) {
      expect(Date.parse(e.time!)).toBeGreaterThanOrEqual(Date.now() - 7 * DAY);
      expect(Date.parse(e.time!)).toBeLessThan(Date.now() - 2 * DAY);
    }
  });

  it("searches names, ids, actions, workers and the actors the site names", async () => {
    const names = (events: wfe.FoundryAuditEvent[]) =>
      new Set(events.map((e) => e.resource?.name));
    // A name, ignoring case and accents.
    expect(names(await all({ query: "STRÏPE" }))).toEqual(new Set(["Stripe"]));
    // An exact resource id.
    expect(
      (await all({ query: "q_acme_renewals" })).map((e) => e.resource?.id),
    ).toEqual(["q_acme_renewals", "q_acme_renewals"]);
    // An action's label or key.
    const teams = await all({ query: "a team" });
    expect(new Set(teams.map((e) => e.action))).toEqual(
      new Set([
        "FOUNDRY_AUDIT_ACTION_TEAM_CREATED",
        "FOUNDRY_AUDIT_ACTION_TEAM_UPDATED",
      ]),
    );
    expect((await all({ query: "syncs scheduled" })).length).toBe(15);
    // A system worker's key, with spaces for its underscores.
    expect(
      (await all({ query: "agent hosts" })).map((e) => e.actor?.id),
    ).toEqual(["agent_hosts"]);
    // The actors the site resolved the text to, and those they acted for.
    const alan = await all({ query: "Alan", queryActorIds: ["usr_alan"] });
    expect(alan.length).toBeGreaterThan(3);
    for (const e of alan)
      expect(
        e.actor?.id === "usr_alan" ||
          e.actor?.onBehalfOfUserId === "usr_alan" ||
          !!e.resource?.name?.includes("alan"),
      ).toBe(true);
    // LIKE's wildcards are text.
    expect(await all({ query: "%%" })).toEqual([]);
  });

  it("refuses what the backend refuses", async () => {
    const invalid = async (params: Record<string, string | string[]>) =>
      expect((await list(params)).status, JSON.stringify(params)).toBe(400);
    await invalid({ actorId: "usr_ada" });
    await invalid({ resourceId: "conn_acme_stripe" });
    await invalid({ area: "FOUNDRY_AUDIT_AREA_NOPE" });
    await invalid({ action: "connector_created" });
    await invalid({ query: "a" });
    await invalid({ query: "x".repeat(101) });
    await invalid({ queryActorIds: ["usr_ada"] });
    await invalid({ query: "ab", queryActorIds: Array(51).fill("usr_ada") });
    await invalid({ query: "ab", queryActorIds: ["usr_ada", ""] });
    await invalid({ pageSize: "-1" });
    await invalid({ startTime: "yesterday" });
    await invalid({
      startTime: "2026-11-10T00:00:00Z",
      endTime: "2026-11-10T00:00:00Z",
    });
    await invalid({ pageToken: "not-a-token" });
    // A page token holds its filter.
    const first = (
      await list({ area: "FOUNDRY_AUDIT_AREA_ONTOLOGY", pageSize: "2" })
    ).body as Page;
    await invalid({
      area: "FOUNDRY_AUDIT_AREA_ACCESS",
      pageToken: first.nextPageToken!,
    });
    expect(
      (
        await list({
          area: "FOUNDRY_AUDIT_AREA_ONTOLOGY",
          pageToken: first.nextPageToken!,
        })
      ).status,
    ).toBe(200);
    // The same actor ids in another order, or repeated, are the same filter.
    const people = (
      await list({
        query: "Alan",
        queryActorIds: ["usr_grace", "usr_alan"],
        pageSize: "2",
      })
    ).body as Page;
    expect(
      (
        await list({
          query: "Alan",
          queryActorIds: ["usr_alan", "usr_grace", "usr_alan"],
          pageToken: people.nextPageToken!,
        })
      ).status,
    ).toBe(200);
  });

  it("stops a filtered page at its scan window, and searches on", async () => {
    Object.assign(config, { auditScanWindow: 10 });
    const r = (await list({ source: "FOUNDRY_AUDIT_SOURCE_SLACK" }))
      .body as Page;
    // The newest 10 events hold none of Slack's.
    expect(r.events).toEqual([]);
    expect(r.scannedTo).toBeTruthy();
    expect(r.nextPageToken).toBeTruthy();
    const slack = await all({ source: "FOUNDRY_AUDIT_SOURCE_SLACK" });
    expect(slack.map((e) => e.resource?.id)).toEqual([
      "q_acme_slack",
      "thr_acme_slack",
    ]);
    // An unfiltered page reads no window.
    expect(((await list()).body as Page).events).toHaveLength(50);
  });

  it("pages every filter as one read would, whatever the window", async () => {
    const filters: Record<string, string | string[]>[] = [
      {},
      { area: "FOUNDRY_AUDIT_AREA_ONTOLOGY" },
      { actorKind: "FOUNDRY_AUDIT_ACTOR_KIND_USER" },
      { actorKind: "FOUNDRY_AUDIT_ACTOR_KIND_USER", actorId: "usr_ada" },
      {
        source: "FOUNDRY_AUDIT_SOURCE_APP",
        area: "FOUNDRY_AUDIT_AREA_CONNECTORS",
      },
      { resourceType: "FOUNDRY_AUDIT_RESOURCE_TYPE_LOAD" },
      { query: "load", queryActorIds: ["usr_alan"] },
    ];
    for (const f of filters) {
      const whole = await all({ ...f, pageSize: "100" });
      for (const [window, pageSize] of [
        [3, 1],
        [7, 3],
        [50, 4],
      ] as const) {
        Object.assign(config, { auditScanWindow: window });
        const paged = await all({ ...f, pageSize: String(pageSize) });
        expect(
          paged.map((e) => e.id),
          JSON.stringify(f),
        ).toEqual(whole.map((e) => e.id));
      }
      Object.assign(config, { auditScanWindow: undefined });
    }
  });

  it("shows Free the last 30 days and refuses it an export", async () => {
    setFoundryPlan("ws_acme", "FOUNDRY_TIER_FREE");
    const page = (await list()).body as Page;
    expect(Date.parse(page.historyStartsAt!)).toBe(Date.now() - 30 * DAY);
    const events = await all({ startTime: "2026-01-01T00:00:00Z" });
    expect(events.length).toBeGreaterThan(10);
    for (const e of events)
      expect(Date.parse(e.time!)).toBeGreaterThanOrEqual(Date.now() - 30 * DAY);
    const refused = await list({}, "usr_ada", "audit-events:export");
    expect(refused.status).toBe(400);
    expect(reason(refused)).toBe("FOUNDRY_PRO_REQUIRED");
  });

  it("exports up to a minute ago, recording its first page", async () => {
    const exported = (
      await list(
        { area: "FOUNDRY_AUDIT_AREA_ACCESS", pageSize: "2" },
        "usr_ada",
        "audit-events:export",
      )
    ).body as Page;
    expect(exported.events).toHaveLength(2);
    // Its own record is the log's newest, and too new for an export.
    const [newest] = ((await list()).body as Page).events!;
    expect(newest).toMatchObject({
      action: "FOUNDRY_AUDIT_ACTION_AUDIT_LOG_EXPORTED",
      area: "FOUNDRY_AUDIT_AREA_AUDIT",
      actor: { id: "usr_ada", source: "FOUNDRY_AUDIT_SOURCE_APP" },
      resource: {
        type: "FOUNDRY_AUDIT_RESOURCE_TYPE_WORKSPACE",
        id: "ws_acme",
      },
      fields: { area: "FOUNDRY_AUDIT_AREA_ACCESS" },
    });
    const next = await list(
      {
        area: "FOUNDRY_AUDIT_AREA_ACCESS",
        pageSize: "2",
        pageToken: exported.nextPageToken!,
      },
      "usr_ada",
      "audit-events:export",
    );
    expect(next.status).toBe(200);
    const again = (
      await list(
        { action: "FOUNDRY_AUDIT_ACTION_AUDIT_LOG_EXPORTED" },
        "usr_ada",
        "audit-events:export",
      )
    ).body as Page;
    expect(again.events).toHaveLength(1); // the seed's: this test's two are too new
    vi.setSystemTime(Date.now() + 61_000);
    expect(
      (await all({ action: "FOUNDRY_AUDIT_ACTION_AUDIT_LOG_EXPORTED" })).length,
    ).toBe(3);
  });

  it("records the site's changes as they happen", async () => {
    const team = await call("POST", `${W}/access/teams`, {
      name: "Ops",
      memberUserIds: ["usr_ada", "usr_alan"],
    });
    expect(team.status).toBe(200);
    let [newest] = ((await list()).body as Page).events!;
    expect(newest).toMatchObject({
      action: "FOUNDRY_AUDIT_ACTION_TEAM_CREATED",
      area: "FOUNDRY_AUDIT_AREA_ACCESS",
      actor: {
        kind: "FOUNDRY_AUDIT_ACTOR_KIND_USER",
        id: "usr_ada",
        source: "FOUNDRY_AUDIT_SOURCE_APP",
      },
      resource: { id: team.body.team.id, name: "Ops" },
      count: 2,
    });
    // A deleted connection keeps the name it had.
    expect(
      (await call("DELETE", `${W}/connectors/conn_acme_shop`)).status,
    ).toBe(200);
    [newest] = ((await list()).body as Page).events!;
    expect(newest).toMatchObject({
      action: "FOUNDRY_AUDIT_ACTION_CONNECTOR_DELETED",
      resource: { id: "conn_acme_shop", name: "Shop database" },
    });
    // A refused change records nothing.
    expect(
      (await call("POST", `${W}/access/teams`, { name: "Ops" }, "usr_alan"))
        .status,
    ).toBe(403);
    expect(((await list()).body as Page).events![0]!.id).toBe(newest!.id);
    const set = await call("POST", `${W}/document-sets`, { name: "Board" });
    expect(set.status).toBe(200);
    [newest] = ((await list()).body as Page).events!;
    expect(newest).toMatchObject({
      action: "FOUNDRY_AUDIT_ACTION_DOCUMENT_SET_CREATED",
      resource: { id: set.body.set.id, name: "Board" },
    });
  });

  it("records which access permissions a save set, never the ontologies of a limit", async () => {
    const set = async (extra: object) => {
      await call("PUT", "/v1/workspaces/ws_acme/foundry/access/grants", {
        principal: { kind: "KIND_SERVICE_CREDENTIAL", id: "key_1" },
        targets: [],
        ...extra,
      });
      const [newest] = ((await list()).body as Page).events!;
      expect(newest!.action).toBe("FOUNDRY_AUDIT_ACTION_ACCESS_GRANTS_SET");
      return newest;
    };
    expect(
      await set({
        syncStatus: true,
        ontologyLimit: { only: { ontologyIds: ["ont_acme_contracts"] } },
      }),
    ).toMatchObject({
      fields: { sync_status: "true", "ontology_limit.limit": "only" },
      changed: ["ontology_limit"],
    });
    expect(
      JSON.stringify(((await list()).body as Page).events![0]),
    ).not.toContain("ont_acme_contracts");
    expect(await set({ ontologyLimit: { none: {} } })).toMatchObject({
      fields: { "ontology_limit.limit": "none" },
    });
  });

  it("records the members, invitations and agent keys the WFE changes", async () => {
    const newest = async () => ((await list()).body as Page).events![0]!;
    const WS = "/v1/workspaces/ws_acme";
    expect(
      (
        await call("POST", `${WS}/members:invite`, {
          email: " Lin@Example.com ",
          role: "WORKSPACE_ROLE_ADMIN",
        })
      ).status,
    ).toBe(200);
    const invited = await newest();
    expect(invited).toMatchObject({
      action: "FOUNDRY_AUDIT_ACTION_MEMBER_INVITED",
      actor: { id: "usr_ada", source: "FOUNDRY_AUDIT_SOURCE_APP" },
      resource: {
        type: "FOUNDRY_AUDIT_RESOURCE_TYPE_INVITATION",
        name: "lin@example.com",
      },
      fields: { role: "WORKSPACE_ROLE_ADMIN" },
    });
    expect(invited.resource!.id).toMatch(/^inv/);
    const key = await call("POST", `${WS}/service-credentials`, {
      name: "Importer",
      grants: [],
    });
    expect(key.status).toBe(200);
    expect(await newest()).toMatchObject({
      action: "FOUNDRY_AUDIT_ACTION_AGENT_KEY_CREATED",
      resource: { id: key.body.credential.id, name: "Importer" },
    });
    // A revoked key keeps the name it had.
    expect(
      (
        await call(
          "DELETE",
          `${WS}/service-credentials/${key.body.credential.id}`,
        )
      ).status,
    ).toBe(200);
    expect(await newest()).toMatchObject({
      action: "FOUNDRY_AUDIT_ACTION_AGENT_KEY_REVOKED",
      resource: { id: key.body.credential.id, name: "Importer" },
    });
    // A refused change records nothing.
    const before = (await newest()).id;
    expect(
      (
        await call(
          "POST",
          `${WS}/members:invite`,
          { email: "kim@example.com", role: "WORKSPACE_ROLE_MEMBER" },
          "usr_alan",
        )
      ).status,
    ).toBe(403);
    expect((await newest()).id).toBe(before);
  });

  it("records a subgraph plan's writes and a subgraph's verification, as the backend's catalog keeps them", async () => {
    seedSubgraphFixture();
    const O = `${W}/ontologies/${AREAS_ONTOLOGY}`;
    const plan: wfe.DraftPlan = {
      goal: "Refunds.",
      entries: [
        {
          name: "refunds",
          description: "Refunds of invoices.",
          uses: ["core"],
          sources: [
            { table: { connectorId: "conn_acme_stripe", table: "refunds" } },
          ],
          mode: "draft",
        },
      ],
    };
    const newest = async () => ((await list()).body as Page).events![0]!;
    const created = await call("POST", `${O}/plans`, { plan });
    expect(created.status).toBe(200);
    const id = created.body.plan.id as string;
    expect(await newest()).toMatchObject({
      action: "FOUNDRY_AUDIT_ACTION_ONTOLOGY_PLAN_CREATED",
      area: "FOUNDRY_AUDIT_AREA_ONTOLOGY",
      resource: {
        type: "FOUNDRY_AUDIT_RESOURCE_TYPE_ONTOLOGY_PLAN",
        id,
        ontologyId: AREAS_ONTOLOGY,
      },
      count: 1,
    });
    // Revision 0 is proto3's unset: it isn't kept.
    expect((await newest()).fields ?? {}).toEqual({});
    const updated = await call("PATCH", `${O}/plans/${id}`, {
      revision: 0,
      plan,
    });
    expect(updated.status).toBe(200);
    expect(await newest()).toMatchObject({
      action: "FOUNDRY_AUDIT_ACTION_ONTOLOGY_PLAN_UPDATED",
      resource: { id },
      count: 1,
    });
    const cancelled = await call("POST", `${O}/plans/${id}:run`, {
      revision: updated.body.plan.revision,
      cancel: {},
    });
    expect(cancelled.status).toBe(200);
    expect(await newest()).toMatchObject({
      action: "FOUNDRY_AUDIT_ACTION_ONTOLOGY_PLAN_RUN",
      resource: { id },
      fields: { action: "cancel", revision: "1" },
    });
    // A refused run records nothing.
    const before = (await newest()).id;
    expect(
      (
        await call("POST", `${O}/plans/${id}:run`, {
          revision: cancelled.body.plan.revision,
          cancel: {},
        })
      ).status,
    ).toBe(400);
    expect((await newest()).id).toBe(before);

    const version = (await call("GET", `${O}/versions/${AREAS_SPLIT}`)).body
      .version as wfe.OntologyVersion;
    const core = version.subgraphs!.find((s) => s.name === "core")!;
    const verified = await call(
      "POST",
      `${O}/versions/${AREAS_SPLIT}/subgraphs/core:verify`,
      { digest: core.digest },
    );
    expect(verified.status).toBe(200);
    expect(await newest()).toMatchObject({
      action: "FOUNDRY_AUDIT_ACTION_ONTOLOGY_SUBGRAPH_VERIFIED",
      resource: {
        type: "FOUNDRY_AUDIT_RESOURCE_TYPE_ONTOLOGY_VERSION",
        id: AREAS_SPLIT,
        ontologyId: AREAS_ONTOLOGY,
      },
      fields: { name: "core", digest: core.digest },
    });
  });
});

describe("a local install's mock audit log", () => {
  // A fresh load of the mock as a local build's API, warmed once outside a
  // case's timeout.
  beforeAll(() => import("../../mock/routes"), 60_000);

  it("also holds the directory's changes", async () => {
    vi.resetModules();
    vi.stubEnv("MOCK_LOCAL_TOKEN", "local-token");
    const fresh = await import("../../mock/routes");
    const state = await import("../../mock/state");
    state.resetState();
    const route = fresh.routes
      .map((r) => ({ ...r, c: compileTemplate(r.path) }))
      .find(
        (r) => r.method === "GET" && matchTemplate(r.c, `${W}/audit-events`),
      )!;
    const events: wfe.FoundryAuditEvent[] = [];
    let pageToken = "";
    do {
      const query = new URLSearchParams(pageToken ? { pageToken } : {});
      const r = (await route.handle({
        method: "GET",
        path: `${W}/audit-events`,
        params: matchTemplate(route.c, `${W}/audit-events`) || {},
        query,
        body: undefined,
        principal: { user: state.db.users.get("usr_ada")!, sessionId: "s" },
      })) as MockReply & { body: Page };
      expect(r.status).toBe(200);
      events.push(...(r.body.events ?? []));
      pageToken = r.body.nextPageToken ?? "";
    } while (pageToken);
    expect(events).toHaveLength(96);
    expect(events.map((e) => e.action)).toEqual(
      expect.arrayContaining([
        "FOUNDRY_AUDIT_ACTION_PROJECT_CREATED",
        "FOUNDRY_AUDIT_ACTION_DATABASE_CREATED",
        "FOUNDRY_AUDIT_ACTION_AGENT_KEY_CREATED",
        "FOUNDRY_AUDIT_ACTION_AGENT_KEY_REVOKED",
        "FOUNDRY_AUDIT_ACTION_MEMBER_INVITED",
        "FOUNDRY_AUDIT_ACTION_MEMBER_REMOVED",
        "FOUNDRY_AUDIT_ACTION_MEMBER_ROLE_CHANGED",
      ]),
    );
    // A key's update is the hosted WFE's alone.
    expect(events.map((e) => e.action)).not.toContain(
      "FOUNDRY_AUDIT_ACTION_AGENT_KEY_UPDATED",
    );
    expect(events.some((e) => e.resource?.name === "alan@example.com")).toBe(
      true,
    );
  });
});
