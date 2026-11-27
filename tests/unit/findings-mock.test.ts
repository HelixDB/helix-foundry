import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { HttpMethod } from "@/shared/route-template";
import { compileTemplate, matchTemplate } from "@/shared/route-template";
import type { MockReply } from "../../mock/http";
import type {
  Finding,
  FindingsSummary,
  FindingRun,
} from "../../mock/findings/types";
import { routes } from "../../mock/routes";
import { config, db, resetState } from "../../mock/state";
import { swaggerProblems } from "./support/swagger";

// The mock's findings routes behave as the backend's (api/findings.go): what
// a run published as the caller may see it, the lifecycle's decisions, a
// person's re-check with its limits, Hunt now, the sidebar's counts and the
// settings, with the knobs the plan names (mock/findings/store.ts).

const compiled = routes.map((r) => ({ ...r, c: compileTemplate(r.path) }));
type Reply = MockReply & { body: any };
async function call(
  method: HttpMethod,
  path: string,
  body?: unknown,
  userId = "usr_ada",
): Promise<Reply> {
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
    })) as Reply;
  }
  throw new Error(`no mock route for ${method} ${path}`);
}

const F = "/v1/workspaces/ws_acme/foundry",
  O = `${F}/ontologies/ont_acme_contracts`;
const eve = (m: HttpMethod, p: string, b?: unknown) => call(m, p, b, "usr_eve");
const knob = (k: Record<string, unknown>) => Object.assign(config, k);
const list = async (q = "") => (await call("GET", `${O}/findings${q}`)).body;
const findings = async (q = ""): Promise<Finding[]> =>
  (await list(q)).findings;
const by = (all: Finding[], kind: string) =>
  all.filter((f) => f.kind === `FOUNDRY_FINDING_KIND_${kind}`);
const status = (f: Finding) => f.status.replace("FOUNDRY_FINDING_STATUS_", "");

/** Customer contracts' version 3 loaded and current. */
async function loaded() {
  knob({ loadStepMs: 50 });
  const load = (
    await call("POST", `${O}/loads`, {
      versionId: "ver_seed_3",
      clientToken: "l",
    })
  ).body.load;
  vi.setSystemTime(Date.now() + 10_000);
  expect((await call("GET", `${O}/loads/${load.id}`)).body.load).toMatchObject({
    status: "ready",
    current: true,
  });
  return load.id as string;
}

beforeEach(() => {
  vi.useFakeTimers({ toFake: ["Date"] });
  vi.setSystemTime(new Date("2026-11-04T12:00:00Z"));
  resetState();
});
afterEach(() => vi.useRealTimers());

describe("the list", () => {
  it("is empty, with no run, before the ontology has a load", async () => {
    const r = await list();
    expect(r).toMatchObject({ findings: [], enabled: true });
    expect(r.latestRun).toBeUndefined();
  });

  it("serves a published run in the store's order, as the swagger writes it", async () => {
    const load = await loaded();
    const r = await list();
    expect(swaggerProblems(r, "v1ListFoundryFindingsResponse")).toEqual([]);
    const all: Finding[] = r.findings;
    expect(all.map((f) => f.kind.replace("FOUNDRY_FINDING_KIND_", ""))).toEqual(
      expect.arrayContaining(["INSIGHT", "LEAD"]),
    );
    expect(all.every((f) => status(f) === "NEW")).toBe(true);
    expect(all.map((f) => f.score.score)).toEqual(
      [...all.map((f) => f.score.score)].sort((a, b) => b - a),
    );
    expect(all.every((f) => f.loadId === load && !f.proof)).toBe(true);
    const run: FindingRun = r.latestRun;
    expect(run).toMatchObject({
      loadId: load,
      status: "FOUNDRY_FINDING_RUN_STATUS_PUBLISHED",
      agent: "FOUNDRY_FINDING_AGENT_STATE_RAN",
    });
    expect(run.countsJson).toBeDefined();
  });

  it("filters by kind, tab, goal and subject, and pages", async () => {
    await loaded();
    const leads = await findings("?kind=FOUNDRY_FINDING_KIND_LEAD");
    expect(leads).toHaveLength(3);
    expect(
      await findings("?tab=FOUNDRY_FINDING_TAB_HEALTH"),
    ).toSatisfy((a: Finding[]) =>
      a.every((f) => f.tab === "FOUNDRY_FINDING_TAB_HEALTH"),
    );
    expect(await findings(`?goalId=${leads[0]!.goalId}`)).toHaveLength(3);
    const one = leads[0]!.lead!.subject;
    expect(
      (await findings(`?subject=${one.type}:${one.id}`)).map(
        (f) => f.fingerprint,
      ),
    ).toEqual([leads[0]!.fingerprint]);
    const first = await list("?pageSize=2");
    expect(first.findings).toHaveLength(2);
    expect(first.nextPageToken).not.toBe("");
    const second = await list(`?pageSize=2&pageToken=${first.nextPageToken}`);
    expect(second.findings[0].fingerprint).not.toBe(
      first.findings[0].fingerprint,
    );
  });

  it("refuses what the backend refuses", async () => {
    await loaded();
    for (const q of [
      "?pageSize=-1",
      "?status=FOUNDRY_FINDING_STATUS_UNSPECIFIED",
      "?subject=nocolon",
      "?pageToken=nope",
      "?kind=FOUNDRY_FINDING_KIND_NOPE",
    ])
      expect((await call("GET", `${O}/findings${q}`)).status).toBe(400);
  });
});

describe("a finding", () => {
  it("carries its proof when got, and not in the list", async () => {
    await loaded();
    const [f] = await findings();
    const got = (await call("GET", `${O}/findings/${f!.fingerprint}`)).body;
    expect(swaggerProblems(got, "v1FoundryFindingResponse")).toEqual([]);
    expect(JSON.parse(got.finding.proof.json)).toHaveProperty("evidence");
    expect((await call("GET", `${O}/findings/nope`)).status).toBe(404);
  });
});

describe("the sidebar's counts", () => {
  it("count the open findings by kind and tab", async () => {
    await loaded();
    const r = (await call("GET", `${F}/findings-summary`)).body;
    expect(swaggerProblems(r, "v1GetFoundryFindingsSummaryResponse")).toEqual(
      [],
    );
    const [s]: FindingsSummary[] = r.ontologies;
    expect(s!.ontologyId).toBe("ont_acme_contracts");
    const total = (await findings()).length;
    expect(s!.counts!.reduce((n, c) => n + Number(c.open), 0)).toBe(total);
  });
});
