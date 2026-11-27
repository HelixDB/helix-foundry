import "../dashboards/dashboards.css";
import { Link, useLocation } from "react-router-dom";
import { useQuery } from "@tanstack/react-query";
import { Eye, EyeOff } from "lucide-react";
import { SkeletonText, cx, formatRelative, useNow } from "../../kit";
import { useWorkspace } from "../../ui";
import { findingQueries } from "./api";
import {
  ALL_STATUSES,
  FINDING_TABS,
  GROUPS,
  GROUP_LABELS,
  KIND_LABELS,
  OPEN_STATUSES,
  TAB_LABELS,
  decisionsLocation,
  findingTitle,
  groupFindings,
  statusLabel,
  tabCounts,
  type Finding,
} from "./model";
import { decisionsPaths as paths } from "./paths";

// The Decisions section's list, in the shell's sidebar under the sections
// while the section is open: the three tabs with how many are open, then the
// tab's findings by where they stand (New, Kept, No longer holds; Dismissed
// behind a toggle). The shell renders it outside the page's routes: it reads
// the ontology, tab and open finding from the address and the lists from the
// queries the pages share.

export function DecisionsList({ onNavigate }: { onNavigate?: () => void }) {
  const { id: ws } = useWorkspace(),
    { pathname, search } = useLocation(),
    now = useNow(60_000);
  const at = decisionsLocation(pathname, search);
  const o = at?.ontologyId ?? "";
  const list = useQuery({
    ...findingQueries.list(ws, o, {
      tab: at?.tab,
      goalId: at?.goalId,
      status: at?.dismissed ? ALL_STATUSES : OPEN_STATUSES,
    }),
    enabled: !!at,
  });
  const summary = useQuery({
    ...findingQueries.summary(ws),
    enabled: !!at,
  });
  if (!at)
    return (
      <div className="db-panel">
        <p className="db-note">Opening your decisions…</p>
      </div>
    );
  const mine = summary.data?.find((s) => s.ontologyId === o);
  const view = { tab: at.tab, goalId: at.goalId, dismissed: at.dismissed };
  const row = (f: Finding) => {
    const on = f.base.fingerprint === at.fingerprint;
    return (
      <li key={f.base.fingerprint}>
        <Link
          to={paths.finding(o, f.base.fingerprint, view)}
          onClick={onNavigate}
          className={cx("db-item", on && "is-active")}
          aria-current={on ? "page" : undefined}
          title={findingTitle(f)}
        >
          <span className="db-item-title">{findingTitle(f)}</span>
          <small>
            {KIND_LABELS[f.kind]} · {statusLabel(f)}
            {f.base.lastSeenAt
              ? ` · ${formatRelative(f.base.lastSeenAt, now)}`
              : ""}
          </small>
        </Link>
      </li>
    );
  };
  const groups = groupFindings(list.data?.findings ?? []);
  return (
    <div className="db-panel">
      <nav className="db-list" aria-label="Decisions">
        <section className="db-group">
          <h2>Show</h2>
          <ul aria-label="Tabs">
            {FINDING_TABS.map((tab) => {
              const n = tabCounts(mine, tab);
              const on = tab === at.tab;
              return (
                <li key={tab}>
                  <Link
                    to={paths.ontologyDecisions(o, {
                      tab,
                      dismissed: at.dismissed,
                    })}
                    onClick={onNavigate}
                    className={cx("db-item", on && "is-active")}
                    aria-current={on && !at.fingerprint ? "page" : undefined}
                  >
                    <span className="db-item-title">{TAB_LABELS[tab]}</span>
                    <small>
                      {n.open ? `${n.open} open` : "None open"}
                      {n.new ? ` · ${n.new} new` : ""}
                    </small>
                  </Link>
                </li>
              );
            })}
          </ul>
        </section>
        {list.isPending ? (
          <div className="db-note" aria-busy="true">
            <SkeletonText lines={3} />
          </div>
        ) : list.isError ? (
          <p className="db-note" role="alert">
            Couldn’t read the findings: {list.error.message}{" "}
            <button
              type="button"
              className="db-retry"
              onClick={() => void list.refetch()}
            >
              Retry
            </button>
          </p>
        ) : (
          GROUPS.filter((g) => g !== "dismissed" || at.dismissed).map((g) =>
            groups[g].length ? (
              <section key={g} className="db-group">
                <h2>{GROUP_LABELS[g]}</h2>
                <ul aria-label={GROUP_LABELS[g]}>{groups[g].map(row)}</ul>
              </section>
            ) : null,
          )
        )}
        <Link
          className="db-retry dd-toggle"
          to={
            at.fingerprint
              ? paths.finding(o, at.fingerprint, {
                  ...view,
                  dismissed: !at.dismissed,
                })
              : paths.ontologyDecisions(o, {
                  ...view,
                  dismissed: !at.dismissed,
                })
          }
          onClick={onNavigate}
        >
          {at.dismissed ? <EyeOff size={12} /> : <Eye size={12} />}{" "}
          {at.dismissed ? "Hide dismissed" : "Show dismissed"}
        </Link>
      </nav>
    </div>
  );
}
