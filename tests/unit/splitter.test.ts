import { describe, expect, it } from "vitest";
import {
  clampSplit,
  splitterBounds,
  splitterKey,
  splitterLimit,
} from "@/web/kit/Splitter";

// The kit's Splitter: its bounds (read when a drag or key starts), the keys,
// and which way the line can still go.

const keys = {
  vertical: true,
  reverse: false,
  step: 16,
  bigStep: 64,
  bounds: [240, 400] as [number, number],
  defaultValue: 288,
};

describe("splitterBounds", () => {
  it("reads numbers and functions", () => {
    expect(splitterBounds(240, 400)).toEqual([240, 400]);
    expect(
      splitterBounds(
        () => 10,
        () => 20,
      ),
    ).toEqual([10, 20]);
  });

  it("never lets the max fall under the min: no room is the min", () => {
    expect(splitterBounds(300, () => 120)).toEqual([300, 300]);
  });
});

describe("clampSplit", () => {
  it("keeps a value between the bounds, rounded to its precision", () => {
    expect(clampSplit(530.4, [300, 520])).toBe(520);
    expect(clampSplit(12, [300, 520])).toBe(300);
    expect(clampSplit(360.6, [300, 520])).toBe(361);
    expect(clampSplit(42.345, [30, 70], 1)).toBe(42.3);
  });
});

describe("splitterKey", () => {
  it("moves along its axis by a step, a big step with Shift", () => {
    expect(splitterKey("ArrowRight", false, 288, keys)).toBe(304);
    expect(splitterKey("ArrowLeft", false, 288, keys)).toBe(272);
    expect(splitterKey("ArrowRight", true, 288, keys)).toBe(352);
    expect(splitterKey("ArrowLeft", true, 288, keys)).toBe(240);
  });

  it("follows the arrows on screen for a pane on the line's far side", () => {
    const inspector = {
      ...keys,
      reverse: true,
      bounds: [300, 520] as [number, number],
    };
    expect(splitterKey("ArrowLeft", false, 360, inspector)).toBe(376);
    expect(splitterKey("ArrowRight", false, 360, inspector)).toBe(344);
  });

  it("takes the up and down arrows for a line across", () => {
    const across = {
      ...keys,
      vertical: false,
      bounds: [0, 300] as [number, number],
    };
    expect(splitterKey("ArrowDown", false, 28, across)).toBe(44);
    expect(splitterKey("ArrowUp", true, 28, across)).toBe(0);
    expect(splitterKey("ArrowRight", false, 28, across)).toBeNull();
  });

  it("goes to the bounds on Home and End, and back to its default on Enter", () => {
    expect(splitterKey("Home", false, 300, keys)).toBe(240);
    expect(splitterKey("End", true, 300, keys)).toBe(400);
    expect(splitterKey("Enter", false, 352, keys)).toBe(288);
  });

  it("never passes the bounds", () => {
    expect(splitterKey("ArrowLeft", true, 250, keys)).toBe(240);
    expect(splitterKey("ArrowRight", false, 396, keys)).toBe(400);
  });

  it("leaves other keys alone", () => {
    for (const key of ["ArrowUp", "ArrowDown", "Escape", " ", "a"])
      expect(splitterKey(key, false, 288, keys)).toBeNull();
  });
});

describe("splitterLimit", () => {
  it("says which way the line has gone as far as it can", () => {
    expect(splitterLimit(240, [240, 400], false)).toBe("start");
    expect(splitterLimit(400, [240, 400], false)).toBe("end");
    expect(splitterLimit(300, [240, 400], false)).toBeNull();
  });

  it("turns round for a pane on the line's far side", () => {
    expect(splitterLimit(300, [300, 520], true)).toBe("end");
    expect(splitterLimit(520, [300, 520], true)).toBe("start");
  });

  it("names no way when there is no room either way", () => {
    expect(splitterLimit(300, [300, 300], false)).toBeNull();
  });
});
