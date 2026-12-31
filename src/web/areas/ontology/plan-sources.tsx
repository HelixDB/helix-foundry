import "./plan.css";
import "./split.css";
import { useMemo, useState } from "react";
import { useQuery } from "@tanstack/react-query";
import { TriangleAlert } from "lucide-react";
import {
  Button,
  DataGrid,
  FilterBar,
  SkeletonText,
  plural,
  type GridColumn,
} from "../../kit";
import { errorText } from "../../api";
import { useWorkspace } from "../../ui";
import { connectorsQuery } from "../data/data-api";
import {
  documentQueries,
  documentSetQueries,
} from "../documents/documents-api";
import type { PlanSourceRef } from "../../../shared/wfe";
import { planSourceOptions, withNamed, type SourceOption } from "./plan-forms";
import { sourceKey } from "./plan-model";
import { Callout } from "./parts";
import { isSampleConnector, isSampleSet } from "./sample";

// A subgraph plan's sources as a table-level grid: a row per source (a
// connection's table, an API source, a table file, a document set), a
// column of checkboxes per subgraph, so a source may sit in several. Add
// and Redraft show one column; the plan page one per entry.

/**
 * The sources a plan of this workspace can name (planSourceOptions), the
 * sample company's left out unless `keepSample` (the sample's own
 * ontology): loading while what they come from is read, or the first read
 * that failed, with a retry of the failed ones.
 */
export type PlanSourceOptions =
  | { state: "loading" }
  | { state: "error"; error: Error; retrying: boolean; retry: () => void }
  | { state: "ready"; options: SourceOption[] };

export function usePlanSourceOptions(keepSample: boolean): PlanSourceOptions {
  const { id } = useWorkspace();
  const connectors = useQuery(connectorsQuery(id)),
    sets = useQuery(documentSetQueries.list(id)),
    documents = useQuery(documentQueries.workspace(id));
  const options = useMemo(
    () =>
      connectors.data && sets.data && documents.data
        ? planSourceOptions({
            connectors: (connectors.data.connectors || []).filter(
              (c) => keepSample || !isSampleConnector(c),
            ),
            sets: sets.data.filter((s) => keepSample || !isSampleSet(s)),
            documents: documents.data,
          })
        : undefined,
    [connectors.data, sets.data, documents.data, keepSample],
  );
  if (options) return { state: "ready", options };
  const failed = [connectors, sets, documents].filter((q) => q.isError);
  if (failed.length === 0) return { state: "loading" };
  return {
    state: "error",
    error: failed[0].error as Error,
    retrying: failed.some((q) => q.isFetching),
    retry: () => failed.forEach((q) => void q.refetch()),
  };
}

/** What shows in the grid's place until its options are ready. */
export function PlanSourcesPending({
  sources,
}: {
  sources: Exclude<PlanSourceOptions, { state: "ready" }>;
}) {
  if (sources.state === "loading") return <SkeletonText lines={4} />;
  return (
    <Callout
      icon={TriangleAlert}
      tone="danger"
      title="Couldn’t read the workspace’s sources"
      text={errorText(sources.error)}
      action={
        <Button size="sm" pending={sources.retrying} onClick={sources.retry}>
          Retry
        </Button>
      }
    />
  );
}

/** One subgraph's column of the grid: its name, the sources it holds, and its hue. */
export type SourceColumn = {
  name: string;
  label: string;
  chosen: readonly PlanSourceRef[];
  hue?: string;
};

type Row = SourceOption & { search: string };

/**
 * The grid: `options` (with any source a column holds that they lack,
 * shown as no longer available), searchable by source or group, a
 * checkbox per column. `onToggle` gets the column, the source and whether
 * it is now in it. Read-only without `onToggle`.
 */
export function PlanSourceGrid({
  label,
  options,
  columns,
  onToggle,
  maxHeight = 360,
}: {
  label: string;
  options: readonly SourceOption[];
  columns: readonly SourceColumn[];
  onToggle?: (column: string, source: SourceOption, on: boolean) => void;
  maxHeight?: number;
}) {
  const [search, setSearch] = useState("");
  // Every source offered, then those a column holds that the workspace no
  // longer offers; and each column's sources by key.
  const all = useMemo(
    () =>
      withNamed(
        options,
        columns.flatMap((c) => c.chosen),
      ).map(
        (o): Row => ({
          ...o,
          search: `${o.label} ${o.group}`.toLowerCase(),
        }),
      ),
    [options, columns],
  );
  const held = useMemo(
    () =>
      new Map(
        columns.map((c) => [
          c.name,
          new Set(c.chosen.map(sourceKey).filter((k) => k !== null)),
        ]),
      ),
    [columns],
  );
  const needle = search.trim().toLowerCase(),
    rows = needle ? all.filter((r) => r.search.includes(needle)) : all;
  const grid: GridColumn<Row>[] = [
    {
      key: "label",
      label: "Source",
      width: 260,
      render: (r) => (
        <span className="on-cell-text" title={r.detail || r.label}>
          {r.label}
        </span>
      ),
    },
    {
      key: "group",
      label: "From",
      width: 200,
      render: (r) => (
        <span className="on-cell-text on-muted" title={r.group}>
          {r.group}
        </span>
      ),
    },
    ...columns.map(
      (c): GridColumn<Row> => ({
        key: `in:${c.name}`,
        label: (
          <span className="on-plan-column">
            {c.hue && (
              <span
                className="on-plan-hue"
                style={{ background: c.hue }}
                aria-hidden
              />
            )}
            {c.label}
          </span>
        ),
        width: 140,
        align: "center",
        sortValue: (r) => !!held.get(c.name)?.has(r.key),
        render: (r) => (
          <label className="checkbox">
            <input
              type="checkbox"
              checked={!!held.get(c.name)?.has(r.key)}
              disabled={!onToggle}
              aria-label={`${r.label} (${r.group}) in ${c.label}`}
              onChange={(e) => onToggle?.(c.name, r, e.target.checked)}
            />
          </label>
        ),
      }),
    ),
  ];
  return (
    <div className="on-plan-sources">
      <FilterBar
        className="on-split-filters"
        search={{
          value: search,
          onChange: setSearch,
          placeholder: "Search sources",
        }}
        count={
          rows.length === all.length
            ? plural(all.length, "source")
            : `${rows.length} of ${plural(all.length, "source")}`
        }
      />
      <DataGrid
        label={label}
        rows={rows}
        getRowKey={(r) => r.key}
        rowHeight={40}
        maxHeight={maxHeight}
        emptyText={
          all.length
            ? "No source matches."
            : "Nothing to draft from yet: connect your data or upload documents first."
        }
        columns={grid}
      />
    </div>
  );
}
