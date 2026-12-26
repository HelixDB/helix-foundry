import "./limits.css";
import { useQuery } from "@tanstack/react-query";
import { ChevronRight } from "lucide-react";
import { Button, ButtonLink, Panel, Tag } from "../../kit";
import { cx } from "../../kit/util";
import { paths } from "../../paths";
import { useWorkspace } from "../../ui";
import { connectorsQuery } from "../data/data-api";
import {
  documentQueries,
  documentSetQueries,
} from "../documents/documents-api";
import { PLACEHOLDER, heldCounts, limitsView, type LimitRow } from "./limits";
import { usageQuery } from "./usage";
import { errorText } from "../../api";

/**
 * Settings › Limits (hosted), read-only: one table whose columns line up
 * down the page, each row a limit's name (and a line more), what is used
 * of it where something counts against it, and the limit. This month's
 * spend against each monthly cap is open; every other section (limits.ts)
 * is a disclosure, closed until opened, whose head says when a limit in it
 * is near or at its end. The month and the limits come from the usage
 * query Settings › Usage reads too; the counts from the workspace's
 * uploads, its document sets and its connectors, which other pages share.
 * Until each is read its values are dashes and its bars empty; when the
 * usage can't be read, the page says so with Retry, and an answer without
 * the fixed limits says so.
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
    view = limitsView(
      query.data?.usage,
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
        <p role="alert" className="hf-form-error">
          Couldn’t load the limits. {errorText(query.error)}{" "}
          <Button
            size="sm"
            variant="ghost"
            onClick={() => void query.refetch()}
          >
            Retry
          </Button>
        </p>
      )}
      {query.data && !query.data.limits && (
        <p className="wk-note" role="status">
          Helix doesn’t report its fixed limits here yet: only the monthly caps
          show.
        </p>
      )}
      <Panel
        title="This month"
        subtitle={`AI spend against each monthly cap, counting what running questions hold. Resets on ${view.resets || "the first of the month"} (UTC).`}
        actions={
          <ButtonLink size="sm" variant="ghost" to={paths.settings("usage")}>
            Spend by day
          </ButtonLink>
        }
        padded={false}
      >
        <LimitTable
          caption="This month"
          rows={view.month}
          busy={query.isPending}
          head
        />
      </Panel>
      <div className="hf-panel wk-limit-sections">
        {view.sections.map((s) => (
          <details key={s.label} className="wk-limit-section">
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
    </>
  );
}

/**
 * Limits as a table of three columns, the same widths in every table so
 * they line up: the name and its line more; what is used, as a bar and
 * the amount, where something counts against the limit (what running
 * questions hold shows paler after the spend); and the limit. The bar is
 * a `meter` whose value text says it all, so a screen reader hears the
 * numbers and the status, never a colour. Only the first table shows its
 * column heads; the others keep them for screen readers.
 */
function LimitTable({
  caption,
  rows,
  busy,
  head = false,
}: {
  caption: string;
  rows: LimitRow[];
  busy: boolean;
  head?: boolean;
}) {
  return (
    <table className="wk-limit-table" aria-busy={busy}>
      <caption className="hf-sr-only">{caption}</caption>
      <colgroup>
        <col />
        <col className="wk-limit-col-use" />
        <col className="wk-limit-col-limit" />
      </colgroup>
      <thead className={cx(!head && "hf-sr-only")}>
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
              {r.use?.note && (
                <small className="wk-limit-hint">{r.use.note}</small>
              )}
            </th>
            <td className="wk-limit-use">
              {r.use && (
                <div className="wk-limit-meter">
                  <span
                    className="wk-limit-bar"
                    role="meter"
                    aria-label={r.label}
                    aria-valuemin={0}
                    aria-valuemax={100}
                    aria-valuenow={Math.round((r.use.fill + r.use.held) * 100)}
                    aria-valuetext={r.use.said}
                  >
                    <span
                      className={cx("wk-limit-fill", `is-${r.use.level}`)}
                      style={{ width: `${r.use.fill * 100}%` }}
                    />
                    {r.use.held > 0 && (
                      <span
                        className={cx(
                          "wk-limit-fill",
                          "is-held",
                          `is-${r.use.level}`,
                        )}
                        style={{ width: `${r.use.held * 100}%` }}
                      />
                    )}
                  </span>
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
