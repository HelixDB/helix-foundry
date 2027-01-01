import {
  afterAll,
  beforeAll,
  beforeEach,
  describe,
  expect,
  it,
  vi,
} from "vitest";
import {
  compileTemplate,
  matchTemplate,
  type HttpMethod,
} from "@/shared/route-template";

// A self-hosted install has no usage limits (AGENTS.md, "Limits"): its mock
// refuses nothing for a count or a month hosted refuses, and says none, and
// its site blocks nothing at a hosted number.

const WS = "/v1/workspaces/ws_acme/foundry",
  O = `${WS}/ontologies/ont_acme_contracts`;

let routes: typeof import("../../mock/routes").routes,
  state: typeof import("../../mock/state"),
  site: typeof import("@/web/areas/ontology/model"),
  ask: typeof import("@/web/areas/ontology/ask-model");

beforeAll(async () => {
  vi.stubEnv("MOCK_LOCAL_TOKEN", "local-token");
  vi.stubEnv("MOCK_AI_DEFAULT", "1");
  vi.stubEnv("NEXT_PUBLIC_FOUNDRY_MODE", "local");
  vi.resetModules();
  ({ routes } = await import("../../mock/routes"));
  state = await import("../../mock/state");
  site = await import("@/web/areas/ontology/model");
  ask = await import("@/web/areas/ontology/ask-model");
});
afterAll(() => {
  vi.unstubAllEnvs();
  vi.resetModules();
});
beforeEach(() => state.resetState());

async function call(method: HttpMethod, path: string, body?: unknown) {
  for (const r of routes) {
    const params =
      r.method === method && matchTemplate(compileTemplate(r.path), path);
    if (params)
      return (await r.handle({
        method,
        path,
        params,
        query: new URLSearchParams(),
        body,
        principal: { user: state.db.users.get("usr_ada")!, sessionId: "s" },
      })) as { status: number; body: any };
  }
  throw new Error(`Missing mock route: ${path}`);
}

describe("an install", () => {
  it("holds more sets, teams and thread groups than hosted does", async () => {
    for (const [n, path, body] of [
      [21, `${WS}/document-sets`, (i: number) => ({ name: `Set ${i}` })],
      [101, `${WS}/access/teams`, (i: number) => ({ name: `Team ${i}` })],
      [
        51,
        `${WS}/agent/thread-groups`,
        (i: number) => ({ name: `Group ${i}`, clientToken: `g${i}` }),
      ],
    ] as const)
      for (let i = 0; i < n; i++) {
        const r = await call("POST", path, body(i));
        expect(r.status, `${path} ${i}: ${JSON.stringify(r.body)}`).toBe(200);
      }
  });

  it("asks past hosted's hour and month, and says no budget", async () => {
    vi.useFakeTimers({ toFake: ["Date"] });
    try {
      Object.assign(state.config, { loadStepMs: 50, askStepMs: 1 });
      const load = (
        await call("POST", `${O}/loads`, {
          versionId: "ver_seed_3",
          clientToken: "l",
        })
      ).body.load;
      vi.setSystemTime(Date.now() + 10_000);
      await call("GET", `${O}/loads/${load.id}`);
      for (let i = 0; i < 201; i++) {
        const r = await call("POST", `${O}/questions`, {
          question: "Which invoices are unpaid?",
          clientToken: `q${i}`,
        });
        expect(r.status, JSON.stringify(r.body)).toBe(200);
      }
      const { budget } = (await call("GET", `${O}/questions`)).body;
      expect(budget).toEqual({
        unmetered: true,
        monthlyUsdMicros: "0",
        spentUsdMicros: expect.any(String),
        reservedUsdMicros: "0",
        questionUsdMicros: "2000000",
        maxSteps: 40,
        maxWallSecs: 299,
        concurrentLimit: 4,
        hourlyLimit: 0,
      });
      // The site holds none back, and names the question's own cap at a stop.
      expect(ask.budgetFull(budget)).toBe(false);
      expect(ask.budgetStop("spend", budget).text).toContain(
        "the $2.00 a question may spend",
      );
    } finally {
      vi.useRealTimers();
    }
  });

  it("has no allowance of AI to show or to use up", async () => {
    Object.assign(state.config, { aiUsedPermille: 1000 });
    const { ai } = (await call("GET", "/v1/workspaces/ws_acme/foundry/usage"))
      .body;
    expect(ai).toBeUndefined();
    const sent = await call(
      "POST",
      "/v1/workspaces/ws_acme/foundry/agent/turns",
      {
        text: "Hello",
        clientToken: "t",
      },
    );
    expect(sent.status, JSON.stringify(sent.body)).toBe(200);
  });

  it("drafts from any number of document sets", async () => {
    const sets = Array.from({ length: 30 }, (_, i) => ({
      id: `set_${i}`,
      name: `Set ${i}`,
    }));
    expect(site.setRoom(new Map(), [])).toBe(Infinity);
    expect(
      site.startingSets(
        null,
        sets.map((s) => s.id),
        sets,
      ),
    ).toHaveLength(30);
    const ids = [];
    for (const { name } of sets) {
      const made = await call("POST", `${WS}/document-sets`, { name });
      expect(made.status, JSON.stringify(made.body)).toBe(200);
      ids.push(made.body.set.id);
    }
    const drafted = await call("POST", `${O}:generate`, {
      noConnectors: true,
      documentSetIds: ids,
    });
    expect(JSON.stringify(drafted.body)).not.toContain("document sets; choose");
  });

  it("drafts from any number of tables", () => {
    expect(site.MAX_TABLES).toBe(Infinity);
    expect(
      site.generationSources(
        { connectorIds: null, eventSources: new Map(), setIds: new Set() },
        {
          connectors: [
            {
              id: "c1",
              kind: "postgres",
              name: "Warehouse",
              tables: Array.from({ length: 450 }, (_, i) => ({
                name: `public.t${i}`,
              })),
              lastSync: { id: "s", status: "CONNECTOR_SYNC_STATUS_SUCCEEDED" },
            },
          ],
          sets: [],
          documents: [],
        },
      ),
    ).toMatchObject({
      tables: 450,
      state: { kind: "ready", summary: "Warehouse: 450 tables" },
    });
  });
});
