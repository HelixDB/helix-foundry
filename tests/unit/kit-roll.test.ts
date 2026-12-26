import { describe, expect, it } from "vitest";
import { rollPlan, rollsUp } from "@/web/kit/roll";

describe("rollPlan", () => {
  it("draws the first value in place", () => {
    expect(rollPlan(null, "12")).toEqual({
      slots: [
        { key: 1, char: "1", move: "still" },
        { key: 0, char: "2", move: "still" },
      ],
      gone: [],
    });
  });

  it("rolls only the digits that changed, keyed from the right", () => {
    expect(rollPlan("129", "139").slots).toEqual([
      { key: 2, char: "1", move: "still" },
      { key: 1, char: "3", move: "roll", was: "2" },
      { key: 0, char: "9", move: "still" },
    ]);
  });

  it("grows a new digit in and rolls the units", () => {
    expect(rollPlan("9", "10")).toEqual({
      slots: [
        { key: 1, char: "1", move: "enter" },
        { key: 0, char: "0", move: "roll", was: "9" },
      ],
      gone: [],
    });
  });

  it("drops the places a shorter number lacks", () => {
    const plan = rollPlan("1,000", "999");
    expect(plan.gone).toEqual([4, 3]);
    expect(plan.slots.map((s) => s.move)).toEqual(["roll", "roll", "roll"]);
  });

  it("keeps a prefix in its own slot, and replaces a glyph that changes kind", () => {
    expect(rollPlan("$9.99", "$10.00").slots).toEqual([
      { key: -1, char: "$", move: "still" },
      { key: 4, char: "1", move: "enter" },
      { key: 3, char: "0", move: "roll", was: "9" },
      { key: 2, char: ".", move: "still" },
      { key: 1, char: "0", move: "roll", was: "9" },
      { key: 0, char: "0", move: "roll", was: "9" },
    ]);
    expect(rollPlan("—", "$0.17")).toEqual({
      slots: [
        { key: -1, char: "$", move: "enter", was: "—" },
        { key: 3, char: "0", move: "enter" },
        { key: 2, char: ".", move: "enter" },
        { key: 1, char: "1", move: "enter" },
        { key: 0, char: "7", move: "enter" },
      ],
      gone: [],
    });
    expect(rollPlan("12", "-12")).toEqual({
      slots: [
        { key: -1, char: "-", move: "enter" },
        { key: 1, char: "1", move: "still" },
        { key: 0, char: "2", move: "still" },
      ],
      gone: [],
    });
  });

  it("moves nothing when the text is the same", () => {
    expect(rollPlan("42", "42").slots.every((s) => s.move === "still")).toBe(
      true,
    );
  });
});

describe("rollsUp", () => {
  it("rolls up when the number grew and down when it shrank", () => {
    expect(rollsUp("9", "10")).toBe(true);
    expect(rollsUp("1,280", "999")).toBe(false);
    expect(rollsUp("$0.17", "$0.17")).toBe(true);
  });

  it("rolls up for text that isn't one number", () => {
    expect(rollsUp("—", "$0.17")).toBe(true);
    expect(rollsUp("1.2.3", "1.2.4")).toBe(true);
  });
});
