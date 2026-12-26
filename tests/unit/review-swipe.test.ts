import { describe, expect, it } from "vitest";
import {
  project,
  rubber,
  springAt,
  swipeOutcome,
  velocity,
} from "@/web/areas/reviews/swipe";

describe("velocity", () => {
  it("is the slope of the last 100 ms, in px/s", () => {
    const samples = [0, 10, 20, 30].map((t) => ({ x: t * 2, t }));
    expect(velocity(samples, 30)).toBeCloseTo(2000);
  });
  it("leaves out samples older than the window", () => {
    const samples = [
      { x: 0, t: 0 },
      { x: 500, t: 10 },
      { x: 500, t: 200 },
      { x: 600, t: 250 },
    ];
    expect(velocity(samples, 250)).toBeCloseTo(2000);
  });
  it("is 0 after a rest, or with one sample", () => {
    const samples = [
      { x: 0, t: 0 },
      { x: 100, t: 50 },
    ];
    expect(velocity(samples, 100)).toBe(0);
    expect(velocity([{ x: 5, t: 0 }], 0)).toBe(0);
    expect(velocity([], 0)).toBe(0);
    expect(
      velocity(
        [
          { x: 0, t: 5 },
          { x: 3, t: 5 },
        ],
        5,
      ),
    ).toBe(0);
  });
});

describe("project and rubber", () => {
  it("carries a release about a fifth of a second", () => {
    expect(project(1000)).toBeCloseTo(199.5, 0);
    expect(project(-500)).toBeCloseTo(-99.75, 0);
  });
  it("gives ever less, never the width, either way", () => {
    expect(rubber(100, 400)).toBeCloseTo(48.4, 0);
    expect(rubber(-100, 400)).toBeCloseTo(-48.4, 0);
    expect(rubber(100_000, 400)).toBeLessThan(400);
    expect(rubber(0, 400)).toBe(0);
  });
});

describe("swipeOutcome", () => {
  it("skips past half the width to the left, by position or momentum", () => {
    expect(swipeOutcome(-210, 0, 400, false)).toBe("skip");
    expect(swipeOutcome(-60, -900, 400, false)).toBe("skip");
    // A flick back toward rest cancels a drag past the line.
    expect(swipeOutcome(-210, 900, 400, true)).toBe("rest");
  });
  it("goes back to the right only with a card to go back to", () => {
    expect(swipeOutcome(210, 0, 400, true)).toBe("back");
    expect(swipeOutcome(210, 0, 400, false)).toBe("rest");
  });
  it("rests short of half", () => {
    expect(swipeOutcome(-100, 0, 400, true)).toBe("rest");
    expect(swipeOutcome(100, 0, 400, true)).toBe("rest");
  });
});

describe("springAt", () => {
  it("starts where it was released and settles without crossing", () => {
    expect(springAt(100, 0, 0)).toBe(100);
    for (const t of [0.05, 0.1, 0.2, 0.4])
      expect(springAt(100, 0, t)).toBeGreaterThan(0);
    expect(Math.abs(springAt(100, 0, 0.8))).toBeLessThan(0.5);
  });
});
