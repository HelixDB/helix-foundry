import { createElement } from "react";
import { renderToStaticMarkup } from "react-dom/server";
import { describe, expect, it } from "vitest";
import {
  DataGrid,
  gridTemplate,
  rowStep,
  shownRows,
  type GridColumn,
} from "@/web/kit/DataGrid";
import { FilterSelect } from "@/web/kit/Toolbar";

// The kit's grid: one growing column or a shared slack, the row a key moves
// to (never past either end), the rows drawn with the focused one kept, and
// the markup a first render gives: one Tab stop, an accessible dash for an
// empty value (or the data's own "null"), type glyphs only when asked, and
// a page's place in a longer list.

describe("gridTemplate", () => {
  it("gives the slack to the growing column and fixes the rest", () => {
    expect(
      gridTemplate([
        { width: 200, grow: true, kind: "string" },
        { width: 90, kind: "integer" },
      ]),
    ).toBe("minmax(200px, 1fr) 90px");
  });
  it("shares the slack when none grows, JSON twice", () => {
    expect(
      gridTemplate([
        { width: 180, kind: "string" },
        { width: 240, kind: "json" },
      ]),
    ).toBe("minmax(180px, 1fr) minmax(240px, 2fr)");
  });
});

describe("rowStep", () => {
  it("moves a row, a page, or to an end", () => {
    expect(rowStep("ArrowDown", 3, 10, 4)).toBe(4);
    expect(rowStep("j", 3, 10, 4)).toBe(4);
    expect(rowStep("ArrowUp", 3, 10, 4)).toBe(2);
    expect(rowStep("k", 3, 10, 4)).toBe(2);
    expect(rowStep("PageDown", 3, 10, 4)).toBe(7);
    expect(rowStep("PageUp", 3, 10, 4)).toBe(0);
    expect(rowStep("Home", 3, 10, 4)).toBe(0);
    expect(rowStep("End", 3, 10, 4)).toBe(9);
  });
  it("stops at the ends instead of wrapping", () => {
    expect(rowStep("ArrowDown", 9, 10, 4)).toBe(9);
    expect(rowStep("ArrowUp", 0, 10, 4)).toBe(0);
    expect(rowStep("PageDown", 8, 10, 4)).toBe(9);
  });
  it("leaves other keys alone", () => {
    expect(rowStep("Enter", 3, 10, 4)).toBeUndefined();
    expect(rowStep("x", 3, 10, 4)).toBeUndefined();
  });
});

describe("shownRows", () => {
  it("draws the window when the active row is in it", () => {
    expect(shownRows(2, 5, 3)).toEqual([2, 3, 4]);
    expect(shownRows(2, 5, -1)).toEqual([2, 3, 4]);
  });
  it("keeps the active row drawn above or below the window, in order", () => {
    expect(shownRows(20, 23, 4)).toEqual([4, 20, 21, 22]);
    expect(shownRows(0, 3, 40)).toEqual([0, 1, 2, 40]);
  });
});

type Row = { id: string; name: string; count: number | null };
const ROWS: Row[] = [
  { id: "a", name: "Acme", count: 3 },
  { id: "b", name: "Globex", count: null },
  { id: "c", name: "Initech", count: 1 },
];
const COLUMNS: GridColumn<Row>[] = [
  { key: "name", label: "Name", type: "string", grow: true },
  { key: "count", label: "Count", type: "integer", width: 90 },
];
const render = (props: Partial<Parameters<typeof DataGrid<Row>>[0]> = {}) =>
  renderToStaticMarkup(
    createElement(DataGrid<Row>, {
      label: "Things",
      rows: ROWS,
      columns: COLUMNS,
      getRowKey: (r) => r.id,
      ...props,
    }),
  );

describe("DataGrid", () => {
  it("gives the grid one Tab stop, on the selected row else the first", () => {
    const first = render();
    expect(first.match(/role="row" [^>]*tabindex="0"/g)).toHaveLength(1);
    expect(first).toMatch(/data-row="0"[^>]*data-focus-key="a"/);
    expect(first).toMatch(/tabindex="0"[^>]*data-row="0"/);
    const selected = render({ selectedKey: "c" });
    expect(selected).toMatch(/tabindex="0"[^>]*data-row="2"/);
    expect(selected).toMatch(/tabindex="-1"[^>]*data-row="0"/);
  });
  it("says an empty value is none, or shows the data's own null", () => {
    const dash = render();
    expect(dash).toContain('<span aria-hidden="true">—</span>');
    expect(dash).toContain('<span class="hf-sr-only">No value</span>');
    expect(dash).not.toContain(">null<");
    const raw = render({ nullText: "null" });
    expect(raw).toContain('<span class="hf-null">null</span>');
    expect(raw).not.toContain("No value");
  });
  it("cuts text in a span the ellipsis applies to, with no title yet", () => {
    const html = render();
    expect(html).toContain('<span class="hf-grid-text">Globex</span>');
    expect(html).toContain('<span class="hf-grid-text">Name</span>');
    expect(html).not.toContain("title=");
  });
  it("draws type glyphs only when asked, and a sort arrow per sortable head", () => {
    expect(render()).toContain("hf-grid-type");
    const plain = render({ typeIcons: false });
    expect(plain).not.toContain("hf-grid-type");
    expect(plain.match(/hf-grid-sort/g)).toHaveLength(2);
    const unsortable = render({
      columns: COLUMNS.map((c) => ({ ...c, sortable: false })),
    });
    expect(unsortable).not.toContain("hf-grid-sort");
  });
  it("makes the sort buttons one Tab stop, on the first that sorts", () => {
    const html = render({
      columns: [{ ...COLUMNS[0], sortable: false }, COLUMNS[1]],
    });
    const buttons = html.match(/<button[^>]*>/g)!;
    expect(buttons).toHaveLength(1);
    expect(buttons[0]).toContain('tabindex="0"');
  });
  it("heads a column that doesn't sort with text, which may hold a control", () => {
    const html = render({
      columns: [
        {
          ...COLUMNS[0],
          sortable: false,
          label: createElement("input", {
            type: "checkbox",
            "aria-label": "Select all",
          }),
        },
        COLUMNS[1],
      ],
    });
    expect(html).toMatch(
      /<span class="hf-grid-label">.*<input type="checkbox" aria-label="Select all"/,
    );
    expect(html).not.toMatch(/<button[^>]*>[^]*?<input[^]*?<\/button>/);
  });
  it("lays out one growing column", () => {
    expect(render()).toContain("--hf-grid-template:minmax(180px, 1fr) 90px");
  });
  it("pins the first column when asked", () => {
    const html = render({ pinFirst: true });
    expect(html).toContain("has-pin");
    expect(html.match(/is-pinned/g)).toHaveLength(1 + ROWS.length);
  });
  it("places a page in its longer list, or says the length isn't known", () => {
    const page = render({ rowCount: 120, rowOffset: 50 });
    expect(page).toContain('aria-rowcount="121"');
    expect(page).toMatch(/aria-rowindex="52"[^>]*data-row="0"/);
    expect(render({ rowCount: -1 })).toContain('aria-rowcount="-1"');
    expect(render()).toContain('aria-rowcount="4"');
  });
  it("announces nothing until a sort changes", () => {
    expect(render()).toContain(
      '<span role="status" class="hf-sr-only"></span>',
    );
  });
  it("is busy while it refreshes, keeping its rows", () => {
    const refreshing = render({ refreshing: true });
    expect(refreshing).toContain('aria-busy="true"');
    expect(refreshing).toContain("Globex");
    // The line waits 300 ms, so a quick refresh never shows it.
    expect(refreshing).not.toContain("hf-grid-progress");
    expect(render()).not.toContain("aria-busy");
  });
  it("draws placeholders for the eye only, in the columns' alignment", () => {
    const loading = render({ loading: true });
    expect(loading).toContain('aria-busy="true"');
    expect(
      loading.match(/class="hf-grid-row" aria-hidden="true"/g),
    ).toHaveLength(6);
    expect(loading).toContain('class="hf-grid-td is-right"');
    expect(loading).not.toContain("width:70%");
  });
});

// A filter shows its label on a phone unless its value names itself.
describe("FilterSelect", () => {
  const html = (compactLabel?: boolean) =>
    renderToStaticMarkup(
      createElement(FilterSelect, {
        label: "Kind",
        value: "",
        onChange: () => {},
        options: [{ value: "", label: "Any" }],
        compactLabel,
      }),
    );
  it("keeps the label for a value such as Any", () => {
    expect(html()).not.toContain("is-compact-label");
    expect(html()).toContain('class="hf-filter-label">Kind<');
  });
  it("lets a self-naming value take the pill when asked", () => {
    expect(html(true)).toContain("hf-filter-select is-compact-label");
  });
});
