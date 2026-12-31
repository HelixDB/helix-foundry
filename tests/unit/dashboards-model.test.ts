import { describe, expect, it } from "vitest";
import type { DashboardSpec, DashboardTile } from "@/shared/wfe";
import {
  EMPTY_SPEC,
  MAX_TILES,
  NEW_DASHBOARD_PROMPT,
  SHARE_TOKEN,
  TILES_A_READ,
  applyEdit,
  dashboardName,
  dashboardRefusal,
  libraryDashboards,
  linkState,
  linkText,
  mayDrawCharts,
  movesOf,
  parseSnapshot,
  parseSpec,
  previewRows,
  publishBlockText,
  returnsColumns,
  tileBatches,
  tileDraw,
  tileGlyph,
  tileLimit,
  tileRows,
  tileTitle,
  workspaceLink,
  type TileEdit,
} from "@/web/areas/dashboards/model";
import { parseQuery } from "@/web/areas/ontology/ask-model";

// A dashboard as the page reads it (src/web/areas/dashboards/model.ts): a
// spec taken only when it keeps the backend's rules, every edit keeping
// them too, the requests its tiles' reads go in, each tile's drawing, the
// dashboards' refusals, and a public snapshot read without trust.

const COUNT = { start: { type: "Invoice" }, return: { count: {} } };
const tile = (
  id: string,
  extra: Partial<DashboardTile> = {},
): DashboardTile => ({
  id,
  title: `Tile ${id}`,
  ontology_id: "ont_1",
  load: { kind: "current" },
  query: COUNT,
  visual: {},
  ...extra,
});
const spec = (rows: string[][]): DashboardSpec => ({
  v: 1,
  tiles: rows.flat().map((id) => tile(id)),
  layout: { rows },
});
const rowsOf = (s: DashboardSpec) => s.layout.rows;

describe("parseSpec", () => {
  it("reads an empty spec as no tiles, and a whole one as written", () => {
    expect(parseSpec("")).toEqual(EMPTY_SPEC);
    const s = {
      v: 1,
      tiles: [
        tile("t1", { visual: { kind: "bar" } }),
        tile("t2", { load: { kind: "pinned", load_id: "load_9" } }),
      ],
      layout: { rows: [["t2", "t1"]] },
    };
    expect(parseSpec(JSON.stringify(s))).toEqual(s);
    // Its visual left out shows as its result suits.
    const { visual: _visual, ...bare } = tile("t3");
    expect(
      parseSpec(
        JSON.stringify({ v: 1, tiles: [bare], layout: { rows: [["t3"]] } }),
      )?.tiles[0]?.visual,
    ).toEqual({});
  });

  it.each([
    ["not JSON", "{"],
    ["another version", JSON.stringify({ ...spec([]), v: 2 })],
    ["no layout", JSON.stringify({ v: 1, tiles: [] })],
    [
      "tiles not a list",
      JSON.stringify({ v: 1, tiles: {}, layout: { rows: [] } }),
    ],
    [
      "a row that isn't a list of ids",
      JSON.stringify({
        v: 1,
        tiles: [tile("t1")],
        layout: { rows: [["t1", 2]] },
      }),
    ],
    [
      "a tile left out of the layout",
      JSON.stringify({
        v: 1,
        tiles: [tile("t1"), tile("t2")],
        layout: { rows: [["t1"]] },
      }),
    ],
    [
      "a tile placed twice",
      JSON.stringify({
        v: 1,
        tiles: [tile("t1")],
        layout: { rows: [["t1"], ["t1"]] },
      }),
    ],
    ["a row of four", JSON.stringify(spec([["a", "b", "c", "d"]]))],
    [
      "an empty row",
      JSON.stringify({ v: 1, tiles: [], layout: { rows: [[]] } }),
    ],
    [
      "a layout naming no tile",
      JSON.stringify({ v: 1, tiles: [], layout: { rows: [["x"]] } }),
    ],
    [
      "two tiles of one id",
      JSON.stringify({
        v: 1,
        tiles: [tile("t1"), tile("t1")],
        layout: { rows: [["t1", "t1"]] },
      }),
    ],
    ["a tile id in capitals", JSON.stringify(spec([["T1"]]))],
    [
      "an empty title",
      JSON.stringify({
        v: 1,
        tiles: [tile("t1", { title: " " })],
        layout: { rows: [["t1"]] },
      }),
    ],
    [
      "a title with a control character",
      JSON.stringify({
        v: 1,
        tiles: [tile("t1", { title: "a\u0007" })],
        layout: { rows: [["t1"]] },
      }),
    ],
    [
      "an ontology id with a slash",
      JSON.stringify({
        v: 1,
        tiles: [tile("t1", { ontology_id: "../x" })],
        layout: { rows: [["t1"]] },
      }),
    ],
    [
      "a load of another kind",
      JSON.stringify({
        v: 1,
        tiles: [tile("t1", { load: { kind: "newest" } as never })],
        layout: { rows: [["t1"]] },
      }),
    ],
    [
      "a pinned load without its id",
      JSON.stringify({
        v: 1,
        tiles: [tile("t1", { load: { kind: "pinned" } as never })],
        layout: { rows: [["t1"]] },
      }),
    ],
    [
      "a query that isn't an object",
      JSON.stringify({
        v: 1,
        tiles: [tile("t1", { query: "count" as never })],
        layout: { rows: [["t1"]] },
      }),
    ],
    [
      "a visual kind it doesn't know",
      JSON.stringify({
        v: 1,
        tiles: [tile("t1", { visual: { kind: "pie" as never } })],
        layout: { rows: [["t1"]] },
      }),
    ],
    [
      "a visual that isn't an object",
      JSON.stringify({
        v: 1,
        tiles: [tile("t1", { visual: "bar" as never })],
        layout: { rows: [["t1"]] },
      }),
    ],
    [
      "more than 20 tiles",
      JSON.stringify(
        spec(Array.from({ length: MAX_TILES + 1 }, (_, i) => [`t${i}`])),
      ),
    ],
  ])("refuses %s", (_, json) => {
    expect(parseSpec(json)).toBeUndefined();
  });

  it("lays its tiles out in their rows", () => {
    const s = spec([["a", "b"], ["c"]]);
    expect(tileRows(s).map((r) => r.map((t) => t.id))).toEqual([
      ["a", "b"],
      ["c"],
    ]);
  });
});

describe("names", () => {
  it("takes a title and a name as the backend does", () => {
    expect(tileTitle("  Invoices ")).toBe("Invoices");
    expect(tileTitle("x".repeat(80))).toBe("x".repeat(80));
    expect(tileTitle("x".repeat(81))).toBeUndefined();
    expect(tileTitle("")).toBeUndefined();
    expect(dashboardName(" Revenue ")).toBe("Revenue");
    expect(dashboardName("x".repeat(121))).toBeUndefined();
    expect(dashboardName("a\nb")).toBeUndefined();
    expect(dashboardName("   ")).toBeUndefined();
  });

  it("knows a link's token by its form", () => {
    expect(SHARE_TOKEN.test("hxd_" + "a".repeat(43))).toBe(true);
    expect(SHARE_TOKEN.test("hxd_" + "a".repeat(42))).toBe(false);
    expect(SHARE_TOKEN.test("hxd_" + "a".repeat(42) + "/")).toBe(false);
  });
});

describe("applyEdit", () => {
  const two = spec([["a", "b"], ["c"]]);
  it.each<[string, DashboardSpec, TileEdit, string[][]]>([
    [
      "moves left within a row",
      two,
      { kind: "move", tile: "b", to: "left" },
      [["b", "a"], ["c"]],
    ],
    [
      "moves right within a row",
      two,
      { kind: "move", tile: "a", to: "right" },
      [["b", "a"], ["c"]],
    ],
    [
      "goes no further left",
      two,
      { kind: "move", tile: "a", to: "left" },
      [["a", "b"], ["c"]],
    ],
    [
      "goes no further right",
      two,
      { kind: "move", tile: "b", to: "right" },
      [["a", "b"], ["c"]],
    ],
    [
      "joins the row above when it has room",
      two,
      { kind: "move", tile: "c", to: "up" },
      [["a", "b", "c"]],
    ],
    [
      "joins the row below when it has room, first",
      two,
      { kind: "move", tile: "a", to: "down" },
      [["b"], ["a", "c"]],
    ],
    [
      "takes a row of its own above a full one",
      spec([
        ["a", "b", "c"],
        ["d", "e"],
      ]),
      { kind: "move", tile: "e", to: "up" },
      [["a", "b", "c"], ["e"], ["d"]],
    ],
    [
      "takes a row of its own below a full one",
      spec([
        ["a", "b"],
        ["c", "d", "e"],
      ]),
      { kind: "move", tile: "a", to: "down" },
      [["b"], ["a"], ["c", "d", "e"]],
    ],
    [
      "alone, trades places with a full row above",
      spec([["a", "b", "c"], ["d"]]),
      { kind: "move", tile: "d", to: "up" },
      [["d"], ["a", "b", "c"]],
    ],
    [
      "alone, trades places with a full row below",
      spec([["d"], ["a", "b", "c"]]),
      { kind: "move", tile: "d", to: "down" },
      [["a", "b", "c"], ["d"]],
    ],
    [
      "alone at the top, stays",
      spec([["a"], ["b", "c", "d"]]),
      { kind: "move", tile: "a", to: "up" },
      [["a"], ["b", "c", "d"]],
    ],
    [
      "alone at the bottom, stays",
      spec([["b", "c", "d"], ["a"]]),
      { kind: "move", tile: "a", to: "down" },
      [["b", "c", "d"], ["a"]],
    ],
    [
      "sharing the top row, takes a row of its own above",
      spec([["a", "b"]]),
      { kind: "move", tile: "b", to: "up" },
      [["b"], ["a"]],
    ],
    [
      "sharing the bottom row, takes a row of its own below",
      spec([["a", "b"]]),
      { kind: "move", tile: "a", to: "down" },
      [["b"], ["a"]],
    ],
    [
      "goes full width below its row",
      two,
      { kind: "full_width", tile: "a" },
      [["b"], ["a"], ["c"]],
    ],
    [
      "full width already, stays",
      two,
      { kind: "full_width", tile: "c" },
      [["a", "b"], ["c"]],
    ],
    ["removes a tile", two, { kind: "remove", tile: "a" }, [["b"], ["c"]]],
    [
      "removes its row with its last tile",
      two,
      { kind: "remove", tile: "c" },
      [["a", "b"]],
    ],
    [
      "changes nothing for a tile it doesn't have",
      two,
      { kind: "remove", tile: "z" },
      [["a", "b"], ["c"]],
    ],
  ])("%s", (_, s, edit, rows) => {
    const out = applyEdit(s, edit);
    expect(rowsOf(out)).toEqual(rows);
    // The result is still a spec the backend keeps.
    expect(parseSpec(JSON.stringify(out))).toEqual(out);
  });

  it("removes the tile itself too", () => {
    expect(
      applyEdit(two, { kind: "remove", tile: "a" }).tiles.map((t) => t.id),
    ).toEqual(["b", "c"]);
  });

  it("retitles a tile with a title the backend takes, and nothing else", () => {
    const out = applyEdit(two, { kind: "title", tile: "b", title: " Paid " });
    expect(out.tiles.find((t) => t.id === "b")?.title).toBe("Paid");
    expect(applyEdit(two, { kind: "title", tile: "b", title: "  " })).toBe(two);
  });

  it("shows a tile as asked, or as its result suits", () => {
    const bar = applyEdit(two, { kind: "visual", tile: "c", visual: "bar" });
    expect(bar.tiles.find((t) => t.id === "c")?.visual).toEqual({
      kind: "bar",
    });
    expect(
      applyEdit(bar, { kind: "visual", tile: "c", visual: null }).tiles.find(
        (t) => t.id === "c",
      )?.visual,
    ).toEqual({});
  });

  it("offers only the moves that change a tile's place", () => {
    expect(movesOf(spec([["a"]]), "a")).toEqual({
      left: false,
      right: false,
      up: false,
      down: false,
      full_width: false,
    });
    expect(movesOf(two, "a")).toEqual({
      left: false,
      right: true,
      up: true,
      down: true,
      full_width: true,
    });
  });
});

describe("tileBatches", () => {
  const ask = (n: number, loadId = "load_1", ontologyId = "ont_1") => ({
    ws: "ws_1",
    ontologyId,
    loadId,
    n,
  });
  const numbers = (batches: { n: number }[][]) =>
    batches.map((b) => b.map((t) => t.n));

  it("sends a full dashboard of one load a few tiles at a time, in order", () => {
    const tiles = Array.from({ length: MAX_TILES }, (_, i) => ask(i));
    const batches = tileBatches(tiles);
    expect(batches).toHaveLength(MAX_TILES / TILES_A_READ);
    expect(batches.flat()).toEqual(tiles);
    expect(numbers(tileBatches([ask(1)]))).toEqual([[1]]);
    expect(tileBatches([])).toEqual([]);
  });

  it("never mixes loads, and starts each before any goes on", () => {
    expect(
      numbers(
        tileBatches([
          ask(1),
          ask(2),
          ask(3),
          ask(4),
          ask(5),
          ask(6, "load_old"),
          ask(7, "load_1", "ont_2"),
        ]),
      ),
    ).toEqual([[1, 2, 3, 4], [6], [7], [5]]);
  });
});

describe("what a tile's spec says before it is read", () => {
  const query = (ret: object) =>
    ({ start: { type: "Invoice" }, return: ret }) as DashboardTile["query"];
  const rows = query({ rows: { columns: [{ at: 0 }], limit: 5 } }),
    groups = query({ group_count: { at: 0, prop: "status" } }),
    grouped = query({
      aggregate: {
        fn: "sum",
        at: 0,
        prop: "amount",
        group_by: { at: 0, prop: "status" },
        limit: 3,
      },
    }),
    total = query({ aggregate: { fn: "sum", at: 0, prop: "amount" } }),
    count = query({ count: {} });

  it("tells the queries that return columns", () => {
    expect([rows, groups, grouped, total, count].map(returnsColumns)).toEqual([
      true,
      true,
      true,
      false,
      false,
    ]);
    expect(returnsColumns("nope" as never)).toBe(false);
    expect(returnsColumns({ return: 1 } as never)).toBe(false);
  });

  it("reads its own limit", () => {
    expect([rows, groups, grouped, count].map(tileLimit)).toEqual([
      5,
      undefined,
      3,
      undefined,
    ]);
    expect(tileLimit(null as never)).toBeUndefined();
  });

  it("says whether a chart may be drawn", () => {
    const spec = (...tiles: DashboardTile[]): DashboardSpec => ({
      v: 1,
      tiles,
      layout: { rows: tiles.map((t) => [t.id]) },
    });
    expect(mayDrawCharts(spec())).toBe(false);
    expect(
      mayDrawCharts(
        spec(
          tile("t1", { query: count, visual: { kind: "bar" } }),
          tile("t2", { query: rows }),
          tile("t3", { query: groups, visual: { kind: "table" } }),
        ),
      ),
    ).toBe(false);
    expect(mayDrawCharts(spec(tile("t1"), tile("t2", { query: groups })))).toBe(
      true,
    );
    expect(
      mayDrawCharts(
        spec(tile("t1", { query: rows, visual: { kind: "line" } })),
      ),
    ).toBe(true);
  });
});

describe("tileDraw", () => {
  const echo = {
    start: { type: "Invoice", where: [], ids: null, text: null },
    steps: [],
    filters: [],
    return: { group_count: { at: 0, prop: "status", limit: 50 } },
  };
  const groups = {
    kind: "group_count",
    groups: [{ value: { untrusted: "paid" }, count: 3 }],
    total_groups: 1,
  };
  it("draws the result with the query as the engine read it", () => {
    expect(
      tileDraw(
        {
          ok: true,
          value: { kind: "query", query_echo: echo, result: groups },
        },
        COUNT as never,
      ),
    ).toEqual({
      kind: "drawn",
      output: groups,
      query: parseQuery(echo),
      unfilled: [],
    });
  });

  it("falls back on the tile's own query without an echo", () => {
    expect(
      tileDraw(
        {
          ok: true,
          value: { kind: "query", result: { kind: "count", count: 2 } },
        },
        COUNT as never,
      ),
    ).toEqual({
      kind: "drawn",
      output: { kind: "count", count: 2 },
      query: parseQuery(COUNT),
      unfilled: [],
    });
  });

  it("says why there is nothing to draw", () => {
    expect(tileDraw(undefined, COUNT as never)).toEqual({
      kind: "failed",
      code: "invalid",
      message: "The read had no result.",
    });
    expect(
      tileDraw(
        {
          ok: false,
          error: { code: "invalid", message: "`x` is no property" },
        },
        COUNT as never,
      ),
    ).toEqual({
      kind: "failed",
      code: "invalid",
      message: "`x` is no property",
    });
    for (const value of [
      { kind: "entity", result: groups },
      { kind: "query", result: { kind: "rows", rows: "<table>" } },
      { kind: "query", query_echo: { nope: 1 }, result: groups },
      "query",
    ])
      expect(tileDraw({ ok: true, value }, { nope: 1 } as never).kind).toBe(
        "failed",
      );
  });
});

describe("a tile stopped by a limit", () => {
  const failed = (message: string) =>
    tileDraw(
      { ok: false, error: { code: "budget", message, limit: 5000 } },
      COUNT as never,
    );
  it("tells the request's time running out from a query past its budget", () => {
    expect(failed("the evaluation ran past its deadline")).toEqual({
      kind: "failed",
      code: "time",
      message: "it ran out of time.",
    });
    // The other allowance a request's reads share.
    const work = "the evaluation needs more than 2000000 rule instances";
    expect(failed(work)).toMatchObject({ code: "work", message: work });
    const deep = "the read needs more Rounds than its budget of 64";
    expect(failed(deep)).toEqual({
      kind: "failed",
      code: "budget",
      message: deep,
    });
  });
});

describe("dashboardRefusal", () => {
  it("reads the dashboards' own reasons only", () => {
    expect(
      dashboardRefusal({
        details: [{ reason: "OTHER" }, { reason: "FOUNDRY_DASHBOARD_LIMIT" }],
      }),
    ).toBe("FOUNDRY_DASHBOARD_LIMIT");
    expect(
      dashboardRefusal({ details: [{ reason: "FOUNDRY_PRO_REQUIRED" }] }),
    ).toBeUndefined();
    expect(dashboardRefusal({ details: "x" })).toBeUndefined();
    expect(dashboardRefusal(null)).toBeUndefined();
  });
});

describe("parseSnapshot", () => {
  const output = {
    kind: "rows",
    rows: [{ cells: [{ type: "Customer", name: "Globex" }, 12], edges: [] }],
    total: 1,
  };
  const query = {
    start: { type: "Customer" },
    return: { rows: { columns: [{ at: 0 }, { at: 0, prop: "n" }] } },
  };
  const snapshot = {
    v: 1,
    name: "Revenue",
    description: "Monthly",
    published_at: "2026-11-14T10:00:00Z",
    layout: { rows: [["t1", "t2"], ["gone"], ["t3"]] },
    tiles: [
      {
        id: "t1",
        title: "Customers",
        visual: { kind: "table" },
        query,
        as_of: "2026-11-14",
        output,
      },
      {
        id: "t2",
        title: "Broken",
        visual: { kind: "pie" },
        query,
        as_of: "2026-11-14",
        output: { kind: "rows", rows: "x" },
      },
      { id: "t3", title: 7, visual: null, query: null },
      "not a tile",
    ],
  };

  it("reads its tiles in their rows, each drawn when it can be", () => {
    expect(parseSnapshot(snapshot)).toEqual({
      name: "Revenue",
      description: "Monthly",
      publishedAt: "2026-11-14T10:00:00Z",
      rows: [
        [
          {
            id: "t1",
            title: "Customers",
            kind: "table",
            asOf: "2026-11-14",
            drawn: { output, query: parseQuery(query) },
          },
          { id: "t2", title: "Broken", asOf: "2026-11-14" },
        ],
        [{ id: "t3", title: "", asOf: "" }],
      ],
    });
  });

  it.each([
    ["no version", { ...snapshot, v: undefined }],
    ["no name", { ...snapshot, name: 3 }],
    ["no tiles", { ...snapshot, tiles: undefined }],
    ["no layout", { ...snapshot, layout: { rows: "x" } }],
    ["no time", { ...snapshot, published_at: undefined }],
    ["not an object", "Revenue"],
  ])("refuses one with %s", (_, x) => {
    expect(parseSnapshot(x)).toBeUndefined();
  });

  it("keeps an empty description, and leaves out a row that isn't one", () => {
    expect(
      parseSnapshot({
        ...snapshot,
        description: null,
        layout: { rows: ["t1"] },
      }),
    ).toMatchObject({ description: "", rows: [] });
  });
});

describe("libraryDashboards", () => {
  const list = [
    { id: "a", name: "Révenue this quarter", pinned: true },
    {
      id: "b",
      name: "Churn",
      description: "What the sales team checks every Monday",
      createdByUserId: "u1",
    },
    { id: "c", name: "Invoices", pinned: true, createdByUserId: "u1" },
    { id: "d", name: "" },
  ];
  const ids = (q: string, filter: "all" | "pinned" | "yours", userId = "u1") =>
    libraryDashboards(list, { query: q, filter, userId }).map((d) => d.id);

  it("keeps every dashboard in the list's order with no search", () => {
    expect(ids("", "all")).toEqual(["a", "b", "c", "d"]);
    expect(ids("   ", "all")).toEqual(["a", "b", "c", "d"]);
  });

  it("matches every word in the name or description, case and accents aside", () => {
    expect(ids("REVENUE", "all")).toEqual(["a"]);
    expect(ids("quarter rév", "all")).toEqual(["a"]);
    expect(ids("monday sales", "all")).toEqual(["b"]);
    // Words don't match across the name and description as one string.
    expect(ids("churn monday", "all")).toEqual(["b"]);
    expect(ids("churnwhat", "all")).toEqual([]);
    expect(ids("nothing", "all")).toEqual([]);
  });

  it("filters to the pinned, or to the viewer's own", () => {
    expect(ids("", "pinned")).toEqual(["a", "c"]);
    expect(ids("", "yours")).toEqual(["b", "c"]);
    expect(ids("inv", "yours")).toEqual(["c"]);
    expect(ids("", "yours", "u2")).toEqual([]);
    // A viewer whose id isn't known yet owns none, even those without one.
    expect(ids("", "yours", "")).toEqual([]);
  });
});

describe("tileGlyph", () => {
  const q = (ret: object) => ({ start: { type: "Invoice" }, return: ret });
  const glyph = (ret: object, kind?: "table" | "bar" | "line" | "figure") =>
    tileGlyph({
      query: q(ret) as DashboardTile["query"],
      visual: kind ? { kind } : {},
    });
  const ROWS = { rows: { columns: [{ at: 0 }] } },
    GROUPS = { group_count: { at: 0, prop: "status" } },
    SUM = { aggregate: { fn: "sum", at: 0, prop: "total" } },
    SUM_BY = {
      aggregate: {
        fn: "sum",
        at: 0,
        prop: "total",
        group_by: { at: 0, prop: "status" },
      },
    };

  it("draws one number as a figure, or a table when asked", () => {
    expect(glyph({ count: {} })).toBe("figure");
    expect(glyph(SUM)).toBe("figure");
    expect(glyph({ count: {} }, "figure")).toBe("figure");
    expect(glyph({ count: {} }, "table")).toBe("table");
    // A chart of one number isn't one: the page shows it as a figure here.
    expect(glyph({ count: {} }, "bar")).toBe("figure");
    expect(glyph(SUM, "line")).toBe("figure");
  });

  it("draws groups as bars unless asked for a line or a table", () => {
    expect(glyph(GROUPS)).toBe("bar");
    expect(glyph(SUM_BY)).toBe("bar");
    expect(glyph(GROUPS, "line")).toBe("line");
    expect(glyph(SUM_BY, "table")).toBe("table");
    expect(glyph(GROUPS, "figure")).toBe("bar");
  });

  it("draws hours of the day and days of the week as bars, a line asked too (contract 4.46.0)", () => {
    const hourly = {
        group_count: {
          at: 0,
          prop: "opened_at",
          bucket: "hour_of_day",
          time_zone: "Europe/Berlin",
        },
      },
      weekly = {
        ...SUM_BY,
        aggregate: {
          ...SUM_BY.aggregate,
          group_by: { at: 0, prop: "opened_at", bucket: "day_of_week" },
          limit: 7,
        },
      };
    expect(glyph(hourly, "line")).toBe("bar");
    expect(glyph(weekly, "line")).toBe("bar");
    expect(glyph(hourly)).toBe("bar");
    expect(glyph(weekly, "table")).toBe("table");
    // A calendar period keeps its line.
    expect(
      glyph(
        { group_count: { at: 0, prop: "opened_at", bucket: "month" } },
        "line",
      ),
    ).toBe("line");
  });

  it("draws rows as a table unless asked for a chart", () => {
    expect(glyph(ROWS)).toBe("table");
    expect(glyph(ROWS, "figure")).toBe("table");
    expect(glyph(ROWS, "bar")).toBe("bar");
    expect(glyph(ROWS, "line")).toBe("line");
  });

  it("draws a query it can't read as a table", () => {
    expect(
      tileGlyph({
        query: null as unknown as DashboardTile["query"],
        visual: {},
      }),
    ).toBe("table");
    expect(glyph({})).toBe("table");
  });
});

describe("previewRows", () => {
  it("is the first rows of tiles, each with its title and glyph", () => {
    const s: DashboardSpec = {
      v: 1,
      tiles: [
        tile("a"),
        tile("b", {
          title: "By status",
          query: {
            start: { type: "Invoice" },
            return: { group_count: { at: 0, prop: "status" } },
          },
        }),
        tile("c", { visual: { kind: "table" } }),
        tile("d"),
        tile("e"),
      ],
      layout: { rows: [["a", "b"], ["c"], ["d"], ["e"]] },
    };
    expect(previewRows(s)).toEqual([
      [
        { id: "a", title: "Tile a", glyph: "figure" },
        { id: "b", title: "By status", glyph: "bar" },
      ],
      [{ id: "c", title: "Tile c", glyph: "table" }],
      [{ id: "d", title: "Tile d", glyph: "figure" }],
    ]);
    expect(previewRows(s, 1)).toHaveLength(1);
    expect(previewRows(s, 9)).toHaveLength(4);
    expect(previewRows(EMPTY_SPEC)).toEqual([]);
  });
});

describe("NEW_DASHBOARD_PROMPT", () => {
  it("leaves the caret after a colon and a space, for what to build", () => {
    expect(NEW_DASHBOARD_PROMPT).toBe("Build me a dashboard for: ");
  });
});

describe("sharing", () => {
  it("links a dashboard's page with its workspace", () => {
    expect(workspaceLink("https://f.example", "ws_acme", "d/1")).toBe(
      "https://f.example/dashboards/d%2F1?workspace=ws_acme",
    );
  });

  it("says why a public link can't be made, unless there are none to make", () => {
    expect(publishBlockText("FOUNDRY_DASHBOARD_PUBLISH_BLOCK_ADMIN_ONLY")).toBe(
      "Only owners and admins make public links",
    );
    expect(
      publishBlockText("FOUNDRY_DASHBOARD_PUBLISH_BLOCK_WORKSPACE_OFF"),
    ).toBe("Turned off for this workspace");
    for (const block of [
      "FOUNDRY_DASHBOARD_PUBLISH_BLOCK_UNAVAILABLE",
      "FOUNDRY_DASHBOARD_PUBLISH_BLOCK_UNSPECIFIED",
      undefined,
    ] as const)
      expect(publishBlockText(block)).toBeUndefined();
  });

  it("reads a public link's state as the WFE gives it", () => {
    const day = (iso: string) => iso.slice(0, 10);
    expect(linkState(undefined, day)).toBeUndefined();
    expect(linkState(null, day)).toBeUndefined();
    expect(linkState({}, day)).toEqual({ live: true });
    expect(
      linkState(
        {
          status: "FOUNDRY_DASHBOARD_SHARE_STATUS_LIVE",
          expiresAt: "2026-12-16T09:00:00Z",
        },
        day,
      ),
    ).toEqual({ live: true, detail: "expires 2026-12-16" });
    expect(
      linkState(
        {
          status: "FOUNDRY_DASHBOARD_SHARE_STATUS_EXPIRED",
          expiresAt: "2026-12-16T09:00:00Z",
        },
        day,
      ),
    ).toEqual({ live: false, detail: "expired" });
    expect(
      linkState(
        { status: "FOUNDRY_DASHBOARD_SHARE_STATUS_WORKSPACE_OFF" },
        day,
      ),
    ).toEqual({ live: false, detail: "turned off for this workspace" });
    expect(
      linkState({ status: "FOUNDRY_DASHBOARD_SHARE_STATUS_UNAVAILABLE" }, day),
    ).toEqual({ live: false, detail: "off here" });
    expect(linkText({ live: true })).toBe("Public link");
    expect(linkText({ live: false, detail: "expired" })).toBe(
      "Public link · expired",
    );
  });
});
