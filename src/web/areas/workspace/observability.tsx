import "./observability.css";
import { Link } from "react-router-dom";
import { useQuery } from "@tanstack/react-query";
import { FOUNDER, SELF_HOSTED } from "../../../shared/deployment";
import {
  Button,
  ButtonLink,
  KeyValue,
  Panel,
  Section,
  SkeletonText,
  StatusBadge,
  formatDate,
  formatNumber,
} from "../../kit";
import { paths } from "../../paths";
import { useWorkspace } from "../../ui";
import { agentQueries } from "../agent/queries";
import { AgentRunsOverview } from "../automations/runs-overview";
import { publicLinks } from "../dashboards/public-links";
import { dashboardQueries } from "../dashboards/queries";
import { lastLoadBadge } from "../ontology/parts";
import { ontologyQueries } from "../ontology/queries";
import { ontologyName } from "../ontology/scope";
import { usageQuery, usageView } from "./usage";
import { errorText } from "../../api";

/** One figure: what it counts, its number, and more in words. */
function Stat({
  label,
  value,
  note,
}: {
  label: string;
  value: string;
  note?: string;
}) {
  return (
    <div className="wk-obs-stat">
      <dt>{label}</dt>
      <dd className="wk-obs-value">{value}</dd>
      {note && <dd className="wk-obs-note">{note}</dd>}
    </div>
  );
}

/**
 * Settings › Observability: what the workspace's ontologies, dashboards,
 * Founder threads and agents are doing, and what its AI spent this month,
 * from the lists the other pages read (no read of its own): the figures,
 * the agents' runs (AgentRunsOverview), this month's spend by task (hosted,
 * as Usage) and each ontology's last load. A figure still being read, or
 * that can't be, is a dash. Threads are the caller's, in a Founder build,
 * counted from their first page (50, then "50+"); "published" counts
 * dashboards' live public links, where the build has them.
 */
export function ObservabilityPage() {
  const { id: ws } = useWorkspace(),
    list = useQuery(ontologyQueries.list(ws)),
    ontologies = list.data?.ontologies,
    dashboards = useQuery(dashboardQueries.list(ws)).data?.dashboards,
    threads = useQuery({ ...agentQueries.threads(ws), enabled: FOUNDER }).data,
    usage = useQuery({ ...usageQuery(ws), enabled: !SELF_HOSTED });
  const view = usageView(usage.data?.usage),
    loaded = ontologies?.filter((o) => o.currentLoad).length,
    pinned = dashboards?.filter((d) => d.pinned).length,
    published = dashboards?.filter(
      (d) => d.share?.status === "FOUNDRY_DASHBOARD_SHARE_STATUS_LIVE",
    ).length;
  return (
    <>
      <dl className="wk-obs-stats" aria-label="At a glance">
        <Stat
          label="Ontologies"
          value={ontologies ? formatNumber(ontologies.length) : "—"}
          note={loaded === undefined ? undefined : `${loaded} loaded`}
        />
        <Stat
          label="Dashboards"
          value={dashboards ? formatNumber(dashboards.length) : "—"}
          note={
            pinned === undefined
              ? undefined
              : [
                  `${pinned} pinned`,
                  ...(publicLinks ? [`${published} published`] : []),
                ].join(" · ")
          }
        />
        {FOUNDER && threads !== "off" && (
          <Stat
            label="Threads"
            value={
              threads
                ? formatNumber(threads.threads?.length || 0) +
                  (threads.nextPageToken ? "+" : "")
                : "—"
            }
            note="Your Founder chats"
          />
        )}
        {!SELF_HOSTED && (
          <Stat
            label="AI spend"
            value={!usage.data && usage.isError ? "Unavailable" : view.total}
            note="This month"
          />
        )}
      </dl>
      <AgentRunsOverview />
      {!SELF_HOSTED && (
        <Section
          title="AI spend this month"
          description={
            view.resets ? `Caps start again on ${view.resets}.` : undefined
          }
          actions={
            <ButtonLink size="sm" to={paths.settings("usage")}>
              Usage
            </ButtonLink>
          }
        >
          <Panel>
            <KeyValue
              columns={2}
              items={view.rows.map((r) => ({
                label: r.label,
                value: r.spent + (r.cap?.of ? " " + r.cap.of : ""),
              }))}
            />
          </Panel>
        </Section>
      )}
      <Section
        title="Ontologies"
        description="Each one’s last load."
        actions={
          <ButtonLink size="sm" to={paths.ontologies()}>
            Ontologies
          </ButtonLink>
        }
      >
        <Panel padded={false}>
          {list.isPending ? (
            <div className="wk-pad">
              <SkeletonText lines={3} />
            </div>
          ) : !ontologies ? (
            <p role="alert" className="wk-pad hf-form-error">
              Couldn’t load the ontologies. {errorText(list.error)}{" "}
              <Button
                size="sm"
                variant="ghost"
                onClick={() => void list.refetch()}
              >
                Retry
              </Button>
            </p>
          ) : !ontologies.length ? (
            <p className="wk-pad wk-note">No ontologies yet.</p>
          ) : (
            <ul className="wk-obs-list">
              {ontologies.map((o) => {
                const load = lastLoadBadge(o);
                return (
                  <li key={o.id}>
                    <Link to={paths.ontology(o.id)} className="wk-obs-row">
                      <span className="wk-obs-name">
                        {ontologyName(o)}
                        <small>
                          {[
                            o.databaseName || o.tenantId,
                            o.lastLoad?.finishedAt &&
                              formatDate(o.lastLoad.finishedAt),
                          ]
                            .filter(Boolean)
                            .join(" · ")}
                        </small>
                      </span>
                      <StatusBadge
                        size="sm"
                        status={load.status}
                        label={load.label}
                      />
                    </Link>
                  </li>
                );
              })}
            </ul>
          )}
        </Panel>
      </Section>
    </>
  );
}
