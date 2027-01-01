import { describe, expect, it } from "vitest";
import {
  PLAN_STATE_WORDS,
  describeEntry,
  laneLine,
  laneSummary,
  liveHoldLine,
  madeVersions,
  moveEntry,
  nextPlanMode,
  planPolls,
  removeEntry,
  renameEntry,
  setSource,
  setUse,
  usableBy,
  usdField,
  usdMicros,
} from "@/web/areas/ontology/plan-edit";
import type { Lane } from "@/web/areas/ontology/plan-model";
import type * as wfe from "@/shared/wfe";

// What the plan page does to a proposed plan before it saves it, and what
// it reads of a plan: polling, words, the ceiling as typed, the versions a
// run made and the mode a new plan starts in.

const table = (t: string): wfe.PlanSourceRef => ({
  table: { connectorId: "c1", table: t },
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
const PLAN: wfe.DraftPlan = {
  goal: "Sales and support.",
  entries: [
    entry("core"),
    entry("sales", { uses: ["core"] }),
    entry("support", { uses: ["core", "sales"] }),
  ],
};
const names = (p: wfe.DraftPlan) => p.entries.map((e) => e.name);
const plan = (
  over: Partial<wfe.OntologyPlan> & { state?: wfe.PlanState } = {},
): wfe.OntologyPlan =>
  ({
    id: "plan_1",
    plan: PLAN,
    steps: [],
    ...over,
    state: over.state ?? "running",
  }) as wfe.OntologyPlan;
const step = (
  generationId: string,
  status: wfe.OntologyGenerationStatus,
  over: Partial<wfe.PlanStep> = {},
): wfe.PlanStep => ({ generationId, status, ...over });

describe("editing a proposed plan", () => {
  it("renames an entry with every use of it, and leaves the plan it was given", () => {
    const renamed = renameEntry(PLAN, 0, "shared");
    expect(names(renamed)).toEqual(["shared", "sales", "support"]);
    expect(renamed.entries[1]!.uses).toEqual(["shared"]);
    expect(renamed.entries[2]!.uses).toEqual(["shared", "sales"]);
    expect(PLAN.entries[0]!.name).toBe("core");
    // An entry it doesn't have changes nothing.
    expect(renameEntry(PLAN, 9, "x")).toBe(PLAN);
  });

  it("keeps other entries' uses while another entry shares the old name", () => {
    const twice: wfe.DraftPlan = {
      entries: [
        entry("core"),
        entry("core"),
        entry("sales", { uses: ["core"] }),
      ],
    };
    expect(renameEntry(twice, 0, "base").entries[2]!.uses).toEqual(["core"]);
  });

  it("describes an entry", () => {
    expect(describeEntry(PLAN, 1, "Deals.").entries[1]!.description).toBe(
      "Deals.",
    );
    expect(PLAN.entries[1]!.description).toBe("sales things");
  });

  it("sets an entry's uses once each, in the order they were", () => {
    expect(setUse(PLAN, 2, "core", true).entries[2]!.uses).toEqual([
      "sales",
      "core",
    ]);
    expect(setUse(PLAN, 2, "core", false).entries[2]!.uses).toEqual(["sales"]);
    expect(setUse(PLAN, 0, "x", true).entries[0]!.uses).toEqual(["x"]);
    expect(setUse(PLAN, 0, "x", false).entries[0]!.uses).toEqual([]);
  });

  it("ticks a source in and out of an entry, once", () => {
    const added = setSource(PLAN, 0, table("orders"), true);
    expect(added.entries[0]!.sources).toEqual([table("core"), table("orders")]);
    expect(
      setSource(added, 0, table("orders"), true).entries[0]!.sources,
    ).toHaveLength(2);
    expect(
      setSource(added, 0, table("core"), false).entries[0]!.sources,
    ).toEqual([table("orders")]);
  });

  it("moves an entry one place, never past either end", () => {
    expect(names(moveEntry(PLAN, 0, 1))).toEqual(["sales", "core", "support"]);
    expect(names(moveEntry(PLAN, 2, -1))).toEqual(["core", "support", "sales"]);
    expect(moveEntry(PLAN, 0, -1)).toBe(PLAN);
    expect(moveEntry(PLAN, 2, 1)).toBe(PLAN);
    expect(moveEntry(PLAN, -1, 1)).toBe(PLAN);
    // Uses stay: the checks say what now comes too late.
    expect(moveEntry(PLAN, 0, 1).entries[0]!.uses).toEqual(["core"]);
  });

  it("removes an entry and the uses of its name, unless another entry keeps it", () => {
    const removed = removeEntry(PLAN, 1);
    expect(names(removed)).toEqual(["core", "support"]);
    expect(removed.entries[1]!.uses).toEqual(["core"]);
    expect(removeEntry(PLAN, 5)).toBe(PLAN);
    const twice: wfe.DraftPlan = {
      entries: [
        entry("core"),
        entry("core"),
        entry("sales", { uses: ["core"] }),
      ],
    };
    expect(removeEntry(twice, 0).entries[1]!.uses).toEqual(["core"]);
  });

  it("offers the version's subgraphs and the earlier entries as uses, and keeps any used already", () => {
    const base = [
      { name: "billing", description: "b", uses: [], sources: [] },
      { name: "sales", description: "s", uses: [], sources: [] },
    ];
    expect(usableBy(PLAN, null, 0)).toEqual([]);
    expect(usableBy(PLAN, null, 2)).toEqual(["core", "sales"]);
    expect(usableBy(PLAN, base, 1)).toEqual(["billing", "core"]);
    // A use of a later entry (after a move) stays, to be unticked.
    expect(usableBy(moveEntry(PLAN, 0, 1), null, 0)).toEqual(["core"]);
    expect(usableBy(PLAN, null, 7)).toEqual([]);
  });
});

describe("reading a plan", () => {
  it("polls while it runs or a step of it is live", () => {
    expect(planPolls(undefined)).toBe(false);
    expect(planPolls(plan())).toBe(true);
    expect(planPolls(plan({ state: "holding" }))).toBe(false);
    expect(
      planPolls(
        plan({
          state: "cancelled",
          steps: [step("g", "ONTOLOGY_GENERATION_STATUS_RUNNING")],
        }),
      ),
    ).toBe(true);
    expect(
      planPolls(
        plan({
          state: "done",
          steps: [step("g", "ONTOLOGY_GENERATION_STATUS_SUCCEEDED")],
        }),
      ),
    ).toBe(false);
    expect(planPolls(plan({ state: "proposed", steps: undefined }))).toBe(
      false,
    );
  });

  it("names every state", () => {
    expect(Object.keys(PLAN_STATE_WORDS).sort()).toEqual([
      "cancelled",
      "done",
      "expired",
      "holding",
      "proposed",
      "running",
    ]);
    expect(PLAN_STATE_WORDS.holding).toBe("Waiting for you");
  });

  it("reads a ceiling as typed, in millionths of a dollar", () => {
    expect(usdMicros("12")).toBe(12_000_000);
    expect(usdMicros(" $1,212.5 ")).toBe(1_212_500_000);
    expect(usdMicros(".25")).toBe(250_000);
    expect(usdMicros("0.000001")).toBe(1);
    for (const bad of ["", "ten", "0", "$0.00", "-3", "1.2.3", "1.0000001"])
      expect(usdMicros(bad), bad).toBeNull();
  });

  it("starts a ceiling's field in dollars, rounded up to the cent", () => {
    expect(usdField(1_125_001)).toBe("1.13");
    expect(usdField(375_000)).toBe("0.38");
    expect(usdField(2_000_000)).toBe("2.00");
    expect(usdField(-5)).toBe("0.00");
  });

  it("lists the versions its steps made, exports revisions too", () => {
    const made = madeVersions(
      plan({
        steps: [
          step("g1", "ONTOLOGY_GENERATION_STATUS_SUCCEEDED", {
            entry: 0,
            mode: "draft",
            resultVersionId: "v1",
          }),
          step("g2", "ONTOLOGY_GENERATION_STATUS_FAILED", { entry: 1 }),
          step("g3", "ONTOLOGY_GENERATION_STATUS_SUCCEEDED", {
            entry: 1,
            mode: "exports",
            resultVersionId: "v2",
          }),
          step("g4", "ONTOLOGY_GENERATION_STATUS_SUCCEEDED", {
            resultVersionId: "v3",
          }),
          step("g5", "ONTOLOGY_GENERATION_STATUS_SUCCEEDED", {
            entry: 9,
            resultVersionId: "v4",
          }),
          step("g6", "ONTOLOGY_GENERATION_STATUS_SUCCEEDED", { entry: 2 }),
        ],
      }),
    );
    expect(made).toEqual([
      {
        entry: 0,
        name: "core",
        mode: "draft",
        versionId: "v1",
        generationId: "g1",
      },
      {
        entry: 1,
        name: "sales",
        mode: "exports",
        versionId: "v2",
        generationId: "g3",
      },
      {
        entry: 0,
        name: "core",
        mode: "draft",
        versionId: "v3",
        generationId: "g4",
      },
      {
        entry: 9,
        name: "A subgraph",
        mode: "draft",
        versionId: "v4",
        generationId: "g5",
      },
    ]);
    expect(madeVersions(plan({ steps: undefined }))).toEqual([]);
  });

  it("starts a new plan by adding a subgraph once the ontology has a version", () => {
    expect(nextPlanMode(plan({ state: "cancelled" }))).toBe("plan");
    expect(nextPlanMode(plan({ baseVersionId: "v" }))).toBe("add");
    expect(nextPlanMode(plan({ headVersionId: "v" }))).toBe("add");
    expect(
      nextPlanMode(
        plan({
          steps: [
            step("g", "ONTOLOGY_GENERATION_STATUS_SUCCEEDED", {
              resultVersionId: "v",
            }),
          ],
        }),
      ),
    ).toBe("add");
  });
});

describe("a lane's line", () => {
  const lane = (over: Partial<Lane> & Pick<Lane, "state">): Lane =>
    ({
      entry: 0,
      name: "core",
      mode: "draft",
      usdMicros: 0,
      elapsedSecs: 0,
      steps: 0,
      ...over,
    }) as Lane;
  it("says what its entry is doing, then its spend, time and generations", () => {
    expect(laneLine(lane({ state: "planned" }))).toBe("Not started yet");
    expect(
      laneLine(
        lane({
          state: "drafting",
          generationId: "g",
          queued: true,
          progress: null,
          steps: 1,
        }),
      ),
    ).toBe("Waiting to start");
    expect(
      laneLine(
        lane({
          state: "drafting",
          generationId: "g",
          queued: false,
          progress: { phase: "ONTOLOGY_GENERATION_PHASE_WRITING" },
          usdMicros: 400_000,
          elapsedSecs: 30,
          steps: 1,
        }),
      ),
    ).toBe("Writing types, links and mappings · $0.40 · under a minute");
    for (const progress of [
      null,
      { phase: "ONTOLOGY_GENERATION_PHASE_UNSPECIFIED" as const },
      {},
    ])
      expect(
        laneLine(
          lane({
            state: "drafting",
            generationId: "g",
            queued: false,
            progress,
          }),
        ),
      ).toBe("Drafting");
    expect(
      laneLine(
        lane({ state: "needs_input", generationId: "g", answersDueAt: null }),
      ),
    ).toBe("The agent asked questions");
    expect(
      laneLine(
        lane({
          state: "drafted",
          generationId: "g",
          versionId: "v",
          usdMicros: 1_200_000,
          elapsedSecs: 420,
          steps: 1,
        }),
      ),
    ).toBe("Drafted · $1.20 · 7 min");
    expect(
      laneLine(
        lane({
          state: "stopped",
          generationId: "g",
          versionId: null,
          steps: 2,
        }),
      ),
    ).toBe("Stopped at its step limit · 2 generations");
    expect(
      laneLine(
        lane({
          state: "failed",
          generationId: "g",
          error: "the model refused",
        }),
      ),
    ).toBe("The model refused");
  });
});

describe("a plan where it isn't the page", () => {
  const lane = (name: string, over: Partial<Lane> & Pick<Lane, "state">) =>
    ({
      entry: 0,
      name,
      mode: "draft",
      usdMicros: 0,
      elapsedSecs: 0,
      steps: 0,
      ...over,
    }) as Lane;
  const drafting = (name: string, queued: boolean) =>
    lane(name, {
      state: "drafting",
      generationId: "g",
      queued,
      progress: null,
    });

  it("sums its lanes up: how many are drafted, then the one under way", () => {
    expect(
      laneSummary([
        lane("core", { state: "drafted", generationId: "g", versionId: "v" }),
        drafting("sales", false),
      ]),
    ).toBe("1 of 2 subgraphs drafted. Drafting sales.");
    expect(laneSummary([drafting("core", true)])).toBe(
      "0 of 1 subgraph drafted. core is queued.",
    );
    expect(
      laneSummary([
        lane("core", {
          state: "needs_input",
          generationId: "g",
          answersDueAt: null,
        }),
        lane("sales", { state: "planned" }),
      ]),
    ).toBe(
      "0 of 2 subgraphs drafted. core waits for answers to the agent’s questions.",
    );
    // Between steps nothing is under way.
    expect(
      laneSummary([
        lane("core", { state: "drafted", generationId: "g", versionId: "v" }),
        lane("sales", { state: "planned" }),
      ]),
    ).toBe("1 of 2 subgraphs drafted.");
  });

  it("says why a live plan waits, from the ontology's summary of it", () => {
    const hold = (holdReason: wfe.HoldReason, entryName?: string) =>
      liveHoldLine({ id: "p", state: "holding", holdReason, entryName });
    expect(hold("review", "core")).toBe(
      "core is drafted. Review it, then continue.",
    );
    expect(hold("failed", "sales")).toBe("sales failed.");
    expect(hold("failed")).toBe("A subgraph failed.");
    expect(hold("capped", "sales")).toBe("sales stopped at its step limit.");
    expect(hold("exports_wanted", "sales")).toBe(
      "sales wants more of other subgraphs.",
    );
    expect(hold("ceiling")).toBe("It reached the ceiling on its spend.");
    expect(hold("driver_gone")).toBe(
      "The person running it can no longer manage it.",
    );
    expect(hold("refused", "sales")).toBe("sales can’t be drafted yet.");
    expect(hold("too_large")).toBe(
      "This ontology is too large to draft one more subgraph in a step.",
    );
    expect(hold("paused")).toBe("Paused.");
    expect(hold("allowance")).toBe(
      "This workspace has used its AI for this period.",
    );
    // Nothing waits while it is proposed or running.
    expect(liveHoldLine({ id: "p", state: "running" })).toBeNull();
    expect(liveHoldLine({ id: "p", state: "proposed" })).toBeNull();
  });
});
