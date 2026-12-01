import { expect, test } from "@playwright/test";
import { readFileSync } from "node:fs";
import { join } from "node:path";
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
  until,
} from "./findings-api";

// Decision discovery on the real stack with no AI provider (run.sh's default): the sample company's planted eval
// database, a load of the sample's ready-made draft, and the findings run that follows it, through the REST API as an
// owner calls it. Insights and Health show; a week on, the same version loaded again shows changes; the swarm is
// left out and the run says why. tests/stack/findings-record.spec.ts records the same data for the detectors' tests.

test.describe.configure({ mode: "serial" });
test.skip(
  !hasOwnerToken() ||
    !!process.env.FINDINGS_RECORD ||
    !!process.env.FOUNDRY_STACK_MODELS,
  "run through tests/stack/run.sh without models, which gives the disposable owner token",
);
test.use({ trace: "off" });

let sample: Sample;

const words = (finding: Json) =>
  (finding.segments ?? [])
    .map((s: Json) => s.text ?? s.value?.display ?? "")
    .join("");

test.beforeAll(async () => {
  sample = await sampleOntology("Acme findings", "acme-eval-db");
});

// A sample's ontology left in the workspace lets zz-integrations.spec.ts's upload of the Acme documents be accepted
// with no provider, where it expects "No AI provider".
test.afterAll(async () => {
  if (sample?.ontologyId) await call("DELETE", sample.o(""));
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
    findings.every((x: Json) => x.origin !== "FOUNDRY_FINDING_ORIGIN_AGENT"),
  ).toBe(true);
  expect(JSON.parse(latestRun.coverageJson).skip_counts).toBeDefined();
});

test("with the swarm switched on but no AI provider, the run is paused and the Decisions page says why", async ({
  page,
}) => {
  await call("PATCH", sample.f("/findings-settings"), { agentEnabled: true });
  const { settings } = await call("GET", sample.f("/findings-settings"));
  expect(settings.agentAvailable).toBe(false);
  const { findings, latestRun } = await findingsRun(
    sample,
    await loadVersion(sample),
  );
  expect(latestRun.agent).toBe("FOUNDRY_FINDING_AGENT_STATE_PAUSED");
  expect(latestRun.agentReason).toBe("not_configured");
  // insights, changes and leads are the detectors' and publish all the same
  expect(findings.length).toBeGreaterThan(0);
  await page.goto(`/decisions/${sample.ontologyId}`);
  await expect(
    page.getByText(/Decisions need an AI provider that takes several calls/),
  ).toBeVisible();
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

test("a load that lands while a run reads makes that run stale: it publishes nothing", async () => {
  const run = async () =>
    (await call("GET", sample.o("/findings?pageSize=1"))).latestRun;
  const first = await loadVersion(sample);
  // the run of the load is due a few minutes after it; an owner's Discover is once an hour and the earlier tests spent it
  const started = await until("a run reading the load", 20, async () => {
    const r = await run();
    return r?.loadId === first &&
      r.status === "FOUNDRY_FINDING_RUN_STATUS_RUNNING"
      ? r
      : undefined;
  });
  // a second load of the same version becomes the ontology's current one mid-run (an in-place write overlaps in the
  // same way): the run's answers are of a load that is no longer current
  const second = await loadVersion(sample);
  const ended = await until("the first run's end", 20, async () => {
    const r = (await call("GET", sample.o(`/findings?pageSize=1`))).latestRun;
    return r?.id !== started.id ||
      r.status !== "FOUNDRY_FINDING_RUN_STATUS_RUNNING"
      ? await call("GET", sample.o("/findings?pageSize=200"))
      : undefined;
  });
  const published = (ended.findings as Json[]).filter(
    (x) => x.runId === started.id,
  );
  expect(published, "the stale run opened no finding").toEqual([]);
  // the second load's own run publishes
  const { latestRun } = await findingsRun(sample, second);
  expect(latestRun.status).toBe("FOUNDRY_FINDING_RUN_STATUS_PUBLISHED");
});

// A hunt goal made as the criteria builder writes it (tests/findings/vc/hunt.json), with no AI provider: the criteria
// pass finds every lead the fund's predicate holds, and no model proposes a variant.
test.describe("the fund's hunt goal", () => {
  test.setTimeout(90 * 60_000);
  let made: Sample | undefined;
  test.afterAll(async () => {
    if (made) await call("DELETE", made.o(""));
  });

  test("gives every lead the predicate holds and no variants", async () => {
    const planted = JSON.parse(
      readFileSync(
        join(process.cwd(), "tests/findings/vc/planted.json"),
        "utf8",
      ),
    );
    const hunt = readFileSync(
      join(process.cwd(), "tests/findings/vc/hunt.json"),
      "utf8",
    );
    const fund = await sampleOntology("Fund hunt", "vc-db", "vc");
    made = fund;
    const loadId = await loadVersion(fund);
    // a hunt's criteria are checked against the loaded ontology
    const { goal } = await call("POST", fund.o("/goals"), {
      text: "Devtools seed and Series A companies in the EU we passed on, let go cold or knew of and never met, that later raised",
      hunt: { criteriaJson: hunt },
    });
    await findingsRun(fund, loadId);
    // the goal's own pass runs with the load's, once its hunt is due: ask for it as an owner does
    await call("POST", fund.o("/findings:discover"), { goalId: goal.id }).catch(
      () => undefined,
    );
    // no document is read with no AI provider: a round only a press release states is no lead
    const expected = (planted.leads as Json[]).filter(
      (l) => l.success_source === "table",
    );
    const label = (x: Json) =>
      `${x.lead?.subject?.id} ${x.lead?.subject?.label}`;
    const foundIn = (leads: Json[]) =>
      expected
        .filter((l) =>
          leads.some(
            (x) =>
              (l.company_ids as string[]).some((id) => label(x).includes(id)) ||
              label(x).includes(l.name),
          ),
        )
        .map((l) => l.domain)
        .sort();
    const want = expected.map((l) => l.domain).sort();
    // a pass publishes at most a run's cap of leads and carries on where it stopped: wait for the whole answer
    let leads: Json[] = [];
    await until("every lead", 40, async () => {
      leads =
        (
          await call(
            "GET",
            fund.o("/findings?kind=FOUNDRY_FINDING_KIND_LEAD&pageSize=200"),
          )
        ).findings ?? [];
      return foundIn(leads).length === want.length ? true : undefined;
    }).catch(async (e) => {
      const g = (await call("GET", fund.o("/goals"))).goals.find(
        (x: Json) => x.id === goal.id,
      );
      expect(
        foundIn(leads),
        `${e}; the pass: ${JSON.stringify(g?.hunt?.last)}`,
      ).toEqual(want);
    });
    expect(foundIn(leads)).toEqual(want);
    const goals = (await call("GET", fund.o("/goals"))).goals as Json[];
    expect(goals.find((g) => g.id === goal.id)?.hunt?.variants ?? []).toEqual(
      [],
    );
  });
});
