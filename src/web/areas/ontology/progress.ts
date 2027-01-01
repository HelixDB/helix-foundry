import { SHOWS_COST } from "../../../shared/deployment";
import type {
  GraphJob,
  JobPhase,
  OntologyGeneration,
  OntologyGenerationPhase,
  OntologyGenerationProgress,
  OntologyGenerationStop,
} from "../../../shared/wfe";
import { generationKind, phaseLabel, revisionKind } from "./model";

// How far a generation or a load has got, as a bar and the time left: one
// view (`JobProgress`) that the live callouts, the generation's and the
// load's pages and the job dock (./job-dock.tsx) all draw.
//
// What each job tells:
// - a load's job says its phase, the chunks it has loaded (no total) and the
//   documents it has read of those it knows of (a total that grows set by
//   set), and nothing of when a phase began. Its bar moves by phase, each a
//   share of the whole (`PHASE_SHARE`), and through the documents phase by
//   the documents read; while it loads tables, which have no total, it has
//   no fraction and the bar creeps through that phase's share (`span`), as
//   it does through any phase nothing measures. Its time left is the
//   documents left at the rate they were read since this browser first saw
//   them being read
//   (`DocumentSample`), so it shows once two reads of the job are apart by a
//   document.
// - a generation says queued, running and when it started. Its bar is
//   its time running against how long this ontology's drafts have taken
//   (`expectedDuration`: the median of its last succeeded ones of the same
//   kind), else the usual time, and holds short of the end until it ends.
//   Past that, it says it's taking longer than usual. An AI draft also says
//   what its agent is doing (`progress`, written every few seconds): its
//   step is the agent's phase, and its page lists the agent's steps, spend,
//   time and tables read against their caps (`agentStats`), the stage it is
//   at (`draftStage`) and why it stopped early (`stoppedText`).

/** What a bar shows of a job. */
export type JobProgress = {
  /** The share done, 0 to 1; null while nothing measures it. */
  fraction: number | null;
  /**
   * The stretch of the bar its phase holds, while it runs: the bar creeps
   * through it between reads (`ProgressLine`); null while nothing moves it.
   */
  span: readonly [number, number] | null;
  /** The time left, in ms; null while nothing estimates it. */
  remainingMs: number | null;
  /** Running past the time it usually takes. */
  overdue: boolean;
  /** The time since it started running, in ms (0 while queued). */
  elapsedMs: number;
  /** What it is doing, in a few words. */
  step: string;
};

/** The bar never reaches the end before the job does. */
const MAX_LIVE_FRACTION = 0.95;

/**
 * A load job's phases' shares of its bar. A load writes its tables, then
 * reads its documents with a model (most of the time), as an apply and a
 * subgraph reload do in place; an extract or a resend only reads documents.
 */
export const PHASE_SHARE: Record<
  "load" | "documents",
  Partial<Record<JobPhase, number>>
> = {
  load: { provisioning: 0.05, ingest: 0.3, documents: 0.55, finishing: 0.1 },
  documents: { provisioning: 0.05, documents: 0.85, finishing: 0.1 },
};
const ORDER: JobPhase[] = ["provisioning", "ingest", "documents", "finishing"];

/** The first time this browser saw a job reading documents, and how many were read. */
export type DocumentSample = { at: number; done: number };

const msSince = (iso: string | null | undefined, now: number) =>
  iso ? Math.max(0, now - Date.parse(iso)) : 0;

/**
 * A load job's bar: its phase's place, the documents read through the
 * documents phase, and the time left at the rate documents were read since
 * `first`.
 *
 * @example
 * // Half the documents read, 10 of them a minute since first seen.
 * loadProgress(
 *   { id: "j", kind: "load", status: "running", phase: "documents",
 *     progress: { documentsDone: 20, documentsTotal: 40 } },
 *   { at: 0, done: 10 },
 *   60_000,
 * ) // fraction 0.625, remainingMs 120000
 */
export function loadProgress(
  job: GraphJob,
  first: DocumentSample | undefined,
  now: number,
): JobProgress {
  const elapsedMs = msSince(job.startedAt, now),
    step = phaseLabel(job);
  if (job.status === "succeeded")
    return {
      fraction: 1,
      span: null,
      remainingMs: 0,
      overdue: false,
      elapsedMs: msSince(
        job.startedAt,
        Date.parse(job.finishedAt || "") || now,
      ),
      step: "Done",
    };
  if (job.status !== "running")
    return {
      fraction: job.status === "queued" ? 0 : null,
      span: null,
      remainingMs: null,
      overdue: false,
      elapsedMs,
      step: job.status === "queued" ? "Waiting to start" : step,
    };
  const shares =
      PHASE_SHARE[
        !job.kind ||
        job.kind === "load" ||
        job.kind === "apply" ||
        job.kind === "reload"
          ? "load"
          : "documents"
      ],
    phase = job.phase || "provisioning",
    before = ORDER.slice(0, ORDER.indexOf(phase)).reduce(
      (n, p) => n + (shares[p] || 0),
      0,
    ),
    p = job.progress || {},
    done = p.documentsDone || 0,
    total = p.documentsTotal || 0,
    reading = phase === "documents" && total > 0,
    within = reading ? Math.min(1, done / total) : 0;
  // The tables' stretch has no total to measure: it shimmers.
  const fraction =
    phase === "ingest"
      ? null
      : Math.min(MAX_LIVE_FRACTION, before + (shares[phase] || 0) * within);
  // Documents a minute since first seen: the rest at that rate.
  const rate =
      reading && first && done > first.done && now > first.at
        ? (done - first.done) / (now - first.at)
        : 0,
    remainingMs = rate ? Math.round(Math.max(0, total - done) / rate) : null;
  return {
    fraction,
    // Documents read measure their stretch: it shows them as they are.
    span: reading
      ? null
      : [before, Math.min(MAX_LIVE_FRACTION, before + (shares[phase] || 0))],
    remainingMs,
    overdue: false,
    elapsedMs,
    step: reading ? `Reading ${done} of ${total} documents` : step,
  };
}

/** A first draft's usual time, hosted and on a model on this machine. */
export const USUAL_DRAFT_MS = { hosted: 15 * 60_000, local: 20 * 60_000 };
/**
 * An edit's preview or save's usual time, and a plan's or a split's
 * proposal's: one planning call over the sources or the version.
 */
export const USUAL_REVISION_MS = 2 * 60_000;
/** How many of an ontology's latest drafts its median takes. */
const HISTORY = 5;

/**
 * How long a generation like `g` takes: the median of the latest succeeded
 * generations of its kind (generationKind: a draft, an edit's preview or its
 * save, a plan's or a split's proposal, a plan's step) in `history`, else
 * the usual time: a draft's for a draft or a step, a revision's for the
 * rest.
 *
 * @example
 * expectedDuration(draft, [], false) // USUAL_DRAFT_MS.hosted
 */
export function expectedDuration(
  g: OntologyGeneration,
  history: readonly OntologyGeneration[],
  local: boolean,
): number {
  const kind = generationKind(g),
    took = history
      .filter(
        (h) =>
          h.id !== g.id &&
          h.status === "ONTOLOGY_GENERATION_STATUS_SUCCEEDED" &&
          h.startedAt &&
          h.finishedAt &&
          generationKind(h) === kind,
      )
      .sort((a, b) => Date.parse(b.finishedAt!) - Date.parse(a.finishedAt!))
      .slice(0, HISTORY)
      .map((h) => Date.parse(h.finishedAt!) - Date.parse(h.startedAt!))
      .filter((ms) => ms > 0)
      .sort((a, b) => a - b);
  if (!took.length)
    return kind === "draft" || kind === "step"
      ? local
        ? USUAL_DRAFT_MS.local
        : USUAL_DRAFT_MS.hosted
      : USUAL_REVISION_MS;
  const mid = took.length >> 1;
  return took.length % 2 ? took[mid]! : (took[mid - 1]! + took[mid]!) / 2;
}

/**
 * A generation's bar: its time running against `expectedMs`.
 *
 * @example
 * // Five minutes into a draft that takes fifteen.
 * generationProgress(running, 15 * 60_000, start + 5 * 60_000)
 * // fraction 1/3, remainingMs 600000
 */
export function generationProgress(
  g: OntologyGeneration,
  expectedMs: number,
  now: number,
): JobProgress {
  const elapsedMs = msSince(g.startedAt, now);
  switch (g.status) {
    case "ONTOLOGY_GENERATION_STATUS_SUCCEEDED":
      return {
        fraction: 1,
        span: null,
        remainingMs: 0,
        overdue: false,
        elapsedMs: msSince(g.startedAt, Date.parse(g.finishedAt || "") || now),
        step: "Done",
      };
    case "ONTOLOGY_GENERATION_STATUS_RUNNING": {
      const overdue = elapsedMs > expectedMs,
        phase = phaseOf(g.progress);
      return {
        fraction: Math.min(MAX_LIVE_FRACTION, elapsedMs / expectedMs),
        span: null,
        remainingMs: overdue ? null : expectedMs - elapsedMs,
        overdue,
        elapsedMs,
        step: g.propose
          ? g.propose.kind === "split"
            ? "Proposing a split into subgraphs"
            : "Proposing subgraphs to draft in turn"
          : g.planStep?.mode === "exports"
            ? `Adding exports to ${g.planStep.subgraph || "the subgraph"}`
            : g.revision
              ? revisionKind(g) === "split"
                ? g.revision.dryRun
                  ? "Checking the split"
                  : "Creating the split version"
                : g.revision.dryRun
                  ? "Checking the edits"
                  : "Creating the edited version"
              : phase
                ? `${PHASE_TEXT[phase]}${g.progress?.wrappingUp ? " · wrapping up" : ""}`
                : "Drafting types, links and mappings",
      };
    }
    case "ONTOLOGY_GENERATION_STATUS_QUEUED": {
      // A turn that stopped short waits to go on from its draft.
      const stop = stoppedOf(g.progress);
      return {
        fraction: 0,
        span: null,
        remainingMs: null,
        overdue: false,
        elapsedMs: 0,
        // An attempt Helix's own restart stopped before its turn began isn't
        // counted: its error alone says it ran (`isRetrying` in queries.ts).
        step: stop
          ? `Continuing: ${STOP_TEXT[stop].toLowerCase()}`
          : (g.attempts || 0) > 0 || g.error
            ? "Waiting to retry"
            : "Waiting to start",
      };
    }
    default:
      return {
        fraction: null,
        span: null,
        remainingMs: null,
        overdue: false,
        elapsedMs,
        step: "Stopped",
      };
  }
}

/**
 * A time left in words, rounded up to the minute past a minute.
 *
 * @example
 * timeLeft(30_000) // "Less than a minute left"
 * timeLeft(61_000) // "About 2 min left"
 * timeLeft(75 * 60_000) // "About 1 h 15 min left"
 */
export function timeLeft(ms: number): string {
  if (ms < 60_000) return "Less than a minute left";
  const min = Math.ceil(ms / 60_000);
  if (min < 60) return `About ${min} min left`;
  const h = Math.floor(min / 60),
    rest = min % 60;
  return `About ${h} h${rest ? ` ${rest} min` : ""} left`;
}

/**
 * A time so far in words, to the minute: the bar's line sits in a live
 * region, which reads each change aloud.
 *
 * @example
 * timeSoFar(42_000) // "Under a minute so far"
 * timeSoFar(185_000) // "3 min so far"
 */
export function timeSoFar(ms: number): string {
  return ms < 60_000
    ? "Under a minute so far"
    : `${Math.floor(ms / 60_000)} min so far`;
}

/**
 * The line under a bar: once done, the time it took; else the time left,
 * else that it's late, else the time so far.
 *
 * @example
 * progressLine({ fraction: 1, elapsedMs: 185_000, ... }) // "Took 3 min"
 */
export function progressLine(p: JobProgress): string {
  if (p.fraction === 1)
    return !p.elapsedMs
      ? ""
      : p.elapsedMs < 60_000
        ? "Took under a minute"
        : `Took ${Math.floor(p.elapsedMs / 60_000)} min`;
  if (p.remainingMs !== null) return timeLeft(p.remainingMs);
  if (p.overdue) return `Taking longer than usual · ${timeSoFar(p.elapsedMs)}`;
  return p.elapsedMs ? timeSoFar(p.elapsedMs) : "";
}

type Phase = Exclude<
  OntologyGenerationPhase,
  "ONTOLOGY_GENERATION_PHASE_UNSPECIFIED"
>;
type Stop = Exclude<
  OntologyGenerationStop,
  "ONTOLOGY_GENERATION_STOP_UNSPECIFIED"
>;

/** What the agent is doing, by the phase of its last tool. */
export const PHASE_TEXT: Record<Phase, string> = {
  ONTOLOGY_GENERATION_PHASE_PREPARING: "Preparing the sources",
  ONTOLOGY_GENERATION_PHASE_WAITING: "Waiting for the model",
  ONTOLOGY_GENERATION_PHASE_READING: "Reading tables and documents",
  ONTOLOGY_GENERATION_PHASE_CHECKING_KEYS: "Checking keys and joins",
  ONTOLOGY_GENERATION_PHASE_WRITING: "Writing types, links and mappings",
  ONTOLOGY_GENERATION_PHASE_DRY_RUN: "Trying the mappings on the data",
  ONTOLOGY_GENERATION_PHASE_PREVIEWING: "Trying extraction on documents",
  ONTOLOGY_GENERATION_PHASE_EVALUATING: "Evaluating rules on the data",
  ONTOLOGY_GENERATION_PHASE_CHECKING: "Checking the draft",
  ONTOLOGY_GENERATION_PHASE_FINISHING: "Finishing the draft",
};

/** Why a draft stopped early, as a sentence's subject and verb. */
export const STOP_TEXT: Record<Stop, string> = {
  ONTOLOGY_GENERATION_STOP_WALL: "It ran out of time",
  ONTOLOGY_GENERATION_STOP_STEPS: "It used all its steps",
  ONTOLOGY_GENERATION_STOP_USD: "It spent its budget",
  ONTOLOGY_GENERATION_STOP_CONTEXT:
    "Its conversation grew too long for the model",
  ONTOLOGY_GENERATION_STOP_PENDING:
    "It was still checking evidence for its rules",
  ONTOLOGY_GENERATION_STOP_MODEL: "The model kept failing",
  ONTOLOGY_GENERATION_STOP_UNFINISHED:
    "It stopped before accounting for every source",
};

// The WFE's names are trusted only once they are ones this build knows.
const phaseOf = (p: OntologyGenerationProgress | null | undefined) =>
  p?.phase && p.phase in PHASE_TEXT ? (p.phase as Phase) : undefined;

/** Why `p`'s draft stopped early, or undefined while it hasn't. */
export const stoppedOf = (
  p: OntologyGenerationProgress | null | undefined,
): Stop | undefined =>
  p?.stopped && p.stopped in STOP_TEXT ? (p.stopped as Stop) : undefined;

/**
 * What a live draft last heard from its model: Helix's words for the model
 * call that failed last (`progress.failedCall`), while the draft runs or
 * waits to continue; "" otherwise. A retry says its own error instead
 * (`retryText`, as `isRetrying` in queries.ts tells it), and an ended
 * draft its outcome.
 *
 * @example
 * failedCallNote({ status: "ONTOLOGY_GENERATION_STATUS_RUNNING",
 *   progress: { failedCall: "Ollama was unavailable for the last model call (HTTP 500); Helix will retry" } })
 * // "Ollama was unavailable for the last model call (HTTP 500); Helix will retry"
 */
export function failedCallNote(g: OntologyGeneration): string {
  const note = g.progress?.failedCall?.trim() || "";
  switch (g.status) {
    case "ONTOLOGY_GENERATION_STATUS_RUNNING":
      return note;
    case "ONTOLOGY_GENERATION_STATUS_QUEUED":
      return (g.attempts || 0) > 0 || g.error ? "" : note;
    default:
      return "";
  }
}

/**
 * Why a draft stopped early, in a sentence; "" when it didn't.
 *
 * @example
 * stoppedText({ stopped: "ONTOLOGY_GENERATION_STOP_WALL", continues: 2 })
 * // "It ran out of time, after continuing 2 times."
 */
export function stoppedText(
  p: OntologyGenerationProgress | null | undefined,
): string {
  const stop = stoppedOf(p);
  if (!stop) return "";
  const n = p?.continues || 0;
  return `${STOP_TEXT[stop]}${n ? `, after continuing ${n === 1 ? "once" : `${n} times`}` : ""}.`;
}

/**
 * Where a draft's agent is: reading its sources (0), drafting the types,
 * links and mappings (1), or checking the draft on the data (2). The agent
 * goes back to read or write as it needs, so the stage can move back.
 *
 * @example
 * draftStage("ONTOLOGY_GENERATION_PHASE_CHECKING_KEYS") // 1
 */
export function draftStage(
  phase: OntologyGenerationPhase | undefined,
): 0 | 1 | 2 {
  switch (phase) {
    case "ONTOLOGY_GENERATION_PHASE_CHECKING_KEYS":
    case "ONTOLOGY_GENERATION_PHASE_WRITING":
      return 1;
    case "ONTOLOGY_GENERATION_PHASE_DRY_RUN":
    case "ONTOLOGY_GENERATION_PHASE_PREVIEWING":
    case "ONTOLOGY_GENERATION_PHASE_EVALUATING":
    case "ONTOLOGY_GENERATION_PHASE_CHECKING":
    case "ONTOLOGY_GENERATION_PHASE_FINISHING":
      return 2;
    default:
      return 0;
  }
}

const dollars = (n: number) => `$${n.toFixed(2)}`;
const minutes = (secs: number) => Math.ceil(secs / 60);

/**
 * What the agent has used against its caps, as a page's key-values: its
 * steps, the tables it has looked at, its spend (an install's), its time (every turn's,
 * which share the generation's cap) and, once it has, how often it
 * continued. A cap no worker has reported
 * yet (a continue still queued carries none) leaves the count alone.
 *
 * @example
 * agentStats({ steps: 42, maxSteps: 200, usd: 1.2, maxUsd: 10,
 *   elapsedSecs: 700, maxWallSecs: 2400, tablesRead: 3, tables: 5 })
 * // Steps "42 of 200", Tables read "3 of 5", Time "12 of 40 min"
 */
export function agentStats(
  p: OntologyGenerationProgress,
): { label: string; value: string }[] {
  const of = (used: string, cap: number | undefined, show: string) =>
    cap ? `${used} of ${show}` : used;
  return [
    {
      label: "Steps",
      value: of(`${p.steps || 0}`, p.maxSteps, `${p.maxSteps}`),
    },
    ...(p.tables
      ? [{ label: "Tables read", value: `${p.tablesRead || 0} of ${p.tables}` }]
      : []),
    ...(SHOWS_COST
      ? [
          {
            label: "Spend",
            value: of(dollars(p.usd || 0), p.maxUsd, dollars(p.maxUsd || 0)),
          },
        ]
      : []),
    {
      label: "Time",
      value: `${of(`${minutes(p.elapsedSecs || 0)}`, p.maxWallSecs, `${minutes(p.maxWallSecs || 0)}`)} min`,
    },
    ...(p.continues
      ? [
          {
            label: "Continued",
            value: `${p.continues} of ${p.maxContinues || p.continues} times`,
          },
        ]
      : []),
  ];
}
