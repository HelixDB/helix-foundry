import {
  useEffect,
  useLayoutEffect,
  useMemo,
  useRef,
  useState,
  type CSSProperties,
  type KeyboardEvent,
  type MouseEvent,
  type PointerEvent,
  type ReactNode,
} from "react";
import {
  ArrowUp,
  Braces,
  Calendar,
  Clock,
  Hash,
  ToggleLeft,
  Type,
} from "lucide-react";
import {
  columnKind,
  compareValues,
  cx,
  formatValue,
  inferKind,
  type ColumnKind,
} from "./util";

export type GridColumn<Row = Record<string, unknown>> = {
  key: string;
  label?: ReactNode;
  // A DuckDB type ("BIGINT", "VARCHAR", "TIMESTAMP"...) or a ColumnKind.
  type?: string;
  // The column's width, or its least when it grows.
  width?: number;
  // Takes the width the columns leave in a wider frame (the name, say).
  // With no growing column, every column shares it.
  grow?: boolean;
  // Left out while the grid is narrower than this many px: a secondary
  // column gives way before the grid scrolls sideways.
  hideBelow?: number;
  align?: "left" | "right" | "center";
  sortable?: boolean;
  // A string or number is shown as text, cut with an ellipsis; anything
  // else as it is (put long text in a `hf-grid-text` span to cut it too).
  render?: (row: Row, value: unknown) => ReactNode;
  // Added to the column's header and cells.
  className?: string;
  // Value used for sorting when it differs from row[key].
  sortValue?: (row: Row) => unknown;
};
export type GridSort = { key: string; dir: "asc" | "desc" } | null;

/** An empty value: a muted dash, read as "No value". */
export const NoValue = () => (
  <span className="hf-novalue">
    <span aria-hidden>—</span>
    <span className="hf-sr-only">No value</span>
  </span>
);

const kinds: ColumnKind[] = [
  "string",
  "integer",
  "number",
  "boolean",
  "date",
  "timestamp",
  "json",
];
const kindOf = (type: string | undefined, values: unknown[]): ColumnKind =>
  type
    ? kinds.includes(type as ColumnKind)
      ? (type as ColumnKind)
      : columnKind(type)
    : inferKind(values);
const widths: Record<ColumnKind, number> = {
  string: 180,
  integer: 110,
  number: 120,
  boolean: 90,
  date: 130,
  timestamp: 180,
  json: 240,
};
const icons = {
  string: Type,
  integer: Hash,
  number: Hash,
  boolean: ToggleLeft,
  date: Calendar,
  timestamp: Clock,
  json: Braces,
};

const HEADER = 36,
  OVERSCAN = 8;

/**
 * The columns' tracks: a growing column from its width up, the rest at
 * their widths; with none growing, every column shares the slack (JSON
 * twice as much).
 *
 * @example
 * gridTemplate([{ width: 200, grow: true, kind: "string" }, { width: 90, kind: "integer" }])
 * // "minmax(200px, 1fr) 90px"
 */
export function gridTemplate(
  cols: { width: number; grow?: boolean; kind: ColumnKind }[],
): string {
  const grows = cols.some((c) => c.grow);
  return cols
    .map((c) =>
      grows
        ? c.grow
          ? `minmax(${c.width}px, 1fr)`
          : `${c.width}px`
        : `minmax(${c.width}px, ${c.kind === "json" ? 2 : 1}fr)`,
    )
    .join(" ");
}

/**
 * The row a key moves the focus to, from row `at` of `count`, `page` rows
 * a screen; undefined for a key that moves nothing. Grids don't wrap.
 */
export function rowStep(
  key: string,
  at: number,
  count: number,
  page: number,
): number | undefined {
  const to =
    key === "ArrowDown" || key === "j"
      ? at + 1
      : key === "ArrowUp" || key === "k"
        ? at - 1
        : key === "PageDown"
          ? at + page
          : key === "PageUp"
            ? at - page
            : key === "Home"
              ? 0
              : key === "End"
                ? count - 1
                : undefined;
  return to === undefined ? undefined : Math.max(0, Math.min(count - 1, to));
}

/**
 * The rows to draw: the window [start, end), and the active row wherever it
 * is, so the row holding the focus is never unmounted by a scroll.
 */
export function shownRows(start: number, end: number, active: number) {
  const window = Array.from({ length: end - start }, (_, i) => start + i);
  return active < 0 || (active >= start && active < end)
    ? window
    : active < start
      ? [active, ...window]
      : [...window, active];
}

// What a click or a key inside a row keeps for itself.
const CONTROL =
  "a[href],button,input,select,textarea,label,summary,[role=menuitem],[role=checkbox],[data-grid-stop]";
// What a row's Tab order holds.
const FOCUSABLE =
  "a[href],button,input,select,textarea,summary,[tabindex]:not([data-row])";
// Only the active row's own controls are in the Tab order: Tab goes from
// the row into them, then on out of the grid.
const rove = (root: HTMLElement) =>
  root.querySelectorAll<HTMLElement>("[data-row]").forEach((row) => {
    const open = row.tabIndex === 0;
    row.querySelectorAll<HTMLElement>(FOCUSABLE).forEach((c) => {
      const own = (c.dataset.gridTab ??= c.getAttribute("tabindex") ?? "");
      if (!open) c.tabIndex = -1;
      else if (own) c.setAttribute("tabindex", own);
      else c.removeAttribute("tabindex");
    });
  });
// Where arrow keys belong to the control (a caret, a list).
const OWN_ARROWS =
  "input:not([type=checkbox]):not([type=radio]),textarea,select,[contenteditable],[role=combobox],[role=listbox],[role=menu],[role=slider]";

/**
 * A virtualised, sortable grid for up to tens of thousands of rows, one Tab
 * stop: arrows (and j/k), Home/End and PageUp/PageDown move between rows,
 * Tab enters the focused row's links and buttons, Escape comes back to the
 * row, and Enter opens a clickable row (or steps into a plain one's
 * controls, as F2 does).
 */
export function DataGrid<Row extends Record<string, any>>({
  rows,
  columns,
  label,
  getRowKey,
  onRowClick,
  selectedKey,
  maxHeight = 520,
  rowHeight = 34,
  sort: controlledSort,
  onSortChange,
  emptyText = "No rows to display.",
  nullText,
  loading = false,
  refreshing = false,
  footer,
  className,
  typeIcons = true,
  pinFirst = false,
  rowCount,
  rowOffset = 0,
}: {
  rows: Row[];
  // Inferred from the first rows when omitted.
  columns?: GridColumn<Row>[];
  // Accessible name of the grid.
  label: string;
  getRowKey?: (row: Row, index: number) => string | number;
  onRowClick?: (row: Row, index: number) => void;
  selectedKey?: string | number;
  maxHeight?: number;
  rowHeight?: number;
  // Controlled sort: rows are shown as given (e.g. sorted by the server).
  sort?: GridSort;
  onSortChange?: (sort: GridSort) => void;
  emptyText?: ReactNode;
  // An empty value is a dash (NoValue); raw data shows this text instead
  // ("null"), as it is the data.
  nullText?: string;
  loading?: boolean;
  // The rows shown are the last ones while the next page, sort or search
  // loads: the grid says it is busy, and a line under the header moves.
  refreshing?: boolean;
  footer?: ReactNode;
  className?: string;
  // The value type's glyph in every header: for query results and raw
  // data. A list of things (connections, loads) passes false.
  typeIcons?: boolean;
  // The first column (the name, the key) stays at the left edge while the
  // rest scroll sideways under it, as on a phone.
  pinFirst?: boolean;
  // A page of a longer list: every row there is (-1 when not known), and
  // how many come before this page, so "row 340 of 2,000" stays true.
  rowCount?: number;
  rowOffset?: number;
}) {
  const sample = rows.slice(0, 50);
  const allCols = useMemo(() => {
    const list: GridColumn<Row>[] =
      columns ||
      [...new Set(sample.flatMap((r) => Object.keys(r)))].map((key) => ({
        key,
      }));
    return list.map((c) => {
      const kind = kindOf(
        c.type,
        sample.map((r) => r[c.key]),
      );
      return {
        ...c,
        kind,
        width: c.width ?? widths[kind],
        align:
          c.align ??
          (kind === "integer" || kind === "number" ? "right" : "left"),
      };
    });
    // Inferred columns depend on the row shape, not on every new rows array.
  }, [columns, rows.length ? Object.keys(rows[0]).join("\u0000") : ""]);
  const [localSort, setLocalSort] = useState<GridSort>(null);
  const sort = controlledSort !== undefined ? controlledSort : localSort;
  const sorted = useMemo(() => {
    if (!sort || controlledSort !== undefined) return rows;
    const col = allCols.find((c) => c.key === sort.key);
    if (!col) return rows;
    const value = (r: Row) => (col.sortValue ? col.sortValue(r) : r[col.key]);
    const blank = (v: unknown) => v === null || v === undefined;
    const dir = sort.dir === "desc" ? -1 : 1;
    // Nulls stay last in both directions.
    return [...rows].sort((a, b) => {
      const va = value(a),
        vb = value(b);
      return blank(va) || blank(vb)
        ? compareValues(va, vb, col.kind)
        : compareValues(va, vb, col.kind) * dir;
    });
  }, [rows, sort, allCols, controlledSort]);
  // Said once a sort changes; headers' aria-sort changes silently.
  const [said, setSaid] = useState("");
  const toggle = (key: string, name: string) => {
    const next: GridSort =
      sort?.key !== key
        ? { key, dir: "asc" }
        : sort.dir === "asc"
          ? { key, dir: "desc" }
          : null;
    if (onSortChange) onSortChange(next);
    if (controlledSort === undefined) setLocalSort(next);
    setSaid(
      next
        ? `Sorted by ${name}, ${next.dir === "asc" ? "ascending" : "descending"}`
        : "Sort cleared",
    );
  };

  // The line under the header shows once a refresh has taken 300 ms, and
  // stays at least 500 ms, so a quick one never flickers it.
  const [line, setLine] = useState(false),
    lineAt = useRef(0);
  useEffect(() => {
    if (refreshing === line) return;
    const t = setTimeout(
      () => {
        lineAt.current = performance.now();
        setLine(refreshing);
      },
      refreshing ? 300 : Math.max(0, lineAt.current + 500 - performance.now()),
    );
    return () => clearTimeout(t);
  }, [refreshing, line]);

  const scroller = useRef<HTMLDivElement>(null),
    inner = useRef<HTMLDivElement>(null);
  const [scrollTop, setScrollTop] = useState(0),
    [viewport, setViewport] = useState(maxHeight),
    // The grid's width, read before the first paint: columns that give way
    // under a width are never drawn and then taken away.
    [width, setWidth] = useState<number | null>(null),
    // Whether columns lie past the left or right edge: a fade there says
    // the table scrolls sideways.
    // The scroller's own scrollbars, which the fades leave uncovered.
    [edges, setEdges] = useState({
      left: false,
      right: false,
      barV: 0,
      barH: 0,
    });
  const readEdges = () => {
    const el = scroller.current;
    if (!el) return;
    const next = {
      left: el.scrollLeft > 1,
      right: el.scrollLeft + el.clientWidth < el.scrollWidth - 1,
      barV: el.offsetWidth - el.clientWidth,
      barH: el.offsetHeight - el.clientHeight,
    };
    setEdges((e) =>
      e.left === next.left &&
      e.right === next.right &&
      e.barV === next.barV &&
      e.barH === next.barH
        ? e
        : next,
    );
  };
  useLayoutEffect(() => {
    const el = scroller.current;
    if (el) setWidth(el.clientWidth);
  }, []);
  useEffect(() => {
    const el = scroller.current;
    if (!el) return;
    const observer = new ResizeObserver(() => {
      setViewport(el.clientHeight || maxHeight);
      setWidth(el.clientWidth);
      readEdges();
    });
    observer.observe(el);
    if (inner.current) observer.observe(inner.current);
    return () => observer.disconnect();
  }, [maxHeight]);
  const frame = useRef(0);
  const onScroll = () => {
    cancelAnimationFrame(frame.current);
    frame.current = requestAnimationFrame(() => {
      setScrollTop(scroller.current?.scrollTop || 0);
      readEdges();
    });
  };
  const cols = allCols.filter(
    (c) => !c.hideBelow || width === null || width >= c.hideBelow,
  );
  const start = Math.max(
      0,
      Math.floor(Math.max(0, scrollTop - HEADER) / rowHeight) - OVERSCAN,
    ),
    end = Math.min(
      sorted.length,
      start + Math.ceil(viewport / rowHeight) + OVERSCAN * 2,
    );
  const template = gridTemplate(cols);
  const minWidth = cols.reduce((n, c) => n + (c.width || 0), 0);
  const keyOf = (r: Row, i: number) => (getRowKey ? getRowKey(r, i) : i);

  // The row that holds the grid's one Tab stop: the one last focused (its
  // place, when it went), else the selected one, else the first.
  const [focused, setFocused] = useState<{
    key: string | number;
    index: number;
  } | null>(null);
  const active = useMemo(() => {
    if (!sorted.length) return -1;
    const find = (k: string | number) =>
      sorted.findIndex((r, i) => keyOf(r, i) === k);
    if (focused) {
      const i = find(focused.key);
      return i >= 0 ? i : Math.min(focused.index, sorted.length - 1);
    }
    return selectedKey !== undefined ? Math.max(0, find(selectedKey)) : 0;
  }, [sorted, focused, selectedKey]);
  // A row (and a column in it) to focus once it is drawn.
  const pending = useRef<{ index: number; col?: string } | null>(null);
  const rowEl = (i: number) =>
    scroller.current?.querySelector<HTMLElement>(`[data-row="${i}"]`);
  const focusIn = (row: HTMLElement, col?: string) => {
    const target = col
      ? row
          .querySelector(`[aria-colindex="${col}"]`)
          ?.querySelector<HTMLElement>(FOCUSABLE)
      : undefined;
    (target || row).focus();
  };
  const moveTo = (i: number, col?: string) => {
    const el = scroller.current;
    // Clear of the sticky header above, and of the frame's foot.
    if (el) {
      if (i * rowHeight < el.scrollTop) el.scrollTop = i * rowHeight;
      else if (HEADER + (i + 1) * rowHeight > el.scrollTop + el.clientHeight)
        el.scrollTop = HEADER + (i + 1) * rowHeight - el.clientHeight;
    }
    const row = rowEl(i);
    if (row) return focusIn(row, col);
    pending.current = { index: i, col };
    setFocused({ key: keyOf(sorted[i], i), index: i });
  };
  // Whether the focus is in the grid (or a portal a row opened, as its
  // menu): when the row holding it goes (deleted, filtered out, a refetch),
  // the row that took its place takes the focus rather than the page.
  const within = useRef(false);
  const watch = useRef<MutationObserver | null>(null);
  useLayoutEffect(() => {
    const el = scroller.current;
    if (!el) return;
    rove(el);
    // Its own changes aren't news to the observer below.
    watch.current?.takeRecords();
    const want = pending.current,
      row = want && rowEl(want.index);
    if (row) {
      pending.current = null;
      focusIn(row, want.col);
    } else if (
      within.current &&
      active >= 0 &&
      !loading &&
      (!document.activeElement || document.activeElement === document.body)
    )
      moveTo(active);
  });
  // A cell that draws a control of its own accord (a Retry, a lazy menu)
  // keeps the rule too, without waiting for the grid to render again.
  useEffect(() => {
    const el = inner.current;
    if (!el) return;
    const observer = new MutationObserver(() => {
      if (!scroller.current) return;
      rove(scroller.current);
      observer.takeRecords();
    });
    observer.observe(el, {
      childList: true,
      subtree: true,
      attributes: true,
      attributeFilter: ["tabindex", "href"],
    });
    watch.current = observer;
    return () => {
      observer.disconnect();
      watch.current = null;
    };
  }, []);

  // The sort buttons are one more Tab stop: Left and Right move between
  // them, Down goes to the rows, and Up from the first row comes back.
  const sortables = cols.filter((c) => c.sortable !== false).map((c) => c.key);
  const [headKey, setHeadKey] = useState<string>();
  const head = headKey && sortables.includes(headKey) ? headKey : sortables[0];
  const headButton = (key = head) =>
    scroller.current?.querySelector(
      `[aria-rowindex="1"] [aria-colindex="${cols.findIndex((c) => c.key === key) + 1}"] button`,
    ) as HTMLElement | null | undefined;
  const onHeadKey = (e: KeyboardEvent<HTMLElement>, key: string) => {
    if (e.altKey || e.ctrlKey || e.metaKey || e.shiftKey) return;
    const at = sortables.indexOf(key),
      to =
        e.key === "ArrowRight"
          ? Math.min(at + 1, sortables.length - 1)
          : e.key === "ArrowLeft"
            ? Math.max(at - 1, 0)
            : e.key === "Home"
              ? 0
              : e.key === "End"
                ? sortables.length - 1
                : undefined;
    if (to !== undefined) {
      e.preventDefault();
      headButton(sortables[to])?.focus();
    } else if (e.key === "ArrowDown" && active >= 0) {
      e.preventDefault();
      moveTo(active);
    }
  };
  const onKey = (e: KeyboardEvent<HTMLElement>, r: Row, i: number) => {
    const row = e.currentTarget,
      target = e.target as HTMLElement;
    // A portal's events (a row's menu) pass through the row in React's tree.
    if (!row.contains(target) || e.defaultPrevented) return;
    const plain = !e.altKey && !e.ctrlKey && !e.metaKey;
    if (target !== row) {
      if (e.key === "Escape") {
        // Stepping out of a cell is all Escape does: a second one reaches
        // the dialog or panel around the grid.
        e.preventDefault();
        e.stopPropagation();
        return row.focus();
      }
      if (!plain || target.closest(OWN_ARROWS)) return;
      // Arrows from a row's control go to the same column's control in the
      // next row (a checkbox list, a column of Open buttons).
      if (e.key === "ArrowDown" || e.key === "ArrowUp") {
        e.preventDefault();
        const to = rowStep(e.key, i, sorted.length, 1)!;
        if (to !== i)
          moveTo(
            to,
            target.closest("[aria-colindex]")?.getAttribute("aria-colindex") ??
              undefined,
          );
      }
      return;
    }
    if (!plain || e.shiftKey) return;
    if (onRowClick && (e.key === "Enter" || e.key === " ")) {
      e.preventDefault();
      return onRowClick(r, i);
    }
    if (e.key === "Enter" || e.key === "F2") {
      e.preventDefault();
      return row.querySelector<HTMLElement>(FOCUSABLE)?.focus();
    }
    const page = Math.max(
      1,
      Math.floor((scroller.current!.clientHeight - HEADER) / rowHeight) - 1,
    );
    const to = rowStep(e.key, i, sorted.length, page);
    if (to === undefined) return;
    e.preventDefault();
    if (to !== i) moveTo(to);
    else if (!i && (e.key === "ArrowUp" || e.key === "k"))
      headButton()?.focus();
  };
  // A press that turns into a drag (selecting a value) isn't a click.
  const pressed = useRef<{ x: number; y: number } | null>(null);
  const onClick = (e: MouseEvent<HTMLElement>, r: Row, i: number) => {
    const row = e.currentTarget,
      target = e.target as Element,
      // A screen reader's click comes with no press (detail 0).
      from = e.detail ? pressed.current : null,
      text = window.getSelection();
    pressed.current = null;
    if (
      !row.contains(target) ||
      target.closest(CONTROL)?.closest("[data-row]") === row ||
      (from && Math.hypot(e.clientX - from.x, e.clientY - from.y) > 4) ||
      (text && !text.isCollapsed && row.contains(text.anchorNode))
    )
      return;
    onRowClick!(r, i);
  };
  const onPress = (e: PointerEvent) => {
    pressed.current = { x: e.clientX, y: e.clientY };
  };
  // Text cut short shows whole on hover, and only then.
  const tip = (e: PointerEvent) => {
    const el = (e.target as Element).closest?.(".hf-grid-text");
    if (!(el instanceof HTMLElement)) return;
    if (el.scrollWidth > el.clientWidth) el.title = el.textContent ?? "";
    else el.removeAttribute("title");
  };

  const cell = (c: (typeof cols)[number], r: Row) => {
    const value = r[c.key];
    if (c.render) {
      const out = c.render(r, value);
      return typeof out === "string" || typeof out === "number" ? (
        <span className="hf-grid-text">{out}</span>
      ) : (
        out
      );
    }
    const text = formatValue(value, c.kind);
    return text !== null ? (
      <span className="hf-grid-text">{text}</span>
    ) : nullText !== undefined ? (
      <span className="hf-null">{nullText}</span>
    ) : (
      <NoValue />
    );
  };

  const shown = shownRows(start, end, active);
  const body: ReactNode[] = [];
  shown.forEach((i, n) => {
    const gap = i - (n ? shown[n - 1] + 1 : 0);
    if (gap > 0)
      body.push(
        <div key={`gap${i}`} style={{ height: gap * rowHeight }} aria-hidden />,
      );
    const r = sorted[i],
      key = keyOf(r, i);
    body.push(
      <div
        key={key}
        role="row"
        aria-rowindex={rowOffset + i + 2}
        aria-selected={
          selectedKey !== undefined ? selectedKey === key : undefined
        }
        tabIndex={i === active ? 0 : -1}
        data-row={i}
        data-focus-key={key}
        className={cx(
          "hf-grid-row",
          onRowClick && "is-clickable",
          selectedKey === key && "is-selected",
        )}
        onFocus={() =>
          (focused?.key !== key || focused.index !== i) &&
          setFocused({ key, index: i })
        }
        onKeyDown={(e) => onKey(e, r, i)}
        onPointerDown={onRowClick ? onPress : undefined}
        onClick={onRowClick ? (e) => onClick(e, r, i) : undefined}
      >
        {cols.map((c, ci) => (
          <div
            key={c.key}
            role="gridcell"
            aria-colindex={ci + 1}
            className={cx(
              "hf-grid-td",
              `is-${c.align}`,
              `is-${c.kind}`,
              pinFirst && !ci && "is-pinned",
              c.className,
            )}
          >
            {cell(c, r)}
          </div>
        ))}
      </div>,
    );
  });
  const after =
    sorted.length - (shown.length ? shown[shown.length - 1] + 1 : 0);
  if (after > 0)
    body.push(
      <div key="gap-end" style={{ height: after * rowHeight }} aria-hidden />,
    );

  return (
    <div
      className={cx(
        "hf-grid-wrap",
        edges.left && "is-scrolled-left",
        edges.right && "is-scrolled-right",
        scrollTop > 0 && "is-scrolled-top",
        pinFirst && "has-pin",
        className,
      )}
    >
      <div
        className="hf-grid-view"
        style={
          {
            "--hf-grid-bar-v": edges.barV + "px",
            "--hf-grid-bar-h": edges.barH + "px",
          } as CSSProperties
        }
      >
        <div
          ref={scroller}
          className="hf-grid"
          role="grid"
          aria-label={label}
          aria-rowcount={rowCount === -1 ? -1 : (rowCount ?? sorted.length) + 1}
          aria-colcount={cols.length}
          aria-busy={loading || refreshing || undefined}
          style={
            {
              maxHeight,
              "--hf-grid-template": template,
              "--hf-grid-row": rowHeight + "px",
            } as CSSProperties
          }
          onScroll={onScroll}
          onPointerOver={tip}
          onFocus={() => (within.current = true)}
          onBlur={(e) => {
            const gone = e.target;
            if (e.relatedTarget && scroller.current?.contains(e.relatedTarget))
              return;
            // A row's own focus that leaves with it (unmounted) stays ours;
            // a click on the page, a Tab out or a dialog don't.
            if (e.relatedTarget) within.current = false;
            else
              queueMicrotask(
                () => gone.isConnected && (within.current = false),
              );
          }}
        >
          <div ref={inner} className="hf-grid-inner" style={{ minWidth }}>
            <div
              className="hf-grid-row hf-grid-head"
              role="row"
              aria-rowindex={1}
            >
              {cols.map((c, ci) => {
                const Icon = icons[c.kind];
                const on = sort?.key === c.key;
                const sortable = c.sortable !== false;
                return (
                  <div
                    key={c.key}
                    role="columnheader"
                    aria-colindex={ci + 1}
                    aria-sort={
                      on
                        ? sort!.dir === "asc"
                          ? "ascending"
                          : "descending"
                        : undefined
                    }
                    className={cx(
                      "hf-grid-th",
                      `is-${c.align}`,
                      pinFirst && !ci && "is-pinned",
                      c.className,
                    )}
                  >
                    {sortable ? (
                      <button
                        type="button"
                        tabIndex={c.key === head ? 0 : -1}
                        onFocus={() => setHeadKey(c.key)}
                        onKeyDown={(e) => onHeadKey(e, c.key)}
                        onClick={(e) =>
                          toggle(c.key, e.currentTarget.textContent || c.key)
                        }
                      >
                        {typeIcons && (
                          <Icon
                            size={12}
                            className="hf-grid-type"
                            aria-hidden
                          />
                        )}
                        <span className="hf-grid-text">{c.label ?? c.key}</span>
                        <ArrowUp
                          size={12}
                          className="hf-grid-sort"
                          aria-hidden
                        />
                      </button>
                    ) : (
                      // A column that doesn't sort heads with plain text, so
                      // its label may hold a control (a select-all box).
                      <span className="hf-grid-label">
                        {typeIcons && (
                          <Icon
                            size={12}
                            className="hf-grid-type"
                            aria-hidden
                          />
                        )}
                        <span className="hf-grid-text">{c.label ?? c.key}</span>
                      </span>
                    )}
                  </div>
                );
              })}
            </div>
            {loading ? (
              // Placeholders in the real columns, for the eye only: text
              // bars of varied but stable lengths, a short one at the right
              // of a number column.
              Array.from({ length: 6 }, (_, i) => (
                <div key={i} className="hf-grid-row" aria-hidden>
                  {cols.map((c, ci) => (
                    <div
                      key={c.key}
                      className={cx(
                        "hf-grid-td",
                        `is-${c.align}`,
                        pinFirst && !ci && "is-pinned",
                      )}
                    >
                      <span
                        className="hf-skeleton"
                        style={{
                          width:
                            c.align === "right"
                              ? `${[40, 28, 34][(i + ci) % 3]}%`
                              : `${[72, 48, 60, 84, 54, 66][(i * 2 + ci) % 6]}%`,
                        }}
                      />
                    </div>
                  ))}
                </div>
              ))
            ) : !sorted.length ? (
              <div className="hf-grid-empty" role="row">
                <div role="gridcell">{emptyText}</div>
              </div>
            ) : (
              body
            )}
          </div>
        </div>
        {line && <div className="hf-grid-progress" aria-hidden />}
      </div>
      <span role="status" className="hf-sr-only">
        {said}
      </span>
      {footer && <div className="hf-grid-foot">{footer}</div>}
    </div>
  );
}
