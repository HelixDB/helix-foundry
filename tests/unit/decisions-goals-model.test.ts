import { describe, expect, it } from "vitest";
import {
  GOAL_LIMITS,
  canAuthorGoals,
  compileMetric,
  goalLimits,
  goalText,
  numberProps,
  prefills,
  targetWords,
} from "../../src/web/areas/decisions/goals-model";

describe("who writes goals and how many", () => {
  it("is owners and admins, never a grantee", () => {
    expect(canAuthorGoals("owner", false)).toBe(true);
    expect(canAuthorGoals("admin", false)).toBe(true);
    expect(canAuthorGoals("member", false)).toBe(false);
    expect(canAuthorGoals("owner", true)).toBe(false);
  });
  it("counts active goals against 10 and hunts among them", () => {
    const g = (archived: boolean, kind: "hunt" | "metric") => ({
      archived,
      kind,
    });
    expect(goalLimits([])).toEqual({ active: 0, hunts: 0, canAdd: true });
    expect(
      goalLimits([g(true, "hunt"), g(false, "hunt"), g(false, "metric")]),
    ).toEqual({ active: 2, hunts: 1, canAdd: true });
    expect(
      goalLimits(
        Array.from({ length: GOAL_LIMITS.active }, () => g(false, "metric")),
      ).canAdd,
    ).toBe(false);
  });
  it("takes goal text of 1 to 1,000 characters", () => {
    expect(goalText("  Find passes  ")).toEqual({
      ok: true,
      text: "Find passes",
    });
    expect(goalText("   ")).toMatchObject({ ok: false });
    expect(goalText("x".repeat(1001))).toMatchObject({
      ok: false,
      error: expect.stringMatching(/1000/),
    });
    expect(goalText("x".repeat(1000)).ok).toBe(true);
  });
  it("offers prefills, never empty ones, each cut to the limit", () => {
    expect(prefills({})).toEqual([]);
    expect(
      prefills({
        research: " We back devtools. ",
        goal: "",
        questions: ["Q1", " "],
      }),
    ).toEqual([
      { label: "From your company research", text: "We back devtools." },
      { label: "A question this ontology answers", text: "Q1" },
    ]);
    expect(prefills({ goal: "x".repeat(1200) })[0]!.text).toHaveLength(1000);
  });
});

describe("the metric builder", () => {
  const count = {
    subject: "Deal",
    where: [],
    measure: { kind: "count" as const },
    target: null,
  };
  it("writes a count's query and pointer", () => {
    expect(compileMetric(count)).toEqual({
      ok: true,
      value: {
        queryJson:
          '{"start":{"type":"Deal","where":[]},"steps":[],"return":{"count":{}}}',
        pointer: "/count",
      },
    });
  });
  it("writes an aggregate with conditions and a target", () => {
    const r = compileMetric({
      subject: "Deal",
      where: [
        { prop: "status", op: "=", value: "won" },
        { prop: "closed_on", op: "not_null" },
      ],
      measure: { kind: "aggregate", fn: "sum", prop: "amount" },
      target: { value: "1250.5", direction: "increase", by: "2026-12-31" },
    });
    expect(r.ok && JSON.parse(r.value.queryJson)).toEqual({
      start: {
        type: "Deal",
        where: [
          { prop: "status", op: "=", value: "won" },
          { prop: "closed_on", op: "not_null" },
        ],
      },
      steps: [],
      return: { aggregate: { fn: "sum", at: 0, prop: "amount" } },
    });
    expect(r.ok && r.value.pointer).toBe("/value");
    expect(r.ok && r.value.target).toEqual({
      value: "1250.5",
      direction: "FOUNDRY_GOAL_DIRECTION_INCREASE",
      by: "2026-12-31",
    });
  });
  it("takes a target with no date", () => {
    const r = compileMetric({
      ...count,
      target: { value: "10", direction: "hold", by: "" },
    });
    expect(r.ok && r.value.target).toEqual({
      value: "10",
      direction: "FOUNDRY_GOAL_DIRECTION_HOLD",
    });
  });
  it("says what is wrong", () => {
    expect(compileMetric({ ...count, subject: "" })).toEqual({
      ok: false,
      error: "Choose what to measure.",
    });
    expect(
      compileMetric({ ...count, where: [{ prop: "", op: "is_null" }] }),
    ).toMatchObject({ ok: false });
    expect(
      compileMetric({
        ...count,
        measure: { kind: "aggregate", fn: "avg", prop: "" },
      }),
    ).toEqual({ ok: false, error: "Choose a property to add up." });
    expect(
      compileMetric({
        ...count,
        target: { value: "lots", direction: "hold", by: "" },
      }),
    ).toMatchObject({ ok: false, error: expect.stringMatching(/number/) });
    expect(
      compileMetric({
        ...count,
        target: { value: "5", direction: "hold", by: "2026-02-30" },
      }),
    ).toMatchObject({ ok: false, error: expect.stringMatching(/day/) });
    expect(
      compileMetric({
        ...count,
        target: { value: "5", direction: "hold", by: "soon" },
      }),
    ).toMatchObject({ ok: false });
  });
  it("offers number props and words a target", () => {
    expect(
      numberProps(
        new Map([
          ["a", "number"],
          ["b", "text"],
        ]),
      ),
    ).toEqual(["a"]);
    expect(
      targetWords({ value: "10", direction: "decrease", by: "2027-01-01" }),
    ).toBe("Decrease to 10 by 2027-01-01");
    expect(targetWords({ value: "10", direction: "increase" })).toBe(
      "Increase to 10",
    );
    expect(targetWords({ value: "10", direction: "hold" })).toBe("Hold at 10");
  });
});
