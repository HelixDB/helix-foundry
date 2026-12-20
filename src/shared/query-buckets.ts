// A typed query's cyclic buckets (contract 4.46.0): a datetime's hour of day
// and a date's or datetime's day of week, whatever the date. Their groups are
// labelled as the engine labels them (Bucket::period: "00:00" to "23:00",
// "Mon" to "Sun"), come in their cycle's order rather than most first or in
// time, and a query keeps every one: a `limit` below the cycle is refused.

import type { QueryBucket } from "./wfe";

/** The days of the week as `day_of_week` names them, Monday first (ISO 8601). */
export const WEEKDAYS = [
  "Mon",
  "Tue",
  "Wed",
  "Thu",
  "Fri",
  "Sat",
  "Sun",
] as const;

/**
 * How many groups a cyclic bucket has, which a query's `limit` must keep;
 * undefined for a calendar period's (or no bucket), whose groups go on.
 *
 * @example
 * cycleOf("hour_of_day"); // 24
 * cycleOf("day_of_week"); // 7
 * cycleOf("month"); // undefined
 */
export function cycleOf(bucket: QueryBucket | undefined): 24 | 7 | undefined {
  switch (bucket) {
    case "hour_of_day":
      return 24;
    case "day_of_week":
      return 7;
    default:
      return undefined;
  }
}

/**
 * Where a cyclic bucket's label falls in its cycle (Bucket::place): an
 * hour's ("00:00" 0 to "23:00" 23) or a day of week's ("Mon" 0 to "Sun" 6);
 * undefined for any other text.
 *
 * @example
 * cyclePlace("09:00"); // 9
 * cyclePlace("Sun"); // 6
 * cyclePlace("9:00"); // undefined
 */
export function cyclePlace(label: string): number | undefined {
  const day = WEEKDAYS.indexOf(label as (typeof WEEKDAYS)[number]);
  if (day >= 0) return day;
  const hour = /^(\d{2}):00$/.exec(label)?.[1];
  return hour !== undefined && +hour < 24 ? +hour : undefined;
}
