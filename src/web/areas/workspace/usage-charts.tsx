import {
  Bar,
  BarChart,
  CartesianGrid,
  Cell,
  Rectangle,
  ResponsiveContainer,
  Tooltip,
  XAxis,
  YAxis,
  type RectangleProps,
} from "recharts";
import { formatUsd } from "../documents/model";
import {
  CAP_ROW,
  DAILY_HEIGHT,
  DAY_TASKS,
  capChartHeight,
  type CapBar,
  type UsageDay,
} from "./usage";

// Settings › Usage's charts, drawn with recharts (lazy-loaded by
// usage-page.tsx, so recharts stays out of the main bundle), as the dataviz
// rules have them: thin bars with a 4px rounded end, a 1px surface edge
// between stacked segments, a recessive grid, text in text tokens, and a
// tooltip with exact values on every bar. Identity is never color alone:
// the daily chart's legend (usage-page.tsx) names its series, and each
// cap's bar is labelled with its value and how much is used. Colours are
// usage.css's, from --hf-* tokens. Each chart keeps recharts' keyboard
// layer (the surface takes focus, role application; arrow keys move the
// tooltip), named by its aria-label; the page carries a table of each
// chart for screen readers.

const BAR = 20;

/** The tooltip's box: a title, then a row per value. */
function Tip({
  title,
  rows,
}: {
  title: string;
  rows: { key: string; label: string; value: string; swatch?: string }[];
}) {
  return (
    <div className="wk-usage-tip">
      <span className="wk-usage-tip-title">{title}</span>
      {rows.map((r) => (
        <span key={r.key} className="wk-usage-tip-row">
          {r.swatch && (
            <i className={`wk-usage-swatch ${r.swatch}`} aria-hidden />
          )}
          <span>{r.label}</span>
          <strong>{r.value}</strong>
        </span>
      ))}
    </div>
  );
}

/**
 * This month's spend per UTC day, stacked by task (DAY_TASKS, bottom
 * first): the top segment of a day carries the rounded end.
 */
export function DailySpendChart({ days }: { days: UsageDay[] }) {
  // The topmost task a day spent on, whose segment is rounded.
  const top = (d: UsageDay) => DAY_TASKS.findLast((t) => d[t.key] > 0)?.key;
  return (
    <div className="wk-usage-chart">
      <ResponsiveContainer width="100%" height={DAILY_HEIGHT}>
        <BarChart
          data={days}
          aria-label="AI spend by UTC day: arrow keys move between days"
          margin={{ top: 8, right: 8, bottom: 0, left: 0 }}
          barCategoryGap="20%"
        >
          <CartesianGrid vertical={false} />
          <XAxis
            dataKey="label"
            interval="preserveStartEnd"
            minTickGap={16}
            tickLine={false}
            height={28}
          />
          <YAxis
            tickFormatter={(v) => formatUsd(Number(v))}
            width={60}
            axisLine={false}
            tickLine={false}
          />
          <Tooltip
            isAnimationActive={false}
            cursor={{ className: "wk-usage-cursor" }}
            content={(p) => {
              const d = p.active
                ? (p.payload?.[0]?.payload as UsageDay | undefined)
                : undefined;
              return d ? (
                <Tip
                  title={d.label}
                  rows={[
                    ...DAY_TASKS.map((t, i) => ({
                      key: t.key,
                      label: t.label,
                      value: formatUsd(d[t.key]),
                      swatch: `is-series-${i + 1}`,
                    })),
                    { key: "total", label: "Total", value: formatUsd(d.total) },
                  ]}
                />
              ) : null;
            }}
          />
          {DAY_TASKS.map((t, i) => (
            <Bar
              key={t.key}
              dataKey={t.key}
              name={t.label}
              stackId="day"
              className={`wk-usage-bar-series is-series-${i + 1}`}
              maxBarSize={BAR}
              isAnimationActive={false}
              shape={(props: RectangleProps & { payload?: UsageDay }) => (
                <Rectangle
                  {...props}
                  radius={
                    props.payload && top(props.payload) === t.key
                      ? [4, 4, 0, 0]
                      : 0
                  }
                />
              )}
            />
          ))}
        </BarChart>
      </ResponsiveContainer>
    </div>
  );
}

/**
 * Each capped task's spend against its cap, sideways, on one axis of
 * percent of the cap: what it spent, then what running work holds (paler),
 * over the cap's track. Its name and "$12.40 of $50.00 · 25% used" label
 * its row.
 */
export function CapChart({ bars }: { bars: CapBar[] }) {
  const byTask = new Map(bars.map((b) => [b.task, b]));
  return (
    <div className="wk-usage-chart">
      <ResponsiveContainer width="100%" height={capChartHeight(bars.length)}>
        <BarChart
          data={bars}
          aria-label="Spend against each monthly cap: arrow keys move between caps"
          layout="vertical"
          margin={{ top: 0, right: 12, bottom: 0, left: 0 }}
          barCategoryGap={CAP_ROW - 12}
        >
          <CartesianGrid horizontal={false} />
          <XAxis
            type="number"
            domain={[0, 100]}
            ticks={[0, 25, 50, 75, 100]}
            tickFormatter={(v) => `${v}%`}
            height={28}
            tickLine={false}
            axisLine={false}
          />
          <YAxis
            type="category"
            dataKey="task"
            width={190}
            tickLine={false}
            axisLine={false}
            interval={0}
            tick={(p: {
              x?: number | string;
              y?: number | string;
              payload?: { value?: unknown };
            }) => {
              const b = byTask.get(p.payload?.value as CapBar["task"]);
              if (!b) return <g />;
              return (
                <g className="wk-usage-cap-tick">
                  <text
                    x={Number(p.x) - 8}
                    y={Number(p.y)}
                    dy="-0.25em"
                    textAnchor="end"
                    className="wk-usage-cap-name"
                  >
                    {b.label}
                  </text>
                  <text
                    x={Number(p.x) - 8}
                    y={Number(p.y)}
                    dy="1.05em"
                    textAnchor="end"
                    className="wk-usage-cap-value"
                  >
                    {b.value} · {b.status}
                  </text>
                </g>
              );
            }}
          />
          <Tooltip
            isAnimationActive={false}
            cursor={{ className: "wk-usage-cursor" }}
            content={(p) => {
              const b = p.active
                ? (p.payload?.[0]?.payload as CapBar | undefined)
                : undefined;
              return b ? (
                <Tip
                  title={b.within ? `${b.label}, part of Loads` : b.label}
                  rows={[
                    { key: "spent", label: "Spent", value: formatUsd(b.spent) },
                    ...(b.held > 0
                      ? [
                          {
                            key: "held",
                            label: "Held for questions running",
                            value: formatUsd(b.held),
                          },
                        ]
                      : []),
                    {
                      key: "cap",
                      label: "Monthly cap",
                      value: formatUsd(b.cap),
                    },
                    { key: "status", label: "Used", value: b.status },
                  ]}
                />
              ) : null;
            }}
          />
          <Bar
            dataKey="spentPct"
            stackId="cap"
            className="wk-usage-cap-bar"
            maxBarSize={14}
            background={{ className: "wk-usage-track", radius: 4 }}
            isAnimationActive={false}
            // Its end is rounded unless what running work holds follows it.
            shape={(props: RectangleProps & { payload?: CapBar }) => (
              <Rectangle
                {...props}
                radius={props.payload?.heldPct ? 0 : [0, 4, 4, 0]}
              />
            )}
          >
            {bars.map((b) => (
              <Cell key={b.task} className={`is-${b.level}`} />
            ))}
          </Bar>
          <Bar
            dataKey="heldPct"
            stackId="cap"
            className="wk-usage-cap-bar is-held"
            maxBarSize={14}
            radius={[0, 4, 4, 0]}
            isAnimationActive={false}
          >
            {bars.map((b) => (
              <Cell key={b.task} className={`is-${b.level}`} />
            ))}
          </Bar>
        </BarChart>
      </ResponsiveContainer>
    </div>
  );
}
