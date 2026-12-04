import { describe, expect, it } from "vitest";
import type {
  AutomationNode,
  AutomationSpec,
  FoundryAgentEvent,
  FoundryAutomation,
  FoundryAutomationRun,
} from "@/shared/wfe";
import type { StepState } from "@/web/areas/automations/model";
import {
  askModel,
  NO_STEP_EVENTS,
  UNNAMED_TARGET,
  clock,
  compactTokens,
  fitSteps,
  fleetCounts,
  foldStepEvents,
  forkCounts,
  laneState,
  mentions,
  modelVendor,
  nodeTargets,
  placeSteps,
  runDuration,
  runLanes,
  spanOf,
  specTargets,
  spendShares,
  stepUsage,
  ticks,
  toolSteps,
  typicalDuration,
  type Span,
} from "@/web/areas/automations/run-view";

// The Workflows area's Board, Timeline and Workbench, as pure functions:
// what steps work on, a run's branches as lanes on a time axis, a Founder
// step's tool calls, and the figures beside them.

const at = { x: 0, y: 0 };
const node = (id: string, n: Omit<AutomationNode, "id" | "position">) =>
  ({ id, position: at, ...n }) as AutomationNode;
const manual = node("start", { kind: "trigger", config: { kind: "manual" } });
const ask = node("ask", {
  kind: "assistant",
  config: {
    instruction: "Any renewals?",
    allow: [
      { operation: "create_load", ontology_id: "o1" },
      { operation: "sync_connector", connector_id: "c1" },
    ],
  },
});
const check = node("check", {
  kind: "condition",
  config: { check: "answer", equals: "yes" },
});
const tell = node("tell", { kind: "notify", config: { message: "" } });
const load = node("load", {
  kind: "action",
  config: { operation: "create_load", ontology_id: "o1" },
});
const sync = node("sync", {
  kind: "action",
  config: { operation: "sync_connector", connector_id: "c1" },
});
const publish = node("publish", {
  kind: "action",
  config: { operation: "publish_dashboard", dashboard_id: "d1" },
});

/** start → ask → check → (yes) tell | (no) load. */
const branching: AutomationSpec = {
  v: 1,
  nodes: [manual, ask, check, tell, load],
  edges: [
    { from: "start", to: "ask" },
    { from: "ask", to: "check" },
    { from: "check", to: "tell", branch: "true" },
    { from: "check", to: "load", branch: "false" },
  ],
};
const branchingOrder = ["start", "ask", "check", "tell", "load"];

/** start → sync → (tell, then publish | load) → ask: two branches that meet. */
const joining: AutomationSpec = {
  v: 1,
  nodes: [manual, sync, tell, publish, load, ask],
  edges: [
    { from: "start", to: "sync" },
    { from: "sync", to: "tell" },
    { from: "tell", to: "publish" },
    { from: "sync", to: "load" },
    { from: "publish", to: "ask" },
    { from: "load", to: "ask" },
  ],
};
const joiningOrder = ["start", "sync", "tell", "publish", "load", "ask"];

const states = (entries: [string, StepState][]) => new Map(entries);

describe("targets", () => {
  it("words a target the lists don't name as the area does, never as gone", () => {
    expect(UNNAMED_TARGET).toEqual({
      connector: "A connection",
      ontology: "An ontology",
      dashboard: "A dashboard",
      set: "A document set",
    });
  });

  it("says what each kind of step works on", () => {
    expect(nodeTargets(manual)).toEqual([]);
    expect(nodeTargets(tell)).toEqual([]);
    expect(nodeTargets(check)).toEqual([]);
    expect(nodeTargets(sync)).toEqual([
      { kind: "connector", id: "c1", uses: ["sync_connector"] },
    ]);
    expect(nodeTargets(publish)).toEqual([
      { kind: "dashboard", id: "d1", uses: ["publish_dashboard"] },
    ]);
    expect(nodeTargets(ask)).toEqual([
      { kind: "ontology", id: "o1", uses: ["create_load"] },
      { kind: "connector", id: "c1", uses: ["sync_connector"] },
    ]);
    expect(
      nodeTargets(
        node("a", { kind: "assistant", config: { instruction: "x" } }),
      ),
    ).toEqual([]);
    const trigger = (config: AutomationNode["config"]) =>
      nodeTargets(node("t", { kind: "trigger", config } as never));
    expect(
      trigger({ kind: "sync_finished", connector_id: "c2", outcome: "any" }),
    ).toEqual([{ kind: "connector", id: "c2", uses: ["trigger"] }]);
    expect(trigger({ kind: "document_arrived", set_id: "s1" })).toEqual([
      { kind: "set", id: "s1", uses: ["trigger"] },
    ]);
    for (const kind of [
      "load_ready",
      "generation_finished",
      "reviews_waiting",
    ] as const)
      expect(
        trigger({
          kind,
          ontology_id: "o2",
          outcome: "any",
          at_least: 1,
        } as never),
      ).toEqual([{ kind: "ontology", id: "o2", uses: ["trigger"] }]);
    expect(
      trigger({
        kind: "schedule",
        every: "day",
        at: "08:00",
        time_zone: "UTC",
      }),
    ).toEqual([]);
  });

  it("lists every target of a workflow once, with all its uses", () => {
    expect(
      specTargets({
        v: 1,
        nodes: [
          node("start", {
            kind: "trigger",
            config: {
              kind: "sync_finished",
              connector_id: "c1",
              outcome: "succeeded",
            },
          }),
          sync,
          ask,
          load,
        ],
        edges: [],
      }),
    ).toEqual([
      { kind: "connector", id: "c1", uses: ["trigger", "sync_connector"] },
      { kind: "ontology", id: "o1", uses: ["create_load"] },
    ]);
  });

  it("finds an id named anywhere in a tool call's input", () => {
    expect(mentions({ ontology_id: "o1" }, "o1")).toBe(true);
    expect(mentions({ nested: [{ id: "c1" }] }, "c1")).toBe(true);
    // A whole string, never a part of one.
    expect(mentions({ id: "o12" }, "o1")).toBe(false);
    expect(mentions(undefined, "o1")).toBe(false);
    expect(mentions({ id: "" }, "")).toBe(false);
  });
});

describe("lanes", () => {
  it("puts a condition's branches on lanes of their own", () => {
    const lanes = runLanes(branching, branchingOrder);
    expect(lanes).toEqual([
      { id: 0, nodes: ["start", "ask", "check"] },
      { id: 1, parent: 0, nodes: ["tell"], from: "check", branch: "true" },
      { id: 2, parent: 0, nodes: ["load"], from: "check", branch: "false" },
    ]);
    const ran = states([
      ["start", "succeeded"],
      ["ask", "succeeded"],
      ["check", "succeeded"],
      ["tell", "succeeded"],
      ["load", "skipped"],
    ]);
    expect(laneState(lanes[1]!, ran)).toBe("taken");
    expect(laneState(lanes[2]!, ran)).toBe("not_taken");
    expect(laneState(lanes[2]!, states([]))).toBe("waiting");
    expect([...forkCounts(lanes, ran)]).toEqual([
      ["check", { taken: 1, total: 2 }],
    ]);
  });

  it("goes on in the lane branches came from where they meet", () => {
    const lanes = runLanes(joining, joiningOrder);
    expect(lanes).toEqual([
      { id: 0, nodes: ["start", "sync", "ask"] },
      { id: 1, parent: 0, nodes: ["tell", "publish"], from: "sync", to: "ask" },
      { id: 2, parent: 0, nodes: ["load"], from: "sync", to: "ask" },
    ]);
  });

  it("keeps a chain on one lane, and a branch inside a branch on its own", () => {
    const chain: AutomationSpec = {
      v: 1,
      nodes: [manual, tell],
      edges: [{ from: "start", to: "tell" }],
    };
    expect(runLanes(chain, ["start", "tell"])).toEqual([
      { id: 0, nodes: ["start", "tell"] },
    ]);
    // start → a → (b → (c | d) | e), c and d meeting in f, then f and e in g.
    const n = (id: string) =>
      node(id, { kind: "notify", config: { message: id } });
    const nested: AutomationSpec = {
      v: 1,
      nodes: [manual, ...["a", "b", "c", "d", "e", "f", "g"].map(n)],
      edges: [
        { from: "start", to: "a" },
        { from: "a", to: "b" },
        { from: "a", to: "e" },
        { from: "b", to: "c" },
        { from: "b", to: "d" },
        { from: "c", to: "f" },
        { from: "d", to: "f" },
        { from: "f", to: "g" },
        { from: "e", to: "g" },
      ],
    };
    const lanes = runLanes(nested, [
      "start",
      "a",
      "b",
      "e",
      "c",
      "d",
      "f",
      "g",
    ]);
    expect(lanes.map((l) => [l.nodes, l.parent, l.from, l.to])).toEqual([
      [["start", "a", "g"], undefined, undefined, undefined],
      [["b", "f"], 0, "a", "g"],
      [["e"], 0, "a", "g"],
      [["c"], 1, "b", "f"],
      [["d"], 1, "b", "f"],
    ]);
  });
});

describe("the time axis", () => {
  const axis = { from: 0, to: 100_000, width: 1000 };
  const spans = (entries: [string, Span][]) => new Map(entries);

  it("places steps by their times, at least `min` wide, one after another", () => {
    const lanes = runLanes(branching, branchingOrder);
    const { places, extent } = placeSteps(
      branching,
      branchingOrder,
      lanes,
      spans([
        ["start", { start: 0, end: 0 }],
        ["ask", { start: 10_000, end: 60_000 }],
        ["check", { start: 60_000, end: 60_000 }],
        ["tell", { start: 60_000, end: 60_000 }],
        ["load", { start: 60_000, end: 60_000 }],
      ]),
      axis,
      { min: 20, gap: 4 },
    );
    expect(places.get("start")).toEqual({ x: 0, width: 20 });
    expect(places.get("ask")).toEqual({ x: 100, width: 500 });
    // It took no time: it follows the step before it.
    expect(places.get("check")).toEqual({ x: 604, width: 20 });
    // Each branch starts after the step it branched from.
    expect(places.get("tell")).toEqual({ x: 628, width: 20 });
    expect(places.get("load")).toEqual({ x: 628, width: 20 });
    expect(extent).toBe(1000);
  });

  it("keeps a pill as wide as its title needs, and a branch clear of its fork", () => {
    const lanes = runLanes(branching, branchingOrder);
    const { places, extent } = placeSteps(
      branching,
      branchingOrder,
      lanes,
      spans([
        ["start", { start: 0, end: 0 }],
        ["ask", { start: 10_000, end: 60_000 }],
        ["check", { start: 60_000, end: 60_000 }],
        ["tell", { start: 60_000, end: 60_000 }],
        ["load", { start: 60_000, end: 60_000 }],
      ]),
      axis,
      {
        min: 20,
        gap: 4,
        fork: 30,
        widths: new Map([
          ["ask", 600],
          ["tell", 80],
        ]),
      },
    );
    // Wider than it ran, for its title.
    expect(places.get("ask")).toEqual({ x: 100, width: 600 });
    expect(places.get("check")).toEqual({ x: 704, width: 20 });
    // `fork` after the step it branched from, not `gap`.
    expect(places.get("tell")).toEqual({ x: 754, width: 80 });
    expect(places.get("load")).toEqual({ x: 754, width: 20 });
    expect(extent).toBe(1000);
  });

  it("runs a live step up to now, and puts steps not reached after it", () => {
    const lanes = runLanes(joining, joiningOrder);
    const { places, extent } = placeSteps(
      joining,
      joiningOrder,
      lanes,
      spans([
        ["start", { start: 0, end: 0 }],
        ["sync", { start: 0 }],
      ]),
      { from: 0, to: 50_000, width: 500 },
      { min: 40, gap: 10 },
    );
    expect(places.get("sync")).toEqual({ x: 50, width: 500 });
    expect(places.get("tell")).toEqual({ x: 560, width: 40 });
    expect(places.get("publish")).toEqual({ x: 610, width: 40 });
    expect(places.get("load")).toEqual({ x: 560, width: 40 });
    // Where they meet: after both branches.
    expect(places.get("ask")).toEqual({ x: 660, width: 40 });
    expect(extent).toBe(700);
  });

  it("narrows the axis until steps pushed past the run's end fit", () => {
    const lanes = runLanes(branching, branchingOrder),
      atEnd: Span = { start: 100_000, end: 100_000 };
    const ran = spans([
      ["start", { start: 0, end: 0 }],
      ["ask", { start: 50_000, end: 100_000 }],
      ["check", atEnd],
      ["tell", atEnd],
      ["load", atEnd],
    ]);
    // Placed on the whole width, the branches reach past it.
    expect(
      placeSteps(branching, branchingOrder, lanes, ran, axis, {
        min: 20,
        gap: 4,
      }).extent,
    ).toBe(1048);
    const { places, extent, scale } = fitSteps(
      branching,
      branchingOrder,
      lanes,
      ran,
      axis,
      { min: 20, gap: 4 },
    );
    expect(scale).toBe(952);
    expect(extent).toBe(1000);
    expect(places.get("ask")).toEqual({ x: 476, width: 476 });
    expect(places.get("check")).toEqual({ x: 956, width: 20 });
    expect(places.get("tell")).toEqual({ x: 980, width: 20 });
    expect(places.get("load")).toEqual({ x: 980, width: 20 });
  });

  it("keeps the whole axis when the steps fit, and narrows it at most by half", () => {
    const lanes = runLanes(branching, branchingOrder),
      atEnd: Span = { start: 100_000, end: 100_000 };
    expect(
      fitSteps(
        branching,
        branchingOrder,
        lanes,
        spans([["start", { start: 0, end: 0 }]]),
        axis,
        { min: 20, gap: 4 },
      ).scale,
    ).toBe(1000);
    const { places, extent, scale } = fitSteps(
      branching,
      branchingOrder,
      lanes,
      spans([
        ["start", { start: 0, end: 0 }],
        ["ask", atEnd],
        ["check", atEnd],
        ["tell", atEnd],
        ["load", atEnd],
      ]),
      { from: 0, to: 100_000, width: 100 },
      { min: 20, gap: 4 },
    );
    expect(scale).toBe(50);
    // Past which the track scrolls.
    expect(extent).toBe(118);
    expect(places.get("tell")).toEqual({ x: 98, width: 20 });
  });

  it("marks the axis at a round step", () => {
    expect(ticks(64_000)).toEqual([0, 15_000, 30_000, 45_000, 60_000]);
    expect(ticks(3_000)).toEqual([0, 1000, 2000, 3000]);
    expect(ticks(0)).toEqual([0]);
    expect(ticks(-5)).toEqual([0]);
    // Past the largest step, it keeps to it.
    expect(ticks(48 * 3_600_000)).toHaveLength(9);
  });
});

describe("figures", () => {
  const run = (
    took: number,
    status: FoundryAutomationRun["status"] = "succeeded",
  ): FoundryAutomationRun => ({
    id: "r",
    status,
    startedAt: new Date(0).toISOString(),
    finishedAt: new Date(took).toISOString(),
  });

  it("says a duration as a clock", () => {
    expect(clock(0)).toBe("0:00");
    expect(clock(43_900)).toBe("0:43");
    expect(clock(64_000)).toBe("1:04");
    expect(clock(3_725_000)).toBe("1:02:05");
    expect(clock(-1)).toBe("0:00");
  });

  it("times a run, live or ended", () => {
    expect(spanOf({ startedAt: "nope", finishedAt: null })).toEqual({
      start: undefined,
      end: undefined,
    });
    expect(runDuration(run(5000), 99_999)).toBe(5000);
    const live = {
      id: "r",
      status: "running" as const,
      startedAt: new Date(1000).toISOString(),
    };
    expect(runDuration(live, 4000)).toBe(3000);
    expect(runDuration({ ...live, status: "cancelled" }, 4000)).toBeUndefined();
    expect(runDuration({ id: "r", status: "queued" }, 4000)).toBeUndefined();
  });

  it("takes the median of the runs that ended", () => {
    expect(typicalDuration([run(10_000), run(30_000), run(20_000)])).toBe(
      20_000,
    );
    expect(
      typicalDuration([
        run(10_000),
        run(20_000, "failed"),
        run(1, "cancelled"),
      ]),
    ).toBe(15_000);
    expect(typicalDuration([run(1, "cancelled"), { id: "x" }])).toBeUndefined();
  });

  it("shares a run's spend among its steps", () => {
    expect(
      spendShares(
        ["a", "b", "c"],
        new Map([
          ["a", 300],
          ["b", 100],
        ]),
        800,
      ),
    ).toEqual([
      { id: "a", micros: 300, share: 0.375 },
      { id: "b", micros: 100, share: 0.125 },
      { id: "c", micros: 0, share: 0 },
    ]);
    // The steps' sum when the total says less.
    expect(spendShares(["a"], new Map([["a", 50]]), 0)).toEqual([
      { id: "a", micros: 50, share: 1 },
    ]);
    expect(spendShares(["a"], new Map(), 0)).toEqual([
      { id: "a", micros: 0, share: 0 },
    ]);
  });

  it("counts the fleet: live runs now, waiting and spend over the period", () => {
    const a = (status?: FoundryAutomationRun["status"]): FoundryAutomation =>
      ({
        id: "a",
        lastRun: status ? { id: "r", status } : null,
      }) as FoundryAutomation;
    expect(
      fleetCounts([a("running"), a("queued"), a("failed"), a()], {
        waiting: 3,
        usdMicros: "4560000",
      }),
    ).toEqual({ workflows: 4, running: 2, waiting: 3, usdMicros: "4560000" });
    expect(fleetCounts([], {})).toEqual({
      workflows: 0,
      running: 0,
      waiting: 0,
      usdMicros: "0",
    });
  });

  it("names the model Founder steps run on, and its maker", () => {
    expect(askModel(undefined)).toEqual({});
    expect(
      askModel({
        default: {
          kind: "FOUNDRY_AI_KIND_ANTHROPIC",
          models: { ask: { name: "claude-sonnet-5-5" } },
        },
      }),
    ).toEqual({ vendor: "claude", model: "claude-sonnet-5-5" });
    // The setting in force wins over the default.
    expect(
      askModel({
        active: {
          id: "x",
          kind: "FOUNDRY_AI_KIND_AZURE_OPENAI",
          models: { ask: { name: "gpt-6" } },
        },
        default: { kind: "FOUNDRY_AI_KIND_ANTHROPIC" },
      }),
    ).toEqual({ vendor: "openai", model: "gpt-6" });
    expect(
      askModel({ active: { id: "x", kind: "FOUNDRY_AI_KIND_OPENAI" } }),
    ).toEqual({ vendor: "openai" });
    expect(
      askModel({ active: { id: "x", kind: "FOUNDRY_AI_KIND_COHERE" } }),
    ).toEqual({ vendor: "cohere" });
    expect(
      askModel({
        active: {
          id: "x",
          kind: "FOUNDRY_AI_KIND_BEDROCK",
          models: { ask: { name: "global.anthropic.claude-opus-5" } },
        },
      }),
    ).toEqual({ vendor: "claude", model: "global.anthropic.claude-opus-5" });
    expect(
      askModel({
        active: {
          id: "x",
          kind: "FOUNDRY_AI_KIND_OLLAMA",
          models: { ask: { name: "qwen3" } },
        },
      }),
    ).toEqual({ model: "qwen3" });
  });

  it("names a recorded model's maker by its name, when Foundry has a mark", () => {
    expect(modelVendor("claude-sonnet-5-5")).toBe("claude");
    expect(modelVendor("global.anthropic.claude-opus-5")).toBe("claude");
    expect(modelVendor("gpt-6")).toBe("openai");
    expect(modelVendor("o4-mini")).toBe("openai");
    expect(modelVendor("command-a")).toBe("cohere");
    expect(modelVendor("qwen3")).toBeUndefined();
    expect(modelVendor("")).toBeUndefined();
  });

  it("counts tokens in a few characters", () => {
    expect(compactTokens(0)).toBe("0");
    expect(compactTokens(820)).toBe("820");
    expect(compactTokens(999)).toBe("999");
    expect(compactTokens(1000)).toBe("1k");
    expect(compactTokens(1_049)).toBe("1k");
    expect(compactTokens(12_400)).toBe("12.4k");
    expect(compactTokens(999_949)).toBe("999.9k");
    // Rounding up to a thousand thousands reads as millions.
    expect(compactTokens(999_950)).toBe("1M");
    expect(compactTokens(2_000_000)).toBe("2M");
    expect(compactTokens(1_250_000)).toBe("1.3M");
    expect(compactTokens(-5)).toBe("0");
  });

  it("reads what a Founder step's turn recorded, for whoever sees it", () => {
    expect(
      stepUsage({
        nodeId: "ask",
        model: "claude-sonnet-5-5",
        calls: 4,
        inputTokens: "12400",
        outputTokens: "1100",
      }),
    ).toEqual({
      model: "claude-sonnet-5-5",
      calls: 4,
      tokens: "12.4k in · 1.1k out",
    });
    // A member who doesn't see its output, another step, or no step: none.
    expect(stepUsage({ nodeId: "ask", status: "succeeded" })).toBeUndefined();
    expect(stepUsage(undefined)).toBeUndefined();
    // Default values may be missing: no calls is none, and a live turn's
    // tokens (0, they lag) say nothing.
    expect(
      stepUsage({
        nodeId: "ask",
        model: "claude-sonnet-5-5",
        inputTokens: "0",
        outputTokens: "0",
      }),
    ).toEqual({ model: "claude-sonnet-5-5", calls: 0 });
    // One side alone still reads both.
    expect(stepUsage({ nodeId: "ask", outputTokens: "300" })).toEqual({
      calls: 0,
      tokens: "0 in · 300 out",
    });
    // An empty model is none; a count that isn't one reads as 0.
    expect(
      stepUsage({ nodeId: "ask", model: "", calls: 2, inputTokens: "x" }),
    ).toEqual({ calls: 2 });
  });
});

describe("tool calls", () => {
  const ev = (
    seq: number,
    at: string | null,
    json: object,
  ): FoundryAgentEvent => ({
    seq,
    eventJson: JSON.stringify(json),
    createdAt: at,
  });
  const call = (id: string, name: string, input: object = {}) => ({
    type: "tool_call",
    tool_use_id: id,
    name,
    title: "",
    input,
  });
  const result = (id: string, name: string, extra: object = {}) => ({
    type: "tool_result",
    tool_use_id: id,
    name,
    is_error: false,
    ...extra,
  });
  const T = (s: number) => new Date(s * 1000).toISOString();

  it("pairs each call with its result, timed, in order", () => {
    const steps = toolSteps(
      [
        ev(3, T(4), result("a", "helix_foundry_list_ontologies")),
        ev(1, T(1), { type: "started", model: "m", attempt: 1 }),
        ev(2, T(2), call("a", "helix_foundry_list_ontologies")),
        ev(
          4,
          T(5),
          call("b", "helix_foundry_read_graph", { ontology_id: "o1" }),
        ),
        ev(
          5,
          T(6),
          result("b", "helix_foundry_read_graph", {
            is_error: true,
            error: "no",
          }),
        ),
        ev(6, T(7), call("c", "some_new_tool")),
        ev(7, "nope", { type: "nonsense" }),
      ],
      true,
    );
    expect(steps).toEqual([
      {
        id: "a",
        name: "helix_foundry_list_ontologies",
        label: "Listed the ontologies",
        input: {},
        at: 2000,
        end: 4000,
        status: "done",
      },
      {
        id: "b",
        name: "helix_foundry_read_graph",
        label: "Read the graph",
        input: { ontology_id: "o1" },
        at: 5000,
        end: 6000,
        status: "failed",
      },
      {
        id: "c",
        name: "some_new_tool",
        label: "some_new_tool",
        input: {},
        at: 7000,
        status: "running",
      },
    ]);
  });

  it("says a call left open never ran once the turn ended, and keeps a result without its call", () => {
    const steps = toolSteps(
      [
        ev(1, null, call("a", "helix_foundry_ask")),
        ev(
          2,
          T(3),
          result("z", "helix_foundry_get_question", { not_run: "calls" }),
        ),
      ],
      false,
    );
    expect(steps).toEqual([
      {
        id: "a",
        name: "helix_foundry_ask",
        label: "Asked the data",
        input: {},
        status: "not_run",
      },
      {
        id: "z",
        name: "helix_foundry_get_question",
        label: "Read an answer",
        input: null,
        at: 3000,
        end: 3000,
        status: "not_run",
      },
    ]);
  });
});

describe("a turn's events, page by page", () => {
  const evs = (from: number, to: number): FoundryAgentEvent[] =>
    Array.from({ length: to - from + 1 }, (_, i) => ({
      seq: from + i,
      eventJson: "{}",
    }));

  it("is not complete while an ended turn's events are behind its lastSeq", () => {
    const first = foldStepEvents(NO_STEP_EVENTS, {
      status: "done",
      lastSeq: 250,
      events: evs(1, 200),
    });
    expect([first.lastSeq, first.events.length, first.complete]).toEqual([
      200,
      200,
      false,
    ]);
    const rest = foldStepEvents(first, {
      status: "done",
      lastSeq: 250,
      events: evs(150, 250),
    });
    expect([rest.lastSeq, rest.events.length, rest.complete]).toEqual([
      250,
      250,
      true,
    ]);
  });

  it("is never complete while the turn is live, and keeps its status", () => {
    const live = foldStepEvents(NO_STEP_EVENTS, {
      status: "running",
      lastSeq: 2,
      events: evs(1, 2),
    });
    expect([live.status, live.complete]).toEqual(["running", false]);
    const kept = foldStepEvents(live, { events: [] });
    expect([kept.status, kept.lastSeq, kept.complete]).toEqual([
      "running",
      2,
      false,
    ]);
    expect(foldStepEvents(NO_STEP_EVENTS, {}).complete).toBe(false);
  });

  it("is complete once an ended turn has nothing left after the last read", () => {
    const s = foldStepEvents(
      { events: evs(1, 3), lastSeq: 3, status: "running", complete: false },
      { status: "failed", lastSeq: 9, events: [] },
    );
    expect([s.status, s.lastSeq, s.complete]).toEqual(["failed", 3, true]);
  });
});
