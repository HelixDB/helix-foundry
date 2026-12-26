import { describe, expect, it } from "vitest";
import { dayTicks, heldDomain } from "@/web/areas/workflows/model";

describe("heldDomain", () => {
  it("rounds out to a nice step from zero, with headroom", () => {
    expect(heldDomain(37, undefined, true)).toEqual({
      top: 40,
      ticks: [0, 10, 20, 30, 40],
    });
    expect(heldDomain(40, undefined, true)).toEqual({
      top: 60,
      ticks: [0, 20, 40, 60],
    });
    expect(heldDomain(0.37, undefined, false)).toEqual({
      top: 0.4,
      ticks: [0, 0.1, 0.2, 0.3, 0.4],
    });
  });

  it("takes whole steps for counts", () => {
    expect(heldDomain(9, undefined, true)).toEqual({
      top: 10,
      ticks: [0, 5, 10],
    });
    expect(heldDomain(9, undefined, false)).toEqual({
      top: 10,
      ticks: [0, 2.5, 5, 7.5, 10],
    });
    expect(heldDomain(0, undefined, true)).toEqual({ top: 1, ticks: [0, 1] });
  });

  it("holds the scale on screen while the data fills over 60% of it", () => {
    const held = heldDomain(37, undefined, true);
    expect(heldDomain(30, held, true)).toBe(held);
    expect(heldDomain(40, held, true)).toBe(held);
    expect(heldDomain(41, held, true)).toEqual({
      top: 60,
      ticks: [0, 20, 40, 60],
    });
    expect(heldDomain(12, held, true)).toEqual({
      top: 15,
      ticks: [0, 5, 10, 15],
    });
  });
});

/** `n` UTC days ending on `last`. */
const days = (last: string, n: number) =>
  Array.from({ length: n }, (_, i) =>
    new Date(Date.parse(last) - (n - 1 - i) * 864e5).toISOString().slice(0, 10),
  );

describe("dayTicks", () => {
  it("labels every day while there is room", () => {
    expect(dayTicks(days("2026-12-20", 7), 700)).toEqual(days("2026-12-20", 7));
  });

  it("labels Mondays in a month, every other Monday in a quarter", () => {
    expect(dayTicks(days("2026-12-20", 30), 600)).toEqual([
      "2026-11-23",
      "2026-11-30",
      "2026-12-07",
      "2026-12-14",
    ]);
    const quarter = dayTicks(days("2026-12-20", 90), 600);
    expect(quarter.every((d) => new Date(d).getUTCDay() === 1)).toBe(true);
    expect(quarter).toContain("2026-12-07");
    expect(quarter).not.toContain("2026-12-14");
  });

  it("shares labels between windows, so they stay put", () => {
    const month = dayTicks(days("2026-12-20", 30), 600),
      quarter = dayTicks(days("2026-12-20", 90), 600);
    expect(quarter.filter((d) => month.includes(d)).length).toBeGreaterThan(0);
    expect(dayTicks(days("2026-12-21", 90), 600)).toEqual(quarter);
  });

  it("falls back to the 1st of each month on a narrow plot", () => {
    expect(dayTicks(days("2026-12-20", 90), 200)).toEqual([
      "2026-10-01",
      "2026-11-01",
      "2026-12-01",
    ]);
  });

  it("keeps labels off the plot's edges", () => {
    expect(dayTicks(["2026-12-14"], 20)).toEqual([]);
    expect(dayTicks([], 600)).toEqual([]);
  });
});
