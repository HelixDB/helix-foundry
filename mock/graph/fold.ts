import { HelixDateTime } from "./store";

// The engine's folds over a typed query's matches (extraction's store/stated.rs
// `fold_rows`, `top_groups`, `Bucket`): several functions of a number, of a
// date's days or of two properties, by a property's value, a calendar
// bucket or the entity, with what a function left out counted as skipped.
// Pure: rules.ts hands it the matches and how to read each entity.

export type Fn = "sum" | "avg" | "min" | "max" | "count" | "var_samp";
export const FUNCTIONS: readonly Fn[] = [
  "sum",
  "avg",
  "min",
  "max",
  "count",
  "var_samp",
];
/** What a function of a date to the day may be. */
export const DAY_FUNCTIONS: readonly Fn[] = ["count", "min", "max"];

export type Grain = "month" | "quarter" | "year";
export type Bucket = { grain: Grain; from: string; to: string };
const MAX_BUCKETS: Record<Grain, number> = { month: 60, quarter: 40, year: 20 };

const day = (iso: string) => {
  const m = /^(\d{4})-(\d{2})-(\d{2})$/.exec(iso);
  if (!m) return undefined;
  const d = new Date(Date.UTC(+m[1]!, +m[2]! - 1, +m[3]!));
  return d.toISOString().slice(0, 10) === iso ? d : undefined;
};

const aligned = (grain: Grain, d: Date) =>
  d.getUTCDate() === 1 &&
  (grain === "month" ||
    (grain === "quarter" && d.getUTCMonth() % 3 === 0) ||
    (grain === "year" && d.getUTCMonth() === 0));

/** How many buckets a range holds, or why it is refused (Bucket::new's words). */
export function bucketsOf(b: Bucket): number | string {
  const from = day(b.from),
    to = day(b.to);
  if (!from || !to) return "a bucket's `from` and `to` are days, YYYY-MM-DD";
  const rule = {
    month: "",
    quarter: " of January, April, July or October",
    year: " of January",
  }[b.grain];
  for (const d of [b.from, b.to])
    if (!aligned(b.grain, day(d)!))
      return `\`${d}\` is not the first day of a ${b.grain} (a ${b.grain} starts on the 1st${rule})`;
  if (to <= from) return "`to` must be after `from`";
  const months =
    (to.getUTCFullYear() - from.getUTCFullYear()) * 12 +
    to.getUTCMonth() -
    from.getUTCMonth();
  const n = Math.floor(months / { month: 1, quarter: 3, year: 12 }[b.grain]);
  return n > MAX_BUCKETS[b.grain]
    ? `${n} buckets, more than the ${MAX_BUCKETS[b.grain]} a ${b.grain} series may have`
    : n;
}

/**
 * The label of the bucket a date or datetime value is in (`2026-03`,
 * `2026-Q1`, `2026`; `before` ahead of `from`); null for one at or after `to`,
 * a date that isn't to the day, or any other value.
 */
export function bucketLabel(b: Bucket, value: unknown): string | null {
  const text =
    typeof value === "string"
      ? value
      : value && typeof (value as { toJSON?: unknown }).toJSON === "function"
        ? String((value as { toJSON: () => unknown }).toJSON()).slice(0, 10)
        : "";
  if (!day(text) || (typeof value === "string" && value.length !== 10))
    return null;
  if (text < b.from) return "before";
  if (text >= b.to) return null;
  const [y, m] = [text.slice(0, 4), +text.slice(5, 7)];
  return b.grain === "year"
    ? y
    : b.grain === "quarter"
      ? `${y}-Q${Math.floor((m - 1) / 3) + 1}`
      : text.slice(0, 7);
}

/** Welford's sample variance, in order, as Helix's; none over fewer than two. */
function varSamp(values: number[]): number | null {
  if (values.length < 2) return null;
  let mean = 0,
    m2 = 0;
  values.forEach((x, k) => {
    const delta = x - mean;
    mean += delta / (k + 1);
    m2 += delta * (x - mean);
  });
  return m2 / (values.length - 1);
}

/** One function of numbers: the engine's `aggregate`; null where it has no value. */
export function aggregate(fn: Fn, values: number[]): number | null {
  const sum = values.reduce((a, b) => a + b, 0);
  switch (fn) {
    case "sum":
      return sum;
    case "avg":
      return values.length ? sum / values.length : null;
    case "min":
      return values.length ? Math.min(...values) : null;
    case "max":
      return values.length ? Math.max(...values) : null;
    case "count":
      return values.length;
    case "var_samp":
      return varSamp(values);
  }
}

/** What an entity gives a fold: nothing counted, a skip, or its number or day. */
export type Taken =
  | { none: true }
  | { skipped: true }
  | { number: number }
  | { day: string }
  | { present: true };

export type Folded = number | string | null;
export type FoldRow = { results: Folded[]; values: number; skipped: number };
export type GroupKey =
  | { k: "value"; v: unknown }
  | { k: "bucket"; label: string }
  | { k: "entity"; ref: { type: string; id: string } }
  | { k: "none" };
export type FoldGroup = { key: GroupKey; row: FoldRow };

/**
 * The fold over `entities` (each once): `take` reads one, and a `skipped`
 * one is counted apart (a computed number or a day it has none of).
 * `Of::Entities` counts them all, which `{ present: true }` stands for.
 */
export function foldRow(
  entities: Iterable<number>,
  fns: readonly Fn[],
  take: (id: number) => Taken,
  of: "number" | "day" | "count",
): FoldRow {
  let values = 0,
    skipped = 0;
  const numbers: number[] = [],
    days: string[] = [];
  for (const id of entities) {
    const t = take(id);
    if ("none" in t) continue;
    if ("skipped" in t) {
      skipped += 1;
      continue;
    }
    values += 1;
    if ("number" in t) numbers.push(t.number);
    if ("day" in t) days.push(t.day);
  }
  const results = fns.map((fn): Folded => {
    if (fn === "count") return values;
    if (of === "day")
      return !days.length || (fn !== "min" && fn !== "max")
        ? null
        : days.reduce((a, b) => (a < b === (fn === "min") ? a : b));
    return of === "number" ? aggregate(fn, numbers) : null;
  });
  return { results, values, skipped };
}

export type Grouping = {
  // The key of the entity at the grouped position: none (undefined) when it is in no bucket.
  key: (id: number) => GroupKey | undefined;
};

/** Orders group keys: values by their text, the absent last. */
const keyOrder = (a: GroupKey, b: GroupKey): number => {
  if (a.k === "none") return b.k === "none" ? 0 : 1;
  if (b.k === "none") return -1;
  const text = (k: GroupKey) =>
    k.k === "value"
      ? String(k.v)
      : k.k === "bucket"
        ? k.label
        : k.k === "entity"
          ? `${k.ref.type}\u0000${k.ref.id}`
          : "";
  const x = text(a),
    y = text(b);
  return x < y ? -1 : x > y ? 1 : 0;
};

/**
 * The folds of the matches `paths` (a node per position): over the entities
 * at `at`, and by group when `grouping` gives each match's key at `groupAt`.
 * Groups are ranked by the first function's result, greatest first, the
 * absent last, then by key, and cut to `limit`.
 */
export function fold(
  paths: { nodes: number[] }[],
  at: number,
  fns: readonly Fn[],
  take: (id: number) => Taken,
  of: "number" | "day" | "count",
  grouping?: { at: number; key: Grouping["key"]; limit: number },
) {
  const total = foldRow(new Set(paths.map((p) => p.nodes[at]!)), fns, take, of);
  if (!grouping) return { total, groups: [], totalGroups: 0, unkeyed: 0 };
  const members = new Map<string, { key: GroupKey; ids: Set<number> }>();
  const unkeyed = new Set<number>();
  for (const p of paths) {
    const key = grouping.key(p.nodes[grouping.at]!);
    const entity = p.nodes[at]!;
    if (!key) {
      unkeyed.add(entity);
      continue;
    }
    const id = JSON.stringify(key);
    const g = members.get(id) ?? { key, ids: new Set<number>() };
    g.ids.add(entity);
    members.set(id, g);
  }
  const groups: FoldGroup[] = [...members.values()].map((g) => ({
    key: g.key,
    row: foldRow(g.ids, fns, take, of),
  }));
  groups.sort((a, b) => {
    const x = a.row.results[0],
      y = b.row.results[0];
    if (x !== null && y !== null && x !== y)
      return typeof x === "number" && typeof y === "number"
        ? y - x
        : String(y).localeCompare(String(x));
    if ((x === null) !== (y === null)) return x === null ? 1 : -1;
    return keyOrder(a.key, b.key);
  });
  return {
    total,
    groups: groups.slice(0, grouping.limit),
    totalGroups: groups.length,
    unkeyed: unkeyed.size,
  };
}

/**
 * A time written in an expression, in milliseconds: `today` (midnight UTC),
 * `today-30d`, `today+7d`, an ISO day, or an RFC 3339 instant; undefined for
 * anything else.
 *
 * @example
 * timeLiteral("2026-03-01"); // 1772323200000
 * timeLiteral("closed_at"); // undefined
 */
export function timeLiteral(s: string): number | undefined {
  const t = /^today(?:([+-])(\d+)d)?$/.exec(s);
  if (t) {
    const n = new Date(Date.now());
    const base = Date.UTC(n.getUTCFullYear(), n.getUTCMonth(), n.getUTCDate());
    return base + (t[1] === "-" ? -1 : 1) * Number(t[2] ?? 0) * 86_400_000;
  }
  if (/^\d{4}-\d{2}-\d{2}$/.test(s)) {
    const ms = Date.parse(`${s}T00:00:00Z`);
    return Number.isNaN(ms) ? undefined : ms;
  }
  return HelixDateTime.parse(s)?.ms;
}

/**
 * The span of time a datetime condition's value names, in milliseconds from
 * its start to just past its end: an instant is itself (to the millisecond),
 * `2026`, `2026-03` and `2026-03-14` their UTC year, month and day, and
 * `today`, `today-30d` that day; undefined for anything else. `period` says
 * it is not an instant, which `!=` refuses.
 *
 * @example
 * datetimeSpan("2026-03"); // { from: 1772323200000, to: 1775001600000, period: true }
 */
export function datetimeSpan(
  value: string,
): { from: number; to: number; period: boolean } | undefined {
  const day = 86_400_000;
  const t = timeLiteral(value);
  const iso = /^(\d{4})(?:-(\d{2}))?(?:-(\d{2}))?$/.exec(value);
  if (iso) {
    const [y, m, d] = [
      +iso[1]!,
      iso[2] ? +iso[2] : undefined,
      iso[3] ? +iso[3] : undefined,
    ];
    if (m !== undefined && (m < 1 || m > 12)) return undefined;
    const from = Date.UTC(y, (m ?? 1) - 1, d ?? 1);
    if (Number.isNaN(from)) return undefined;
    const to =
      d !== undefined
        ? from + day
        : m !== undefined
          ? Date.UTC(y, m, 1)
          : Date.UTC(y + 1, 0, 1);
    if (d !== undefined && new Date(from).getUTCDate() !== d) return undefined;
    return { from, to, period: true };
  }
  if (value.startsWith("today") && t !== undefined)
    return { from: t, to: t + day, period: true };
  return t === undefined ? undefined : { from: t, to: t + 1, period: false };
}

/** The day a date condition's `today` form names, as ISO text; the value itself otherwise. */
export function dayText(value: unknown): unknown {
  if (typeof value !== "string" || !value.startsWith("today")) return value;
  const ms = timeLiteral(value);
  return ms === undefined ? value : new Date(ms).toISOString().slice(0, 10);
}
