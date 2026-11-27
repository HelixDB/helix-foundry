import { readFileSync } from "node:fs";
import { describe, expect, it } from "vitest";
import {
  CRITERIA_LIMITS,
  criteriaBounds,
  criteriaJson,
  criterionLines,
  dropCriterion,
  editValue,
  parseCriteria,
  queryCount,
  valueSlots,
  type Criteria,
} from "../../src/web/areas/decisions/hunt-criteria";

// The VC eval fixture's confirmed criteria: valid for the backend's ParseCriteria.
const VC = readFileSync("tests/findings/vc/hunt.json", "utf8");
const vc = (): Criteria => {
  const r = parseCriteria(VC);
  if (!r.ok) throw new Error(r.error);
  return r.value;
};
const json = () => JSON.parse(VC);
const refused = (mutate: (j: any) => void) => {
  const j = json();
  mutate(j);
  const r = parseCriteria(JSON.stringify(j));
  if (r.ok) throw new Error("read");
  return r.error;
};

describe("parseCriteria", () => {
  it("reads the VC hunt and writes it back as the backend reads it", () => {
    const c = vc();
    expect(c.subject).toBe("Company");
    expect(c.identity).toBe("domain");
    expect(c.match.map((m) => m.name)).toEqual(["thesis_sector", "seed_eu"]);
    expect(
      c.alternatives.map((a) => [a.name, a.anchor.kind, a.anchor.date]),
    ).toEqual([
      ["passed", "decided", 1],
      ["known", "known", 1],
    ]);
    expect(c.alternatives[0]!.absent.map((x) => x.name)).toEqual([
      "no_investment",
    ]);
    expect(c.alternatives[1]!.success?.criterion.name).toBe(
      "later_round_known",
    );
    expect(queryCount(c)).toBe(13);
    const again = parseCriteria(criteriaJson(c));
    expect(again).toEqual({ ok: true, value: c });
    // The backend's wire shape, key for key.
    expect(JSON.parse(criteriaJson(c))).toEqual(json());
  });

  it("lists criteria with their roles in reading order", () => {
    expect(
      criterionLines(vc()).map((l) => `${l.role}:${l.criterion.name}`),
    ).toEqual([
      "match:thesis_sector",
      "match:seed_eu",
      "anchor:passed_deal",
      "absent:no_investment",
      "success:later_round",
      "anchor:crm_record",
      "absent:no_decision",
      "absent:no_recent_activity",
      "success:later_round_known",
    ]);
  });

  it("keeps an alternative without a success, a rank, an expression column and filters", () => {
    const j = json();
    j.alternatives[0].success = null;
    j.rank = { criterion: "later_round_known", col: 3, scale: "1000000" };
    j.match[0].any[0].return.rows.columns.push({
      at: 0,
      expr: { days_between: ["a", "b"] },
    });
    j.match[0].any[0].filters = [{ at: 0, holds: "flag" }];
    delete j.identity;
    const r = parseCriteria(JSON.stringify(j));
    expect(r.ok && r.value.alternatives[0]!.success).toBeNull();
    expect(r.ok && r.value.rank).toEqual(j.rank);
    expect(r.ok && r.value.identity).toBeNull();
    expect(r.ok && JSON.parse(criteriaJson(r.value))).toEqual(j);
    j.alternatives[0].absent = null;
    expect(parseCriteria(JSON.stringify(j)).ok).toBe(true);
    j.match[0].any[0].steps = null;
    j.match[0].any[0].filters = null;
    expect(parseCriteria(JSON.stringify(j)).ok).toBe(true);
  });

  it("refuses what is not JSON or not an object", () => {
    expect(parseCriteria("{")).toEqual({
      ok: false,
      error: "criteria are not JSON",
    });
    expect(parseCriteria("[]")).toEqual({
      ok: false,
      error: "criteria is not an object",
    });
    expect(parseCriteria('{"subject":1}')).toMatchObject({ ok: false });
  });

  it("refuses unknown fields, wrong kinds and a missing date, as ParseCriteria does", () => {
    expect(refused((j) => (j.extra = 1))).toBe(
      'criteria: unknown field "extra"',
    );
    expect(refused((j) => (j.subject = 3))).toBe("subject is not text");
    expect(refused((j) => (j.identity = 3))).toBe("identity is not text");
    expect(refused((j) => (j.match = {}))).toBe("match is not a list");
    expect(
      refused((j) => (j.alternatives[0].anchor = { decided: {}, known: {} })),
    ).toBe(
      'alternative "passed": an anchor is exactly one of decided and known',
    );
    expect(refused((j) => (j.alternatives[0].anchor = {}))).toBe(
      'alternative "passed": an anchor is exactly one of decided and known',
    );
    expect(refused((j) => (j.alternatives[0].anchor = { other: {} }))).toBe(
      'alternative "passed" anchor: unknown field "other"',
    );
    expect(refused((j) => delete j.alternatives[0].anchor.decided.date)).toBe(
      'criterion "passed_deal": a date column is required',
    );
    expect(refused((j) => (j.match[0].date = 1))).toBe(
      'criterion "thesis_sector": a date column is not allowed',
    );
    expect(refused((j) => (j.alternatives[0].anchor.decided.date = -1))).toBe(
      'criterion "passed_deal" date is not a position',
    );
    expect(refused((j) => (j.alternatives[0].anchor.decided.date = 1.5))).toBe(
      'criterion "passed_deal" date is not a position',
    );
    expect(refused((j) => (j.alternatives[0].name = 3))).toBe(
      "alternative name is not text",
    );
    expect(refused((j) => (j.match[0].name = 3))).toBe(
      "criterion name is not text",
    );
    expect(
      refused((j) => (j.rank = { criterion: "nope", col: 1, scale: "1" })),
    ).toBe('rank names "nope", which is no criterion');
    expect(refused((j) => (j.rank = { criterion: 1 }))).toBe(
      "rank criterion is not text",
    );
    expect(
      refused((j) => (j.rank = { criterion: "seed_eu", col: "x", scale: "1" })),
    ).toBe("rank column is not a position");
    expect(
      refused((j) => (j.rank = { criterion: "seed_eu", col: 1, scale: 1 })),
    ).toBe("rank scale is not text");
    expect(
      refused(
        (j) => (j.rank = { criterion: "seed_eu", col: 1, scale: "1", x: 1 }),
      ),
    ).toBe('rank: unknown field "x"');
    expect(refused((j) => (j.alternatives[0].absent = 4))).toBe(
      "absent is not a list",
    );
    expect(refused((j) => (j.match[0].any = 4))).toBe(
      'criterion "thesis_sector" queries is not a list',
    );
  });

  it("refuses queries the criteria's closed shape leaves out", () => {
    const q = (j: any) => j.match[0].any[0];
    expect(refused((j) => (q(j).start.type = "Deal"))).toBe(
      'query starts at "Deal", not the subject "Company"',
    );
    expect(refused((j) => (q(j).start.ids = ["a"]))).toBe(
      "start ids is set: a hunt names its subjects itself",
    );
    expect(refused((j) => (q(j).start.keys = ["a"]))).toMatch(
      /start keys is set/,
    );
    expect(refused((j) => (q(j).start.text = "a"))).toMatch(
      /start text is set/,
    );
    expect(refused((j) => (q(j).return = {}))).toBe(
      "query does not return rows",
    );
    expect(refused((j) => (q(j).return = { count: {} }))).toBe(
      'query return: unknown field "count"',
    );
    expect(refused((j) => (q(j).return.rows.columns = []))).toBe(
      "query returns 0 columns; 1 to 20",
    );
    expect(
      refused(
        (j) =>
          (q(j).return.rows.columns = Array(21).fill({ at: 0, prop: null })),
      ),
    ).toBe("query returns 21 columns; 1 to 20");
    expect(
      refused((j) => (q(j).return.rows.columns[0] = { at: 0, prop: "name" })),
    ).toBe("column 0 is not the subject's entity (position 0)");
    expect(
      refused((j) => (q(j).return.rows.columns[0] = { at: 1, prop: null })),
    ).toBe("column 0 is not the subject's entity (position 0)");
    expect(
      refused(
        (j) =>
          (q(j).return.rows.columns[0] = { at: 0, expr: { diff: ["a", "b"] } }),
      ),
    ).toBe("column 0 is not the subject's entity (position 0)");
    expect(refused((j) => (q(j).return.rows.columns[1].prop = 4))).toBe(
      "column prop is not text",
    );
    expect(refused((j) => (q(j).return.rows.columns[1].at = "x"))).toBe(
      "column position is not a position",
    );
    expect(refused((j) => (q(j).return.rows.limit = 4))).toBe(
      "limit is not 1 to 3",
    );
    expect(refused((j) => (q(j).return.rows.limit = 0))).toBe(
      "limit is not 1 to 3",
    );
    expect(refused((j) => (q(j).return.rows.limit = 1.5))).toBe(
      "limit is not 1 to 3",
    );
    expect(refused((j) => delete q(j).return.rows.limit)).toBe(
      "limit is not 1 to 3",
    );
    expect(refused((j) => (q(j).return.rows.offset = 5))).toBe(
      "query sets an offset",
    );
    expect(refused((j) => delete q(j).return.rows.order_by)).toBe(
      "query is not ordered",
    );
    expect(refused((j) => (q(j).return.rows.order_by.desc = false))).toBe(
      "query is not ordered by a property, latest first",
    );
    expect(refused((j) => delete q(j).return.rows.order_by.prop)).toBe(
      "query is not ordered by a property, latest first",
    );
    expect(
      refused(
        (j) => (q(j).steps = Array(9).fill({ via: "a", dir: "out", to: "B" })),
      ),
    ).toBe("query has 9 steps; at most 8");
    expect(refused((j) => (j.match[1].any[0].steps[0].dir = "up"))).toBe(
      "step direction is out or in",
    );
    expect(refused((j) => (j.match[1].any[0].steps[0].via = 3))).toBe(
      "step link is not text",
    );
    expect(refused((j) => (j.match[1].any[0].steps[0].to = 3))).toBe(
      "step type is not text",
    );
    expect(refused((j) => (q(j).filters = 3))).toBe("filters is not a list");
    expect(
      refused((j) => (q(j).return.rows.columns[1].expr = { diff: ["a"] })),
    ).toBe("column expr is one of two props");
    expect(
      refused(
        (j) =>
          (q(j).return.rows.columns[1].expr = {
            diff: ["a", "b"],
            ratio: ["a", "b"],
          }),
      ),
    ).toBe("column expr is one of two props");
    expect(refused((j) => (q(j).return.rows.columns[1].expr = {}))).toBe(
      "column expr is not a list",
    );
    expect(
      refused((j) => (q(j).return.rows.columns[1].expr = { diff: [1, "b"] })),
    ).toBe("expr prop is not text");
    expect(
      refused((j) => (q(j).return.rows.columns[1].expr = { diff: ["a", 2] })),
    ).toBe("expr prop is not text");
  });

  it("refuses conditions that are not tests of one value", () => {
    const w = (j: any) => j.match[0].any[0].start.where;
    expect(refused((j) => (w(j)[0].op = "like"))).toBe(
      "condition on sector: unknown test",
    );
    expect(refused((j) => (w(j)[0].op = 4))).toBe(
      "condition on sector: unknown test",
    );
    expect(refused((j) => delete w(j)[0].value)).toBe(
      "condition on sector: a value is text, a number or yes/no",
    );
    expect(refused((j) => (w(j)[0].value = null))).toBe(
      "condition on sector: a value is text, a number or yes/no",
    );
    expect(refused((j) => (w(j)[0].value = {}))).toBe(
      "condition on sector: a value is text, a number or yes/no",
    );
    expect(refused((j) => (w(j)[0].prop = 1))).toBe(
      "condition prop is not text",
    );
    expect(
      refused((j) => (w(j)[0] = { prop: "a", op: "is_null", value: 1 })),
    ).toBe("a is_null value is set: a hunt names its subjects itself");
    expect(refused((j) => (w(j)[0].extra = 1))).toBe(
      'condition: unknown field "extra"',
    );
    expect(refused((j) => (j.match[0].any[0].start.where = 3))).toBe(
      "start where is not a list",
    );
    const ok = (mutate: (j: any) => void) => {
      const j = json();
      mutate(j);
      return parseCriteria(JSON.stringify(j));
    };
    expect(ok((j) => (w(j)[0] = { prop: "a", op: "not_null" })).ok).toBe(true);
    expect(ok((j) => (w(j)[0] = { prop: "a", op: "=", value: true })).ok).toBe(
      true,
    );
    expect(ok((j) => (w(j)[0] = { prop: "a", op: ">", value: 4 })).ok).toBe(
      true,
    );
    expect(ok((j) => delete j.match[0].any[0].start.where).ok).toBe(true);
  });
});

describe("criteriaBounds", () => {
  const base = (): Criteria => vc();
  it("holds the VC hunt in bounds", () => {
    expect(criteriaBounds(base())).toBeNull();
    expect(CRITERIA_LIMITS.queries).toBe(16);
  });
  it("names each bound it refuses", () => {
    const err = (f: (c: Criteria) => void) => {
      const c = base();
      f(c);
      return criteriaBounds(c);
    };
    expect(err((c) => (c.subject = ""))).toBe("criteria need a subject type");
    expect(err((c) => (c.match = []))).toBe(
      "criteria need 1 to 6 match criteria, not 0",
    );
    expect(err((c) => (c.match = Array(7).fill(c.match[0])))).toBe(
      "criteria need 1 to 6 match criteria, not 7",
    );
    expect(err((c) => (c.alternatives = []))).toBe(
      "criteria need 1 to 3 alternatives, not 0",
    );
    expect(
      err((c) => (c.alternatives = Array(4).fill(c.alternatives[0]))),
    ).toBe("criteria need 1 to 3 alternatives, not 4");
    expect(err((c) => (c.match[0]!.name = "Bad Name"))).toBe(
      'criterion name "Bad Name" is not [a-z0-9_]{1,32}',
    );
    expect(err((c) => (c.match[0]!.name = "seed_eu"))).toBe(
      'criterion name "seed_eu" is used twice',
    );
    expect(err((c) => (c.match[0]!.any = []))).toBe(
      'criterion "thesis_sector" has 1 to 4 queries, not 0',
    );
    expect(
      err((c) => (c.match[0]!.any = Array(5).fill(c.match[0]!.any[0]))),
    ).toBe('criterion "thesis_sector" has 1 to 4 queries, not 5');
    expect(err((c) => (c.alternatives[0]!.name = "Bad"))).toBe(
      'alternative name "Bad" is not [a-z0-9_]{1,32}',
    );
    expect(
      err((c) =>
        c.alternatives[0]!.absent.push(
          { ...c.alternatives[0]!.absent[0]!, name: "a2" },
          { ...c.alternatives[0]!.absent[0]!, name: "a3" },
        ),
      ),
    ).toBe('alternative "passed" has 3 absences; at most 2');
    expect(
      err((c) => {
        const q = c.match[0]!.any[0]!;
        c.match[0]!.any = [q, q, q, q];
        c.match[1]!.any = [q, q, q, q];
        c.alternatives[0]!.anchor.criterion.any = [q, q, q, q];
      }),
    ).toBe("criteria hold 20 queries; at most 16");
    expect(err((c) => (c.rank = { criterion: "x", col: 1, scale: "1" }))).toBe(
      'rank names "x", which is no criterion',
    );
  });
});

describe("values", () => {
  it("lists every condition value in reading order, and none for is_null", () => {
    const slots = valueSlots(vc());
    expect(
      slots.slice(0, 3).map((s) => [s.criterion, s.prop, s.op, s.value]),
    ).toEqual([
      ["thesis_sector", "sector", "contains", "devtools"],
      ["thesis_sector", "sector", "contains", "dev tools"],
      ["seed_eu", "stage_at_decision", "=", "seed"],
    ]);
    expect(slots.find((s) => s.prop === "decided_on")).toBeUndefined();
    expect(slots.find((s) => s.prop === "amount")).toMatchObject({
      step: 0,
      cond: 0,
      op: ">=",
      value: 5000000,
    });
    expect(slots.find((s) => s.prop === "press_round_usd")).toMatchObject({
      step: -1,
      query: 2,
    });
  });

  it("edits one value, keeping the kind it had", () => {
    const c = vc();
    const text = valueSlots(c).find((s) => s.prop === "sector")!;
    const edited = editValue(c, text, "  Developer Tools ");
    expect(edited.ok && valueSlots(edited.value)[0]!.value).toBe(
      "Developer Tools",
    );
    // The original is untouched, and nothing else changed.
    expect(valueSlots(c)[0]!.value).toBe("devtools");
    // Only that value moved: writing the old one back gives the criteria as they were.
    const back = edited.ok && editValue(edited.value, text, "devtools");
    expect(back && back.ok && criteriaJson(back.value)).toBe(criteriaJson(c));
    const num = valueSlots(c).find((s) => s.prop === "amount")!;
    const n = editValue(c, num, "7500000");
    expect(
      n.ok && valueSlots(n.value).find((s) => s.prop === "amount")!.value,
    ).toBe(7500000);
    expect(editValue(c, num, "lots")).toEqual({
      ok: false,
      error: "A number is needed here.",
    });
    expect(editValue(c, num, " ")).toEqual({
      ok: false,
      error: "A number is needed here.",
    });
    expect(editValue(c, text, " ").ok).toBe(false);
    expect(editValue(c, text, "x".repeat(257))).toMatchObject({ ok: false });
  });

  it("edits a yes/no value, and refuses a slot that is no value", () => {
    const j = json();
    j.match[0].any[0].start.where[0] = { prop: "active", op: "=", value: true };
    const c = parseCriteria(JSON.stringify(j));
    if (!c.ok) throw new Error(c.error);
    const slot = valueSlots(c.value)[0]!;
    const no = editValue(c.value, slot, "false");
    expect(no.ok && valueSlots(no.value)[0]!.value).toBe(false);
    expect(editValue(c.value, slot, "maybe")).toEqual({
      ok: false,
      error: "Yes or no is needed here.",
    });
    const none = { criterion: "nope", query: 0, step: -1, cond: 0 };
    expect(editValue(c.value, none, "x")).toEqual({
      ok: false,
      error: "no such value",
    });
    expect(editValue(c.value, { ...slot, query: 9 }, "x").ok).toBe(false);
    expect(editValue(c.value, { ...slot, step: 4 }, "x").ok).toBe(false);
    expect(editValue(c.value, { ...slot, cond: 9 }, "x").ok).toBe(false);
    const nulls = vc();
    const dec = nulls.alternatives[1]!.absent[0]!;
    expect(
      editValue(nulls, { criterion: dec.name, query: 0, step: 0, cond: 0 }, "x")
        .ok,
    ).toBe(false);
  });
});

describe("dropCriterion", () => {
  it("deletes a match, an absence or a success, and nothing else", () => {
    const c = vc();
    expect(dropCriterion(c, "seed_eu")!.match.map((m) => m.name)).toEqual([
      "thesis_sector",
    ]);
    expect(
      dropCriterion(c, "no_recent_activity")!.alternatives[1]!.absent.map(
        (x) => x.name,
      ),
    ).toEqual(["no_decision"]);
    const noSuccess = dropCriterion(c, "later_round")!;
    expect(noSuccess.alternatives[0]!.success).toBeNull();
    expect(noSuccess.alternatives[1]!.success?.criterion.name).toBe(
      "later_round_known",
    );
    expect(criteriaBounds(noSuccess)).toBeNull();
  });
  it("keeps anchors, the last match and unknown names", () => {
    const c = vc();
    expect(dropCriterion(c, "passed_deal")).toBeUndefined();
    expect(dropCriterion(c, "nope")).toBeUndefined();
    const one = dropCriterion(c, "seed_eu")!;
    expect(dropCriterion(one, "thesis_sector")).toBeUndefined();
  });
  it("clears a rank on the deleted criterion and keeps another", () => {
    const c = { ...vc(), rank: { criterion: "seed_eu", col: 0, scale: "1" } };
    expect(dropCriterion(c, "seed_eu")!.rank).toBeNull();
    expect(dropCriterion(c, "thesis_sector")!.rank).toEqual(c.rank);
  });
});
