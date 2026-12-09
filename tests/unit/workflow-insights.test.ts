import { describe, expect, it } from "vitest";
import { workflowDemo } from "../../mock/fixtures/workflow-demo";
import {
  insights,
  normalize,
  totalsOf,
  type InsightRun,
} from "../../mock/routes/workflow-insights";
import {
  MIN_SAMPLE,
  automationLabel,
  backedShare,
  callsPerRun,
  claimsOf,
  funnelSteps,
  funnelText,
  helpedShare,
  insightChange,
  insightSeries,
  isRunFilter,
  issueKey,
  metricText,
  neverCalled,
  notAssessed,
  principalKey,
  rollingDays,
  runBucket,
  runShown,
  runStarter,
  segmentStarter,
  starterKey,
  starterLabel,
  starterOf,
  starterText,
  verdictDay,
  verdictParts,
  verdictRuns,
  windowStart,
} from "@/web/areas/workflows/model";

// What a window of runs comes to (the mock's GetFoundryWorkflowInsights, the
// backend's rules) and what the Workflows pages make of it.

const NOW = new Date("2026-11-12T15:00:00Z");

let n = 0;
function run(
  at: string,
  o: {
    workflowId?: string;
    verdict?: string;
    open?: boolean;
    calls?: number;
    claims?: string[];
    gaps?: { kind: string; what: string }[];
    suggestions?: string[];
    key?: string;
    status?: string;
  } = {},
): InsightRun {
  n++;
  const verdict = o.verdict;
  return {
    id: `r${String(n).padStart(3, "0")}`,
    workflowId: o.workflowId || "w1",
    status: o.open ? "open" : "finished",
    startedAt: at,
    ...(o.key
      ? { startedByServiceCredentialId: o.key }
      : { startedByUserId: "u1" }),
    counts: { accesses: o.calls ?? 1, reads: o.calls ?? 1 },
    ...((verdict || o.status) && {
      assessment: {
        status: o.status || "done",
        ...(verdict && { verdict }),
        usdMicros: "1000",
        ...(verdict && {
          assessmentJson: JSON.stringify({
            verdict,
            summary: "s",
            claims: (o.claims || []).map((support) => ({
              text: "c",
              support,
              calls: [1],
            })),
            gaps: (o.gaps || []).map((g) => ({ ...g, calls: [1] })),
            suggestions: o.suggestions || [],
          }),
        }),
      },
    }),
  };
}

describe("workflow insights", () => {
  it("normalizes a gap's text: case, spacing and end punctuation aside", () => {
    expect(normalize("  No HEALTH   score on Customer. ")).toBe(
      "no health score on customer",
    );
    expect(normalize("Add x!?")).toBe("add x");
    expect(normalize("...")).toBe("");
  });

  it("counts a window of whole UTC days ending today, and the window before", () => {
    const runs = [
      run("2026-11-06T00:00:00Z", { verdict: "essential" }), // the first instant of a 7-day window
      run("2026-11-05T23:59:59Z", { verdict: "unused", calls: 0 }), // the window before
      run("2026-11-12T14:00:00Z", { open: true }),
      run("2026-10-29T23:00:00Z", { verdict: "helpful" }), // before both
    ];
    const got = insights(runs, { days: 7, now: NOW });
    expect(got.from).toBe("2026-11-06");
    expect(got.series?.map((d) => d.date)).toEqual([
      "2026-11-06",
      "2026-11-07",
      "2026-11-08",
      "2026-11-09",
      "2026-11-10",
      "2026-11-11",
      "2026-11-12",
    ]);
    expect(got.totals).toMatchObject({
      runs: 2,
      open: 1,
      finished: 1,
      assessed: 1,
      helped: 1,
    });
    // It never called the ontology: its old verdict counts nowhere.
    expect(got.previous).toMatchObject({
      runs: 1,
      assessed: 0,
      helped: 0,
      used: 0,
      neverCalled: 1,
    });
    expect(got.previous?.verdicts).toEqual([]);
    expect(got.series?.[0]?.totals?.runs).toBe(1);
    expect(got.series?.[6]?.totals?.open).toBe(1);
  });

  it("follows runs from start to the ontology helping, each step of the one before", () => {
    const at = "2026-11-12T10:00:00Z";
    const runs = [
      run(at, { open: true }),
      run(at, { status: "queued" }),
      run(at, { verdict: "unused", calls: 0 }),
      run(at, { verdict: "marginal" }),
      run(at, { verdict: "essential" }),
      run(at, { verdict: "helpful", key: "k1" }),
    ];
    const got = insights(runs, { days: 1, now: NOW });
    expect(got.funnel).toEqual({
      started: 6,
      finished: 5,
      used: 4,
      assessed: 3,
      helped: 2,
    });
    const steps = funnelSteps(got.funnel);
    expect(steps.map((s) => [s.key, s.runs])).toEqual([
      ["started", 6],
      ["finished", 5],
      ["used", 4],
      ["assessed", 3],
      ["helped", 2],
    ]);
    expect(steps[2]?.left).toEqual({
      runs: 1,
      share: 0.2,
      why: "didn’t call it",
    });
    expect(steps[3]?.left).toEqual({
      runs: 1,
      share: 0.25,
      why: "not assessed yet",
    });
    expect(got.agents?.map((a) => a.principal)).toEqual([
      { kind: "KIND_USER", id: "u1" },
      { kind: "KIND_SERVICE_CREDENTIAL", id: "k1" },
    ]);
  });

  it("counts claims, gaps by kind once a run, and what assessments cost", () => {
    const t = totalsOf([
      run("2026-11-12T10:00:00Z", {
        verdict: "helpful",
        claims: [
          "supported",
          "supported",
          "unsupported",
          "contradicted",
          "odd",
        ],
        gaps: [
          { kind: "missing_link", what: "a" },
          { kind: "missing_link", what: "b" },
        ],
      }),
      run("2026-11-12T10:00:00Z", {
        verdict: "marginal",
        gaps: [{ kind: "", what: "c" }],
      }),
    ]);
    expect(t).toMatchObject({
      claimsSupported: 2,
      claimsUnsupported: 1,
      claimsContradicted: 1,
      assessmentUsdMicros: "2000",
    });
    expect(t.gapKinds).toEqual([
      { kind: "missing_link", runs: 1 },
      { kind: "other", runs: 1 },
    ]);
    expect(t.verdicts).toEqual([
      { verdict: "helpful", runs: "1" },
      { verdict: "marginal", runs: "1" },
    ]);
  });

  it("counts a finished run that never called the ontology apart, whatever an old assessment said", () => {
    const at = "2026-11-12T10:00:00Z";
    const runs = [
      run(at, {
        verdict: "unused",
        calls: 0,
        claims: ["contradicted"],
        gaps: [{ kind: "missing_type", what: "Never read a thing" }],
        suggestions: ["Call the ontology"],
      }),
      run(at, { verdict: "unused", claims: ["unsupported"] }),
      run(at, { verdict: "helpful", claims: ["supported"] }),
      // Open, it may still call.
      run(at, { open: true, calls: 0 }),
    ];
    const got = insights(runs, { days: 1, now: NOW });
    expect(got.totals).toMatchObject({
      runs: 4,
      open: 1,
      finished: 3,
      used: 2,
      neverCalled: 1,
      assessed: 2,
      helped: 1,
      claimsSupported: 1,
      claimsUnsupported: 1,
      claimsContradicted: 0,
      // What the old assessment cost still counts.
      assessmentUsdMicros: "3000",
    });
    expect(got.totals?.verdicts).toEqual([
      { verdict: "helpful", runs: "1" },
      { verdict: "unused", runs: "1" },
    ]);
    expect(got.totals?.gapKinds).toEqual([]);
    expect(got.gaps).toEqual([]);
    expect(got.suggestions).toEqual([]);
    expect(helpedShare(got.totals)).toBe(0.5);
    expect(notAssessed(got.totals)).toBe(1);
    expect(runs.map(neverCalled)).toEqual([true, false, false, false]);
    expect(runs.map(runBucket)).toEqual([
      "not_called",
      "not_helped",
      "helped",
      "pending",
    ]);
  });

  it("groups recurring gaps and suggestions by their text, newest wording first", () => {
    const runs = [
      run("2026-11-10T10:00:00Z", {
        verdict: "marginal",
        workflowId: "w2",
        gaps: [{ kind: "missing_property", what: "No health score." }],
        suggestions: ["Add a score"],
      }),
      run("2026-11-11T10:00:00Z", {
        verdict: "marginal",
        gaps: [{ kind: "missing_data", what: "no health  score" }],
        suggestions: ["add a score."],
      }),
      run("2026-11-11T11:00:00Z", {
        verdict: "unused",
        gaps: [{ kind: "other", what: "Something else" }],
      }),
    ];
    const got = insights(runs, { days: 7, now: NOW });
    expect(got.gaps?.[0]).toMatchObject({
      kind: "missing_data",
      text: "no health  score",
      runs: 2,
      lastRunId: runs[1]!.id,
      workflowIds: ["w1", "w2"],
    });
    expect(got.suggestions?.[0]).toMatchObject({
      text: "add a score.",
      runs: 2,
    });
    expect(
      got.workflows?.map((w) => [w.workflowId, w.totals?.runs, w.topGap]),
    ).toEqual([
      ["w1", 2, "Something else"],
      ["w2", 1, "No health score."],
    ]);
    expect(
      insights(runs, { days: 7, now: NOW, workflowId: "w1" }).workflows,
    ).toEqual([]);
  });

  it("keeps the ten issues most runs named", () => {
    const runs = Array.from({ length: 12 }, (_, i) =>
      run("2026-11-12T10:00:00Z", {
        verdict: "marginal",
        gaps: Array.from({ length: i + 1 }, (_, j) => ({
          kind: "other",
          what: `gap ${j}`,
        })),
      }),
    );
    const gaps = insights(runs, { days: 1, now: NOW }).gaps || [];
    expect(gaps).toHaveLength(10);
    expect(gaps[0]).toMatchObject({ text: "gap 0", runs: 12 });
    expect(gaps[9]).toMatchObject({ text: "gap 9", runs: 3 });
  });

  it("seeds a demo the pages have trends to show from", () => {
    const demo = workflowDemo(NOW);
    expect(demo.workflows).toHaveLength(3);
    expect(demo.runs.length).toBeGreaterThan(100);
    expect(
      demo.runs.every((r) => Date.parse(r.startedAt) < NOW.getTime()),
    ).toBe(true);
    expect(workflowDemo(NOW)).toEqual(demo);
  });
});

describe("the Workflows pages' metrics", () => {
  const t = {
    runs: 10,
    assessed: 8,
    neverCalled: 1,
    helped: 6,
    claimsSupported: 9,
    claimsUnsupported: 2,
    claimsContradicted: 1,
    reads: 20,
    questions: 5,
    verdicts: [
      { verdict: "essential", runs: "4" },
      { verdict: "helpful", runs: "2" },
      { verdict: "unused", runs: "2" },
    ],
  };
  it("reads shares and rates, none with nothing to share", () => {
    expect(helpedShare(t)).toBe(0.75);
    expect(backedShare(t)).toBe(0.75);
    expect(callsPerRun(t)).toBe(2.5);
    expect(helpedShare({})).toBeUndefined();
    expect(backedShare({})).toBeUndefined();
    expect(callsPerRun({})).toBeUndefined();
  });

  it("reads a rate of few runs as the counts it comes from", () => {
    expect(metricText("helped", { assessed: 1, helped: 1 })).toEqual({
      text: "1 of 1",
      few: true,
    });
    expect(
      metricText("backed", {
        assessed: 1,
        claimsSupported: 10,
        claimsUnsupported: 1,
      }),
    ).toEqual({ text: "10 of 11", few: true });
    expect(metricText("helped", { assessed: 20, helped: 15 })).toEqual({
      text: "75%",
      few: false,
    });
    expect(metricText("helped", {})).toEqual({ text: "—", few: false });
    expect(metricText("runs", { runs: 1200 })).toEqual({
      text: "1,200",
      few: false,
    });
    expect(metricText("misleading", { runs: 3 })).toEqual({
      text: "—",
      few: false,
    });
    expect(metricText("misleading", t)).toEqual({ text: "0", few: false });
    expect(claimsOf(t)).toBe(12);
    expect(verdictRuns(t, "essential")).toBe(4);
    expect(verdictRuns(undefined, "essential")).toBe(0);
  });

  it("says how a metric moved from the window before, and whether that is good", () => {
    const many = { runs: 20, assessed: 20, helped: 16 };
    expect(
      insightChange("helped", many, { runs: 10, assessed: 10, helped: 6 }),
    ).toEqual({ text: "▲ 20 pts", tone: "good" });
    // A rate of fewer than MIN_SAMPLE runs on either side moves nothing.
    expect(
      insightChange("helped", many, { assessed: MIN_SAMPLE - 1, helped: 1 }),
    ).toBeUndefined();
    expect(insightChange("helped", t, many)).toBeUndefined();
    expect(insightChange("runs", t, { runs: 20 })).toEqual({
      text: "▼ 10",
      tone: "bad",
    });
    expect(insightChange("runs", t, { runs: 10 })).toEqual({
      text: "No change",
      tone: "flat",
    });
    // Fewer misleading runs is good news.
    const misled = (n: number) => ({
      assessed: 5,
      verdicts: [{ verdict: "misleading", runs: String(n) }],
    });
    expect(insightChange("misleading", misled(1), misled(3))).toEqual({
      text: "▼ 2",
      tone: "good",
    });
    expect(insightChange("misleading", misled(2), misled(0))).toEqual({
      text: "▲ 2",
      tone: "bad",
    });
    expect(insightChange("misleading", misled(1), {})).toBeUndefined();
    expect(insightChange("backed", t, {})).toBeUndefined();
  });

  it("reads a rate over the days before each, so a day of few runs doesn't swing it", () => {
    const days = [
      { date: "d1", totals: { runs: 1, assessed: 1, helped: 1 } },
      { date: "d2", totals: { runs: 1, assessed: 1 } },
      { date: "d3", totals: {} },
      { date: "d4", totals: { runs: 2, assessed: 2, helped: 2 } },
    ];
    expect(insightSeries("helped", days, 2).map((d) => d.value)).toEqual([
      1, 0.5, 0, 1,
    ]);
    expect(insightSeries("helped", days).map((d) => d.value)).toEqual([
      1,
      0,
      undefined,
      1,
    ]);
    // Counts are each day's own.
    expect(insightSeries("runs", days, 7).map((d) => d.value)).toEqual([
      1, 1, 0, 2,
    ]);
    expect(insightSeries("helped", undefined)).toEqual([]);
    expect(rollingDays(7)).toBe(1);
    expect(rollingDays(30)).toBe(7);
  });

  it("says in a sentence where runs went when none left on the way", () => {
    expect(
      funnelText({ started: 1, finished: 1, used: 1, assessed: 1, helped: 1 }),
    ).toBe(
      "The run finished, called the ontology and was assessed, and the ontology helped.",
    );
    expect(
      funnelText({ started: 3, finished: 3, used: 3, assessed: 3, helped: 3 }),
    ).toMatch(/^Every run finished/);
    expect(
      funnelText({ started: 3, finished: 3, used: 2, assessed: 2, helped: 2 }),
    ).toBeUndefined();
    expect(funnelText({})).toBeUndefined();
  });

  it("charts runs by verdict and the shares by day", () => {
    expect(verdictDay({ date: "2026-11-12", totals: t })).toMatchObject({
      date: "2026-11-12",
      essential: 4,
      helpful: 2,
      marginal: 0,
      unused: 2,
      not_called: 1,
      pending: 1,
    });
    // The docs' example.
    expect(
      verdictDay({
        date: "d",
        totals: {
          runs: 4,
          assessed: 1,
          neverCalled: 2,
          verdicts: [{ verdict: "helpful", runs: "1" }],
        },
      }),
    ).toEqual({
      date: "d",
      essential: 0,
      helpful: 1,
      marginal: 0,
      unused: 0,
      misleading: 0,
      not_called: 2,
      pending: 1,
    });
    expect(notAssessed({ runs: 1, assessed: 1, neverCalled: 1 })).toBe(0);
    expect(
      insightSeries("helped", [
        { date: "d1", totals: t },
        { date: "d2", totals: {} },
      ]),
    ).toEqual([
      { date: "d1", value: 0.75 },
      { date: "d2", value: undefined },
    ]);
    expect(verdictParts(t).map((p) => [p.verdict, p.share])).toEqual([
      ["essential", 0.5],
      ["helpful", 0.25],
      ["unused", 0.25],
    ]);
  });

  it("names who started runs", () => {
    const names = new Map([["k1", "Support agent"]]);
    expect(
      starterLabel({ kind: "KIND_SERVICE_CREDENTIAL", id: "k1" }, names, "u1"),
    ).toBe("Support agent");
    expect(
      starterLabel({ kind: "KIND_SERVICE_CREDENTIAL", id: "k2" }, names, "u1"),
    ).toBe("An agent’s key");
    expect(starterLabel({ kind: "KIND_USER", id: "u1" }, names, "u1")).toBe(
      "You",
    );
    expect(starterLabel({ kind: "KIND_USER", id: "u2" }, names, "u1")).toBe(
      "A member",
    );
    expect(starterLabel(undefined, names, "u1")).toBe("Someone");
  });
});

describe("a workflow's runs list", () => {
  const at = "2026-11-12T10:00:00Z";
  it("files each run under one filter", () => {
    expect(runBucket(run(at, { open: true }))).toBe("pending");
    expect(runBucket(run(at, { status: "queued" }))).toBe("pending");
    expect(runBucket(run(at, { status: "failed" }))).toBe("pending");
    expect(runBucket(run(at, { verdict: "later" }))).toBe("pending");
    expect(runBucket(run(at, { verdict: "essential" }))).toBe("helped");
    expect(runBucket(run(at, { verdict: "helpful" }))).toBe("helped");
    expect(runBucket(run(at, { verdict: "marginal" }))).toBe("not_helped");
    expect(runBucket(run(at, { verdict: "unused" }))).toBe("not_helped");
    expect(runBucket(run(at, { verdict: "misleading" }))).toBe("misleading");
    // A finished run that never called the ontology, whatever its old
    // assessment said, or none; open, it may still call it.
    expect(runBucket(run(at, { verdict: "unused", calls: 0 }))).toBe(
      "not_called",
    );
    expect(runBucket(run(at, { verdict: "helpful", calls: 0 }))).toBe(
      "not_called",
    );
    expect(runBucket(run(at, { calls: 0 }))).toBe("not_called");
    expect(runBucket(run(at, { open: true, calls: 0 }))).toBe("pending");
    expect(isRunFilter("not_called")).toBe(true);
    expect(isRunFilter("misleading")).toBe(true);
    expect(isRunFilter("toString")).toBe(false);
    expect(isRunFilter(null)).toBe(false);
  });

  it("starts a window on its first whole UTC day, as the insights count", () => {
    expect(new Date(windowStart(7, NOW)).toISOString()).toBe(
      "2026-11-06T00:00:00.000Z",
    );
    expect(new Date(windowStart(1, NOW)).toISOString()).toBe(
      "2026-11-12T00:00:00.000Z",
    );
  });

  it("matches a gap's text as the backend does", () => {
    expect(issueKey("  No HEALTH   score on Customer. ")).toBe(
      normalize("  No HEALTH   score on Customer. "),
    );
    expect(issueKey("Add x!?")).toBe("add x");
  });

  it("shows the runs of the window, who, filter and gap asked for", () => {
    const from = windowStart(7, NOW);
    const named = run(at, {
      verdict: "misleading",
      key: "k1",
      gaps: [{ kind: "missing_property", what: "No health score." }],
      suggestions: ["Add a health_score"],
    });
    const plain = run(at, { verdict: "helpful" });
    const old = run("2026-11-01T10:00:00Z", { verdict: "helpful" });
    const q = (o: Partial<Parameters<typeof runShown>[1]>) => ({
      from,
      filter: "all" as const,
      ...o,
    });
    expect(runShown(named, q({}))).toBe(true);
    expect(runShown(old, q({}))).toBe(false);
    expect(runShown({ ...plain, startedAt: undefined }, q({}))).toBe(false);
    expect(runShown(named, q({ filter: "misleading" }))).toBe(true);
    expect(runShown(plain, q({ filter: "misleading" }))).toBe(false);
    const k1 = { kind: "KIND_SERVICE_CREDENTIAL" as const, id: "k1" };
    expect(runShown(named, q({ who: { principal: k1 } }))).toBe(true);
    expect(runShown(plain, q({ who: { principal: k1 } }))).toBe(false);
    // An automation's runs are its own, never its owner's.
    const auto = {
      ...plain,
      workflowId: "wf-auto",
      automationRunId: "arun-1",
    };
    const digest = { automationId: "a1", name: "Weekly digest" };
    const u1 = { kind: "KIND_USER" as const, id: "u1" };
    expect(runShown(auto, q({ who: { principal: u1 } }))).toBe(false);
    expect(runShown(plain, q({ who: { principal: u1 } }))).toBe(true);
    expect(
      runShown(auto, q({ who: { automation: digest, workflowId: "wf-auto" } })),
    ).toBe(true);
    expect(
      runShown(
        plain,
        q({ who: { automation: digest, workflowId: "wf-auto" } }),
      ),
    ).toBe(false);
    expect(runShown(named, q({ issue: "no health score" }))).toBe(true);
    expect(runShown(named, q({ issue: "add a health_score" }))).toBe(true);
    expect(runShown(plain, q({ issue: "no health score" }))).toBe(false);
    // A run that never called the ontology named no gap, whatever its old
    // assessment said, as the insights count it.
    const silent = { ...named, counts: { accesses: 0 } };
    expect(runShown(silent, q({ issue: "no health score" }))).toBe(false);
    expect(runShown(silent, q({ filter: "not_called" }))).toBe(true);
    expect(starterOf(named)).toEqual(k1);
    expect(starterOf(plain)).toEqual({ kind: "KIND_USER", id: "u1" });
    expect(principalKey(k1)).toBe("KIND_SERVICE_CREDENTIAL:k1");
    expect(principalKey(undefined)).toBe("");
  });
});

// Foundry's runs for an automation count by the automation, apart from what
// its owner started themselves, and the pages name them so.
describe("an automation's runs among who started them", () => {
  const digest = { automationId: "a1", name: "Weekly digest" };
  it("counts an automation's runs apart from its owner's own", () => {
    const mine = run("2026-11-12T10:00:00Z", { verdict: "helpful" });
    const auto = (at: string) => ({
      ...run(at, { verdict: "essential", workflowId: "wf-auto" }),
      startedByUserId: mine.startedByUserId,
      automationRunId: `arun-${at}`,
      automation: digest,
    });
    const got = insights(
      [mine, auto("2026-11-12T11:00:00Z"), auto("2026-11-12T12:00:00Z")],
      {
        days: 7,
        now: NOW,
      },
    );
    expect(got.agents).toHaveLength(2);
    expect(got.agents?.[0]?.automation).toEqual(digest);
    expect(got.agents?.[0]?.workflowId).toBe("wf-auto");
    expect(got.agents?.[0]?.totals?.runs).toBe(2);
    expect(got.agents?.[0]?.principal).toEqual(starterOf(mine));
    expect(got.agents?.[1]?.automation).toBeUndefined();
    expect(got.agents?.[1]?.totals?.runs).toBe(1);
  });

  it("names and keys an automation as a starter", () => {
    const seg = {
      automation: digest,
      workflowId: "wf-auto",
      principal: { kind: "KIND_USER" as const, id: "u1" },
    };
    const s = segmentStarter(seg);
    expect(s).toEqual({ automation: digest, workflowId: "wf-auto" });
    expect(starterKey(s)).toBe("automation:a1");
    expect(starterText(s, new Map(), "u1")).toBe(
      "Foundry agent: Weekly digest",
    );
    expect(automationLabel({ ...digest, deleted: true })).toBe(
      "Foundry agent: Weekly digest (deleted)",
    );
    expect(automationLabel({ automationId: "a2" })).toBe(
      "Foundry agent: unnamed",
    );
    const person = segmentStarter({
      principal: { kind: "KIND_USER", id: "u1" },
    });
    expect(person).toEqual({ principal: { kind: "KIND_USER", id: "u1" } });
    expect(starterKey(person)).toBe("KIND_USER:u1");
    expect(starterText(person, new Map(), "u1")).toBe("You");
    expect(segmentStarter({})).toBeUndefined();
    expect(starterKey(undefined)).toBe("");
    expect(starterText(undefined, new Map(), "u1")).toBe("Someone");
  });

  it("says who started a run: its automation, for an automation's workflow", () => {
    const r = {
      id: "r",
      workflowId: "wf-auto",
      status: "finished",
      startedByUserId: "u1",
    };
    expect(runStarter({ ...r, automationRunId: "arun" }, digest)).toEqual({
      automation: digest,
      workflowId: "wf-auto",
    });
    expect(runStarter(r, digest)).toEqual({
      principal: { kind: "KIND_USER", id: "u1" },
    });
    expect(runStarter({ ...r, automationRunId: "arun" }, null)).toEqual({
      principal: { kind: "KIND_USER", id: "u1" },
    });
  });
});
