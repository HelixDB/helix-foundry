import type {
  AutomationAction,
  AutomationNode,
  AutomationRunCounts,
  AutomationSpec,
  FoundryAgentEvent,
  FoundryAgentTurnStatus,
  FoundryAi,
  FoundryAutomation,
  FoundryAutomationRun,
  FoundryAutomationRunNode,
  ListAgentTurnEventsResponse,
} from "../../../shared/wfe";
import { TOOL_LABELS, isLiveTurn, parseAgentEvent } from "../agent/model";
import {
  actionTarget,
  edgesInto,
  edgesOutOf,
  isLiveRun,
  type StepState,
} from "./model";

// How the Workflows area draws a workflow and its runs beyond the canvas
// (board.tsx, timeline.tsx, workbench.tsx): what each step works on, the
// branches of a run as lanes on a time axis, a Founder step's tool calls,
// and the figures they show. Pure: no React, no calls. A run's steps run
// one after another (backend/automation/run.go), so lanes never overlap in
// time: a branch a condition didn't take is a lane of its own, not taken.

// ---------------------------------------------------------------- targets

/** What a step works on: a connection, an ontology, a dashboard or a document set. */
export type TargetKind = "connector" | "ontology" | "dashboard" | "set";
/** How a step uses its target: it starts the workflow, or an action on it. */
export type TargetUse = "trigger" | AutomationAction["operation"];
export type Target = { kind: TargetKind; id: string; uses: TargetUse[] };

const ACTION_KINDS: Record<AutomationAction["operation"], TargetKind> = {
  sync_connector: "connector",
  create_load: "ontology",
  publish_dashboard: "dashboard",
};

/**
 * A target the lists don't name, as the area words one: they are still
 * loading, or it is one the person can't list (a grantee's).
 */
export const UNNAMED_TARGET: Record<TargetKind, string> = {
  connector: "A connection",
  ontology: "An ontology",
  dashboard: "A dashboard",
  set: "A document set",
};

/** A use in words, as a target's card says it. */
export const USE_TEXT: Record<TargetUse, string> = {
  trigger: "Starts it",
  sync_connector: "Sync",
  create_load: "Load",
  publish_dashboard: "Publish",
};

const actionOf = (a: AutomationAction): Target => ({
  kind: ACTION_KINDS[a.operation],
  id: actionTarget(a),
  uses: [a.operation],
});

/**
 * What one step works on: a trigger's connection, ontology or set, an
 * action's target, and what a Founder step may do without asking.
 *
 * @example
 * nodeTargets({ id: "s", kind: "action", config: { operation: "sync_connector", connector_id: "c1" }, position: { x: 0, y: 0 } });
 * // [{ kind: "connector", id: "c1", uses: ["sync_connector"] }]
 */
export function nodeTargets(n: AutomationNode): Target[] {
  switch (n.kind) {
    case "trigger": {
      const t = n.config;
      switch (t.kind) {
        case "sync_finished":
          return [{ kind: "connector", id: t.connector_id, uses: ["trigger"] }];
        case "document_arrived":
          return [{ kind: "set", id: t.set_id, uses: ["trigger"] }];
        case "load_ready":
        case "generation_finished":
        case "reviews_waiting":
          return [{ kind: "ontology", id: t.ontology_id, uses: ["trigger"] }];
        default:
          return [];
      }
    }
    case "action":
      return [actionOf(n.config)];
    case "assistant":
      return (n.config.allow || []).map(actionOf);
    default:
      return [];
  }
}

/**
 * Everything a workflow works on, each target once with all its uses, in
 * the order its steps are listed.
 */
export function specTargets(spec: AutomationSpec): Target[] {
  return spec.nodes.flatMap(nodeTargets).reduce<Target[]>((all, t) => {
    const same = (x: Target) => x.kind === t.kind && x.id === t.id;
    return all.some(same)
      ? all.map((x) =>
          same(x) ? { ...x, uses: [...new Set([...x.uses, ...t.uses])] } : x,
        )
      : [...all, t];
  }, []);
}

/** Whether a tool call's input names an id anywhere in it. */
export const mentions = (input: unknown, id: string): boolean =>
  !!id && JSON.stringify(input ?? null).includes(JSON.stringify(id));

// ---------------------------------------------------------------- lanes

/**
 * A branch of the workflow: the steps on it, in the order a run takes them.
 * Lane 0 is the trunk; another starts where a step leads to several
 * (`from`, the edge's `branch` when a condition's) and ends where its steps
 * meet again (`to`), or at the end of the workflow.
 */
export type Lane = {
  id: number;
  parent?: number;
  nodes: string[];
  from?: string;
  to?: string;
  branch?: "true" | "false";
};

/**
 * The workflow's branches as lanes, from the order a run takes its steps
 * (parseSpec's). A step after one that leads to several starts a lane; a
 * step several lead to goes on in the lane they all came from.
 *
 * @example
 * // start → check → (yes) tell | (no) load
 * runLanes(spec, ["start", "check", "tell", "load"]).map((l) => l.nodes);
 * // [["start", "check"], ["tell"], ["load"]]
 */
export function runLanes(spec: AutomationSpec, order: string[]): Lane[] {
  const lanes: Lane[] = [{ id: 0, nodes: [] }],
    laneOf = new Map<string, number>();
  const up = (l: number): number[] => {
    const parent = lanes[l]!.parent;
    return parent === undefined ? [l] : [l, ...up(parent)];
  };
  for (const id of order) {
    const ins = edgesInto(spec, id);
    let at = 0;
    if (ins.length > 1) {
      // Where branches meet: the nearest lane they all came from.
      const from = ins.map((e) => laneOf.get(e.from) ?? 0),
        chains = from.map(up);
      at = chains[0]!.find((l) => chains.every((c) => c.includes(l))) ?? 0;
      for (const chain of chains)
        for (const l of chain.slice(0, chain.indexOf(at))) lanes[l]!.to ??= id;
    } else if (ins.length === 1) {
      const e = ins[0]!,
        source = laneOf.get(e.from) ?? 0;
      if (edgesOutOf(spec, e.from).length > 1) {
        at = lanes.length;
        lanes.push({
          id: at,
          parent: source,
          nodes: [],
          from: e.from,
          ...(e.branch && { branch: e.branch }),
        });
      } else at = source;
    }
    laneOf.set(id, at);
    lanes[at]!.nodes.push(id);
  }
  return lanes;
}

/** How a lane went in a run: taken, not taken (a branch skipped), or not reached yet. */
export type LaneState = "taken" | "not_taken" | "waiting";

export function laneState(
  lane: Lane,
  states: ReadonlyMap<string, StepState>,
): LaneState {
  const s = lane.nodes.map((id) => states.get(id) ?? "waiting");
  if (s.some((x) => x !== "skipped" && x !== "waiting")) return "taken";
  return s.some((x) => x === "skipped") ? "not_taken" : "waiting";
}

/**
 * Each step that leads to several, with how many of its branches the run
 * took of those it has: a condition takes one of two.
 */
export function forkCounts(
  lanes: Lane[],
  states: ReadonlyMap<string, StepState>,
): Map<string, { taken: number; total: number }> {
  return lanes.reduce((m, l) => {
    if (!l.from) return m;
    const c = m.get(l.from) ?? { taken: 0, total: 0 };
    return m.set(l.from, {
      taken: c.taken + (laneState(l, states) === "taken" ? 1 : 0),
      total: c.total + 1,
    });
  }, new Map<string, { taken: number; total: number }>());
}

// ---------------------------------------------------------------- the time axis

/** When a step started and ended, in ms since the epoch; unset when it hasn't. */
export type Span = { start?: number; end?: number };
/** Where a step's pill sits on the track, in px. */
export type Placed = { x: number; width: number };

/**
 * How wide pills are and how far apart: each at least `min` px, or its
 * own width in `widths` (what its title needs); `gap` after the step before
 * it, and `fork` (else `gap`) after the step a branch leaves from, room for
 * the wire that bends into the branch.
 */
export type PillSizes = {
  min: number;
  gap: number;
  fork?: number;
  widths?: ReadonlyMap<string, number>;
};

/**
 * Places each step's pill on a track `width` px wide that runs from `from`
 * to `to` (ms): at its start, as long as it ran (a live one up to `to`), at
 * least its least width (`PillSizes`); never before the end of the step
 * before it on its lane, the step it branched from, or the steps that meet
 * in it, plus their gap, so steps that took no time still read one after
 * another. A step not reached yet, or on a branch not taken, follows them.
 * Returns the places and how wide they reach, which may be past `width`.
 */
export function placeSteps(
  spec: AutomationSpec,
  order: string[],
  lanes: Lane[],
  spans: ReadonlyMap<string, Span>,
  axis: { from: number; to: number; width: number },
  { min, gap, fork = gap, widths }: PillSizes,
): { places: Map<string, Placed>; extent: number } {
  const span = Math.max(1, axis.to - axis.from),
    px = (t: number) => Math.max(0, ((t - axis.from) / span) * axis.width);
  const laneOf = new Map(
      lanes.flatMap((l) => l.nodes.map((id): [string, Lane] => [id, l])),
    ),
    places = new Map<string, Placed>(),
    ends = (id: string) => {
      const p = places.get(id);
      return p ? p.x + p.width + gap : 0;
    };
  const cursor = new Map<number, number>();
  for (const id of order) {
    const lane = laneOf.get(id)!,
      ins = edgesInto(spec, id).map((e) => e.from),
      head = lane.nodes[0] === id && lane.from;
    const after = Math.max(
      cursor.get(lane.id) ?? 0,
      head ? ends(lane.from!) - gap + fork : 0,
      ...(ins.length > 1 ? ins.map(ends) : [0]),
    );
    const s = spans.get(id),
      least = widths?.get(id) ?? min,
      start = s?.start === undefined ? after : Math.max(px(s.start), after),
      width =
        s?.start === undefined
          ? least
          : Math.max(least, px(s.end ?? axis.to) - px(s.start));
    places.set(id, { x: start, width });
    cursor.set(lane.id, start + width + gap);
  }
  const extent = Math.max(
    axis.width,
    ...[...places.values()].map((p) => p.x + p.width),
  );
  return { places, extent };
}

/**
 * Places the steps as `placeSteps` does, on a time axis narrowed until
 * their pills fit in `width`, so steps pushed past the run's end by the
 * least widths and gaps of those before them still show; at most to half
 * of `width`, past which the track scrolls. Returns the places, how wide
 * they reach (at least `width`) and `scale`, the px the time axis spans.
 * Each try narrows it by what the last overshot, which the pills placed
 * by time give back only in part, hence a few tries.
 */
export function fitSteps(
  spec: AutomationSpec,
  order: string[],
  lanes: Lane[],
  spans: ReadonlyMap<string, Span>,
  axis: { from: number; to: number; width: number },
  sizes: PillSizes,
): { places: Map<string, Placed>; extent: number; scale: number } {
  const floor = axis.width / 2,
    place = (scale: number) =>
      placeSteps(spec, order, lanes, spans, { ...axis, width: scale }, sizes);
  let scale = axis.width,
    placed = place(scale);
  for (let i = 0; i < 6 && placed.extent > axis.width && scale > floor; i++) {
    scale = Math.max(floor, scale - (placed.extent - axis.width));
    placed = place(scale);
  }
  return {
    places: placed.places,
    extent: Math.max(axis.width, placed.extent),
    scale,
  };
}

const TICK_STEPS = [
  1, 2, 5, 10, 15, 30, 60, 120, 300, 600, 900, 1800, 3600, 7200, 21600,
].map((s) => s * 1000);

/**
 * Where the time axis is marked, in ms from the start: the first step from
 * 1 s to 6 h that marks it at most `most` times.
 *
 * @example
 * ticks(64_000); // [0, 15000, 30000, 45000, 60000]
 */
export function ticks(duration: number, most = 6): number[] {
  const d = Math.max(0, duration),
    step =
      TICK_STEPS.find((s) => d / s <= most - 1) ??
      TICK_STEPS[TICK_STEPS.length - 1]!;
  return Array.from({ length: Math.floor(d / step) + 1 }, (_, i) => i * step);
}

// ---------------------------------------------------------------- figures

/**
 * A duration as a clock: m:ss, or h:mm:ss from an hour.
 *
 * @example
 * clock(43_000); // "0:43"
 * clock(3_725_000); // "1:02:05"
 */
export function clock(ms: number): string {
  const s = Math.max(0, Math.floor(ms / 1000)),
    h = Math.floor(s / 3600),
    m = Math.floor((s % 3600) / 60),
    sec = String(s % 60).padStart(2, "0");
  return h ? `${h}:${String(m).padStart(2, "0")}:${sec}` : `${m}:${sec}`;
}

const ms = (iso?: string | null) => {
  const t = Date.parse(iso || "");
  return Number.isFinite(t) ? t : undefined;
};

/** When a step or a run started and ended, in ms. */
export const spanOf = (x: {
  startedAt?: string | null;
  finishedAt?: string | null;
}): Span => ({ start: ms(x.startedAt), end: ms(x.finishedAt) });

/**
 * How long a run took, or has taken so far while live; undefined before it
 * starts and for one that ended without times.
 */
export function runDuration(
  r: FoundryAutomationRun,
  now: number,
): number | undefined {
  const { start, end } = spanOf(r);
  if (start === undefined) return undefined;
  if (end !== undefined) return Math.max(0, end - start);
  return isLiveRun(r) ? Math.max(0, now - start) : undefined;
}

/**
 * How long its runs usually take: the median of the runs that ended, with
 * both times; undefined with none.
 *
 * @example
 * typicalDuration([run(10_000), run(30_000), run(20_000)]); // 20000
 */
export function typicalDuration(
  runs: readonly FoundryAutomationRun[],
): number | undefined {
  const took = runs
    .filter((r) => r.status === "succeeded" || r.status === "failed")
    .map((r) => runDuration(r, 0))
    .filter((d): d is number => d !== undefined)
    .sort((a, b) => a - b);
  if (!took.length) return undefined;
  const mid = Math.floor(took.length / 2);
  return took.length % 2 ? took[mid]! : (took[mid - 1]! + took[mid]!) / 2;
}

/**
 * Each step's share of what the run spent, in the order a run takes them,
 * steps that spent nothing included: against the run's total, or the sum
 * of its steps when that is more (a run's total is read apart from them).
 */
export function spendShares(
  order: string[],
  spent: ReadonlyMap<string, number>,
  total: number,
): { id: string; micros: number; share: number }[] {
  const sum = order.reduce((s, id) => s + (spent.get(id) ?? 0), 0),
    whole = Math.max(total, sum);
  return order.map((id) => {
    const micros = spent.get(id) ?? 0;
    return { id, micros, share: whole > 0 ? micros / whole : 0 };
  });
}

/**
 * The Board's head: how many workflows, how many have a run live now, and
 * over the period the overview reads, the actions waiting for someone and
 * what the runs spent.
 */
export function fleetCounts(
  automations: readonly FoundryAutomation[],
  totals: AutomationRunCounts,
) {
  return {
    workflows: automations.length,
    running: automations.filter((a) => isLiveRun(a.lastRun)).length,
    waiting: totals.waiting || 0,
    usdMicros: totals.usdMicros || "0",
  };
}

/** The workspace's AI provider, as a mark: whose model Founder steps run on. */
export type Vendor = "claude" | "openai" | "cohere";

/**
 * The model Founder steps run on (the workspace's questions model) and its
 * maker's mark when Foundry has one: the setting in force, else the
 * deployment's default.
 */
export function askModel(ai: FoundryAi | undefined): {
  vendor?: Vendor;
  model?: string;
} {
  const kind = ai?.active?.kind ?? ai?.default?.kind,
    model =
      (ai?.active
        ? ai.active.models?.ask?.name
        : ai?.default?.models?.ask?.name) || undefined;
  const vendor: Vendor | undefined =
    kind === "FOUNDRY_AI_KIND_ANTHROPIC"
      ? "claude"
      : kind === "FOUNDRY_AI_KIND_OPENAI" ||
          kind === "FOUNDRY_AI_KIND_AZURE_OPENAI"
        ? "openai"
        : kind === "FOUNDRY_AI_KIND_COHERE"
          ? "cohere"
          : kind === "FOUNDRY_AI_KIND_BEDROCK" &&
              /claude|anthropic/i.test(model || "")
            ? "claude"
            : undefined;
  return { ...(vendor && { vendor }), ...(model && { model }) };
}

/**
 * Whose model one is, by its name, when Foundry has a mark for its maker:
 * a Founder step's model as its turn recorded it carries no provider kind.
 *
 * @example
 * modelVendor("claude-sonnet-5-5"); // "claude"
 * modelVendor("llama3.1"); // undefined
 */
export function modelVendor(model: string): Vendor | undefined {
  if (/claude|anthropic/i.test(model)) return "claude";
  if (/^(gpt|o\d|chatgpt)|openai/i.test(model)) return "openai";
  if (/^command|cohere/i.test(model)) return "cohere";
  return undefined;
}

/**
 * A count of tokens in a few characters: as it is under a thousand, then
 * in thousands (k) or millions (M) to one decimal, a trailing .0 dropped.
 *
 * @example
 * compactTokens(820); // "820"
 * compactTokens(12_400); // "12.4k"
 * compactTokens(2_000_000); // "2M"
 */
export function compactTokens(n: number): string {
  const v = Math.max(0, Math.round(n)),
    one = (x: number) => x.toFixed(1).replace(/\.0$/, "");
  if (v < 1000) return String(v);
  return v < 999_950 ? `${one(v / 1000)}k` : `${one(v / 1_000_000)}M`;
}

export type StepUsage = { model?: string; calls: number; tokens?: string };

/**
 * What a Founder step's turn recorded, as a run got alone carries it to
 * whoever may see its output: the model it ran, its tool calls, and its
 * tokens ("12.4k in · 1.1k out") once its settled attempts read or wrote
 * any (a live turn's lag behind). Undefined for any other step, and for a
 * member who doesn't see its output: the WFE sends them none of it.
 *
 * @example
 * stepUsage({ nodeId: "ask", model: "claude-sonnet-5-5", calls: 4, inputTokens: "12400", outputTokens: "1100" });
 * // { model: "claude-sonnet-5-5", calls: 4, tokens: "12.4k in · 1.1k out" }
 */
export function stepUsage(
  step?: FoundryAutomationRunNode,
): StepUsage | undefined {
  if (
    !step ||
    (!step.model &&
      step.calls === undefined &&
      step.inputTokens === undefined &&
      step.outputTokens === undefined)
  )
    return undefined;
  const count = (s?: string) => {
    const n = Number(s || 0);
    return Number.isFinite(n) ? n : 0;
  };
  const input = count(step.inputTokens),
    output = count(step.outputTokens);
  return {
    ...(step.model && { model: step.model }),
    calls: step.calls ?? 0,
    ...((input > 0 || output > 0) && {
      tokens: `${compactTokens(input)} in · ${compactTokens(output)} out`,
    }),
  };
}

// ---------------------------------------------------------------- tool calls

/**
 * A Founder step's turn's events as read so far. `complete` once the turn
 * ended and every event up to its `lastSeq` has been read: the WFE sends at
 * most 200 a page, so an ended turn may still have events to read.
 */
export type StepEvents = {
  events: FoundryAgentEvent[];
  lastSeq: number;
  status?: FoundryAgentTurnStatus;
  complete: boolean;
};

export const NO_STEP_EVENTS: StepEvents = {
  events: [],
  lastSeq: 0,
  complete: false,
};

/**
 * Folds one page of a turn's events (read after `prev.lastSeq`) into what
 * was read before, dropping events already read. An ended turn is complete
 * once its events reach the page's `lastSeq`, or when a page after the last
 * one read holds none (nothing is left to read).
 *
 * ```ts
 * const s = foldStepEvents(NO_STEP_EVENTS, {
 *   status: "done",
 *   lastSeq: 400,
 *   events: [{ seq: 1, eventJson: "{}", createdAt: "" }],
 * });
 * [s.lastSeq, s.complete]; // [1, false]: 399 more to read
 * ```
 */
export function foldStepEvents(
  prev: StepEvents,
  page: ListAgentTurnEventsResponse,
): StepEvents {
  const fresh = (page.events || []).filter((e) => e.seq > prev.lastSeq);
  const lastSeq = Math.max(prev.lastSeq, ...fresh.map((e) => e.seq));
  const status = page.status ?? prev.status;
  return {
    events: [...prev.events, ...fresh],
    lastSeq,
    ...(status && { status }),
    complete:
      !!status &&
      !isLiveTurn({ status }) &&
      (!fresh.length || lastSeq >= (page.lastSeq || 0)),
  };
}

/** One tool call of a Founder step's turn: its owner's alone to read. */
export type ToolStep = {
  id: string;
  name: string;
  // The dock's words for it (TOOL_LABELS), else its title or name.
  label: string;
  input: unknown;
  at?: number;
  end?: number;
  status: "running" | "done" | "failed" | "not_run";
};

/**
 * A turn's tool calls from its events, each paired with its result and
 * timed by the events' times. A call with no result runs while the turn is
 * `live`; once it ended, it never ran. A result without its call is a step
 * of its own.
 */
export function toolSteps(
  events: readonly FoundryAgentEvent[],
  live: boolean,
): ToolStep[] {
  const steps = [...events]
    .sort((a, b) => a.seq - b.seq)
    .reduce<ToolStep[]>((all, e) => {
      const ev = parseAgentEvent(e.eventJson),
        at = ms(e.createdAt);
      if (ev?.type === "tool_call")
        return [
          ...all,
          {
            id: ev.tool_use_id,
            name: ev.name,
            label: TOOL_LABELS[ev.name] || ev.title || ev.name,
            input: ev.input,
            ...(at !== undefined && { at }),
            status: "running",
          },
        ];
      if (ev?.type !== "tool_result") return all;
      const status = ev.not_run ? "not_run" : ev.is_error ? "failed" : "done";
      const i = all.findIndex(
        (s) => s.id === ev.tool_use_id && s.status === "running",
      );
      if (i < 0)
        return [
          ...all,
          {
            id: ev.tool_use_id,
            name: ev.name,
            label: TOOL_LABELS[ev.name] || ev.name,
            input: null,
            ...(at !== undefined && { at, end: at }),
            status,
          },
        ];
      return all.map((s, j) =>
        j === i ? { ...s, ...(at !== undefined && { end: at }), status } : s,
      );
    }, []);
  return live
    ? steps
    : steps.map((s) =>
        s.status === "running" ? { ...s, status: "not_run" as const } : s,
      );
}
