import { describe, expect, it } from "vitest";
import { ApiError, sentence } from "@/web/api";
import {
  HOLD_ACTION_WORDS,
  LANE_WORDS,
  SUBGRAPH_STATUS_WORDS,
  continueOf,
  estimateLine,
  expandPlan,
  holdCopy,
  parseProposal,
  planBaseOf,
  planLanes,
  planReason,
  sourceKey,
  subgraphHue,
  subgraphStatus,
  unverifiedSubgraphs,
  validatePlanDraft,
  type BaseSubgraph,
  type HoldAction,
} from "@/web/areas/ontology/plan-model";
import * as subgraphs from "@/web/areas/ontology/subgraphs";
import type * as wfe from "@/shared/wfe";

const table = (t: string, connectorId = "c1"): wfe.PlanSourceRef => ({
  table: { connectorId, table: t },
});
const entry = (
  name: string,
  over: Partial<wfe.PlanEntry> = {},
): wfe.PlanEntry => ({
  name,
  description: `${name} things`,
  sources: [table(name)],
  mode: "draft",
  ...over,
});
const STATUS = {
  queued: "ONTOLOGY_GENERATION_STATUS_QUEUED",
  running: "ONTOLOGY_GENERATION_STATUS_RUNNING",
  succeeded: "ONTOLOGY_GENERATION_STATUS_SUCCEEDED",
  failed: "ONTOLOGY_GENERATION_STATUS_FAILED",
  cancelled: "ONTOLOGY_GENERATION_STATUS_CANCELLED",
  needsInput: "ONTOLOGY_GENERATION_STATUS_NEEDS_INPUT",
} as const;
const step = (
  generationId: string,
  e: number | undefined,
  status: wfe.OntologyGenerationStatus,
  over: Partial<wfe.PlanStep> = {},
): wfe.PlanStep => ({
  generationId,
  entry: e,
  mode: "draft",
  status,
  ...over,
});
const ENTRIES = [entry("core"), entry("sales", { uses: ["core"] })];
const running = (
  steps: wfe.PlanStep[],
  over: Partial<wfe.OntologyPlan> = {},
): wfe.OntologyPlan =>
  ({
    id: "p1",
    state: "running",
    plan: { entries: ENTRIES },
    steps,
    ...over,
  }) as wfe.OntologyPlan;
const holding = (
  holdReason: wfe.HoldReason,
  over: Record<string, unknown> = {},
): wfe.OntologyPlan =>
  ({
    id: "p1",
    state: "holding",
    holdReason,
    plan: { entries: ENTRIES },
    steps: [],
    ...over,
  }) as wfe.OntologyPlan;

describe("planLanes", () => {
  it("reads an entry with no step as planned, and a plan without entries as no lanes", () => {
    expect(planLanes(running([])).map((l) => l.state)).toEqual([
      "planned",
      "planned",
    ]);
    expect(planLanes({ id: "p", state: "proposed" })).toEqual([]);
    expect(planLanes(running([]))[0]).toEqual({
      entry: 0,
      name: "core",
      mode: "draft",
      usdMicros: 0,
      elapsedSecs: 0,
      steps: 0,
      state: "planned",
    });
  });

  it("reads each entry by its newest step: drafted, drafting with its live spend", () => {
    const lanes = planLanes(
      running([
        step("g1", undefined, STATUS.succeeded, {
          finished: true,
          resultVersionId: "v1",
          spentUsdMicros: "1200000",
          progress: { elapsedSecs: 300, usd: 1.2 },
        }),
        step("g2", 1, STATUS.running, {
          spentUsdMicros: "500000",
          progress: { elapsedSecs: 60, usd: 0.25 },
        }),
      ]),
    );
    expect(lanes[0]).toMatchObject({
      state: "drafted",
      generationId: "g1",
      versionId: "v1",
      usdMicros: 1_200_000,
      elapsedSecs: 300,
      steps: 1,
    });
    expect(lanes[1]).toMatchObject({
      state: "drafting",
      generationId: "g2",
      queued: false,
      usdMicros: 750_000,
      elapsedSecs: 60,
      progress: { elapsedSecs: 60, usd: 0.25 },
    });
  });

  it("reads a queued step as drafting, queued, and an unknown status the same", () => {
    const [queued] = planLanes(running([step("g1", 0, STATUS.queued)]));
    expect(queued).toMatchObject({
      state: "drafting",
      queued: true,
      progress: null,
    });
    const [unknown] = planLanes(
      running([
        step("g1", 0, "ONTOLOGY_GENERATION_STATUS_UNSPECIFIED", {
          spentUsdMicros: "100",
          progress: { usd: 1 },
        }),
      ]),
    );
    expect(unknown).toMatchObject({ state: "drafting", queued: true });
    // Only a live step adds its attempt's progress to the spend.
    expect(unknown!.usdMicros).toBe(100);
  });

  it("links a step waiting for answers to its generation, with when Helix answers", () => {
    const [lane] = planLanes(
      running([
        step("g1", 0, STATUS.needsInput, {
          answersDueAt: "2026-12-24T00:00:00Z",
        }),
      ]),
    );
    expect(lane).toMatchObject({
      state: "needs_input",
      generationId: "g1",
      answersDueAt: "2026-12-24T00:00:00Z",
    });
    const [noDue] = planLanes(running([step("g1", 0, STATUS.needsInput)]));
    expect(noDue).toMatchObject({ answersDueAt: null });
  });

  it("reads failed and cancelled steps as failed, with why", () => {
    expect(
      planLanes(
        running([step("g1", 0, STATUS.failed, { error: "the model refused" })]),
      )[0],
    ).toMatchObject({ state: "failed", error: "the model refused" });
    expect(planLanes(running([step("g1", 0, STATUS.failed)]))[0]).toMatchObject(
      { state: "failed", error: "This step failed." },
    );
    expect(
      planLanes(running([step("g1", 0, STATUS.cancelled)]))[0],
    ).toMatchObject({ state: "failed", error: "This step was cancelled." });
  });

  it("reads a step that stopped early as stopped, and a retry after a failure by the retry", () => {
    const lanes = planLanes(
      running([
        step("g1", 0, STATUS.failed, { spentUsdMicros: "300000" }),
        step("g2", 0, STATUS.succeeded, {
          finished: false,
          spentUsdMicros: "200000",
        }),
      ]),
    );
    expect(lanes[0]).toMatchObject({
      state: "stopped",
      generationId: "g2",
      versionId: null,
      steps: 2,
      usdMicros: 500_000,
    });
  });

  it("reads a succeeded exports revision as the redraft to come while running, else by the entry's finished draft", () => {
    const steps = [
      step("g1", 0, STATUS.succeeded, {
        finished: true,
        resultVersionId: "v1",
      }),
      step("g2", 0, STATUS.succeeded, {
        mode: "exports",
        resultVersionId: "v2",
      }),
    ];
    expect(planLanes(running(steps))[0]).toMatchObject({
      state: "drafting",
      generationId: "g2",
      queued: true,
    });
    for (const state of ["holding", "cancelled"] as const)
      expect(
        planLanes({ ...running(steps), state } as wfe.OntologyPlan)[0],
      ).toMatchObject({
        state: "drafted",
        generationId: "g1",
        versionId: "v1",
      });
    // An exports revision with no finished draft before it (which a store
    // keeping its invariant never writes) reads as planned.
    expect(
      planLanes({
        ...running([steps[1]!]),
        state: "cancelled",
      } as wfe.OntologyPlan)[0],
    ).toMatchObject({ state: "planned" });
    // A finished draft without a version id reads as one without.
    expect(
      planLanes({
        ...running([
          step("g1", 0, STATUS.succeeded, { finished: true }),
          steps[1]!,
        ]),
        state: "done",
      } as wfe.OntologyPlan)[0],
    ).toMatchObject({ state: "drafted", versionId: null });
  });

  it("reads spend and time without trust", () => {
    const [lane] = planLanes(
      running([
        step("g1", 0, STATUS.running, {
          spentUsdMicros: "lots",
          progress: { usd: -3, elapsedSecs: Number.NaN },
        }),
      ]),
    );
    expect(lane).toMatchObject({ usdMicros: 0, elapsedSecs: 0 });
  });

  it("words every state", () => {
    expect(LANE_WORDS).toEqual({
      planned: "Planned",
      drafting: "Drafting",
      needs_input: "Waiting for answers",
      drafted: "Drafted",
      stopped: "Stopped at its step limit",
      failed: "Failed",
    });
  });
});

describe("holdCopy", () => {
  it("says nothing for a plan that isn't held or pausing", () => {
    for (const state of ["proposed", "done", "cancelled", "expired"] as const)
      expect(holdCopy({ id: "p", state } as wfe.OntologyPlan)).toBeNull();
    expect(holdCopy(running([step("g1", 0, STATUS.running)]))).toBeNull();
    expect(
      holdCopy(running([], { steps: undefined, pauseRequested: true })),
    ).toBeNull();
    // Asked to pause with no live step: the sweep holds it next.
    expect(holdCopy(running([], { pauseRequested: true }))).toBeNull();
  });

  it("says a pausing plan waits for its live step", () => {
    for (const status of [STATUS.running, STATUS.queued, STATUS.needsInput])
      expect(
        holdCopy(running([step("g1", 1, status)], { pauseRequested: true })),
      ).toEqual({
        kind: "pausing",
        entry: 1,
        text: "Paused: sales finishes first.",
        settingsLinked: false,
        actions: [],
      });
  });

  it("offers a review of entry 0's version, then Continue", () => {
    const copy = holdCopy(
      holding("review", {
        holdEntry: 0,
        headVersionId: "v9",
        steps: [
          step("g1", 0, STATUS.succeeded, {
            finished: true,
            resultVersionId: "v1",
          }),
        ],
      }),
    );
    expect(copy).toEqual({
      kind: "review",
      entry: 0,
      text: "core is drafted. Review it, then continue.",
      settingsLinked: false,
      actions: [
        { kind: "review", versionId: "v1", subgraph: "core" },
        { kind: "continue" },
      ],
    });
    // Without its step's version, the head's; without either, only Continue.
    expect(
      holdCopy(holding("review", { headVersionId: "v9" }))!.actions[0],
    ).toEqual({ kind: "review", versionId: "v9", subgraph: "core" });
    expect(holdCopy(holding("review", { steps: undefined }))!.actions).toEqual([
      { kind: "continue" },
    ]);
  });

  it("says why a step failed, and offers Try again", () => {
    expect(
      holdCopy(holding("failed", { holdEntry: 1, holdDetail: "no tables" })),
    ).toMatchObject({
      kind: "failed",
      entry: 1,
      text: "sales failed: no tables",
      actions: [{ kind: "retry" }],
    });
    expect(holdCopy(holding("failed", { holdEntry: 1 }))!.text).toBe(
      "sales failed.",
    );
  });

  it("names a hold on an entry the plan lacks generically", () => {
    expect(holdCopy(holding("capped", { holdEntry: 7 }))!.text).toBe(
      "A subgraph stopped at its step limit.",
    );
    expect(holdCopy(holding("capped", { plan: null }))!.text).toBe(
      "A subgraph stopped at its step limit.",
    );
  });

  it("says a capped step stopped, and offers Continue", () => {
    expect(holdCopy(holding("capped", { holdEntry: 1 }))).toMatchObject({
      text: "sales stopped at its step limit.",
      actions: [{ kind: "continue" }],
    });
  });

  it("says what a step wanted, by owner, and offers Add and redraft or Skip", () => {
    const said = (wanted: wfe.PlanWanted | null) =>
      holdCopy(holding("exports_wanted", { holdEntry: 1, wanted }))!;
    expect(
      said({
        exports: [
          { subgraph: "core", type: "Customer" },
          { subgraph: "core", type: "Product" },
        ],
      }),
    ).toMatchObject({
      text: "sales wants Customer and Product from core.",
      actions: [{ kind: "apply" }, { kind: "skip" }],
    });
    expect(said({ uses: ["core"] }).text).toBe("sales wants to use core.");
    expect(
      said({
        exports: [
          { subgraph: "core", type: "Customer" },
          { subgraph: "billing", type: "Invoice" },
        ],
        uses: ["billing", "support"],
      }).text,
    ).toBe(
      "sales wants Customer from core and Invoice from billing, and to use billing and support.",
    );
    expect(said(null).text).toBe("sales wants more of other subgraphs.");
    expect(said({ exports: [], uses: [] }).text).toBe(
      "sales wants more of other subgraphs.",
    );
  });

  it("says the ceiling, and suggests one that covers the entries left", () => {
    const copy = holdCopy(
      holding("ceiling", {
        holdEntry: 1,
        maxUsdMicros: "2000000",
        spentUsdMicros: "2100000",
        estimate: {
          entries: [{ usdMicros: "1000000" }, { usdMicros: "750000" }],
        },
        steps: [step("g1", 0, STATUS.succeeded, { finished: true })],
      }),
    )!;
    expect(copy.text).toBe(
      "Reached the $2.00 ceiling. A run may pass it by up to one step.",
    );
    expect(copy.actions).toEqual([
      {
        kind: "raise",
        minUsdMicros: 2_100_001,
        suggestedUsdMicros: 2_850_000,
      },
    ]);
    // Nothing left to estimate: half again on what it reached.
    expect(
      holdCopy(holding("ceiling", { maxUsdMicros: "2000000" }))!.actions,
    ).toEqual([
      { kind: "raise", minUsdMicros: 1, suggestedUsdMicros: 3_000_000 },
    ]);
    // Nothing known at all still suggests something above nothing.
    expect(holdCopy(holding("ceiling", { steps: undefined }))!).toMatchObject({
      text: "Reached the $0 ceiling. A run may pass it by up to one step.",
      actions: [{ kind: "raise", minUsdMicros: 1, suggestedUsdMicros: 1 }],
    });
  });

  it("says a driver is gone, and offers to take over", () => {
    expect(holdCopy(holding("driver_gone"))).toMatchObject({
      text: "The person running this plan can no longer manage it. Continue to take it over.",
      actions: [{ kind: "continue" }],
    });
  });

  it("shows a refusal in the WFE's words, through SettingsLinked", () => {
    expect(
      holdCopy(
        holding("refused", {
          holdDetail:
            "The workspace's AI is paused. An owner can choose one in Settings › AI models.",
        }),
      ),
    ).toMatchObject({
      text: "The workspace's AI is paused. An owner can choose one in Settings › AI models.",
      settingsLinked: true,
      actions: [{ kind: "retry" }],
    });
    expect(holdCopy(holding("refused"))!.text).toBe("core can’t start.");
  });

  it("keeps a refusal that leads with a subgraph's name as the backend wrote it", () => {
    // sentence() at render would capitalise it; holdCopy's own period
    // leaves it alone.
    const text = holdCopy(
      holding("refused", {
        holdDetail:
          "sales reads the connector Stripe, which was deleted: draft it with another connector",
      }),
    )!.text;
    expect(text).toBe(
      "sales reads the connector Stripe, which was deleted: draft it with another connector.",
    );
    expect(sentence(text)).toBe(text);
    expect(
      holdCopy(holding("refused", { holdDetail: "sales can’t start yet!" }))!
        .text,
    ).toBe("sales can’t start yet!");
  });

  it("makes any other refusal a sentence, as the backend writes Go's lowercase errors", () => {
    expect(
      holdCopy(
        holding("refused", {
          holdDetail:
            "this ontology isn't split into subgraphs yet: split it on the version's Subgraphs tab first",
        }),
      )!.text,
    ).toBe(
      "This ontology isn't split into subgraphs yet: split it on the version's Subgraphs tab first.",
    );
    expect(
      holdCopy(
        holding("refused", {
          holdDetail: 'the file "a.csv" of sales hasn\'t been read as a table',
        }),
      )!.text,
    ).toBe('The file "a.csv" of sales hasn\'t been read as a table.');
    // A name a detail only starts with isn't the subgraph's.
    expect(
      holdCopy(holding("refused", { holdDetail: "salesforce is down" }))!.text,
    ).toBe("Salesforce is down.");
  });

  it("says an ontology is too large, with nothing to do but cancel", () => {
    expect(holdCopy(holding("too_large"))).toMatchObject({
      text: "This ontology is too large to draft one more subgraph in a step.",
      actions: [],
    });
  });

  // The run goes on by itself once there is more, so there is nothing to
  // press.
  it("says the workspace has used its AI, and offers nothing", () => {
    expect(
      holdCopy(
        holding("allowance", {
          holdEntry: 1,
          holdDetail: "It resets on 1 March.",
        }),
      ),
    ).toMatchObject({
      kind: "allowance",
      text: "It resets on 1 March.",
      actions: [],
    });
    expect(holdCopy(holding("allowance", { holdEntry: 1 }))?.text).toBe(
      "This workspace has used its AI for this period.",
    );
  });
  it("says a paused plan is paused, and offers Continue", () => {
    expect(holdCopy(holding("paused", { holdEntry: 1 }))).toMatchObject({
      kind: "paused",
      entry: 1,
      text: "Paused.",
      actions: [{ kind: "continue" }],
    });
  });

  it("words every action", () => {
    expect(Object.keys(HOLD_ACTION_WORDS).sort()).toEqual(
      ["apply", "continue", "raise", "retry", "review", "skip"].sort(),
    );
    expect(HOLD_ACTION_WORDS.apply).toBe("Add and redraft");
    expect(HOLD_ACTION_WORDS.raise).toBe("Raise and continue");
  });
});

describe("continueOf", () => {
  const raise: HoldAction = {
    kind: "raise",
    minUsdMicros: 1,
    suggestedUsdMicros: 9_000_000,
  };
  it("is what each action sends", () => {
    expect(
      continueOf({ kind: "review", versionId: "v", subgraph: "core" }),
    ).toBeNull();
    expect(continueOf({ kind: "continue" })).toEqual({});
    expect(continueOf({ kind: "retry" })).toEqual({});
    expect(continueOf({ kind: "apply" })).toEqual({
      exports: "ONTOLOGY_PLAN_EXPORTS_APPLY",
    });
    expect(continueOf({ kind: "skip" })).toEqual({
      exports: "ONTOLOGY_PLAN_EXPORTS_SKIP",
    });
    expect(continueOf(raise)).toEqual({ maxUsdMicros: "9000000" });
    expect(continueOf(raise, 12_500_000.4)).toEqual({
      maxUsdMicros: "12500000",
    });
  });
});

describe("estimateLine", () => {
  it("says nothing without an estimate", () => {
    expect(estimateLine(undefined)).toBeNull();
    expect(estimateLine(null)).toBeNull();
  });

  it("says the cost, the time, the size and where the rates came from", () => {
    expect(
      estimateLine({
        usdMicros: "3750000",
        secs: "675",
        entries: [{ units: 9 }, { units: 6 }],
        samples: 0,
        measured: false,
      }),
    ).toBe(
      "About $3.75 and 11 minutes for 2 subgraphs of 15 sources, at default rates until this workspace has 3 drafts to measure.",
    );
    expect(
      estimateLine({
        usdMicros: "250000",
        secs: "20",
        entries: [{ units: 1 }],
        samples: 12,
        measured: true,
      }),
    ).toBe(
      "About $0.25 and under a minute for 1 subgraph of 1 source, at this workspace’s rates from its last 12 subgraph drafts.",
    );
    expect(estimateLine({ usdMicros: "0", secs: "7200", measured: true })).toBe(
      "About $0 and 2 hours for 0 subgraphs of 0 sources, at this workspace’s rates from its last 0 subgraph drafts.",
    );
    // Whole drafts' rates, their spend scaled, until 3 subgraph drafts.
    expect(
      estimateLine({
        usdMicros: "950000",
        secs: "90",
        entries: [{ units: 2 }],
        samples: 3,
        measured: false,
      }),
    ).toBe(
      "About $0.95 and 2 minutes for 1 subgraph of 2 sources, at this workspace’s rates from its last 3 drafts, with spend scaled up for drafting one subgraph at a time until 3 subgraph drafts measure it.",
    );
    expect(
      estimateLine({ usdMicros: "250000", samples: 2, measured: false }),
    ).toBe(
      "About $0.25 and under a minute for 0 subgraphs of 0 sources, at default rates until this workspace has 3 drafts to measure.",
    );
    expect(estimateLine({})).toBe(
      "About $0 and under a minute for 0 subgraphs of 0 sources, at default rates until this workspace has 3 drafts to measure.",
    );
  });
});

describe("unverifiedSubgraphs", () => {
  it("lists every subgraph not verified at its digest, in the version's order", () => {
    expect(
      unverifiedSubgraphs([
        { name: "sales", digest: "sha256:1" },
        {
          name: "core",
          digest: "sha256:2",
          review: {
            state: "ONTOLOGY_SUBGRAPH_REVIEW_STATE_VERIFIED",
            byName: "Ada Lovelace",
            at: "2026-12-01T00:00:00Z",
          },
        },
        {
          name: "billing",
          digest: "sha256:3",
          review: {
            state: "ONTOLOGY_SUBGRAPH_REVIEW_STATE_CHANGED",
            byName: "Ada Lovelace",
            at: "2026-12-01T00:00:00Z",
          },
        },
        { name: "old" },
      ]),
    ).toEqual([
      { name: "sales", status: { state: "drafted" } },
      {
        name: "billing",
        status: {
          state: "changed",
          byName: "Ada Lovelace",
          at: "2026-12-01T00:00:00Z",
        },
      },
      { name: "old", status: { state: "unverifiable" } },
    ]);
  });

  it("lists none for a whole version", () => {
    expect(unverifiedSubgraphs(undefined)).toEqual([]);
    expect(unverifiedSubgraphs(null)).toEqual([]);
    expect(unverifiedSubgraphs([])).toEqual([]);
  });
});

describe("subgraphStatus", () => {
  it("reads a subgraph without a digest as unverifiable", () => {
    expect(subgraphStatus({ name: "core" })).toEqual({
      state: "unverifiable",
    });
    expect(
      subgraphStatus({
        name: "core",
        digest: "",
        review: { state: "ONTOLOGY_SUBGRAPH_REVIEW_STATE_VERIFIED" },
      }),
    ).toEqual({ state: "unverifiable" });
  });

  it("reads verified and changed with who and when, else drafted", () => {
    expect(
      subgraphStatus({
        name: "core",
        digest: "sha256:ab",
        review: {
          state: "ONTOLOGY_SUBGRAPH_REVIEW_STATE_VERIFIED",
          byName: "Ada",
          at: "2026-12-01T00:00:00Z",
        },
      }),
    ).toEqual({
      state: "verified",
      byName: "Ada",
      at: "2026-12-01T00:00:00Z",
    });
    expect(
      subgraphStatus({
        name: "core",
        digest: "sha256:ab",
        review: { state: "ONTOLOGY_SUBGRAPH_REVIEW_STATE_CHANGED" },
      }),
    ).toEqual({ state: "changed", byName: "", at: null });
    expect(subgraphStatus({ name: "core", digest: "sha256:ab" })).toEqual({
      state: "drafted",
    });
    expect(
      subgraphStatus({
        name: "core",
        digest: "sha256:ab",
        review: { state: "ONTOLOGY_SUBGRAPH_REVIEW_STATE_UNSPECIFIED" },
      }),
    ).toEqual({ state: "drafted" });
  });

  it("words every status", () => {
    expect(SUBGRAPH_STATUS_WORDS).toEqual({
      drafted: "Drafted",
      verified: "Verified",
      changed: "Changed since verified",
      unverifiable: "Not verifiable",
    });
  });
});

describe("subgraphHue", () => {
  it("gives the first eight names in name order a hue each, then grey", () => {
    const names = ["i", "h", "g", "f", "e", "d", "c", "b", "a", "b"];
    expect(subgraphHue(names, "a")).toBe("var(--hf-type-1)");
    expect(subgraphHue(names, "h")).toBe("var(--hf-type-8)");
    expect(subgraphHue(names, "i")).toBe("var(--hf-muted)");
    expect(subgraphHue(names, "missing")).toBe("var(--hf-muted)");
    // Repeats count once: sales is second of core and sales.
    expect(subgraphHue(["sales", "core", "sales"], "sales")).toBe(
      "var(--hf-type-2)",
    );
  });
});

describe("sourceKey", () => {
  it("is one key per source, and null for a reference holding none or several", () => {
    expect(sourceKey(table("orders"))).toBe("table:c1\u0000orders");
    expect(sourceKey({ file: "d1" })).toBe("file:d1");
    expect(sourceKey({ set: "s1" })).toBe("set:s1");
    expect(
      sourceKey({
        eventSource: {
          connectorId: "e1",
          mode: "FOUNDRY_EVENT_SOURCE_MODE_STRUCTURED",
        },
      }),
    ).toBe("event:e1\u0000FOUNDRY_EVENT_SOURCE_MODE_STRUCTURED");
    const bad = (v: unknown) => sourceKey(v as wfe.PlanSourceRef);
    expect(bad({})).toBeNull();
    expect(bad(null)).toBeNull();
    expect(bad({ file: "d1", set: "s1" })).toBeNull();
    expect(bad({ file: null, set: "s1" })).toBe("set:s1");
    expect(bad({ table: { connectorId: "c1" } })).toBeNull();
    expect(bad({ eventSource: { connectorId: "e1" } })).toBeNull();
    expect(bad({ file: 3 })).toBeNull();
  });
});

describe("planBaseOf", () => {
  it("is empty for a whole version, and each declared subgraph with its sources", () => {
    expect(planBaseOf({ kind: "whole" }, [])).toEqual([]);
    const layout = {
      kind: "split",
      subgraphs: [
        { name: "core", description: "People.", uses: [], exports: [] },
        {
          name: "sales",
          description: "Orders.",
          uses: ["core"],
          exports: [],
        },
      ],
    } as unknown as subgraphs.Layout;
    expect(
      planBaseOf(layout, [{ name: "core", sources: [table("people")] }]),
    ).toEqual([
      {
        name: "core",
        description: "People.",
        uses: [],
        sources: [table("people")],
      },
      { name: "sales", description: "Orders.", uses: ["core"], sources: [] },
    ]);
    expect(planBaseOf(layout, null).map((s) => s.sources)).toEqual([[], []]);
  });
});

const base = (
  name: string,
  uses: string[] = [],
  sources = [table(name)],
): BaseSubgraph => ({
  name,
  description: `${name} things`,
  uses,
  sources,
});
// core; sales uses core; support uses sales; billing uses core; ops alone.
const BASE = [
  base("billing", ["core"]),
  base("core"),
  base("ops"),
  base("sales", ["core"]),
  base("support", ["sales"]),
];
const redraft = (name: string, uses: string[] = []) =>
  entry(name, { mode: "redraft", uses });

describe("expandPlan", () => {
  it("adds nothing to a plan without includeDependents, its descriptions trimmed", () => {
    const plan = {
      entries: [entry("core", { mode: "redraft", description: " Core. \n" })],
    };
    expect(expandPlan(plan, BASE)).toEqual({
      entries: [entry("core", { mode: "redraft", description: "Core." })],
    });
    expect(plan.entries[0]!.description).toBe(" Core. \n");
  });

  it("adds each dependent after what it uses, in name order, once", () => {
    const plan: wfe.DraftPlan = {
      includeDependents: true,
      entries: [redraft("core"), entry("new", { uses: ["core"] })],
    };
    const out = expandPlan(plan, BASE);
    expect(out.entries.map((e) => e.name)).toEqual([
      "core",
      "new",
      "billing",
      "sales",
      "support",
    ]);
    expect(out.entries[3]).toEqual({
      name: "sales",
      description: "sales things",
      uses: ["core"],
      sources: [table("sales")],
      mode: "redraft",
    });
    // Expanding again adds nothing.
    expect(expandPlan(out, BASE).entries).toHaveLength(5);
    // A redraft whose dependent is already in the plan keeps it where it is.
    expect(
      expandPlan(
        {
          includeDependents: true,
          entries: [redraft("sales"), redraft("core")],
        },
        BASE,
      ).entries.map((e) => e.name),
    ).toEqual(["sales", "core", "support", "billing"]);
  });

  it("orders a dependent after another dependent it uses, and keeps a loop's members, in name order", () => {
    const loop = [
      base("core"),
      base("x", ["core", "y"]),
      base("y", ["x"]),
      base("a", ["y"]),
    ];
    expect(
      expandPlan(
        { includeDependents: true, entries: [redraft("core")] },
        loop,
      ).entries.map((e) => e.name),
    ).toEqual(["core", "a", "x", "y"]);
    // A dependent named before what it uses waits for it.
    expect(
      expandPlan({ includeDependents: true, entries: [redraft("core")] }, [
        base("core"),
        base("a", ["b"]),
        base("b", ["core"]),
      ]).entries.map((e) => e.name),
    ).toEqual(["core", "b", "a"]);
  });

  it("adds nothing without a base", () => {
    expect(
      expandPlan({ includeDependents: true, entries: [redraft("core")] }, null)
        .entries,
    ).toHaveLength(1);
  });
});

describe("validatePlanDraft", () => {
  const messages = (
    plan: wfe.DraftPlan,
    b: readonly BaseSubgraph[] | null = null,
    caps = {},
  ) => validatePlanDraft(plan, b, caps).map((p) => p.message);

  it("accepts a sound plan over no version and over a split one", () => {
    expect(messages({ entries: ENTRIES })).toEqual([]);
    expect(
      messages(
        {
          goal: "x".repeat(2000),
          entries: [
            redraft("sales", ["core"]),
            entry("returns", { uses: ["sales", "core"] }),
          ],
        },
        BASE,
        { unitCap: 16, maxTables: 200 },
      ),
    ).toEqual([]);
  });

  it("refuses an empty plan, too many subgraphs, a long goal and an unsplit base", () => {
    expect(validatePlanDraft({ entries: [] }, [], {})).toEqual([
      {
        entry: null,
        field: "plan",
        message: "a plan drafts at least one subgraph",
      },
      {
        entry: null,
        field: "plan",
        message:
          "this ontology isn't split into subgraphs yet: split it on the version's Subgraphs tab first",
      },
    ]);
    const many = Array.from({ length: 17 }, (_, i) =>
      entry(`s${String.fromCharCode(97 + i)}`),
    );
    expect(messages({ entries: many })).toEqual([
      "a plan drafts at most 16 subgraphs",
      "this plan would make 17 subgraphs, and an ontology has at most 16",
    ]);
    // Characters, not UTF-16 units: 2000 emoji pass.
    expect(messages({ goal: "😀".repeat(2000), entries: ENTRIES })).toEqual([]);
    expect(messages({ goal: "x".repeat(2001), entries: ENTRIES })).toEqual([
      "the goal is at most 2000 characters",
    ]);
    expect(
      messages(
        { entries: Array.from({ length: 12 }, (_, i) => entry(`n${i}`)) },
        BASE,
      ),
    ).toEqual([
      "this plan would make 17 subgraphs, and an ontology has at most 16",
    ]);
  });

  it("refuses bad, repeated, misplaced and mismatched names, each beside its entry", () => {
    expect(
      validatePlanDraft(
        { entries: [entry("Sales"), entry("core"), entry("core")] },
        null,
        {},
      ),
    ).toEqual([
      {
        entry: 0,
        field: "name",
        message:
          '"Sales" isn\'t a subgraph name: a lower-case letter, then lower-case letters, digits or _, at most 64 bytes, and not all, auto, bridges, default, foundry, none or foundry_…',
      },
      { entry: 2, field: "name", message: "core is in the plan twice" },
    ]);
    expect(
      messages(
        {
          entries: [
            entry("core"),
            redraft("returns"),
            entry("x", { mode: "rewrite" as wfe.PlanEntryMode }),
          ],
        },
        BASE,
      ),
    ).toEqual([
      "core is already a subgraph of this version: redraft it instead",
      "returns isn't a subgraph of this version: add it as a new subgraph",
      'x is drafted or redrafted, not "rewrite"',
    ]);
  });

  it("refuses a blank description and reads descriptions trimmed, as the engine keeps them", () => {
    expect(
      validatePlanDraft(
        {
          entries: [
            entry("core", { description: "" }),
            entry("sales", { description: " \n\t", uses: ["core"] }),
          ],
        },
        null,
        {},
      ),
    ).toEqual([
      {
        entry: 0,
        field: "description",
        message: "core has no description: say what it holds",
      },
      {
        entry: 1,
        field: "description",
        message: "sales has no description: say what it holds",
      },
    ]);
    // A redraft whose description differs only by spaces is the same;
    // 240 bytes with spaces around them fit.
    expect(
      messages(
        {
          entries: [
            entry("core", { mode: "redraft", description: " core things \n" }),
            entry("long", { description: ` ${"x".repeat(240)} ` }),
          ],
        },
        BASE,
      ),
    ).toEqual([]);
  });

  it("keeps a redraft's description and uses, and bounds descriptions in bytes", () => {
    expect(
      messages(
        {
          entries: [
            entry("core", { mode: "redraft", description: "Other." }),
            redraft("sales", []),
            entry("long", { description: "é".repeat(121) }),
          ],
        },
        BASE,
      ),
    ).toEqual([
      "core's description differs from the version's: a redraft keeps its subgraph's description and uses",
      "sales's uses differ from the version's: a redraft keeps its subgraph's description and uses",
      "long's description is 242 bytes; a subgraph's is at most 240",
    ]);
    // Uses in another order are the same uses.
    expect(
      messages({ entries: [redraft("billing", ["core"])] }, [
        base("billing", ["core", "ops"]),
        base("core"),
        base("ops"),
      ]),
    ).toEqual([
      "billing's uses differ from the version's: a redraft keeps its subgraph's description and uses",
    ]);
    expect(
      messages({ entries: [redraft("billing", ["ops", "core"])] }, [
        base("billing", ["core", "ops"]),
        base("core"),
        base("ops"),
      ]),
    ).toEqual([]);
  });

  it("refuses uses that repeat, loop on themselves, come later or don't exist", () => {
    expect(
      validatePlanDraft(
        {
          entries: [
            entry("support", { uses: ["billing", "billing", "support"] }),
            entry("billing", { uses: ["nowhere"] }),
          ],
        },
        null,
        {},
      ),
    ).toEqual([
      {
        entry: 0,
        field: "uses",
        message:
          "support uses billing, which comes later in the plan: move billing first",
      },
      { entry: 0, field: "uses", message: "support uses billing twice" },
      { entry: 0, field: "uses", message: "support can't use itself" },
      {
        entry: 1,
        field: "uses",
        message:
          "billing uses nowhere, which neither the plan nor the version has",
      },
    ]);
    // A base subgraph a later entry redrafts comes later too.
    expect(
      messages(
        {
          entries: [
            entry("returns", { uses: ["sales"] }),
            redraft("sales", ["core"]),
          ],
        },
        BASE,
      ),
    ).toEqual([
      "returns uses sales, which comes later in the plan: move sales first",
    ]);
  });

  it("refuses an entry without sources, with a source twice or none, or over the unit cap", () => {
    expect(
      validatePlanDraft(
        {
          entries: [
            entry("a", { sources: [] }),
            entry("b", {
              sources: [table("x"), table("x"), {} as wfe.PlanSourceRef],
            }),
          ],
        },
        null,
        { unitCap: 5 },
      ),
    ).toEqual([
      {
        entry: 0,
        field: "sources",
        message:
          "a has no sources: give it at least one table, file, document set or API source",
      },
      { entry: 1, field: "sources", message: "b has a source twice" },
      { entry: 1, field: "sources", message: "b has a source that is none" },
    ]);
    const tables = Array.from({ length: 6 }, (_, i) => table(`t${i}`));
    expect(
      messages({ entries: [entry("a", { sources: tables })] }, null, {
        unitCap: 5,
      }),
    ).toEqual([
      "a has 6 tables; one subgraph drafts at most 5 in a step: split it",
    ]);
    expect(
      messages(
        {
          entries: [
            entry("a", { sources: [...tables.slice(1), { set: "s" }] }),
          ],
        },
        null,
        { unitCap: 5 },
      ),
    ).toEqual([
      "a has 6 sources; one subgraph drafts at most 5 in a step: split it",
    ]);
    // An unknown cap checks nothing.
    expect(messages({ entries: [entry("a", { sources: tables })] })).toEqual(
      [],
    );
  });

  it("counts the tables a run reads, the base's with the plan's, against maxTables", () => {
    const structured: wfe.PlanSourceRef = {
      eventSource: {
        connectorId: "e1",
        mode: "FOUNDRY_EVENT_SOURCE_MODE_STRUCTURED",
      },
    };
    const extraction: wfe.PlanSourceRef = {
      eventSource: {
        connectorId: "e1",
        mode: "FOUNDRY_EVENT_SOURCE_MODE_EXTRACTION",
      },
    };
    const plan: wfe.DraftPlan = {
      entries: [
        entry("returns", {
          // billing's table counts once; sets and extraction don't count.
          sources: [
            table("billing"),
            { file: "d1" },
            structured,
            extraction,
            { set: "s1" },
          ],
        }),
      ],
    };
    // The base reads 5 tables; the plan adds a file and a structured source.
    expect(messages(plan, BASE, { maxTables: 7 })).toEqual([]);
    expect(messages(plan, BASE, { maxTables: 6 })).toEqual([
      "this plan reads 7 tables and files, and one ontology is drafted from at most 6: leave some out",
    ]);
    expect(messages(plan, BASE, { maxTables: 0 })).toEqual([]);
    // Over no version, only the plan's count.
    expect(messages(plan, null, { maxTables: 3 })).toEqual([]);
    expect(messages(plan, null, { maxTables: 2 })).toEqual([
      "this plan reads 3 tables and files, and one ontology is drafted from at most 2: leave some out",
    ]);
  });

  it("refuses a redraft with includeDependents that leaves one out (expandPlan adds them)", () => {
    const plan: wfe.DraftPlan = {
      includeDependents: true,
      entries: [redraft("core"), redraft("sales", ["core"])],
    };
    expect(messages(plan, BASE)).toEqual([
      "billing uses core: redraft it too, or don't redraft the subgraphs that use it",
      "support uses core: redraft it too, or don't redraft the subgraphs that use it",
      "support uses sales: redraft it too, or don't redraft the subgraphs that use it",
    ]);
    expect(messages(expandPlan(plan, BASE), BASE)).toEqual([]);
    // A draft entry has no dependents.
    expect(
      messages({ includeDependents: true, entries: [entry("new")] }, BASE),
    ).toEqual([]);
  });
});

describe("planReason", () => {
  it("reads the plan reason of a refusal, never its words", () => {
    for (const reason of [
      "FOUNDRY_SUBGRAPH_SPLIT_OFF",
      "FOUNDRY_SUBGRAPH_PLAN_LIVE",
      "FOUNDRY_SUBGRAPH_BASE_UNSPLIT",
      "FOUNDRY_SUBGRAPH_BASE_SPLIT",
      "FOUNDRY_SUBGRAPH_PLAN_STALE",
    ])
      expect(
        planReason(
          new ApiError("anything", 400, 9, [{ "@type": "x" }, { reason }]),
        ),
      ).toBe(reason);
    expect(
      planReason(new ApiError("a subgraph plan is running", 400, 9)),
    ).toBeNull();
    expect(
      planReason(
        new ApiError("x", 400, 9, ["text", { reason: "FOUNDRY_PRO_REQUIRED" }]),
      ),
    ).toBeNull();
    expect(planReason(new Error("FOUNDRY_SUBGRAPH_PLAN_LIVE"))).toBeNull();
  });
});

describe("parseProposal", () => {
  const usage = {
    input: 10,
    cache_read: 0,
    cache_write: 0,
    output: 5,
    usd: 0.01,
  };
  const draft = {
    suggest: "plan",
    reason: "Orders and support are apart.",
    subgraphs: [
      { name: "core", description: "People.", uses: [], sources: ["src_1"] },
      {
        name: "sales",
        description: "Orders.",
        uses: ["core"],
        sources: ["src_2"],
      },
    ],
    left_out: [{ source: "src_3", reason: "not placed" }],
  };
  const findings = [
    { kind: "merged_cycle", subgraphs: ["a", "b"], into: "a" },
    {
      kind: "over_cap_split",
      subgraph: "big",
      into: ["big", "big_2"],
      units: 40,
    },
    { kind: "unplaced_source", sources: ["src_3"] },
    { kind: "unknown_source", count: 2 },
    { kind: "homeless_item", items: ["type.X"], into: "core" },
    { kind: "too_many_subgraphs", subgraph: "q", into: "core" },
    { kind: "core_formed", subgraphs: ["sales", "support"] },
    { kind: "unknown_type", count: 1 },
    {
      kind: "merged_crossing",
      subgraphs: ["a", "b"],
      into: "a",
      item: "link.X",
    },
    { kind: "merged_crossing", subgraphs: ["a", "b"], into: "a" },
  ];
  const parse = (v: unknown) => parseProposal(JSON.stringify(v));

  it("reads a done draft plan with every finding kind", () => {
    expect(parse({ status: "done", findings, draft, usage })).toEqual({
      status: "done",
      findings: [
        ...findings.slice(0, 9),
        {
          kind: "merged_crossing",
          subgraphs: ["a", "b"],
          into: "a",
          item: null,
        },
      ],
      draft,
      usage,
    });
  });

  it("reads a done split's partition, filling missing lists", () => {
    const partition = {
      subgraphs: {
        core: { description: "People." },
        sales: { description: "Orders.", uses: ["core"], exports: [] },
      },
      homes: {
        types: { Person: "core", Order: "sales" },
        relations: { sold: "sales" },
      },
    };
    expect(parse({ status: "done", findings: [], partition, usage })).toEqual({
      status: "done",
      findings: [],
      partition: {
        subgraphs: {
          core: { description: "People.", uses: [], exports: [] },
          sales: { description: "Orders.", uses: ["core"], exports: [] },
        },
        homes: {
          types: { Person: "core", Order: "sales" },
          relations: { sold: "sales" },
        },
      },
      usage,
    });
  });

  it("reads a failure with a known model failure, and none for one it doesn't know", () => {
    expect(
      parse({ status: "failed", error: "no key", failure: "auth", usage: {} }),
    ).toEqual({
      status: "failed",
      error: "no key",
      failure: "auth",
      usage: { input: 0, cache_read: 0, cache_write: 0, output: 0, usd: 0 },
    });
    expect(
      parse({ status: "failed", error: "x", failure: "gremlins" }),
    ).toMatchObject({ failure: null });
    expect(
      parse({ status: "failed", error: "x", failure: "toString" }),
    ).toMatchObject({
      failure: null,
    });
    expect(parse({ status: "failed" })).toBeNull();
  });

  it("drops findings it can't read, and reads missing ones as none", () => {
    const bad = [
      null,
      { kind: "merged_cycle", subgraphs: "a" },
      { kind: "merged_crossing", into: "a" },
      { kind: "core_formed" },
      { kind: "over_cap_split", subgraph: "a", into: ["a"], units: -1 },
      { kind: "too_many_subgraphs", subgraph: 1, into: "a" },
      { kind: "unplaced_source", sources: [1] },
      { kind: "homeless_item", items: ["x"] },
      { kind: "unknown_source", count: 1.5 },
      { kind: "unknown_type", count: "1" },
      { kind: "new_kind" },
    ];
    expect(
      parse({ status: "done", findings: bad, draft, usage }),
    ).toMatchObject({
      findings: [],
    });
    expect(parse({ status: "done", draft, usage })).toMatchObject({
      findings: [],
    });
  });

  it("reads a draft's left-out sources without trust", () => {
    expect(
      parse({
        status: "done",
        findings: [],
        draft: { ...draft, left_out: [{ source: "s" }, { reason: "x" }, 3] },
        usage,
      }),
    ).toMatchObject({ draft: { left_out: [{ source: "s", reason: "" }] } });
    expect(
      parse({
        status: "done",
        findings: [],
        draft: { ...draft, left_out: undefined },
        usage,
      }),
    ).toMatchObject({ draft: { left_out: [] } });
  });

  it("refuses what isn't a proposal", () => {
    for (const raw of [undefined, null, "", "not json", "[1]", "3"])
      expect(parseProposal(raw as string)).toBeNull();
    const refused = [
      { status: "running" },
      { status: "done", findings: [], usage },
      {
        status: "done",
        draft,
        partition: { subgraphs: {}, homes: { types: {} } },
      },
      { status: "done", draft: { ...draft, suggest: "maybe" } },
      { status: "done", draft: { ...draft, reason: 1 } },
      { status: "done", draft: { ...draft, subgraphs: [] } },
      { status: "done", draft: { ...draft, subgraphs: "core" } },
      { status: "done", draft: { ...draft, subgraphs: [null] } },
      {
        status: "done",
        draft: {
          ...draft,
          subgraphs: [{ name: "a", description: "b", uses: [], sources: [1] }],
        },
      },
      { status: "done", draft: 3 },
      { status: "done", partition: { subgraphs: {}, homes: {} } },
      {
        status: "done",
        partition: { subgraphs: { a: 1 }, homes: { types: {} } },
      },
      {
        status: "done",
        partition: {
          subgraphs: { a: { description: "x", uses: [1] } },
          homes: { types: {} },
        },
      },
      {
        status: "done",
        partition: { subgraphs: {}, homes: { types: { A: 1 } } },
      },
      {
        status: "done",
        partition: { subgraphs: {}, homes: { types: {}, rules: { r: 2 } } },
      },
      { status: "done", partition: { homes: { types: {} } } },
    ];
    for (const r of refused) expect(parse(r)).toBeNull();
  });
});
