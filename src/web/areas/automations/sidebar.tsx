import "./automations.css";
import { useState } from "react";
import { Link, useLocation } from "react-router-dom";
import { useInfiniteQuery, useQuery } from "@tanstack/react-query";
import { ChevronRight, Plus } from "lucide-react";
import type { FoundryAutomation } from "../../../shared/wfe";
import {
  Button,
  ButtonLink,
  SkeletonText,
  StatusDot,
  cx,
  formatRelative,
  useNow,
  useStoredState,
} from "../../kit";
import { useWorkspace } from "../../ui";
import {
  automationPaths as paths,
  openAutomation,
  openAutomationRun,
} from "./paths";
import { automationsUnavailable, isLiveRun } from "./model";
import { RUN_POLL_MS, automationQueries } from "./queries";
import { RUN_STATUS, automationStatus } from "./parts";

// The Agents section's list, in the shell's sidebar under the sections on
// every /agents page (shell.ts), above the threads: its head, "Agents" with
// New agent (+), then the workspace's agents by recency, each with its
// status as a dot and when it last ran, and a chevron that opens its runs
// under it, newest first, RUNS_SHOWN at a time. The open agent's runs are
// open; others stay open as the person left them, per browser. The shell
// renders it outside the page's routes: it reads the open agent and run
// from the path and the lists from the queries the pages share.

/** Runs shown under an agent at first, and how many more each Show more adds. */
const RUNS_SHOWN = 10;

export function AutomationList({ onNavigate }: { onNavigate?: () => void }) {
  const { id: ws } = useWorkspace(),
    { pathname } = useLocation(),
    now = useNow(60_000);
  const list = useQuery(automationQueries.list(ws));
  const open = openAutomation(pathname),
    openRun = openAutomationRun(pathname);
  const all = list.data?.automations || [];
  // The agents whose runs the person opened, space-separated ids (unique
  // across workspaces); the open agent's are open too until they close them.
  const [stored, setStored] = useStoredState(
    "foundry.automations.sidebar.expanded.v1",
    "",
  );
  const [closedOpen, setClosedOpen] = useState<string>();
  const expandedIds = stored.split(" ").filter(Boolean);
  const isExpanded = (id: string) =>
    expandedIds.includes(id) || (id === open && closedOpen !== open);
  const toggle = (id: string) => {
    const was = isExpanded(id);
    if (id === open) setClosedOpen(was ? open : undefined);
    // Ids this workspace's list lacks (deleted, or another workspace's) go.
    setStored(
      all
        .map((a) => a.id)
        .filter((x) => (x === id ? !was : expandedIds.includes(x)))
        .join(" "),
    );
  };
  const row = (a: FoundryAutomation) => {
    const on = a.id === open,
      expanded = isExpanded(a.id),
      status = automationStatus(a),
      name = a.name || "Untitled",
      runsId = `au-runs-${a.id}`;
    return (
      <li key={a.id}>
        <div className={cx("au-item", on && !openRun && "is-active")}>
          <button
            type="button"
            className="au-item-toggle"
            aria-expanded={expanded}
            aria-controls={runsId}
            aria-label={`Runs of ${name}`}
            title={expanded ? "Hide runs" : "Show runs"}
            onClick={() => toggle(a.id)}
          >
            <ChevronRight size={14} aria-hidden />
          </button>
          <Link
            to={paths.automation(a.id)}
            onClick={onNavigate}
            className="au-item-link"
            aria-current={on ? (openRun ? "true" : "page") : undefined}
            title={a.name}
          >
            <span className="au-item-title">
              <StatusDot status={status.dot} label={status.label} />
              <span>{name}</span>
            </span>
            <small>
              {a.lastRun?.createdAt
                ? `Ran ${formatRelative(a.lastRun.createdAt, now)}`
                : "Never run"}
            </small>
          </Link>
        </div>
        {expanded && (
          <AgentRuns
            id={runsId}
            automation={a}
            name={name}
            openRun={on ? openRun : undefined}
            now={now}
            onNavigate={onNavigate}
          />
        )}
      </li>
    );
  };
  return (
    <div className="au-panel">
      <div className="au-panel-head">
        <h2 className="au-panel-title">Agents</h2>
        {list.data?.canCreate && (
          <ButtonLink
            to={paths.newAutomation()}
            icon={Plus}
            variant="ghost"
            size="sm"
            aria-label="New agent"
            title="New agent"
            onClick={onNavigate}
          />
        )}
      </div>
      <nav className="au-list" aria-label="Agents">
        {list.isPending ? (
          <div className="au-note" aria-busy="true">
            <SkeletonText lines={3} />
          </div>
        ) : list.isError && automationsUnavailable(list.error) ? (
          <p className="au-note">Agents aren’t available here.</p>
        ) : list.isError ? (
          <p className="au-note" role="alert">
            Couldn’t read the agents: {list.error.message}{" "}
            <button
              type="button"
              className="au-retry"
              onClick={() => void list.refetch()}
            >
              Retry
            </button>
          </p>
        ) : !all.length ? (
          <p className="au-note">
            No agents yet. Start one from a template, or ask Founder to set one
            up.
          </p>
        ) : (
          <ul aria-label="Agents">{all.map(row)}</ul>
        )}
      </nav>
    </div>
  );
}

/**
 * An agent's runs under its row: the newest RUNS_SHOWN, then Show more
 * reveals RUNS_SHOWN more, reading the next page (50) once the ones read
 * run out. The open run shows once read, however far down. Read again
 * while one of them, or the agent's newest, is live; its page's runs list
 * shares the query.
 */
function AgentRuns({
  id,
  automation: a,
  name,
  openRun,
  now,
  onNavigate,
}: {
  id: string;
  automation: FoundryAutomation;
  name: string;
  openRun?: string;
  now: number;
  onNavigate?: () => void;
}) {
  const { id: ws } = useWorkspace();
  const [shown, setShown] = useState(RUNS_SHOWN);
  const runs = useInfiniteQuery({
    ...automationQueries.runs(ws, a.id),
    refetchInterval: (q) =>
      isLiveRun(a.lastRun) ||
      q.state.data?.pages.some((p) => p.runs?.some(isLiveRun))
        ? RUN_POLL_MS
        : false,
  });
  const all = runs.data?.pages.flatMap((p) => p.runs || []) || [];
  const at = all.findIndex((r) => r.id === openRun),
    visible = Math.max(shown, Math.ceil((at + 1) / RUNS_SHOWN) * RUNS_SHOWN),
    more = all.length > visible || runs.hasNextPage;
  if (runs.isPending)
    return (
      <div id={id} className="au-runs-note" aria-busy="true">
        <SkeletonText lines={2} />
      </div>
    );
  if (runs.isError)
    return (
      <p id={id} className="au-runs-note" role="alert">
        Couldn’t read its runs.{" "}
        <button
          type="button"
          className="au-retry"
          onClick={() => void runs.refetch()}
        >
          Retry
        </button>
      </p>
    );
  if (!all.length)
    return (
      <p id={id} className="au-runs-note">
        No runs yet.
      </p>
    );
  return (
    <div id={id} className="au-item-runs">
      <ul aria-label={`Runs of ${name}`}>
        {all.slice(0, visible).map((r) => {
          const s = RUN_STATUS[r.status || "queued"],
            on = r.id === openRun;
          return (
            <li key={r.id}>
              <Link
                to={paths.automationRun(a.id, r.id)}
                onClick={onNavigate}
                className={cx("au-run-item", on && "is-active")}
                aria-current={on ? "page" : undefined}
              >
                <StatusDot status={s.status} label={s.label} />
                <span className="au-run-item-label">{s.label}</span>
                <small>
                  {r.createdAt ? formatRelative(r.createdAt, now) : ""}
                </small>
              </Link>
            </li>
          );
        })}
      </ul>
      {more && (
        <Button
          size="sm"
          variant="ghost"
          className="au-runs-more"
          pending={runs.isFetchingNextPage}
          onClick={() => {
            setShown(visible + RUNS_SHOWN);
            if (all.length < visible + RUNS_SHOWN && runs.hasNextPage)
              void runs.fetchNextPage();
          }}
        >
          Show more
        </Button>
      )}
    </div>
  );
}
