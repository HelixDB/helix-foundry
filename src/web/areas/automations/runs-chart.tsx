import { useMemo, useRef, useState } from "react";
import {
  Bar,
  BarChart,
  CartesianGrid,
  Rectangle,
  ResponsiveContainer,
  Tooltip,
  XAxis,
  YAxis,
  matchByDataKey,
  type RectangleProps,
} from "recharts";
import type { AutomationRunDay } from "../../../shared/wfe";
import {
  ChartTip,
  calendarDate,
  formatNumber,
  useChartMotion,
} from "../../kit";
import { dayTicks, heldDomain, type ChartDomain } from "../workflows/model";

// The overview's runs by day (recharts, lazy-loaded by the overview so it
// stays out of the main bundle): a bar a day, stacked by how its runs went,
// those that succeeded in --hf-chart-1, failed in --hf-chart-5 and the rest
// (live, cancelled, skipped) in a neutral token, with a legend, a tooltip of
// the exact counts, and a table of the days for screen readers under the
// chart's caption in words; the keyboard scrubs the chart itself. A new
// window moves each day's bar from where it is (days matched by date), the
// axis holding while the data still fits it. Colours are automations.css's.

type Datum = {
  date: string;
  succeeded: number;
  failed: number;
  other: number;
};

/** "Nov 12" from YYYY-MM-DD, long with the year. */
function dayText(date: string, long = false) {
  const [y, m, d] = date.split("-").map(Number);
  return calendarDate(y!, m!, d!).toLocaleDateString(undefined, {
    month: "short",
    day: "numeric",
    ...(long && { weekday: "short", year: "numeric" }),
  });
}

const LEGEND = [
  { key: "succeeded", label: "Succeeded" },
  { key: "failed", label: "Failed" },
  { key: "other", label: "Other (live, cancelled or skipped)" },
] as const;

/** The chart in words: its days, what their runs came to, and the busiest. */
function chartText(data: Datum[]) {
  const sum = (key: keyof Omit<Datum, "date">) =>
    data.reduce((n, d) => n + d[key], 0);
  const runs = (d: Datum) => d.succeeded + d.failed + d.other;
  const busiest = data.reduce<Datum | undefined>(
    (top, d) => (runs(d) > (top ? runs(top) : 0) ? d : top),
    undefined,
  );
  const first = data[0]?.date,
    last = data[data.length - 1]?.date;
  return [
    `Runs by day${first && last ? `, ${dayText(first)} to ${dayText(last)}` : ""}:`,
    `${formatNumber(sum("succeeded") + sum("failed") + sum("other"))} runs,`,
    `${formatNumber(sum("succeeded"))} succeeded, ${formatNumber(sum("failed"))} failed, ${formatNumber(sum("other"))} other.`,
    busiest
      ? `The busiest day was ${dayText(busiest.date)}, with ${formatNumber(runs(busiest))}.`
      : "",
  ]
    .filter(Boolean)
    .join(" ");
}

/** Each kind of run's series: its key, legend and the token it is drawn in. */
const SWATCH = {
  succeeded: "var(--hf-chart-1)",
  failed: "var(--hf-chart-5)",
  other: "var(--hf-border-strong)",
} as const;

export default function RunsChart({ days }: { days: AutomationRunDay[] }) {
  const motion = useChartMotion(days);
  const [width, setWidth] = useState(0);
  const held = useRef<ChartDomain>(undefined);
  // Kept while the read is, so a re-render never restarts a move.
  const data: Datum[] = useMemo(
    () =>
      days.map((d) => ({
        date: d.date || "",
        succeeded: d.succeeded || 0,
        failed: d.failed || 0,
        other: d.other || 0,
      })),
    [days],
  );
  const y = (held.current = heldDomain(
    Math.max(0, ...data.map((d) => d.succeeded + d.failed + d.other)),
    held.current,
    true,
  ));
  // The topmost kind a day has runs of, whose segment is rounded.
  const top = (d: Datum) => LEGEND.findLast((l) => d[l.key] > 0)?.key;
  const match = matchByDataKey("date");
  return (
    <div className="au-chart">
      <ul className="au-chart-legend" aria-hidden>
        {LEGEND.map((l) => (
          <li key={l.key}>
            <span className={`au-chart-swatch is-${l.key}`} />
            {l.label}
          </li>
        ))}
      </ul>
      <ResponsiveContainer
        width="100%"
        height={168}
        onResize={(w) => setWidth(w)}
      >
        <BarChart
          data={data}
          aria-label="Runs by day: arrow keys move between days"
          margin={{ top: 8, right: 4, bottom: 0, left: 0 }}
        >
          <CartesianGrid vertical={false} />
          <XAxis
            dataKey="date"
            ticks={dayTicks(
              data.map((d) => d.date),
              width - 36,
            )}
            interval={0}
            tickFormatter={(d) => dayText(String(d))}
            tickLine={false}
            height={24}
          />
          <YAxis
            allowDecimals={false}
            domain={[0, y.top]}
            ticks={y.ticks}
            width={32}
            axisLine={false}
            tickLine={false}
          />
          <Tooltip
            {...motion.tip}
            position={{ y: 0 }}
            cursor={{ className: "au-chart-cursor" }}
            content={(p) => {
              const d = p.active
                ? (p.payload?.[0]?.payload as Datum | undefined)
                : undefined;
              return d ? (
                <ChartTip
                  title={dayText(d.date, true)}
                  rows={[
                    {
                      key: "runs",
                      label: "runs",
                      value: formatNumber(d.succeeded + d.failed + d.other),
                    },
                    ...LEGEND.filter((l) => d[l.key] > 0)
                      .reverse()
                      .map((l) => ({
                        key: l.key,
                        label: l.key,
                        value: formatNumber(d[l.key]),
                        swatch: SWATCH[l.key],
                      })),
                  ]}
                />
              ) : null;
            }}
          />
          {LEGEND.map((l) => (
            <Bar
              key={l.key}
              dataKey={l.key}
              stackId="runs"
              className={`au-chart-${l.key}`}
              maxBarSize={28}
              {...motion.series}
              animationMatchBy={match}
              shape={(props: RectangleProps & { payload?: Datum }) => (
                <Rectangle
                  {...props}
                  radius={
                    props.payload && top(props.payload) === l.key
                      ? [4, 4, 0, 0]
                      : 0
                  }
                />
              )}
            />
          ))}
        </BarChart>
      </ResponsiveContainer>
      <div className="hf-sr-only">
        <table>
          <caption>{chartText(data)}</caption>
          <thead>
            <tr>
              <th scope="col">Day</th>
              {LEGEND.map((l) => (
                <th key={l.key} scope="col">
                  {l.label}
                </th>
              ))}
            </tr>
          </thead>
          <tbody>
            {data.map((d) => (
              <tr key={d.date}>
                <th scope="row">{dayText(d.date, true)}</th>
                {LEGEND.map((l) => (
                  <td key={l.key}>{formatNumber(d[l.key])}</td>
                ))}
              </tr>
            ))}
          </tbody>
        </table>
      </div>
    </div>
  );
}
