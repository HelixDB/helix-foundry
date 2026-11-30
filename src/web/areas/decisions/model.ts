import { isRecord } from "../../../shared/json";
import type {
  FoundryDismissReasonName,
  FoundryFindingFamilyName,
  FoundryFindingKindName,
  FoundryFindingTabName,
  OntologyQuery,
  QueryOutput,
} from "../../../shared/wfe";
import { parseOutput, parseQuery } from "../ontology/ask-model";
import { MAX_TILES, tileTitle } from "../dashboards/model";
import type { DashboardSpec } from "../../../shared/wfe";

// The Decisions area's logic: what the findings routes answer
// (backend/findings, the REST contract's FoundryFinding and FoundryGoal),
// read without trust into closed unions. An unknown enum, a missing field, a
// body that doesn't match its kind or a malformed proof is a typed
// ParseFailure, never a cast, so a page holds only what the contract allows.
// Every string is data: entity names, goal text and a decision's option words
// are shown as text, never as markup or a link built from them, and no
// number or noun is taken from model-written text (only options' label, cost
// and tradeoff are, and they are tagged as the model's).
// Each parser takes the JSON as the WFE gave it (camelCase, enums as their
// names, int64 as strings, defaults left out).

// ---------------------------------------------------------------- failures

export type FailureWhy =
  | "not_an_object"
  | "missing"
  | "wrong_type"
  | "unknown_value"
  | "invalid";
/** Where and why a body didn't parse; `path` names the field ("findings[2].kind"). */
export type ParseFailure = { path: string; why: FailureWhy; detail: string };
export type Parsed<T> =
  | { ok: true; value: T }
  | { ok: false; failure: ParseFailure };

class Bad extends Error {
  constructor(readonly failure: ParseFailure) {
    super(`${failure.path}: ${failure.detail}`);
  }
}
const bad = (path: string, why: FailureWhy, detail: string): never => {
  throw new Bad({ path, why, detail });
};
/** Runs a parser, catching only its own failures. */
function parsing<T>(read: () => T): Parsed<T> {
  try {
    return { ok: true, value: read() };
  } catch (e) {
    if (e instanceof Bad) return { ok: false, failure: e.failure };
    throw e;
  }
}
/** The failure as a sentence for a page that can't show its body. */
export const failureText = (f: ParseFailure) =>
  `The answer wasn't what Foundry expected (${f.path}: ${f.detail}).`;

// ---------------------------------------------------------------- primitives

type Json = Record<string, unknown>;
const join = (path: string, key: string | number) =>
  typeof key === "number" ? `${path}[${key}]` : path ? `${path}.${key}` : key;

const rec = (x: unknown, path: string): Json =>
  isRecord(x) ? x : bad(path, "not_an_object", "is not an object");
const list = <T>(
  x: unknown,
  path: string,
  each: (v: unknown, path: string) => T,
): T[] => {
  if (x === undefined || x === null) return [];
  if (!Array.isArray(x)) return bad(path, "wrong_type", "is not a list");
  return x.map((v, i) => each(v, join(path, i)));
};
/** A string; left out reads as "" (the wire drops defaults). */
const text = (o: Json, key: string, path: string): string => {
  const v = o[key];
  if (v === undefined || v === null) return "";
  return typeof v === "string"
    ? v
    : bad(join(path, key), "wrong_type", "is not a string");
};
const need = (o: Json, key: string, path: string): string =>
  text(o, key, path) || bad(join(path, key), "missing", "is missing or empty");
const maybe = (o: Json, key: string, path: string): string | undefined =>
  text(o, key, path) || undefined;
const flag = (o: Json, key: string, path: string): boolean => {
  const v = o[key];
  if (v === undefined || v === null) return false;
  return typeof v === "boolean"
    ? v
    : bad(join(path, key), "wrong_type", "is not true or false");
};
/** An integer of at least 0: a JSON number, or int64's string; left out reads as 0. */
const count = (o: Json, key: string, path: string): number => {
  const v = o[key];
  if (v === undefined || v === null) return 0;
  const n = typeof v === "string" && /^\d{1,15}$/.test(v) ? Number(v) : v;
  return typeof n === "number" && Number.isSafeInteger(n) && n >= 0
    ? n
    : bad(join(path, key), "wrong_type", "is not a count");
};
const maybeCount = (o: Json, key: string, path: string): number | undefined =>
  o[key] === undefined || o[key] === null ? undefined : count(o, key, path);
/** A timestamp as the WFE writes it (RFC 3339), kept as text. */
const when = (o: Json, key: string, path: string): string | undefined => {
  const v = maybe(o, key, path);
  return v === undefined || Number.isFinite(Date.parse(v))
    ? v
    : bad(join(path, key), "invalid", "is not a time");
};
/** A day, YYYY-MM-DD. */
const DAY = /^\d{4}-\d{2}-\d{2}$/;
const dayOf = (o: Json, key: string, path: string): string | undefined => {
  const v = maybe(o, key, path);
  return v === undefined || DAY.test(v)
    ? v
    : bad(join(path, key), "invalid", "is not a day");
};
const strings = (x: unknown, path: string) =>
  list(x, path, (v, p) =>
    typeof v === "string" ? v : bad(p, "wrong_type", "is not a string"),
  );

/** `table`'s value for the enum name `v`; UNSPECIFIED (or left out) isn't in a table. */
function pick<T extends string>(
  table: Readonly<Record<string, T>>,
  v: unknown,
  path: string,
): T {
  if (typeof v === "string" && Object.hasOwn(table, v)) return table[v]!;
  return bad(
    path,
    v === undefined ? "missing" : "unknown_value",
    v === undefined
      ? "is missing"
      : `${JSON.stringify(v)} isn't one of its values`,
  );
}
const optional = <T extends string>(
  table: Readonly<Record<string, T>>,
  o: Json,
  key: string,
  path: string,
): T | undefined => {
  const v = o[key];
  return v === undefined ||
    v === null ||
    (typeof v === "string" && v.endsWith("_UNSPECIFIED"))
    ? undefined
    : pick(table, v, join(path, key));
};

// ---------------------------------------------------------------- enums

export const KINDS = {
  FOUNDRY_FINDING_KIND_INSIGHT: "insight",
  FOUNDRY_FINDING_KIND_CHANGE: "change",
  FOUNDRY_FINDING_KIND_DECISION: "decision",
  FOUNDRY_FINDING_KIND_LEAD: "lead",
  FOUNDRY_FINDING_KIND_EMERGING: "emerging",
} as const satisfies Record<string, string>;
export type FindingKind = (typeof KINDS)[keyof typeof KINDS];
const kindName = Object.fromEntries(
  Object.entries(KINDS).map(([k, v]) => [v, k]),
) as Record<FindingKind, FoundryFindingKindName>;
/** A kind as the REST filters write it (kind=FOUNDRY_FINDING_KIND_LEAD). */
export const kindParam = (k: FindingKind) => kindName[k];

export const TABS = {
  FOUNDRY_FINDING_TAB_DECISIONS: "decisions",
  FOUNDRY_FINDING_TAB_HEALTH: "health",
  FOUNDRY_FINDING_TAB_LEADS: "leads",
} as const satisfies Record<string, string>;
export type FindingTab = (typeof TABS)[keyof typeof TABS];
export const FINDING_TABS: readonly FindingTab[] = [
  "decisions",
  "health",
  "leads",
];
/** A tab as the REST filters write it. */
export const tabParam = (t: FindingTab): FoundryFindingTabName =>
  `FOUNDRY_FINDING_TAB_${t.toUpperCase() as Uppercase<FindingTab>}`;
/** A tab from a link's `?tab=`, the Decisions tab for anything else. */
export const tabOf = (s: string | null | undefined): FindingTab =>
  FINDING_TABS.find((t) => t === s) ?? "decisions";

export const FAMILIES = {
  FOUNDRY_FINDING_FAMILY_VOLUME: "volume",
  FOUNDRY_FINDING_FAMILY_BREAKS: "breaks",
  FOUNDRY_FINDING_FAMILY_MIX: "mix",
  FOUNDRY_FINDING_FAMILY_TREND: "trend",
  FOUNDRY_FINDING_FAMILY_FRESHNESS: "freshness",
  FOUNDRY_FINDING_FAMILY_COVERAGE: "coverage",
  FOUNDRY_FINDING_FAMILY_FLAGS: "flags",
  FOUNDRY_FINDING_FAMILY_CONCENTRATION: "concentration",
  FOUNDRY_FINDING_FAMILY_OUTLIER: "outlier",
  FOUNDRY_FINDING_FAMILY_CYCLE_TIME: "cycle_time",
  FOUNDRY_FINDING_FAMILY_SEGMENT_TREND: "segment_trend",
  FOUNDRY_FINDING_FAMILY_HUB: "hub",
  FOUNDRY_FINDING_FAMILY_SOURCE_GAP: "source_gap",
  FOUNDRY_FINDING_FAMILY_GOAL_PROGRESS: "goal_progress",
  FOUNDRY_FINDING_FAMILY_LONG_TREND: "long_trend",
  FOUNDRY_FINDING_FAMILY_COHORT: "cohort",
  FOUNDRY_FINDING_FAMILY_HUNT: "hunt",
} as const satisfies Record<string, string>;
export type Family = (typeof FAMILIES)[keyof typeof FAMILIES];
/** A family as the REST writes it (a muted family). */
export const familyParam = (f: Family) =>
  `FOUNDRY_FINDING_FAMILY_${f.toUpperCase()}` as FoundryFindingFamilyName;
/** How a family reads in the settings and on a finding. */
export const FAMILY_LABELS: Record<Family, string> = {
  volume: "Volume",
  breaks: "Rule breaks",
  mix: "Mix",
  trend: "Trends",
  freshness: "Freshness",
  coverage: "Coverage",
  flags: "Flags",
  concentration: "Concentration",
  outlier: "Outliers",
  cycle_time: "Cycle time",
  segment_trend: "Segment trends",
  hub: "Hubs",
  source_gap: "Source gaps",
  goal_progress: "Goal progress",
  long_trend: "Long trends",
  cohort: "Cohorts",
  hunt: "Hunts",
};

const ORIGINS = {
  FOUNDRY_FINDING_ORIGIN_DETECTOR: "detector",
  FOUNDRY_FINDING_ORIGIN_AGENT: "agent",
  FOUNDRY_FINDING_ORIGIN_SEEDED: "seeded",
} as const;
export type Origin = (typeof ORIGINS)[keyof typeof ORIGINS];
const CHALLENGES = {
  FOUNDRY_FINDING_CHALLENGE_NONE: "none",
  FOUNDRY_FINDING_CHALLENGE_SURVIVED: "survived",
  FOUNDRY_FINDING_CHALLENGE_UNCHALLENGED: "unchallenged",
  FOUNDRY_FINDING_CHALLENGE_CHALLENGED: "challenged",
} as const;
export type Challenge = (typeof CHALLENGES)[keyof typeof CHALLENGES];
const DIRECTIONS = {
  FOUNDRY_FINDING_DIRECTION_UP: "up",
  FOUNDRY_FINDING_DIRECTION_DOWN: "down",
} as const;
export type Direction = (typeof DIRECTIONS)[keyof typeof DIRECTIONS];

export const DISMISS_REASONS = {
  FOUNDRY_DISMISS_REASON_NOT_A_FIT: "not_a_fit",
  FOUNDRY_DISMISS_REASON_ALREADY_HANDLED: "already_handled",
  FOUNDRY_DISMISS_REASON_WRONG_MATCH: "wrong_match",
} as const;
export type DismissReason =
  (typeof DISMISS_REASONS)[keyof typeof DISMISS_REASONS];
export const DISMISS_REASON_LABELS: Record<DismissReason, string> = {
  not_a_fit: "Not a fit",
  already_handled: "Already handled",
  wrong_match: "Wrong match",
};
/** A reason as the REST writes it (a lead's dismissal). */
export const dismissParam = (r: DismissReason) =>
  `FOUNDRY_DISMISS_REASON_${r.toUpperCase()}` as FoundryDismissReasonName;

const STALE_REASONS = {
  FOUNDRY_FINDING_STALE_REASON_NOT_REFOUND: "not_refound",
  FOUNDRY_FINDING_STALE_REASON_NOT_MEASURABLE: "not_measurable",
  FOUNDRY_FINDING_STALE_REASON_NOT_RECHECKED: "not_rechecked",
  FOUNDRY_FINDING_STALE_REASON_DATA_CHANGED: "data_changed",
  FOUNDRY_FINDING_STALE_REASON_TIME_PASSED: "time_passed",
  FOUNDRY_FINDING_STALE_REASON_SCHEMA_GONE: "schema_gone",
  FOUNDRY_FINDING_STALE_REASON_UNREADABLE: "unreadable",
  FOUNDRY_FINDING_STALE_REASON_FLIPPED: "flipped",
  FOUNDRY_FINDING_STALE_REASON_CROWDED_OUT: "crowded_out",
  FOUNDRY_FINDING_STALE_REASON_GOAL_CHANGED: "goal_changed",
  FOUNDRY_FINDING_STALE_REASON_GOAL_ARCHIVED: "goal_archived",
  FOUNDRY_FINDING_STALE_REASON_SUBJECT_GONE: "subject_gone",
  FOUNDRY_FINDING_STALE_REASON_ACTED: "acted",
} as const;
export type StaleReason = (typeof STALE_REASONS)[keyof typeof STALE_REASONS];

const ACTIONS = {
  FOUNDRY_FINDING_ACTION_KIND_INVESTIGATE: "investigate",
  FOUNDRY_FINDING_ACTION_KIND_CONTACT: "contact",
  FOUNDRY_FINDING_ACTION_KIND_PRIORITIZE: "prioritize",
  FOUNDRY_FINDING_ACTION_KIND_FIX: "fix",
  FOUNDRY_FINDING_ACTION_KIND_STOP: "stop",
} as const;
export type ActionKind = (typeof ACTIONS)[keyof typeof ACTIONS];

const RUN_STATUSES = {
  FOUNDRY_FINDING_RUN_STATUS_RUNNING: "running",
  FOUNDRY_FINDING_RUN_STATUS_PUBLISHED: "published",
  FOUNDRY_FINDING_RUN_STATUS_INCOMPLETE: "incomplete",
  FOUNDRY_FINDING_RUN_STATUS_PAUSED: "paused",
  FOUNDRY_FINDING_RUN_STATUS_DEFERRED: "deferred",
  FOUNDRY_FINDING_RUN_STATUS_FAILED: "failed",
  FOUNDRY_FINDING_RUN_STATUS_STALE: "stale",
} as const;
export type RunStatus = (typeof RUN_STATUSES)[keyof typeof RUN_STATUSES];
const RUN_REASONS = {
  FOUNDRY_FINDING_RUN_REASON_FULL: "full",
  FOUNDRY_FINDING_RUN_REASON_MANUAL: "manual",
  FOUNDRY_FINDING_RUN_REASON_HUNT: "hunt",
  FOUNDRY_FINDING_RUN_REASON_RECHECK: "recheck",
} as const;
export type RunReason = (typeof RUN_REASONS)[keyof typeof RUN_REASONS];
const AGENT_STATES = {
  FOUNDRY_FINDING_AGENT_STATE_RAN: "ran",
  FOUNDRY_FINDING_AGENT_STATE_SKIPPED: "skipped",
  FOUNDRY_FINDING_AGENT_STATE_PAUSED: "paused",
} as const;
export type AgentState = (typeof AGENT_STATES)[keyof typeof AGENT_STATES];
/** Why a run skipped measures (FoundryFindingRun.skipped). */
export const SKIP_CODES = [
  "too_broad",
  "budget",
  "throttled",
  "contended",
  "busy",
  "overlapped",
  "idle",
  "unchanged",
  "not_planned",
  "failed",
] as const;
export type SkipCode = (typeof SKIP_CODES)[number];
const skipCode = (v: unknown, path: string): SkipCode =>
  SKIP_CODES.find((c) => c === v) ??
  bad(path, "unknown_value", `${JSON.stringify(v)} isn't a skip code`);

const HUNT_OUTCOMES = {
  FOUNDRY_HUNT_OUTCOME_RAN: "ran",
  FOUNDRY_HUNT_OUTCOME_UNCHANGED: "unchanged",
  FOUNDRY_HUNT_OUTCOME_NO_AI: "no_ai",
  FOUNDRY_HUNT_OUTCOME_BUDGET: "budget",
  FOUNDRY_HUNT_OUTCOME_PAUSED: "paused",
} as const;
export type HuntOutcome = (typeof HUNT_OUTCOMES)[keyof typeof HUNT_OUTCOMES];
const VARIANT_WHYS = {
  FOUNDRY_HUNT_VARIANT_WHY_WIDEN: "widen",
  FOUNDRY_HUNT_VARIANT_WHY_NARROW: "narrow",
  FOUNDRY_HUNT_VARIANT_WHY_PATH: "path",
  FOUNDRY_HUNT_VARIANT_WHY_SYNONYM: "synonym",
} as const;
export type VariantWhy = (typeof VARIANT_WHYS)[keyof typeof VARIANT_WHYS];
const GOAL_DIRECTIONS = {
  FOUNDRY_GOAL_DIRECTION_INCREASE: "increase",
  FOUNDRY_GOAL_DIRECTION_DECREASE: "decrease",
  FOUNDRY_GOAL_DIRECTION_HOLD: "hold",
} as const;
export type GoalDirection =
  (typeof GOAL_DIRECTIONS)[keyof typeof GOAL_DIRECTIONS];
const CANNOTS = {
  FOUNDRY_HUNT_CANNOT_NO_SUBJECT_TYPE: "no_subject_type",
  FOUNDRY_HUNT_CANNOT_NO_DECISION_DATA: "no_decision_data",
  FOUNDRY_HUNT_CANNOT_NO_SUCCESS_DATA: "no_success_data",
} as const;
export type HuntCannot = (typeof CANNOTS)[keyof typeof CANNOTS];
/** Where the page's roles of a hunt's criteria words sit (FoundryHuntWords.role). */
export const HUNT_ROLES = ["match", "anchor", "absent", "success"] as const;
export type HuntRole = (typeof HUNT_ROLES)[number];

// ---------------------------------------------------------------- words

/** One piece of a finding's words: text, or a value that is a chip to its evidence. */
export type Segment =
  | { text: string }
  | { value: string; slot: string; evidence: string; pointer: string };

function segment(x: unknown, path: string): Segment {
  const o = rec(x, path);
  const hasText = o.text !== undefined && o.text !== null,
    hasValue = o.value !== undefined && o.value !== null;
  if (hasText === hasValue)
    return bad(path, "invalid", "is neither text nor a value, or both");
  if (hasText) return { text: text(o, "text", path) };
  const v = rec(o.value, join(path, "value"));
  const vp = join(path, "value");
  return {
    // Empty for a slot the data left blank (a lead's gap, once it has a success).
    value: text(v, "display", vp),
    slot: text(v, "slot", vp),
    evidence: text(v, "evidence", vp),
    pointer: text(v, "pointer", vp),
  };
}
const segments = (x: unknown, path: string) => list(x, path, segment);

export type Entity = { type: string; id: string; label: string };
function entity(x: unknown, path: string): Entity {
  const o = rec(x, path);
  return {
    type: need(o, "type", path),
    id: need(o, "id", path),
    label: text(o, "label", path),
  };
}

// ---------------------------------------------------------------- proofs

/** A value an evidence's answer holds at a pointer, as the proof records it. */
export type Value =
  | { k: "num"; v: string }
  | { k: "period"; start: string; end: string }
  | { k: "label"; v: string };

const MS_DAY = 86_400_000;
/** A day number (days since 1970-01-01) as YYYY-MM-DD. */
export function dayText(n: number): string {
  if (!Number.isSafeInteger(n) || Math.abs(n) > 3_000_000)
    return bad("day", "invalid", `${n} is not a day`);
  return new Date(n * MS_DAY).toISOString().slice(0, 10);
}
const dayNum = (o: Json, key: string, path: string) => {
  const v = o[key];
  return typeof v === "number" && Number.isInteger(v)
    ? dayText(v)
    : bad(join(path, key), "wrong_type", "is not a day number");
};

function value(x: unknown, path: string): Value {
  const o = rec(x, path);
  switch (o.k) {
    case "num": {
      const v = need(o, "v", path);
      return /^-?\d+(\.\d+)?$/.test(v)
        ? { k: "num", v }
        : bad(join(path, "v"), "invalid", "is not a decimal");
    }
    case "period":
      return {
        k: "period",
        start: dayNum(o, "start", path),
        end: dayNum(o, "end", path),
      };
    case "label":
      return { k: "label", v: text(o, "v", path) };
    default:
      return bad(join(path, "k"), "unknown_value", "is not a value kind");
  }
}

/** A series a claim or an operand reads: every read it rests on is in `refs`. */
export type Series =
  | {
      k: "answer";
      e: string;
      p: string;
      bulk?: { values: string; count: string };
    }
  | { k: "history"; e: string }
  | { k: "share"; part: Series; total: Series };

function series(x: unknown, path: string, depth = 0): Series {
  if (depth > 4) return bad(path, "invalid", "is nested too deep");
  const o = rec(x, path);
  switch (o.k) {
    case "answer": {
      const bulk =
        o.bulk === undefined || o.bulk === null
          ? undefined
          : rec(o.bulk, join(path, "bulk"));
      return {
        k: "answer",
        e: need(o, "e", path),
        p: need(o, "p", path),
        ...(bulk
          ? {
              bulk: {
                values: need(bulk, "values", join(path, "bulk")),
                count: need(bulk, "count", join(path, "bulk")),
              },
            }
          : {}),
      };
    }
    case "history":
      return { k: "history", e: need(o, "e", path) };
    case "share":
      return {
        k: "share",
        part: series(o.part, join(path, "part"), depth + 1),
        total: series(o.total, join(path, "total"), depth + 1),
      };
    default:
      return bad(join(path, "k"), "unknown_value", "is not a series kind");
  }
}
/** The evidence ids a series reads. */
export function seriesRefs(s: Series): string[] {
  switch (s.k) {
    case "answer":
      return s.bulk ? [s.e, s.bulk.values, s.bulk.count] : [s.e];
    case "history":
      return [s.e];
    case "share":
      return [...seriesRefs(s.part), ...seriesRefs(s.total)];
  }
}

/**
 * A claim's number as a tree of the arithmetic code evaluates, parsed
 * without trust. Operands over a series (a long-run statistic, a projection,
 * a point count, a history statistic) stay opaque: only the evidence they
 * read is kept.
 */
export type Operand =
  | { k: "ref"; e: string; p: string }
  | { k: "const"; name: string; v: Value | null }
  | {
      k: "ratio" | "diff" | "rel" | "max" | "mul" | "days";
      a: Operand;
      b: Operand;
    }
  | { k: "abs" | "sqrt"; a: Operand }
  | { k: "extrapolate" | "dispersion" | "sum"; of: Operand[] }
  | { k: "latest"; of: { e: string; p: string }[] }
  | {
      k: "series";
      of: "long_stat" | "project" | "points" | "hist_stat";
      refs: string[];
    };

const MAX_DEPTH = 24;
const BINARY = ["ratio", "diff", "rel", "max", "mul", "days"] as const;
const UNARY = ["abs", "sqrt"] as const;
const MANY = ["extrapolate", "dispersion", "sum"] as const;
const SERIES = ["long_stat", "project", "points", "hist_stat"] as const;

function operand(x: unknown, path: string, depth = 0): Operand {
  if (depth > MAX_DEPTH) return bad(path, "invalid", "is nested too deep");
  const o = rec(x, path);
  const k = o.k;
  if (k === "ref") return { k, e: need(o, "e", path), p: need(o, "p", path) };
  if (k === "const")
    return {
      k,
      name: text(o, "name", path),
      v: o.v === undefined || o.v === null ? null : value(o.v, join(path, "v")),
    };
  const bin = BINARY.find((b) => b === k);
  if (bin)
    return {
      k: bin,
      a: operand(o.a, join(path, "a"), depth + 1),
      b: operand(o.b, join(path, "b"), depth + 1),
    };
  const un = UNARY.find((b) => b === k);
  if (un) return { k: un, a: operand(o.a, join(path, "a"), depth + 1) };
  const many = MANY.find((b) => b === k);
  if (many)
    return {
      k: many,
      of: list(o.of, join(path, "of"), (v, p) => operand(v, p, depth + 1)),
    };
  if (k === "latest")
    return {
      k,
      of: list(o.of, join(path, "of"), (v, p) => {
        const r = rec(v, p);
        return { e: need(r, "e", p), p: need(r, "p", p) };
      }),
    };
  const ser = SERIES.find((b) => b === k);
  if (ser)
    return {
      k: "series",
      of: ser,
      refs:
        ser === "hist_stat"
          ? [need(o, "e", path)]
          : seriesRefs(series(o.series, join(path, "series"))),
    };
  return bad(join(path, "k"), "unknown_value", "is not an operand kind");
}
/** An operand tree from a flip's `margin_json`, or a failure. */
export function parseOperand(json: string): Parsed<Operand> {
  return parsing(() => operand(jsonOf(json, "margin"), "margin"));
}
/** The evidence ids an operand reads. */
export function operandRefs(o: Operand): string[] {
  switch (o.k) {
    case "ref":
      return [o.e];
    case "const":
      return [];
    case "abs":
    case "sqrt":
      return operandRefs(o.a);
    case "extrapolate":
    case "dispersion":
    case "sum":
      return o.of.flatMap(operandRefs);
    case "latest":
      return o.of.map((r) => r.e);
    case "series":
      return o.refs;
    default:
      return [...operandRefs(o.a), ...operandRefs(o.b)];
  }
}

function jsonOf(s: string, path: string): unknown {
  try {
    return JSON.parse(s);
  } catch {
    return bad(path, "invalid", "is not JSON");
  }
}

export const COMPARISONS = ["<", "<=", ">", ">=", "=", "!="] as const;
export type Comparison = (typeof COMPARISONS)[number];
export type Claim = { id: string; refs: string[] } & (
  | { kind: "compare"; l: Operand; op: Comparison; r: Operand }
  | {
      kind:
        | "holds"
        | "non_empty"
        | "ranked"
        | "min_support"
        | "z"
        | "count_z"
        | "two_prop"
        | "outlier"
        | "trend";
    }
);
const CLAIM_KINDS = [
  "holds",
  "non_empty",
  "ranked",
  "min_support",
  "z",
  "count_z",
  "two_prop",
  "outlier",
  "trend",
] as const;

function claim(x: unknown, path: string): Claim {
  const row = rec(x, path),
    id = need(row, "id", path);
  const cp = join(path, "claim"),
    o = rec(row.claim, cp);
  if (o.k === "compare") {
    const op =
      COMPARISONS.find((c) => c === o.op) ??
      bad(
        join(cp, "op"),
        "unknown_value",
        `${JSON.stringify(o.op)} isn't a comparison`,
      );
    const l = operand(o.l, join(cp, "l")),
      r = operand(o.r, join(cp, "r"));
    return {
      id,
      kind: "compare",
      l,
      op,
      r,
      refs: [...operandRefs(l), ...operandRefs(r)],
    };
  }
  const kind = CLAIM_KINDS.find((k) => k === o.k);
  if (!kind) return bad(join(cp, "k"), "unknown_value", "is not a claim kind");
  const ops = (key: string) =>
    list(o[key], join(cp, key), (v, p) => operand(v, p)).flatMap(operandRefs);
  switch (kind) {
    case "holds":
    case "non_empty":
    case "ranked":
    case "outlier":
      return {
        id,
        kind,
        refs: [need(o, "e", cp), ...(kind === "outlier" ? ops("ops") : [])],
      };
    case "min_support":
      return {
        id,
        kind,
        refs: [
          ...operandRefs(operand(o.n, join(cp, "n"))),
          ...operandRefs(operand(o.at_least, join(cp, "at_least"))),
        ],
      };
    case "trend":
      return {
        id,
        kind,
        refs: [
          ...seriesRefs(series(o.series, join(cp, "series"))),
          ...operandRefs(operand(o.alpha, join(cp, "alpha"))),
        ],
      };
    default:
      return { id, kind, refs: ops("ops") };
  }
}

/** Where an evidence's answer was read: this run's load, an earlier load, or a series' stored points. */
export type ReadAt =
  | {
      k: "live" | "recorded";
      loadId: string;
      versionId: string;
      askedOn: string;
    }
  | { k: "history"; series: string; from: string; to: string };

function readAt(x: unknown, path: string): ReadAt {
  const o = rec(x, path);
  if (o.k === "live" || o.k === "recorded")
    return {
      k: o.k,
      loadId: need(o, "load", path),
      versionId: text(o, "version", path),
      askedOn: dayNum(o, "asked_on", path),
    };
  if (o.k === "history")
    return {
      k: "history",
      series: need(o, "series", path),
      from: dayNum(o, "from", path),
      to: dayNum(o, "to", path),
    };
  return bad(join(path, "k"), "unknown_value", "is not a read kind");
}

/**
 * One read a proof rests on: the read as sent (the engine's read item), its
 * answer (the read's `ok`; undefined once a stale finding's answers were
 * stripped) and the values claims take from it, by pointer.
 */
export type Evidence = {
  id: string;
  read: Json;
  at: ReadAt;
  answer: unknown;
  resolved: ReadonlyMap<string, Value>;
  hash: string;
  // The answer holds because what fills a rule is empty: no claim rests on it.
  unfilled: boolean;
};
/** A finding's proof: the typed claims, the recorded evidence and where each is shown. */
export type Proof = {
  evidence: Evidence[];
  claims: Claim[];
  // A derived, flag or violation claim's explain read.
  why: { claim: string; evidence: string }[];
  // The reads of up to three targets' stored evidence rows and quotes.
  provenance: string[];
  template: string;
};

/**
 * A proof read without trust (a finding's `proof.json`): every claim, why
 * chain and provenance entry names evidence the proof holds, and ids are
 * unique. `expired`: its answers were stripped (30 days after it went
 * stale), so the claims remain and the numbers don't.
 *
 * @example
 * parseProof(JSON.stringify({ evidence: [], claims: [], why: [], provenance: [], text: { template: "insight.v1" } }), false);
 *   // { ok: true, value: { evidence: [], claims: [], why: [], provenance: [], template: "insight.v1" } }
 * parseProof("[]", false).ok; // false
 */
export function parseProof(json: string, expired: boolean): Parsed<Proof> {
  return parsing(() => {
    const o = rec(jsonOf(json, "proof"), "proof");
    const evidence = list(o.evidence, "proof.evidence", (x, p): Evidence => {
      const e = rec(x, p),
        resolved = new Map<string, Value>();
      for (const [ptr, v] of Object.entries(
        rec(e.resolved ?? {}, join(p, "resolved")),
      ))
        resolved.set(ptr, value(v, join(join(p, "resolved"), ptr)));
      const answer = e.answer === null ? undefined : e.answer;
      if (answer === undefined && !expired)
        bad(join(p, "answer"), "missing", "is missing");
      return {
        id: need(e, "id", p),
        read: rec(e.read, join(p, "read")),
        at: readAt(e.at, join(p, "at")),
        answer,
        resolved,
        hash: text(e, "hash", p),
        unfilled: flag(e, "unfilled", p),
      };
    });
    const ids = new Set<string>();
    for (const e of evidence) {
      if (ids.has(e.id))
        bad("proof.evidence", "invalid", `${e.id} is there twice`);
      ids.add(e.id);
    }
    const claims = list(o.claims, "proof.claims", claim);
    const claimIds = new Set<string>();
    for (const c of claims) {
      if (claimIds.has(c.id))
        bad("proof.claims", "invalid", `${c.id} is there twice`);
      claimIds.add(c.id);
      for (const r of c.refs)
        if (!ids.has(r))
          bad(
            "proof.claims",
            "invalid",
            `${c.id} reads ${r}, which isn't in the proof`,
          );
    }
    const why = list(o.why, "proof.why", (x, p) => {
      const w = rec(x, p);
      const out = {
        claim: need(w, "claim", p),
        evidence: need(w, "evidence", p),
      };
      if (!claimIds.has(out.claim) || !ids.has(out.evidence))
        bad(p, "invalid", "names a claim or evidence the proof lacks");
      return out;
    });
    const provenance = strings(o.provenance, "proof.provenance");
    if (provenance.length > 3 || provenance.some((r) => !ids.has(r)))
      bad(
        "proof.provenance",
        "invalid",
        "is more than three reads, or names evidence the proof lacks",
      );
    return {
      evidence,
      claims,
      why,
      provenance,
      template: need(rec(o.text, "proof.text"), "template", "proof.text"),
    };
  });
}

// ---------------------------------------------------------------- findings

export type Stale = {
  reason: StaleReason;
  // The reason's rendered particulars, untrusted text (a claim's before and after).
  detail: Record<string, string>;
  // What it was; it returns to it when it holds again.
  was: "new" | "acknowledged" | "accepted";
  at?: string;
};
/** Where a finding stands; what only a state has (an acceptance, a stale's reason) is in it. */
export type Status =
  | { kind: "new" }
  | { kind: "acknowledged" }
  | {
      kind: "accepted";
      optionId: string;
      proofHash: string;
      byUserId: string;
      at?: string;
    }
  | { kind: "dismissed"; reason?: DismissReason }
  | ({ kind: "stale" } & Stale);
export type StatusKind = Status["kind"];

/** A finding's proof as a list or a Get gives it: none, stripped, or the JSON to read with parseProof. */
export type ProofRef =
  | { kind: "absent" }
  | {
      kind: "expired";
      json: string;
      hash: string;
      askedOn?: string;
      expiredAt: string;
    }
  | { kind: "present"; json: string; hash: string; askedOn: string };

export type Score = {
  score: number;
  relevance: number;
  magnitude: number;
  confidence: number;
  novelty: number;
};
export type Base = {
  fingerprint: string;
  family: Family;
  tab: FindingTab;
  status: Status;
  origin: Origin;
  challenge: Challenge;
  segments: Segment[];
  score: Score;
  targets: Entity[];
  goalId?: string;
  loadId: string;
  versionId: string;
  runId: string;
  askedOn?: string;
  firstSeenAt?: string;
  lastSeenAt?: string;
  lastCheckedAt?: string;
  decidedByUserId?: string;
  decidedAt?: string;
  proof: ProofRef;
};
export type Option = {
  id: string;
  // The model's bounded words, untrusted: shown as "Model's judgement, not proven".
  label: string;
  servesGoalId?: string;
  cost: string;
  doNothing: boolean;
};
/** What would change a decision: a margin of one of its claims, or a removal the engine verified. */
export type Flip =
  | { kind: "threshold"; claim: string; margin: Operand }
  | { kind: "verified"; removal: Removal; impact: string; pred: string };
export type EntityRef = { type: string; id: string };
export type Removal =
  | { k: "fact"; link: string; subject: EntityRef; object: EntityRef }
  | { k: "unset"; entity: EntityRef; prop: string };

export type Finding =
  | { kind: "insight"; base: Base; claims: string[] }
  | {
      kind: "change";
      base: Base;
      before: string;
      after: string;
      dir: Direction;
      claims: string[];
    }
  | {
      kind: "decision";
      base: Base;
      action: { kind: ActionKind; targets: Entity[] };
      options: Option[];
      goalId: string;
      restsOn: string[];
      flips: Flip[];
      tradeoff: string;
    }
  | {
      kind: "lead";
      base: Base;
      goalId: string;
      subject: Entity;
      criteriaRev: number;
      alt: number;
      match: string[];
      gap: string[];
      success?: string;
    }
  | {
      kind: "emerging";
      base: Base;
      since: string;
      loads: number;
      dir: Direction;
      claims: string[];
    };

const entityRef = (x: unknown, path: string): EntityRef => {
  const o = rec(x, path);
  return { type: need(o, "type", path), id: need(o, "id", path) };
};
function removal(x: unknown, path: string): Removal {
  const o = rec(x, path);
  if (o.k === "fact")
    return {
      k: "fact",
      link: need(o, "link", path),
      subject: entityRef(o.subject, join(path, "subject")),
      object: entityRef(o.object, join(path, "object")),
    };
  if (o.k === "unset")
    return {
      k: "unset",
      entity: entityRef(o.entity, join(path, "entity")),
      prop: need(o, "prop", path),
    };
  return bad(join(path, "k"), "unknown_value", "is not a removal kind");
}

function flip(x: unknown, path: string): Flip {
  const o = rec(x, path);
  const hasT = o.threshold !== undefined && o.threshold !== null,
    hasV = o.verified !== undefined && o.verified !== null;
  if (hasT === hasV)
    return bad(
      path,
      "invalid",
      "is neither a threshold nor a verified removal, or both",
    );
  if (hasT) {
    const t = rec(o.threshold, join(path, "threshold")),
      tp = join(path, "threshold");
    return {
      kind: "threshold",
      claim: need(t, "claim", tp),
      margin: operand(
        jsonOf(need(t, "marginJson", tp), join(tp, "marginJson")),
        join(tp, "marginJson"),
      ),
    };
  }
  const v = rec(o.verified, join(path, "verified")),
    vp = join(path, "verified");
  return {
    kind: "verified",
    removal: removal(
      jsonOf(need(v, "removalJson", vp), join(vp, "removalJson")),
      join(vp, "removalJson"),
    ),
    impact: need(v, "impact", vp),
    pred: need(v, "pred", vp),
  };
}

function status(o: Json, path: string): Status {
  const s = pick(
    {
      FOUNDRY_FINDING_STATUS_NEW: "new",
      FOUNDRY_FINDING_STATUS_ACKNOWLEDGED: "acknowledged",
      FOUNDRY_FINDING_STATUS_ACCEPTED: "accepted",
      FOUNDRY_FINDING_STATUS_DISMISSED: "dismissed",
      FOUNDRY_FINDING_STATUS_STALE: "stale",
    } as const,
    o.status,
    join(path, "status"),
  );
  switch (s) {
    case "new":
    case "acknowledged":
      return { kind: s };
    case "accepted": {
      const ap = join(path, "accepted"),
        a = rec(o.accepted, ap);
      return {
        kind: s,
        optionId: need(a, "optionId", ap),
        proofHash: text(a, "proofHash", ap),
        byUserId: text(a, "byUserId", ap),
        at: when(a, "at", ap),
      };
    }
    case "dismissed":
      return {
        kind: s,
        reason: optional(DISMISS_REASONS, o, "dismissReason", path),
      };
    case "stale": {
      const sp = join(path, "stale"),
        st = rec(o.stale, sp);
      const detail: Record<string, string> = {};
      for (const [k, v] of Object.entries(
        rec(st.detail ?? {}, join(sp, "detail")),
      ))
        detail[k] =
          typeof v === "string"
            ? v
            : bad(join(join(sp, "detail"), k), "wrong_type", "is not a string");
      const was = pick(
        {
          FOUNDRY_FINDING_STATUS_NEW: "new",
          FOUNDRY_FINDING_STATUS_ACKNOWLEDGED: "acknowledged",
          FOUNDRY_FINDING_STATUS_ACCEPTED: "accepted",
        } as const,
        st.was,
        join(sp, "was"),
      );
      return {
        kind: s,
        reason: pick(STALE_REASONS, st.reason, join(sp, "reason")),
        detail,
        was,
        at: when(st, "at", sp),
      };
    }
  }
}

function proofRef(x: unknown, path: string): ProofRef {
  if (x === undefined || x === null) return { kind: "absent" };
  const p = rec(x, path),
    json = text(p, "json", path),
    expiredAt = when(p, "expiredAt", path);
  if (expiredAt)
    return {
      kind: "expired",
      json,
      hash: text(p, "hash", path),
      askedOn: dayOf(p, "askedOn", path),
      expiredAt,
    };
  if (!json) return bad(join(path, "json"), "missing", "is missing");
  return {
    kind: "present",
    json,
    hash: need(p, "hash", path),
    askedOn:
      dayOf(p, "askedOn", path) ??
      bad(join(path, "askedOn"), "missing", "is missing"),
  };
}

function base(o: Json, path: string): Base {
  const sc = o.score === undefined ? {} : rec(o.score, join(path, "score"));
  const ratio = (k: string) => {
    const v = sc[k];
    if (v === undefined || v === null) return 0;
    return typeof v === "number" && v >= 0 && v <= 1
      ? v
      : bad(join(join(path, "score"), k), "invalid", "is not between 0 and 1");
  };
  return {
    fingerprint: need(o, "fingerprint", path),
    family: pick(FAMILIES, o.family, join(path, "family")),
    tab: pick(TABS, o.tab, join(path, "tab")),
    status: status(o, path),
    origin: pick(ORIGINS, o.origin, join(path, "origin")),
    challenge: pick(CHALLENGES, o.challenge, join(path, "challenge")),
    segments: segments(o.segments, join(path, "segments")),
    score: {
      score: ratio("score"),
      relevance: ratio("relevance"),
      magnitude: ratio("magnitude"),
      confidence: ratio("confidence"),
      novelty: ratio("novelty"),
    },
    targets: list(o.targets, join(path, "targets"), entity),
    goalId: maybe(o, "goalId", path),
    loadId: text(o, "loadId", path),
    versionId: text(o, "versionId", path),
    runId: text(o, "runId", path),
    askedOn: dayOf(o, "askedOn", path),
    firstSeenAt: when(o, "firstSeenAt", path),
    lastSeenAt: when(o, "lastSeenAt", path),
    lastCheckedAt: when(o, "lastCheckedAt", path),
    decidedByUserId: maybe(o, "decidedByUserId", path),
    decidedAt: when(o, "decidedAt", path),
    proof: proofRef(o.proof, join(path, "proof")),
  };
}

const has = (o: Json, key: string) => o[key] !== undefined && o[key] !== null;

function finding(x: unknown, path: string): Finding {
  const o = rec(x, path);
  const kind = pick(KINDS, o.kind, join(path, "kind"));
  // The body is the one `kind` names, and only that one.
  const bodies = (
    ["insight", "change", "decision", "lead", "emerging"] as const
  ).filter((k) => has(o, k));
  if (bodies.length !== 1 || bodies[0] !== kind)
    return bad(join(path, kind), "invalid", `is not the one body, a ${kind}'s`);
  const b = base(o, path);
  if (b.status.kind === "dismissed" && kind === "lead" && !b.status.reason)
    return bad(
      join(path, "dismissReason"),
      "missing",
      "is missing from a dismissed lead",
    );
  const bp = join(path, kind),
    body = rec(o[kind], bp);
  switch (kind) {
    case "insight":
      return {
        kind,
        base: b,
        claims: strings(body.claims, join(bp, "claims")),
      };
    case "change":
      return {
        kind,
        base: b,
        before: need(body, "before", bp),
        after: need(body, "after", bp),
        dir: pick(DIRECTIONS, body.dir, join(bp, "dir")),
        claims: strings(body.claims, join(bp, "claims")),
      };
    case "decision": {
      const options = list(
        body.options,
        join(bp, "options"),
        (v, p): Option => {
          const op = rec(v, p);
          return {
            id: need(op, "id", p),
            label: text(op, "label", p),
            servesGoalId: maybe(op, "servesGoalId", p),
            cost: text(op, "cost", p),
            doNothing: flag(op, "doNothing", p),
          };
        },
      );
      if (
        options.length < 2 ||
        options.length > 4 ||
        options.filter((v) => v.doNothing).length !== 1 ||
        new Set(options.map((v) => v.id)).size !== options.length
      )
        bad(
          join(bp, "options"),
          "invalid",
          "isn't two to four options, one of them do nothing",
        );
      const restsOn = strings(body.restsOn, join(bp, "restsOn"));
      if (!restsOn.length) bad(join(bp, "restsOn"), "missing", "is empty");
      return {
        kind,
        base: b,
        action: {
          kind: pick(ACTIONS, body.action, join(bp, "action")),
          targets: list(body.actionTargets, join(bp, "actionTargets"), entity),
        },
        options,
        goalId: need(body, "goalId", bp),
        restsOn,
        flips: list(body.flips, join(bp, "flips"), flip),
        tradeoff: text(body, "tradeoff", bp),
      };
    }
    case "lead": {
      const match = strings(body.match, join(bp, "match")),
        gap = strings(body.gap, join(bp, "gap"));
      if (!match.length || !gap.length)
        bad(bp, "invalid", "has no match or no gap");
      return {
        kind,
        base: b,
        goalId: need(body, "goalId", bp),
        subject: entity(body.subject, join(bp, "subject")),
        criteriaRev: count(body, "criteriaRev", bp),
        alt: count(body, "alt", bp),
        match,
        gap,
        success: maybe(body, "success", bp),
      };
    }
    case "emerging":
      return {
        kind,
        base: b,
        since:
          dayOf(body, "since", bp) ??
          bad(join(bp, "since"), "missing", "is missing"),
        loads: count(body, "loads", bp),
        dir: pick(DIRECTIONS, body.dir, join(bp, "dir")),
        claims: strings(body.claims, join(bp, "claims")),
      };
  }
}

/** A finding as Get, Accept, Acknowledge, Dismiss or Restore answers (`{ finding }`). */
export function parseFindingResponse(x: unknown): Parsed<Finding> {
  return parsing(() => finding(rec(x, "").finding, "finding"));
}
/** A restore of a lead answers no finding: its pass finds it again. */
export function parseRestoreResponse(x: unknown): Parsed<Finding | undefined> {
  return parsing(() => {
    const o = rec(x ?? {}, "");
    return has(o, "finding") ? finding(o.finding, "finding") : undefined;
  });
}

/** What :check answers: the finding after a re-read, whether every claim holds and what moved in words. */
export type Check = { finding: Finding; holds: boolean; changes: Segment[] };
export function parseCheckResponse(x: unknown): Parsed<Check> {
  return parsing(() => {
    const o = rec(x, "");
    return {
      finding: finding(o.finding, "finding"),
      holds: flag(o, "holds", ""),
      changes: segments(o.changes, "changes"),
    };
  });
}

// ---------------------------------------------------------------- runs

/** What the swarm and measures did in a run; counts and coverage are for owners, admins and full-grant viewers. */
export type Run = {
  id: string;
  loadId: string;
  versionId: string;
  askedOn?: string;
  reason: RunReason;
  status: RunStatus;
  agent: AgentState;
  // Why the swarm paused or skipped, in words.
  agentReason: string;
  skipped: SkipCode[];
  startedAt?: string;
  finishedAt?: string;
  counts?: Record<string, number>;
  coverage?: { skipped: Partial<Record<SkipCode, number>> };
  helixRequests?: number;
  usdMicros?: number;
};

function jsonObject(o: Json, key: string, path: string): Json | undefined {
  const s = maybe(o, key, path);
  return s === undefined
    ? undefined
    : rec(jsonOf(s, join(path, key)), join(path, key));
}
function run(x: unknown, path: string): Run {
  const o = rec(x, path);
  const counts = jsonObject(o, "countsJson", path),
    coverage = jsonObject(o, "coverageJson", path);
  const skipped = rec(
    coverage?.skipped ?? {},
    join(path, "coverageJson.skipped"),
  );
  return {
    id: need(o, "id", path),
    loadId: text(o, "loadId", path),
    versionId: text(o, "versionId", path),
    askedOn: dayOf(o, "askedOn", path),
    reason: pick(RUN_REASONS, o.reason, join(path, "reason")),
    status: pick(RUN_STATUSES, o.status, join(path, "status")),
    agent: pick(AGENT_STATES, o.agent, join(path, "agent")),
    agentReason: text(o, "agentReason", path),
    skipped: list(o.skipped, join(path, "skipped"), skipCode),
    startedAt: when(o, "startedAt", path),
    finishedAt: when(o, "finishedAt", path),
    counts:
      counts &&
      Object.fromEntries(
        Object.entries(counts).map(([k, v]) => [
          k,
          typeof v === "number" && Number.isFinite(v)
            ? v
            : bad(
                join(path, `countsJson.${k}`),
                "wrong_type",
                "is not a number",
              ),
        ]),
      ),
    coverage: coverage && {
      skipped: Object.fromEntries(
        Object.entries(skipped).map(([k, v]) => [
          skipCode(k, join(path, "coverageJson.skipped")),
          typeof v === "number" && Number.isInteger(v) && v >= 0
            ? v
            : bad(
                join(path, `coverageJson.skipped.${k}`),
                "wrong_type",
                "is not a count",
              ),
        ]),
      ),
    },
    helixRequests: maybeCount(o, "helixRequests", path),
    usdMicros: maybeCount(o, "usdMicros", path),
  };
}

export type FindingsPage = {
  findings: Finding[];
  nextPageToken: string;
  latestRun?: Run;
  // Whether findings run here and for this workspace (the switches).
  enabled: boolean;
};
/** GET .../findings. */
export function parseFindingsPage(x: unknown): Parsed<FindingsPage> {
  return parsing(() => {
    const o = rec(x, "");
    const enabled = o.enabled;
    if (enabled !== undefined && typeof enabled !== "boolean")
      bad("enabled", "wrong_type", "is not true or false");
    return {
      findings: list(o.findings, "findings", finding),
      nextPageToken: text(o, "nextPageToken", ""),
      latestRun: has(o, "latestRun")
        ? run(o.latestRun, "latestRun")
        : undefined,
      enabled: enabled === true,
    };
  });
}

/** Open findings of one kind and tab, with how many are new. */
export type Count = {
  kind: FindingKind;
  tab: FindingTab;
  open: number;
  new: number;
};
export type Summary = { ontologyId: string; counts: Count[]; running: boolean };
/** GET /findings-summary. */
export function parseSummary(x: unknown): Parsed<Summary[]> {
  return parsing(() =>
    list(rec(x, "").ontologies, "ontologies", (v, p) => {
      const o = rec(v, p);
      return {
        ontologyId: need(o, "ontologyId", p),
        counts: list(o.counts, join(p, "counts"), (c, cp): Count => {
          const r = rec(c, cp);
          const open = count(r, "open", cp),
            fresh = count(r, "new", cp);
          if (fresh > open)
            bad(cp, "invalid", "has more new findings than open ones");
          return {
            kind: pick(KINDS, r.kind, join(cp, "kind")),
            tab: pick(TABS, r.tab, join(cp, "tab")),
            open,
            new: fresh,
          };
        }),
        running: flag(o, "running", p),
      };
    }),
  );
}

// ---------------------------------------------------------------- goals and hunts

export type Sample = { type: string; id: string; name: string };
const sample = (x: unknown, p: string): Sample => {
  const o = rec(x, p);
  return {
    type: need(o, "type", p),
    id: text(o, "id", p),
    name: text(o, "name", p),
  };
};
/** One criterion of a hunt in words, a line of segments (the chips read from a dry run). */
export type HuntWords = { name: string; role: HuntRole; segments: Segment[] };
const huntWords = (x: unknown, p: string): HuntWords => {
  const o = rec(x, p),
    role = text(o, "role", p);
  return {
    name: text(o, "name", p),
    role:
      HUNT_ROLES.find((r) => r === role) ??
      bad(
        join(p, "role"),
        "unknown_value",
        `${JSON.stringify(role)} isn't a criterion's role`,
      ),
    segments: segments(o.segments, join(p, "segments")),
  };
};
export type CriterionCount = {
  name: string;
  count: number;
  // The source that fills it was unfilled: its count means nothing.
  unfilled: boolean;
  // The dry run's read budget ran out: the count is unknown, not zero.
  unread: boolean;
  samples: Sample[];
};
const criterionCount = (x: unknown, p: string): CriterionCount => {
  const o = rec(x, p);
  return {
    name: text(o, "name", p),
    count: count(o, "count", p),
    unfilled: flag(o, "unfilled", p),
    unread: flag(o, "unread", p),
    samples: list(o.samples, join(p, "samples"), sample),
  };
};

export type HuntLast = {
  outcome: HuntOutcome;
  // Owners, admins and full-grant viewers only: the pass reached `reached` of `of` anchor rows.
  reached?: number;
  of?: number;
  // The share (0..1) of subjects passing Match and an anchor that have any success row.
  successCoverage?: number;
  at?: string;
};
export type Variant = {
  variant: string;
  baseRev: number;
  why: VariantWhy;
  words: Segment[];
  newSubjects: number;
  samples: Sample[];
  criteriaJson: string;
};
export type GoalKind =
  | { kind: "unmeasured" }
  | {
      kind: "metric";
      // The typed query, JSON text.
      query: string;
      pointer: "/count" | "/value";
      target?: { value: string; direction: GoalDirection; by?: string };
    }
  | {
      kind: "hunt";
      // Unset for a partial grantee who can't see the criteria; then `words` is empty.
      criteriaJson?: string;
      words: HuntWords[];
      rev: number;
      last?: HuntLast;
      // Owners and admins only.
      variants: Variant[];
      nextHuntAt?: string;
    };
export type Goal = {
  id: string;
  ontologyId: string;
  // Untrusted.
  text: string;
  archived: boolean;
  // Owners, admins and full-grant viewers only.
  watching?: number;
  createdByUserId: string;
  createdAt?: string;
  updatedAt?: string;
} & GoalKind;

function goal(x: unknown, path: string): Goal {
  const o = rec(x, path);
  const common = {
    id: need(o, "id", path),
    ontologyId: need(o, "ontologyId", path),
    text: text(o, "text", path),
    archived: flag(o, "archived", path),
    watching: maybeCount(o, "watching", path),
    createdByUserId: text(o, "createdByUserId", path),
    createdAt: when(o, "createdAt", path),
    updatedAt: when(o, "updatedAt", path),
  };
  if (has(o, "metric") && has(o, "hunt"))
    return bad(path, "invalid", "is both a metric and a hunt");
  if (has(o, "metric")) {
    const mp = join(path, "metric"),
      m = rec(o.metric, mp),
      query = need(m, "queryJson", mp);
    rec(jsonOf(query, join(mp, "queryJson")), join(mp, "queryJson"));
    const pointer = text(m, "pointer", mp);
    if (pointer !== "/count" && pointer !== "/value")
      bad(
        join(mp, "pointer"),
        "unknown_value",
        `${JSON.stringify(pointer)} isn't /count or /value`,
      );
    const t = has(m, "target") ? rec(m.target, join(mp, "target")) : undefined;
    const value = t && need(t, "value", join(mp, "target"));
    if (value && !/^-?\d+(\.\d+)?$/.test(value))
      bad(join(mp, "target.value"), "invalid", "is not a decimal");
    return {
      ...common,
      kind: "metric",
      query,
      pointer: pointer as "/count" | "/value",
      target:
        t && value
          ? {
              value,
              direction: pick(
                GOAL_DIRECTIONS,
                t.direction,
                join(mp, "target.direction"),
              ),
              by: dayOf(t, "by", join(mp, "target")),
            }
          : undefined,
    };
  }
  if (has(o, "hunt")) {
    const hp = join(path, "hunt"),
      h = rec(o.hunt, hp);
    const last = has(h, "last") ? rec(h.last, join(hp, "last")) : undefined;
    const lp = join(hp, "last");
    const coverage = last?.successCoverage;
    if (
      coverage !== undefined &&
      !(typeof coverage === "number" && coverage >= 0 && coverage <= 1)
    )
      bad(join(lp, "successCoverage"), "invalid", "is not between 0 and 1");
    const criteriaJson = maybe(h, "criteriaJson", hp);
    if (criteriaJson !== undefined)
      rec(
        jsonOf(criteriaJson, join(hp, "criteriaJson")),
        join(hp, "criteriaJson"),
      );
    const words = list(h.words, join(hp, "words"), huntWords);
    if (criteriaJson === undefined && words.length)
      bad(join(hp, "words"), "invalid", "are there without the criteria");
    return {
      ...common,
      kind: "hunt",
      criteriaJson,
      words,
      rev: count(h, "rev", hp),
      last: last && {
        outcome: pick(HUNT_OUTCOMES, last.outcome, join(lp, "outcome")),
        reached: maybeCount(last, "reached", lp),
        of: maybeCount(last, "of", lp),
        successCoverage: coverage as number | undefined,
        at: when(last, "at", lp),
      },
      variants: list(h.variants, join(hp, "variants"), (v, p): Variant => {
        const vo = rec(v, p);
        return {
          variant: need(vo, "variant", p),
          baseRev: count(vo, "baseRev", p),
          why: pick(VARIANT_WHYS, vo.why, join(p, "why")),
          words: segments(vo.words, join(p, "words")),
          newSubjects: count(vo, "newSubjects", p),
          samples: list(vo.samples, join(p, "samples"), sample),
          criteriaJson: need(vo, "criteriaJson", p),
        };
      }),
      nextHuntAt: when(h, "nextHuntAt", hp),
    };
  }
  return { ...common, kind: "unmeasured" };
}

/** GET .../goals. */
export function parseGoals(x: unknown): Parsed<Goal[]> {
  return parsing(() => list(rec(x, "").goals, "goals", goal));
}
/** A goal as Create, Update and Archive answer. */
export function parseGoalResponse(x: unknown): Parsed<Goal> {
  return parsing(() => goal(rec(x, "").goal, "goal"));
}

/** A hunt drafted by the model (checked, dry-run) or why it couldn't be. */
export type Draft =
  | {
      kind: "draft";
      criteriaJson: string;
      words: HuntWords[];
      counts: CriterionCount[];
      warnings: string[];
      usdMicros: number;
    }
  | { kind: "cannot"; why: HuntCannot };
export function parseDraft(x: unknown): Parsed<Draft> {
  return parsing(() => {
    const o = rec(x, "");
    const draft = has(o, "draft"),
      cannot = has(o, "cannot");
    if (draft === cannot)
      return bad("", "invalid", "is neither a draft nor a refusal, or both");
    if (cannot)
      return { kind: "cannot", why: pick(CANNOTS, o.cannot, "cannot") };
    const d = rec(o.draft, "draft");
    return {
      kind: "draft",
      criteriaJson: need(d, "criteriaJson", "draft"),
      words: list(d.words, "draft.words", huntWords),
      counts: list(d.counts, "draft.counts", criterionCount),
      warnings: strings(d.warnings, "draft.warnings"),
      usdMicros: count(d, "usdMicros", "draft"),
    };
  });
}

/** A dry run of criteria: each in words, with its count and named samples. */
export type DryRun = {
  words: HuntWords[];
  counts: CriterionCount[];
  warnings: string[];
};
export function parseDryRun(x: unknown): Parsed<DryRun> {
  return parsing(() => {
    const o = rec(x, "");
    return {
      words: list(o.words, "words", huntWords),
      counts: list(o.counts, "counts", criterionCount),
      warnings: strings(o.warnings, "warnings"),
    };
  });
}

// ---------------------------------------------------------------- settings

export type Settings = {
  enabled: boolean;
  agentEnabled: boolean;
  // Unset for the host's default.
  monthlyUsdMicros?: number;
  mutedFamilies: Family[];
  effectiveMonthlyUsdMicros: number;
  spentUsdMicros: number;
  // Whether the build's AI provider can run the swarm; insights, changes and leads still work.
  agentAvailable: boolean;
  agentUnavailableReason: string;
};
/** GET and PATCH /findings-settings. */
export function parseSettings(x: unknown): Parsed<Settings> {
  return parsing(() => {
    const o = rec(rec(x, "").settings, "settings");
    return {
      enabled: flag(o, "enabled", "settings"),
      agentEnabled: flag(o, "agentEnabled", "settings"),
      monthlyUsdMicros: maybeCount(o, "monthlyUsdMicros", "settings"),
      mutedFamilies: list(o.mutedFamilies, "settings.mutedFamilies", (v, p) =>
        pick(FAMILIES, v, p),
      ),
      effectiveMonthlyUsdMicros: count(
        o,
        "effectiveMonthlyUsdMicros",
        "settings",
      ),
      spentUsdMicros: count(o, "spentUsdMicros", "settings"),
      agentAvailable: flag(o, "agentAvailable", "settings"),
      agentUnavailableReason: text(o, "agentUnavailableReason", "settings"),
    };
  });
}

// ---------------------------------------------------------------- reading a proof

/** The numbers a proof's answers hold, for the arithmetic the site shows (a margin). */
const numberAt = (proof: Proof, e: string, p: string): number | undefined => {
  const v = proof.evidence.find((x) => x.id === e)?.resolved.get(p);
  return v?.k === "num" ? Number(v.v) : undefined;
};

/**
 * An operand's number from the proof's recorded answers, for the arithmetic
 * kinds; undefined for a date, a series statistic or anything it can't
 * compute (the engine's evaluation is the check, this only shows).
 *
 * @example
 * // A margin of 412 over a bar of 100:
 * evalOperand({ k: "diff", a: { k: "ref", e: "e1", p: "/n" }, b: { k: "const", name: "bar", v: { k: "num", v: "100" } } }, proof); // 312
 */
export function evalOperand(o: Operand, proof: Proof): number | undefined {
  const two = (a: Operand, b: Operand) =>
    [evalOperand(a, proof), evalOperand(b, proof)] as const;
  let n: number | undefined;
  switch (o.k) {
    case "ref":
      n = numberAt(proof, o.e, o.p);
      break;
    case "const":
      n = o.v?.k === "num" ? Number(o.v.v) : undefined;
      break;
    case "ratio": {
      const [a, b] = two(o.a, o.b);
      n = a !== undefined && b ? a / b : undefined;
      break;
    }
    case "diff": {
      const [a, b] = two(o.a, o.b);
      n = a !== undefined && b !== undefined ? a - b : undefined;
      break;
    }
    case "mul": {
      const [a, b] = two(o.a, o.b);
      n = a !== undefined && b !== undefined ? a * b : undefined;
      break;
    }
    case "max": {
      const [a, b] = two(o.a, o.b);
      n = a !== undefined && b !== undefined ? Math.max(a, b) : undefined;
      break;
    }
    case "abs": {
      const a = evalOperand(o.a, proof);
      n = a === undefined ? undefined : Math.abs(a);
      break;
    }
    case "sqrt": {
      const a = evalOperand(o.a, proof);
      n = a === undefined || a < 0 ? undefined : Math.sqrt(a);
      break;
    }
    case "sum": {
      const parts = o.of.map((x) => evalOperand(x, proof));
      n = parts.every((x) => x !== undefined)
        ? parts.reduce<number>((t, x) => t + x!, 0)
        : undefined;
      break;
    }
    default:
      n = undefined;
  }
  return n !== undefined && Number.isFinite(n) ? n : undefined;
}

/** What an impact read answers: the constraints a removal opens or resolves, and the predicates it gains or loses. */
export type Impact = {
  opened: string[];
  resolved: string[];
  gained: string[];
  lost: string[];
};
/**
 * An `impact` read's answer, or undefined when it isn't one.
 *
 * @example
 * parseImpact({ kind: "impact", lost: [{ pred: "derived:exposed" }] })?.lost; // ["derived:exposed"]
 * parseImpact({ kind: "query" }); // undefined
 */
export function parseImpact(answer: unknown): Impact | undefined {
  if (!isRecord(answer) || answer.kind !== "impact") return undefined;
  const names = (x: unknown): string[] | undefined =>
    x === undefined
      ? []
      : Array.isArray(x) &&
          x.every((v) => typeof v === "string" && v.length > 0)
        ? (x as string[])
        : undefined;
  const preds = (x: unknown): string[] | undefined =>
    x === undefined
      ? []
      : Array.isArray(x) &&
          x.every((v) => isRecord(v) && typeof v.pred === "string")
        ? x.map((v: { pred: string }) => v.pred)
        : undefined;
  const opened = names(answer.opened),
    resolved = names(answer.resolved),
    gained = preds(answer.gained),
    lost = preds(answer.lost);
  return opened && resolved && gained && lost
    ? { opened, resolved, gained, lost }
    : undefined;
}

/**
 * A `violations` read's answer in a line: how many breaks it counted, of
 * which constraint (none named: of any).
 *
 * @example
 * violationsSummary({ read: { violations: { constraint: "c" } }, answer: { kind: "violations", total: 40 } }); // { constraint: "c", total: 40 }
 */
export function violationsSummary(
  ev: Pick<Evidence, "read" | "answer">,
): { constraint?: string; total: number } | undefined {
  const asked = ev.read.violations,
    a = ev.answer;
  if (!isRecord(asked) || !isRecord(a) || a.kind !== "violations")
    return undefined;
  return typeof a.total === "number" &&
    Number.isInteger(a.total) &&
    a.total >= 0
    ? {
        constraint:
          typeof asked.constraint === "string" && asked.constraint
            ? asked.constraint
            : undefined,
        total: a.total,
      }
    : undefined;
}

/** Evidence of the claims `ids` read, each once, in the proof's order. */
export function claimEvidence(
  proof: Proof,
  ids: readonly string[],
): Evidence[] {
  const refs = new Set(
    proof.claims.filter((c) => ids.includes(c.id)).flatMap((c) => c.refs),
  );
  return proof.evidence.filter((e) => refs.has(e.id));
}

/** A read's answer as Ask draws it: the query and its output. */
export type ReadVisual = {
  query: OntologyQuery;
  output: QueryOutput;
  title: string;
  // The `kind` hint of the drawing, left to the output's shape unless it is a line.
  kind?: "line";
};

/**
 * A recorded query read as AskVisual draws an answer (`query` and `output`):
 * undefined when the read isn't a typed query or its answer isn't a query's.
 *
 * @example
 * fromReadAnswer({ read: { query: { start: { type: "Invoice" }, return: { count: {} } } }, answer: { kind: "query", result: { kind: "count", count: 3 } } }).output; // { kind: "count", count: 3 }
 */
export function fromReadAnswer(
  ev: Pick<Evidence, "read" | "answer">,
): ReadVisual | undefined {
  const query = parseQuery(ev.read.query),
    a = ev.answer;
  const output =
    isRecord(a) && a.kind === "query" ? parseOutput(a.result) : undefined;
  return query && output ? { query, output, title: "" } : undefined;
}

const DAY_ONLY = /^\d{4}-\d{2}-\d{2}$/;
/**
 * A History evidence (a stored series' points, day by day) as a line: the
 * series' mean per day, drawn as Ask draws a dated aggregate. Undefined when
 * the answer isn't a series' with at least one point.
 *
 * @example
 * fromHistory({ answer: { kind: "history", series: "s", points: [{ day: "2026-09-01", n: 40, mean: 12 }] } })?.kind; // "line"
 */
export function fromHistory(
  ev: Pick<Evidence, "answer">,
): ReadVisual | undefined {
  const a = ev.answer;
  if (!isRecord(a) || a.kind !== "history" || !Array.isArray(a.points))
    return undefined;
  const points: { day: string; n: number; mean: number }[] = [];
  for (const p of a.points) {
    if (
      !isRecord(p) ||
      typeof p.day !== "string" ||
      !DAY_ONLY.test(p.day) ||
      typeof p.mean !== "number" ||
      !Number.isFinite(p.mean) ||
      typeof p.n !== "number"
    )
      return undefined;
    points.push({ day: p.day, n: p.n, mean: p.mean });
  }
  if (!points.length) return undefined;
  return {
    query: {
      start: { type: "Series" },
      return: {
        aggregate: {
          fn: "avg",
          at: 0,
          prop: "mean",
          group_by: { at: 0, prop: "day" },
        },
      },
    },
    output: {
      kind: "grouped_aggregate",
      groups: points.map((p) => ({
        value: p.day,
        aggregate: p.mean,
        values: p.n,
      })),
      total_groups: points.length,
    },
    title: "Over the loads",
    kind: "line",
  };
}

/** Where an evidence's answer was read, in words. */
export function readAtText(at: ReadAt): string {
  switch (at.k) {
    case "live":
      return `Read on ${at.askedOn}`;
    case "recorded":
      return `As recorded ${at.askedOn}`;
    case "history":
      return `History from ${at.from} to ${at.to}`;
  }
}

/** A number as a page writes it: in full to two places, no trailing zeros. */
export const numberText = (n: number) =>
  new Intl.NumberFormat("en-US", { maximumFractionDigits: 2 }).format(n);

/** A comparison claim in numbers from the recorded answers, when they compute: "412 > 100". */
export function compareText(c: Claim & { kind: "compare" }, proof: Proof) {
  const l = evalOperand(c.l, proof),
    r = evalOperand(c.r, proof);
  return l !== undefined && r !== undefined
    ? `${numberText(l)} ${c.op} ${numberText(r)}`
    : undefined;
}

// ---------------------------------------------------------------- words and labels

/** Words as plain text: each value as it displays. */
export const segmentsText = (segs: readonly Segment[]) =>
  segs.map((s) => ("text" in s ? s.text : s.value)).join("");
/** A finding in a line, for lists and the palette. */
export const findingTitle = (f: Finding) => segmentsText(f.base.segments);

export const KIND_LABELS: Record<FindingKind, string> = {
  insight: "Insight",
  change: "Change",
  decision: "Decision",
  lead: "Lead",
  emerging: "Emerging",
};
export const TAB_LABELS: Record<FindingTab, string> = {
  decisions: "Decisions",
  health: "Data health",
  leads: "Leads",
};
export const ACTION_LABELS: Record<ActionKind, string> = {
  investigate: "Investigate",
  contact: "Contact",
  prioritize: "Prioritize",
  fix: "Fix",
  stop: "Stop",
};

/** Where the sidebar lists a finding. */
export type Group = "new" | "kept" | "stale" | "dismissed";
export const GROUPS: readonly Group[] = ["new", "kept", "stale", "dismissed"];
export const GROUP_LABELS: Record<Group, string> = {
  new: "New",
  kept: "Kept",
  stale: "No longer holds",
  dismissed: "Dismissed",
};
export const groupOf = (s: Status): Group =>
  s.kind === "new"
    ? "new"
    : s.kind === "stale"
      ? "stale"
      : s.kind === "dismissed"
        ? "dismissed"
        : "kept";
/** The findings by group, each in the order the API gave (best first). */
export function groupFindings(
  findings: readonly Finding[],
): Record<Group, Finding[]> {
  const out: Record<Group, Finding[]> = {
    new: [],
    kept: [],
    stale: [],
    dismissed: [],
  };
  for (const f of findings) out[groupOf(f.base.status)].push(f);
  return out;
}

/** The statuses a list reads: Dismissed ones only when asked for. */
export const OPEN_STATUSES: readonly StatusKind[] = [
  "new",
  "acknowledged",
  "accepted",
  "stale",
];
export const ALL_STATUSES: readonly StatusKind[] = [
  ...OPEN_STATUSES,
  "dismissed",
];

/** Where a finding stands, in a word: a lead acknowledged is "Following up", one that went stale as acted on, "Acted on". */
export function statusLabel(f: Finding): string {
  const s = f.base.status;
  switch (s.kind) {
    case "new":
      return "New";
    case "acknowledged":
      return f.kind === "lead" ? "Following up" : "Acknowledged";
    case "accepted":
      return "Accepted";
    case "dismissed":
      return "Dismissed";
    case "stale":
      return s.reason === "acted" ? "Acted on" : "No longer holds";
  }
}

export const STALE_TEXT: Record<StaleReason, string> = {
  not_refound: "It wasn’t found again when its data was measured.",
  not_measurable: "Its measure is no longer available in this version.",
  not_rechecked: "It hasn’t been measured for a week.",
  data_changed: "A claim it rests on stopped holding.",
  time_passed: "It held as of a day that has passed.",
  schema_gone: "Data it reads was removed from the ontology.",
  unreadable: "It couldn’t be read three times in a row.",
  flipped: "Something its decision rests on flipped.",
  crowded_out: "Findings that rank higher took its place.",
  goal_changed: "Its goal’s criteria changed.",
  goal_archived: "Its goal was archived.",
  subject_gone: "Its subject left the load.",
  acted: "Its gap stopped holding while it still fits: it was acted on.",
};

/** The tags a finding wears (the model's words are tagged as the model's). */
export function findingTags(f: Finding): { id: string; label: string }[] {
  const b = f.base;
  return [
    ...(b.origin === "agent"
      ? [{ id: "model", label: "Written by the model" }]
      : []),
    ...(b.challenge === "survived"
      ? [{ id: "survived", label: "Survived a challenge" }]
      : b.challenge === "unchallenged"
        ? [{ id: "unchallenged", label: "Not challenged" }]
        : b.challenge === "challenged"
          ? [{ id: "challenged", label: "Challenged" }]
          : []),
  ];
}
export const MODEL_JUDGEMENT = "Model’s judgement, not proven";

/** The reasons a lead may be dismissed with, as the picker lists them. */
export const LEAD_DISMISSALS: readonly {
  reason: DismissReason;
  label: string;
  hint: string;
}[] = [
  {
    reason: "not_a_fit",
    label: "Not a fit",
    hint: "It comes back only if you restore it.",
  },
  {
    reason: "already_handled",
    label: "Already handled",
    hint: "It comes back if a later success appears, such as a new round.",
  },
  {
    reason: "wrong_match",
    label: "Wrong match",
    hint: "The criteria matched what they shouldn’t. It counts into Data health.",
  },
];

// ---------------------------------------------------------------- what a page says

/** Why a list is empty, or what is wrong with the run behind it. */
export type Emptiness =
  | { kind: "off" }
  | { kind: "no_load" }
  | { kind: "before_first_run" }
  | { kind: "pending" }
  | { kind: "paused" }
  | { kind: "busy" }
  | { kind: "failed" }
  | { kind: "incomplete" }
  | { kind: "all_skipped" }
  | { kind: "none_here" }
  | { kind: "nothing" };

/**
 * What an empty list says: the workspace's switch off, no current load, no
 * run yet, a run in each state, every measure skipped, or nothing to decide.
 * Undefined while the list holds findings.
 *
 * @example
 * emptiness({ enabled: true, hasLoad: true, shown: 0 }); // { kind: "before_first_run" }
 * emptiness({ enabled: true, hasLoad: true, shown: 0, elsewhere: true }); // { kind: "none_here" }
 * emptiness({ enabled: false, hasLoad: true, shown: 3 }); // { kind: "off" }
 */
export function emptiness(p: {
  enabled: boolean;
  hasLoad: boolean;
  run?: Run;
  shown: number;
  // The ontology holds open findings under another tab.
  elsewhere?: boolean;
}): Emptiness | undefined {
  if (!p.enabled) return { kind: "off" };
  if (!p.hasLoad) return { kind: "no_load" };
  if (p.shown > 0) return undefined;
  if (p.elsewhere) return { kind: "none_here" };
  const run = p.run;
  if (!run) return { kind: "before_first_run" };
  switch (run.status) {
    case "running":
      return { kind: "pending" };
    case "paused":
      return { kind: "paused" };
    case "deferred":
      return { kind: "busy" };
    case "failed":
    case "stale":
      return { kind: "failed" };
    case "incomplete":
      return { kind: "incomplete" };
    case "published":
      return run.skipped.length ? { kind: "all_skipped" } : { kind: "nothing" };
  }
}

export const EMPTY_TEXT: Record<
  Emptiness["kind"],
  { title: string; text: string }
> = {
  off: {
    title: "Decisions are off",
    text: "Findings aren’t found for this workspace. An owner turns them on in Settings › Decisions.",
  },
  no_load: {
    title: "No current load yet",
    text: "Findings are found in a load of this ontology. Load its data and the first run follows.",
  },
  before_first_run: {
    title: "Nothing has run yet",
    text: "The first run starts after a load is made current. What it finds shows here.",
  },
  pending: {
    title: "A run is in progress",
    text: "Findings show here as soon as it publishes.",
  },
  paused: {
    title: "Runs are paused",
    text: "The database is starting or its queries are paused. Runs resume on their own.",
  },
  busy: {
    title: "Waiting for the database",
    text: "A load or a question is using it. The run starts when it is free.",
  },
  failed: {
    title: "The last run failed",
    text: "Nothing was published. The next run tries again.",
  },
  incomplete: {
    title: "The last run stopped at a limit",
    text: "The next run carries on from where it stopped.",
  },
  all_skipped: {
    title: "Every measure was skipped",
    text: "The last run skipped what it would have measured: types too broad for it, a spent budget, or a busy database.",
  },
  none_here: {
    title: "Nothing under this tab right now",
    text: "The ontology has findings under its other tabs.",
  },
  nothing: {
    title: "Nothing to decide right now",
    text: "The last run found nothing new. Findings that hold stay under Kept.",
  },
};

/** A note over a list that has findings, when the last run didn't finish or the model was left out. */
export function runNote(
  run: Run | undefined,
  agentAvailable: boolean | undefined,
  unavailableReason = "",
): { id: string; text: string }[] {
  if (!run) return [];
  const notes: { id: string; text: string }[] = [];
  if (run.status === "running")
    notes.push({ id: "pending", text: "A run is in progress." });
  else if (run.status === "failed" || run.status === "stale")
    notes.push({
      id: "failed",
      text: "The last run failed. These are from earlier runs.",
    });
  else if (run.status === "incomplete")
    notes.push({
      id: "incomplete",
      text: "The last run stopped at a limit and carries on next time.",
    });
  else if (run.status === "paused")
    notes.push({
      id: "paused",
      text: "Runs are paused: the database is starting or its queries are paused.",
    });
  else if (run.status === "deferred")
    notes.push({
      id: "busy",
      text: "The last run waited for the database, which a load or a question was using.",
    });
  if (run.skipped.includes("budget"))
    notes.push({
      id: "budget",
      text: "Some measures were skipped because this month’s budget is spent.",
    });
  // The model's part didn't run: paused, or skipped with a reason in words.
  if (run.agent === "paused" || (run.agent === "skipped" && run.agentReason))
    notes.push({
      id: "agent",
      text:
        agentAvailable === false
          ? `${EXCLUDED_AGENT_TEXT}${unavailableReason ? ` ${unavailableReason}` : ""}`
          : `The model’s part ${run.agent === "paused" ? "is paused" : "was skipped"}${run.agentReason ? `: ${run.agentReason}` : "."}`,
    });
  return notes;
}
export const EXCLUDED_AGENT_TEXT =
  "Decisions need an AI provider that takes several calls at once; insights still appear.";

// ---------------------------------------------------------------- the address

/**
 * What a /decisions address names: the ontology and the finding open, and the
 * view (`?tab=`, `?goal=`, `?dismissed=1`) around it.
 *
 * @example
 * decisionsLocation("/decisions/o1/ab12", "?tab=leads&goal=g1"); // { ontologyId: "o1", fingerprint: "ab12", tab: "leads", goalId: "g1", dismissed: false }
 * decisionsLocation("/ask/o1", ""); // undefined
 */
export function decisionsLocation(pathname: string, search: string) {
  const [, section, ontologyId, fingerprint] = pathname.split("/");
  if (section !== "decisions" || !ontologyId) return undefined;
  const q = new URLSearchParams(search);
  return {
    ontologyId: decodeURIComponent(ontologyId),
    fingerprint: fingerprint ? decodeURIComponent(fingerprint) : undefined,
    tab: tabOf(q.get("tab")),
    goalId: q.get("goal") || undefined,
    dismissed: q.get("dismissed") === "1",
  };
}

/** The open counts of one tab, from the summary of its ontology. */
export function tabCounts(
  summary: Summary | undefined,
  tab: FindingTab,
): { open: number; new: number } {
  return (summary?.counts ?? [])
    .filter((c) => c.tab === tab)
    .reduce((t, c) => ({ open: t.open + c.open, new: t.new + c.new }), {
      open: 0,
      new: 0,
    });
}

// ---------------------------------------------------------------- dashboards

/**
 * A spec with a tile of an evidence's typed query added, in a row of its own,
 * last, reading whichever load is current when the dashboard is opened.
 * Undefined when the dashboard holds as many tiles as it may, the title
 * isn't one the backend takes or the evidence isn't a typed query.
 *
 * @example
 * withTile({ v: 1, tiles: [], layout: { rows: [] } }, { ontologyId: "o1", evidenceId: "e1", title: "Rule breaks", query }).layout.rows; // [["f-e1"]]
 */
export function withTile(
  spec: DashboardSpec,
  t: {
    ontologyId: string;
    evidenceId: string;
    title: string;
    query: OntologyQuery;
  },
): DashboardSpec | undefined {
  const title = tileTitle(t.title);
  if (!title || spec.tiles.length >= MAX_TILES) return undefined;
  const taken = new Set(spec.tiles.map((x) => x.id));
  const stem =
    `f-${t.evidenceId.toLowerCase().replace(/[^a-z0-9_-]/g, "")}`.slice(0, 28);
  let id = stem,
    n = 2;
  while (taken.has(id)) id = `${stem}-${n++}`;
  return {
    v: 1,
    tiles: [
      ...spec.tiles,
      {
        id,
        title,
        ontology_id: t.ontologyId,
        load: { kind: "current" },
        query: t.query,
        visual: {},
      },
    ],
    layout: { rows: [...spec.layout.rows, [id]] },
  };
}

// ---------------------------------------------------------------- hunts

const OUTCOME_TEXT: Record<HuntOutcome, string> = {
  ran: "The last pass ran",
  unchanged: "Nothing had changed since the last pass, so it didn’t run again",
  no_ai:
    "The last pass ran without the model (no AI provider); the criteria still found leads",
  budget: "The model’s part stopped: this month’s budget is spent",
  paused: "The last pass was paused while the database was busy or starting",
};
/**
 * What a hunt's last pass did, in words: its outcome and, for owners, admins
 * and full-grant viewers, how many of its anchor rows it reached.
 *
 * @example
 * huntLastText({ outcome: "ran", reached: 40, of: 50 }); // "The last pass ran · reached 40 of 50"
 * huntLastText(undefined); // "It hasn’t hunted yet"
 */
export function huntLastText(last: HuntLast | undefined): string {
  if (!last) return "It hasn’t hunted yet";
  return `${OUTCOME_TEXT[last.outcome]}${
    last.reached !== undefined && last.of !== undefined
      ? ` · reached ${last.reached} of ${last.of}`
      : ""
  }`;
}
/**
 * The share of subjects that match and were reached which have any success
 * recorded, as a sentence; undefined when the pass says nothing of it (a
 * partial grantee's, or before the first).
 *
 * @example
 * coverageText({ outcome: "ran", successCoverage: 0.8 }); // "Success is recorded for 80% of the subjects that match and were reached."
 */
export function coverageText(last: HuntLast | undefined): string | undefined {
  return last?.successCoverage === undefined
    ? undefined
    : `Success is recorded for ${Math.round(last.successCoverage * 100)}% of the subjects that match and were reached.`;
}
