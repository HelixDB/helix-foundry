import { randomUUID } from "node:crypto";
import { readFileSync, writeFileSync } from "node:fs";
import {
  expect,
  test,
  type APIRequestContext,
  type APIResponse,
} from "@playwright/test";
import * as toml from "smol-toml";
import { ACME_SPLIT } from "../../mock/fixtures/acme-split";
import type {
  FoundrySubgraphGrant,
  GetMyFoundryAccessResponse,
  ListFoundryAccessResponse,
  ListLoadsResponse,
  ListOntologiesResponse,
  OntologyGenerationResponse,
  OntologyPartition,
  OntologyVersionResponse,
  PreviewFoundryAccessChangeResponse,
  QuestionResponse,
  SetFoundryAccessGrantsResponse,
} from "../../src/shared/wfe";
import { SAMPLE } from "../../src/web/areas/ontology/sample";

// Access by subgraph (L6) on the local stack, with an AI provider and
// foundry.ontology.split_subgraphs on (run.sh's FOUNDRY_STACK_ACCESS=1, with
// FOUNDRY_STACK_BEDROCK=1 or FOUNDRY_STACK_MODELS=1). run.sh runs it in
// phases, restarting foundry with the flag off around `access-off` and
// counting the grant tables' rows between `access-move`'s ends and after
// `access-delete`: `access-split` loads the sample company and splits it into
// core, billing and usage; `access-grant` gives two service credentials
// billing and usage and reads, asks and saves as them, bad paths included;
// `access-off` (the flag off) keeps the grant reading and lets it be removed
// but refuses a new one; `access-on` grants billing again and adds core;
// `access-move` moves usage's table into billing; `access-unsplit` makes the
// unsplit version current and the split again; `access-delete` revokes the
// first credential. Its credentials' ids and tokens pass between phases in
// test-results/l6-state.json. Without its phase every test skips.

const phase = process.env.FOUNDRY_STACK_SUBGRAPHS_PHASE || "";
const BASE = process.env.FOUNDRY_INTEGRATION_URL || "http://localhost:8081";
const OWNER = {
  Authorization: `Bearer ${process.env.FOUNDRY_STACK_OWNER_TOKEN}`,
};
const STATE = process.env.FOUNDRY_STACK_ACCESS_STATE || "/out/l6-state.json";
test.describe.configure({ mode: "serial" });
test.skip(
  !phase.startsWith("access-"),
  "run.sh runs it with FOUNDRY_STACK_ACCESS=1",
);
test.use({ trace: "off" });

type Key = { id: string; token: string };
type State = {
  ws: string;
  ontologyId: string;
  whole: string;
  split: string;
  split2?: string;
  k: Key;
  k2: Key;
};
const readState = (): State => JSON.parse(readFileSync(STATE, "utf8")) as State;
const writeState = (s: State) => writeFileSync(STATE, JSON.stringify(s));
const auth = (k: Key) => ({ Authorization: `Bearer ${k.token}` });

/** A call's JSON, after checking it answered 200. */
async function ok<T>(res: APIResponse, what: string): Promise<T> {
  const body = await res.text();
  expect(res.status(), `${what}: ${body}`).toBe(200);
  return JSON.parse(body) as T;
}

/** A refusal's gRPC code, message and ErrorInfo reason. */
async function refusal(res: APIResponse) {
  const body = (await res.json()) as {
    code?: number;
    message?: string;
    details?: { reason?: string }[];
  };
  return {
    status: res.status(),
    code: body.code,
    message: body.message ?? "",
    reason: (body.details || []).map((d) => d.reason).find(Boolean),
  };
}

const root = (ws: string) => `${BASE}/v1/workspaces/${ws}`;
const foundry = (ws: string) => `${root(ws)}/foundry`;
const onto = (s: { ws: string; ontologyId: string }) =>
  `${foundry(s.ws)}/ontologies/${s.ontologyId}`;

/** The install's one workspace and the sample's ontology in it, if any. */
async function sampleOf(request: APIRequestContext) {
  const { workspaces } = await ok<{ workspaces: { id: string }[] }>(
    await request.get(`${BASE}/v1/workspaces`, { headers: OWNER }),
    "workspaces",
  );
  const ws = workspaces[0]!.id;
  const { ontologies } = await ok<ListOntologiesResponse>(
    await request.get(`${foundry(ws)}/ontologies`, { headers: OWNER }),
    "ontologies",
  );
  return {
    ws,
    ontology: (ontologies || []).find((o) => o.name === SAMPLE.ontology),
  };
}

async function currentLoad(request: APIRequestContext, s: State) {
  const { loads } = await ok<ListLoadsResponse>(
    await request.get(`${onto(s)}/loads`, { headers: OWNER }),
    "loads",
  );
  return (loads || []).find((l) => l.current);
}

async function currentVersion(request: APIRequestContext, s: State) {
  const { ontology } = await ok<{ ontology: { currentVersionId?: string } }>(
    await request.get(onto(s), { headers: OWNER }),
    "ontology",
  );
  return ontology.currentVersionId!;
}

/** Revises `versionId` into `partition` and waits for the new version. */
async function revise(
  request: APIRequestContext,
  s: State,
  versionId: string,
  partition: OntologyPartition,
) {
  const { generation } = await ok<OntologyGenerationResponse>(
    await request.post(`${onto(s)}/versions/${versionId}:revise`, {
      headers: OWNER,
      data: { partition },
    }),
    "revise",
  );
  let done = generation!;
  await expect
    .poll(
      async () => {
        done = (
          await ok<OntologyGenerationResponse>(
            await request.get(`${onto(s)}/generations/${generation!.id}`, {
              headers: OWNER,
            }),
            "generation",
          )
        ).generation!;
        expect(done.status, done.error).not.toBe(
          "ONTOLOGY_GENERATION_STATUS_FAILED",
        );
        return done.status;
      },
      { timeout: 10 * 60_000, intervals: [3_000] },
    )
    .toBe("ONTOLOGY_GENERATION_STATUS_SUCCEEDED");
  return done.resultVersionId!;
}

/** Makes `versionId` current and checks the load moved to it in place. */
async function makeCurrent(
  request: APIRequestContext,
  s: State,
  versionId: string,
) {
  const before = (await currentLoad(request, s))!;
  const made = await ok<OntologyVersionResponse>(
    await request.post(`${onto(s)}:set-current`, {
      headers: OWNER,
      data: {
        versionId,
        expectedCurrentVersionId: await currentVersion(request, s),
      },
    }),
    "set-current",
  );
  expect(made.loadMove, JSON.stringify(made.loadMove)).toMatchObject({
    loadId: before.id,
  });
  await expect
    .poll(async () => (await currentLoad(request, s))?.versionId, {
      timeout: 5 * 60_000,
      intervals: [3_000],
    })
    .toBe(versionId);
  expect((await currentLoad(request, s))!.id).toBe(before.id);
}

/** A credential's grants put by the owner: the raw answer. */
const putGrants = (
  request: APIRequestContext,
  s: State,
  k: Key,
  subgraphs: string[] | undefined,
  targets: object[] = [],
  ontologyId = s.ontologyId,
) =>
  request.put(`${foundry(s.ws)}/access/grants`, {
    headers: OWNER,
    data: {
      principal: { kind: "KIND_SERVICE_CREDENTIAL", id: k.id },
      targets,
      ...(subgraphs
        ? {
            subgraphGrants: {
              refs: subgraphs.map((subgraph) => ({ ontologyId, subgraph })),
            },
          }
        : {}),
    },
  });

/** Every subgraph grant of the workspace, as the owner lists them. */
async function listed(request: APIRequestContext, s: State) {
  return ok<ListFoundryAccessResponse>(
    await request.get(`${foundry(s.ws)}/access`, { headers: OWNER }),
    "access",
  );
}
const rowsOf = (all: FoundrySubgraphGrant[] | undefined, k: Key) =>
  (all || []).filter((g) => g.principal?.id === k.id);

/** One read as `k` of the current load: its outcome. */
async function readAs(
  request: APIRequestContext,
  s: State,
  k: Key,
  read: object,
) {
  const load = (await currentLoad(request, s))!;
  const res = await request.post(`${onto(s)}/loads/${load.id}:read`, {
    headers: auth(k),
    data: { readsJson: JSON.stringify([read]) },
  });
  if (res.status() !== 200) return { refused: await refusal(res) };
  const { resultJson } = (await res.json()) as { resultJson?: string };
  const body = JSON.parse(resultJson || "{}") as { results?: unknown[] };
  return { outcome: (body.results || [])[0] as Record<string, unknown> };
}

/** How many `type` the load holds as `k` reads it; null when it can't. */
async function countAs(
  request: APIRequestContext,
  s: State,
  k: Key,
  type: string,
) {
  const r = await readAs(request, s, k, {
    query: { start: { type }, return: { count: {} } },
  });
  const ok = r.outcome?.ok as
    | { kind?: string; result?: { kind?: string; count?: number } }
    | undefined;
  return ok?.result?.kind === "count" ? ok.result.count! : null;
}

/** Whether any key anywhere in `v` is `name`. */
const hasKey = (v: unknown, name: string): boolean =>
  !!v &&
  typeof v === "object" &&
  Object.entries(v).some(([k, x]) => k === name || hasKey(x, name));

/** What `k` sees of the load's definition (the engine's view). */
async function viewAs(request: APIRequestContext, s: State, k: Key) {
  const r = await readAs(request, s, k, { view: {} });
  const v = r.outcome?.ok as { ontology_toml?: string } | undefined;
  expect(v?.ontology_toml, JSON.stringify(r)).toBeTruthy();
  return toml.parse(v!.ontology_toml!);
}

/** The subgraphs the ontology and version answers list to `k`. */
async function subgraphsAs(request: APIRequestContext, s: State, k: Key) {
  const { ontology } = await ok<{
    ontology: { subgraphs?: { name: string }[]; currentVersionId?: string };
  }>(await request.get(onto(s), { headers: auth(k) }), "ontology as key");
  const load = (await currentLoad(request, s))!;
  const { version } = await ok<OntologyVersionResponse>(
    await request.get(`${onto(s)}/versions/${load.versionId}`, {
      headers: auth(k),
    }),
    "version as key",
  );
  const names = (l?: { name?: string }[] | null) =>
    (l || []).map((x) => x.name).sort();
  return {
    ontology: names(ontology.subgraphs),
    version: names(version?.subgraphs),
  };
}

/** A document the sample's documents route reads, and its content as `k` reads it. */
async function documentAs(request: APIRequestContext, s: State, k: Key) {
  const { sets } = await ok<{ sets?: { id: string; name?: string }[] }>(
    await request.get(`${foundry(s.ws)}/document-sets`, { headers: OWNER }),
    "sets",
  );
  const set = (sets || []).find((x) => x.name === SAMPLE.set.name);
  expect(set, "the sample's document set").toBeTruthy();
  const { documents } = await ok<{
    documents?: { id: string; name?: string }[];
  }>(
    await request.get(`${foundry(s.ws)}/documents?setId=${set!.id}`, {
      headers: OWNER,
    }),
    "documents",
  );
  const doc = (documents || []).find((d) => d.name?.endsWith(".md"))!;
  expect(doc, "a Markdown document of the sample's").toBeTruthy();
  return (
    await request.get(`${foundry(s.ws)}/documents/${doc.id}:content`, {
      headers: auth(k),
    })
  ).status();
}

/** Asks as `k`, waits for the question to end: the question then. */
async function askAs(
  request: APIRequestContext,
  s: State,
  k: Key,
  question: string,
) {
  const { question: q } = await ok<QuestionResponse>(
    await request.post(`${onto(s)}/questions`, {
      headers: auth(k),
      data: { question, clientToken: randomUUID() },
    }),
    "ask",
  );
  let seen = q;
  await expect
    .poll(
      async () => {
        seen = (
          await ok<QuestionResponse>(
            await request.get(`${onto(s)}/questions/${q.id}`, {
              headers: auth(k),
            }),
            "question",
          )
        ).question;
        return ["answered", "cannot_answer", "failed", "cancelled"].includes(
          seen.status || "",
        );
      },
      { timeout: 8 * 60_000, intervals: [5_000] },
    )
    .toBe(true);
  console.log(
    `asked "${question}": ${seen.status} usd_micros=${seen.usdMicros}`,
  );
  return seen;
}
const cited = (q: { resultJson?: string }) =>
  /"citations":\s*\[\s*\{/.test(q.resultJson || "");

/** The credentials' rows' states, by subgraph name. */
const states = (rows: FoundrySubgraphGrant[] | undefined) =>
  Object.fromEntries((rows || []).map((g) => [g.subgraph, g.state]));

const ACTIVE = "FOUNDRY_SUBGRAPH_GRANT_STATE_ACTIVE";
const NOT_IN_VERSION = "FOUNDRY_SUBGRAPH_GRANT_STATE_NOT_IN_VERSION";

test.describe("access-split", () => {
  test.skip(phase !== "access-split");

  test("loads the sample company and splits it into core, billing and usage", async ({
    page,
    request,
  }) => {
    await page.goto("/ontology/sample");
    await expect(
      page.getByRole("heading", { level: 1, name: /sample company/ }),
    ).toBeVisible();
    let found: { ws: string; ontologyId: string } | undefined;
    await expect
      .poll(
        async () => {
          const { ws, ontology } = await sampleOf(request);
          if (!ontology) return false;
          found = { ws, ontologyId: ontology.id };
          const l = await currentLoad(request, found as State);
          return l?.status === "ready" || l?.status === "partial";
        },
        { timeout: 25 * 60_000, intervals: [10_000] },
      )
      .toBe(true);
    const s = found as State;
    const whole = await currentVersion(request, s);
    const split = await revise(request, s, whole, ACME_SPLIT);
    await makeCurrent(request, s, split);
    const l = (await currentLoad(request, s))!;
    expect((l.subgraphs || []).map((x) => x.name).sort()).toEqual([
      "billing",
      "core",
      "usage",
    ]);
    writeState({
      ...s,
      whole,
      split,
      k: { id: "", token: "" },
      k2: { id: "", token: "" },
    });
  });
});

test.describe("access-grant", () => {
  test.skip(phase !== "access-grant");

  test("two credentials get billing and usage, ACTIVE", async ({ request }) => {
    const s = readState();
    const make = async (name: string): Promise<Key> => {
      const made = await ok<{ token: string; credential: { id: string } }>(
        await request.post(`${root(s.ws)}/service-credentials`, {
          headers: OWNER,
          data: {
            name,
            expiresAt: new Date(Date.now() + 6 * 3_600_000).toISOString(),
          },
        }),
        "credential",
      );
      return { id: made.credential.id, token: made.token };
    };
    s.k = await make("Billing agent");
    s.k2 = await make("Usage agent");
    writeState(s);
    for (const [k, sub] of [
      [s.k, "billing"],
      [s.k2, "usage"],
    ] as const) {
      const r = await ok<SetFoundryAccessGrantsResponse>(
        await putGrants(request, s, k, [sub]),
        `grant ${sub}`,
      );
      expect(states(r.subgraphGrants)).toEqual({ [sub]: ACTIVE });
    }
  });

  test("a credential's raw query of the database is refused", async ({
    request,
  }) => {
    const s = readState();
    const { ontology } = await ok<{
      ontology: { tenantId?: string; projectId?: string };
    }>(await request.get(onto(s), { headers: OWNER }), "ontology");
    const res = await request.post(`${BASE}/v1/databases:query-read`, {
      headers: auth(s.k),
      data: {
        database: {
          workspaceId: s.ws,
          projectId: ontology.projectId,
          tenantId: ontology.tenantId,
        },
        queryJson: Buffer.from('{"request_type":"read","query":{}}').toString(
          "base64",
        ),
      },
    });
    console.log(`raw query-read as K: ${res.status()} ${await res.text()}`);
    expect(res.status()).not.toBe(200);
  });

  test("billing's credential reads billing and nothing of core", async ({
    request,
  }) => {
    const s = readState();
    const me = await ok<GetMyFoundryAccessResponse>(
      await request.get(`${foundry(s.ws)}/access/me`, { headers: auth(s.k) }),
      "me",
    );
    expect(me.grantee).toBe(true);
    expect(states(me.subgraphGrants)).toEqual({ billing: ACTIVE });
    expect(me.partialOntologyIds).toContain(s.ontologyId);
    expect(await countAs(request, s, s.k, "Invoice")).toBeGreaterThan(0);
    expect((await countAs(request, s, s.k, "Account")) ?? 0).toBe(0);
    const view = await viewAs(request, s, s.k);
    expect(hasKey(view, "Invoice")).toBe(true);
    expect(hasKey(view, "Account")).toBe(false);
    expect(hasKey(view, "subscription_of")).toBe(false);
    expect(await subgraphsAs(request, s, s.k)).toEqual({
      ontology: ["billing"],
      version: ["billing"],
    });
    // The sample's documents are read by customer_documents, homed in core.
    expect(await documentAs(request, s, s.k)).toBe(404);
    // Usage's credential reads usage alone.
    expect(await countAs(request, s, s.k2, "MonthlyUsage")).toBeGreaterThan(0);
    expect((await countAs(request, s, s.k2, "Invoice")) ?? 0).toBe(0);
  });

  test("billing's credential asks about invoices, not about tickets, and can't pick core", async ({
    request,
  }) => {
    const s = readState();
    const overdue = await askAs(
      request,
      s,
      s.k,
      "How many invoices are overdue?",
    );
    expect(overdue.status, overdue.error).toBe("answered");
    expect(cited(overdue), overdue.resultJson).toBe(true);
    const tickets = await askAs(
      request,
      s,
      s.k,
      "Which accounts have open tickets?",
    );
    expect(tickets.status, tickets.resultJson).toBe("cannot_answer");
    const pick = await request.post(`${onto(s)}/questions`, {
      headers: auth(s.k),
      data: {
        question: "Which accounts have open tickets?",
        clientToken: randomUUID(),
        scope: { pick: { subgraphs: ["core"] } },
      },
    });
    const r = await refusal(pick);
    expect(r.status).toBe(400);
    expect(r.message).toContain(
      "scope.pick names `core`, which is not a subgraph of this ontology you can read",
    );
  });

  test("bad grants are refused with their reasons and words", async ({
    request,
  }) => {
    const s = readState();
    let r = await refusal(
      await putGrants(request, s, s.k, ["billing", "nope"]),
    );
    expect(r).toMatchObject({
      status: 400,
      code: 9,
      reason: "FOUNDRY_SUBGRAPH_NOT_LOADED",
    });
    expect(r.message).toContain(
      'the ontology\'s current load has no subgraph "nope"',
    );
    r = await refusal(await putGrants(request, s, s.k, ["Billing"]));
    expect(r).toMatchObject({ status: 400, code: 3 });
    expect(r.message).toContain(
      "subgraph names are lowercase letters, digits and underscores",
    );
    r = await refusal(
      await putGrants(
        request,
        s,
        s.k,
        Array.from({ length: 101 }, (_, i) => `s${i}`),
      ),
    );
    expect(r).toMatchObject({ status: 400, code: 3 });
    expect(r.message).toContain(
      "a principal holds at most 100 subgraph grants",
    );
    // A deleted ontology: one made on a database of its own, then deleted.
    const { projects } = await ok<{ projects?: { id: string }[] }>(
      await request.get(`${BASE}/v1/projects?workspaceId=${s.ws}`, {
        headers: OWNER,
      }),
      "projects",
    );
    const slug = `gone-${randomUUID().slice(0, 8)}`;
    const { tenant } = await ok<{ tenant: { id: string } }>(
      await request.post(`${BASE}/v1/tenants`, {
        headers: OWNER,
        data: { projectId: projects![0]!.id, name: slug, slug },
      }),
      "tenant",
    );
    const { ontology: gone } = await ok<{ ontology: { id: string } }>(
      await request.post(`${foundry(s.ws)}/ontologies`, {
        headers: OWNER,
        data: {
          name: "Gone soon",
          tenantId: tenant.id,
          clientToken: randomUUID(),
        },
      }),
      "ontology",
    );
    await ok(
      await request.delete(`${foundry(s.ws)}/ontologies/${gone.id}`, {
        headers: OWNER,
      }),
      "delete ontology",
    );
    r = await refusal(
      await putGrants(request, s, s.k, ["billing"], [], gone.id),
    );
    expect(r).toMatchObject({ status: 404, code: 5 });
    expect(r.message).toContain("the ontology was not found");
    // None of them changed what it holds.
    expect(
      states(rowsOf((await listed(request, s)).subgraphGrants, s.k)),
    ).toEqual({
      billing: ACTIVE,
    });
  });
});

test.describe("access-off", () => {
  test.skip(phase !== "access-off");

  test("with the flag off a held grant reads and lists, a new one is refused, and removing works", async ({
    request,
  }) => {
    const s = readState();
    const all = await listed(request, s);
    expect(all.subgraphGrantsOn).toBeFalsy();
    expect(states(rowsOf(all.subgraphGrants, s.k))).toEqual({
      billing: ACTIVE,
    });
    expect(await countAs(request, s, s.k, "Invoice")).toBeGreaterThan(0);
    const r = await refusal(
      await putGrants(request, s, s.k, ["billing", "core"]),
    );
    expect(r).toMatchObject({
      status: 400,
      code: 9,
      reason: "FOUNDRY_SUBGRAPH_SPLIT_OFF",
    });
    expect(r.message).toContain("granting subgraphs is off in this deployment");
    // A save without the field leaves the rows; one with none removes them.
    await ok(
      await putGrants(request, s, s.k, undefined),
      "save without subgraphs",
    );
    expect(
      states(rowsOf((await listed(request, s)).subgraphGrants, s.k)),
    ).toEqual({
      billing: ACTIVE,
    });
    const removed = await ok<SetFoundryAccessGrantsResponse>(
      await putGrants(request, s, s.k, []),
      "remove",
    );
    expect(removed.subgraphGrants ?? []).toEqual([]);
    expect((await countAs(request, s, s.k, "Invoice")) ?? 0).toBe(0);
  });
});

test.describe("access-on", () => {
  test.skip(phase !== "access-on");

  test("billing granted again, then core: accounts, the bridge and the documents follow", async ({
    request,
  }) => {
    const s = readState();
    expect((await listed(request, s)).subgraphGrantsOn).toBe(true);
    await ok(
      await putGrants(request, s, s.k, ["billing"]),
      "grant billing again",
    );
    expect(await countAs(request, s, s.k, "Invoice")).toBeGreaterThan(0);
    const both = await ok<SetFoundryAccessGrantsResponse>(
      await putGrants(request, s, s.k, ["billing", "core"]),
      "grant core",
    );
    expect(states(both.subgraphGrants)).toEqual({
      billing: ACTIVE,
      core: ACTIVE,
    });
    expect(await countAs(request, s, s.k, "Account")).toBeGreaterThan(0);
    const view = await viewAs(request, s, s.k);
    expect(hasKey(view, "subscription_of")).toBe(true);
    expect(hasKey(view, "usage_of")).toBe(false);
    expect(await documentAs(request, s, s.k)).toBe(200);
    expect(await subgraphsAs(request, s, s.k)).toEqual({
      ontology: ["billing", "core"],
      version: ["billing", "core"],
    });
    const tickets = await askAs(
      request,
      s,
      s.k,
      "Which accounts have open tickets?",
    );
    expect(tickets.status, tickets.resultJson).toBe("answered");
  });
});

test.describe("access-move", () => {
  test.skip(phase !== "access-move");

  test("a version that moves usage's table into billing: the gain and the loss, then reads follow it", async ({
    request,
  }) => {
    const s = readState();
    const usageInBilling: OntologyPartition = {
      subgraphs: {
        core: ACME_SPLIT.subgraphs.core!,
        billing: {
          description:
            "Plans, subscriptions, invoices and monthly product usage.",
          uses: ["core"],
        },
      },
      homes: {
        types: { ...ACME_SPLIT.homes.types, MonthlyUsage: "billing" },
      },
    };
    const split2 = await revise(request, s, s.split, usageInBilling);
    writeState({ ...s, split2 });
    const preview = await ok<PreviewFoundryAccessChangeResponse>(
      await request.post(`${foundry(s.ws)}/access:preview`, {
        headers: OWNER,
        data: {
          change: {
            loadVersion: { ontologyId: s.ontologyId, versionId: split2 },
          },
        },
      }),
      "preview",
    );
    console.log(`preview: ${JSON.stringify(preview)}`);
    const gain = (preview.gains || []).find(
      (g) => g.principal?.id === s.k.id && g.subgraph?.subgraph === "billing",
    );
    expect(gain, JSON.stringify(preview)).toBeTruthy();
    expect(gain!.added).toContainEqual(
      expect.objectContaining({ kind: "KIND_TABLE", table: "product_usage" }),
    );
    expect(preview.losses).toContainEqual(
      expect.objectContaining({
        principal: expect.objectContaining({ id: s.k2.id }),
        subgraph: expect.objectContaining({ subgraph: "usage" }),
      }),
    );
    expect((await countAs(request, s, s.k, "MonthlyUsage")) ?? 0).toBe(0);
    await makeCurrent(request, s, split2);
    expect(await countAs(request, s, s.k, "MonthlyUsage")).toBeGreaterThan(0);
    const all = await listed(request, s);
    expect(states(rowsOf(all.subgraphGrants, s.k2))).toEqual({
      usage: NOT_IN_VERSION,
    });
    expect((await countAs(request, s, s.k2, "MonthlyUsage")) ?? 0).toBe(0);
  });
});

test.describe("access-unsplit", () => {
  test.skip(phase !== "access-unsplit");

  test("the unsplit version stops every grant; the split brings them back", async ({
    request,
  }) => {
    const s = readState();
    await makeCurrent(request, s, s.whole);
    const off = await listed(request, s);
    expect(states(rowsOf(off.subgraphGrants, s.k))).toEqual({
      billing: NOT_IN_VERSION,
      core: NOT_IN_VERSION,
    });
    expect((await countAs(request, s, s.k, "Invoice")) ?? 0).toBe(0);
    await makeCurrent(request, s, s.split);
    const on = await listed(request, s);
    expect(states(rowsOf(on.subgraphGrants, s.k))).toEqual({
      billing: ACTIVE,
      core: ACTIVE,
    });
    expect(states(rowsOf(on.subgraphGrants, s.k2))).toEqual({ usage: ACTIVE });
    expect(await countAs(request, s, s.k, "Invoice")).toBeGreaterThan(0);
    expect(await countAs(request, s, s.k2, "MonthlyUsage")).toBeGreaterThan(0);
  });
});

test.describe("access-delete", () => {
  test.skip(phase !== "access-delete");

  test("revoking a credential takes its subgraph grants", async ({
    request,
  }) => {
    const s = readState();
    await ok(
      await request.delete(`${root(s.ws)}/service-credentials/${s.k.id}`, {
        headers: OWNER,
      }),
      "revoke",
    );
    expect(rowsOf((await listed(request, s)).subgraphGrants, s.k)).toEqual([]);
    expect(
      rowsOf((await listed(request, s)).subgraphGrants, s.k2),
    ).toHaveLength(1);
  });
});
