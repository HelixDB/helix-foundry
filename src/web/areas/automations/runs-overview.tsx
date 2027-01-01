import { SHOWS_COST } from "../../../shared/deployment";
import "./automations.css";
import { Suspense, lazy, type ReactNode } from "react";
import { useQuery } from "@tanstack/react-query";
import { Plus, Zap } from "lucide-react";
import {
  Button,
  ButtonLink,
  EmptyState,
  RollingNumber,
  Section,
  Segmented,
  SkeletonText,
  useStoredState,
} from "../../kit";
import { RefreshFailed, useWorkspace } from "../../ui";
import { automationsUnavailable, here, usdText } from "./model";
import { automationPaths as paths } from "./paths";
import { automationQueries } from "./queries";
import { errorText } from "../../api";

// The workspace's agent runs of the last 7 or 30 days, for Settings ›
// Observability: how many succeeded, failed or wait for someone, what they
// spent, and by day (the chart lazy-loaded, recharts staying out of the
// main bundle). It reads the workspace itself, so it takes no props; its
// own heading is the section's.

const RunsChart = lazy(() => import("./runs-chart"));

const WINDOWS = [
  { value: "7", label: "7 days" },
  { value: "30", label: "30 days" },
];

/**
 * One figure of the runs: what it counts, its number (rolling to a new
 * window's or a poll's), and more in words.
 */
function Stat({
  label,
  value,
  note,
  tone,
}: {
  label: string;
  value: number | string;
  note?: string;
  tone?: "failed" | "waiting";
}) {
  return (
    <div className={tone ? `au-stat is-${tone}` : "au-stat"}>
      <dt className="au-stat-label">{label}</dt>
      <dd className="au-stat-value">
        <RollingNumber value={value} />
      </dd>
      {note && <dd className="au-stat-note">{note}</dd>}
    </div>
  );
}

export function AgentRunsOverview() {
  const { id: ws } = useWorkspace();
  const [windowDays, setWindowDays] = useStoredState(
    "foundry.automations.days",
    "7",
  );
  const days = windowDays === "30" ? 30 : 7;
  const query = useQuery(automationQueries.overview(ws, days, here()));
  // The section beside Observability's others: its title, what it counts
  // and the window, then the body.
  const section = (body: ReactNode, busy?: boolean) => (
    <Section
      id="agent-runs"
      title="Agent runs"
      description="Every agent’s runs, by the day each started."
      actions={
        <Segmented
          label="Runs of the last"
          value={String(days)}
          options={WINDOWS}
          onChange={setWindowDays}
        />
      }
    >
      <div className="au-overview-body" aria-busy={busy || undefined}>
        {body}
      </div>
    </Section>
  );
  if (query.isPending) return section(<SkeletonText lines={4} />);
  if (!query.data)
    return section(
      automationsUnavailable(query.error) ? (
        <EmptyState
          icon={Zap}
          title="Agents aren’t available here"
          text="They are off for this Foundry."
        />
      ) : (
        <EmptyState
          icon={Zap}
          title="Couldn’t read the runs"
          text={errorText(query.error)}
          action={<Button onClick={() => void query.refetch()}>Retry</Button>}
        />
      ),
    );
  if (!query.data.automations?.length)
    return section(
      <EmptyState
        illustration="agents"
        title="No agents yet"
        text="Their runs show here: how many succeeded, failed or wait for someone."
        action={
          query.data.canCreate && (
            <ButtonLink
              to={paths.newAutomation()}
              variant="primary"
              icon={Plus}
            >
              New agent
            </ButtonLink>
          )
        }
      />,
    );
  const summary = query.data.summary,
    totals = summary?.totals || {},
    waiting = totals.waiting || 0;
  return section(
    <>
      <RefreshFailed query={query} />
      <dl className="au-stats">
        <Stat
          label="Runs"
          value={totals.runs || 0}
          note={`in the last ${days} days`}
        />
        <Stat
          label="Succeeded"
          value={totals.succeeded || 0}
          note={
            totals.runs
              ? `${Math.round(((totals.succeeded || 0) / totals.runs) * 100)}% of runs`
              : undefined
          }
        />
        <Stat
          label="Failed"
          value={totals.failed || 0}
          tone={totals.failed ? "failed" : undefined}
        />
        <Stat
          label="Waiting for someone"
          value={waiting}
          note="actions its owner runs or dismisses"
          tone={waiting ? "waiting" : undefined}
        />
        {SHOWS_COST && (
          <Stat
            label="Spend"
            value={usdText(totals.usdMicros)}
            note="by its Founder steps"
          />
        )}
      </dl>
      {!!summary?.byDay?.length && (
        <Suspense fallback={<div className="au-chart" aria-busy="true" />}>
          <RunsChart days={summary.byDay} />
        </Suspense>
      )}
    </>,
    query.isPlaceholderData,
  );
}
