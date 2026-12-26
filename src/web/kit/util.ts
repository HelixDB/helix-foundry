// Pure helpers, safe on the server too (the site's agent pages read the
// prompts that use them); the kit's React hooks are in ./hooks.

export const cx = (...names: (string | false | null | undefined)[]) =>
  names.filter(Boolean).join(" ");

// Column categories derived from DuckDB / JSON types.
export type ColumnKind =
  | "string"
  | "integer"
  | "number"
  | "boolean"
  | "date"
  | "timestamp"
  | "json";
// A type is read by its name, not its parameters: ENUM('REAL') holds text
// and DECIMAL(18,3) is a DECIMAL. Arrays such as INTEGER[2], and INTERVAL,
// whose values arrive as {months, days, micros} objects, show as JSON.
export function columnKind(type?: string): ColumnKind {
  const t = (type || "").toUpperCase();
  if (!t) return "string";
  if (/\[\d*\]$/.test(t) || /^(STRUCT|MAP|LIST|UNION|JSON|INTERVAL)\b/.test(t))
    return "json";
  const name = t.split("(")[0];
  if (/^U?((TINY|SMALL|BIG|HUGE)?INT(EGER)?|INT\d+)$/.test(name))
    return "integer";
  if (/^(DOUBLE|FLOAT\d*|DECIMAL|NUMERIC|REAL)\b/.test(name)) return "number";
  if (name.startsWith("BOOL")) return "boolean";
  if (name.startsWith("TIMESTAMP") || name === "DATETIME") return "timestamp";
  if (name === "DATE") return "date";
  return "string";
}
const isoDate = /^\d{4}-\d{2}-\d{2}(?:[T ][\d:.]+(?:Z|[+-]\d{2}:?\d{2})?)?$/;
// Guesses a kind from sample values when no schema is available.
export function inferKind(values: unknown[]): ColumnKind {
  const present = values.filter((v) => v !== null && v !== undefined);
  if (!present.length) return "string";
  if (present.every((v) => typeof v === "boolean")) return "boolean";
  if (present.every((v) => typeof v === "number" || typeof v === "bigint"))
    return present.every((v) => Number.isInteger(Number(v)))
      ? "integer"
      : "number";
  if (present.every((v) => typeof v === "object")) return "json";
  if (present.every((v) => typeof v === "string" && isoDate.test(v)))
    return present.some((v) => (v as string).length > 10)
      ? "timestamp"
      : "date";
  return "string";
}
const integer = new Intl.NumberFormat("en-US");
const decimal = new Intl.NumberFormat("en-US", { maximumFractionDigits: 4 });
const compact = new Intl.NumberFormat("en-US", {
  notation: "compact",
  maximumFractionDigits: 1,
});
// The exact value of an integer. DuckDB sends BIGINT and HUGEINT values as
// text, which can be beyond 2^53, where a Number drops digits.
const bigInteger = (v: bigint | string) =>
  typeof v === "bigint" ? v : /^[+-]?\d+$/.test(v) ? BigInt(v) : undefined;
export const formatNumber = (n: number | bigint | string | null | undefined) =>
  n === null || n === undefined || n === ""
    ? "—"
    : Number.isInteger(Number(n))
      ? integer.format(typeof n === "number" ? n : (bigInteger(n) ?? Number(n)))
      : decimal.format(Number(n));
export const formatCompact = (n: number) =>
  Math.abs(n) < 10000 ? integer.format(n) : compact.format(n);
// A calendar day as local midnight. The multi-argument Date constructor maps
// years 0–99 to 1900–1999, so the year is set again.
export function calendarDate(year: number, month: number, day = 1) {
  const d = new Date(year, month - 1, day);
  d.setFullYear(year, month - 1, day);
  return d;
}
const MINUTE = 60_000,
  HOUR = 60 * MINUTE,
  DAY = 24 * HOUR;
/**
 * A calendar value as written, with no time and no zone: "2026-09-16" (a
 * day), "2026-09" (a month) or "2026" (a year), as the engine keeps a date
 * prop. Read as local midnight of its first day, it shows as that day,
 * month or year in any zone, never as a day the value doesn't state.
 */
export const PLAIN_DATE = /^(\d{4})(?:-(\d{2})(?:-(\d{2}))?)?$/;
const plainDate = (value: unknown) => {
  const m = typeof value === "string" ? PLAIN_DATE.exec(value) : null;
  return m
    ? {
        year: +m[1]!,
        month: m[2] ? +m[2] : undefined,
        day: m[3] ? +m[3] : undefined,
      }
    : undefined;
};
const dateOf = (value: unknown) => {
  const plain = plainDate(value);
  return plain
    ? calendarDate(plain.year, plain.month ?? 1, plain.day ?? 1)
    : new Date(value as string | number | Date);
};
export type DateFormat = {
  /** "auto" (the default) names the year only when it isn't this one. */
  year?: "auto" | "always";
  /**
   * Name the zone after the time: true for the viewer's as its offset
   * ("GMT−5"), "UTC" to show the time in UTC, named so.
   */
  zone?: true | "UTC";
  /**
   * An IANA zone to show the time in, unnamed: the caller says whose time
   * it is ("9:00 AM New York time").
   */
  in?: string;
  weekday?: boolean;
  /** Show the seconds, or with "ms" the milliseconds too. */
  seconds?: boolean | "ms";
  /** What "this year" is read against. */
  now?: number;
};
/**
 * A day, or a day and time, with the month as a word in the viewer's
 * locale: "Dec 14, 2:05 PM", "Mar 3, 2025". A plain date (PLAIN_DATE) is
 * that calendar value in any zone and never shows a time: a day as that
 * day, a month as its month and year ("Mar 2026"), a year as itself.
 *
 *     formatDate("2026-12-14T14:05:00Z", true, { zone: "UTC" }); // "Dec 14, 2:05 PM UTC" (in 2026)
 *     formatDate("2025-03-03", false); // "Mar 3, 2025"
 *     formatDate("2026-03"); // "Mar 2026"
 */
export function formatDate(
  value: unknown,
  withTime = true,
  {
    year = "auto",
    zone,
    in: timeZone,
    weekday,
    seconds,
    now = Date.now(),
  }: DateFormat = {},
) {
  const plain = plainDate(value),
    d = dateOf(value);
  if (Number.isNaN(d.getTime())) return String(value);
  if (plain && !plain.day)
    return d.toLocaleString(undefined, {
      ...(plain.month && { month: "short" }),
      year: "numeric",
    });
  const tz = plain ? undefined : zone === "UTC" ? "UTC" : timeZone,
    time = withTime && !plain,
    yearOf = (x: Date) =>
      tz
        ? x.toLocaleString("en-US", { year: "numeric", timeZone: tz })
        : x.getFullYear();
  return (
    d
      .toLocaleString(undefined, {
        ...(weekday && { weekday: "short" }),
        month: "short",
        day: "numeric",
        ...((year === "always" || yearOf(d) !== yearOf(new Date(now))) && {
          year: "numeric",
        }),
        ...(time && {
          hour: "numeric",
          minute: "2-digit",
          ...(seconds && { second: "2-digit" }),
          ...(seconds === "ms" && { fractionalSecondDigits: 3 as const }),
          ...(zone && {
            timeZoneName: zone === "UTC" ? "short" : "shortOffset",
          }),
        }),
        ...(tz && { timeZone: tz }),
      })
      // ICU 78 writes a zero offset "GMT+0"; earlier ICU "GMT".
      .replace(/GMT[+-]0(?!\d|:)/, "GMT")
      .replace(/GMT-(?=\d)/, "GMT\u2212")
  );
}
// Whole calendar days from b to a in the viewer's zone.
const calendarDays = (a: Date, b: Date) =>
  Math.round(
    (calendarDate(a.getFullYear(), a.getMonth() + 1, a.getDate()).getTime() -
      calendarDate(b.getFullYear(), b.getMonth() + 1, b.getDate()).getTime()) /
      DAY,
  );
/**
 * How long ago a time is: "just now", "5m ago", "3h ago", "yesterday",
 * "4d ago", then the day ("Dec 3"). Minutes and hours are whole ones passed
 * (a label never runs ahead of its edge), days are calendar days in the
 * viewer's zone. A time ahead of the clock is a server's clock running
 * ahead of the browser's, so it reads as just now, unless `future` says the
 * time is meant to be ahead (an expiry, a next run): then "in under a
 * minute", "in 4m", "in 3h", "tomorrow", "in 5d". `compact` is a list
 * row's few characters: "now", "5m", "2h", "1d", "3w", then the day. In a
 * page, render <RelativeTime>, which keeps the label true as time passes.
 *
 *     formatRelative(Date.now() - 5 * 60_000); // "5m ago"
 *     formatRelative(Date.now() + 4.5 * 60_000, Date.now(), { future: true }); // "in 4m"
 */
export function formatRelative(
  value: string | number | Date,
  now = Date.now(),
  { compact = false, future = false } = {},
) {
  const at = dateOf(value),
    t = at.getTime();
  if (Number.isNaN(t)) return "";
  const age = future ? now - t : Math.max(now - t, 0);
  if (compact) {
    if (age < MINUTE) return "now";
    if (age < HOUR) return `${Math.floor(age / MINUTE)}m`;
    if (age < DAY) return `${Math.floor(age / HOUR)}h`;
    const days = Math.floor(age / DAY);
    if (days < 7) return `${days}d`;
    if (days < 28) return `${Math.floor(days / 7)}w`;
    return formatDate(value, false, { now });
  }
  const ahead = age < 0,
    a = Math.abs(age),
    say = (n: string) => (ahead ? `in ${n}` : `${n} ago`);
  if (a < MINUTE) return ahead ? "in under a minute" : "just now";
  if (a < HOUR) return say(`${Math.floor(a / MINUTE)}m`);
  if (a < DAY) return say(`${Math.floor(a / HOUR)}h`);
  const days = Math.abs(calendarDays(at, new Date(now)));
  if (days === 1) return ahead ? "tomorrow" : "yesterday";
  if (days < 7) return say(`${days}d`);
  return formatDate(value, false, { now });
}
/**
 * When formatRelative's label for `value` next changes, after `now`: the
 * next whole minute (under an hour away) or hour (under a day) counted from
 * the time, else the next local midnight, so a label updates exactly at its
 * edge and never on a fixed interval. Infinity for no time.
 */
export function relativeChangesAt(
  value: string | number | Date,
  now = Date.now(),
  { future = false } = {},
) {
  const t = dateOf(value).getTime();
  if (Number.isNaN(t)) return Infinity;
  // Without `future`, a time ahead reads as just now until a minute after it.
  const from = future ? now : Math.max(now, t),
    a = Math.abs(from - t),
    unit = a < HOUR ? MINUTE : a < DAY ? HOUR : DAY,
    midnight = new Date(now);
  midnight.setHours(24, 0, 0, 0);
  return Math.min(
    t + (Math.floor((from - t) / unit) + 1) * unit,
    midnight.getTime(),
  );
}
// Display text for any cell value; null stays null so callers can style it.
export function formatValue(value: unknown, kind: ColumnKind): string | null {
  if (value === null || value === undefined) return null;
  switch (kind) {
    case "integer":
    case "number":
      return typeof value === "number" ||
        typeof value === "bigint" ||
        (typeof value === "string" && value.trim() !== "" && !isNaN(+value))
        ? formatNumber(value)
        : String(value);
    case "boolean":
      return String(value);
    case "date":
      return formatDate(value, false);
    case "timestamp":
      return formatDate(value, true);
    case "json":
      return typeof value === "string" ? value : JSON.stringify(value);
    default:
      return typeof value === "object" ? JSON.stringify(value) : String(value);
  }
}
// A number as an exact decimal, digits / 10^scale, so text with more digits
// than a Number holds (BIGINT, HUGEINT, DECIMAL) compares exactly. A Number
// is read as its shortest text, which keeps its order among Numbers.
function exactDecimal(v: unknown): [bigint, number] | undefined {
  if (typeof v === "bigint") return [v, 0];
  const m =
    typeof v === "string" || (typeof v === "number" && Number.isFinite(v))
      ? /^([+-]?)(\d*)(?:\.(\d*))?(?:e([+-]?\d{1,3}))?$/i.exec(String(v).trim())
      : null;
  if (!m || !(m[2] || m[3])) return undefined;
  const fraction = m[3] ?? "",
    scale = fraction.length - Number(m[4] ?? 0),
    digits = BigInt(m[1] + (m[2] || "0") + fraction);
  return scale < 0 ? [digits * 10n ** BigInt(-scale), 0] : [digits, scale];
}
export function compareValues(a: unknown, b: unknown, kind: ColumnKind) {
  const na = a === null || a === undefined,
    nb = b === null || b === undefined;
  if (na || nb) return na === nb ? 0 : na ? 1 : -1;
  if (kind === "integer" || kind === "number") {
    // Rounding to a Number keeps order, so only a tie between values sent
    // as text needs their exact digits. Every pair then compares exactly,
    // and a column mixing integers and decimals beyond 2^53 sorts
    // consistently.
    const x = Number(a),
      y = Number(b);
    if (x !== y || (typeof a === "number" && typeof b === "number"))
      return x - y;
    const p = exactDecimal(a),
      q = exactDecimal(b);
    if (!p || !q) return 0;
    const scale = Math.max(p[1], q[1]),
      s = p[0] * 10n ** BigInt(scale - p[1]),
      t = q[0] * 10n ** BigInt(scale - q[1]);
    return s < t ? -1 : s > t ? 1 : 0;
  }
  if (kind === "date" || kind === "timestamp")
    return Date.parse(String(a)) - Date.parse(String(b));
  if (kind === "boolean") return Number(a) - Number(b);
  const sa = typeof a === "object" ? JSON.stringify(a) : String(a),
    sb = typeof b === "object" ? JSON.stringify(b) : String(b);
  return sa.localeCompare(sb, undefined, { numeric: true });
}
export const plural = (n: number, one: string, many = one + "s") =>
  `${formatNumber(n)} ${n === 1 ? one : many}`;

// Storage can be unavailable (private mode, blocked); callers keep working.
export function readStorage(key: string, fallback = "") {
  try {
    return localStorage.getItem(key) ?? fallback;
  } catch {
    return fallback;
  }
}
export function writeStorage(key: string, value: string | null) {
  try {
    if (value === null) localStorage.removeItem(key);
    else localStorage.setItem(key, value);
  } catch {
    /* ignored: preference only */
  }
}
