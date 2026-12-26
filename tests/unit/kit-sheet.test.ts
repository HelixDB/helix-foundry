import { describe, expect, it } from "vitest";
import { SHEET_RESTS, sheetStop } from "@/web/kit/Sheet";

// A sheet in a 600px container: closed, half and full, as translate offsets.
const full = SHEET_RESTS[1] * 600,
  stops = [full, full - SHEET_RESTS[0] * 600, 0] as const;

describe("sheetStop", () => {
  it("stays where a slow release leaves it nearest", () => {
    expect(sheetStop(stops[1] + 60, 0, stops)).toBe(1);
    expect(sheetStop(stops[1] - 60, 0, stops)).toBe(1);
    expect(sheetStop(40, 0, stops)).toBe(2);
  });

  it("closes on a short flick down that a slow drag of the same length doesn't", () => {
    expect(sheetStop(stops[1] + 60, 0, stops)).toBe(1);
    expect(sheetStop(stops[1] + 60, 1200, stops)).toBe(0);
  });

  it("reaches full height on a flick up from half, skipping nothing", () => {
    expect(sheetStop(stops[1] - 30, -1500, stops)).toBe(2);
  });

  it("goes past half to closed on a hard flick down from full", () => {
    expect(sheetStop(20, 3000, stops)).toBe(0);
    expect(sheetStop(20, 1200, stops)).toBe(1);
  });

  it("comes back from a rubber band past full", () => {
    expect(sheetStop(-30, 0, stops)).toBe(2);
  });
});
