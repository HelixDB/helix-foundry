import { describe, expect, it } from "vitest";
import { nextPlanted } from "../stack/findings-variants";

// The recorder's choice of the planted variant to confirm from a hunt's pending list.

const crit = (...values: string[]) =>
  JSON.stringify({ match: [{ sector: values }] });
const v7 = (fp: string, ...values: string[]) => ({
  variant: fp,
  baseRev: 1,
  criteriaJson: crit("devtools", ...values),
});
const v6 = (fp: string) => ({
  variant: fp,
  baseRev: 1,
  criteriaJson: JSON.stringify({ alts: [{ via: "founded" }] }),
});

describe("nextPlanted", () => {
  // the VC model recording that died: the hunter kept two synonym suggestions, one wider than the other, over two passes
  it("names one suggestion for a planted change, not each that carries it", () => {
    const pending = [
      v7("a", "Developer Tools"),
      v7("b", "developer tools", "Developer Tools"),
    ];
    expect(nextPlanted(pending, crit("devtools"), [])).toEqual({
      id: "V7",
      variant: pending[0],
    });
  });
  it("takes the variants in the order the hunter proposed them", () => {
    const pending = [v6("p"), v7("a", "Developer Tools")];
    expect(nextPlanted(pending, crit("devtools"), [])).toEqual({
      id: "V6",
      variant: pending[0],
    });
    expect(nextPlanted(pending, crit("devtools"), ["V6"])).toEqual({
      id: "V7",
      variant: pending[1],
    });
  });
  it("takes the others once their change is not in the criteria and the first is confirmed", () => {
    const pending = [v7("a", "Developer Tools"), v6("p")];
    expect(nextPlanted(pending, crit("devtools"), ["V7"])?.id).toBe("V6");
  });
  it("does not take a change the criteria hold: the suggestions of a confirmed revision carry it", () => {
    const now = crit("devtools", "Developer Tools");
    const pending = [v7("a", "Developer Tools"), v6("p")];
    expect(nextPlanted(pending, now, [])).toEqual({
      id: "V6",
      variant: pending[1],
    });
    expect(nextPlanted([v7("a", "Developer Tools")], now, [])).toBeUndefined();
  });
  it("answers nothing for no suggestion or for suggestions of no planted change", () => {
    expect(nextPlanted([], crit("devtools"), [])).toBeUndefined();
    expect(
      nextPlanted(
        [{ variant: "x", baseRev: 1, criteriaJson: crit("devtools", "ai") }],
        crit("devtools"),
        [],
      ),
    ).toBeUndefined();
  });
});
