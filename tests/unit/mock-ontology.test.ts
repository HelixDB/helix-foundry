import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { HttpMethod } from "@/shared/route-template";
import type { MockReply } from "../../mock/http";
import { routes } from "../../mock/routes";
import { seedVersions } from "../../mock/routes/ontology";
import { applyConfig, config, db, resetState } from "../../mock/state";
import * as subgraphs from "@/web/areas/ontology/subgraphs";

// The mock WFE's ontology routes behave as the backend's do: the e2e
// suite and dev:mock rely on it. Versions and generations belong to an
// ontology: Acme's seeded "Customer contracts".

const ws = "/v1/workspaces/ws_acme/foundry/ontologies/ont_acme_contracts";
async function call(
  method: HttpMethod,
  path: string,
  body?: unknown,
  userId = "usr_ada",
): Promise<MockReply & { body: any }> {
  for (const r of routes) {
    if (r.method !== method) continue;
    const names: string[] = [];
    const pattern = r.path.replace(/\{(\w+)\}/g, (_, n) => {
      names.push(n);
      return "([^/:]+)";
    });
    const m = new RegExp(`^${pattern}$`).exec(path.split("?")[0]!);
    if (!m) continue;
    return (await r.handle({
      method,
      path,
      params: Object.fromEntries(names.map((n, i) => [n, m[i + 1]!])),
      query: new URLSearchParams(path.split("?")[1] || ""),
      body,
      principal: { user: db.users.get(userId)!, sessionId: "s" },
    })) as MockReply & { body: any };
  }
  throw new Error(`no route for ${method} ${path}`);
}

beforeEach(() => {
  vi.useFakeTimers({ toFake: ["Date"] });
  vi.setSystemTime(new Date("2026-10-18T12:00:00Z"));
  resetState();
});
afterEach(() => {
  vi.useRealTimers();
  vi.unstubAllEnvs();
});

describe("mock ontology versions", () => {
  it("serves the seeded current version, in both formats", async () => {
    const ontology = await call("GET", ws);
    expect(ontology.body.ontology).toMatchObject({
      id: "ont_acme_contracts",
      name: "Customer contracts",
      tenantId: "ten_acme_contracts",
      databaseName: "contracts",
      currentVersionId: "ver_seed_1",
      lastLoad: null,
      counts: { documents: 0 },
    });
    const current = await call("GET", `${ws}/versions/ver_seed_1`);
    expect(current.body.version).toMatchObject({
      id: "ver_seed_1",
      ontologyId: "ont_acme_contracts",
      version: 1,
      isCurrent: true,
      format: "ONTOLOGY_FORMAT_FOUNDRY_V1",
    });
    expect(current.body.version.definition.entities).toHaveLength(4);
    const list = await call("GET", `${ws}/versions`);
    expect(
      list.body.versions.map((v: any) => [v.version, v.isCurrent]),
    ).toEqual([
      [3, false],
      [2, false],
      [1, true],
    ]);
    // Lists leave the definition out, as null (the gateway emits it).
    expect(list.body.versions[0].definition).toBeNull();
    const agent = await call("GET", `${ws}/versions/ver_seed_2`);
    expect(agent.body.version.definition.format).toBe("agent_bundle");
    // Version 3 drafts contracts with the Stripe customers: what a load reads.
    const contracts = await call("GET", `${ws}/versions/ver_seed_3`);
    expect(contracts.body.version.definition).toMatchObject({
      format: "agent_bundle",
      status: "done",
    });
    expect(contracts.body.version.definition.ontology_toml).toContain(
      'names = ["company_name"]',
    );
    expect((await call("GET", `${ws}/versions/nope`)).status).toBe(404);
    expect(
      (await call("GET", `${ws}/versions?limit=1`)).body.versions,
    ).toHaveLength(1);
    // An ontology of another workspace isn't found.
    const globex = {
      id: "ws_globex",
      slug: "globex",
      displayName: "Globex",
      region: "us-east-2",
    };
    db.workspaces.set(globex.id, globex);
    db.memberships.push({
      id: "mem_globex",
      workspaceId: globex.id,
      userId: "usr_ada",
      role: "WORKSPACE_ROLE_OWNER",
      createdAt: "2026-10-18T12:00:00Z",
    });
    expect(
      (
        await call(
          "GET",
          "/v1/workspaces/ws_globex/foundry/ontologies/ont_acme_contracts/versions",
        )
      ).status,
    ).toBe(404);
  });

  it("moves the current pointer only from the version the caller saw", async () => {
    const stale = await call("POST", `${ws}:set-current`, {
      versionId: "ver_seed_2",
    });
    expect(stale.status).toBe(400);
    expect(stale.body.message).toMatch(/changed since you loaded it/);
    const moved = await call("POST", `${ws}:set-current`, {
      versionId: "ver_seed_2",
      expectedCurrentVersionId: "ver_seed_1",
    });
    expect(moved.body.version).toMatchObject({
      id: "ver_seed_2",
      isCurrent: true,
    });
    // Choosing the current version again is a no-op; rolling back works.
    const again = await call("POST", `${ws}:set-current`, {
      versionId: "ver_seed_2",
      expectedCurrentVersionId: "ver_seed_2",
    });
    expect(again.status).toBe(200);
    const back = await call("POST", `${ws}:set-current`, {
      versionId: "ver_seed_1",
      expectedCurrentVersionId: "ver_seed_2",
    });
    expect(back.body.version.isCurrent).toBe(true);
    expect(
      (
        await call("POST", `${ws}:set-current`, {
          versionId: "missing",
          expectedCurrentVersionId: "ver_seed_1",
        })
      ).status,
    ).toBe(404);
    expect((await call("POST", `${ws}:set-current`, {})).status).toBe(400);
  });

  it("refuses members and strangers", async () => {
    db.memberships.find((m) => m.userId === "usr_ada")!.role =
      "WORKSPACE_ROLE_MEMBER";
    expect(
      (
        await call("POST", `${ws}:set-current`, {
          versionId: "ver_seed_2",
          expectedCurrentVersionId: "ver_seed_1",
        })
      ).status,
    ).toBe(403);
    expect((await call("POST", `${ws}:generate`, {})).status).toBe(403);
    expect((await call("GET", ws)).status).toBe(200);
    expect(
      (
        await call(
          "GET",
          "/v1/workspaces/ws_other/foundry/ontologies/ont_acme_contracts",
        )
      ).status,
    ).toBe(403);
  });
});

describe("mock ontology generations", () => {
  it("drafts a new version: queued, running, then succeeded", async () => {
    const started = await call("POST", `${ws}:generate`, {
      goal: "  Billing health  ",
      connectorIds: ["conn_acme_stripe"],
    });
    const g = started.body.generation;
    expect(g).toMatchObject({
      status: "ONTOLOGY_GENERATION_STATUS_QUEUED",
      goal: "Billing health",
      title: "Billing health",
      baseVersionId: "ver_seed_1",
      attempts: 0,
    });
    // Every table Stripe has synced.
    expect(g.tables).toHaveLength(15);
    const get = async () =>
      (await call("GET", `${ws}/generations/${g.id}`)).body.generation;
    expect((await get()).status).toBe("ONTOLOGY_GENERATION_STATUS_QUEUED");
    vi.setSystemTime(Date.now() + 1500);
    expect(await get()).toMatchObject({
      status: "ONTOLOGY_GENERATION_STATUS_RUNNING",
      attempts: 1,
    });
    // One live generation per workspace.
    const second = await call("POST", `${ws}:generate`, {});
    expect(second.status).toBe(409);
    vi.setSystemTime(Date.now() + 1500);
    const done = await get();
    expect(done).toMatchObject({
      status: "ONTOLOGY_GENERATION_STATUS_SUCCEEDED",
      model: "claude-opus-5-5",
    });
    const version = (
      await call("GET", `${ws}/versions/${done.resultVersionId}`)
    ).body.version;
    expect(version).toMatchObject({
      version: 4,
      isCurrent: false,
      format: "ONTOLOGY_FORMAT_AGENT_BUNDLE",
      source: "ONTOLOGY_SOURCE_GENERATED",
      generationId: g.id,
    });
    expect(version.definition.ontology_toml).toContain("[types.Invoice]");
    // The draft never moves the current pointer.
    expect((await call("GET", ws)).body.ontology.currentVersionId).toBe(
      "ver_seed_1",
    );
    const list = await call("GET", `${ws}/generations`);
    expect(list.body.generations[0].id).toBe(g.id);
  });

  it("titles a generation from its goal when it is created", async () => {
    const titled = async (goal?: string) => {
      const g = (await call("POST", `${ws}:generate`, { goal })).body
        .generation;
      resetState();
      return g.title;
    };
    expect(await titled("Trace orders through shipments and returns.")).toBe(
      "Orders through shipments and returns",
    );
    expect(await titled("which orders ship late, and why? By carrier")).toBe(
      "Orders ship late",
    );
    expect(await titled("Help us")).toBe("Us");
    expect(
      await titled(
        "Contracts with our customers: who we signed with and what they are billed.",
      ),
    ).toBe("Contracts with our customers");
    expect(
      await titled(
        "Help our customer service and operations teams trace every order from the customer who placed it",
      ),
    ).toBe("Customer service and operations teams trace every order");
    expect(await titled("x".repeat(80))).toBe("X" + "x".repeat(59));
    // No goal, no title: the gateway sends it as "".
    expect(await titled()).toBe("");
    // Seeded ones as the title model wrote them; the oldest is from before.
    const seeded = (await call("GET", `${ws}/generations`)).body.generations;
    expect(
      seeded.map((g: { id: string; title: string }) => [g.id, g.title]),
    ).toEqual([
      ["gen_seed_4", "Customer contracts and billing"],
      ["gen_seed_3", "Order tracing through shipments and returns"],
      ["gen_seed_2", "Late order shipments"],
      ["gen_seed_1", ""],
    ]);
  });

  it("fails as the knobs say, with a message for the customer", async () => {
    Object.assign(config, { ontologyStepMs: 10, ontologyOutcome: "fail" });
    const g = (await call("POST", `${ws}:generate`, {})).body.generation;
    // Every synced table of every connector: Stripe's and the shop's.
    expect(g.tables).toHaveLength(21);
    vi.setSystemTime(Date.now() + 20);
    const done = (await call("GET", `${ws}/generations`)).body.generations[0];
    expect(done).toMatchObject({
      id: g.id,
      status: "ONTOLOGY_GENERATION_STATUS_FAILED",
      error: "Claude declined to draft this ontology",
    });
    // A reset clears the knobs.
    resetState();
    expect(config).not.toHaveProperty("ontologyOutcome");
  });

  it("retries a failed attempt as the worker does, then succeeds", async () => {
    Object.assign(config, { ontologyStepMs: 100, ontologyOutcome: "retry" });
    const g = (await call("POST", `${ws}:generate`, {})).body.generation;
    const t0 = Date.parse(g.createdAt);
    const get = async () =>
      (await call("GET", `${ws}/generations/${g.id}`)).body.generation;
    vi.setSystemTime(t0 + 150);
    expect(await get()).toMatchObject({
      status: "ONTOLOGY_GENERATION_STATUS_RUNNING",
      attempts: 1,
    });
    vi.setSystemTime(t0 + 250);
    const waiting = await get();
    expect(waiting).toMatchObject({
      status: "ONTOLOGY_GENERATION_STATUS_QUEUED",
      attempts: 1,
      error: "the ontology agent is unavailable; Helix will retry",
      startedAt: new Date(t0 + 100).toISOString(),
      nextAttemptAt: new Date(t0 + 300).toISOString(),
      finishedAt: null,
    });
    // The attempt that runs shows none of the error the one before left.
    vi.setSystemTime(t0 + 350);
    expect(await get()).toMatchObject({
      status: "ONTOLOGY_GENERATION_STATUS_RUNNING",
      attempts: 2,
      error: "",
      startedAt: new Date(t0 + 100).toISOString(),
    });
    vi.setSystemTime(t0 + 450);
    const done = await get();
    expect(done).toMatchObject({
      status: "ONTOLOGY_GENERATION_STATUS_SUCCEEDED",
      attempts: 2,
      error: "",
      finishedAt: new Date(t0 + 400).toISOString(),
    });
    expect(done.resultVersionId).toBeTruthy();
  });

  it("waits for the model, then notes a provider's failed call until the model answers", async () => {
    Object.assign(config, { ontologyStepMs: 100, ontologyOutcome: "provider" });
    const g = (await call("POST", `${ws}:generate`, {})).body.generation;
    const t0 = Date.parse(g.createdAt);
    const get = async () =>
      (await call("GET", `${ws}/generations/${g.id}`)).body.generation;
    const note =
      "Claude was unavailable for the last model call (HTTP 500); Helix will retry";
    // Its first turn never hears from the model.
    vi.setSystemTime(t0 + 190);
    expect(await get()).toMatchObject({
      status: "ONTOLOGY_GENERATION_STATUS_RUNNING",
      attempts: 1,
      progress: {
        phase: "ONTOLOGY_GENERATION_PHASE_WAITING",
        steps: 0,
        failedCall: "",
      },
    });
    // The turn stops on the model failure and waits to continue: no retry.
    vi.setSystemTime(t0 + 250);
    expect(await get()).toMatchObject({
      status: "ONTOLOGY_GENERATION_STATUS_QUEUED",
      attempts: 0,
      error: "",
      nextAttemptAt: new Date(t0 + 300).toISOString(),
      progress: {
        stopped: "ONTOLOGY_GENERATION_STOP_MODEL",
        continues: 1,
        failedCall: note,
      },
    });
    // The next turn keeps the note while it waits for the model, and drops
    // it once the model answers.
    vi.setSystemTime(t0 + 305);
    expect(await get()).toMatchObject({
      status: "ONTOLOGY_GENERATION_STATUS_RUNNING",
      attempts: 1,
      progress: {
        phase: "ONTOLOGY_GENERATION_PHASE_WAITING",
        stopped: "ONTOLOGY_GENERATION_STOP_UNSPECIFIED",
        continues: 1,
        failedCall: note,
      },
    });
    vi.setSystemTime(t0 + 350);
    expect((await get()).progress).toMatchObject({
      phase: "ONTOLOGY_GENERATION_PHASE_WRITING",
      failedCall: "",
    });
    vi.setSystemTime(t0 + 450);
    const done = await get();
    expect(done).toMatchObject({
      status: "ONTOLOGY_GENERATION_STATUS_SUCCEEDED",
      finishedAt: new Date(t0 + 400).toISOString(),
    });
    expect(done.resultVersionId).toBeTruthy();
  });

  it("counts the generations ahead of a queued one", async () => {
    Object.assign(config, { ontologyStepMs: 100 });
    const renewals =
      "/v1/workspaces/ws_acme/foundry/ontologies/ont_acme_renewals";
    const first = (await call("POST", `${ws}:generate`, {})).body.generation;
    const t0 = Date.parse(first.createdAt);
    vi.setSystemTime(t0 + 10);
    const second = (await call("POST", `${renewals}:generate`, {})).body
      .generation;
    const get = async (base: string, id: string) =>
      (await call("GET", `${base}/generations/${id}`)).body.generation;
    // Queued earlier, the first goes first; the second waits behind it.
    expect((await get(ws, first.id)).queueAhead).toBe(0);
    expect((await get(renewals, second.id)).queueAhead).toBe(1);
    // Running, the first is still ahead; a running one says nothing.
    vi.setSystemTime(t0 + 105);
    const running = await get(ws, first.id);
    expect(running.status).toBe("ONTOLOGY_GENERATION_STATUS_RUNNING");
    expect(running).not.toHaveProperty("queueAhead");
    expect((await get(renewals, second.id)).queueAhead).toBe(1);
    // Another workspace's take turns with this one's: none is ahead.
    seedVersions(
      [{ ...running, id: "gen_other", workspaceId: "ws_other" }],
      [],
      { ontologyId: "ont_other", versionId: "" },
    );
    expect((await get(renewals, second.id)).queueAhead).toBe(1);
    // Lists never say it.
    const listed = (await call("GET", `${renewals}/generations`)).body
      .generations[0];
    expect(listed.id).toBe(second.id);
    expect(listed).not.toHaveProperty("queueAhead");
    // One that ended is no longer ahead.
    await call("POST", `${ws}/generations/${first.id}:cancel`, {});
    expect((await get(renewals, second.id)).queueAhead).toBe(0);
  });

  it("ranks a queued retry by when it is due, not when it was first queued", async () => {
    Object.assign(config, { ontologyStepMs: 100, ontologyOutcome: "retry" });
    const renewals =
      "/v1/workspaces/ws_acme/foundry/ontologies/ont_acme_renewals";
    const get = async (base: string, id: string) =>
      (await call("GET", `${base}/generations/${id}`)).body.generation;
    const first = (await call("POST", `${ws}:generate`, {})).body.generation;
    const t0 = Date.parse(first.createdAt);
    // Its first attempt has failed: it waits to run again at t0 + 300.
    vi.setSystemTime(t0 + 250);
    const second = (await call("POST", `${renewals}:generate`, {})).body
      .generation;
    const retrying = await get(ws, first.id);
    expect(retrying).toMatchObject({
      status: "ONTOLOGY_GENERATION_STATUS_QUEUED",
      attempts: 1,
      nextAttemptAt: new Date(t0 + 300).toISOString(),
    });
    // Queued later but due sooner, the second goes first.
    expect(retrying.queueAhead).toBe(1);
    expect((await get(renewals, second.id)).queueAhead).toBe(0);
  });

  it("breaks a tie in when two are due by id", async () => {
    Object.assign(config, { ontologyStepMs: 100 });
    const renewals =
      "/v1/workspaces/ws_acme/foundry/ontologies/ont_acme_renewals";
    const get = async (base: string, id: string) =>
      (await call("GET", `${base}/generations/${id}`)).body.generation;
    const a = (await call("POST", `${ws}:generate`, {})).body.generation;
    const b = (await call("POST", `${renewals}:generate`, {})).body.generation;
    expect(a.nextAttemptAt).toBe(b.nextAttemptAt);
    const [low, high] = [
      { base: ws, id: a.id },
      { base: renewals, id: b.id },
    ].sort((x, y) => (x.id < y.id ? -1 : 1));
    // Neither counts the other as ahead, nor both: the lower id goes first.
    expect((await get(low.base, low.id)).queueAhead).toBe(0);
    expect((await get(high.base, high.id)).queueAhead).toBe(1);
  });

  it("clears a retry's error when the generation is cancelled", async () => {
    Object.assign(config, { ontologyStepMs: 100, ontologyOutcome: "retry" });
    const g = (await call("POST", `${ws}:generate`, {})).body.generation;
    vi.setSystemTime(Date.parse(g.createdAt) + 250);
    const cancelled = (
      await call("POST", `${ws}/generations/${g.id}:cancel`, {})
    ).body.generation;
    expect(cancelled).toMatchObject({
      status: "ONTOLOGY_GENERATION_STATUS_CANCELLED",
      attempts: 1,
      error: "",
    });
  });

  it("goes straight from a retry to done when polled late", async () => {
    Object.assign(config, { ontologyStepMs: 100, ontologyOutcome: "retry" });
    const g = (await call("POST", `${ws}:generate`, {})).body.generation;
    vi.setSystemTime(Date.parse(g.createdAt) + 1000);
    const done = (await call("GET", `${ws}/generations`)).body.generations[0];
    expect(done).toMatchObject({
      status: "ONTOLOGY_GENERATION_STATUS_SUCCEEDED",
      attempts: 2,
    });
  });

  it("fails a generation whose tables are no longer synced", async () => {
    const g = (
      await call("POST", `${ws}:generate`, {
        connectorIds: ["conn_acme_stripe"],
      })
    ).body.generation;
    expect(
      (
        await call(
          "DELETE",
          "/v1/workspaces/ws_acme/foundry/connectors/conn_acme_stripe",
        )
      ).status,
    ).toBe(200);
    vi.setSystemTime(Date.now() + 3000);
    expect(
      (await call("GET", `${ws}/generations/${g.id}`)).body.generation,
    ).toMatchObject({
      status: "ONTOLOGY_GENERATION_STATUS_FAILED",
      error:
        "none of the tables to generate from are synced any more; sync a connector and try again",
      resultVersionId: "",
    });
  });

  it("checks the request as GenerateOntology does", async () => {
    const tooLong = await call("POST", `${ws}:generate`, {
      goal: "x".repeat(2001),
    });
    expect(tooLong.body.message).toBe("goal is longer than 2000 characters");
    const unknown = await call("POST", `${ws}:generate`, {
      connectorIds: ["con_nope"],
    });
    expect(unknown).toMatchObject({ status: 404 });
    expect(unknown.body.message).toBe("connector con_nope not found");
    expect((await call("GET", `${ws}/generations/gen_nope`)).status).toBe(404);
  });
});

describe("mock subgraphs", () => {
  const all = "/v1/workspaces/ws_acme/foundry/ontologies";
  const areas = `${all}/ont_acme_areas`;

  it("seeds no split version: every version and ontology lists none", async () => {
    const ontologies = (await call("GET", all)).body.ontologies;
    expect(ontologies.map((o: any) => o.name)).toEqual([
      "Customer contracts",
      "Sales graph",
      "Renewals",
    ]);
    for (const o of ontologies) {
      expect(o.subgraphs).toEqual([]);
      const base = `${all}/${o.id}`;
      const { versions } = (await call("GET", `${base}/versions`)).body;
      expect(versions.length).toBeGreaterThan(0);
      for (const listed of versions) {
        expect(listed).toMatchObject({ subgraphs: [], splitAvailable: false });
        const { version } = (await call("GET", `${base}/versions/${listed.id}`))
          .body;
        expect(version.subgraphs).toEqual([]);
        expect(
          subgraphs.layoutOf(
            String(version.definition.ontology_toml || ""),
            String(version.definition.mappings_toml || ""),
          ),
        ).toEqual({ kind: "whole" });
      }
    }
    expect((await call("GET", areas)).status).toBe(404);
  });

  it("says which versions can be split, while the flag is on", async () => {
    const available = async (versionId: string, user?: string) =>
      (await call("GET", `${ws}/versions/${versionId}`, undefined, user)).body
        .version.splitAvailable;
    // A finished agent draft with its generation; never Definition v1.
    expect(await available("ver_seed_3")).toBe(true);
    expect(await available("ver_seed_1")).toBe(false);
    // The flag says so to members too: the site keeps the button from them.
    expect(await available("ver_seed_3", "usr_alan")).toBe(true);
    Object.assign(config, { subgraphSplit: false });
    expect(await available("ver_seed_3")).toBe(false);
    // set-current answers the version too.
    const current = await call("POST", `${ws}:set-current`, {
      versionId: "ver_seed_3",
      expectedCurrentVersionId: "ver_seed_1",
    });
    expect(current.body.version.splitAvailable).toBe(false);
    resetState();
    expect(await available("ver_seed_3")).toBe(true);
  });

  it("seeds Contracts by area when asked: a split of the contracts draft, current", async () => {
    Object.assign(config, { subgraphFixture: true });
    applyConfig();
    // Asked twice, it is seeded once.
    applyConfig();
    const ontologies = (await call("GET", all)).body.ontologies;
    // Older than every other: never the one /ontology opens.
    expect(ontologies.map((o: any) => o.name)).toEqual([
      "Customer contracts",
      "Sales graph",
      "Renewals",
      "Contracts by area",
    ]);
    const listed = [
      {
        name: "billing",
        description: "The invoices customers are billed.",
        types: 1,
      },
      {
        name: "core",
        description: "Customers and the contracts signed with them.",
        types: 2,
      },
    ];
    expect(ontologies[3]).toMatchObject({
      id: "ont_acme_areas",
      tenantId: "ten_acme_areas",
      databaseName: "areas",
      currentVersionId: "ver_areas_2",
      subgraphs: listed,
    });
    // The others still list none.
    expect(ontologies.slice(0, 3).map((o: any) => o.subgraphs)).toEqual([
      [],
      [],
      [],
    ]);
    const { versions } = (await call("GET", `${areas}/versions`)).body;
    expect(
      versions.map((v: any) => [v.version, v.isCurrent, v.subgraphs]),
    ).toEqual([
      [
        2,
        true,
        // Each with its digest, and no review until one is verified.
        listed.map((l) => ({
          ...l,
          digest: expect.stringMatching(/^sha256:/),
          review: null,
        })),
      ],
      [1, false, []],
    ]);
    const parent = (await call("GET", `${areas}/versions/ver_areas_1`)).body
        .version,
      split = (await call("GET", `${areas}/versions/ver_areas_2`)).body.version;
    expect(split).toMatchObject({ subgraphs: listed, splitAvailable: true });
    expect(split.definition.parent_version_id).toBe("ver_areas_1");
    // It differs from its parent in its subgraphs only.
    expect(split.definition.mappings_toml).toBe(
      parent.definition.mappings_toml,
    );
    expect(split.definition.ontology_toml).not.toBe(
      parent.definition.ontology_toml,
    );
    expect(subgraphs.withoutMembership(split.definition.ontology_toml)).toBe(
      parent.definition.ontology_toml,
    );
    expect(split.definition.draft.ontology_toml).toBe(
      split.definition.ontology_toml,
    );
    const layout = subgraphs.layoutOf(
      split.definition.ontology_toml,
      split.definition.mappings_toml,
    );
    expect(layout).toMatchObject({
      kind: "split",
      bridges: ["billed_to"],
      problems: [],
    });
    // Its database is there to read, and a reset takes it all away.
    expect(
      (await call("GET", "/v1/tenants?projectId=prj_acme_prod")).body.tenants
        .map((t: any) => t.slug)
        .includes("areas"),
    ).toBe(true);
    resetState();
    expect((await call("GET", areas)).status).toBe(404);
    expect((await call("GET", all)).body.ontologies).toHaveLength(3);
  });

  it("seeds it at every reset under MOCK_SUBGRAPH_FIXTURES, as pnpm dev:mock runs", async () => {
    vi.stubEnv("MOCK_SUBGRAPH_FIXTURES", "1");
    resetState();
    expect((await call("GET", areas)).body.ontology).toMatchObject({
      name: "Contracts by area",
      currentVersionId: "ver_areas_2",
    });
    resetState();
    expect((await call("GET", `${areas}/versions`)).body.versions).toHaveLength(
      2,
    );
  });
});
