import "./automations.css";
import { Link, useLocation } from "react-router-dom";
import { useQuery } from "@tanstack/react-query";
import { Plus } from "lucide-react";
import type { FoundryAutomation } from "../../../shared/wfe";
import {
  ButtonLink,
  RelativeTime,
  SkeletonText,
  StatusDot,
  cx,
} from "../../kit";
import { useWorkspace } from "../../ui";
import { automationPaths as paths, openAutomation } from "./paths";
import { automationsUnavailable } from "./model";
import { automationQueries } from "./queries";
import { automationStatus } from "./parts";
import { errorText } from "../../api";

// The Agents section's list, in the shell's sidebar under the sections on
// every /agents page (shell.ts), above the threads: its head, "Agents" with
// New agent (+), then the workspace's agents by recency, each with its
// status as a dot and when it last ran. Runs are on the agent's Runs tab.
// The shell renders it outside the page's routes: it reads the open agent
// from the path and the list from the query the pages share.

export function AutomationList({ onNavigate }: { onNavigate?: () => void }) {
  const { id: ws } = useWorkspace(),
    { pathname } = useLocation();
  const list = useQuery(automationQueries.list(ws));
  const open = openAutomation(pathname),
    all = list.data?.automations || [];
  const row = (a: FoundryAutomation) => {
    const on = a.id === open,
      status = automationStatus(a);
    return (
      <li key={a.id}>
        <Link
          to={paths.automation(a.id)}
          onClick={onNavigate}
          className={cx("au-item", on && "is-active")}
          aria-current={on ? "page" : undefined}
          title={a.name}
        >
          <span className="au-item-title">
            <StatusDot status={status.dot} label={status.label} />
            <span>{a.name || "Untitled"}</span>
          </span>
          <small>
            {a.lastRun?.createdAt ? (
              <RelativeTime value={a.lastRun.createdAt} prefix="Ran " />
            ) : (
              "Never run"
            )}
          </small>
        </Link>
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
            Couldn’t read the agents. {errorText(list.error)}{" "}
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
