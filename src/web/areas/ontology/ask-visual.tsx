import "./ask-visual.css";
import {
  Suspense,
  lazy,
  useId,
  useMemo,
  useState,
  type ReactNode,
} from "react";
import { Link } from "react-router-dom";
import { ChevronDown, ChevronUp } from "lucide-react";
import type { EntityRef } from "../../../shared/foundry-read";
import type { Naming } from "../explore/naming";
import {
  Button,
  DataGrid,
  RollingNumber,
  Segmented,
  Skeleton,
  formatNumber,
  plural,
  type GridColumn,
  NoValue,
} from "../../kit";
import type {
  OntologyQuery,
  QueryOutput,
  VisualKind,
} from "../../../shared/wfe";
import {
  cellText,
  chartHeight,
  visualPlan,
  type VisualCell,
  type VisualTable,
} from "./ask-visuals";

// A query result as Ask shows it (visualPlan): its title, then one figure,
// a chart with its table a toggle away (helix-foundry's Analyst result), or
// the table, then how much of the whole it holds and, in an answer, the way
// to the step that ran its query. Tables are the kit's DataGrid, sortable,
// their first rows shown and the rest a click away; an entity a row names
// links to its page, reading the question's load. Every value renders as
// text, a document's in a muted style, never as markup or a link of its own.

const AskChart = lazy(() =>
  import("./ask-chart").then((m) => ({ default: m.AskChart })),
);

// A chart's bars beyond these are left to the table.
export const MAX_BARS = 15;
const PREVIEW = 8,
  HEAD = 36,
  ROW = 34;

type Href = (r: EntityRef) => string | undefined;
type Row = Record<string, VisualCell>;

/** A cell as text: an entity as a link to its page when it has one. */
function Cell({ cell, href }: { cell: VisualCell; href: Href }) {
  switch (cell.kind) {
    case "entity": {
      const to = href(cell.ref);
      return to ? (
        <Link to={to} className="ak-visual-entity hf-grid-text">
          {cell.name}
        </Link>
      ) : (
        <span className="hf-grid-text">{cell.name}</span>
      );
    }
    case "number":
      return <span className="hf-grid-text">{formatNumber(cell.value)}</span>;
    case "text":
      // A document's value says so on hover, cut or not.
      return cell.untrusted ? (
        <span className="ak-untrusted" title={`From a document: ${cell.text}`}>
          {cell.text}
        </span>
      ) : (
        <span className="hf-grid-text">{cell.text}</span>
      );
    case "none":
      return <NoValue />;
  }
}

/** What a cell sorts by: a name, a number or text; nothing sorts last. */
const sortValue = (c: VisualCell | undefined) =>
  !c || c.kind === "none" ? null : c.kind === "number" ? c.value : cellText(c);

/** An output's table: sortable, its first rows shown, the rest a click away. */
function ResultTable({
  table,
  label,
  href,
}: {
  table: VisualTable;
  label: string;
  href: Href;
}) {
  const [all, setAll] = useState(false);
  const rows = useMemo(
    () =>
      table.rows.map(
        (cells): Row =>
          Object.fromEntries(cells.map((c, i) => [`c${i}`, c] as const)),
      ),
    [table],
  );
  const columns = useMemo(() => {
    // The first text column (the name) takes what the frame has left, so
    // "Customer | Customer currency" isn't split down the middle.
    const name = table.columns.findIndex((c) => !c.numeric);
    return table.columns.map(
      (c, i): GridColumn<Row> => ({
        key: `c${i}`,
        label: c.label,
        type: c.numeric ? "number" : "string",
        // Narrower than the grid's defaults, so a tile's table shows more
        // columns before it scrolls sideways.
        width: c.numeric ? 110 : 150,
        grow: i === name,
        sortValue: (r) => sortValue(r[`c${i}`]),
        render: (r) => <Cell cell={r[`c${i}`]!} href={href} />,
      }),
    );
  }, [table, href]);
  const more = rows.length > PREVIEW;
  return (
    <DataGrid
      className="ak-visual-table"
      label={label}
      rows={rows}
      columns={columns}
      rowHeight={ROW}
      maxHeight={more && !all ? HEAD + PREVIEW * ROW + 2 : 440}
      footer={
        more ? (
          <Button
            size="sm"
            variant="ghost"
            iconRight={all ? ChevronUp : ChevronDown}
            aria-expanded={all}
            onClick={() => setAll((v) => !v)}
          >
            {all
              ? "Show fewer rows"
              : `Show ${plural(rows.length - PREVIEW, "more row")}`}
          </Button>
        ) : undefined
      }
    />
  );
}

/**
 * A query's output as a figure, chart or table (visualPlan, by the visual's
 * hint in an answer or a dashboard's tile), titled. `onShowQuery`, in an
 * answer, lights the step that ran the query; `actions` sit in its head
 * (Add to dashboard, a tile's menu). `naming`, the version of the load the
 * query read, says which props name a type's entities (columnHeadings).
 */
export function AskVisual({
  output,
  query,
  hint,
  href,
  onShowQuery,
  untitled,
  actions,
  naming,
  busy,
}: {
  output: QueryOutput;
  query: OntologyQuery;
  // The visual's kind and title, in an answer.
  hint?: { kind?: VisualKind | null; title?: string | null };
  href: Href;
  onShowQuery?: () => void;
  // Where what it shows is said already (a step's Result): the title names
  // it to assistive technology only.
  untitled?: boolean;
  actions?: ReactNode;
  naming?: Naming;
  // Drawn from an earlier read while a new one lands (a dashboard's tile).
  busy?: boolean;
}) {
  const plan = useMemo(
    () => visualPlan(output, query, hint, naming),
    [output, query, hint?.kind, hint?.title, naming],
  );
  const [view, setView] = useState<"chart" | "table">("chart");
  const titleId = useId();
  const chart = plan.kind === "chart" && view === "chart" ? plan.chart : null;
  const cut =
    chart?.kind === "bar" && chart.points.length > MAX_BARS
      ? `The chart shows the first ${MAX_BARS} of ${formatNumber(chart.points.length)}; the table has every one`
      : "";
  // What the bars measure, as the table's columns name them: the title is
  // the model's, and may call a sum of ids a count.
  const axes = chart ? `${chart.measure} by ${chart.label}` : "";
  const note = [axes, plan.note, cut].filter(Boolean).join(" · ");
  return (
    <figure
      className="ak-visual"
      aria-labelledby={titleId}
      aria-busy={busy || undefined}
    >
      <div className="ak-visual-head">
        <div
          id={titleId}
          className={untitled ? "hf-sr-only" : "ak-visual-title"}
        >
          {plan.title}
        </div>
        {(plan.kind === "chart" || actions) && (
          <div className="ak-visual-actions">
            {plan.kind === "chart" && (
              <Segmented
                label="Show the result as"
                value={view}
                onChange={(v) => setView(v as "chart" | "table")}
                options={[
                  { value: "chart", label: "Chart" },
                  { value: "table", label: "Table" },
                ]}
              />
            )}
            {actions}
          </div>
        )}
      </div>
      {plan.kind === "figure" ? (
        <p className="ak-figure">
          {plan.value.kind === "number" ? (
            <RollingNumber
              className="ak-figure-value"
              value={plan.value.value}
            />
          ) : (
            <span className="ak-figure-value">{cellText(plan.value)}</span>
          )}
          {plan.detail && (
            <span className="ak-figure-detail">{plan.detail}</span>
          )}
        </p>
      ) : chart ? (
        <Suspense
          fallback={
            <Skeleton
              width="100%"
              height={chartHeight(chart, chart.horizontal, MAX_BARS)}
            />
          }
        >
          <AskChart
            chart={
              chart.kind === "bar"
                ? { ...chart, points: chart.points.slice(0, MAX_BARS) }
                : chart
            }
            href={href}
          />
        </Suspense>
      ) : (
        <ResultTable table={plan.table} label={plan.title} href={href} />
      )}
      {(note || onShowQuery) && (
        <div className="ak-visual-foot">
          {note && <span>{note}</span>}
          {onShowQuery && (
            <button
              type="button"
              className="ak-visual-query"
              onClick={onShowQuery}
            >
              Show the query
            </button>
          )}
        </div>
      )}
    </figure>
  );
}
