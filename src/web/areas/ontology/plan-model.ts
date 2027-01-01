import { ApiError, sentence } from "../../api";
import { plural } from "../../kit/util";
import { SHOWS_COST } from "../../../shared/deployment";
import { isRecord } from "../../../shared/json";
import type * as wfe from "../../../shared/wfe";
import { formatUsd } from "../documents/model";
import { TYPE_HUES } from "./colors";
import * as subgraphs from "./subgraphs";

// A subgraph plan as the site reads it (contract 4.49.0, wfe.ts "Ontology:
// subgraphs"): what each entry's lane shows, what a hold says and offers,
// what the estimate comes to, a version's subgraph's status, a subgraph's
// hue, and the backend's plan checks (backend/ontology/draftplan Validate and
// Expand) ported word for word so a form shows them before it sends. Pure:
// nothing here reads the network, storage or the clock, trusts a shape the
// engine wrote, or throws.

// ---------------------------------------------------------------- Lanes

/** What a lane says of its state. */
export const LANE_WORDS: Record<LaneState, string> = {
  planned: "Planned",
  drafting: "Drafting",
  needs_input: "Waiting for answers",
  drafted: "Drafted",
  stopped: "Stopped at its step limit",
  failed: "Failed",
};

/**
 * Where one entry of a plan stands, from its newest step. `stopped` is a
 * step that made a version but stopped at its step limit (the plan holds
 * `capped`): neither drafted nor failed.
 */
export type LaneState =
  | "planned"
  | "drafting"
  | "needs_input"
  | "drafted"
  | "stopped"
  | "failed";

/**
 * One entry's lane: its place and name, its steps' spend (every attempt's,
 * and the live attempt's so far) and running time, how many steps it took,
 * and its state with what that state links to.
 */
export type Lane = {
  entry: number;
  name: string;
  mode: wfe.PlanEntryMode;
  usdMicros: number;
  elapsedSecs: number;
  steps: number;
} & (
  | { state: "planned" }
  | {
      state: "drafting";
      // The live step, or the exports revision whose redraft comes next.
      generationId: string;
      // Queued, not yet running (or its redraft not yet queued).
      queued: boolean;
      progress: wfe.OntologyGenerationProgress | null;
    }
  | {
      state: "needs_input";
      // Its questions are answered on its generation's page.
      generationId: string;
      // When Helix answers them itself; null when the WFE didn't say.
      answersDueAt: string | null;
    }
  | { state: "drafted"; generationId: string; versionId: string | null }
  | { state: "stopped"; generationId: string; versionId: string | null }
  | { state: "failed"; generationId: string; error: string }
);

const LIVE: readonly (wfe.OntologyGenerationStatus | undefined)[] = [
  "ONTOLOGY_GENERATION_STATUS_QUEUED",
  "ONTOLOGY_GENERATION_STATUS_RUNNING",
];
const SUCCEEDED = "ONTOLOGY_GENERATION_STATUS_SUCCEEDED";

// An int64 string (or number) as a number: anything else, or a negative, is 0.
const micros = (raw: unknown): number => {
  const n = Number(raw ?? 0);
  return Number.isFinite(n) && n > 0 ? n : 0;
};

/** A plan step's entry (missing is 0). */
const entryOf = (s: wfe.PlanStep) => s.entry ?? 0;

/** A step that finished its entry: a draft or redraft whose draft is done. */
const finishedStep = (s: wfe.PlanStep) =>
  s.status === SUCCEEDED && s.mode !== "exports" && s.finished === true;

/**
 * Every entry's lane, in plan order, from the plan's steps (oldest first).
 * An entry with no step is planned; otherwise its newest step decides:
 * queued or running is drafting, waiting for answers is needs_input, failed
 * or cancelled is failed, and a succeeded step is drafted when its draft
 * finished, stopped when it didn't. A succeeded exports revision is the
 * redraft to come (drafting, queued) while the plan runs; otherwise the
 * entry reads by its newest finished step. Spend adds every step's, and a
 * live step's attempt so far; time adds each step's turns.
 *
 * @example
 * // core drafted; sales running.
 * planLanes(plan).map((l) => l.state); // ["drafted", "drafting"]
 */
export function planLanes(plan: wfe.OntologyPlan): Lane[] {
  const steps = plan.steps ?? [];
  return (plan.plan?.entries ?? []).map((e, entry): Lane => {
    const own = steps.filter((s) => entryOf(s) === entry);
    const base = {
      entry,
      name: e.name,
      mode: e.mode,
      steps: own.length,
      usdMicros: own.reduce(
        (sum, s) =>
          sum +
          micros(s.spentUsdMicros) +
          (LIVE.includes(s.status)
            ? Math.round(micros(s.progress?.usd) * 1e6)
            : 0),
        0,
      ),
      elapsedSecs: own.reduce(
        (sum, s) => sum + micros(s.progress?.elapsedSecs),
        0,
      ),
    };
    const last = own.at(-1);
    if (!last) return { ...base, state: "planned" };
    const generationId = last.generationId;
    switch (last.status) {
      case "ONTOLOGY_GENERATION_STATUS_NEEDS_INPUT":
        return {
          ...base,
          state: "needs_input",
          generationId,
          answersDueAt: last.answersDueAt || null,
        };
      case "ONTOLOGY_GENERATION_STATUS_FAILED":
        return {
          ...base,
          state: "failed",
          generationId,
          error: last.error || "This step failed.",
        };
      case "ONTOLOGY_GENERATION_STATUS_CANCELLED":
        return {
          ...base,
          state: "failed",
          generationId,
          error: "This step was cancelled.",
        };
      case SUCCEEDED: {
        if (last.mode !== "exports")
          return {
            ...base,
            state: last.finished ? "drafted" : "stopped",
            generationId,
            versionId: last.resultVersionId || null,
          };
        if (plan.state === "running")
          return {
            ...base,
            state: "drafting",
            generationId,
            queued: true,
            progress: null,
          };
        const done = own.findLast(finishedStep);
        return done
          ? {
              ...base,
              state: "drafted",
              generationId: done.generationId,
              versionId: done.resultVersionId || null,
            }
          : { ...base, state: "planned" };
      }
      default:
        // Queued, running, or a status this site doesn't know: something
        // of it exists and hasn't ended.
        return {
          ...base,
          state: "drafting",
          generationId,
          queued: last.status !== "ONTOLOGY_GENERATION_STATUS_RUNNING",
          progress: last.progress ?? null,
        };
    }
  });
}

// ---------------------------------------------------------------- Holds

/**
 * What a hold offers. `review` opens the version entry 0's step made, on
 * its Subgraphs tab (`?tab=subgraphs&subgraph=`); `continue` and `retry` send
 * `continue: {}`; `apply` and `skip` answer an exports_wanted hold; `raise`
 * sends a ceiling above `minUsdMicros` (`suggestedUsdMicros` to start
 * from).
 */
export type HoldAction =
  | { kind: "review"; versionId: string; subgraph: string }
  | { kind: "continue" }
  | { kind: "retry" }
  | { kind: "apply" }
  | { kind: "skip" }
  | { kind: "raise"; minUsdMicros: number; suggestedUsdMicros: number };

/** The button each action is. */
export const HOLD_ACTION_WORDS: Record<HoldAction["kind"], string> = {
  review: "Review it",
  continue: "Continue",
  retry: "Try again",
  apply: "Add and redraft",
  skip: "Skip",
  // A hosted plan names no amount: continuing raises it by what is left.
  raise: SHOWS_COST ? "Raise and continue" : "Continue",
};

/**
 * What a plan waiting for a person says, and what it offers: a hold (`kind`
 * its reason), or `pausing`, a running plan asked to pause whose live step
 * finishes first. `settingsLinked` text is the WFE's words, shown through
 * `SettingsLinked` (it may name Settings › AI models).
 */
export type HoldCopy = {
  kind: wfe.HoldReason | "pausing";
  entry: number;
  text: string;
  settingsLinked: boolean;
  actions: HoldAction[];
};

// An entry's name; a hold or step naming one the plan lacks reads generically.
const entryName = (plan: wfe.OntologyPlan, entry: number) =>
  plan.plan?.entries[entry]?.name ?? "A subgraph";

// "sales wants Customer and Product from core, and to use billing."
function wantedText(name: string, wanted: wfe.PlanWanted | null | undefined) {
  const owners = new Map<string, string[]>();
  for (const e of wanted?.exports ?? [])
    owners.set(e.subgraph, [...(owners.get(e.subgraph) ?? []), e.type]);
  const exports = [...owners].map(
      ([owner, types]) => `${andList(types)} from ${owner}`,
    ),
    uses = wanted?.uses ?? [];
  if (!exports.length && !uses.length)
    return `${name} wants more of other subgraphs.`;
  if (!exports.length) return `${name} wants to use ${andList(uses)}.`;
  return (
    `${name} wants ${andList(exports)}` +
    (uses.length ? `, and to use ${andList(uses)}` : "") +
    "."
  );
}

const andList = (words: readonly string[]) =>
  new Intl.ListFormat("en", { style: "long", type: "conjunction" }).format(
    words,
  );

/**
 * What a plan waiting for a person says and offers, or null when nothing
 * waits: a holding plan by its reason (S2's table), and a running plan
 * asked to pause while a step is live ("Paused: sales finishes first.",
 * nothing to do but wait).
 *
 * @example
 * // A plan holding for review of its first entry, core.
 * holdCopy(holding)?.text; // "core is drafted. Review it, then continue."
 * // A running plan no one asked to pause.
 * holdCopy(running); // null
 */
export function holdCopy(plan: wfe.OntologyPlan): HoldCopy | null {
  if (plan.state === "running") {
    const live = (plan.steps ?? []).findLast(
      (s) =>
        LIVE.includes(s.status) ||
        s.status === "ONTOLOGY_GENERATION_STATUS_NEEDS_INPUT",
    );
    if (!plan.pauseRequested || !live) return null;
    return {
      kind: "pausing",
      entry: entryOf(live),
      text: `Paused: ${entryName(plan, entryOf(live))} finishes first.`,
      settingsLinked: false,
      actions: [],
    };
  }
  if (plan.state !== "holding") return null;
  const reason = plan.holdReason,
    entry = plan.holdEntry ?? 0,
    name = entryName(plan, entry),
    copy = (
      text: string,
      actions: HoldAction[],
      settingsLinked = false,
    ): HoldCopy => ({
      kind: reason,
      entry,
      text,
      settingsLinked,
      actions,
    });
  switch (reason) {
    case "review": {
      const versionId =
        (plan.steps ?? [])
          .filter((s) => entryOf(s) === entry)
          .findLast(finishedStep)?.resultVersionId || plan.headVersionId;
      return copy(`${name} is drafted. Review it, then continue.`, [
        ...(versionId
          ? [{ kind: "review" as const, versionId, subgraph: name }]
          : []),
        { kind: "continue" },
      ]);
    }
    case "failed":
      return copy(
        plan.holdDetail
          ? `${name} failed: ${plan.holdDetail}`
          : `${name} failed.`,
        [{ kind: "retry" }],
      );
    case "capped":
      return copy(`${name} stopped at its step limit.`, [{ kind: "continue" }]);
    case "exports_wanted":
      return copy(wantedText(name, plan.wanted), [
        { kind: "apply" },
        { kind: "skip" },
      ]);
    case "ceiling": {
      const ceiling = micros(plan.maxUsdMicros),
        spent = micros(plan.spentUsdMicros),
        // What the entries still to draft are expected to cost.
        drafted = new Set((plan.steps ?? []).filter(finishedStep).map(entryOf)),
        remaining = (plan.estimate?.entries ?? []).reduce(
          (sum, e, i) => sum + (drafted.has(i) ? 0 : micros(e.usdMicros)),
          0,
        ),
        from = Math.max(ceiling, spent),
        raise: HoldAction = {
          kind: "raise",
          minUsdMicros: spent + 1,
          suggestedUsdMicros:
            remaining > 0 ? from + remaining : Math.ceil(from * 1.5) || 1,
        };
      return copy(
        SHOWS_COST
          ? `Reached the ${formatUsd(ceiling)} ceiling. A run may pass it by up to one step.`
          : "It has used more AI than this plan was expected to. Continue to draft the rest.",
        // Once plans include AI the WFE says no amount to raise it from, and
        // raises the ceiling itself.
        [SHOWS_COST || ceiling ? raise : { kind: "continue" }],
      );
    }
    case "driver_gone":
      return copy(
        "The person running this plan can no longer manage it. Continue to take it over.",
        [{ kind: "continue" }],
      );
    case "refused": {
      // The backend's words as a sentence, but one that leads with a
      // subgraph's name ("sales reads…") keeps its name as written: a
      // capital would change it. Only the final period is added then.
      const detail = plan.holdDetail;
      if (!detail)
        return copy(`${name} can’t start.`, [{ kind: "retry" }], true);
      const named = (plan.plan?.entries ?? []).some(
        (e) =>
          !!e.name &&
          detail.startsWith(e.name) &&
          !/[A-Za-z0-9_]/.test(detail.charAt(e.name.length)),
      );
      return copy(
        !named
          ? sentence(detail)
          : /[.!?]$/.test(detail)
            ? detail
            : `${detail}.`,
        [{ kind: "retry" }],
        true,
      );
    }
    case "too_large":
      return copy(
        "This ontology is too large to draft one more subgraph in a step.",
        [],
      );
    case "paused":
      return copy("Paused.", [{ kind: "continue" }]);
    case "allowance":
      return copy(
        plan.holdDetail || "This workspace has used its AI for this period.",
        [],
      );
  }
}

/**
 * The `continue` a hold's action sends (RunOntologyPlanRequest), or null
 * for `review`, which only links. `raise` sends `raiseTo`, its suggestion
 * when left out.
 *
 * @example
 * continueOf({ kind: "apply" }); // { exports: "ONTOLOGY_PLAN_EXPORTS_APPLY" }
 * continueOf({ kind: "raise", minUsdMicros: 1, suggestedUsdMicros: 9 }, 12); // { maxUsdMicros: "12" }
 */
export function continueOf(
  action: HoldAction,
  raiseTo?: number,
): wfe.PlanContinue | null {
  switch (action.kind) {
    case "review":
      return null;
    case "apply":
      return { exports: "ONTOLOGY_PLAN_EXPORTS_APPLY" };
    case "skip":
      return { exports: "ONTOLOGY_PLAN_EXPORTS_SKIP" };
    case "raise":
      return {
        maxUsdMicros: String(Math.round(raiseTo ?? action.suggestedUsdMicros)),
      };
    case "continue":
    case "retry":
      return {};
  }
}

// ---------------------------------------------------------------- Estimate

// Seconds as a person says a wait: "under a minute", "12 minutes", "2 hours".
function waitWords(secs: number) {
  const minutes = Math.round(secs / 60);
  if (minutes < 1) return "under a minute";
  if (minutes < 90) return plural(minutes, "minute");
  return plural(Math.round(minutes / 60), "hour");
}

/**
 * What a plan is expected to cost (an install's) and take, in a line, and
 * what the rates came from (the backend's draftplan.StepRates): the workspace's own
 * subgraph drafts (`measured`); else its whole drafts (3 or more
 * `samples`), whose spend is scaled up as a subgraph draft spends more a
 * source; else the defaults. Null without an estimate.
 *
 * @example
 * estimateLine({ usdMicros: "3750000", secs: "675", entries: [{ units: 9 }, { units: 6 }], samples: 0, measured: false });
 * // "About 11 minutes for 2 subgraphs of 15 sources, at default rates until this workspace has 3 drafts to measure."
 */
export function estimateLine(
  estimate: wfe.PlanEstimate | null | undefined,
): string | null {
  if (!estimate) return null;
  const entries = estimate.entries ?? [],
    units = entries.reduce((sum, e) => sum + micros(e.units), 0),
    samples = micros(estimate.samples),
    wait = waitWords(micros(estimate.secs));
  const basis = estimate.measured
    ? `at this workspace’s rates from its last ${plural(samples, "subgraph draft")}.`
    : samples >= 3
      ? `at this workspace’s rates from its last ${plural(samples, "draft")}${SHOWS_COST ? ", with spend scaled up for drafting one subgraph at a time until 3 subgraph drafts measure it" : ""}.`
      : "at default rates until this workspace has 3 drafts to measure.";
  return (
    (SHOWS_COST
      ? `About ${formatUsd(micros(estimate.usdMicros))} and ${wait}`
      : wait.startsWith("under")
        ? `Takes ${wait}`
        : `About ${wait}`) +
    ` for ${plural(entries.length, "subgraph")} of ${plural(units, "source")}, ` +
    basis
  );
}

// ---------------------------------------------------------------- Subgraphs

/**
 * A version's subgraph's status: `verified` (a person verified this
 * digest, in this version or another), `changed` (its name's newest
 * verification was of another digest), `drafted` (never verified), or
 * `unverifiable` (no digest: a version from before digests, or a grantee's
 * view). Verified and changed say who and when.
 */
export type SubgraphStatus =
  | { state: "drafted" | "unverifiable" }
  | { state: "verified" | "changed"; byName: string; at: string | null };

/** What each status says. */
export const SUBGRAPH_STATUS_WORDS: Record<SubgraphStatus["state"], string> = {
  drafted: "Drafted",
  verified: "Verified",
  changed: "Changed since verified",
  unverifiable: "Not verifiable",
};

/**
 * @example
 * subgraphStatus({ name: "core" }).state; // "unverifiable"
 * subgraphStatus({ name: "core", digest: "sha256:ab" }).state; // "drafted"
 */
export function subgraphStatus(s: wfe.OntologyVersionSubgraph): SubgraphStatus {
  if (!s.digest) return { state: "unverifiable" };
  const review = s.review,
    state =
      review?.state === "ONTOLOGY_SUBGRAPH_REVIEW_STATE_VERIFIED"
        ? "verified"
        : review?.state === "ONTOLOGY_SUBGRAPH_REVIEW_STATE_CHANGED"
          ? "changed"
          : null;
  return state
    ? { state, byName: review?.byName ?? "", at: review?.at || null }
    : { state: "drafted" };
}

/** A subgraph a version declares that nobody verified at its digest. */
export type UnverifiedSubgraph = {
  name: string;
  status: Exclude<SubgraphStatus, { state: "verified" }>;
};

/**
 * What Make current warns about: each subgraph of a version that isn't
 * verified at its digest (drafted, changed since verified, or without a
 * digest to verify), in the version's order. None for a whole version.
 *
 * @example
 * unverifiedSubgraphs([{ name: "core", digest: "sha256:ab" }]);
 * // [{ name: "core", status: { state: "drafted" } }]
 */
export function unverifiedSubgraphs(
  list: readonly wfe.OntologyVersionSubgraph[] | null | undefined,
): UnverifiedSubgraph[] {
  return (list ?? []).flatMap((s) => {
    const status = subgraphStatus(s);
    return status.state === "verified" ? [] : [{ name: s.name, status }];
  });
}

/**
 * A subgraph's hue: `--hf-type-1` to `--hf-type-8` by its place in name
 * order among `names` (the plan's and its base's subgraphs, repeats
 * counted once), grey (`--hf-muted`) from the ninth on and for a name not
 * among them. Plan cards, lanes, the Subgraphs tab and the panel use it;
 * the Explorer keeps its per-type colours.
 *
 * @example
 * subgraphHue(["sales", "core", "sales"], "sales"); // "var(--hf-type-2)"
 */
export function subgraphHue(names: readonly string[], name: string): string {
  const i = [...new Set(names)].sort().indexOf(name);
  return i >= 0 && i < TYPE_HUES
    ? `var(--hf-type-${i + 1})`
    : "var(--hf-muted)";
}

// ---------------------------------------------------------------- Checks

/** One subgraph of the version a plan is made over. */
export type BaseSubgraph = {
  name: string;
  description: string;
  uses: readonly string[];
  sources: readonly wfe.PlanSourceRef[];
};

/**
 * The version a plan is made over: its subgraphs, or null for an ontology
 * with no version. An empty list is a version that isn't split, which no
 * plan may be made over.
 */
export type PlanBase = readonly BaseSubgraph[] | null;

/**
 * A version's subgraphs as a plan's base: each its declaration in
 * ontology.toml (`layout`, subgraphs.layoutOf) with the sources the WFE
 * resolved for it (OntologyVersion.subgraphs, a version read alone). A
 * whole version is an empty base.
 */
export function planBaseOf(
  layout: subgraphs.Layout,
  versionSubgraphs: readonly wfe.OntologyVersionSubgraph[] | null | undefined,
): BaseSubgraph[] {
  if (layout.kind === "whole") return [];
  return layout.subgraphs.map((s) => ({
    name: s.name,
    description: s.description,
    uses: s.uses,
    sources: versionSubgraphs?.find((v) => v.name === s.name)?.sources ?? [],
  }));
}

/**
 * What a plan is checked against: the most own sources one entry drafts in
 * a step, and the tables and table files a run reads together
 * (OntologyPlan.unitCap, maxTables). Unknown (before a plan is stored) or
 * 0 checks nothing.
 */
export type PlanCaps = { unitCap?: number; maxTables?: number };

/** Which part of a plan a problem is about, for the form to show it beside. */
export type PlanField = "plan" | "name" | "description" | "uses" | "sources";

/**
 * One reason the WFE would refuse a plan, in its words: `entry` is the
 * entry it is about (null for the plan).
 */
export type PlanProblem = {
  entry: number | null;
  field: PlanField;
  message: string;
};

/** The most bytes of an entry's description (as the engine's Start.scope). */
const MAX_DESCRIPTION_BYTES = subgraphs.MAX_DESCRIPTION_BYTES;
/** The most characters of a plan's goal, as GenerateOntology's. */
const MAX_GOAL_CHARS = 2000;
const STRUCTURED: wfe.FoundryEventSourceMode =
  "FOUNDRY_EVENT_SOURCE_MODE_STRUCTURED";

/**
 * A source's identity, the same for two references to one source: a
 * table by its connector and name, a file or a set by its id, an API
 * source by its connector and mode. Null for a reference that holds none,
 * or more than one, of them.
 *
 * @example
 * sourceKey({ table: { connectorId: "c1", table: "orders" } }); // "table:c1\u0000orders"
 * sourceKey({} as wfe.PlanSourceRef); // null
 */
export function sourceKey(ref: wfe.PlanSourceRef): string | null {
  const r: unknown = ref;
  if (!isRecord(r)) return null;
  const held = ["table", "file", "set", "eventSource"].filter(
    (k) => r[k] !== undefined && r[k] !== null,
  );
  if (held.length !== 1) return null;
  const { table, file, set, eventSource } = r;
  if (isRecord(table))
    return typeof table.connectorId === "string" &&
      typeof table.table === "string"
      ? `table:${table.connectorId}\u0000${table.table}`
      : null;
  if (typeof file === "string") return `file:${file}`;
  if (typeof set === "string") return `set:${set}`;
  if (isRecord(eventSource))
    return typeof eventSource.connectorId === "string" &&
      typeof eventSource.mode === "string"
      ? `event:${eventSource.connectorId}\u0000${eventSource.mode}`
      : null;
  return null;
}

// Whether a source counts toward the tables a run reads: a table, a table
// file, or an API source read as its table.
const tableLike = (ref: wfe.PlanSourceRef) =>
  !!ref.table || !!ref.file || ref.eventSource?.mode === STRUCTURED;

/**
 * The base's subgraphs using `name`, directly or through others, each after
 * every one of them it uses, ties in name order; a loop among them (the
 * engine condenses those) leaves its members last, in name order.
 */
function dependents(base: PlanBase, name: string): BaseSubgraph[] {
  if (!base) return [];
  const reaches = new Set([name]);
  for (let grew = true; grew; ) {
    grew = false;
    for (const s of base)
      if (!reaches.has(s.name) && s.uses.some((u) => reaches.has(u))) {
        reaches.add(s.name);
        grew = true;
      }
  }
  const placed = new Set([name]),
    pending = [...base]
      .filter((s) => reaches.has(s.name) && s.name !== name)
      // A base's names are unique: byte order, as the backend's.
      .sort((a, b) => (a.name < b.name ? -1 : 1)),
    out: BaseSubgraph[] = [];
  while (pending.length) {
    const i = Math.max(
      0,
      pending.findIndex(
        (s) => !s.uses.some((u) => reaches.has(u) && !placed.has(u)),
      ),
    );
    const [next] = pending.splice(i, 1);
    placed.add(next!.name);
    out.push(next!);
  }
  return out;
}

/**
 * A plan as the WFE stores it (the backend's Expand, which runs before its
 * checks): each entry's description trimmed, as the engine keeps a scope's,
 * and with `includeDependents`, after its entries, a redraft of every base
 * subgraph that uses one it redrafts, directly or through others, and that
 * it doesn't already hold, each as the base has it, in an order where each
 * follows what it uses.
 *
 * @example
 * // base: core; sales uses core; support uses sales.
 * expandPlan({ includeDependents: true, entries: [core] }, base).entries.map((e) => e.name);
 * // ["core", "sales", "support"]
 */
export function expandPlan(plan: wfe.DraftPlan, base: PlanBase): wfe.DraftPlan {
  const entries = plan.entries.map((e) => ({
    ...e,
    description: e.description.trim(),
  }));
  if (!plan.includeDependents) return { ...plan, entries };
  for (const e of plan.entries) {
    if (e.mode !== "redraft") continue;
    for (const d of dependents(base, e.name))
      if (!entries.some((x) => x.name === d.name))
        entries.push({
          name: d.name,
          description: d.description,
          uses: [...d.uses],
          sources: [...d.sources],
          mode: "redraft",
        });
  }
  return { ...plan, entries };
}

const utf8Bytes = (s: string) => new TextEncoder().encode(s).length;
const sameSet = (a: readonly string[], b: readonly string[]) => {
  const x = new Set(a),
    y = new Set(b);
  return x.size === y.size && [...x].every((v) => y.has(v));
};

/**
 * Every reason the WFE would refuse `plan` over `base` (CreateOntologyPlan,
 * UpdateOntologyPlan: backend/ontology/draftplan Validate), in its words, in its
 * order: the plan's own first, then each entry's, then the tables a run
 * reads, then dependents. The backend answers only the first; a form shows
 * each beside what it is about. Expand a plan first (expandPlan), as the
 * backend does. A plan's `leftOut` is the proposal's account and is not
 * checked.
 *
 * @example
 * // support (uses billing), then billing, over no version.
 * validatePlanDraft({ entries: [support, billing] }, null, {}).map((p) => p.message);
 * // ["support uses billing, which comes later in the plan: move billing first"]
 */
export function validatePlanDraft(
  plan: wfe.DraftPlan,
  base: PlanBase,
  caps: PlanCaps,
): PlanProblem[] {
  const problems: PlanProblem[] = [],
    planProblem = (message: string) =>
      problems.push({ entry: null, field: "plan", message });
  const entries = plan.entries;
  if (!entries.length) planProblem("a plan drafts at least one subgraph");
  if (entries.length > subgraphs.MAX_SUBGRAPHS)
    planProblem(`a plan drafts at most ${subgraphs.MAX_SUBGRAPHS} subgraphs`);
  if ([...(plan.goal ?? "")].length > MAX_GOAL_CHARS)
    planProblem(`the goal is at most ${MAX_GOAL_CHARS} characters`);
  if (base && !base.length)
    planProblem(
      "this ontology isn't split into subgraphs yet: split it on the version's Subgraphs tab first",
    );
  const declared =
    (base?.length ?? 0) + entries.filter((e) => e.mode === "draft").length;
  if (declared > subgraphs.MAX_SUBGRAPHS)
    planProblem(
      `this plan would make ${declared} subgraphs, and an ontology has at most ${subgraphs.MAX_SUBGRAPHS}`,
    );

  const at = new Map<string, number>();
  entries.forEach((e, i) => {
    const add = (field: PlanField, message: string) =>
      problems.push({ entry: i, field, message });
    if (!subgraphs.subgraphName(e.name))
      add(
        "name",
        `${JSON.stringify(e.name)} isn't a subgraph name: a lower-case letter, then lower-case letters, digits or _, at most 64 bytes, ` +
          "and not all, auto, bridges, default, foundry, none or foundry_…",
      );
    if (at.has(e.name)) add("name", `${e.name} is in the plan twice`);
    // Stored trimmed, as the engine keeps a scope's; it refuses a blank one.
    const description = e.description.trim(),
      bytes = utf8Bytes(description);
    if (!description)
      add("description", `${e.name} has no description: say what it holds`);
    else if (bytes > MAX_DESCRIPTION_BYTES)
      add(
        "description",
        `${e.name}'s description is ${bytes} bytes; a subgraph's is at most ${MAX_DESCRIPTION_BYTES}`,
      );
    const own = base?.find((s) => s.name === e.name),
      uses = e.uses ?? [];
    if (e.mode !== "draft" && e.mode !== "redraft")
      add(
        "name",
        `${e.name} is drafted or redrafted, not ${JSON.stringify(e.mode)}`,
      );
    else if (e.mode === "draft" && own)
      add(
        "name",
        `${e.name} is already a subgraph of this version: redraft it instead`,
      );
    else if (e.mode === "redraft" && !own)
      add(
        "name",
        `${e.name} isn't a subgraph of this version: add it as a new subgraph`,
      );
    else if (own && description !== own.description.trim())
      add(
        "description",
        `${e.name}'s description differs from the version's: a redraft keeps its subgraph's description and uses`,
      );
    else if (own && !sameSet(uses, own.uses))
      add(
        "uses",
        `${e.name}'s uses differ from the version's: a redraft keeps its subgraph's description and uses`,
      );
    uses.forEach((u, j) => {
      if (uses.slice(0, j).includes(u))
        return add("uses", `${e.name} uses ${u} twice`);
      if (u === e.name) return add("uses", `${e.name} can't use itself`);
      if (at.has(u)) return;
      if (entries.slice(i + 1).some((l) => l.name === u))
        return add(
          "uses",
          `${e.name} uses ${u}, which comes later in the plan: move ${u} first`,
        );
      if (!base?.some((s) => s.name === u))
        add(
          "uses",
          `${e.name} uses ${u}, which neither the plan nor the version has`,
        );
    });
    if (!e.sources.length)
      add(
        "sources",
        `${e.name} has no sources: give it at least one table, file, document set or API source`,
      );
    const seen = new Set<string>();
    for (const s of e.sources) {
      const key = sourceKey(s);
      if (key === null) add("sources", `${e.name} has a source that is none`);
      else if (seen.has(key)) add("sources", `${e.name} has a source twice`);
      else seen.add(key);
    }
    if (caps.unitCap && e.sources.length > caps.unitCap) {
      const noun = e.sources.every((s) => s.table) ? "tables" : "sources";
      add(
        "sources",
        `${e.name} has ${e.sources.length} ${noun}; one subgraph drafts at most ${caps.unitCap} in a step: split it`,
      );
    }
    if (!at.has(e.name)) at.set(e.name, i);
  });

  if (caps.maxTables && caps.maxTables > 0) {
    const tables = new Set(
      [
        ...entries.flatMap((e) => e.sources),
        ...(base ?? []).flatMap((s) => s.sources),
      ]
        .filter(tableLike)
        .map(sourceKey)
        .filter((k) => k !== null),
    );
    if (tables.size > caps.maxTables)
      planProblem(
        `this plan reads ${tables.size} tables and files, and one ontology is drafted from at most ${caps.maxTables}: leave some out`,
      );
  }
  if (plan.includeDependents)
    for (const e of entries) {
      if (e.mode !== "redraft") continue;
      for (const d of dependents(base, e.name))
        if (!at.has(d.name))
          planProblem(
            `${d.name} uses ${e.name}: redraft it too, or don't redraft the subgraphs that use it`,
          );
    }
  return problems;
}

// ---------------------------------------------------------------- Refusals

const PLAN_REASONS: readonly wfe.OntologyPlanReason[] = [
  "FOUNDRY_SUBGRAPH_SPLIT_OFF",
  "FOUNDRY_SUBGRAPH_PLAN_LIVE",
  "FOUNDRY_SUBGRAPH_BASE_UNSPLIT",
  "FOUNDRY_SUBGRAPH_BASE_SPLIT",
  "FOUNDRY_SUBGRAPH_PLAN_STALE",
];

/**
 * The plan reason (google.rpc.ErrorInfo) a WFE refusal carries, or null:
 * pages decide by it, never by the words.
 *
 * @example
 * planReason(new ApiError("…", 400, 9, [{ reason: "FOUNDRY_SUBGRAPH_PLAN_LIVE" }])); // "FOUNDRY_SUBGRAPH_PLAN_LIVE"
 * planReason(new Error("offline")); // null
 */
export function planReason(error: unknown): wfe.OntologyPlanReason | null {
  if (!(error instanceof ApiError)) return null;
  for (const d of error.details ?? [])
    if (
      isRecord(d) &&
      PLAN_REASONS.includes(d.reason as wfe.OntologyPlanReason)
    )
      return d.reason as wfe.OntologyPlanReason;
  return null;
}

// ---------------------------------------------------------------- Proposals

const strings = (v: unknown): string[] | null =>
  Array.isArray(v) && v.every((s) => typeof s === "string") ? v : null;
const stringRecord = (v: unknown): Record<string, string> | null =>
  isRecord(v) && Object.values(v).every((s) => typeof s === "string")
    ? (v as Record<string, string>)
    : null;
const count = (v: unknown): number | null =>
  typeof v === "number" && Number.isInteger(v) && v >= 0 ? v : null;

// One finding, or null for a shape (or kind) this site doesn't read.
function finding(f: unknown): wfe.AgentPlanFinding | null {
  if (!isRecord(f)) return null;
  const subgraphsOf = strings(f.subgraphs),
    into = typeof f.into === "string" ? f.into : null,
    sources = strings(f.sources),
    items = strings(f.items),
    n = count(f.count);
  switch (f.kind) {
    case "merged_cycle":
      return subgraphsOf && into
        ? { kind: "merged_cycle", subgraphs: subgraphsOf, into }
        : null;
    case "merged_crossing":
      return subgraphsOf && into
        ? {
            kind: "merged_crossing",
            subgraphs: subgraphsOf,
            into,
            item: typeof f.item === "string" ? f.item : null,
          }
        : null;
    case "core_formed":
      return subgraphsOf
        ? { kind: "core_formed", subgraphs: subgraphsOf }
        : null;
    case "over_cap_split": {
      const parts = strings(f.into),
        units = count(f.units);
      return typeof f.subgraph === "string" && parts && units !== null
        ? { kind: "over_cap_split", subgraph: f.subgraph, into: parts, units }
        : null;
    }
    case "too_many_subgraphs":
      return typeof f.subgraph === "string" && into
        ? { kind: "too_many_subgraphs", subgraph: f.subgraph, into }
        : null;
    case "unplaced_source":
      return sources ? { kind: "unplaced_source", sources } : null;
    case "homeless_item":
      return items && into ? { kind: "homeless_item", items, into } : null;
    case "unknown_source":
      return n !== null ? { kind: "unknown_source", count: n } : null;
    case "unknown_type":
      return n !== null ? { kind: "unknown_type", count: n } : null;
    default:
      return null;
  }
}

function draftOf(d: unknown): wfe.AgentDraftPlan | null {
  if (!isRecord(d) || (d.suggest !== "plan" && d.suggest !== "one_draft"))
    return null;
  if (typeof d.reason !== "string" || !Array.isArray(d.subgraphs)) return null;
  const entries = d.subgraphs.map((e): wfe.AgentPlanEntry | null => {
    if (!isRecord(e)) return null;
    const uses = strings(e.uses),
      sources = strings(e.sources);
    return typeof e.name === "string" &&
      typeof e.description === "string" &&
      uses &&
      sources
      ? { name: e.name, description: e.description, uses, sources }
      : null;
  });
  if (!entries.length || entries.some((e) => !e)) return null;
  const leftOut = (Array.isArray(d.left_out) ? d.left_out : []).flatMap((l) =>
    isRecord(l) && typeof l.source === "string"
      ? [
          {
            source: l.source,
            reason: typeof l.reason === "string" ? l.reason : "",
          },
        ]
      : [],
  );
  return {
    suggest: d.suggest,
    reason: d.reason,
    subgraphs: entries as wfe.AgentPlanEntry[],
    left_out: leftOut,
  };
}

function partitionOf(p: unknown): wfe.OntologyPartition | null {
  if (!isRecord(p) || !isRecord(p.subgraphs) || !isRecord(p.homes)) return null;
  const declared: wfe.OntologyPartition["subgraphs"] = {};
  for (const [name, s] of Object.entries(p.subgraphs)) {
    if (!isRecord(s) || typeof s.description !== "string") return null;
    const uses = s.uses === undefined ? [] : strings(s.uses),
      exports = s.exports === undefined ? [] : strings(s.exports);
    if (!uses || !exports) return null;
    declared[name] = { description: s.description, uses, exports };
  }
  const types = stringRecord(p.homes.types);
  if (!types) return null;
  const homes: wfe.OntologyPartition["homes"] = { types };
  for (const k of ["relations", "rules", "constraints"] as const) {
    if (p.homes[k] === undefined) continue;
    const r = stringRecord(p.homes[k]);
    if (!r) return null;
    homes[k] = r;
  }
  return { subgraphs: declared, homes };
}

// Every ModelFailure, so a failure the contract doesn't name reads as none.
const MODEL_FAILURES: Record<wfe.AgentModelFailure, true> = {
  refused: true,
  unavailable: true,
  auth: true,
  permission: true,
  not_found: true,
  rate_limited: true,
  quota: true,
  context_too_long: true,
  unsupported: true,
  truncated: true,
  malformed: true,
  timeout: true,
  model_changed: true,
  private_host: true,
};

const usageOf = (u: unknown): wfe.AskUsage => {
  const n = (v: unknown) => (typeof v === "number" && v >= 0 ? v : 0);
  const r = isRecord(u) ? u : {};
  return {
    input: n(r.input),
    cache_read: n(r.cache_read),
    cache_write: n(r.cache_write),
    output: n(r.output),
    usd: n(r.usd),
  };
};

/**
 * A planning generation's `proposal` (the engine's plan_result JSON), read
 * without trust: a done result with its draft plan or its partition and
 * the findings this site reads (others are dropped), a failure with its
 * words, or null for anything else (missing, not JSON, a done result with
 * neither or both, a draft with a malformed entry). A missing usage reads
 * as nothing spent.
 *
 * @example
 * parseProposal('{"status":"failed","error":"no sources","usage":{}}');
 * // { status: "failed", error: "no sources", failure: null, usage: {…0} }
 * parseProposal("not json"); // null
 */
export function parseProposal(
  raw: string | null | undefined,
): wfe.AgentPlanResult | null {
  if (!raw) return null;
  let r: unknown;
  try {
    r = JSON.parse(raw);
  } catch {
    return null;
  }
  if (!isRecord(r)) return null;
  const usage = usageOf(r.usage);
  if (r.status === "failed")
    return typeof r.error === "string"
      ? {
          status: "failed",
          error: r.error,
          failure:
            typeof r.failure === "string" &&
            Object.hasOwn(MODEL_FAILURES, r.failure)
              ? (r.failure as wfe.AgentModelFailure)
              : null,
          usage,
        }
      : null;
  if (r.status !== "done") return null;
  const findings = (Array.isArray(r.findings) ? r.findings : []).flatMap(
    (f) => finding(f) ?? [],
  );
  if (r.draft !== undefined && r.partition !== undefined) return null;
  if (r.draft !== undefined) {
    const draft = draftOf(r.draft);
    return draft ? { status: "done", findings, draft, usage } : null;
  }
  const partition = partitionOf(r.partition);
  return partition ? { status: "done", findings, partition, usage } : null;
}
