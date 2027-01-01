import { SHOWS_COST } from "../../../shared/deployment";
import type * as wfe from "../../../shared/wfe";
import { plural } from "../../kit/util";
import { formatUsd } from "../documents/model";
import { PHASE_TEXT } from "./progress";
import { sourceKey, type Lane, type PlanBase } from "./plan-model";

// What the plan page (plan.tsx) makes of a subgraph plan: the edits a
// proposed plan takes before it is saved (each a new DraftPlan, the plan
// it was given left as it was), the subgraphs an entry may use, when the
// page reads the plan again, what each state is called, the ceiling as a
// person types it, and the versions a run made. Pure: nothing here reads
// the network, storage or the clock.

// ---------------------------------------------------------------- Edits

const withEntry = (
  plan: wfe.DraftPlan,
  entry: number,
  change: (e: wfe.PlanEntry) => wfe.PlanEntry,
): wfe.DraftPlan => ({
  ...plan,
  entries: plan.entries.map((e, i) => (i === entry ? change(e) : e)),
});

/**
 * Renames `entry`, and every other entry's use of its old name with it
 * (none while another entry shares that name). An entry past the end
 * leaves the plan as it is.
 *
 * @example
 * // sales uses core.
 * renameEntry({ entries: [core, sales] }, 0, "shared").entries[1].uses; // ["shared"]
 */
export function renameEntry(
  plan: wfe.DraftPlan,
  entry: number,
  name: string,
): wfe.DraftPlan {
  const old = plan.entries[entry]?.name;
  if (old === undefined) return plan;
  const shared = plan.entries.some((e, i) => i !== entry && e.name === old);
  return {
    ...plan,
    entries: plan.entries.map((e, i) =>
      i === entry
        ? { ...e, name }
        : shared || !e.uses?.includes(old)
          ? e
          : { ...e, uses: e.uses.map((u) => (u === old ? name : u)) },
    ),
  };
}

/** `entry` with `description`. */
export const describeEntry = (
  plan: wfe.DraftPlan,
  entry: number,
  description: string,
): wfe.DraftPlan => withEntry(plan, entry, (e) => ({ ...e, description }));

/**
 * `entry` using `use` (`on`) or not, its other uses in the order they
 * were; a use it has already is not added twice.
 *
 * @example
 * setUse({ entries: [core, sales] }, 1, "core", true).entries[1].uses; // ["core"]
 */
export const setUse = (
  plan: wfe.DraftPlan,
  entry: number,
  use: string,
  on: boolean,
): wfe.DraftPlan =>
  withEntry(plan, entry, (e) => {
    const uses = (e.uses ?? []).filter((u) => u !== use);
    return { ...e, uses: on ? [...uses, use] : uses };
  });

/**
 * `entry` holding `source` (`on`) or not, as the source grid ticks it: a
 * source it holds is not added twice, and every reference to the source
 * goes when it is taken out.
 */
export const setSource = (
  plan: wfe.DraftPlan,
  entry: number,
  source: wfe.PlanSourceRef,
  on: boolean,
): wfe.DraftPlan =>
  withEntry(plan, entry, (e) => {
    const key = sourceKey(source),
      rest = e.sources.filter((s) => sourceKey(s) !== key);
    return { ...e, sources: on ? [...rest, source] : rest };
  });

/**
 * `entry` moved one place earlier (-1) or later (1); a move past either end
 * leaves the plan as it is. Uses stay as they are: the checks say when an
 * entry now comes before one it uses.
 */
export function moveEntry(
  plan: wfe.DraftPlan,
  entry: number,
  by: -1 | 1,
): wfe.DraftPlan {
  const to = entry + by;
  if (entry < 0 || to < 0 || to >= plan.entries.length) return plan;
  const entries = [...plan.entries];
  [entries[entry], entries[to]] = [entries[to]!, entries[entry]!];
  return { ...plan, entries };
}

/**
 * The plan without `entry`, and without other entries' uses of its name
 * (unless another entry keeps that name). Its sources are left out of the
 * plan unless another entry holds them.
 */
export function removeEntry(plan: wfe.DraftPlan, entry: number): wfe.DraftPlan {
  const gone = plan.entries[entry];
  if (!gone) return plan;
  const entries = plan.entries.filter((_, i) => i !== entry),
    kept = entries.some((e) => e.name === gone.name);
  return {
    ...plan,
    entries: kept
      ? entries
      : entries.map((e) =>
          e.uses?.includes(gone.name)
            ? { ...e, uses: e.uses.filter((u) => u !== gone.name) }
            : e,
        ),
  };
}

/**
 * The subgraphs `entry` may tick in its uses: the version's subgraphs, then
 * the entries before it (each once, never itself), then any other it uses
 * already, so it can be unticked.
 *
 * @example
 * usableBy({ entries: [core, sales, support] }, null, 1); // ["core"]
 */
export function usableBy(
  plan: wfe.DraftPlan,
  base: PlanBase,
  entry: number,
): string[] {
  const own = plan.entries[entry];
  if (!own) return [];
  return [
    ...new Set([
      ...(base ?? []).map((s) => s.name),
      ...plan.entries.slice(0, entry).map((e) => e.name),
      ...(own.uses ?? []),
    ]),
  ].filter((n) => n && n !== own.name);
}

// ---------------------------------------------------------------- Reading

const LIVE: readonly (wfe.OntologyGenerationStatus | undefined)[] = [
  "ONTOLOGY_GENERATION_STATUS_QUEUED",
  "ONTOLOGY_GENERATION_STATUS_RUNNING",
];

/**
 * Whether the page reads the plan again soon: while it runs, or a step of
 * it is queued or running (a cancel's live step until it ends). A plan
 * that holds, ended or is proposed waits for a person.
 */
export const planPolls = (plan: wfe.OntologyPlan | undefined): boolean =>
  !!plan &&
  (plan.state === "running" ||
    (plan.steps ?? []).some((s) => LIVE.includes(s.status)));

/** What each state of a plan is called. */
export const PLAN_STATE_WORDS: Record<wfe.PlanState, string> = {
  proposed: "Proposed",
  running: "Running",
  holding: "Waiting for you",
  done: "Done",
  cancelled: "Cancelled",
  expired: "Expired",
};

/**
 * A dollar amount as a person types it ("12", "$12.50", "1,200") in
 * millionths of a dollar, or null for anything else, zero or less.
 *
 * @example
 * usdMicros("$1,212.5"); // 1212500000
 * usdMicros("ten"); // null
 */
export function usdMicros(text: string): number | null {
  const cleaned = text.trim().replace(/^\$/, "").replaceAll(",", "");
  if (!/^\d+(\.\d{0,6})?$|^\.\d{1,6}$/.test(cleaned)) return null;
  const micros = Math.round(Number(cleaned) * 1e6);
  return micros > 0 ? micros : null;
}

/**
 * Millionths of a dollar as a ceiling's field starts: dollars with cents,
 * rounded up so the field never holds less than the amount.
 *
 * @example
 * usdField(1_125_001); // "1.13"
 */
export const usdField = (micros: number): string =>
  (Math.ceil(Math.max(0, micros) / 10_000) / 100).toFixed(2);

/** One version a plan's run made: the step's entry, how, and the version. */
export type MadeVersion = {
  entry: number;
  name: string;
  mode: wfe.PlanStepMode;
  versionId: string;
  generationId: string;
};

/**
 * Every version a plan's steps made, oldest first: each succeeded step's
 * (an exports revision's too), named by its entry.
 */
export const madeVersions = (plan: wfe.OntologyPlan): MadeVersion[] =>
  (plan.steps ?? []).flatMap((s): MadeVersion[] =>
    s.status === "ONTOLOGY_GENERATION_STATUS_SUCCEEDED" && s.resultVersionId
      ? [
          {
            entry: s.entry ?? 0,
            name: plan.plan?.entries[s.entry ?? 0]?.name ?? "A subgraph",
            mode: s.mode ?? "draft",
            versionId: s.resultVersionId,
            generationId: s.generationId,
          },
        ]
      : [],
  );

/**
 * What a new plan after this one starts as, on Generate: Add a subgraph
 * once the ontology has a version (made over one, or made one), else Plan
 * subgraphs.
 */
export const nextPlanMode = (plan: wfe.OntologyPlan): "add" | "plan" =>
  plan.baseVersionId || plan.headVersionId || madeVersions(plan).length
    ? "add"
    : "plan";

/**
 * A lane's line under its name: what its entry is doing, then what its
 * steps spent (an install's) and took, and how many there were past one.
 *
 * @example
 * laneLine({ state: "drafted", usdMicros: 1_200_000, elapsedSecs: 420, steps: 1, … }); // "Drafted · 7 min"
 */
export function laneLine(lane: Lane): string {
  const doing = ((): string => {
    switch (lane.state) {
      case "planned":
        return "Not started yet";
      case "drafting":
        return lane.queued
          ? "Waiting to start"
          : (lane.progress?.phase &&
              lane.progress.phase !== "ONTOLOGY_GENERATION_PHASE_UNSPECIFIED" &&
              PHASE_TEXT[lane.progress.phase]) ||
              "Drafting";
      case "needs_input":
        return "The agent asked questions";
      case "drafted":
        return "Drafted";
      case "stopped":
        return "Stopped at its step limit";
      case "failed":
        return lane.error.replace(/^./, (c) => c.toUpperCase());
    }
  })();
  const minutes = Math.floor(lane.elapsedSecs / 60);
  return [
    doing,
    ...(SHOWS_COST && lane.usdMicros > 0 ? [formatUsd(lane.usdMicros)] : []),
    ...(lane.elapsedSecs > 0
      ? [minutes ? `${minutes} min` : "under a minute"]
      : []),
    ...(lane.steps > 1 ? [plural(lane.steps, "generation")] : []),
  ].join(" · ");
}

// ---------------------------------------------------------------- Elsewhere

/**
 * A running plan's lanes in a sentence or two, for the overview and the
 * setup flow: how many subgraphs are drafted, then the one under way.
 *
 * @example
 * laneSummary([{ name: "core", state: "drafted", … }, { name: "sales", state: "drafting", queued: false, … }]);
 * // "1 of 2 subgraphs drafted. Drafting sales."
 */
export function laneSummary(lanes: readonly Lane[]): string {
  const drafted = lanes.filter((l) => l.state === "drafted").length,
    now = lanes.find(
      (l) => l.state === "drafting" || l.state === "needs_input",
    );
  const head = `${drafted} of ${plural(lanes.length, "subgraph")} drafted.`;
  if (!now) return head;
  return `${head} ${
    now.state === "needs_input"
      ? `${now.name} waits for answers to the agent’s questions.`
      : now.queued
        ? `${now.name} is queued.`
        : `Drafting ${now.name}.`
  }`;
}

/**
 * What an ontology's live plan says where only its summary
 * (FoundryOntologyLivePlan) is read: the job dock's card of a plan that
 * waits for a person, by its hold.
 *
 * @example
 * liveHoldLine({ id: "p", state: "holding", holdReason: "review", entryName: "core" });
 * // "core is drafted. Review it, then continue."
 * liveHoldLine({ id: "p", state: "running" }); // null
 */
export function liveHoldLine(plan: wfe.FoundryOntologyLivePlan): string | null {
  if (plan.state !== "holding") return null;
  const name = plan.entryName || "A subgraph";
  switch (plan.holdReason) {
    case "review":
      return `${name} is drafted. Review it, then continue.`;
    case "failed":
      return `${name} failed.`;
    case "capped":
      return `${name} stopped at its step limit.`;
    case "exports_wanted":
      return `${name} wants more of other subgraphs.`;
    case "ceiling":
      return SHOWS_COST
        ? "It reached the ceiling on its spend."
        : "It has used more AI than it was expected to.";
    case "driver_gone":
      return "The person running it can no longer manage it.";
    case "refused":
      return `${name} can’t be drafted yet.`;
    case "too_large":
      return "This ontology is too large to draft one more subgraph in a step.";
    case "paused":
      return "Paused.";
    case "allowance":
      return "This workspace has used its AI for this period.";
  }
}
