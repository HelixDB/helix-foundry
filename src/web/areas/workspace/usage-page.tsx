import "./usage.css";
import { Suspense, lazy } from "react";
import { useQuery } from "@tanstack/react-query";
import { Button, ButtonLink, Panel, RollingNumber } from "../../kit";
import { paths } from "../../paths";
import { useWorkspace } from "../../ui";
import { formatUsd } from "../documents/model";
import {
  DAILY_HEIGHT,
  DAY_TASKS,
  TASKS,
  capBars,
  capChartHeight,
  daysNote,
  usageDays,
  usageQuery,
  usageView,
} from "./usage";
import { errorText } from "../../api";

// The charts, with recharts, load with the page's first chart.
const DailySpendChart = lazy(() =>
  import("./usage-charts").then((m) => ({ default: m.DailySpendChart })),
);
const CapChart = lazy(() =>
  import("./usage-charts").then((m) => ({ default: m.CapChart })),
);

/**
 * Settings › Usage (hosted): this month's AI spend, its total, then two
 * charts (usage-charts.tsx), each with a table for screen readers: what
 * each UTC day spent, stacked by the tasks the backend splits by day
 * (loads and questions; the others say their month's sum in words), and
 * each capped task's spend against its cap (usage.ts). Until the month is
 * read each chart holds its place empty; when it can't be read, the page
 * says so with Retry, and a month the WFE sent without its days says so
 * in the daily chart's place. The charts stay in the accessibility tree:
 * recharts' keyboard layer focuses them (arrow keys move the tooltip), and
 * each is named by its title.
 */
export function UsagePage() {
  const { id } = useWorkspace(),
    usage = useQuery(usageQuery(id)),
    month = usage.data?.usage,
    view = usageView(month),
    days = usageDays(month),
    bars = capBars(month);
  const placeholder = (height: number) => (
    <div
      className="wk-usage-chart"
      style={{ height }}
      aria-busy={usage.isPending}
    />
  );
  return (
    <>
      {!usage.data && usage.isError && (
        <p role="alert" className="hf-form-error">
          Couldn’t load this month’s usage. {errorText(usage.error)}{" "}
          <Button
            size="sm"
            variant="ghost"
            onClick={() => void usage.refetch()}
          >
            Retry
          </Button>
        </p>
      )}
      <Panel
        title="This month"
        subtitle={
          view.resets
            ? `AI spend by UTC day. Caps start again on ${view.resets}.`
            : "AI spend by UTC day."
        }
        actions={
          <strong className="wk-usage-total" aria-busy={usage.isPending}>
            <RollingNumber value={view.total} />
          </strong>
        }
      >
        {days.kind === "unsent" ? (
          <p className="wk-note" role="status">
            Helix doesn’t report spend by day here yet: the total above and the
            caps below are this month’s.
          </p>
        ) : (
          <>
            <ul className="wk-usage-legend" aria-label="Series">
              {DAY_TASKS.map((t, i) => (
                <li key={t.key}>
                  <i
                    className={`wk-usage-swatch is-series-${i + 1}`}
                    aria-hidden
                  />
                  {t.label}
                </li>
              ))}
            </ul>
            {days.kind === "days" ? (
              <Suspense fallback={placeholder(DAILY_HEIGHT)}>
                <DailySpendChart days={days.days} />
              </Suspense>
            ) : (
              placeholder(DAILY_HEIGHT)
            )}
            <div className="hf-sr-only">
              <table>
                <caption>AI spend by UTC day this month</caption>
                <thead>
                  <tr>
                    <th scope="col">Day</th>
                    {DAY_TASKS.map((t) => (
                      <th key={t.key} scope="col">
                        {t.label}
                      </th>
                    ))}
                    <th scope="col">Total</th>
                  </tr>
                </thead>
                <tbody>
                  {(days.kind === "days" ? days.days : []).map((d) => (
                    <tr key={d.day}>
                      <th scope="row">{d.label}</th>
                      {DAY_TASKS.map((t) => (
                        <td key={t.key}>{formatUsd(d[t.key])}</td>
                      ))}
                      <td>{formatUsd(d.total)}</td>
                    </tr>
                  ))}
                </tbody>
              </table>
            </div>
            <p className="wk-note">{daysNote(month)}</p>
          </>
        )}
      </Panel>
      <Panel
        title="Monthly caps"
        subtitle="How much of each cap this month has used, counting what running questions hold."
        actions={
          <ButtonLink size="sm" variant="ghost" to={paths.settings("limits")}>
            All limits
          </ButtonLink>
        }
      >
        {bars.length ? (
          <Suspense fallback={placeholder(capChartHeight(bars.length))}>
            <CapChart bars={bars} />
          </Suspense>
        ) : (
          placeholder(capChartHeight(TASKS.length))
        )}
        <div className="hf-sr-only">
          <table>
            <caption>Spend against each monthly cap</caption>
            <thead>
              <tr>
                <th scope="col">Task</th>
                <th scope="col">Spent</th>
                <th scope="col">Held for questions running</th>
                <th scope="col">Monthly cap</th>
                <th scope="col">Used</th>
              </tr>
            </thead>
            <tbody>
              {bars.map((b) => (
                <tr key={b.task}>
                  <th scope="row">
                    {b.within ? `${b.label}, part of Loads` : b.label}
                  </th>
                  <td>{formatUsd(b.spent)}</td>
                  <td>{formatUsd(b.held)}</td>
                  <td>{formatUsd(b.cap)}</td>
                  <td>{b.status}</td>
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      </Panel>
      <p className="wk-note">
        Spend on your own model key counts too. Drafting an ontology records
        tokens, not dollars, so it has no row.
      </p>
    </>
  );
}
