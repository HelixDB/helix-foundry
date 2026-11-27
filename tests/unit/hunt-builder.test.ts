import { describe, expect, it } from "vitest";
import {
  compile,
  criterionAt,
  criterionRefs,
  dateColumns,
  fromCriteria,
  initialState,
  isCreationColumn,
  opsFor,
  propKind,
  reduceBuilder,
  stepOptions,
  typedValue,
  validCondition,
  type BuilderAction,
  type BuilderState,
  type HuntSchema,
  type PropKind,
  type QueryRef,
} from "../../src/web/areas/decisions/hunt-builder";
import {
  criteriaBounds,
  parseCriteria,
  criteriaJson,
  type Criteria,
} from "../../src/web/areas/decisions/hunt-criteria";

const props = (o: Record<string, PropKind>) => new Map(Object.entries(o));
const schema: HuntSchema = {
  types: new Map([
    [
      "Company",
      {
        props: props({
          sector: "text",
          domain: "text",
          first_seen_on: "date",
          created_at: "datetime",
        }),
        identifiers: ["domain"],
      },
    ],
    [
      "Deal",
      {
        props: props({
          status: "text",
          status_since: "date",
          created_at: "date",
          amount: "number",
          live: "bool",
        }),
        identifiers: [],
      },
    ],
    [
      "FundingRound",
      {
        props: props({ announced_on: "date", round: "text" }),
        identifiers: [],
      },
    ],
    ["Person", { props: props({ role: "text" }), identifiers: [] }],
  ]),
  links: [
    { name: "deal_for", from: "Deal", to: "Company" },
    { name: "raised", from: "Company", to: "FundingRound" },
    { name: "founded", from: "Person", to: "Company" },
  ],
};
const start = () => initialState(schema, "Company");
const run = (s: BuilderState, ...as: BuilderAction[]) =>
  as.reduce((x, a) => reduceBuilder(schema, x, a), s);
const anchor = (alt = 0): QueryRef => ({ role: "anchor", alt, branch: 0 });
const ok = (s: BuilderState): Criteria => {
  const r = compile(s);
  if (!r.ok) throw new Error(r.error);
  return r.value;
};

/** The state with the anchor on Deal's status_since and a success on a funding round. */
const full = () =>
  run(
    start(),
    { do: "add_step", ref: anchor(), via: "deal_for", dir: "in", to: "Deal" },
    { do: "add_success", alt: 0 },
    {
      do: "add_step",
      ref: { role: "success", alt: 0, branch: 0 },
      via: "raised",
      dir: "out",
      to: "FundingRound",
    },
  );

describe("the version's props", () => {
  it("reads declared prop types as kinds", () => {
    expect(
      [
        "date",
        "datetime iso",
        "bool",
        "number",
        "Integer",
        "money",
        "string",
        "text",
      ].map(propKind),
    ).toEqual([
      "date",
      "datetime",
      "bool",
      "number",
      "number",
      "number",
      "text",
      "text",
    ]);
  });
  it("knows a creation column however it is written", () => {
    expect(
      ["created_at", "CreatedAt", "date-created", "record created at"].map(
        isCreationColumn,
      ),
    ).toEqual([true, true, true, true]);
    expect(isCreationColumn("status_since")).toBe(false);
  });
  it("offers each kind its tests", () => {
    expect(opsFor("number")).toContain("<=");
    expect(opsFor("datetime")).toContain(">");
    expect(opsFor("bool")).toEqual(["=", "!=", "is_null", "not_null"]);
    expect(opsFor("text")).toContain("contains");
    expect(opsFor(undefined)).toContain("starts_with");
  });
  it("reads a typed value or none", () => {
    expect(typedValue("number", "12")).toBe(12);
    expect(typedValue("number", "x")).toBeUndefined();
    expect(typedValue("bool", "true")).toBe(true);
    expect(typedValue("bool", "false")).toBe(false);
    expect(typedValue("bool", "yes")).toBeUndefined();
    expect(typedValue("date", "2025-01-31")).toBe("2025-01-31");
    expect(typedValue("datetime", "2025-03")).toBe("2025-03");
    expect(typedValue("date", "today-30d")).toBe("today-30d");
    expect(typedValue("date", "today")).toBe("today");
    expect(typedValue("date", "last week")).toBeUndefined();
    expect(typedValue("text", " Dev tools ")).toBe("Dev tools");
    expect(typedValue("text", "")).toBeUndefined();
    expect(typedValue(undefined, "x".repeat(257))).toBeUndefined();
  });
  it("validates a condition", () => {
    expect(validCondition({ prop: "a", op: "is_null" })).toBe(true);
    expect(validCondition({ prop: "", op: "is_null" })).toBe(false);
    expect(validCondition({ prop: "a", op: "=", value: 1 })).toBe(true);
    expect(validCondition({ prop: "a", op: "=", value: NaN })).toBe(false);
    expect(validCondition({ prop: "a", op: "=", value: false })).toBe(true);
    expect(validCondition({ prop: "a", op: "=", value: "x" })).toBe(true);
    expect(validCondition({ prop: "a", op: "=", value: " " })).toBe(false);
    expect(validCondition({ prop: "a", op: "=", value: "x".repeat(257) })).toBe(
      false,
    );
  });
});

describe("the first state", () => {
  it("has a match every subject passes and an anchor whose date waits for a path", () => {
    const s = start();
    expect(s.match).toHaveLength(1);
    expect(s.alternatives[0]!.kind).toBe("decided");
    // Company's own dates: first_seen_on (created_at is a creation column).
    expect(s.alternatives[0]!.anchor.any[0].date).toEqual({
      at: 0,
      prop: "first_seen_on",
    });
    expect(s.match[0].any[0].order).toEqual({ at: 0, prop: "first_seen_on" });
    expect(compile(s)).toMatchObject({ ok: true });
  });
  it("orders by the name for a type with no date, and waits for a date where none exists", () => {
    const s = initialState(schema, "Person");
    expect(s.match[0].any[0].order).toEqual({ at: 0, prop: "name" });
    expect(compile(s)).toEqual({
      ok: false,
      error: "Choose a date column for anchor_1.",
    });
    const unknown = initialState(schema, "Nothing");
    expect(unknown.match[0].any[0].order).toEqual({ at: 0, prop: "name" });
  });
  it("compiles to criteria the backend would parse", () => {
    const c = ok(start());
    expect(criteriaBounds(c)).toBeNull();
    expect(parseCriteria(criteriaJson(c))).toEqual({ ok: true, value: c });
    expect(c.alternatives[0]!.anchor).toMatchObject({
      kind: "decided",
      date: 1,
    });
    expect(c.match[0]!.any[0]!.columns).toEqual([{ at: 0, prop: null }]);
    expect(c.alternatives[0]!.anchor.criterion.any[0]!.columns).toEqual([
      { at: 0, prop: null },
      { at: 0, prop: "first_seen_on" },
    ]);
  });
});

describe("paths and dates", () => {
  it("lists the links out of the end of a path, both ways", () => {
    expect(stepOptions(schema, "Company", [])).toEqual([
      { via: "deal_for", dir: "in", to: "Deal" },
      { via: "raised", dir: "out", to: "FundingRound" },
      { via: "founded", dir: "in", to: "Person" },
    ]);
    expect(
      stepOptions(schema, "Company", [
        { via: "deal_for", dir: "in", to: "Deal", where: [] },
      ]),
    ).toEqual([{ via: "deal_for", dir: "out", to: "Company" }]);
  });
  it("takes a step and chooses the date at the end of the path", () => {
    const s = full();
    const q = criterionAt(s, { role: "anchor", alt: 0 })!.any[0];
    expect(q.steps).toEqual([
      { via: "deal_for", dir: "in", to: "Deal", where: [] },
    ]);
    // Deal's status_since (created_at is a creation column: "passed on" never takes it).
    expect(q.date).toEqual({ at: 1, prop: "status_since" });
    expect(
      dateColumns(schema, "Company", q, "decided").map((c) => c.prop),
    ).toEqual(["status_since", "first_seen_on"]);
    expect(
      dateColumns(schema, "Company", q, "known").map((c) => c.prop),
    ).toEqual(["status_since", "created_at", "first_seen_on", "created_at"]);
    const c = ok(s);
    expect(c.alternatives[0]!.anchor.criterion.any[0]!.order).toEqual({
      at: 1,
      prop: "status_since",
    });
    expect(c.alternatives[0]!.success?.criterion.any[0]!.columns[1]).toEqual({
      at: 1,
      prop: "announced_on",
    });
    expect(parseCriteria(criteriaJson(c)).ok).toBe(true);
  });
  it("refuses a step the version has no link for, from where the path ends, or past 8", () => {
    const s = start();
    const bad = {
      do: "add_step",
      ref: anchor(),
      via: "raised",
      dir: "in",
      to: "FundingRound",
    } as const;
    expect(reduceBuilder(schema, s, bad)).toBe(s);
    expect(reduceBuilder(schema, s, { ...bad, via: "nope", dir: "out" })).toBe(
      s,
    );
    expect(
      reduceBuilder(schema, s, {
        ...bad,
        ref: { role: "anchor", alt: 3, branch: 0 },
      }),
    ).toBe(s);
    expect(
      reduceBuilder(schema, s, {
        ...bad,
        ref: { role: "anchor", alt: 0, branch: 3 },
      }),
    ).toBe(s);
    let loop = s;
    for (let i = 0; i < 9; i++)
      loop = run(loop, {
        do: "add_step",
        ref: anchor(),
        via: "deal_for",
        dir: i % 2 ? "out" : "in",
        to: i % 2 ? "Company" : "Deal",
      });
    expect(
      criterionAt(loop, { role: "anchor", alt: 0 })!.any[0].steps,
    ).toHaveLength(8);
  });
  it("removes the last step and chooses the date again", () => {
    const s = run(full(), { do: "remove_step", ref: anchor() });
    expect(criterionAt(s, { role: "anchor", alt: 0 })!.any[0].date).toEqual({
      at: 0,
      prop: "first_seen_on",
    });
    expect(reduceBuilder(schema, s, { do: "remove_step", ref: anchor() })).toBe(
      s,
    );
    expect(
      reduceBuilder(schema, s, {
        do: "remove_step",
        ref: { role: "anchor", alt: 0, branch: 4 },
      }),
    ).toBe(s);
  });
  it("has no date when a kind of anchor leaves the path none", () => {
    const s = run(initialState(schema, "Person"), {
      do: "anchor_kind",
      alt: 0,
      kind: "known",
    });
    expect(criterionAt(s, { role: "anchor", alt: 0 })!.any[0].date).toBeNull();
    expect(criterionAt(s, { role: "anchor", alt: 0 })!.any[0].order).toEqual({
      at: 0,
      prop: "name",
    });
  });
  it("keeps a chosen date while its path holds, and takes only the dates the path offers", () => {
    const s = full();
    const first = run(s, {
      do: "date",
      ref: anchor(),
      col: { at: 0, prop: "first_seen_on" },
    });
    expect(criterionAt(first, { role: "anchor", alt: 0 })!.any[0].date).toEqual(
      { at: 0, prop: "first_seen_on" },
    );
    expect(
      criterionAt(first, { role: "anchor", alt: 0 })!.any[0].order,
    ).toEqual({ at: 0, prop: "first_seen_on" });
    // A step that keeps it: the date stays.
    // Changing the kind keeps a date the path still offers; a step takes the end of the path.
    const kept = run(first, { do: "anchor_kind", alt: 0, kind: "known" });
    expect(criterionAt(kept, { role: "anchor", alt: 0 })!.any[0].date).toEqual({
      at: 0,
      prop: "first_seen_on",
    });
    const more = run(first, {
      do: "add_step",
      ref: anchor(),
      via: "deal_for",
      dir: "out",
      to: "Company",
    });
    expect(criterionAt(more, { role: "anchor", alt: 0 })!.any[0].date).toEqual({
      at: 2,
      prop: "first_seen_on",
    });
    expect(
      reduceBuilder(schema, s, {
        do: "date",
        ref: anchor(),
        col: { at: 1, prop: "created_at" },
      }),
    ).toBe(s);
    expect(
      reduceBuilder(schema, s, {
        do: "date",
        ref: { role: "match", index: 0, branch: 0 },
        col: { at: 0, prop: "first_seen_on" },
      }),
    ).toBe(s);
    expect(
      reduceBuilder(schema, s, {
        do: "date",
        ref: { role: "anchor", alt: 0, branch: 7 },
        col: { at: 0, prop: "first_seen_on" },
      }),
    ).toBe(s);
  });
  it("says what is left to choose when a path has no date", () => {
    const s = initialState(schema, "Person");
    expect(criterionAt(s, { role: "anchor", alt: 0 })!.any[0].date).toBeNull();
    expect(compile(s)).toEqual({
      ok: false,
      error: "Choose a date column for anchor_1.",
    });
    const both = run(s, { do: "add_success", alt: 0 });
    expect(compile(both)).toEqual({
      ok: false,
      error: "Choose a date column for anchor_1, success_1.",
    });
    const reached = run(s, {
      do: "add_step",
      ref: anchor(),
      via: "founded",
      dir: "out",
      to: "Company",
    });
    expect(
      criterionAt(reached, { role: "anchor", alt: 0 })!.any[0].date,
    ).toEqual({ at: 1, prop: "first_seen_on" });
  });
  it('lets "known since" use a creation column and "passed on" not', () => {
    const s = run(
      full(),
      { do: "anchor_kind", alt: 0, kind: "known" },
      { do: "date", ref: anchor(), col: { at: 1, prop: "created_at" } },
    );
    expect(ok(s).alternatives[0]!.anchor.criterion.any[0]!.columns[1]).toEqual({
      at: 1,
      prop: "created_at",
    });
    const back = run(s, { do: "anchor_kind", alt: 0, kind: "decided" });
    expect(criterionAt(back, { role: "anchor", alt: 0 })!.any[0].date).toEqual({
      at: 1,
      prop: "status_since",
    });
    expect(
      reduceBuilder(schema, back, {
        do: "anchor_kind",
        alt: 0,
        kind: "decided",
      }),
    ).toBe(back);
    expect(
      reduceBuilder(schema, back, { do: "anchor_kind", alt: 5, kind: "known" }),
    ).toBe(back);
  });
});

describe("conditions", () => {
  const at = (step: number, cond = 0) => ({ ...anchor(), step, cond });
  it("adds, sets and removes conditions at the start and at a step", () => {
    const eq = { prop: "status", op: "=", value: "passed" } as const;
    let s = run(
      full(),
      { do: "add_condition", ref: at(0), condition: eq },
      {
        do: "add_condition",
        ref: at(-1),
        condition: { prop: "sector", op: "contains", value: "devtools" },
      },
    );
    const q = () => criterionAt(s, { role: "anchor", alt: 0 })!.any[0];
    expect(q().steps[0]!.where).toEqual([eq]);
    expect(q().where).toEqual([
      { prop: "sector", op: "contains", value: "devtools" },
    ]);
    s = run(s, {
      do: "set_condition",
      ref: at(0),
      condition: { prop: "status", op: "!=", value: "invested" },
    });
    expect(q().steps[0]!.where).toEqual([
      { prop: "status", op: "!=", value: "invested" },
    ]);
    s = run(s, {
      do: "set_condition",
      ref: at(-1),
      condition: { prop: "sector", op: "is_null" },
    });
    expect(q().where).toEqual([{ prop: "sector", op: "is_null" }]);
    s = run(
      s,
      { do: "remove_condition", ref: at(0) },
      { do: "remove_condition", ref: at(-1) },
    );
    expect(q().steps[0]!.where).toEqual([]);
    expect(q().where).toEqual([]);
  });
  it("sets a condition of the second step of a path", () => {
    const two = run(full(), {
      do: "add_step",
      ref: anchor(),
      via: "deal_for",
      dir: "out",
      to: "Company",
    });
    const ref = { ...anchor(), step: 1, cond: 0 };
    const s = run(two, {
      do: "add_condition",
      ref,
      condition: { prop: "sector", op: "=", value: "a" },
    });
    expect(
      criterionAt(s, { role: "anchor", alt: 0 })!.any[0].steps.map(
        (x) => x.where.length,
      ),
    ).toEqual([0, 1]);
  });
  it("refuses a condition that reads no value, one that isn't there and a step the path lacks", () => {
    const s = full();
    expect(
      reduceBuilder(schema, s, {
        do: "add_condition",
        ref: at(0),
        condition: { prop: "status", op: "=", value: " " },
      }),
    ).toBe(s);
    expect(
      reduceBuilder(schema, s, {
        do: "set_condition",
        ref: at(0),
        condition: { prop: "status", op: "=", value: "x" },
      }),
    ).toBe(s);
    expect(
      reduceBuilder(schema, s, { do: "remove_condition", ref: at(0) }),
    ).toBe(s);
    expect(
      reduceBuilder(schema, s, {
        do: "add_condition",
        ref: at(5),
        condition: { prop: "a", op: "is_null" },
      }),
    ).toBe(s);
    expect(
      reduceBuilder(schema, s, {
        do: "add_condition",
        ref: { role: "anchor", alt: 0, branch: 4, step: -1, cond: 0 },
        condition: { prop: "a", op: "is_null" },
      }),
    ).toBe(s);
    const one = run(s, {
      do: "add_condition",
      ref: at(0),
      condition: { prop: "status", op: "=", value: "x" },
    });
    expect(
      reduceBuilder(schema, one, {
        do: "set_condition",
        ref: at(0),
        condition: { prop: "", op: "is_null" },
      }),
    ).toBe(one);
  });
});

describe("the criteria's bounds", () => {
  it("adds matches up to 6 and removes down to 1, keeping the identity on the first", () => {
    let s = run(start(), { do: "identity", prop: "domain" });
    for (let i = 0; i < 7; i++) s = run(s, { do: "add_match" });
    expect(s.match.map((m) => m.name)).toEqual([
      "match_1",
      "match_2",
      "match_3",
      "match_4",
      "match_5",
      "match_6",
    ]);
    s = run(s, { do: "remove", ref: { role: "match", index: 0 } });
    expect(s.match[0].name).toBe("match_2");
    expect(s.match[0].any[0].extra).toEqual([{ at: 0, prop: "domain" }]);
    expect(s.match[1]!.any[0].extra).toEqual([]);
    expect(
      reduceBuilder(schema, s, {
        do: "remove",
        ref: { role: "match", index: 9 },
      }),
    ).toBe(s);
    for (let i = 0; i < 6; i++)
      s = run(s, { do: "remove", ref: { role: "match", index: 0 } });
    expect(s.match).toHaveLength(1);
  });
  it("adds alternatives up to 3 and removes down to 1", () => {
    let s = start();
    for (let i = 0; i < 4; i++) s = run(s, { do: "add_alternative" });
    expect(s.alternatives.map((a) => a.name)).toEqual([
      "alt_1",
      "alt_2",
      "alt_3",
    ]);
    expect(s.alternatives.map((a) => a.anchor.name)).toEqual([
      "anchor_1",
      "anchor_2",
      "anchor_3",
    ]);
    s = run(s, { do: "remove_alternative", alt: 1 });
    expect(s.alternatives.map((a) => a.name)).toEqual(["alt_1", "alt_3"]);
    expect(reduceBuilder(schema, s, { do: "remove_alternative", alt: 9 })).toBe(
      s,
    );
    s = run(s, { do: "remove_alternative", alt: 0 });
    expect(reduceBuilder(schema, s, { do: "remove_alternative", alt: 0 })).toBe(
      s,
    );
    expect(criteriaBounds(ok(s))).toBeNull();
  });
  it("adds absences up to 2, one success, and removes them", () => {
    let s = run(
      start(),
      { do: "add_absent", alt: 0 },
      { do: "add_absent", alt: 0 },
    );
    expect(reduceBuilder(schema, s, { do: "add_absent", alt: 0 })).toBe(s);
    expect(reduceBuilder(schema, s, { do: "add_absent", alt: 4 })).toBe(s);
    s = run(s, { do: "add_success", alt: 0 });
    expect(reduceBuilder(schema, s, { do: "add_success", alt: 0 })).toBe(s);
    expect(reduceBuilder(schema, s, { do: "add_success", alt: 4 })).toBe(s);
    expect(criterionRefs(s).map((r) => r.role)).toEqual([
      "match",
      "anchor",
      "absent",
      "absent",
      "success",
    ]);
    s = run(
      s,
      { do: "remove", ref: { role: "absent", alt: 0, index: 0 } },
      { do: "remove", ref: { role: "success", alt: 0 } },
    );
    expect(criterionRefs(s).map((r) => r.role)).toEqual([
      "match",
      "anchor",
      "absent",
    ]);
    expect(
      reduceBuilder(schema, s, {
        do: "remove",
        ref: { role: "absent", alt: 0, index: 5 },
      }),
    ).toBe(s);
    expect(
      reduceBuilder(schema, s, {
        do: "remove",
        ref: { role: "success", alt: 0 },
      }),
    ).toBe(s);
    expect(
      reduceBuilder(schema, s, {
        do: "remove",
        ref: { role: "anchor", alt: 0 },
      }),
    ).toBe(s);
    expect(
      reduceBuilder(schema, s, {
        do: "remove",
        ref: { role: "success", alt: 8 },
      }),
    ).toBe(s);
    expect(
      criterionAt(s, { role: "absent", alt: 3, index: 0 }),
    ).toBeUndefined();
  });
  it("adds branches up to 4 a criterion and 16 queries, and removes down to 1", () => {
    let s = start();
    const m = { role: "match", index: 0 } as const;
    for (let i = 0; i < 5; i++) s = run(s, { do: "add_branch", ref: m });
    expect(s.match[0].any).toHaveLength(4);
    s = run(s, { do: "remove_branch", ref: { ...m, branch: 3 } });
    expect(s.match[0].any).toHaveLength(3);
    expect(
      reduceBuilder(schema, s, {
        do: "remove_branch",
        ref: { ...m, branch: 9 },
      }),
    ).toBe(s);
    expect(
      reduceBuilder(schema, s, {
        do: "remove_branch",
        ref: { role: "match", index: 8, branch: 0 },
      }),
    ).toBe(s);
    expect(
      reduceBuilder(schema, start(), {
        do: "remove_branch",
        ref: { ...m, branch: 0 },
      }).match[0].any,
    ).toHaveLength(1);
    // 16 queries over the whole criteria: no more of anything.
    let big = start();
    for (let i = 0; i < 5; i++) big = run(big, { do: "add_match" });
    for (const index of [0, 1, 2, 3])
      for (let i = 0; i < 3; i++)
        big = run(big, { do: "add_branch", ref: { role: "match", index } });
    expect(JSON.stringify(big).match(/"order"/g)!.length).toBe(16);
    expect(
      reduceBuilder(schema, big, {
        do: "add_branch",
        ref: { role: "match", index: 4 },
      }),
    ).toBe(big);
    expect(reduceBuilder(schema, big, { do: "add_alternative" })).toBe(big);
    expect(reduceBuilder(schema, big, { do: "add_absent", alt: 0 })).toBe(big);
    expect(reduceBuilder(schema, big, { do: "add_success", alt: 0 })).toBe(big);
    expect(reduceBuilder(schema, big, { do: "add_match" })).toBe(big);
    expect(
      reduceBuilder(schema, big, {
        do: "add_branch",
        ref: { role: "match", index: 9 },
      }),
    ).toBe(big);
  });
  it("makes names no other criterion has", () => {
    let s = run(
      start(),
      { do: "add_match" },
      { do: "add_match" },
      { do: "remove", ref: { role: "match", index: 1 } },
      { do: "add_match" },
    );
    expect(s.match.map((m) => m.name)).toEqual([
      "match_1",
      "match_3",
      "match_2",
    ]);
    s = run(s, { do: "add_success", alt: 0 }, { do: "add_absent", alt: 0 });
    expect(compile(s).ok && criteriaBounds(ok(s))).toBeNull();
  });
});

describe("the subject and its identity", () => {
  it("starts over for another subject, and keeps the state for the same one", () => {
    const s = full();
    expect(reduceBuilder(schema, s, { do: "subject", type: "Company" })).toBe(
      s,
    );
    const d = run(s, { do: "subject", type: "Deal" });
    expect(d.subject).toBe("Deal");
    expect(d.alternatives).toHaveLength(1);
  });
  it("takes an identifier of the subject, returns it first of the first match and drops it", () => {
    let s = run(
      start(),
      { do: "identity", prop: "domain" },
      { do: "add_branch", ref: { role: "match", index: 0 } },
    );
    expect(s.match[0].any.map((q) => q.extra)).toEqual([
      [{ at: 0, prop: "domain" }],
      [{ at: 0, prop: "domain" }],
    ]);
    const c = ok(s);
    expect(c.identity).toBe("domain");
    expect(c.match[0]!.any[0]!.columns[1]).toEqual({ at: 0, prop: "domain" });
    expect(reduceBuilder(schema, s, { do: "identity", prop: "domain" })).toBe(
      s,
    );
    expect(reduceBuilder(schema, s, { do: "identity", prop: "sector" })).toBe(
      s,
    );
    s = run(s, { do: "identity", prop: null });
    expect(s.identity).toBeNull();
    expect(s.match[0].any.map((q) => q.extra)).toEqual([[], []]);
    expect(reduceBuilder(schema, s, { do: "identity", prop: null })).toBe(s);
  });
  it("adds the column to a first match that lacks it", () => {
    const s = run(
      start(),
      { do: "add_match" },
      { do: "identity", prop: "domain" },
      { do: "remove", ref: { role: "match", index: 0 } },
    );
    expect(s.match[0].any[0].extra).toEqual([{ at: 0, prop: "domain" }]);
    // Removing a match with no identity set leaves the rest as they were.
    const none = run(
      start(),
      { do: "add_match" },
      { do: "remove", ref: { role: "match", index: 0 } },
    );
    expect(none.match[0].any[0].extra).toEqual([]);
  });
  it("refuses a branch where the layout has more than the identity's column", () => {
    const j = {
      ...JSON.parse(criteriaJson(ok(start()))),
    };
    j.match[0].any[0].return.rows.columns.push({ at: 0, prop: "sector" });
    const parsed = parseCriteria(JSON.stringify(j));
    if (!parsed.ok) throw new Error(parsed.error);
    const built = fromCriteria(parsed.value);
    if (!built.ok) throw new Error(built.error);
    expect(
      reduceBuilder(schema, built.value, {
        do: "add_branch",
        ref: { role: "match", index: 0 },
      }),
    ).toBe(built.value);
  });
});

describe("criteria into the builder", () => {
  const vc = () => {
    const raw = JSON.parse(
      JSON.stringify(JSON.parse(criteriaJson(ok(full())))),
    );
    return raw;
  };
  const read = (mutate: (j: any) => void) => {
    const j = vc();
    mutate(j);
    const p = parseCriteria(JSON.stringify(j));
    if (!p.ok) throw new Error(p.error);
    return fromCriteria(p.value);
  };
  it("takes back what it wrote", () => {
    const s = run(
      full(),
      { do: "identity", prop: "domain" },
      { do: "add_absent", alt: 0 },
      { do: "add_alternative" },
    );
    const back = fromCriteria(ok(s));
    expect(back).toEqual({ ok: true, value: s });
  });
  it("keeps the rank and drops it with its criterion", () => {
    const s = run(full(), { do: "add_absent", alt: 0 });
    const ranked: BuilderState = {
      ...s,
      rank: { criterion: "absent_1", col: 0, scale: "1" },
    };
    expect(fromCriteria(ok(ranked))).toEqual({ ok: true, value: ranked });
    expect(
      run(ranked, { do: "remove", ref: { role: "absent", alt: 0, index: 0 } })
        .rank,
    ).toBeNull();
    const m = run(
      { ...s, rank: { criterion: "match_2", col: 0, scale: "1" } },
      { do: "add_match" },
    );
    expect(
      run(m, { do: "remove", ref: { role: "match", index: 1 } }).rank,
    ).toBeNull();
    const a = run(
      { ...s, rank: { criterion: "absent_1", col: 0, scale: "1" } },
      { do: "add_alternative" },
      { do: "remove_alternative", alt: 0 },
    );
    expect(a.rank).toBeNull();
    expect(run(ranked, { do: "add_match" }).rank).toEqual(ranked.rank);
  });
  it("refuses criteria the builder doesn't write, with why", () => {
    expect(
      read(
        (j) =>
          (j.alternatives[0].anchor.decided.any[0].filters = [
            { at: 0, holds: "x" },
          ]),
      ),
    ).toEqual({ ok: false, error: "anchor_1 uses filters" } as any);
    const reason = (f: (j: any) => void) => {
      const r = read(f);
      return r.ok ? "" : r.error;
    };
    expect(
      reason(
        (j) =>
          (j.alternatives[0].anchor.decided.any[0].return.rows.columns[1] = {
            at: 1,
            expr: { diff: ["a", "b"] },
          }),
      ),
    ).toBe("anchor_1 has no date column");
    expect(
      reason(
        (j) =>
          (j.alternatives[0].anchor.decided.any[0].return.rows.order_by.prop =
            "other"),
      ),
    ).toBe("anchor_1 is not ordered by its date");
    expect(reason((j) => (j.alternatives[0].anchor.decided.date = 2))).toBe(
      "A date column is not the first column after the entity.",
    );
    expect(reason((j) => (j.alternatives[0].success.date = 2))).toBe(
      "A date column is not the first column after the entity.",
    );
    expect(reason((j) => (j.identity = "domain"))).toBe(
      "match_1 does not return the identity first",
    );
    expect(
      reason(
        (j) => (
          (j.identity = "domain"),
          j.match[0].any[0].return.rows.columns.push(
            { at: 0, prop: "sector" },
            { at: 0, prop: "domain" },
          )
        ),
      ),
    ).toBe("match_1 does not return the identity first");
    expect(
      reason(
        (j) =>
          (j.match[0].any[0].return.rows.columns[0] = { at: 0, prop: null }),
      ),
    ).toBe("");
    expect(
      reason(
        (j) =>
          (j.alternatives[0].absent = [
            { name: "gone", any: [{ ...j.match[0].any[0], filters: [1] }] },
          ]),
      ),
    ).toBe("gone uses filters");
    expect(
      reason(
        (j) =>
          (j.alternatives[0].success.any[0].return.rows.columns = [
            { at: 0, prop: null },
          ]),
      ),
    ).toBe("success_1 has no date column");
    expect(
      reason(
        (j) =>
          (j.alternatives[0].success.any = [
            j.alternatives[0].success.any[0],
            { ...j.match[0].any[0], filters: [1] },
          ]),
      ),
    ).toMatch(/uses filters/);
  });
  it("takes a name only of the shape the backend reads", () => {
    const raw = JSON.parse(criteriaJson(ok(start())));
    const parsed = parseCriteria(JSON.stringify(raw));
    if (!parsed.ok) throw new Error();
    const c: Criteria = {
      ...parsed.value,
      match: [{ ...parsed.value.match[0]!, name: "Bad Name" }],
    };
    expect(fromCriteria(c)).toEqual({
      ok: false,
      error: "Bad Name has no name",
    });
  });
});

describe("each alternative on its own", () => {
  it("edits the second alternative's anchor, absences and success, and no other", () => {
    const base = run(
      start(),
      { do: "add_alternative" },
      { do: "add_absent", alt: 1 },
      { do: "add_absent", alt: 1 },
      { do: "add_success", alt: 1 },
    );
    const step = {
      do: "add_step",
      via: "deal_for",
      dir: "in",
      to: "Deal",
    } as const;
    const s = run(
      base,
      { ...step, ref: { role: "anchor", alt: 1, branch: 0 } },
      { ...step, ref: { role: "absent", alt: 1, index: 1, branch: 0 } },
      {
        do: "add_step",
        ref: { role: "success", alt: 1, branch: 0 },
        via: "raised",
        dir: "out",
        to: "FundingRound",
      },
      { do: "add_branch", ref: { role: "absent", alt: 1, index: 0 } },
    );
    const alt = s.alternatives[1]!;
    expect(alt.anchor.any[0].steps).toHaveLength(1);
    expect(alt.absent[0]!.any).toHaveLength(2);
    expect(alt.absent[0]!.any[0].steps).toHaveLength(0);
    expect(alt.absent[1]!.any[0].steps).toHaveLength(1);
    expect(alt.success!.any[0].date).toEqual({ at: 1, prop: "announced_on" });
    expect(s.alternatives[0]!.anchor.any[0].steps).toHaveLength(0);
    expect(s.alternatives[0]!.success).toBeNull();
    expect(s.alternatives[0]!.absent).toEqual([]);
    expect(criteriaBounds(ok(s))).toBeNull();
    const kept = run(s, { do: "anchor_kind", alt: 1, kind: "known" });
    expect(kept.alternatives[0]!.kind).toBe("decided");
    expect(kept.alternatives[1]!.kind).toBe("known");
    const out = run(
      s,
      { do: "remove", ref: { role: "absent", alt: 1, index: 0 } },
      { do: "remove", ref: { role: "success", alt: 1 } },
    );
    expect(out.alternatives[1]!.absent).toHaveLength(1);
    expect(out.alternatives[1]!.success).toBeNull();
  });
  it("sets and removes a condition in the middle of a path of a second alternative", () => {
    const base = run(
      start(),
      { do: "add_alternative" },
      {
        do: "add_step",
        ref: { role: "anchor", alt: 1, branch: 0 },
        via: "deal_for",
        dir: "in",
        to: "Deal",
      },
    );
    const ref = {
      role: "anchor",
      alt: 1,
      branch: 0,
      step: 0,
      cond: 1,
    } as const;
    const add = (value: string) =>
      ({
        do: "add_condition",
        ref,
        condition: { prop: "status", op: "=", value },
      }) as const;
    const s = run(
      base,
      add("a"),
      add("b"),
      add("c"),
      {
        do: "set_condition",
        ref,
        condition: { prop: "status", op: "=", value: "z" },
      },
      { do: "remove_condition", ref: { ...ref, cond: 0 } },
    );
    expect(
      s.alternatives[1]!.anchor.any[0].steps[0]!.where.map(
        (w) => "value" in w && w.value,
      ),
    ).toEqual(["z", "c"]);
    const two = run(
      s,
      { do: "add_branch", ref: { role: "anchor", alt: 1 } },
      {
        do: "add_step",
        ref: { role: "anchor", alt: 1, branch: 1 },
        via: "deal_for",
        dir: "in",
        to: "Deal",
      },
    );
    const set = run(two, {
      do: "set_condition",
      ref: { role: "anchor", alt: 1, branch: 1, step: 0, cond: 0 },
      condition: { prop: "x", op: "=", value: 1 },
    });
    expect(set).toBe(two);
    const start0 = run(
      two,
      {
        do: "add_condition",
        ref: { role: "anchor", alt: 1, branch: 1, step: -1, cond: 0 },
        condition: { prop: "x", op: "=", value: 1 },
      },
      {
        do: "add_condition",
        ref: { role: "anchor", alt: 1, branch: 1, step: -1, cond: 0 },
        condition: { prop: "y", op: "=", value: 2 },
      },
      {
        do: "set_condition",
        ref: { role: "anchor", alt: 1, branch: 1, step: -1, cond: 1 },
        condition: { prop: "y", op: "=", value: 3 },
      },
    );
    expect(
      start0.alternatives[1]!.anchor.any[1].where.map(
        (w) => "value" in w && w.value,
      ),
    ).toEqual([1, 3]);
    expect(start0.alternatives[1]!.anchor.any[0].where).toEqual([]);
  });
  it("adds a branch to the first match only with the identity, and not to the others", () => {
    const s = run(
      start(),
      { do: "identity", prop: "domain" },
      { do: "add_match" },
      { do: "add_branch", ref: { role: "match", index: 1 } },
      { do: "add_branch", ref: { role: "anchor", alt: 0 } },
    );
    expect(s.match[1]!.any.map((q) => q.extra)).toEqual([[], []]);
    expect(s.alternatives[0]!.anchor.any).toHaveLength(2);
    expect(s.alternatives[0]!.anchor.any[1].date).toEqual({
      at: 0,
      prop: "first_seen_on",
    });
    const dropped = run(s, {
      do: "remove_branch",
      ref: { role: "match", index: 1, branch: 0 },
    });
    expect(dropped.match[1]!.any).toHaveLength(1);
  });
});
