import { describe, expect, it } from "vitest";
import type {
  AskResult,
  AskUsage,
  OntologyQuery,
  QueryOutput,
} from "@/shared/wfe";
import {
  parseAskResult,
  parseOutput,
  parseQuery,
  parseVisuals,
} from "@/web/areas/ontology/ask-model";
import {
  cellOf,
  cellText,
  chartHeight,
  columnHeadings,
  drawable,
  placeVisuals,
  visualPlan,
  visualTitle,
  type VisualPlan,
} from "@/web/areas/ontology/ask-visuals";
import { NO_NAMING, type Naming } from "@/web/areas/explore/naming";
import { contractErrors } from "../../mock/agent-contract";

// Ask's visuals (contract 3.11.0): a result's recorded query outputs and an
// answer's visuals parsed without trust, and how each output is drawn, by
// its shape and the visual's hint. Every well-formed fixture is the engine's
// JSON: it fits ask_result.json.

const USAGE: AskUsage = {
  input: 0,
  cache_read: 0,
  cache_write: 0,
  output: 0,
  usd: 0,
};

/** An output fixture, held to ask_result.json's RecordedOutput. */
const output = <T extends QueryOutput>(o: T): T => {
  expect(contractErrors("ask_result#/$defs/RecordedOutput", o)).toEqual([]);
  return o;
};

const BY_STATUS: OntologyQuery = {
  start: { type: "Invoice", where: [], ids: null, text: null },
  steps: [],
  filters: [],
  return: { group_count: { at: 0, prop: "status", limit: 50 } },
};
const SUM_BY_CUSTOMER: OntologyQuery = {
  start: { type: "Invoice", where: [], ids: null, text: null },
  steps: [{ via: "billed_to", dir: "out", to: "Customer", where: [] }],
  filters: [],
  return: {
    aggregate: {
      fn: "sum",
      at: 0,
      prop: "amount_due",
      group_by: { at: 1, prop: "name" },
      limit: 50,
    },
  },
};
const LARGEST: OntologyQuery = {
  start: { type: "Invoice", where: [], ids: null, text: null },
  steps: [{ via: "billed_to", dir: "out", to: "Customer", where: [] }],
  filters: [],
  return: {
    rows: {
      columns: [
        { at: 0, prop: null },
        { at: 0, prop: "amount_due" },
        { at: 1, prop: null },
        { at: 0, prop: "terms" },
      ],
      order_by: { at: 0, prop: "amount_due", desc: true },
      limit: 3,
    },
  },
};
const COUNT: OntologyQuery = {
  start: { type: "Invoice", where: [], ids: null, text: null },
  steps: [],
  filters: [],
  return: { count: { distinct_at: null } },
};
const AVERAGE: OntologyQuery = {
  ...COUNT,
  return: {
    aggregate: { fn: "avg", at: 0, prop: "amount_due", group_by: null },
  },
};

const invoice = (id: string, name = id) => ({ type: "Invoice", id, name });
const globex = { type: "Customer", id: "cus_GLOBEX01", name: "Globex" };
// The engine gives every group's value but null as {"untrusted": text}.
const STATUSES = output({
  kind: "group_count",
  groups: [
    { value: { untrusted: "paid" }, count: 40 },
    { value: { untrusted: "open" }, count: 20 },
    { value: null, count: 5 },
  ],
  total_groups: 3,
});
const ROWS = output({
  kind: "rows",
  rows: [
    {
      cells: [invoice("in_1"), 1_200_000, globex, { untrusted: "Net 30" }],
      edges: [
        {
          step: 0,
          fact: {
            link: "billed_to",
            subject: { type: "Invoice", id: "in_1" },
            object: { type: "Customer", id: "cus_GLOBEX01" },
          },
        },
      ],
    },
    { cells: [invoice("in_2"), 900_000, globex, null], edges: [] },
    { cells: [invoice("in_3"), null, globex, "Net 60"], edges: [] },
  ],
  total: 65,
  cut: "2 rows left out",
});

/** A plan's chart, or a failure naming what it was instead. */
function chartOf(plan: VisualPlan) {
  if (plan.kind !== "chart") throw new Error(`a ${plan.kind}, not a chart`);
  return plan.chart;
}

describe("recorded outputs", () => {
  it("parse every shape the engine records", () => {
    const shapes: QueryOutput[] = [
      STATUSES,
      ROWS,
      output({ kind: "count", count: 12 }),
      output({ kind: "aggregate", value: 1250.5, values: 4 }),
      output({ kind: "aggregate", value: null, values: 0 }),
      // The least or greatest of dates or datetimes (contract 4.38.0).
      output({ kind: "aggregate", value: "2026-03-14T08:30:00Z", values: 3 }),
      output({
        kind: "grouped_aggregate",
        groups: [
          { value: { untrusted: "2026-Q1" }, aggregate: "2026-03", values: 2 },
        ],
        total_groups: 1,
      }),
      output({
        kind: "grouped_aggregate",
        groups: [
          { value: { untrusted: "Globex" }, aggregate: 1_200_000, values: 2 },
          { value: null, aggregate: null, values: 0 },
        ],
        total_groups: 9,
        cut: null,
      }),
    ];
    for (const o of shapes) {
      const { cut, ...rest } = o;
      expect(parseOutput(o), o.kind).toEqual(cut ? o : rest);
    }
  });

  it("refuses what isn't an output", () => {
    for (const bad of [
      null,
      "rows",
      [],
      { kind: "table", rows: [] },
      { kind: "rows", rows: [] },
      { kind: "rows", rows: [{ edges: [] }], total: 1 },
      { kind: "rows", rows: "<table>", total: 1 },
      { kind: "count", count: -1 },
      { kind: "count", count: 1.5 },
      { kind: "aggregate", value: true, values: 1 },
      { kind: "aggregate", value: "", values: 1 },
      { kind: "aggregate", value: { untrusted: "12" }, values: 1 },
      { kind: "aggregate", value: 1 },
      { kind: "group_count", groups: [{ count: 1 }], total_groups: 1 },
      { kind: "group_count", groups: [{ value: "a", count: 1 }] },
      { kind: "group_count", groups: [4], total_groups: 1 },
      {
        kind: "grouped_aggregate",
        groups: [{ value: "a", aggregate: 1 }],
        total_groups: 1,
      },
    ])
      expect(parseOutput(bad), JSON.stringify(bad)).toBe(undefined);
    // A row without edges has none; a cut that isn't text is no cut.
    expect(
      parseOutput({ kind: "rows", rows: [{ cells: [1] }], total: 1, cut: 4 }),
    ).toEqual({ kind: "rows", rows: [{ cells: [1], edges: [] }], total: 1 });
  });
});

describe("an answer's visuals", () => {
  const ids = new Set(["e1", "e2", "e3", "e4", "e5", "e6"]);

  it("keep what can be drawn: a query result, once, after a block the answer has", () => {
    expect(
      parseVisuals(
        [
          { evidence_id: "e1", after: 0, kind: "bar", title: "By status" },
          { evidence_id: "e2", after: null, kind: null, title: null },
          { evidence_id: "e1", after: 1 },
          { evidence_id: "e9" },
          { evidence_id: "e3", after: 2 },
          { evidence_id: "e3", after: -1 },
          { evidence_id: "e3", after: 0.5 },
          { evidence_id: "e3", after: "0" },
          { after: 0 },
          "e4",
          { evidence_id: "e4", kind: "pie" },
        ],
        ids,
        2,
      ),
    ).toEqual([
      { evidence_id: "e1", after: 0, kind: "bar", title: "By status" },
      { evidence_id: "e2" },
      // A kind the page doesn't know is no hint: the shape decides.
      { evidence_id: "e4" },
    ]);
    expect(parseVisuals(undefined, ids, 2)).toEqual([]);
    expect(parseVisuals({ evidence_id: "e1" }, ids, 2)).toEqual([]);
  });

  it("keep at most four, and only plain-text titles of 80 characters", () => {
    const many = ["e1", "e2", "e3", "e4", "e5", "e6"].map((e) => ({
      evidence_id: e,
    }));
    expect(parseVisuals(many, ids, 1).map((v) => v.evidence_id)).toEqual([
      "e1",
      "e2",
      "e3",
      "e4",
    ]);
    const [marked, long, blank, notText] = parseVisuals(
      [
        {
          evidence_id: "e1",
          title:
            '<img src=x onerror="alert(1)">**Top** [customers](https://e.com)',
        },
        { evidence_id: "e2", title: "é".repeat(90) },
        { evidence_id: "e3", title: "  <b></b> " },
        { evidence_id: "e4", title: 4 },
      ],
      ids,
      1,
    );
    expect(marked!.title).toBe("Top customers");
    expect([...long!.title!]).toHaveLength(80);
    expect(long!.title!.endsWith("é…")).toBe(true);
    expect(blank).toEqual({ evidence_id: "e3" });
    expect(notText).toEqual({ evidence_id: "e4" });
  });

  it("read with their outputs from a result, and an earlier contract's result reads without", () => {
    const answered = {
      status: "answered",
      answer: {
        blocks: [
          { para: "Most are paid [c1]." },
          { list: ["Globex owes most [c2]"] },
        ],
        visuals: [
          { evidence_id: "e2", after: 0, title: "Invoices by status" },
          { evidence_id: "e3", kind: "bar" },
        ],
      },
      citations: [
        {
          marker: "c1",
          evidence_id: "e2",
          target: { result: { evidence_id: "e2" } },
        },
        {
          marker: "c2",
          evidence_id: "e3",
          target: { entity: { type: "Customer", id: "cus_GLOBEX01" } },
        },
      ],
      queries: [
        { evidence_id: "e2", query: BY_STATUS, output: STATUSES },
        { evidence_id: "e3", query: LARGEST, output: ROWS },
      ],
      usage: USAGE,
    };
    expect(contractErrors("ask_result", answered)).toEqual([]);
    const parsed = parseAskResult(JSON.stringify(answered))!;
    expect(parsed).toEqual({
      ...answered,
      queries: answered.queries.map((q) => ({
        ...q,
        query: parseQuery(q.query),
      })),
    });
    if (parsed.status !== "answered") throw new Error(parsed.status);
    expect(drawable(parsed).map((d) => d.output.kind)).toEqual([
      "group_count",
      "rows",
    ]);

    // A list leaves outputs out: the visuals are kept, none drawable yet.
    const listed = parseAskResult(
      JSON.stringify({
        ...answered,
        queries: answered.queries.map(({ output: _, ...q }) => q),
      }),
    )!;
    if (listed.status !== "answered") throw new Error(listed.status);
    expect(listed.answer.visuals).toHaveLength(2);
    expect(drawable(listed)).toEqual([]);

    // A 3.10.0 result: no outputs, no visuals, and it still fits.
    const before = {
      ...answered,
      answer: { blocks: answered.answer.blocks },
      queries: [{ evidence_id: "e2", query: BY_STATUS }],
    };
    expect(contractErrors("ask_result", before)).toEqual([]);
    const old = parseAskResult(JSON.stringify(before))!;
    expect(old).toMatchObject({ answer: { blocks: before.answer.blocks } });
    if (old.status !== "answered") throw new Error(old.status);
    expect(old.answer.visuals).toBe(undefined);
    expect(old.queries[0]!.output).toBe(undefined);

    // A visual follows the blocks kept: one after a block that doesn't
    // read follows the block before it; an output that doesn't read is
    // none.
    const odd = parseAskResult(
      JSON.stringify({
        ...answered,
        answer: {
          blocks: [{ img: "x" }, { para: "A" }, 4, { para: "B" }],
          visuals: [
            { evidence_id: "e2", after: 0 },
            { evidence_id: "e3", after: 2 },
          ],
        },
        queries: [
          { evidence_id: "e2", query: BY_STATUS, output: { kind: "pie" } },
          { evidence_id: "e3", query: LARGEST, output: ROWS },
        ],
      }),
    )!;
    if (odd.status !== "answered") throw new Error(odd.status);
    expect(odd.answer.visuals).toEqual([
      { evidence_id: "e2", after: 0 },
      { evidence_id: "e3", after: 0 },
    ]);
    expect(odd.queries[0]!.output).toBe(undefined);
    expect(drawable(odd).map((d) => d.visual.evidence_id)).toEqual(["e3"]);
  });

  it("are placed after their blocks, the rest after the last", () => {
    const v = (evidence_id: string, after?: number) => ({
      visual: { evidence_id, ...(after !== undefined ? { after } : {}) },
    });
    const ids = (placed: { visual: { evidence_id: string } }[][]) =>
      placed.map((p) => p.map((d) => d.visual.evidence_id));
    expect(
      ids(placeVisuals([v("e1", 2), v("e2"), v("e3", 0), v("e4", 9)], 3)),
    ).toEqual([["e3"], [], ["e1", "e2", "e4"]]);
    expect(ids(placeVisuals([v("e1", 0), v("e2")], 0))).toEqual([["e1", "e2"]]);
  });
});

describe("cells", () => {
  it("are an entity only in an entity column, and every other value is text", () => {
    expect(cellOf(globex, true)).toEqual({
      kind: "entity",
      ref: { type: "Customer", id: "cus_GLOBEX01" },
      name: "Globex",
    });
    expect(cellOf(globex)).toEqual({
      kind: "text",
      text: "type: Customer · id: cus_GLOBEX01 · name: Globex",
      untrusted: false,
    });
    expect(cellOf({ untrusted: "<script>alert(1)</script>" })).toEqual({
      kind: "text",
      text: "<script>alert(1)</script>",
      untrusted: true,
    });
    expect(cellOf({ untrusted: 30 })).toEqual({
      kind: "text",
      text: "30",
      untrusted: true,
    });
    expect(cellOf({ untrusted: "x", more: 1 })).toMatchObject({
      untrusted: false,
    });
    expect(cellOf(true)).toEqual({
      kind: "text",
      text: "true",
      untrusted: false,
    });
    expect(cellOf([1, "a"])).toEqual({
      kind: "text",
      text: "1, a",
      untrusted: false,
    });
    expect(cellOf(Number.NaN)).toMatchObject({ kind: "text", text: "NaN" });
    expect(cellOf(undefined)).toEqual({ kind: "none" });
    expect(cellText(cellOf(1_200_000.5))).toBe("1,200,000.5");
    expect(cellText(cellOf(null))).toBe("—");
    expect(cellText(cellOf(globex, true))).toBe("Globex");
  });

  it("say lists and objects in words, never as JSON", () => {
    expect(cellOf([1200, null, true])).toEqual({
      kind: "text",
      text: "1,200, —, true",
      untrusted: false,
    });
    expect(cellOf({ due_days: 30, tiers: ["gold", "silver"] })).toEqual({
      kind: "text",
      text: "due days: 30 · tiers: gold, silver",
      untrusted: false,
    });
    // A document's text anywhere inside marks the whole cell as a document's.
    expect(cellOf(["net 30", { untrusted: "<b>net 60</b>" }])).toEqual({
      kind: "text",
      text: "net 30, <b>net 60</b>",
      untrusted: true,
    });
    expect(cellOf({ untrusted: ["a", "b"] })).toEqual({
      kind: "text",
      text: "a, b",
      untrusted: true,
    });
    // An entity in a list is its fields: only an entity column links.
    expect(cellOf([globex], true)).toMatchObject({
      text: "type: Customer · id: cus_GLOBEX01 · name: Globex",
    });
    // Nothing in it is no value.
    expect(cellOf([])).toEqual({ kind: "none" });
    expect(cellOf({})).toEqual({ kind: "none" });
    for (const v of [[1, [2, { a: 3 }]], { a: { b: [1, 2] } }])
      expect(cellText(cellOf(v))).not.toMatch(/[[\]{}"]/);
  });
});

describe("visual plans", () => {
  it("draw a count or an aggregate as a figure, or as a table when asked", () => {
    const count = output({ kind: "count", count: 12 });
    expect(visualPlan(count, COUNT)).toEqual({
      kind: "figure",
      title: "Number of invoices",
      note: "",
      value: { kind: "number", value: 12 },
      detail: "",
    });
    expect(
      visualPlan(count, COUNT, { kind: "figure", title: "Invoices" }),
    ).toMatchObject({ kind: "figure", title: "Invoices" });
    const avg = output({ kind: "aggregate", value: 1250.5, values: 4 });
    expect(visualPlan(avg, AVERAGE)).toMatchObject({
      kind: "figure",
      title: "Average amount due",
      value: { kind: "number", value: 1250.5 },
      detail: "Over 4 values",
    });
    expect(
      visualPlan(
        output({ kind: "aggregate", value: null, values: 0 }),
        AVERAGE,
      ),
    ).toMatchObject({ value: { kind: "none" }, detail: "Over 0 values" });
    // A bar or a line doesn't suit one number: a table.
    for (const kind of ["table", "bar", "line"] as const)
      expect(visualPlan(count, COUNT, { kind }).kind, kind).toBe("table");
    expect(visualPlan(count, COUNT, { kind: "table" })).toMatchObject({
      table: { columns: [{ label: "Count of distinct Invoice" }] },
    });
    expect(visualPlan(avg, AVERAGE, { kind: "table" })).toMatchObject({
      table: {
        columns: [
          { label: "Average of Invoice amount due", numeric: true },
          { label: "Values", numeric: true },
        ],
        rows: [
          [
            { kind: "number", value: 1250.5 },
            { kind: "number", value: 4 },
          ],
        ],
      },
    });
  });

  it("draw counts by value as upright bars, most first, those without one named", () => {
    const plan = visualPlan(STATUSES, BY_STATUS);
    expect(plan).toMatchObject({
      kind: "chart",
      title: "Invoices by status",
      note: "3 groups",
    });
    expect(chartOf(plan)).toEqual({
      kind: "bar",
      label: "Invoice status",
      measure: "Count",
      horizontal: false,
      points: [
        { label: "paid", value: 40 },
        { label: "open", value: 20 },
        { label: "No status", value: 5 },
      ],
    });
    if (plan.kind !== "chart") return;
    expect(plan.table.columns).toEqual([
      { label: "Invoice status", numeric: false },
      { label: "Count", numeric: true },
    ]);
    expect(plan.table.rows[2]).toEqual([
      { kind: "none" },
      { kind: "number", value: 5 },
    ]);
    // Asked for a table, a figure or a line (not dates): the table.
    for (const kind of ["table", "figure", "line"] as const)
      expect(visualPlan(STATUSES, BY_STATUS, { kind }).kind, kind).toBe(
        "table",
      );
    // One group is no chart.
    expect(
      visualPlan(
        output({
          kind: "group_count",
          groups: [{ value: { untrusted: "paid" }, count: 3 }],
          total_groups: 1,
        }),
        BY_STATUS,
      ).kind,
    ).toBe("table");
  });

  it("draw a computed measure's groups as bars, saying how many each skipped", () => {
    const query: OntologyQuery = {
      start: { type: "Ticket" },
      return: {
        aggregate: {
          fn: "avg",
          at: 0,
          expr: { days_between: ["opened_at", "closed_at"] },
          group_by: { at: 0, prop: "priority" },
          limit: 20,
        },
      },
    };
    const days = output({
      kind: "grouped_aggregate",
      groups: [
        {
          value: { untrusted: "high" },
          aggregate: 6.375,
          values: 2,
          skipped: 1,
        },
        { value: { untrusted: "low" }, aggregate: 1.5, values: 1 },
      ],
      total_groups: 2,
    });
    expect(parseOutput(days)).toEqual(days);
    const plan = visualPlan(days, query);
    expect(plan).toMatchObject({
      kind: "chart",
      title: "Average days from opened at to closed at by priority",
    });
    expect(chartOf(plan)).toMatchObject({
      kind: "bar",
      label: "Ticket priority",
      measure: "Average of Ticket: days from opened at to closed at",
      points: [
        {
          label: "high",
          value: 6.375,
          detail: "Over 2 values · 1 without one, skipped",
        },
        { label: "low", value: 1.5, detail: "Over 1 value" },
      ],
    });
    if (plan.kind !== "chart") return;
    expect(plan.table.columns.map((c) => c.label)).toEqual([
      "Ticket priority",
      "Average of Ticket: days from opened at to closed at",
      "Values",
      "Skipped",
    ]);
    expect(plan.table.rows.map((r) => r[3])).toEqual([
      { kind: "number", value: 1 },
      { kind: "number", value: 0 },
    ]);
    // Ungrouped, a figure over its values, the skipped said.
    const one = output({
      kind: "aggregate",
      value: 4.2,
      values: 28,
      skipped: 12,
    });
    expect(parseOutput(one)).toEqual(one);
    expect(
      visualPlan(one, {
        ...query,
        return: {
          aggregate: {
            fn: "avg",
            at: 0,
            expr: { days_between: ["opened_at", "closed_at"] },
          },
        },
      }),
    ).toMatchObject({
      kind: "figure",
      detail: "Over 28 values · 12 without one, skipped",
    });
    // A skipped that isn't a count is no output; 0 is as if left out.
    expect(parseOutput({ ...one, skipped: -1 })).toBe(undefined);
    expect(parseOutput({ ...one, skipped: 0 })).toEqual({
      kind: "aggregate",
      value: 4.2,
      values: 28,
    });
  });

  it("show a computed column as its numbers, and bar it when asked", () => {
    const query = parseQuery({
      start: { type: "Deal" },
      return: {
        rows: {
          columns: [
            { at: 0, prop: null },
            {
              at: 0,
              prop: null,
              expr: { days_between: ["opened_on", "closed_on"] },
            },
          ],
          order_by: {
            at: 0,
            expr: { days_between: ["opened_on", "closed_on"] },
            desc: true,
          },
        },
      },
    })!;
    const rows = output({
      kind: "rows",
      rows: [
        {
          cells: [{ type: "Deal", id: "d1", name: "Acme renewal" }, 41.5],
          edges: [],
        },
        {
          cells: [{ type: "Deal", id: "d3", name: "Initech" }, 12.25],
          edges: [],
        },
        {
          cells: [{ type: "Deal", id: "d2", name: "Globex" }, null],
          edges: [],
        },
      ],
      total: 3,
    });
    const plan = visualPlan(rows, query, { kind: "bar" });
    expect(chartOf(plan)).toMatchObject({
      kind: "bar",
      label: "Deal",
      measure: "Deal: days from opened on to closed on",
      // The deal with none isn't drawn.
      points: [
        {
          label: "Acme renewal",
          value: 41.5,
          entity: { type: "Deal", id: "d1" },
        },
        { label: "Initech", value: 12.25, entity: { type: "Deal", id: "d3" } },
      ],
    });
    // Its table shows each, the one with none empty.
    if (plan.kind !== "chart") return;
    expect(plan.table.rows.map((r) => r[1])).toEqual([
      { kind: "number", value: 41.5 },
      { kind: "number", value: 12.25 },
      { kind: "none" },
    ]);
  });

  it("turn bars sideways for long or many labels, and say what the bound left out", () => {
    const sums = output({
      kind: "grouped_aggregate",
      groups: [
        {
          value: { untrusted: "Globex Corporation" },
          aggregate: 1_200_000,
          values: 2,
        },
        { value: { untrusted: "Initech" }, aggregate: 900_000.5, values: 1 },
        { value: { untrusted: "Hooli" }, aggregate: null, values: 0 },
      ],
      total_groups: 12,
      cut: "1 group left out",
    });
    const plan = visualPlan(sums, SUM_BY_CUSTOMER, { kind: "bar" });
    expect(plan.note).toBe("3 of 12 groups · 1 group left out");
    expect(chartOf(plan)).toEqual({
      kind: "bar",
      label: "Customer",
      measure: "Sum of Invoice amount due",
      horizontal: true,
      // An aggregate of no values has no bar; the table keeps its row.
      points: [
        {
          label: "Globex Corporation",
          value: 1_200_000,
          detail: "Over 2 values",
        },
        { label: "Initech", value: 900_000.5, detail: "Over 1 value" },
      ],
    });
    if (plan.kind !== "chart") return;
    expect(plan.table.rows).toHaveLength(3);
    expect(plan.table.columns.map((c) => c.label)).toEqual([
      "Customer",
      "Sum of Invoice amount due",
      "Values",
    ]);
    // Nine short labels turn sideways too.
    const nine = output({
      kind: "group_count",
      groups: Array.from({ length: 9 }, (_, i) => ({
        value: { untrusted: `${i}` },
        count: 9 - i,
      })),
      total_groups: 9,
    });
    const sideways = chartOf(visualPlan(nine, BY_STATUS));
    expect(sideways.horizontal).toBe(true);
    expect(sideways.points[0]).toEqual({ label: "0", value: 9 });
  });

  it("draw a least or greatest time as its text, as a figure or a table that isn't numbers", () => {
    const latest = output({
      kind: "aggregate",
      value: "2026-03-14T08:30:00Z",
      values: 3,
    });
    const closed: OntologyQuery = {
      ...COUNT,
      return: {
        aggregate: { fn: "max", at: 0, prop: "closed_at", group_by: null },
      },
    };
    expect(visualPlan(latest, closed)).toEqual({
      kind: "figure",
      title: "Highest closed at",
      note: "",
      value: { kind: "text", text: "2026-03-14T08:30:00Z", untrusted: false },
      detail: "Over 3 values",
    });
    expect(visualPlan(latest, closed, { kind: "bar" })).toMatchObject({
      kind: "table",
      table: {
        columns: [
          { label: "Highest of Invoice closed at", numeric: false },
          { label: "Values", numeric: true },
        ],
      },
    });
  });

  it("show groups of a least or greatest time as a table, whatever the hint", () => {
    const byQuarter = output({
      kind: "grouped_aggregate",
      groups: [
        { value: { untrusted: "2026-Q1" }, aggregate: "2026-03-30", values: 2 },
        { value: { untrusted: "2026-Q2" }, aggregate: "2026-05", values: 1 },
        { value: null, aggregate: null, values: 0 },
      ],
      total_groups: 3,
    });
    const earliest: OntologyQuery = {
      ...COUNT,
      return: {
        aggregate: {
          fn: "min",
          at: 0,
          prop: "due_on",
          group_by: { at: 0, prop: "issued_on", bucket: "quarter" },
        },
      },
    };
    for (const kind of [undefined, "bar", "line"] as const)
      expect(visualPlan(byQuarter, earliest, { kind }), kind).toMatchObject({
        kind: "table",
        title: "Lowest due on by quarter of issued on",
        table: {
          columns: [
            { label: "Invoice issued on by quarter", numeric: false },
            { label: "Lowest of Invoice due on", numeric: false },
            { label: "Values", numeric: true },
          ],
          rows: [
            [
              { kind: "text", text: "2026-Q1", untrusted: false },
              { kind: "text", text: "2026-03-30", untrusted: false },
              { kind: "number", value: 2 },
            ],
            [
              { kind: "text", text: "2026-Q2", untrusted: false },
              { kind: "text", text: "2026-05", untrusted: false },
              { kind: "number", value: 1 },
            ],
            [{ kind: "none" }, { kind: "none" }, { kind: "number", value: 0 }],
          ],
        },
      });
  });

  it("draw hours of the day and days of the week as bars in their order, never a line (contract 4.46.0)", () => {
    const byHour: OntologyQuery = {
      ...BY_STATUS,
      return: {
        group_count: {
          at: 0,
          prop: "opened_at",
          bucket: "hour_of_day",
          time_zone: "Europe/Berlin",
        },
      },
    };
    // Every hour, as the engine orders them, early hours first.
    const hours = output({
      kind: "group_count",
      groups: [
        ...Array.from({ length: 24 }, (_, h) => ({
          value: { untrusted: `${String(h).padStart(2, "0")}:00` } as {
            untrusted: string;
          } | null,
          count: (h * 7) % 5,
        })),
        { value: null, count: 2 },
      ],
      total_groups: 25,
    });
    for (const hint of [
      {},
      { kind: "line" as const },
      { kind: "bar" as const },
    ]) {
      const plan = visualPlan(hours, byHour, hint);
      expect(plan.title).toBe("Invoices by hour of day (Berlin) of opened at");
      const chart = chartOf(plan);
      expect(chart.kind).toBe("bar");
      expect(chart.label).toBe("Invoice opened at by hour of day (Berlin)");
      // In the hours' order, not most first, the absent group last.
      expect(chart.points.slice(0, 24).map((p) => p.label)).toEqual(
        Array.from(
          { length: 24 },
          (_, h) => `${String(h).padStart(2, "0")}:00`,
        ),
      );
      // An hour is no number and no date: its column is text.
      expect(plan.kind === "chart" && plan.table.columns[0]?.numeric).toBe(
        false,
      );
      expect(plan.note).not.toContain("A line needs");
    }
    const byDay: OntologyQuery = {
      ...BY_STATUS,
      return: {
        group_count: { at: 0, prop: "signed_on", bucket: "day_of_week" },
      },
    };
    const days = output({
      kind: "group_count",
      groups: ["Mon", "Tue", "Sun"].map((d, i) => ({
        value: { untrusted: d },
        count: 3 - i,
      })),
      total_groups: 3,
    });
    expect(chartOf(visualPlan(days, byDay, { kind: "line" }))).toMatchObject({
      kind: "bar",
      points: [{ label: "Mon" }, { label: "Tue" }, { label: "Sun" }],
    });
    // A table asked is a table.
    expect(visualPlan(days, byDay, { kind: "table" }).kind).toBe("table");
  });

  it("draw counts by calendar period as a line in time order, only when the output holds every period", () => {
    const byYear: OntologyQuery = {
      ...BY_STATUS,
      return: { group_count: { at: 0, prop: "signed_on", bucket: "year" } },
    };
    const years = output({
      kind: "group_count",
      groups: [
        { value: { untrusted: "2025" }, count: 4 },
        { value: { untrusted: "2026" }, count: 9 },
        { value: null, count: 1 },
      ],
      total_groups: 3,
    });
    const plan = visualPlan(years, byYear);
    expect(plan.title).toBe("Invoices by year of signed on");
    expect(chartOf(plan)).toEqual({
      kind: "line",
      label: "Invoice signed on by year",
      measure: "Count",
      horizontal: false,
      points: [
        { label: "2025", value: 4, at: Date.UTC(2025, 0, 1) },
        { label: "2026", value: 9, at: Date.UTC(2026, 0, 1) },
      ],
    });
    // A year is a period, not a number: its column isn't numbers.
    expect(plan.kind === "chart" && plan.table.columns[0]).toEqual({
      label: "Invoice signed on by year",
      numeric: false,
    });
    // Weeks and quarters at the day each begins (an ISO week's Monday).
    const byWeek: OntologyQuery = {
      ...BY_STATUS,
      return: { group_count: { at: 0, prop: "signed_on", bucket: "week" } },
    };
    const weeks = output({
      kind: "group_count",
      groups: [
        { value: { untrusted: "2026-W01" }, count: 1 },
        { value: { untrusted: "2026-W11" }, count: 2 },
      ],
      total_groups: 2,
    });
    expect(chartOf(visualPlan(weeks, byWeek)).points).toMatchObject([
      { at: Date.UTC(2025, 11, 29) },
      { at: Date.UTC(2026, 2, 9) },
    ]);
    const quarters = output({
      kind: "group_count",
      groups: [
        { value: { untrusted: "2026-Q1" }, count: 1 },
        { value: { untrusted: "2026-Q4" }, count: 2 },
      ],
      total_groups: 2,
    });
    expect(
      chartOf(
        visualPlan(quarters, {
          ...BY_STATUS,
          return: {
            group_count: { at: 0, prop: "signed_on", bucket: "quarter" },
          },
        }),
      ).points,
    ).toMatchObject([
      { at: Date.UTC(2026, 0, 1) },
      { at: Date.UTC(2026, 9, 1) },
    ]);
    // The latest periods of more are bars in the engine's time order.
    const some = output({ ...weeks, total_groups: 5 });
    const cut = visualPlan(some, byWeek);
    expect(chartOf(cut).kind).toBe("bar");
    expect(chartOf(cut).points.map((p) => p.label)).toEqual([
      "2026-W01",
      "2026-W11",
    ]);
    // Without a bucket, years are numbers: bars, not a line.
    expect(
      chartOf(
        visualPlan(years, {
          ...BY_STATUS,
          return: { group_count: { at: 0, prop: "year" } },
        }),
      ).kind,
    ).toBe("bar");
  });

  it("draw counts by date as a line, oldest first, those without one left to the table", () => {
    const byDay = output({
      kind: "group_count",
      groups: [
        { value: { untrusted: "2026-10-02" }, count: 4 },
        { value: { untrusted: "2026-09-30" }, count: 2 },
        { value: { untrusted: "2026-10-01T09:00:00Z" }, count: 7 },
        { value: null, count: 1 },
      ],
      total_groups: 4,
    });
    const signed: OntologyQuery = {
      ...BY_STATUS,
      return: { group_count: { at: 0, prop: "signed_on" } },
    };
    expect(chartOf(visualPlan(byDay, signed))).toEqual({
      kind: "line",
      label: "Invoice signed on",
      measure: "Count",
      horizontal: false,
      // Each at its date's time, for a time axis.
      points: [
        { label: "2026-09-30", value: 2, at: Date.UTC(2026, 8, 30) },
        {
          label: "2026-10-01T09:00:00Z",
          value: 7,
          at: Date.UTC(2026, 9, 1, 9),
        },
        { label: "2026-10-02", value: 4, at: Date.UTC(2026, 9, 2) },
      ],
    });
    // In time order, whatever the precision or offset.
    const mixed = output({
      kind: "group_count",
      groups: [
        { value: { untrusted: "2026-01-01T23:00:00-05:00" }, count: 1 },
        { value: { untrusted: "2026-01-02T01:00:00Z" }, count: 2 },
        { value: { untrusted: "2026-01" }, count: 3 },
        { value: { untrusted: "2026-01-02T01:00:00+00:00" }, count: 4 },
      ],
      total_groups: 4,
    });
    // The same time written two ways is in the order its text sorts.
    expect(
      chartOf(visualPlan(mixed, signed)).points.map((p) => p.value),
    ).toEqual([3, 4, 2, 1]);
    // Helix's rendering of a DateTime, as a helix_query's output holds it.
    const helix = output({
      kind: "group_count",
      groups: [
        { value: { untrusted: "2026-01-02T01:00:00.250Z" }, count: 5 },
        { value: { untrusted: "2026-01-02T01:00:00.000Z" }, count: 6 },
      ],
      total_groups: 2,
    });
    expect(chartOf(visualPlan(helix, signed)).points).toEqual([
      {
        label: "2026-01-02T01:00:00.000Z",
        value: 6,
        at: Date.UTC(2026, 0, 2, 1),
      },
      {
        label: "2026-01-02T01:00:00.250Z",
        value: 5,
        at: Date.UTC(2026, 0, 2, 1, 0, 0, 250),
      },
    ]);
    // As bars when asked, in the output's order.
    expect(
      chartOf(visualPlan(byDay, signed, { kind: "bar" })).points.map(
        (p) => p.label,
      ),
    ).toEqual([
      "2026-10-02",
      "2026-09-30",
      "2026-10-01T09:00:00Z",
      "No signed on",
    ]);
  });

  it("draw dates as a line only when the output holds every one", () => {
    const issued: OntologyQuery = {
      ...BY_STATUS,
      return: { group_count: { at: 0, prop: "issued_on", limit: 3 } },
    };
    // The 3 busiest of 300 days, most first: no trend.
    const busiest = output({
      kind: "group_count",
      groups: [
        { value: { untrusted: "2026-10-05" }, count: 9 },
        { value: { untrusted: "2026-10-01" }, count: 7 },
        { value: { untrusted: "2026-10-03" }, count: 4 },
      ],
      total_groups: 300,
    });
    const why =
      "3 of 300 groups · A line needs every date, and this leaves some out";
    // Left to the shape: bars in the output's order, saying why.
    const plan = visualPlan(busiest, issued);
    expect(plan.note).toBe(why);
    expect(chartOf(plan)).toMatchObject({
      kind: "bar",
      points: [
        { label: "2026-10-05", value: 9 },
        { label: "2026-10-01", value: 7 },
        { label: "2026-10-03", value: 4 },
      ],
    });
    // Asked for a line: the table, saying why.
    expect(visualPlan(busiest, issued, { kind: "line" })).toMatchObject({
      kind: "table",
      note: why,
    });
    // Asked for bars or a table: those, with nothing to explain.
    expect(visualPlan(busiest, issued, { kind: "bar" })).toMatchObject({
      kind: "chart",
      note: "3 of 300 groups",
      chart: { kind: "bar" },
    });
    expect(visualPlan(busiest, issued, { kind: "table" })).toMatchObject({
      kind: "table",
      note: "3 of 300 groups",
    });
    // Groups the question's size bound left out are missing dates too.
    const bounded = output({
      ...busiest,
      total_groups: 4,
      cut: "1 group left out",
    });
    expect(chartOf(visualPlan(bounded, issued)).kind).toBe("bar");
    // Every date there is: a line, oldest first, whatever the limit.
    const every = output({ ...busiest, total_groups: 3 });
    expect(chartOf(visualPlan(every, issued, { kind: "line" }))).toMatchObject({
      kind: "line",
      points: [
        { label: "2026-10-01", at: Date.UTC(2026, 9, 1) },
        { label: "2026-10-03", at: Date.UTC(2026, 9, 3) },
        { label: "2026-10-05", at: Date.UTC(2026, 9, 5) },
      ],
    });
    // A date and time written with a space is a date; text shaped like one
    // that isn't, isn't.
    const spaced = output({
      kind: "group_count",
      groups: [
        { value: { untrusted: "2026-10-02 09:30" }, count: 2 },
        { value: { untrusted: "2026-10-01 18:00:00" }, count: 1 },
      ],
      total_groups: 2,
    });
    expect(chartOf(visualPlan(spaced, issued)).points).toEqual([
      {
        label: "2026-10-01 18:00:00",
        value: 1,
        at: new Date(2026, 9, 1, 18).getTime(),
      },
      {
        label: "2026-10-02 09:30",
        value: 2,
        at: new Date(2026, 9, 2, 9, 30).getTime(),
      },
    ]);
    const impossible = output({
      kind: "group_count",
      groups: [
        { value: { untrusted: "2026-13-45" }, count: 2 },
        { value: { untrusted: "2026-10-01" }, count: 1 },
      ],
      total_groups: 2,
    });
    expect(chartOf(visualPlan(impossible, issued)).kind).toBe("bar");
  });

  it("show a group's value as the engine wrote it, not as a document's, its numbers a number column", () => {
    const byQuantity: OntologyQuery = {
      ...BY_STATUS,
      return: { group_count: { at: 0, prop: "quantity" } },
    };
    const quantities = output({
      kind: "group_count",
      groups: [
        { value: { untrusted: "5" }, count: 4 },
        { value: { untrusted: "10" }, count: 3 },
        { value: { untrusted: "-2.5e3" }, count: 2 },
        { value: null, count: 1 },
      ],
      total_groups: 4,
    });
    const plan = visualPlan(quantities, byQuantity);
    if (plan.kind !== "chart") throw new Error(plan.kind);
    // A number column, so it sorts as numbers, each shown as written.
    expect(plan.table.columns[0]).toEqual({
      label: "Invoice quantity",
      numeric: true,
    });
    expect(plan.table.rows.map((r) => r[0])).toEqual([
      { kind: "text", text: "5", untrusted: false },
      { kind: "text", text: "10", untrusted: false },
      { kind: "text", text: "-2.5e3", untrusted: false },
      { kind: "none" },
    ]);
    expect(plan.chart.points.map((p) => p.label)).toEqual([
      "5",
      "10",
      "-2.5e3",
      "No quantity",
    ]);
    // Anything JSON doesn't write as a number makes it a text column.
    for (const text of ["02139", "1.", "+5", ".5", "5 units", "0x1F", ""]) {
      const mixed = visualPlan(
        output({
          kind: "group_count",
          groups: [
            { value: { untrusted: "5" }, count: 2 },
            { value: { untrusted: text }, count: 1 },
          ],
          total_groups: 2,
        }),
        byQuantity,
      );
      if (mixed.kind !== "chart") throw new Error(mixed.kind);
      expect(mixed.table.columns[0]!.numeric, text).toBe(false);
    }
    // Only nulls is no number column.
    const none = visualPlan(
      output({
        kind: "group_count",
        groups: [{ value: null, count: 2 }],
        total_groups: 1,
      }),
      byQuantity,
    );
    if (none.kind !== "table") throw new Error(none.kind);
    expect(none.table.columns[0]!.numeric).toBe(false);
  });

  it("show rows as a table, named as the query names its columns", () => {
    const plan = visualPlan(ROWS, LARGEST);
    expect(plan).toMatchObject({
      kind: "table",
      title: "Invoices and customers",
      note: "3 of 65 rows · 2 rows left out",
    });
    if (plan.kind !== "table") return;
    expect(plan.table.columns).toEqual([
      { label: "Invoice", numeric: false },
      { label: "Invoice amount due", numeric: true },
      { label: "Customer", numeric: false },
      { label: "Invoice terms", numeric: false },
    ]);
    expect(plan.table.rows[0]).toEqual([
      {
        kind: "entity",
        ref: { type: "Invoice", id: "in_1" },
        name: "in_1",
      },
      { kind: "number", value: 1_200_000 },
      {
        kind: "entity",
        ref: { type: "Customer", id: "cus_GLOBEX01" },
        name: "Globex",
      },
      { kind: "text", text: "Net 30", untrusted: true },
    ]);
  });

  it("draw rows as bars of their first entity, or a line of their dates, when asked", () => {
    const bars = chartOf(visualPlan(ROWS, LARGEST, { kind: "bar" }));
    expect(bars).toEqual({
      kind: "bar",
      label: "Invoice",
      measure: "Invoice amount due",
      horizontal: false,
      // A row without the number has no bar.
      points: [
        {
          label: "in_1",
          value: 1_200_000,
          entity: { type: "Invoice", id: "in_1" },
        },
        {
          label: "in_2",
          value: 900_000,
          entity: { type: "Invoice", id: "in_2" },
        },
      ],
    });
    // No entity: the first text column labels the bars.
    const names: OntologyQuery = {
      ...LARGEST,
      return: {
        rows: {
          columns: [
            { at: 1, prop: "name" },
            { at: 0, prop: "amount_due" },
          ],
        },
      },
    };
    const named = output({
      kind: "rows",
      rows: [
        { cells: ["Globex", 3], edges: [] },
        { cells: ["Initech", 2], edges: [] },
      ],
      total: 2,
    });
    expect(chartOf(visualPlan(named, names, { kind: "bar" })).points).toEqual([
      { label: "Globex", value: 3 },
      { label: "Initech", value: 2 },
    ]);
    // Dates and a number make a line when asked, oldest first.
    const dated = output({
      kind: "rows",
      rows: [
        { cells: ["2026-10-02", 3], edges: [] },
        { cells: ["2026-10-01", 5], edges: [] },
      ],
      total: 2,
    });
    expect(chartOf(visualPlan(dated, names, { kind: "line" })).points).toEqual([
      { label: "2026-10-01", value: 5, at: Date.UTC(2026, 9, 1) },
      { label: "2026-10-02", value: 3, at: Date.UTC(2026, 9, 2) },
    ]);
    // Some of the rows make a line only when ordered by its dates: the
    // first or last of them.
    const latest = output({ ...dated, total: 40 });
    expect(visualPlan(latest, names, { kind: "line" })).toMatchObject({
      kind: "table",
      note: "2 of 40 rows · A line needs every date, and this leaves some out",
    });
    const ordered = (by: { at: number; prop: string }): OntologyQuery => ({
      ...names,
      return: {
        rows: {
          columns: [
            { at: 1, prop: "name" },
            { at: 0, prop: "amount_due" },
          ],
          order_by: { ...by, desc: true },
          limit: 2,
        },
      },
    });
    expect(
      visualPlan(latest, ordered({ at: 1, prop: "name" }), { kind: "line" }),
    ).toMatchObject({ kind: "chart", note: "2 of 40 rows" });
    expect(
      visualPlan(latest, ordered({ at: 0, prop: "amount_due" }), {
        kind: "line",
      }).kind,
    ).toBe("table");
    // Bars of some rows are a ranking: drawn.
    expect(visualPlan(latest, names, { kind: "bar" }).kind).toBe("chart");
    // No number, no dates, or one row: the table.
    const words = output({
      kind: "rows",
      rows: [
        { cells: ["Globex", "a"], edges: [] },
        { cells: ["Initech", "b"], edges: [] },
      ],
      total: 2,
    });
    expect(visualPlan(words, names, { kind: "bar" }).kind).toBe("table");
    expect(visualPlan(named, names, { kind: "line" }).kind).toBe("table");
    expect(
      visualPlan({ ...named, rows: named.rows.slice(0, 1), total: 1 }, names, {
        kind: "bar",
      }).kind,
    ).toBe("table");
    expect(visualPlan(named, names, { kind: "figure" }).kind).toBe("table");
  });

  it("name the columns of rows its query doesn't describe by their place", () => {
    const plan = visualPlan(
      output({
        kind: "rows",
        rows: [
          { cells: [globex, 1], edges: [] },
          { cells: [globex], edges: [] },
        ],
        total: 2,
      }),
      COUNT,
    );
    if (plan.kind !== "table") throw new Error(plan.kind);
    expect(plan.table.columns.map((c) => c.label)).toEqual([
      "Column 1",
      "Column 2",
    ]);
    // Without a column's prop, an entity-shaped cell is the entity; a row
    // short of cells has none in the rest.
    expect(plan.table.rows[1]).toEqual([
      {
        kind: "entity",
        ref: { type: "Customer", id: "cus_GLOBEX01" },
        name: "Globex",
      },
      { kind: "none" },
    ]);
    // Groups the query doesn't describe are values and what they measure.
    const groups = visualPlan(
      output({
        kind: "grouped_aggregate",
        groups: [
          { value: { untrusted: "a" }, aggregate: 2, values: 1 },
          { value: null, aggregate: 1, values: 1 },
        ],
        total_groups: 2,
      }),
      COUNT,
    );
    expect(chartOf(groups)).toMatchObject({
      label: "Value",
      measure: "Aggregate",
      points: [
        { label: "a", value: 2 },
        { label: "None", value: 1 },
      ],
    });
  });
});

describe("column headings", () => {
  const PATH: OntologyQuery = {
    start: { type: "Invoice" },
    steps: [
      { via: "billed_to", dir: "out", to: "Customer" },
      { via: "refers", dir: "out", to: "Customer" },
    ],
    return: { count: {} },
  };
  // Invoices are named by their number; customers declare no names.
  const NAMING: Naming = {
    ...NO_NAMING,
    version: "v1",
    types: new Map([
      [
        "Invoice",
        {
          name: "Invoice",
          props: [{ name: "number", type: "string" }],
          key: ["number"],
          names: ["number"],
        },
      ],
    ]),
  };

  it("head a names prop by its type, and any other prop after it in words", () => {
    const heading = columnHeadings({
      start: { type: "Invoice" },
      steps: [{ via: "billed_to", dir: "out", to: "Customer" }],
      return: { count: {} },
    });
    expect(heading({ at: 1, prop: "name" })).toBe("Customer");
    expect(heading({ at: 0, prop: "status" })).toBe("Invoice status");
    expect(heading({ at: 0, prop: "amount_due" })).toBe("Invoice amount due");
    // The entity itself, and a null prop, are the type.
    expect(heading({ at: 0 })).toBe("Invoice");
    expect(heading({ at: 0, prop: null })).toBe("Invoice");
    // Without a version, only `name` names a type.
    expect(heading({ at: 0, prop: "number" })).toBe("Invoice number");
  });

  it("go by the version's names props", () => {
    const heading = columnHeadings(PATH, NAMING);
    expect(heading({ at: 0, prop: "number" })).toBe("Invoice");
    expect(heading({ at: 0, prop: "name" })).toBe("Invoice");
    expect(heading({ at: 0, prop: "status" })).toBe("Invoice status");
    // A type the version doesn't declare names by `name` alone.
    expect(heading({ at: 1, prop: "number" })).toBe("Customer (1) number");
  });

  it("keep the prop when the entity has a column of its own", () => {
    const heading = columnHeadings(PATH, NAMING);
    expect(heading({ at: 0, prop: "number" }, true)).toBe("Invoice number");
    expect(heading({ at: 0, prop: "status" }, true)).toBe("Invoice status");
    expect(heading({ at: 0 }, true)).toBe("Invoice");
  });

  it("name a type at more than one position by its position", () => {
    const heading = columnHeadings(PATH);
    expect(heading({ at: 1, prop: "name" })).toBe("Customer (1)");
    expect(heading({ at: 2, prop: "tier" })).toBe("Customer (2) tier");
    expect(heading({ at: 2 })).toBe("Customer (2)");
  });

  it("say a computed number in words, and a position the query lacks by its place", () => {
    const heading = columnHeadings(PATH);
    expect(
      heading({ at: 0, expr: { days_between: ["opened_on", "closed_on"] } }),
    ).toBe("Invoice: days from opened on to closed on");
    expect(heading({ at: 0, expr: { ratio: ["won_count", "quoted"] } })).toBe(
      "Invoice: won count ÷ quoted",
    );
    // An expr wins over a prop, and over a names prop.
    expect(
      heading({ at: 0, prop: "name", expr: { diff: ["revenue", "cost"] } }),
    ).toBe("Invoice: revenue − cost");
    expect(heading({ at: 7, prop: "name" })).toBe("position 7 name");
    expect(heading({ at: 7 })).toBe("position 7");
  });

  it("head rows' columns in a plan, data and order untouched", () => {
    const query: OntologyQuery = {
      start: { type: "Invoice" },
      steps: [{ via: "billed_to", dir: "out", to: "Customer" }],
      return: {
        rows: {
          columns: [
            { at: 1, prop: "name" },
            { at: 0, prop: "number" },
            { at: 0, prop: "amount_due" },
          ],
        },
      },
    };
    const rows = output({
      kind: "rows",
      rows: [{ cells: ["Globex", "INV-1", 3], edges: [] }],
      total: 1,
    });
    const plan = visualPlan(rows, query, { kind: "table" }, NAMING);
    if (plan.kind !== "table") throw new Error(plan.kind);
    expect(plan.table.columns.map((c) => c.label)).toEqual([
      "Customer",
      "Invoice",
      "Invoice amount due",
    ]);
    expect(plan.table.rows[0]!.map(cellText)).toEqual(["Globex", "INV-1", "3"]);
    // Beside its entity's column, a names prop keeps its prop.
    const withEntity: OntologyQuery = {
      ...query,
      return: {
        rows: {
          columns: [
            { at: 1 },
            { at: 1, prop: "name" },
            { at: 0, prop: "number" },
          ],
        },
      },
    };
    const both = visualPlan(
      output({
        kind: "rows",
        rows: [
          {
            cells: [
              { type: "Customer", id: "c1", name: "Globex" },
              "Globex",
              "INV-1",
            ],
            edges: [],
          },
        ],
        total: 1,
      }),
      withEntity,
      { kind: "table" },
      NAMING,
    );
    if (both.kind !== "table") throw new Error(both.kind);
    expect(both.table.columns.map((c) => c.label)).toEqual([
      "Customer",
      "Customer name",
      "Invoice",
    ]);
  });
});

describe("chart sizes", () => {
  it("fit sideways bars to how many show, and plot anything else at one height", () => {
    const chart = chartOf(visualPlan(STATUSES, BY_STATUS));
    expect(chartHeight(chart, false, 15)).toBe(248);
    expect(chartHeight(chart, true, 15)).toBe(3 * 30 + 28);
    expect(chartHeight(chart, true, 2)).toBe(2 * 30 + 28);
    expect(chartHeight({ ...chart, kind: "line", points: [] }, true, 15)).toBe(
      248,
    );
  });
});

describe("drawable visuals", () => {
  it("are those whose result has an output", () => {
    const result: Extract<AskResult, { status: "answered" }> = {
      status: "answered",
      answer: {
        blocks: [{ para: "x" }],
        visuals: [
          { evidence_id: "e1" },
          { evidence_id: "e2" },
          { evidence_id: "e3" },
        ],
      },
      citations: [],
      queries: [
        { evidence_id: "e1", query: BY_STATUS, output: STATUSES },
        { evidence_id: "e2", query: COUNT, output: null },
      ],
      usage: USAGE,
    };
    expect(drawable(result)).toEqual([
      { visual: { evidence_id: "e1" }, query: BY_STATUS, output: STATUSES },
    ]);
    expect(drawable({ ...result, answer: { blocks: [] } })).toEqual([]);
  });
});

describe("visual titles", () => {
  // Without the model's title, a visual is titled in words: never a
  // `Type.prop`, a `Type@2` or a `→ via →` path, which Show the query keeps.
  const raw = /[.@→←]|_/;
  const NAMED: Naming = {
    ...NO_NAMING,
    version: "v1",
    types: new Map([
      [
        "Account",
        { name: "Account", props: [], key: ["account_id"], names: ["label"] },
      ],
    ]),
  };

  it("say what a count, group or aggregate measures", () => {
    const titles = [
      [COUNT, "Number of invoices"],
      [BY_STATUS, "Invoices by status"],
      [SUM_BY_CUSTOMER, "Total amount due by customer"],
      [AVERAGE, "Average amount due"],
      [LARGEST, "Invoices and customers"],
    ] as const;
    for (const [q, title] of titles) {
      expect(visualTitle(q)).toBe(title);
      expect(visualTitle(q)).not.toMatch(raw);
    }
    expect(
      visualTitle({
        start: { type: "Invoice" },
        steps: [{ via: "billed_to", dir: "out", to: "Customer" }],
        return: { count: { distinct_at: 1 } },
      }),
    ).toBe("Number of customers");
  });

  it("name a group by another entity's prop after that entity, and by its period", () => {
    expect(
      visualTitle({
        start: { type: "Invoice" },
        steps: [{ via: "billed_to", dir: "out", to: "Customer" }],
        return: {
          aggregate: {
            fn: "max",
            at: 0,
            prop: "amount_due",
            group_by: { at: 1, prop: "country_code" },
          },
        },
      }),
    ).toBe("Highest amount due by customer country code");
    expect(
      visualTitle({
        start: { type: "Invoice" },
        return: {
          aggregate: {
            fn: "sum",
            at: 0,
            prop: "amount_due",
            group_by: { at: 0, prop: "issued_on", bucket: "month" },
          },
        },
      }),
    ).toBe("Total amount due by month of issued on");
    // A names prop on the entity counted is its name.
    expect(
      visualTitle({
        start: { type: "Customer" },
        return: { group_count: { at: 0, prop: "name" } },
      }),
    ).toBe("Customers by name");
  });

  it("go by the version's names props", () => {
    const q: OntologyQuery = {
      start: { type: "Invoice" },
      steps: [{ via: "owned_by", dir: "out", to: "Account" }],
      return: {
        aggregate: {
          fn: "sum",
          at: 0,
          prop: "amount_due",
          group_by: { at: 1, prop: "label" },
        },
      },
    };
    expect(visualTitle(q, NAMED)).toBe("Total amount due by account");
    expect(visualTitle(q)).toBe("Total amount due by account label");
  });

  it("tell a repeated type apart by an ordinal, and write types in words", () => {
    const q: OntologyQuery = {
      start: { type: "SalesOrder" },
      steps: [
        { via: "placed_by", dir: "out", to: "Company" },
        { via: "parent_of", dir: "in", to: "Company" },
      ],
      return: { group_count: { at: 2, prop: "region" } },
    };
    expect(visualTitle(q)).toBe("Companies (second) by region");
    expect(
      visualTitle({
        ...q,
        return: {
          aggregate: {
            fn: "sum",
            at: 0,
            prop: "total",
            group_by: { at: 1, prop: "region" },
          },
        },
      }),
    ).toBe("Total total by first company region");
    expect(visualTitle({ ...q, return: { count: { distinct_at: 0 } } })).toBe(
      "Number of sales orders",
    );
    expect(visualTitle({ start: { type: "SKU" }, return: { count: {} } })).toBe(
      "Number of SKUs",
    );
    expect(visualTitle({ start: { type: "Box" }, return: { count: {} } })).toBe(
      "Number of boxes",
    );
    // Irregular plurals, and an acronym run before a word.
    for (const [type, title] of [
      ["Person", "Number of people"],
      ["SalesPerson", "Number of sales people"],
      ["Salesperson", "Number of salespeople"],
      ["Child", "Number of children"],
      ["Woman", "Number of women"],
      ["Man", "Number of men"],
      ["Human", "Number of humans"],
      ["HTTPRequest", "Number of HTTP requests"],
      ["APIKey", "Number of API keys"],
    ] as const) {
      expect(visualTitle({ start: { type }, return: { count: {} } })).toBe(
        title,
      );
    }
    expect(
      visualTitle({
        start: { type: "Person" },
        return: { group_count: { at: 0, prop: "company" } },
      }),
    ).toBe("People by company");
    expect(
      visualTitle({
        start: { type: "Ticket" },
        return: {
          aggregate: { fn: "avg", at: 0, expr: { diff: ["revenue", "cost"] } },
        },
      }),
    ).toBe("Average revenue − cost");
  });

  it("are the model's title when it gave one", () => {
    const count = output({ kind: "count", count: 3 });
    expect(visualPlan(count, COUNT, { title: "Open invoices" }).title).toBe(
      "Open invoices",
    );
    expect(visualPlan(count, COUNT, { title: "" }).title).toBe(
      "Number of invoices",
    );
  });
});
