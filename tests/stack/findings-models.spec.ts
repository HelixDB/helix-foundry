import { expect, test } from "@playwright/test";
import { readFileSync } from "node:fs";
import { join } from "node:path";
import {
  call,
  findingsRun,
  hasOwnerToken,
  type Json,
  loadVersion,
  sampleOntology,
  until,
} from "./findings-api";

// Decision discovery with a model provider (run.sh, FOUNDRY_STACK_MODELS=1, which bills the key of that shell): the
// swarm's lenses and refuter on the sample company, decisions that publish only through the gate, and the hunter on
// the fund's hunt goal, which proposes variants and publishes no lead of its own. The spend is read from the
// product's own usage rows and held to the plan's caps (decision 8).

test.describe.configure({ mode: "serial" });
test.skip(
  !hasOwnerToken() || !process.env.FOUNDRY_STACK_MODELS,
  "run through tests/stack/run.sh with FOUNDRY_STACK_MODELS=1",
);
test.use({ trace: "off" });
test.setTimeout(90 * 60_000);

const SWARM_CAP_MICROS = 2_000_000;
// The at-risk renewals goal's measure: the subscriptions the rule renewal_due flags. A goal lens runs only for a metric
// goal whose query names a routed signal's types, so a goal of words alone never reaches one.
const RENEWALS_METRIC = {
  queryJson: JSON.stringify({
    start: { type: "Subscription" },
    filters: [{ at: 0, holds: "renewal_due" }],
    return: { count: { distinct_at: 0 } },
  }),
  pointer: "/count",
};
const HUNT_CAP_MICROS = 1_250_000;

let workspaceId = "";
// The month's findings spend as the product counts it for its cap (the usage report is not served in local mode).
const spentMicros = async (): Promise<number> => {
  const { settings } = await call(
    "GET",
    `/v1/workspaces/${workspaceId}/foundry/findings-settings`,
  );
  return Number(settings.spentUsdMicros ?? 0);
};
const note = (what: string, v: unknown) => {
  test.info().annotations.push({ type: what, description: JSON.stringify(v) });
  console.log(`NOTE ${what} ${JSON.stringify(v)}`);
};

test.beforeAll(async () => {
  workspaceId = (await call("GET", "/v1/workspaces")).workspaces[0].id;
  const f = (p: string) => `/v1/workspaces/${workspaceId}/foundry${p}`;
  await call("PATCH", f("/findings-settings"), { agentEnabled: true });
  const { settings } = await call("GET", f("/findings-settings"));
  expect(settings.agentAvailable, settings.agentUnavailableReason).toBe(true);
});

test("the swarm's lenses and refuter run on the sample company, and its decisions come through the gate", async () => {
  const s = await sampleOntology("Acme swarm", "acme-eval-db");
  const loadId = await loadVersion(s);
  // a metric is read once when the goal is made, so it needs the load
  await call("POST", s.o("/goals"), {
    text: "Contact at-risk renewals",
    metric: RENEWALS_METRIC,
  });
  const before = await spentMicros();
  const { findings, latestRun } = await findingsRun(s, loadId);
  const spent = (await spentMicros()) - before;
  const counts = JSON.parse(latestRun.countsJson);
  const coverage = JSON.parse(latestRun.coverageJson);
  note("acme.run", {
    agent: latestRun.agent,
    agentReason: latestRun.agentReason,
    usdMicros: latestRun.usdMicros,
    usageDelta: spent,
    counts,
    agentCoverage: coverage.agent,
    rejected: coverage.rejected,
    notebook: coverage.notebook,
  });
  expect(latestRun.agent, latestRun.agentReason).toBe(
    "FOUNDRY_FINDING_AGENT_STATE_RAN",
  );
  expect(coverage.agent.lenses).toBeGreaterThan(0);
  const lenses = (coverage.agent.ended ?? []).map((l: Json) => l.lens);
  expect(lenses.some((l: string) => l.startsWith("goal:"))).toBe(true);
  const written = (findings as Json[]).filter(
    (x) => x.origin === "FOUNDRY_FINDING_ORIGIN_AGENT",
  );
  // whether a model proposes a decision on a given run is not asserted: the notes carry the counts
  const decisions = written.filter(
    (x) => x.kind === "FOUNDRY_FINDING_KIND_DECISION",
  );
  note("acme.agentFindings", {
    findings: written.length,
    lenses: coverage.agent.ended,
    decisions: decisions.length,
    decisionRows: decisions.map((d) => ({
      family: d.family,
      text: ((d.segments ?? []) as Json[])
        .map(
          (g) =>
            `${g.text ?? ""}${(g.value as Json | undefined)?.display ?? ""}`,
        )
        .join(""),
    })),
    verifiedFlips: decisions.map(
      (d) =>
        ((d.decision?.flips ?? []) as Json[]).filter((fl) => fl.verified)
          .length,
    ),
  });
  // nothing the model wrote is published but through the gate: each carries the refuter's verdict, and the run's own
  // count of verified candidates covers every one of them
  for (const x of written) {
    expect(x.challenge).not.toBe("FOUNDRY_FINDING_CHALLENGE_NONE");
    expect(x.challenge).not.toBe("FOUNDRY_FINDING_CHALLENGE_UNSPECIFIED");
  }
  expect(counts.verified).toBeGreaterThanOrEqual(written.length);
  // a model proposes an insight, a change between two reads or a decision (plan §6 propose), never a lead
  expect(
    (findings as Json[]).every(
      (x) =>
        x.origin !== "FOUNDRY_FINDING_ORIGIN_AGENT" ||
        [
          "FOUNDRY_FINDING_KIND_DECISION",
          "FOUNDRY_FINDING_KIND_INSIGHT",
          "FOUNDRY_FINDING_KIND_CHANGE",
        ].includes(x.kind),
    ),
  ).toBe(true);
  // the run's spend: the run row and the usage rows agree, and stay under the plan's cap
  expect(Number(latestRun.usdMicros)).toBeGreaterThan(0);
  expect(Number(latestRun.usdMicros)).toBeLessThanOrEqual(SWARM_CAP_MICROS);
  expect(spent).toBeLessThanOrEqual(SWARM_CAP_MICROS);
});

test("the hunter proposes variants on the fund's hunt goal and publishes no lead", async () => {
  const hunt = readFileSync(
    join(process.cwd(), "tests/findings/vc/hunt.json"),
    "utf8",
  );
  const fund = await sampleOntology("Fund hunter", "vc-db", "vc");
  const before = await spentMicros();
  const loadId = await loadVersion(fund);
  const { goal } = await call("POST", fund.o("/goals"), {
    text: "Devtools seed and Series A companies in the EU we passed on, let go cold or knew of and never met, that later raised",
    hunt: { criteriaJson: hunt },
  });
  const first = await findingsRun(fund, loadId);
  const leadsOf = async () =>
    (
      await call(
        "GET",
        fund.o("/findings?kind=FOUNDRY_FINDING_KIND_LEAD&pageSize=200"),
      )
    ).findings ?? [];
  await call("POST", fund.o("/findings:discover"), { goalId: goal.id });
  const variants = await until("the hunter's variants", 60, async () => {
    const g = (await call("GET", fund.o("/goals"))).goals.find(
      (x: Json) => x.id === goal.id,
    );
    return g?.hunt?.variants?.length ? (g.hunt.variants as Json[]) : undefined;
  });
  const leads = (await leadsOf()) as Json[];
  const spent = (await spentMicros()) - before;
  note("vc.hunter", {
    variants: variants.map((v) => ({
      why: v.why,
      newSubjects: v.newSubjects,
      words: (v.words ?? [])
        .map((w: Json) => w.text ?? w.value?.display ?? "")
        .join(""),
    })),
    leads: leads.length,
    spentMicros: spent,
    firstRun: first.latestRun.agent,
  });
  expect(variants.length).toBeGreaterThan(0);
  expect(variants.length).toBeLessThanOrEqual(3);
  // every lead is the criteria pass's, derived by code from the confirmed criteria; nothing publishes under a variant
  // nobody confirmed
  for (const l of leads) {
    expect(l.origin).toBe("FOUNDRY_FINDING_ORIGIN_SEEDED");
    expect(l.lead.criteriaRev).toBe(1);
  }
  expect(spent).toBeLessThanOrEqual(HUNT_CAP_MICROS);
});
