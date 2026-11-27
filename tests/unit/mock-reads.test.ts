import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { contractErrors } from "../../mock/agent-contract";
import { exprValue } from "../../mock/graph/rules";
import {
  bucketLabel,
  bucketsOf,
  fold,
  timeLiteral,
  type Bucket,
} from "../../mock/graph/fold";
import { sourceId } from "../../mock/routes/ontology-agent";
import { resetState } from "../../mock/state";
import {
  O,
  call,
  customersTable,
  generalSet,
  grantEve,
  loaded,
  reads,
  stripeConnector,
} from "./support/mock-call";

// The mock's answers to contract 4.36.0's reads, held to the vendored
// schemas: a typed query's folds, buckets and tests of a step, and the
// impact, admit, sections and measures reads (mock/graph/fold.ts, reads.ts).

beforeEach(() => {
  vi.useFakeTimers({ toFake: ["Date"] });
  vi.setSystemTime(new Date("2026-11-04T12:00:00Z"));
  resetState();
});
afterEach(() => vi.useRealTimers());

const query = (start: object, ret: object, more: object = {}) => ({
  query: { start, return: ret, ...more },
});
const agg = (a: object, start: object = { type: "Invoice" }, more = {}) =>
  query(start, { aggregate: { at: 0, ...a } }, more);
/** The result of the one read, held to read_result.json. */
async function one(load: string, item: unknown, who = "usr_ada") {
  const [r] = await reads(load, [item], who);
  expect(contractErrors("read_result#/$defs/ReadOutcome", r)).toEqual([]);
  return r;
}
const result = async (load: string, item: unknown) => {
  const { ok } = await one(load, item);
  // A query's answer is under `result`; the other reads' are the answer.
  return ok.result ?? ok;
};
const refused = async (load: string, item: unknown) =>
  (await one(load, item)).error;

describe("aggregates and folds", () => {
  it("answers one function of a number as an aggregate, several as a fold", async () => {
    const load = await loaded();
    const sum = await result(load, agg({ prop: "amount_due", fn: "sum" }));
    expect(sum).toMatchObject({ kind: "aggregate", values: 65 });
    const fns = await result(
      load,
      agg({ prop: "amount_due", fns: ["count", "sum", "var_samp"] }),
    );
    expect(fns).toMatchObject({ kind: "fold", groups: [], total_groups: 0 });
    expect(fns.total.results.count).toBe(65);
    expect(fns.total.results.sum).toBe(sum.value);
    expect(fns.total.results.var_samp).toBeGreaterThan(0);
  });

  it("folds a date's days, and counts what has no value to the day", async () => {
    const load = await loaded(true);
    const q = (a: object) =>
      agg({ prop: "signed_on", ...a }, { type: "Contract" });
    expect(
      (await result(load, q({ fns: ["count", "min", "max"] }))).total,
    ).toEqual({
      results: { count: 1, min: "2026-10-01", max: "2026-10-01" },
      values: 1,
    });
    // One function of a date still answers by name.
    expect((await result(load, q({ fn: "min" }))).total.results).toEqual({
      min: "2026-10-01",
    });
    // A datetime isn't a day: only count applies.
    expect(
      (await refused(load, agg({ prop: "created_at", fns: ["count", "min"] })))
        .pointer,
    ).toBe("/return/aggregate/fns/1");
    expect((await refused(load, q({ fn: "sum" }))).message).toContain(
      "only `count`, `min` and `max` apply",
    );
  });

  it("groups by a prop, by the entity, and ranks by the first function", async () => {
    const load = await loaded();
    const byStatus = await result(
      load,
      agg({
        prop: "amount_due",
        fns: ["count", "avg"],
        group_by: { at: 0, prop: "status" },
      }),
    );
    expect(byStatus.groups[0].key).toEqual({ untrusted: "paid" });
    expect(byStatus.groups.map((g: any) => g.results.count)).toEqual(
      [...byStatus.groups.map((g: any) => g.results.count)].sort(
        (a, b) => b - a,
      ),
    );
    const entity = await result(load, {
      query: {
        start: { type: "Customer" },
        steps: [{ via: "billed_to", dir: "in", to: "Invoice" }],
        return: {
          aggregate: {
            at: 1,
            prop: "amount_due",
            fns: ["count", "sum"],
            group_by: { at: 0 },
            limit: 3,
          },
        },
      },
    });
    expect(entity.kind).toBe("fold");
    expect(entity.groups).toHaveLength(3);
    expect(entity.groups[0].key).toMatchObject({ type: "Customer" });
    expect(entity.total_groups).toBeGreaterThan(3);
  });

  it("answers one function by groups as a grouped aggregate", async () => {
    const load = await loaded();
    const r = await result(
      load,
      agg({
        prop: "amount_due",
        fn: "max",
        group_by: { at: 0, prop: "status" },
      }),
    );
    expect(r.kind).toBe("grouped_aggregate");
    expect(r.groups[0]).toMatchObject({ aggregate: expect.any(Number) });
  });

  it("refuses the aggregates the engine refuses", async () => {
    const load = await loaded();
    const pointer = async (a: object) => (await refused(load, agg(a))).pointer;
    expect(await pointer({ prop: "amount_due" })).toBe("/return/aggregate/fn");
    expect(await pointer({ prop: "amount_due", fn: "sum", fns: ["avg"] })).toBe(
      "/return/aggregate/fns",
    );
    expect(await pointer({ prop: "amount_due", fns: ["sum", "sum"] })).toBe(
      "/return/aggregate/fns",
    );
    expect(await pointer({ prop: "status", fns: ["count", "avg"] })).toBe(
      "/return/aggregate/fns/1",
    );
    expect(await pointer({ prop: "nope", fn: "sum" })).toBe(
      "/return/aggregate/prop",
    );
    expect(await pointer({ prop: "amount_due", fn: "sum", at: 3 })).toBe(
      "/return/aggregate/at",
    );
    expect(
      await pointer({
        prop: "amount_due",
        fn: "sum",
        group_by: { at: 0, prop: "nope" },
      }),
    ).toBe("/return/aggregate/group_by/prop");
    expect(
      await pointer({
        prop: "amount_due",
        fn: "sum",
        group_by: {
          at: 0,
          bucket: { grain: "month", from: "2026-01-01", to: "2026-03-01" },
        },
      }),
    ).toBe("/return/aggregate/group_by/bucket");
  });

  it("computes days between props and times, skipping what has none", async () => {
    const load = await loaded();
    const r = await result(
      load,
      agg({
        expr: { days_between: ["created_at", "today"] },
        fns: ["avg", "count"],
      }),
    );
    expect(r.total.results.count).toBe(65);
    expect(r.total.results.avg).toBeGreaterThan(100);
    expect(r.total.skipped).toBeUndefined();
    const days = (a: unknown, b: unknown) =>
      exprValue({ a, b }, { days_between: ["a", "b"] });
    expect(days("2026-03-01", "2026-03-04")).toBe(3);
    // A month-precision date, an absent one, and a ratio by zero give none.
    expect(days("2026-03", "2026-03-04")).toBeNull();
    expect(days(undefined, "2026-03-04")).toBeNull();
    expect(exprValue({ a: 1, b: 0 }, { ratio: ["a", "b"] })).toBeNull();
    expect(
      exprValue({ a: "2026-03-01" }, { days_between: ["a", "2026-03-11"] }),
    ).toBe(10);
    expect(timeLiteral("today")).toBe(Date.UTC(2026, 10, 4));
    expect(timeLiteral("today-30d")).toBe(Date.UTC(2026, 9, 5));
    expect(timeLiteral("created_at")).toBeUndefined();
  });
});

describe("buckets", () => {
  const months: Bucket = {
    grain: "month",
    from: "2026-01-01",
    to: "2026-04-01",
  };

  it("labels months, quarters and years, `before` and none", () => {
    expect(bucketLabel(months, "2026-02-14")).toBe("2026-02");
    expect(bucketLabel(months, "2025-12-31")).toBe("before");
    expect(bucketLabel(months, "2026-04-01")).toBeNull();
    expect(bucketLabel(months, "2026-02")).toBeNull();
    expect(bucketLabel(months, undefined)).toBeNull();
    expect(
      bucketLabel(
        { grain: "quarter", from: "2026-01-01", to: "2027-01-01" },
        "2026-08-02",
      ),
    ).toBe("2026-Q3");
    expect(
      bucketLabel(
        { grain: "year", from: "2020-01-01", to: "2027-01-01" },
        "2026-08-02",
      ),
    ).toBe("2026");
  });

  it("refuses a range the engine refuses", () => {
    expect(bucketsOf(months)).toBe(3);
    expect(
      bucketsOf({ grain: "month", from: "2026-01-15", to: "2026-04-01" }),
    ).toContain("not the first day of a month");
    expect(
      bucketsOf({ grain: "quarter", from: "2026-02-01", to: "2026-07-01" }),
    ).toContain("January, April, July or October");
    expect(
      bucketsOf({ grain: "month", from: "2026-04-01", to: "2026-01-01" }),
    ).toBe("`to` must be after `from`");
    expect(
      bucketsOf({ grain: "month", from: "2021-01-01", to: "2026-02-01" }),
    ).toContain("61 buckets");
    expect(
      bucketsOf({ grain: "month", from: "2021-01-01", to: "2026-01-01" }),
    ).toBe(60);
  });

  it("counts by bucket, bounded by `to`, and checks the limit and the prop", async () => {
    const load = await loaded();
    const group = (over: object = {}) =>
      query(
        { type: "Invoice" },
        {
          group_count: {
            at: 0,
            prop: "created_at",
            limit: 6,
            bucket: { grain: "month", from: "2025-12-01", to: "2026-03-01" },
            ...over,
          },
        },
      );
    const r = await result(load, group());
    expect(r.kind).toBe("group_count");
    expect(
      r.groups.every((g: any) => /^(before|2026-0[12])$/.test(g.value)),
    ).toBe(true);
    // Everything of January and February; March on is out of range, not skipped.
    const all = await result(load, query({ type: "Invoice" }, { count: {} }));
    expect(
      r.groups.reduce((n: number, g: any) => n + g.count, 0),
    ).toBeLessThanOrEqual(all.count);
    expect((await refused(load, group({ limit: 3 }))).pointer).toBe(
      "/return/group_count/limit",
    );
    expect((await refused(load, group({ prop: "status" }))).pointer).toBe(
      "/return/group_count/prop",
    );
    expect(
      (
        await refused(
          load,
          group({
            bucket: { grain: "month", from: "2026-01-02", to: "2026-03-01" },
          }),
        )
      ).pointer,
    ).toBe("/return/group_count/bucket");
  });

  it("folds by bucket", () => {
    const labels = new Map([
      [1, "2026-01"],
      [2, "2026-01"],
      [3, "2026-02"],
    ]);
    const f = fold(
      [1, 2, 3, 4].map((n) => ({ nodes: [n] })),
      0,
      ["count"],
      () => ({ present: true }),
      "count",
      {
        at: 0,
        limit: 5,
        key: (id) =>
          labels.has(id) ? { k: "bucket", label: labels.get(id)! } : undefined,
      },
    );
    expect(f.groups.map((g) => [g.key, g.row.values])).toEqual([
      [{ k: "bucket", label: "2026-01" }, 2],
      [{ k: "bucket", label: "2026-02" }, 1],
    ]);
    // The entity in no bucket is skipped, never grouped.
    expect(f.unkeyed).toBe(1);
  });
});

describe("tests of a step and of a source", () => {
  it("counts the entities that have or lack a step", async () => {
    const load = await loaded(true);
    const count = async (f: object, type = "Customer") =>
      (
        await result(
          load,
          query({ type }, { count: {} }, { filters: [{ at: 0, ...f }] }),
        )
      ).count;
    const customers = (
      await result(load, query({ type: "Customer" }, { count: {} }))
    ).count;
    const invoiced = await count({
      has: { via: "billed_to", dir: "in", to: "Invoice" },
    });
    const lacking = await count({
      lacks: { via: "billed_to", dir: "in", to: "Invoice" },
    });
    expect(invoiced + lacking).toBe(customers);
    expect(await count({ has: { via: "billed_to", dir: "in" } })).toBe(
      invoiced,
    );
    expect(await count({ has: { via: "signed_with", dir: "in" } })).toBe(2);
    // A rule-defined predicate of two places is taken too.
    expect(
      await count({ has: { via: "co_signed", dir: "out" } }),
    ).toBeGreaterThan(0);
  });

  it("tells a source's rows from what it doesn't state", async () => {
    const load = await loaded(true);
    const count = async (f: object) =>
      (
        await result(
          load,
          query(
            { type: "Customer" },
            { count: {} },
            { filters: [{ at: 0, ...f }] },
          ),
        )
      ).count;
    const all = (await result(load, query({ type: "Customer" }, { count: {} })))
      .count;
    const source = sourceId("conn_acme_stripe", "customers");
    const stated = await count({ stated_by: source });
    expect(stated + (await count({ not_stated_by: source }))).toBe(all);
    expect(await count({ stated_by: "no such source" })).toBe(0);
    expect(await count({ not_stated_by: "no such source" })).toBe(all);
  });

  it("refuses a step the entity can't take, and a source id that isn't one", async () => {
    const load = await loaded();
    const at = async (f: object, type = "Customer") =>
      (
        await refused(
          load,
          query({ type }, { count: {} }, { filters: [{ at: 0, ...f }] }),
        )
      ).pointer;
    expect(await at({ has: { via: "nope", dir: "out" } })).toBe(
      "/filters/0/has/via",
    );
    expect(await at({ has: { via: "billed_to", dir: "out" } })).toBe(
      "/filters/0/has/via",
    );
    expect(
      await at({ lacks: { via: "billed_to", dir: "in", to: "Contract" } }),
    ).toBe("/filters/0/lacks/to");
    expect(
      await at({ has: { via: "billed_to", dir: "in", to: "Nowhere" } }),
    ).toBe("/filters/0/has/to");
    expect(await at({ stated_by: "" })).toBe("/filters/0/stated_by");
    expect(await at({ not_stated_by: "a\u0007b" })).toBe(
      "/filters/0/not_stated_by",
    );
    expect(
      (
        await refused(
          load,
          query(
            { type: "Customer" },
            { count: {} },
            { filters: [{ at: 4, stated_by: "x" }] },
          ),
        )
      ).pointer,
    ).toBe("/filters/0/at");
  });
});

describe("impact", () => {
  const remove = {
    link: "billed_to",
    subject: { type: "Invoice", id: "in_1039" },
    object: { type: "Customer", id: "cus_ZEPHYR70" },
  };
  const impact = (change: object, watch: unknown = "constraints") => ({
    impact: { change, watch },
  });

  it("resolves a violation the removed fact made, on a copy of the load", async () => {
    const load = await loaded();
    const before = await result(load, {
      violations: { constraint: "invoice_under_contract", limit: 1000 },
    });
    const r = (await one(load, impact({ remove: [remove] }))).ok;
    expect(r.kind).toBe("impact");
    expect(r.resolved).toEqual([
      {
        constraint: "invoice_under_contract",
        severity: "warn",
        entities: [{ type: "Invoice", id: "in_1039" }],
      },
    ]);
    expect(r.opened).toEqual([]);
    // The load itself still holds the fact and its violation.
    const after = await result(load, {
      violations: { constraint: "invoice_under_contract", limit: 1000 },
    });
    expect(after.records).toEqual(before.records);
  });

  it("says which facts of a watched predicate are lost", async () => {
    const load = await loaded();
    const r = (
      await one(
        load,
        impact(
          { remove: [remove] },
          { preds: ["derived:invoiced", "link:billed_to"] },
        ),
      )
    ).ok;
    expect(r.lost.map((f: any) => f.pred).sort()).toEqual([
      "derived:invoiced",
      "link:billed_to",
    ]);
    expect(r.gained).toEqual([]);
    expect(r.opened).toEqual([]);
    // Unsetting a value changes nothing the rules read.
    const unset = (
      await one(
        load,
        impact({ unset: [{ entity: remove.object, prop: "currency" }] }),
      )
    ).ok;
    expect(unset).toMatchObject({
      opened: [],
      resolved: [],
      gained: [],
      lost: [],
    });
  });

  it("refuses what it can't take away", async () => {
    const load = await loaded();
    const code = async (item: unknown) => (await refused(load, item)).code;
    expect(await code(impact({}))).toBe("invalid");
    expect(await code(impact({ remove: [{ ...remove, link: "nope" }] }))).toBe(
      "invalid",
    );
    expect(
      await code(
        impact({
          remove: [
            { ...remove, object: { type: "Customer", id: "cus_GLOBEX01" } },
          ],
        }),
      ),
    ).toBe("invalid");
    expect(
      await code(
        impact({
          remove: [{ ...remove, subject: { type: "Invoice", id: "nope" } }],
        }),
      ),
    ).toBe("unknown_entity");
    expect(
      await code(impact({ unset: [{ entity: remove.object, prop: "nope" }] })),
    ).toBe("invalid");
    expect(
      await code(impact({ remove: [remove] }, { preds: ["derived:nope"] })),
    ).toBe("invalid");
    expect(await code(impact({ remove: Array(21).fill(remove) }))).toBe(
      "invalid",
    );
  });

  it("is refused a reader of part of the load, who is told so by admit", async () => {
    const load = await loaded(true);
    await grantEve([customersTable, generalSet]);
    const item = impact({
      unset: [
        { entity: { type: "Customer", id: "cus_GLOBEX01" }, prop: "currency" },
      ],
    });
    const [verdict] = (await one(load, { admit: { items: [item] } }, "usr_eve"))
      .ok.verdicts;
    expect(verdict.verdict).not.toBe("whole");
    const r = await one(load, item, "usr_eve");
    expect(r.error.code).toBe(
      verdict.verdict === "refused" ? "unknown_entity" : "not_visible",
    );
  });
});

describe("admit", () => {
  const verdicts = async (items: unknown[], who = "usr_ada", load?: string) =>
    (await one(load ?? (await loaded(true)), { admit: { items } }, who)).ok
      .verdicts as { verdict: string; why?: any }[];

  it("is whole for a reader of everything, refused for a name the version lacks", async () => {
    const v = await verdicts([
      query({ type: "Customer" }, { count: {} }),
      query({ type: "Nope" }, { count: {} }),
      { entity: { type: "Customer", name: "x" } },
      { pattern: { pred: "link:billed_to", args: [null, null] } },
      { pattern: { pred: "link:nope", args: [null, null] } },
      { view: {} },
      { evidence: { entity: { type: "Customer", name: "x" }, prop: "nope" } },
    ]);
    expect(v.map((x) => x.verdict)).toEqual([
      "whole",
      "refused",
      "whole",
      "whole",
      "refused",
      "whole",
      "refused",
    ]);
    expect(v[1]!.why).toEqual({ reason: "unseen", name: "Nope" });
    expect(v[6]!.why).toEqual({ reason: "unseen", name: "Customer.nope" });
  });

  it("judges each read by what a partial reader holds of it", async () => {
    const load = await loaded(true);
    await grantEve([customersTable]);
    const v = await verdicts(
      [
        query({ type: "Customer" }, { count: {} }),
        query({ type: "Invoice" }, { count: {} }),
        { entity: { type: "Customer", name: "x" } },
        { view: {} },
        { pattern: { pred: "link:billed_to", args: [null, null] } },
        { sections: { text: "a", scope: { set: "set_acme_general" } } },
      ],
      "usr_eve",
      load,
    );
    // The customers table is the whole of what writes a customer.
    expect(v[0]!.verdict).toBe("whole");
    expect(v[1]).toEqual({
      verdict: "refused",
      why: { reason: "unseen", name: "Invoice" },
    });
    expect(v[2]!.verdict).toBe("narrowed");
    expect(v[3]).toEqual({
      verdict: "narrowed",
      why: { cause: "partial", item: "version" },
    });
    expect(v[4]!.verdict).toBe("refused");
    // She holds no documents: nothing to search.
    expect(v[5]!.verdict).toBe("refused");
  });

  it("refuses a query that asks more than a partial reader may, as the read does", async () => {
    const load = await loaded(true);
    await grantEve([customersTable]);
    const q = query(
      {
        type: "Customer",
        where: [{ prop: "currency", op: "=", value: "usd" }],
      },
      { count: {} },
    );
    const [v] = await verdicts([q], "usr_eve", load);
    expect(v!.verdict).toBe("refused");
    expect(v!.why.reason).toBe("partly");
    const r = await refused(load, q);
    expect(r).toBeUndefined();
    const read = await one(load, q, "usr_eve");
    expect(read.error).toMatchObject({
      code: "not_visible",
      pointer: v!.why.pointer,
    });
  });

  it("judges an impact read by the facts it removes and the predicates it watches", async () => {
    const load = await loaded(true);
    await grantEve([customersTable]);
    const impact = (watch: unknown) => ({
      impact: {
        change: {
          remove: [
            {
              link: "billed_to",
              subject: { type: "Invoice", id: "in_1039" },
              object: { type: "Customer", id: "cus_ZEPHYR70" },
            },
          ],
        },
        watch,
      },
    });
    const items = [
      impact("constraints"),
      impact({ preds: ["link:billed_to"] }),
      impact({
        preds: ["derived:invoiced", "violation:invoice_under_contract"],
      }),
      impact({ preds: ["derived:nope"] }),
    ];
    const whole = await verdicts(items, "usr_ada", load);
    expect(whole.map((v) => v.verdict)).toEqual([
      "whole",
      "whole",
      "whole",
      "refused",
    ]);
    expect(whole[3]!.why).toEqual({ reason: "unseen", name: "derived:nope" });
    // Her sources hold the customers alone: every premise and watched fact needs the invoices.
    const eves = await verdicts(items, "usr_eve", load);
    expect(eves.map((v) => v.verdict)).toEqual([
      "refused",
      "refused",
      "refused",
      "refused",
    ]);
  });

  it("holds an admit to its own bounds", async () => {
    const load = await loaded();
    expect((await refused(load, { admit: { items: [] } })).code).toBe(
      "invalid",
    );
    expect(
      (
        await refused(load, {
          admit: { items: [{ admit: { items: [{ view: {} }] } }] },
        })
      ).code,
    ).toBe("invalid");
  });

  it("tells a reader holding the sources of a link from one holding only an end", async () => {
    const load = await loaded(true);
    await grantEve([stripeConnector]);
    const [pattern, entity] = await verdicts(
      [
        { pattern: { pred: "link:billed_to", args: [null, null] } },
        { entity: { type: "Customer", name: "x" } },
      ],
      "usr_eve",
      load,
    );
    expect(pattern!.verdict).not.toBe("refused");
    expect(entity!.verdict).toBe("narrowed");
  });
});

describe("sections", () => {
  it("finds the words in order, and reads a hit again by its span", async () => {
    const load = await loaded(true);
    const search = (text: string, more: object = {}) => ({
      sections: { text, scope: { set: "set_acme_general" }, ...more },
    });
    const r = await result(load, search("globex"));
    expect(r.kind).toBe("sections");
    expect(r.hits.length).toBeGreaterThan(1);
    expect(r.hits[0]).toMatchObject({ section: 0, has: [0], count: 1 });
    expect(r.read.documents).toBe(1);
    const spans = await result(load, {
      sections: {
        spans: r.hits.map((h: any) => ({
          document: h.document,
          section: h.section,
          start: h.start,
          end: h.end,
        })),
      },
    });
    expect(spans.kind).toBe("spans");
    expect(spans.spans.map((s: any) => s.text)).toEqual(
      r.hits.map((h: any) => h.text),
    );
    // The `or` texts are found in the same read, each hit says which it has.
    const both = await result(
      load,
      search("referral fee", { or: ["initech"], limit: 2 }),
    );
    expect(both.hits.map((h: any) => h.has)).toContainEqual([1]);
    expect(both.stopped).toMatchObject({ why: "matches" });
    const next = await result(
      load,
      search("referral fee", {
        or: ["initech"],
        limit: 2,
        from: both.stopped.next,
      }),
    );
    expect(next.hits[0].section).toBe(both.stopped.next.section);
  });

  it("scopes a search to documents or the entities they name", async () => {
    const load = await loaded(true);
    const doc = (
      await result(load, {
        sections: { text: "globex", scope: { set: "set_acme_general" } },
      })
    ).hits[0].document;
    expect(
      (
        await result(load, {
          sections: { text: "globex", scope: { documents: [doc] } },
        })
      ).hits,
    ).not.toHaveLength(0);
    expect(
      (
        await result(load, {
          sections: { text: "globex", scope: { documents: ["doc_nope"] } },
        })
      ).hits,
    ).toEqual([]);
    const named = await result(load, {
      sections: {
        text: "globex",
        scope: { entities: [{ type: "Customer", id: "cus_GLOBEX01" }] },
      },
    });
    expect(named.hits).not.toHaveLength(0);
  });

  it("refuses what the engine refuses, and a span past its section reads none", async () => {
    const load = await loaded(true);
    const code = async (s: object) =>
      (await refused(load, { sections: s })).code;
    expect(await code({ text: "  ", scope: { set: "set_acme_general" } })).toBe(
      "invalid",
    );
    expect(
      await code({ text: "a", scope: { set: "set_acme_general" }, limit: 11 }),
    ).toBe("invalid");
    expect(
      await code({
        text: "a",
        scope: { set: "set_acme_general" },
        or: Array(10).fill("b"),
      }),
    ).toBe("invalid");
    expect(
      await code({
        text: "a",
        scope: { entities: [{ type: "Customer", id: "nope" }] },
      }),
    ).toBe("unknown_entity");
    expect(
      await code({ spans: [{ document: "d", section: 0, start: 5, end: 1 }] }),
    ).toBe("invalid");
    const doc = (
      await result(load, {
        sections: { text: "globex", scope: { set: "set_acme_general" } },
      })
    ).hits[0].document;
    expect(
      (
        await result(load, {
          sections: {
            spans: [{ document: doc, section: 0, start: 0, end: 99999 }],
          },
        })
      ).spans[0].text,
    ).toBeNull();
  });

  it("searches only the documents a partial reader holds", async () => {
    const load = await loaded(true);
    await grantEve([customersTable]);
    const r = await one(
      load,
      { sections: { text: "globex", scope: { set: "set_acme_general" } } },
      "usr_eve",
    );
    expect(r.error.code).toBe("not_visible");
    await grantEve([customersTable, generalSet]);
    const held = await one(
      load,
      { sections: { text: "globex", scope: { set: "set_acme_general" } } },
      "usr_eve",
    );
    expect(held.ok.hits.length).toBeGreaterThan(0);
  });
});

describe("the read's envelope", () => {
  it("counts the Helix requests of each read, none for a view or a plan", async () => {
    const load = await loaded();
    const r = await call("POST", `${O}/loads/${load}:read`, {
      readsJson: JSON.stringify([
        query({ type: "Customer" }, { count: {} }),
        { view: {} },
        { admit: { items: [{ view: {} }] } },
        { measures: {} },
      ]),
    });
    const body = JSON.parse(r.body.resultJson);
    expect(contractErrors("read_result", body)).toEqual([]);
    expect(body.stats.requests).toEqual([1, 0, 0, 0]);
    expect(body.stats.helix_requests).toBe(1);
  });

  it("refuses the new reads as of a day, as every read but a view or evidence", async () => {
    const load = await loaded();
    const r = await call("POST", `${O}/loads/${load}:read`, {
      readsJson: JSON.stringify([
        { admit: { items: [{ view: {} }] } },
        { sections: { text: "a", scope: { set: "set_acme_general" } } },
        { view: {} },
      ]),
      validAt: "2026-11-01",
    });
    const results = JSON.parse(r.body.resultJson).results;
    expect(results.map((x: any) => x.error?.code ?? "ok")).toEqual([
      "current_only",
      "current_only",
      "ok",
    ]);
  });
});
