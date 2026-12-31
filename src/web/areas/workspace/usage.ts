import type {
  FoundryLimits,
  FoundryUsage,
  FoundryUsageResponse,
  FoundryUsageTask,
} from "../../../shared/wfe";
import { api } from "../../api";
import { formatUsd } from "../documents/model";

// The workspace's AI spend this month by task, for Settings › Usage, Limits
// and Observability (the backend's GetFoundryUsage): the UTC calendar month
// the caps count, each task's spend against its cap, spend on the
// workspace's own model key included, loads' and questions' by UTC day, and
// the fixed limits every workspace has (limits.ts). Drafts record tokens,
// not dollars, and titles no spend, so neither has a row. Kept briefly:
// work spends while a page is open.

/** The usage query's data: the month (empty when the WFE sent none) and the limits. */
export type UsageData = { usage: FoundryUsage; limits?: FoundryLimits };

export const usageKey = (workspaceId: string) => [workspaceId, "foundry-usage"];
export const usageQuery = (workspaceId: string) => ({
  queryKey: usageKey(workspaceId),
  queryFn: async (): Promise<UsageData> => {
    const r = await api<FoundryUsageResponse>(
      `/v1/workspaces/${encodeURIComponent(workspaceId)}/foundry/usage`,
    );
    return { usage: r.usage || {}, ...(r.limits ? { limits: r.limits } : {}) };
  },
  staleTime: 15_000,
});

/**
 * The tasks Usage shows, in order, with what each one's spend is. API
 * sources' spend is part of loads'. One `listed` only when the WFE sends
 * it (deep reads, where they are on) has no placeholder row while usage is
 * read; `heldFor` is what its reservation holds money for.
 */
export const TASKS: readonly {
  task: FoundryUsageTask;
  label: string;
  hint: string;
  within: boolean;
  whenSent?: true;
  heldFor?: string;
}[] = [
  {
    task: "FOUNDRY_USAGE_TASK_LOADS",
    label: "Loads",
    hint: "Reading documents into your ontologies",
    within: false,
  },
  {
    task: "FOUNDRY_USAGE_TASK_API_SOURCES",
    label: "API sources",
    hint: "Part of Loads: reading API sources’ records no one asked for",
    within: true,
  },
  {
    task: "FOUNDRY_USAGE_TASK_QUESTIONS",
    label: "Questions",
    hint: "Answering questions about the data",
    within: false,
    heldFor: "questions running",
  },
  {
    task: "FOUNDRY_USAGE_TASK_WORKFLOW_ASSESSMENTS",
    label: "Run assessments",
    hint: "Assessing how much your ontologies helped your use cases’ runs",
    within: false,
  },
  {
    task: "FOUNDRY_USAGE_TASK_REVIEW_ADVICE",
    label: "Review suggestions",
    hint: "Founder’s model suggesting choices where the review rules can’t",
    within: false,
  },
  {
    task: "FOUNDRY_USAGE_TASK_DEEP_READS",
    label: "PDFs read with AI",
    hint: "The workspace’s model reading scanned PDFs, a page at a time",
    within: false,
    whenSent: true,
    heldFor: "PDFs being read",
  },
];

/** From this share of a cap on, its bar warns. */
export const USAGE_WARNING = 0.8;

/** How full a cap is: under USAGE_WARNING, from it, or spent. */
export type Level = "room" | "warn" | "full";

/** A task's row: what it spent and, with a cap, how much of it is used. */
export type UsageRow = {
  task: FoundryUsageTask;
  label: string;
  // What the spend is, for the row's tooltip.
  hint: string;
  // Part of the row above's spend (API sources' within loads').
  within: boolean;
  spent: string;
  // "of $50.00" and the bar: how full the cap is, 0 to 1, counting what
  // running work holds back; none for a task without a cap.
  cap?: { of: string; fill: number; level: Level };
  // What running work (questions, PDFs being read) holds back, when it
  // holds anything.
  held?: string;
};

/** Usage's page: the month's total, its reset and the rows. */
export type UsageView = { total: string; resets: string; rows: UsageRow[] };

const PLACEHOLDER = "—";

/**
 * The Usage page of `usage`. Until it is read (or when it can't be),
 * every task shows a dash and an empty bar, so the page keeps its
 * height. A task the WFE doesn't send, or one this page doesn't know, has
 * no row.
 *
 * @example
 * usageView({
 *   resetsAt: "2026-11-01T00:00:00Z",
 *   totalUsdMicros: "4250000",
 *   tasks: [{ task: "FOUNDRY_USAGE_TASK_QUESTIONS", spentUsdMicros: "250000",
 *     reservedUsdMicros: "500000", capUsdMicros: "15000000" }],
 * });
 * // { total: "$4.25", resets: "November 1", rows: [{ task: "FOUNDRY_USAGE_TASK_QUESTIONS",
 * //   label: "Questions", hint: "Answering questions about the data", within: false, spent: "$0.25",
 * //   cap: { of: "of $15.00", fill: 0.05, level: "room" }, held: "$0.50" }] }
 */
export function usageView(usage: FoundryUsage | undefined): UsageView {
  if (!usage)
    return {
      total: PLACEHOLDER,
      resets: "",
      rows: TASKS.filter((t) => !t.whenSent).map(
        ({ task, label, hint, within }) => ({
          task,
          label,
          hint,
          within,
          spent: PLACEHOLDER,
          cap: { of: "", fill: 0, level: "room" },
        }),
      ),
    };
  const resets = usage.resetsAt ? new Date(usage.resetsAt) : null;
  return {
    total: formatUsd(usage.totalUsdMicros),
    resets:
      resets && !Number.isNaN(resets.getTime())
        ? resets.toLocaleDateString("en-US", {
            month: "long",
            day: "numeric",
            timeZone: "UTC",
          })
        : "",
    rows: TASKS.flatMap(({ task, label, hint, within }): UsageRow[] => {
      const t = { task, label, hint, within };
      const e = usage.tasks?.find((x) => x.task === task);
      if (!e) return [];
      const spent = Math.max(0, Number(e.spentUsdMicros) || 0),
        reserved = Math.max(0, Number(e.reservedUsdMicros) || 0),
        cap = e.capUsdMicros == null ? 0 : Number(e.capUsdMicros),
        fill = cap > 0 ? Math.min(1, (spent + reserved) / cap) : 0,
        level: Level =
          fill >= 1 ? "full" : fill >= USAGE_WARNING ? "warn" : "room";
      return [
        {
          ...t,
          spent: formatUsd(spent),
          ...(cap > 0
            ? { cap: { of: `of ${formatUsd(cap)}`, fill, level } }
            : {}),
          ...(reserved > 0 ? { held: formatUsd(reserved) } : {}),
        },
      ];
    }),
  };
}

// ---------------------------------------------------------------- Days

/**
 * The tasks the daily chart stacks, bottom first: those the backend splits
 * by UTC day (FoundryUsage.days). Run assessments, review suggestions and
 * API sources keep a month's sum alone.
 */
export const DAY_TASKS = [
  { task: "FOUNDRY_USAGE_TASK_LOADS", key: "loads", label: "Loads" },
  {
    task: "FOUNDRY_USAGE_TASK_QUESTIONS",
    key: "questions",
    label: "Questions",
  },
] as const;
export type DayKey = (typeof DAY_TASKS)[number]["key"];

/** One UTC day's bar: what each task spent, and in all, in micros. */
export type UsageDay = {
  // YYYY-MM-DD.
  day: string;
  // "Dec 3".
  label: string;
  total: number;
} & Record<DayKey, number>;

const DAY_MS = 86_400_000;
/** The first instant of the UTC day `ms` is in. */
const dayOf = (ms: number) => ms - (((ms % DAY_MS) + DAY_MS) % DAY_MS);

/**
 * The daily chart's days: `pending` until the month is read; `unsent` when
 * the WFE sent no day while loads or questions spent this month (a WFE
 * from before FoundryUsage.days: grpc-gateway leaves an empty list out, so
 * a month that spent nothing reads as days of zeros); else `days`, every
 * UTC day from the month's first through today (or the month's last, once
 * it is over; or the last day that spent, should the clock lag the
 * WFE's), oldest first, each with what each of DAY_TASKS spent, 0 for
 * none. A day outside the month, of a task the chart doesn't stack, or
 * that can't be read is left out; two entries of one day and task add up.
 */
export type DaysView =
  | { kind: "pending" }
  | { kind: "unsent" }
  | { kind: "days"; days: UsageDay[] };

/**
 * The month's DaysView.
 *
 * @example
 * usageDays(
 *   { monthStart: "2026-12-01T00:00:00Z", resetsAt: "2027-01-01T00:00:00Z",
 *     days: [{ day: "2026-12-02T00:00:00Z", task: "FOUNDRY_USAGE_TASK_QUESTIONS", spentUsdMicros: "250000" }] },
 *   new Date("2026-12-02T15:00:00Z"),
 * );
 * // { kind: "days", days: [{ day: "2026-12-01", label: "Dec 1", loads: 0, questions: 0, total: 0 },
 * //  { day: "2026-12-02", label: "Dec 2", loads: 0, questions: 250000, total: 250000 }] }
 */
export function usageDays(
  usage: FoundryUsage | undefined,
  now: Date = new Date(),
): DaysView {
  const start = Date.parse(usage?.monthStart || "");
  if (!usage || Number.isNaN(start)) return { kind: "pending" };
  if (
    !usage.days?.length &&
    DAY_TASKS.some(
      (t) =>
        Number(usage.tasks?.find((e) => e.task === t.task)?.spentUsdMicros) > 0,
    )
  )
    return { kind: "unsent" };
  const first = dayOf(start),
    resets = Date.parse(usage.resetsAt || ""),
    // The month's last day: the day before it resets, else its 31st.
    last = dayOf((Number.isNaN(resets) ? first + 31 * DAY_MS : resets) - 1);
  const spent = new Map<number, Record<DayKey, number>>();
  for (const d of usage.days || []) {
    const at = dayOf(Date.parse(d.day || "")),
      key = DAY_TASKS.find((t) => t.task === d.task)?.key,
      micros = Math.max(0, Number(d.spentUsdMicros) || 0);
    if (Number.isNaN(at) || !key || at < first || at > last) continue;
    const row = spent.get(at) || { loads: 0, questions: 0 };
    row[key] += micros;
    spent.set(at, row);
  }
  const end = Math.max(
    first,
    Math.min(dayOf(now.getTime()), last),
    ...spent.keys(),
  );
  const days = Array.from(
    { length: (end - first) / DAY_MS + 1 },
    (_, i): UsageDay => {
      const at = first + i * DAY_MS,
        row = spent.get(at) || { loads: 0, questions: 0 };
      return {
        day: new Date(at).toISOString().slice(0, 10),
        label: new Date(at).toLocaleDateString("en-US", {
          month: "short",
          day: "numeric",
          timeZone: "UTC",
        }),
        ...row,
        total: row.loads + row.questions,
      };
    },
  );
  return { kind: "days", days };
}

/**
 * What the daily chart leaves out, in words: the tasks that keep a month's
 * sum alone and spent this month, with what they spent, and that API
 * sources' spend is inside Loads'.
 *
 * @example
 * daysNote({ tasks: [{ task: "FOUNDRY_USAGE_TASK_REVIEW_ADVICE", spentUsdMicros: "250000" }] });
 * // "Review suggestions ($0.25) counts by month only, so it isn’t in the days. API sources’ spend is part of Loads’."
 */
export function daysNote(usage: FoundryUsage | undefined): string {
  const monthOnly = TASKS.filter(
    (t) => !t.within && !DAY_TASKS.some((d) => d.task === t.task),
  ).flatMap((t) => {
    const spent = Number(
      usage?.tasks?.find((e) => e.task === t.task)?.spentUsdMicros,
    );
    return spent > 0 ? [`${t.label} (${formatUsd(spent)})`] : [];
  });
  const many = monthOnly.length > 1;
  return (
    (monthOnly.length
      ? `${monthOnly.join(" and ")} ${many ? "count" : "counts"} by month only, so ${many ? "they aren’t" : "it isn’t"} in the days. `
      : "") + "API sources’ spend is part of Loads’."
  );
}

// ---------------------------------------------------------------- Caps

/** The daily chart's height, axis included, in pixels. */
export const DAILY_HEIGHT = 220;
/** A cap's row in the cap chart, and the chart's height with `bars` rows. */
export const CAP_ROW = 48;
export const capChartHeight = (bars: number) => bars * CAP_ROW + 28;

/** A capped task's bar against its cap. */
export type CapBar = {
  task: FoundryUsageTask;
  label: string;
  // Part of the bar above's spend (API sources' within loads').
  within: boolean;
  // Micros.
  spent: number;
  held: number;
  cap: number;
  // Percent of the cap, 0 to 100: spent, then what running work holds,
  // never past the cap together.
  spentPct: number;
  heldPct: number;
  level: Level;
  // "$12.40 of $50.00".
  value: string;
  // "25% used", or "Cap reached" once full: said, never color alone.
  status: string;
};

/**
 * The bars of the tasks with a cap, in Usage's order: each one's spend and
 * what running work holds, as percents of its cap (so caps of any size
 * share one axis), with its level as usageView reckons it. Empty until
 * the month is read.
 *
 * @example
 * capBars({ tasks: [{ task: "FOUNDRY_USAGE_TASK_QUESTIONS", spentUsdMicros: "3000000",
 *   reservedUsdMicros: "500000", capUsdMicros: "15000000" }] });
 * // [{ task: "FOUNDRY_USAGE_TASK_QUESTIONS", label: "Questions", within: false, spent: 3000000,
 * //    held: 500000, cap: 15000000, spentPct: 20, heldPct: 3.33…, level: "room",
 * //    value: "$3.00 of $15.00", status: "23% used" }]
 */
export function capBars(usage: FoundryUsage | undefined): CapBar[] {
  return TASKS.flatMap((t): CapBar[] => {
    const e = usage?.tasks?.find((x) => x.task === t.task),
      cap = e?.capUsdMicros == null ? 0 : Number(e.capUsdMicros);
    if (!e || !(cap > 0)) return [];
    const spent = Math.max(0, Number(e.spentUsdMicros) || 0),
      held = Math.max(0, Number(e.reservedUsdMicros) || 0),
      spentPct = Math.min(100, (spent * 100) / cap),
      heldPct = Math.min(100 - spentPct, (held * 100) / cap),
      fill = Math.min(1, (spent + held) / cap);
    return [
      {
        task: t.task,
        label: t.label,
        within: t.within,
        spent,
        held,
        cap,
        spentPct,
        heldPct,
        level: fill >= 1 ? "full" : fill >= USAGE_WARNING ? "warn" : "room",
        value: `${formatUsd(spent)} of ${formatUsd(cap)}`,
        status: fill >= 1 ? "Cap reached" : `${Math.round(fill * 100)}% used`,
      },
    ];
  });
}
