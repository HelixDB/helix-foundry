import { describe, expect, it } from "vitest";
import {
  nudgeLater,
  nudgeShown,
  nudgeText,
  newCount,
  parseNudgeState,
} from "../../src/web/areas/decisions/nudge-model";
import type { Summary } from "../../src/web/areas/decisions/model";

const sum = (
  ontologyId: string,
  counts: [string, string, number][],
): Summary => ({
  ontologyId,
  running: false,
  counts: counts.map(([kind, tab, n]) => ({
    kind,
    tab,
    open: n + 1,
    new: n,
  })) as Summary["counts"],
});

describe("the stored nudge state", () => {
  it("reads what was stored, and nothing else", () => {
    expect(parseNudgeState('{"o1":{"seen":4}}')).toEqual({ o1: { seen: 4 } });
    expect(
      parseNudgeState('{"o1":{"seen":"x"},"o2":null,"o3":{"seen":2}}'),
    ).toEqual({ o3: { seen: 2 } });
    expect(parseNudgeState("oops")).toEqual({});
    expect(parseNudgeState("[]")).toEqual({});
    expect(parseNudgeState("null")).toEqual({});
  });
});

describe("what is new", () => {
  const s = sum("o1", [
    ["decision", "decisions", 3],
    ["lead", "leads", 2],
    ["insight", "health", 9],
  ]);
  it("counts Decisions and Leads, not Data health", () => {
    expect(newCount(s)).toBe(5);
    expect(newCount(s, "health")).toBe(9);
    expect(newCount(s, "leads")).toBe(2);
  });
  it("says it in words", () => {
    expect(nudgeText(s)).toBe("3 new decisions and 2 new leads");
    expect(nudgeText(sum("o", [["decision", "decisions", 1]]))).toBe(
      "1 new decision",
    );
    expect(nudgeText(sum("o", [["lead", "leads", 1]]))).toBe("1 new lead");
    expect(nudgeText(sum("o", []))).toBe("");
  });
});

describe("which ontology the nudge points at", () => {
  const a = sum("a", [["lead", "leads", 2]]),
    b = sum("b", [["decision", "decisions", 4]]);
  it("is the one with the most new, none when nothing is", () => {
    expect(nudgeShown({}, [a, b])?.ontologyId).toBe("b");
    expect(nudgeShown({}, [])).toBeUndefined();
    expect(
      nudgeShown({}, [sum("c", [["insight", "health", 5]])]),
    ).toBeUndefined();
  });
  it("hides what Later saw until it grows by a quarter and at least one", () => {
    const later = nudgeLater({}, b);
    expect(later).toEqual({ b: { seen: 4 } });
    expect(nudgeShown(later, [b])).toBeUndefined();
    expect(nudgeShown(later, [a, b])?.ontologyId).toBe("a");
    expect(
      nudgeShown(later, [sum("b", [["decision", "decisions", 5]])])?.ontologyId,
    ).toBe("b");
    expect(
      nudgeShown({ b: { seen: 1 } }, [sum("b", [["decision", "decisions", 2]])])
        ?.ontologyId,
    ).toBe("b");
    expect(
      nudgeShown({ b: { seen: 1 } }, [
        sum("b", [["decision", "decisions", 1]]),
      ]),
    ).toBeUndefined();
  });
});
