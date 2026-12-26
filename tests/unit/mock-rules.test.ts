import { describe, expect, it } from "vitest";
import { FOUNDRY_NODES } from "@/shared/foundry-labels";
import {
  type EntityLookup,
  parseEntityResult,
  parseExplainResult,
  parseViolationsResult,
} from "@/shared/foundry-read";
import { contractErrors } from "../../mock/agent-contract";
import {
  answer,
  compile,
  dateSpan,
  evaluate,
  ianaZone,
  readsOf,
  sweepViolations,
} from "../../mock/graph/rules";
import { HelixDateTime, MockGraph } from "../../mock/graph/store";

// The mock's rules on the read path: a version's rules, link declarations
// and constraints evaluated over one load, answered with the engine's
// shapes (each answer checked against read_result.json), and its violation
// records swept.

const ONTOLOGY = `version = "draft"
[types.Place]
description = "A place, known by its name."
[types.Org]
description = "An organisation, keyed by its code."
props = { code = "string" }
key = ["code"]
[links.in]
from = "Place"
to = "Place"
description = "Inside."
transitive = true
[links.contains]
from = "Place"
to = "Place"
description = "Holds."
inverse_of = "in"
[links.based_in]
from = "Org"
to = "Place"
description = "Based."
implies = "located"
[relations.located]
description = "Somewhere."
[relations.peer]
description = "Same place."
symmetric = true
[rules.peers]
description = "Orgs based in one place are peers."
datalog = "peer(a, b) :- based_in(a, p), based_in(b, p)."
[rules.big]
description = "An org based somewhere."
datalog = "big(o) :- Org(o), based_in(o, _)."
[constraints.org_somewhere]
description = "Every org is based somewhere."
severity = "block"
datalog = "violation(o) :- Org(o), not big(o)."
`;

function load() {
  const g = new MockGraph().view("load_1");
  const place = (n: string) => g.addNode("Place", { norm_name: n, name: n });
  const org = (k: string) => g.addNode("Org", { entity_key: k, code: k });
  const [soho, london, england] = ["soho", "london", "england"].map(place);
  const [acme, bolt, cog] = ["acme", "bolt", "cog"].map(org);
  g.addEdge("in", soho!, london!, { fact_key: "f1" });
  g.addEdge("in", london!, england!, { fact_key: "f2" });
  g.addEdge("based_in", acme!, soho!, { fact_key: "f3" });
  g.addEdge("based_in", bolt!, soho!, { fact_key: "f4" });
  // Another load's fact is never read.
  g.graph.addEdge("based_in", cog!, soho!, { foundry_load: "load_2" });
  return { g, model: evaluate(g, compile(ONTOLOGY)) };
}

const ref = (type: string, id: string) => ({ type, id });
const soho = ref("Place", "soho"),
  london = ref("Place", "london"),
  england = ref("Place", "england"),
  acme = ref("Org", "acme"),
  bolt = ref("Org", "bolt"),
  cog = ref("Org", "cog");

type Model = ReturnType<typeof load>["model"];
/** One read's answer, held to the engine's schema. */
const read = (m: Model, r: Parameters<typeof answer>[1], opts = {}) => {
  const a = answer(m, r, opts);
  expect(contractErrors("read_result#/$defs/ReadOutcome", a)).toEqual([]);
  return a;
};
const entity = (m: Model, r: typeof acme, errors = {}) => {
  const a = read(m, { entity: r }, { errors });
  if (!("ok" in a)) throw new Error(JSON.stringify(a));
  return parseEntityResult(a.ok)!;
};

describe("mock rules", () => {
  it("takes a time zone only as chrono-tz names it", () => {
    for (const zone of ["Europe/Berlin", "UTC", "US/Eastern", "Etc/GMT+2"])
      expect(ianaZone(zone), zone).toBe(true);
    for (const zone of [
      "europe/berlin",
      "utc",
      "us/eastern",
      "+02:00",
      "-05:00",
      "Mars/Olympus",
      "",
    ])
      expect(ianaZone(zone), zone).toBe(false);
  });

  it("derives through declarations and rules, never a self-loop", () => {
    const { model } = load();
    const soho_ = entity(model, soho);
    expect(
      soho_.derived.map((f) => [
        f.pred.name,
        f.args.map((a) => a.id),
        f.holder,
        f.rules,
      ]),
    ).toEqual(
      expect.arrayContaining([
        // A declared inverse derives each side from the other, so the stated
        // in(soho, london) is derived too. A link's facts are its own.
        ["in", ["soho", "london"], "in", ["decl:contains.inverse_of.in"]],
        [
          "in",
          ["soho", "england"],
          "in",
          ["decl:contains.inverse_of.in", "decl:in.transitive"],
        ],
        [
          "contains",
          ["london", "soho"],
          "contains",
          ["decl:in.inverse_of.contains"],
        ],
        // Only rules give a relation's facts here.
        ["located", ["acme", "soho"], null, ["decl:based_in.implies.located"]],
      ]),
    );
    const acme_ = entity(model, acme);
    expect(acme_.entity).toEqual(acme);
    expect(acme_.flags).toEqual([{ name: "big", rules: ["rule:big"] }]);
    expect(
      acme_.derived
        .filter((f) => f.pred.name === "peer")
        .map((f) => [f.args.map((a) => a.id), f.holder, f.rules]),
    ).toEqual([
      [["acme", "bolt"], null, ["decl:peer.symmetric", "rule:peers"]],
      [["bolt", "acme"], null, ["decl:peer.symmetric", "rule:peers"]],
    ]);
    // peer(acme, acme) is a self-loop: shown live, never derived or stored.
    expect(acme_.violations).toEqual([
      {
        constraint: "peer.self_loop",
        severity: "warn",
        entities: [acme],
        stored: false,
      },
    ]);
    expect(model.selfLoops).toHaveLength(2);
    // A fact stated and derived is "both"; one only stated is "stated".
    const a = read(model, {
      pattern: { pred: "link:in", args: [soho, null] },
    });
    expect("ok" in a && a.ok).toEqual({
      kind: "pattern",
      rows: [
        {
          args: [soho, england],
          holder: "link:in",
          basis: "derived",
          rules: ["decl:contains.inverse_of.in", "decl:in.transitive"],
        },
        {
          args: [soho, london],
          holder: "link:in",
          basis: "both",
          rules: ["decl:contains.inverse_of.in"],
        },
      ],
    });
    const based = read(model, {
      pattern: { pred: "link:based_in", args: [null, soho] },
    });
    expect("ok" in based && based.ok).toEqual({
      kind: "pattern",
      rows: [
        {
          args: [acme, soho],
          holder: "link:based_in",
          basis: "stated",
          rules: [],
        },
        {
          args: [bolt, soho],
          holder: "link:based_in",
          basis: "stated",
          rules: [],
        },
      ],
    });
    // A pattern needs a bound argument.
    expect(
      read(model, { pattern: { pred: "link:in", args: [null, null] } }),
    ).toMatchObject({ error: { code: "invalid" } });
  });

  it("finds violations through negation and stores them in a sweep", () => {
    const { g, model } = load();
    expect(entity(model, cog).violations).toEqual([
      {
        constraint: "org_somewhere",
        severity: "block",
        entities: [cog],
        stored: false,
      },
    ]);
    sweepViolations(model, "draft");
    sweepViolations(model, "draft");
    const records = [...g.nodes()].filter(
      (n) => n.label === FOUNDRY_NODES.Violation,
    );
    expect(records).toHaveLength(1);
    expect(records[0]!.props).toMatchObject({
      constraint: "org_somewhere",
      severity: "block",
      entities: ["Org\u001f\u0002cog"],
      opened_by: "sweep",
      foundry_load: "load_1",
    });
    expect(entity(model, cog).violations[0]!.stored).toBe(true);
    const page = (limit: number, after: string | null = null) => {
      const a = read(model, {
        violations: { constraint: "org_somewhere", entity: cog, after, limit },
      });
      return "ok" in a ? parseViolationsResult(a.ok) : undefined;
    };
    const key = String(records[0]!.props.violation_key);
    // A full page says where the next starts; the one after it is empty.
    expect(page(1)).toEqual({
      records: [
        {
          key,
          constraint: "org_somewhere",
          version: "draft",
          severity: "block",
          entities: [cog],
          openedBy: "sweep",
        },
      ],
      next: key,
      unfilled: [],
    });
    expect(page(10)?.next).toBeNull();
    expect(page(10, key)).toEqual({ records: [], next: null, unfilled: [] });
    // The engine's defaults: every constraint, 100 a page.
    expect(read(model, { violations: {} })).toMatchObject({
      ok: { records: [{ violation_key: key }], next: null },
    });
    // A page of 0, or of a constraint the program hasn't, is refused.
    expect(read(model, { violations: { limit: 0 } })).toMatchObject({
      error: { code: "invalid" },
    });
    expect(read(model, { violations: { constraint: "nope" } })).toMatchObject({
      error: { code: "invalid" },
    });
  });

  it("explains a derived fact down to stated ones, and a violation through `not`", () => {
    const { model } = load();
    const explained = (pred: string, args: (typeof acme)[]) => {
      const a = read(model, { explain: { pred, args } });
      return parseExplainResult("ok" in a ? a.ok : null)!;
    };
    const p = explained("link:in", [soho, england]);
    expect(p.steps[p.root!]).toMatchObject({
      via: { kind: "decl", owner: "in", decl: "transitive" },
      args: [soho, england],
    });
    expect(p.steps[p.root!]!.premises.map((i) => p.steps[i]!.via.kind)).toEqual(
      ["stated", "stated"],
    );
    const v = explained("violation:org_somewhere", [cog]);
    const root = v.steps[v.root!]!;
    expect(root.via).toEqual({ kind: "constraint", name: "org_somewhere" });
    // Its type atom is a step, and so is `not big(cog)`.
    expect(root.premises.map((i) => v.steps[i])).toEqual([
      {
        pred: { kind: "type", name: "Org" },
        args: [cog],
        via: { kind: "type" },
        premises: [],
      },
      {
        pred: { kind: "derived", name: "big" },
        args: [cog],
        via: { kind: "not" },
        premises: [],
      },
    ]);
    // A stated fact is its own proof, though a declaration derives it too.
    const stated = explained("link:in", [soho, london]);
    expect(stated.steps).toHaveLength(1);
    expect(explained("link:in", [england, soho])).toEqual({
      steps: [],
      root: null,
      unfilled: [],
    });
  });

  it("fails a part as told, and refuses what it can't answer", () => {
    const { model } = load();
    const acme_ = entity(model, acme, {
      "derived:big": "budget",
      violations: "hub",
    });
    expect(acme_.flags).toEqual([]);
    expect(acme_.violations).toEqual([]);
    expect(acme_.errors).toEqual([
      {
        part: { kind: "derived", name: "big" },
        failure: expect.objectContaining({ code: "budget", limit: 64 }),
      },
      {
        part: "violations",
        failure: expect.objectContaining({ code: "hub", limit: 10000 }),
      },
    ]);
    expect(read(model, { entity: ref("Org", "nobody") })).toEqual({
      error: {
        code: "unknown_entity",
        message: "the load holds no Org nobody",
      },
    });
    expect(read(model, { entity: ref("Ghost", "boo") })).toMatchObject({
      error: { code: "invalid" },
    });
    expect(
      read(model, {
        explain: { pred: "link:in", args: [ref("Place", "mars"), soho] },
      }),
    ).toMatchObject({ error: { code: "unknown_entity" } });
    // The mock's facts carry no evidence: none is stored for them.
    expect(
      read(model, {
        evidence: { fact: { link: "in", subject: soho, object: london } },
      }),
    ).toEqual({ ok: { kind: "evidence", items: [] } });
    expect(
      read(model, {
        evidence: { fact: { link: "in", subject: soho, object: england } },
      }),
    ).toEqual({ ok: { kind: "evidence", items: [] } });
    expect(read(model, { evidence: { entity: acme, prop: "code" } })).toEqual({
      ok: { kind: "evidence", items: [] },
    });
    expect(
      read(model, { evidence: { entity: acme, limit: 101 } }),
    ).toMatchObject({ error: { code: "invalid" } });
    // Groups come 1 to 100 at a time, of a prop the type has; an aggregate
    // is of a number.
    for (const ret of [
      { group_count: { at: 0, prop: "code", limit: 101 } },
      { group_count: { at: 0, prop: "colour" } },
      { group_count: { at: 1, prop: "code" } },
      { aggregate: { fn: "sum", at: 0, prop: "name" } },
      { aggregate: { fn: "sum", at: 0, prop: "colour" } },
      { aggregate: { fn: "sum", at: 0, prop: "code", limit: 0 } },
      {
        aggregate: {
          fn: "sum",
          at: 0,
          prop: "code",
          group_by: { at: 0, prop: "colour" },
        },
      },
    ])
      expect(
        read(model, {
          query: { start: { type: "Org" }, return: ret } as never,
        }),
      ).toMatchObject({ error: { code: "invalid" } });
  });

  it("counts by value and aggregates numbers, as the engine orders them", () => {
    const g = new MockGraph().view("load_1");
    const customer = (k: string) =>
      g.addNode("Customer", { entity_key: k, customer_id: k, name: k });
    const [globex, initech] = ["globex", "initech"].map(customer);
    const invoice = (
      k: string,
      status: string | null,
      amount: number | string | undefined,
    ) =>
      g.addNode("Invoice", {
        entity_key: k,
        invoice_id: k,
        ...(status === null ? {} : { status }),
        ...(amount === undefined ? {} : { amount_due: amount }),
      });
    const bills: [
      string,
      string | null,
      number | string | undefined,
      number,
    ][] = [
      ["in_1", "paid", 100, 0],
      ["in_2", "paid", 50, 1],
      ["in_3", "open", 300, 0],
      ["in_4", null, 7, 1],
      ["in_5", "void", "n/a", 1],
      ["in_6", "open", undefined, 1],
    ];
    for (const [k, status, amount, to] of bills)
      g.addEdge(
        "billed_to",
        invoice(k, status, amount)!,
        [globex, initech][to]!,
        {
          fact_key: `f_${k}`,
        },
      );
    const model = evaluate(
      g,
      compile(`version = "draft"
[types.Customer]
description = "A customer."
props = { customer_id = "string" }
key = ["customer_id"]
[types.Invoice]
description = "An invoice."
props = { invoice_id = "string", status = "string", amount_due = "integer" }
key = ["invoice_id"]
[links.billed_to]
from = "Invoice"
to = "Customer"
description = "Bills."
`),
    );
    const result = (ret: object, steps: object[] = []) => {
      const a = read(model, {
        query: { start: { type: "Invoice" }, steps, return: ret } as never,
      });
      if (!("ok" in a)) throw new Error(JSON.stringify(a));
      return (a.ok as { query_echo: unknown; result: unknown }).result;
    };
    // Most first, then by value, the invoices without one last; every
    // value a document's text, a number's as JSON writes it.
    expect(result({ group_count: { at: 0, prop: "status" } })).toEqual({
      kind: "group_count",
      groups: [
        { value: { untrusted: "open" }, count: 2 },
        { value: { untrusted: "paid" }, count: 2 },
        { value: { untrusted: "void" }, count: 1 },
        { value: null, count: 1 },
      ],
      total_groups: 4,
    });
    // Ties by value as text; a number's group is its JSON.
    expect(
      result({ group_count: { at: 0, prop: "amount_due", limit: 1 } }),
    ).toEqual({
      kind: "group_count",
      groups: [{ value: { untrusted: "100" }, count: 1 }],
      total_groups: 6,
    });
    // Over every invoice's number: text and absent values aren't any.
    expect(
      result({ aggregate: { fn: "sum", at: 0, prop: "amount_due" } }),
    ).toEqual({ kind: "aggregate", value: 457, values: 4 });
    expect(
      result({ aggregate: { fn: "avg", at: 0, prop: "amount_due" } }),
    ).toEqual({ kind: "aggregate", value: 457 / 4, values: 4 });
    expect(
      result({ aggregate: { fn: "min", at: 0, prop: "amount_due" } }),
    ).toEqual({ kind: "aggregate", value: 7, values: 4 });
    expect(
      result({ aggregate: { fn: "max", at: 0, prop: "amount_due" } }),
    ).toEqual({ kind: "aggregate", value: 300, values: 4 });
    // By the customer they bill, greatest first; a group of no numbers
    // sums to 0, and has no mean.
    expect(
      result(
        {
          aggregate: {
            fn: "sum",
            at: 0,
            prop: "amount_due",
            group_by: { at: 1, prop: "customer_id" },
          },
        },
        [{ via: "billed_to", dir: "out", to: "Customer" }],
      ),
    ).toEqual({
      kind: "grouped_aggregate",
      groups: [
        { value: { untrusted: "globex" }, aggregate: 400, values: 2 },
        { value: { untrusted: "initech" }, aggregate: 57, values: 2 },
      ],
      total_groups: 2,
    });
    expect(
      result({
        aggregate: {
          fn: "avg",
          at: 0,
          prop: "amount_due",
          group_by: { at: 0, prop: "status" },
        },
      }),
    ).toEqual({
      kind: "grouped_aggregate",
      groups: [
        { value: { untrusted: "open" }, aggregate: 300, values: 1 },
        { value: { untrusted: "paid" }, aggregate: 75, values: 2 },
        { value: null, aggregate: 7, values: 1 },
        { value: { untrusted: "void" }, aggregate: null, values: 0 },
      ],
      total_groups: 4,
    });
    expect(
      result({
        aggregate: {
          fn: "sum",
          at: 0,
          prop: "amount_due",
          group_by: { at: 0, prop: "status" },
          limit: 1,
        },
      }),
    ).toMatchObject({
      groups: [{ value: { untrusted: "open" }, aggregate: 300 }],
      total_groups: 4,
    });
  });

  it("computes a number from two props as the engine does (contract 4.26.0)", () => {
    const g = new MockGraph().view("load_1");
    // A datetime is Helix's DateTime, as a load writes it.
    const deal = (k: string, stage: string, props: Record<string, unknown>) =>
      g.addNode("Deal", {
        entity_key: k,
        deal_id: k,
        name: k,
        stage,
        ...props,
      });
    deal("d1", "won", {
      opened_on: "2026-01-01",
      closed_at: HelixDateTime.parse("2026-01-31T12:00:00Z"),
      amount: 100,
      cost: 40,
    });
    deal("d2", "won", {
      opened_on: "2026-02-01",
      closed_at: HelixDateTime.parse("2026-02-11T00:00:00Z"),
      amount: 50,
      cost: 0,
    });
    deal("d3", "lost", {
      opened_on: "2026-03",
      closed_at: HelixDateTime.parse("2026-03-02T00:00:00Z"),
      amount: 7,
    });
    deal("d4", "open", { opened_on: "2026-04-01" });
    const model = evaluate(
      g,
      compile(`version = "draft"
[types.Deal]
description = "A sale."
props = { deal_id = "string", stage = "string", opened_on = "date", closed_at = "datetime", amount = "integer", cost = "integer" }
key = ["deal_id"]
`),
    );
    const answer = (ret: object) =>
      read(model, { query: { start: { type: "Deal" }, return: ret } as never });
    const result = (ret: object) => {
      const a = answer(ret);
      if (!("ok" in a)) throw new Error(JSON.stringify(a));
      return (a.ok as { result: unknown }).result;
    };
    const days = { days_between: ["opened_on", "closed_at"] };
    // A date from its midnight UTC; a date to the month only, or none, skipped.
    expect(
      result({
        aggregate: {
          fn: "avg",
          at: 0,
          expr: days,
          group_by: { at: 0, prop: "stage" },
        },
      }),
    ).toEqual({
      kind: "grouped_aggregate",
      groups: [
        { value: { untrusted: "won" }, aggregate: (30.5 + 10) / 2, values: 2 },
        {
          value: { untrusted: "lost" },
          aggregate: null,
          values: 0,
          skipped: 1,
        },
        {
          value: { untrusted: "open" },
          aggregate: null,
          values: 0,
          skipped: 1,
        },
      ],
      total_groups: 3,
    });
    // A ratio by zero is none; so is one missing a prop.
    expect(
      result({
        aggregate: { fn: "max", at: 0, expr: { ratio: ["amount", "cost"] } },
      }),
    ).toEqual({ kind: "aggregate", value: 2.5, values: 1, skipped: 3 });
    expect(
      result({
        aggregate: { fn: "sum", at: 0, expr: { diff: ["amount", "cost"] } },
      }),
    ).toEqual({ kind: "aggregate", value: 110, values: 2, skipped: 2 });
    // The slowest first, the deals with none last; a column shows each.
    const rows = result({
      rows: {
        columns: [
          { at: 0, prop: "name" },
          { at: 0, expr: days },
        ],
        order_by: { at: 0, expr: days, desc: true },
      },
    }) as { rows: { cells: unknown[] }[] };
    expect(rows.rows.map((r) => r.cells)).toEqual([
      ["d1", 30.5],
      ["d2", 10],
      ["d3", null],
      ["d4", null],
    ]);
    // What the type doesn't have, or `name`, is no operand.
    for (const ret of [
      { aggregate: { fn: "sum", at: 0, expr: { diff: ["amount", "nope"] } } },
      { aggregate: { fn: "sum", at: 0, expr: { diff: ["name", "amount"] } } },
      { rows: { columns: [{ at: 0, expr: { ratio: ["nope", "cost"] } }] } },
      {
        rows: {
          columns: [{ at: 0 }],
          order_by: { at: 0, expr: { ratio: ["nope", "cost"] } },
        },
      },
    ])
      expect(answer(ret), JSON.stringify(ret)).toMatchObject({
        error: { code: "invalid" },
      });
  });

  it("compares a date with a month or year by its days, as the engine does", () => {
    const g = new MockGraph().view("load_1");
    // As the engine's own fixtures (extraction/tests/typed.rs): a date to
    // the month only is its own text, ordered with the days.
    for (const [k, issued_on] of [
      ["i1", "2026-08-01"],
      ["i2", "2026-10-01"],
      ["i3", "2026-08"],
      ["i4", "2026-09-15"],
      ["i5", undefined],
      ["i6", "2026-09-29"],
    ] as const)
      g.addNode("Invoice", {
        entity_key: k,
        invoice_id: k,
        name: k,
        ...(issued_on ? { issued_on } : {}),
      });
    // A rule with a sign or abs is the engine's alone: the mock leaves it out.
    const model = evaluate(
      g,
      compile(`version = "draft"
[types.Invoice]
description = "A bill."
props = { invoice_id = "string", issued_on = "date", amount = "float" }
key = ["invoice_id"]

[rules.large_debit]
description = "A debit of over 1000."
datalog = "large_debit(x) :- Invoice(x), abs(x.amount) > 1000, -x.amount > 0."
`),
    );
    const answerOf = (op: string, value: unknown) =>
      read(model, {
        query: {
          start: {
            type: "Invoice",
            where: [{ prop: "issued_on", op, value }],
          },
          return: { count: {} },
        } as never,
      });
    const count = (op: string, value: unknown) => {
      const a = answerOf(op, value);
      if (!("ok" in a)) throw new Error(JSON.stringify(a));
      return (a.ok as { result: { count: number } }).result.count;
    };
    expect(count("=", "2026-09")).toBe(2);
    expect(count("=", "2026-08")).toBe(2);
    expect(count("=", "2026")).toBe(5);
    expect(count("<=", "2026-08")).toBe(2);
    expect(count(">", "2026-09")).toBe(1);
    expect(count("<", "2026-09")).toBe(2);
    expect(count(">=", "2026-09")).toBe(3);
    // A day stays exact.
    expect(count("=", "2026-09-15")).toBe(1);
    // Outside a month is two ranges; a value that's no date is refused,
    // saying the forms it takes, never a silent 0.
    expect(answerOf("!=", "2026-09")).toMatchObject({
      error: {
        code: "invalid",
        pointer: "/start/where/0/value",
        message: expect.stringContaining("is two ranges"),
      },
    });
    for (const bad of ["September", "2026-13", "2026-02-30", 2026])
      expect(answerOf("=", bad), String(bad)).toMatchObject({
        error: {
          code: "invalid",
          pointer: "/start/where/0/value",
          message: expect.stringContaining("an ISO month or year"),
        },
      });
    expect(dateSpan("2028-02")).toEqual(["2028-02", "2028-02-29"]);
    expect(dateSpan("2026")).toEqual(["2026", "2026-12-31"]);
    expect(dateSpan("2026-03-14")).toBeUndefined();
  });

  it("takes dates' least and greatest, and groups by calendar period, as the engine does (contract 4.38.0)", () => {
    const g = new MockGraph().view("load_1");
    const deal = (k: string, props: Record<string, unknown>) =>
      g.addNode("Deal", { entity_key: k, deal_id: k, name: k, ...props });
    deal("d1", {
      opened_on: "2026-01-05",
      closed_at: HelixDateTime.parse("2026-03-31T23:30:00-02:00"),
      stage: "won",
    });
    deal("d2", {
      opened_on: "2026-03",
      closed_at: HelixDateTime.parse("2026-01-02T00:00:00Z"),
      stage: "won",
    });
    deal("d3", { opened_on: "2027-01-01", stage: "lost" });
    deal("d4", { stage: "open" });
    const model = evaluate(
      g,
      compile(`version = "draft"
[types.Deal]
description = "A sale."
props = { deal_id = "string", stage = "string", opened_on = "date", closed_at = "datetime" }
key = ["deal_id"]
`),
    );
    const answer = (ret: object) =>
      read(model, { query: { start: { type: "Deal" }, return: ret } as never });
    const result = (ret: object) => {
      const a = answer(ret);
      if (!("ok" in a)) throw new Error(JSON.stringify(a));
      return (a.ok as { result: unknown }).result;
    };
    // A date by its text, a datetime by its instant, written in UTC.
    expect(
      result({ aggregate: { fn: "max", at: 0, prop: "opened_on" } }),
    ).toEqual({ kind: "aggregate", value: "2027-01-01", values: 3 });
    expect(
      result({ aggregate: { fn: "min", at: 0, prop: "opened_on" } }),
    ).toEqual({ kind: "aggregate", value: "2026-01-05", values: 3 });
    expect(
      result({ aggregate: { fn: "max", at: 0, prop: "closed_at" } }),
    ).toEqual({ kind: "aggregate", value: "2026-04-01T01:30:00Z", values: 2 });
    expect(
      result({
        aggregate: {
          fn: "max",
          at: 0,
          prop: "closed_at",
          group_by: { at: 0, prop: "stage" },
        },
      }),
    ).toEqual({
      kind: "grouped_aggregate",
      groups: [
        {
          value: { untrusted: "won" },
          aggregate: "2026-04-01T01:30:00Z",
          values: 2,
        },
        { value: { untrusted: "lost" }, aggregate: null, values: 0 },
        { value: { untrusted: "open" }, aggregate: null, values: 0 },
      ],
      total_groups: 3,
    });
    // Periods in time order, absent last; a datetime by its UTC day, a
    // coarser date under its own period, an ISO week by its Thursday's year.
    const periods = (prop: string, bucket: string, limit?: number) =>
      (
        result({ group_count: { at: 0, prop, bucket, limit } }) as {
          groups: { value: { untrusted: string } | null; count: number }[];
        }
      ).groups.map((x) => [x.value?.untrusted ?? null, x.count]);
    expect(periods("opened_on", "day")).toEqual([
      ["2026-01-05", 1],
      ["2026-03", 1],
      ["2027-01-01", 1],
      [null, 1],
    ]);
    expect(periods("opened_on", "week")).toEqual([
      ["2026-W02", 1],
      ["2026-03", 1],
      ["2026-W53", 1],
      [null, 1],
    ]);
    expect(periods("opened_on", "quarter")).toEqual([
      ["2026-Q1", 2],
      ["2027-Q1", 1],
      [null, 1],
    ]);
    expect(periods("closed_at", "month")).toEqual([
      ["2026-01", 1],
      ["2026-04", 1],
      [null, 2],
    ]);
    // A cut keeps the latest periods, then the absent if there is room.
    expect(periods("opened_on", "year", 1)).toEqual([["2027", 1]]);
    expect(periods("closed_at", "day", 2)).toEqual([
      ["2026-01-02", 1],
      ["2026-04-01", 1],
    ]);
    expect(
      result({
        aggregate: {
          fn: "min",
          at: 0,
          prop: "closed_at",
          group_by: { at: 0, prop: "opened_on", bucket: "year" },
        },
      }),
    ).toEqual({
      kind: "grouped_aggregate",
      groups: [
        {
          value: { untrusted: "2026" },
          aggregate: "2026-01-02T00:00:00Z",
          values: 2,
        },
        { value: { untrusted: "2027" }, aggregate: null, values: 0 },
        { value: null, aggregate: null, values: 0 },
      ],
      total_groups: 3,
    });
    // No sum or mean of a time; no period of anything else.
    for (const [ret, pointer] of [
      [
        { aggregate: { fn: "sum", at: 0, prop: "opened_on" } },
        "/return/aggregate/fn",
      ],
      [
        { aggregate: { fn: "avg", at: 0, prop: "closed_at" } },
        "/return/aggregate/fn",
      ],
      [
        { group_count: { at: 0, prop: "stage", bucket: "month" } },
        "/return/group_count/bucket",
      ],
      [
        {
          aggregate: {
            fn: "max",
            at: 0,
            prop: "closed_at",
            group_by: { at: 0, prop: "name", bucket: "day" },
          },
        },
        "/return/aggregate/group_by/bucket",
      ],
    ] as const)
      expect(answer(ret), JSON.stringify(ret)).toMatchObject({
        error: { code: "invalid", pointer },
      });
  });

  it("groups by hour of day and day of week, in a time zone, as the engine does (contract 4.46.0)", () => {
    const g = new MockGraph().view("load_1");
    const deal = (k: string, props: Record<string, unknown>) =>
      g.addNode("Deal", { entity_key: k, deal_id: k, name: k, ...props });
    // Berlin falls back on Oct 25 2026: 00:30 and 01:30 UTC are both 02:30
    // there; it springs forward on Mar 29: 01:00 UTC is 03:00, no 02:00.
    deal("d1", {
      closed_at: HelixDateTime.parse("2026-10-25T00:30:00Z"),
      amount: 10,
      opened_on: "2026-03-14",
    });
    deal("d2", {
      closed_at: HelixDateTime.parse("2026-10-25T01:30:00Z"),
      amount: 20,
      opened_on: "2026-03",
    });
    deal("d3", {
      closed_at: HelixDateTime.parse("2026-03-29T01:00:00Z"),
      amount: 5,
      opened_on: "2026-03-16",
    });
    deal("d4", {
      closed_at: HelixDateTime.parse("2026-03-31T23:30:00Z"),
      amount: 1,
    });
    deal("d5", { amount: 7 });
    const model = evaluate(
      g,
      compile(`version = "draft"
[types.Deal]
description = "A sale."
props = { deal_id = "string", amount = "integer", opened_on = "date", closed_at = "datetime" }
key = ["deal_id"]
`),
    );
    const answer = (ret: object) =>
      read(model, { query: { start: { type: "Deal" }, return: ret } as never });
    const groups = (ret: object) => {
      const a = answer(ret);
      if (!("ok" in a)) throw new Error(JSON.stringify(a));
      return (
        (a.ok as { result: unknown }).result as {
          groups: {
            value: { untrusted: string } | null;
            count?: number;
            aggregate?: number;
          }[];
        }
      ).groups.map((x) => [x.value?.untrusted ?? null, x.count ?? x.aggregate]);
    };
    // UTC: every hour once, in the hours' order, absent last.
    expect(
      groups({
        group_count: { at: 0, prop: "closed_at", bucket: "hour_of_day" },
      }),
    ).toEqual([
      ["00:00", 1],
      ["01:00", 2],
      ["23:00", 1],
      [null, 1],
    ]);
    // Berlin: the repeated hour sums into one label, the skipped one has none.
    expect(
      groups({
        group_count: {
          at: 0,
          prop: "closed_at",
          bucket: "hour_of_day",
          time_zone: "Europe/Berlin",
        },
      }),
    ).toEqual([
      ["01:00", 1],
      ["02:00", 2],
      ["03:00", 1],
      [null, 1],
    ]);
    // A calendar period in a zone: 23:30 UTC on Mar 31 is April in Berlin.
    expect(
      groups({
        group_count: {
          at: 0,
          prop: "closed_at",
          bucket: "month",
          time_zone: "Europe/Berlin",
        },
      }),
    ).toEqual([
      ["2026-03", 1],
      ["2026-04", 1],
      ["2026-10", 2],
      [null, 1],
    ]);
    // Days of the week, Monday first, not most first; a date is its own day,
    // and one to the month has none.
    expect(
      groups({
        aggregate: {
          fn: "sum",
          at: 0,
          prop: "amount",
          group_by: {
            at: 0,
            prop: "closed_at",
            bucket: "day_of_week",
            time_zone: "Europe/Berlin",
          },
        },
      }),
    ).toEqual([
      ["Wed", 1],
      ["Sun", 35],
      [null, 7],
    ]);
    expect(
      groups({
        group_count: {
          at: 0,
          prop: "opened_on",
          bucket: "day_of_week",
          time_zone: "Asia/Tokyo",
        },
      }),
    ).toEqual([
      ["Mon", 1],
      ["Sat", 1],
      [null, 3],
    ]);
    // A date has no hour; a cyclic bucket's limit keeps its cycle; a zone
    // reads a bucket and is one the IANA database names, in its own case.
    for (const [ret, pointer] of [
      [
        { group_count: { at: 0, prop: "opened_on", bucket: "hour_of_day" } },
        "/return/group_count/bucket",
      ],
      [
        {
          group_count: {
            at: 0,
            prop: "closed_at",
            bucket: "hour_of_day",
            limit: 23,
          },
        },
        "/return/group_count/limit",
      ],
      [
        {
          aggregate: {
            fn: "sum",
            at: 0,
            prop: "amount",
            group_by: { at: 0, prop: "closed_at", bucket: "day_of_week" },
            limit: 6,
          },
        },
        "/return/aggregate/limit",
      ],
      [
        {
          group_count: { at: 0, prop: "closed_at", time_zone: "Europe/Berlin" },
        },
        "/return/group_count/time_zone",
      ],
      [
        {
          group_count: {
            at: 0,
            prop: "closed_at",
            bucket: "day",
            time_zone: "Mars/Olympus",
          },
        },
        "/return/group_count/time_zone",
      ],
      [
        {
          aggregate: {
            fn: "sum",
            at: 0,
            prop: "amount",
            group_by: {
              at: 0,
              prop: "closed_at",
              bucket: "day",
              time_zone: "europe/berlin",
            },
          },
        },
        "/return/aggregate/group_by/time_zone",
      ],
      ...["+02:00", "us/eastern", "-0500"].map(
        (zone) =>
          [
            {
              group_count: {
                at: 0,
                prop: "closed_at",
                bucket: "hour_of_day",
                time_zone: zone,
                limit: 24,
              },
            },
            "/return/group_count/time_zone",
          ] as const,
      ),
    ] as const)
      expect(answer(ret), JSON.stringify(ret)).toMatchObject({
        error: { code: "invalid", pointer },
      });
  });

  it("answers typed queries: rows along steps, counts, text and ids", () => {
    const { model } = load();
    const ok = (q: Parameters<typeof query>[1]) => {
      const a = query(model, q);
      if (!("ok" in a)) throw new Error(JSON.stringify(a));
      return a.ok as { result: Record<string, unknown> };
    };
    const query = (
      m: Model,
      q: Extract<Parameters<typeof answer>[1], { query: unknown }>["query"],
    ) => read(m, { query: q });
    // Every Org, by its code, with the place each is based in and the edge.
    const rows = ok({
      start: { type: "Org" },
      steps: [{ via: "based_in", dir: "out", to: "Place" }],
      return: {
        rows: {
          columns: [
            { at: 0 },
            { at: 0, prop: "code" },
            { at: 1, prop: "name" },
          ],
          order_by: { at: 0, prop: "code", desc: true },
        },
      },
    }).result;
    expect(rows).toEqual({
      kind: "rows",
      rows: [
        {
          cells: [{ type: "Org", id: "bolt", name: "bolt" }, "bolt", "soho"],
          edges: [
            {
              step: 0,
              fact: { link: "based_in", subject: bolt, object: soho },
            },
          ],
        },
        {
          cells: [{ type: "Org", id: "acme", name: "acme" }, "acme", "soho"],
          edges: [
            {
              step: 0,
              fact: { link: "based_in", subject: acme, object: soho },
            },
          ],
        },
      ],
      total: 2,
    });
    // One end named: rows distinct over it, without the edge.
    expect(
      ok({
        start: { type: "Org" },
        steps: [{ via: "based_in", dir: "out", to: "Place" }],
        return: { rows: { columns: [{ at: 1 }], limit: 1 } },
      }).result,
    ).toEqual({
      kind: "rows",
      rows: [{ cells: [{ ...soho, name: "soho" }], edges: [] }],
      total: 1,
    });
    // Back along a link, and a fact only rules give.
    expect(
      ok({
        start: { type: "Place", ids: ["england"] },
        steps: [{ via: "in", dir: "in", to: "Place" }],
        return: { rows: { columns: [{ at: 0 }, { at: 1 }] } },
      }).result,
    ).toMatchObject({
      total: 2,
      rows: [
        { edges: [{ step: 0, fact: { link: "in" } }] },
        {
          edges: [
            { step: 0, derived: { pred: "link:in", args: [soho, england] } },
          ],
        },
      ],
    });
    // By keys' plain values, and an entity read by key or by a name.
    expect(
      ok({
        start: { type: "Org", keys: ["bolt", "nope"] },
        return: { rows: { columns: [{ at: 0 }] } },
      }).result,
    ).toMatchObject({
      total: 1,
      rows: [{ cells: [{ type: "Org", id: "bolt" }] }],
    });
    // Counts, a flag, where and a text search of names.
    expect(
      ok({ start: { type: "Place" }, return: { count: {} } }).result,
    ).toEqual({ kind: "count", count: 3 });
    expect(
      ok({
        start: { type: "Org" },
        filters: [{ at: 0, holds: "big" }],
        return: { count: { distinct_at: 0 } },
      }).result,
    ).toEqual({ kind: "count", count: 2 });
    expect(
      ok({
        start: {
          type: "Org",
          where: [{ prop: "code", op: "starts_with", value: "co" }],
        },
        filters: [{ at: 0, violates: "org_somewhere" }],
        return: { count: {} },
      }).result,
    ).toEqual({ kind: "count", count: 0 });
    expect(
      ok({
        start: { type: "Place", text: "London town" },
        return: { rows: { columns: [{ at: 0 }] } },
      }).result,
    ).toMatchObject({ total: 1, rows: [{ cells: [london] }] });
    // A keyed type without names is found by its key (contract 4.27.0).
    expect(
      ok({ start: { type: "Org", text: "acme" }, return: { count: {} } })
        .result,
    ).toEqual({ kind: "count", count: 1 });
    // What the engine refuses, with a pointer to it.
    expect(
      query(model, {
        start: { type: "Org", text: "!!" },
        return: { count: {} },
      }),
    ).toMatchObject({ error: { code: "invalid", pointer: "/start/text" } });
    expect(
      query(model, {
        start: { type: "Org" },
        return: { rows: { columns: [{ at: 0, prop: "nope" }] } },
      }),
    ).toMatchObject({
      error: { code: "invalid", pointer: "/return/rows/columns/0" },
    });
    expect(
      query(model, {
        start: { type: "Org" },
        return: { rows: { columns: [{ at: 0 }], limit: 201 } },
      }),
    ).toMatchObject({ error: { pointer: "/return/rows/limit" } });
    expect(
      query(model, { start: { type: "Ghost" }, return: { count: {} } }),
    ).toMatchObject({ error: { pointer: "/start/type" } });
  });

  it("looks an entity up by its key in the type's order, and refuses an ambiguous name", () => {
    const g = new MockGraph().view("load_1");
    g.addNode("Flight", {
      entity_key: "AA 100/2026-03-14",
      flight: "AA 100",
      day: "2026-03-14",
    });
    g.addNode("Place", { norm_name: "soho", name: "Soho" });
    g.addNode("Place", { norm_name: "soho", name: "SoHo" });
    const m = evaluate(
      g,
      compile(`version = "draft"
[types.Place]
description = "A place, known by its name."
[types.Flight]
description = "A flight on a day."
props = { flight = "string", day = "string" }
key = ["flight", "day"]
`),
    );
    // The site's reads name entities by id; the MCP's send any lookup form.
    const lookup = (entity: EntityLookup) =>
      read(m, { entity } as unknown as Parameters<typeof answer>[1]);
    // The key's values in any order of their fields name the one flight.
    for (const key of [
      { flight: "AA 100", day: "2026-03-14" },
      { day: "2026-03-14", flight: "AA 100" },
    ])
      expect(lookup({ type: "Flight", key })).toHaveProperty("ok");
    // A key missing one of its props, or with another, names nothing.
    for (const key of <Record<string, string>[]>[
      { flight: "AA 100" },
      { flight: "AA 100", day: "2026-03-14", gate: "B" },
    ])
      expect(lookup({ type: "Flight", key })).not.toHaveProperty("ok");
    // Two places of one name: the lookup is refused, not answered by the first.
    expect(lookup({ type: "Place", name: "Soho" })).not.toHaveProperty("ok");
  });

  it("leaves out datalog with values, and refuses negation through a cycle", () => {
    const rule = (datalog: string) =>
      `version = "x"\n[types.T]\ndescription = "t"\n[rules.r]\ndescription = "r"\ndatalog = ${JSON.stringify(datalog)}\n`;
    // A rule comparing a value is the engine's alone.
    expect(compile(rule('a(x) :- b(x, "London").')).rules).toEqual([]);
    expect(() =>
      evaluate(
        new MockGraph().view("l"),
        compile(rule("a(x) :- T(x), not b(x). b(x) :- T(x), not a(x).")),
      ),
    ).toThrow(/cycle/);
    const g = new MockGraph().view("l");
    g.addNode("T", { norm_name: "t" });
    expect(() => evaluate(g, compile(rule("a(x, y) :- T(x).")))).toThrow(
      /unbound variable/,
    );
  });

  it("reads `readsJson` as the WFE does", () => {
    expect(readsOf('[{"entity":{"type":"T","id":"x"}}]')).toHaveLength(1);
    expect(readsOf("{")).toBe("readsJson isn't JSON");
    expect(readsOf("[]")).toBe("readsJson must be a list of reads");
    expect(readsOf(JSON.stringify(Array(21).fill({ entity: {} })))).toBe(
      "at most 20 reads at once",
    );
    // A read that doesn't fit read_request.json, as the engine refuses it.
    expect(readsOf('[{"entity":{},"explain":{}}]')).toMatch(/^read 0: /);
    expect(readsOf('[{"write":{}}]')).toMatch(/^read 0: /);
    expect(
      readsOf('[{"entity":{"type":"T","id":"x"}},{"violations":{"limit":-1}}]'),
    ).toMatch(/^read 1: /);
  });
});
