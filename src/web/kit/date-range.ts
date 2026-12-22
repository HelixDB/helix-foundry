// The days a filter reads (DateRangeFilter.tsx): calendar days in the
// viewer's own zone, written "YYYY-MM-DD", either end open (""). Presets
// end today; the summary says the range in words, how many days and whose
// days they are. Pure: today, the zone and the locale come in.
import { calendarDate } from "./util";

/** From and To, inclusive, as "YYYY-MM-DD"; "" leaves that end open. */
export type DayRange = { from: string; to: string };

export type DatePreset = "today" | "7" | "30" | "month" | "any";
export const DATE_PRESETS: readonly { id: DatePreset; label: string }[] = [
  { id: "today", label: "Today" },
  { id: "7", label: "Last 7 days" },
  { id: "30", label: "Last 30 days" },
  { id: "month", label: "This month" },
  { id: "any", label: "Any time" },
];

const DAY = /^(\d{4})-(\d{2})-(\d{2})$/;
const parts = (day: string) => {
  const m = DAY.exec(day);
  return m ? ([+m[1]!, +m[2]!, +m[3]!] as const) : undefined;
};
const pad = (n: number, w = 2) => String(n).padStart(w, "0");

/**
 * A moment's calendar day where it is read (the viewer's zone), never
 * toISOString's UTC one.
 *
 * @example
 * dayOf(new Date(2026, 11, 21, 23, 30)); // "2026-12-21"
 */
export const dayOf = (d: Date) =>
  `${pad(d.getFullYear(), 4)}-${pad(d.getMonth() + 1)}-${pad(d.getDate())}`;

// `day` moved by `n` calendar days, as the calendar counts them.
const plus = (day: string, n: number) => {
  const [y, m, d] = parts(day)!;
  return dayOf(calendarDate(y, m, d + n));
};

/** The range in order: a later From than To reads the other way round. */
export const ordered = (r: DayRange): DayRange =>
  r.from && r.to && r.from > r.to ? { from: r.to, to: r.from } : r;

/**
 * A preset's days, ending `today`, none before `min` (the first day there
 * is to read).
 *
 * @example
 * presetRange("7", "2026-12-21"); // { from: "2026-12-15", to: "2026-12-21" }
 * presetRange("30", "2026-12-21", "2026-12-01"); // { from: "2026-12-01", to: "2026-12-21" }
 */
export function presetRange(
  id: DatePreset,
  today: string,
  min?: string,
): DayRange {
  if (id === "any") return { from: "", to: "" };
  const from =
    id === "today"
      ? today
      : id === "month"
        ? `${today.slice(0, 8)}01`
        : plus(today, -(Number(id) - 1));
  return { from: min && from < min ? min : from, to: today };
}

/** The preset that reads as `r`, however it was chosen; none for another range. */
export function presetOf(
  r: DayRange,
  today: string,
  min?: string,
): DatePreset | undefined {
  const { from, to } = ordered(r);
  return DATE_PRESETS.find(({ id }) => {
    const p = presetRange(id, today, min);
    return p.from === from && p.to === to;
  })?.id;
}

/** How many days the range holds, both ends counted; none when either is open. */
export function dayCount(r: DayRange): number | undefined {
  const { from, to } = ordered(r),
    a = parts(from),
    b = parts(to);
  if (!a || !b) return;
  // UTC midnights: a day is a day, whatever the clocks did between.
  const utc = ([y, m, d]: readonly [number, number, number]) =>
    Date.UTC(y, m - 1, d);
  return Math.round((utc(b) - utc(a)) / 86_400_000) + 1;
}

/**
 * The range in words, with the month as a word, the year only when it
 * isn't `today`'s and a range inside one month naming it once.
 *
 * @example
 * rangeText({ from: "2026-12-01", to: "2026-12-14" }, "2026-12-21", "en-US"); // "Dec 1 – 14"
 * rangeText({ from: "2026-12-01", to: "" }, "2026-12-21", "en-US"); // "Since Dec 1"
 */
export function rangeText(r: DayRange, today: string, locale?: string): string {
  const { from, to } = ordered(r),
    a = parts(from),
    b = parts(to),
    year = today.slice(0, 4);
  const fmt = (others: readonly string[]) =>
    new Intl.DateTimeFormat(locale, {
      month: "short",
      day: "numeric",
      ...(others.some((d) => d.slice(0, 4) !== year) && { year: "numeric" }),
    });
  if (a && b)
    return fmt([from, to]).formatRange(calendarDate(...a), calendarDate(...b));
  if (a) return `Since ${fmt([from]).format(calendarDate(...a))}`;
  if (b) return `Until ${fmt([to]).format(calendarDate(...b))}`;
  return "Any time";
}

/**
 * Whose days these are: the viewer's offset on `at` (a typographic minus)
 * and the place their zone is named for.
 *
 * @example
 * zoneText(new Date("2026-12-21T12:00:00Z"), "America/New_York", "en-US"); // "GMT−5 · New York"
 */
export function zoneText(at: Date, zone: string, locale?: string): string {
  const offset =
    new Intl.DateTimeFormat(locale, {
      timeZone: zone,
      timeZoneName: "shortOffset",
    })
      .formatToParts(at)
      .find((p) => p.type === "timeZoneName")
      // ICU 78 writes a zero offset "GMT+0"; earlier ICU "GMT".
      ?.value.replace(/^GMT[+-]0$/, "GMT")
      .replace("-", "−") ?? "";
  const place = zone.includes("/")
    ? zone.slice(zone.lastIndexOf("/") + 1).replaceAll("_", " ")
    : "";
  return [offset, place].filter(Boolean).join(" · ");
}

/**
 * The summary under the fields: the range, its length, and the zone its
 * days are counted in.
 *
 * @example
 * rangeSummary({ from: "2026-12-01", to: "2026-12-14" }, "2026-12-21", "GMT−5 · New York", "en-US");
 * // "Dec 1 – 14 · 14 days · your time, GMT−5 · New York"
 */
export function rangeSummary(
  r: DayRange,
  today: string,
  zone: string,
  locale?: string,
): string {
  if (!r.from && !r.to) return "Any time";
  const n = dayCount(r);
  return [
    rangeText(r, today, locale),
    n !== undefined && `${n} ${n === 1 ? "day" : "days"}`,
    `your time, ${zone}`,
  ]
    .filter(Boolean)
    .join(" · ");
}
