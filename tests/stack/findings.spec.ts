import { expect, test } from "@playwright/test";
import {
  call,
  findingsRun,
  hasOwnerToken,
  type Json,
  loadVersion,
  postgres,
  type Sample,
  sampleOntology,
  syncConnector,
} from "./findings-api";

// Decision discovery on the real stack with no AI provider (run.sh's default): the sample company's planted eval
// database, a load of the sample's ready-made draft, and the findings run that follows it, through the REST API as an
// owner calls it. Insights and Health show; a week on, the same version loaded again shows changes; the swarm is
// left out and the run says why. tests/stack/findings-record.spec.ts records the same data for the detectors' tests.

test.describe.configure({ mode: "serial" });
test.skip(
  !hasOwnerToken() || !!process.env.FINDINGS_RECORD,
  "run through tests/stack/run.sh, which gives the disposable owner token",
);
test.use({ trace: "off" });

let sample: Sample;

const words = (finding: Json) =>
  (finding.segments ?? []).map((s: Json) => s.text ?? "").join("");

test.beforeAll(async () => {
  sample = await sampleOntology("Acme findings", "acme-eval-db");
});

test("a load's findings run shows insights and Data health, and says why the swarm was left out", async () => {
  const { findings, latestRun, enabled } = await findingsRun(
    sample,
    await loadVersion(sample),
  );
  expect(enabled).toBe(true);
  const insights = findings.filter(
    (x: Json) => x.kind === "FOUNDRY_FINDING_KIND_INSIGHT",
  );
  expect(insights.length).toBeGreaterThan(0);
  const families = new Set(insights.map((x: Json) => x.family));
  // the planted concentration and outlier are in the sample company's eval data
  expect(families).toContain("FOUNDRY_FINDING_FAMILY_CONCENTRATION");
  expect(families).toContain("FOUNDRY_FINDING_FAMILY_OUTLIER");
  expect(insights.map(words).join("\n")).toMatch(/38%/);
  // Data health: breaks and coverage are insights on their own tab
  expect(
    insights.some((x: Json) => x.tab === "FOUNDRY_FINDING_TAB_HEALTH"),
  ).toBe(true);
  // no AI provider: nothing is billed, every finding comes from the detectors, and the run says the swarm was left out
  expect(latestRun.agent).toBe("FOUNDRY_FINDING_AGENT_STATE_SKIPPED");
  expect(latestRun.agentReason).not.toBe("");
  expect(latestRun.usdMicros ?? "0").toBe("0");
  expect(
    findings.every((x: Json) => x.origin !== "FOUNDRY_FINDING_ORIGIN_SWARM"),
  ).toBe(true);
  expect(JSON.parse(latestRun.coverageJson).skip_counts).toBeDefined();
});

test("a week on, the same version loaded again shows changes", async () => {
  await call("PATCH", sample.f(`/connectors/${sample.connectorId}`), {
    config: postgres("acme-eval-db-7d", "acme"),
  });
  await syncConnector(sample);
  const { findings } = await findingsRun(sample, await loadVersion(sample));
  const changes = findings.filter(
    (x: Json) => x.kind === "FOUNDRY_FINDING_KIND_CHANGE",
  );
  expect(changes.length).toBeGreaterThan(0);
});
