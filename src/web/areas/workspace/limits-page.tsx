import "./limits.css";
import { useQuery } from "@tanstack/react-query";
import { ChevronRight } from "lucide-react";
import { Link } from "react-router-dom";
import { Tag } from "../../kit";
import { cx } from "../../kit/util";
import { paths } from "../../paths";
import { LoadFailed, useWorkspace } from "../../ui";
import { connectorsQuery } from "../data/data-api";
import {
  documentQueries,
  documentSetQueries,
} from "../documents/documents-api";
import {
  PLACEHOLDER,
  heldCounts,
  limitSections,
  type LimitRow,
} from "./limits";
import { Meter } from "./meter";
import { saysAiUsed, usageQuery } from "./usage";

/**
 * Settings › Limits (hosted), read-only: the fixed limits every workspace
 * has, one table whose columns line up down the page, each row a limit's
 * name (and a line more), what is used of it where something counts against
 * it, and the limit. Every section (limits.ts) is a disclosure, the first
 * open, whose head says when a limit in it is near or at its end. The
 * limits come from the usage query Settings › Usage reads too; the counts
 * from the workspace's uploads, its document sets and its connectors, which
 * other pages share. Until each is read its values are dashes and its bars
 * empty; limits that can't be read say so with Retry.
 */
export function LimitsPage() {
  const { id } = useWorkspace(),
    query = useQuery(usageQuery(id)),
    documents = useQuery(documentQueries.workspace(id)),
    sets = useQuery(documentSetQueries.list(id)),
    connectors = useQuery(connectorsQuery(id)),
    // Unset until read, null once a list couldn't be.
    read = <T,>(q: { data?: T; isError: boolean }) =>
      q.isError && q.data === undefined ? null : q.data,
    sources = read(connectors),
    sections = limitSections(
      query.data?.limits,
      heldCounts(
        read(documents),
        read(sets),
        sources && (sources.connectors || []),
      ),
    ),
    busy =
      query.isPending ||
      documents.isPending ||
      sets.isPending ||
      connectors.isPending;
  return (
    <>
      {!query.data && query.isError && (
        <LoadFailed
          what="the limits"
          error={query.error}
          retry={query.refetch}
        />
      )}
      <div className="hf-panel wk-limit-sections">
        {sections.map((s, i) => (
          <details key={s.label} className="wk-limit-section" open={i === 0}>
            <summary>
              <ChevronRight
                className="wk-limit-chevron"
                size={16}
                aria-hidden
              />
              <h3>{s.label}</h3>
              <span className="wk-limit-count">{s.rows.length} limits</span>
              {s.level !== "room" && (
                <Tag tone={s.level === "full" ? "danger" : "warning"}>
                  {s.level === "full" ? "At a limit" : "Near a limit"}
                </Tag>
              )}
            </summary>
            <LimitTable caption={s.label} rows={s.rows} busy={busy} />
          </details>
        ))}
      </div>
      {saysAiUsed(query.data) && (
        <p className="wk-note">
          How much of its plan’s AI the workspace has used is under{" "}
          <Link to={paths.settings("usage")}>Usage</Link>.
        </p>
      )}
    </>
  );
}

/**
 * Limits as a table of three columns, the same widths in every table so
 * they line up: the name and its line more; what is used, as a bar and
 * the amount, where something counts against the limit; and the limit. The
 * column heads are for screen readers, as each row says what it is.
 */
function LimitTable({
  caption,
  rows,
  busy,
}: {
  caption: string;
  rows: LimitRow[];
  busy: boolean;
}) {
  return (
    <table className="wk-limit-table" aria-busy={busy}>
      <caption className="hf-sr-only">{caption}</caption>
      <colgroup>
        <col />
        <col className="wk-limit-col-use" />
        <col className="wk-limit-col-limit" />
      </colgroup>
      <thead className="hf-sr-only">
        <tr>
          <th scope="col">Name</th>
          <th scope="col">Used</th>
          <th scope="col">Limit</th>
        </tr>
      </thead>
      <tbody>
        {rows.map((r) => (
          <tr key={r.key}>
            <th scope="row">
              <span className="wk-limit-label">{r.label}</span>
              {r.hint && <small className="wk-limit-hint">{r.hint}</small>}
            </th>
            <td className="wk-limit-use">
              {r.use && (
                <div className="wk-limit-meter">
                  <Meter
                    label={r.label}
                    fill={r.use.fill}
                    level={r.use.level}
                    said={r.use.said}
                  />
                  <span
                    className={cx(
                      "wk-limit-used",
                      `is-${r.use.level}`,
                      r.use.used === PLACEHOLDER && "is-empty",
                    )}
                  >
                    {r.use.used}
                  </span>
                </div>
              )}
            </td>
            <td
              className={cx(
                "wk-limit-value",
                r.limit === PLACEHOLDER && "is-empty",
              )}
            >
              {r.limit}
            </td>
          </tr>
        ))}
      </tbody>
    </table>
  );
}
