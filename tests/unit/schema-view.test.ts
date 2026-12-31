import { describe, expect, it } from "vitest";
import {
  ENTRANCE,
  PAD,
  TOOLBAR,
  ZOOM,
  clamp,
  entrance,
  fit,
  limits,
  pans,
  reveal,
  zoomAt,
} from "@/web/areas/ontology/schema-view";

// 500px of room above the zoom toolbar's strip.
const frame = { w: 800, h: 500 + TOOLBAR };

describe("fit", () => {
  it("shrinks a large schema to the frame, centred", () => {
    const v = fit({ w: 2000, h: 1000 }, frame);
    expect(v.k).toBeCloseTo((800 - 2 * PAD) / 2000);
    expect(v.x).toBeCloseTo(PAD);
    expect(v.y).toBeCloseTo((500 - 1000 * v.k) / 2);
  });
  it("scales a small schema up to fill the frame", () => {
    const v = fit({ w: 300, h: 250 }, frame);
    expect(v.k).toBeCloseTo((500 - 2 * PAD) / 250);
    expect(v.y).toBeCloseTo(PAD);
    expect(v.x).toBeCloseTo((800 - 300 * v.k) / 2);
  });
  it("stops at the most zoom", () => {
    expect(fit({ w: 100, h: 50 }, frame).k).toBe(ZOOM.max);
  });
  it("stops at the least zoom, the schema's start in view", () => {
    const v = fit({ w: 100_000, h: 400 }, frame);
    expect(v).toEqual({ x: PAD, y: (500 - 400 * ZOOM.min) / 2, k: ZOOM.min });
  });
  it("fits by the tighter side", () => {
    expect(fit({ w: 400, h: 2000 }, frame).k).toBeCloseTo(
      (500 - 2 * PAD) / 2000,
    );
  });
});

describe("the toolbar's strip", () => {
  it("is kept clear below a fitted schema", () => {
    const v = fit({ w: 300, h: 1000 }, frame);
    expect(v.y + 1000 * v.k).toBeCloseTo(frame.h - TOOLBAR - PAD);
  });
  it("is the furthest up a panned schema's foot rests", () => {
    expect(clamp({ x: 0, y: -5000, k: 1 }, { w: 100, h: 1000 }, frame).y).toBe(
      frame.h - TOOLBAR - 1000 - PAD,
    );
  });
});

describe("limits and pans", () => {
  const content = { w: 2000, h: 1000 };
  it("gives an overflowing axis a range and a fitting one a single place", () => {
    expect(limits(1, content, frame)).toEqual({
      x: [800 - 2000 - PAD, PAD],
      y: [500 - 1000 - PAD, PAD],
    });
    expect(limits(0.2, content, frame)).toEqual({
      x: [200, 200],
      y: [150, 150],
    });
  });
  it("says which way a drag can move the schema", () => {
    expect(pans(1, content, frame)).toEqual({ x: true, y: true });
    // Wide but short: only sideways, so a finger's vertical drag is the page's.
    expect(pans(0.38, content, frame)).toEqual({ x: true, y: false });
    expect(pans(0.2, content, frame)).toEqual({ x: false, y: false });
  });
});

describe("clamp", () => {
  const content = { w: 2000, h: 1000 };
  it("keeps an overflowing schema's edges no further in than PAD", () => {
    expect(clamp({ x: 300, y: 300, k: 1 }, content, frame)).toEqual({
      x: PAD,
      y: PAD,
      k: 1,
    });
    expect(clamp({ x: -5000, y: -5000, k: 1 }, content, frame)).toEqual({
      x: 800 - 2000 - PAD,
      y: 500 - 1000 - PAD,
      k: 1,
    });
  });
  it("leaves a pan within bounds alone", () => {
    const v = { x: -100, y: -50, k: 1 };
    expect(clamp(v, content, frame)).toEqual(v);
  });
  it("centres an axis the schema fits", () => {
    expect(clamp({ x: -100, y: -100, k: 0.2 }, content, frame)).toEqual({
      x: (800 - 400) / 2,
      y: (500 - 200) / 2,
      k: 0.2,
    });
  });
});

describe("zoomAt", () => {
  it("keeps the point under the pointer", () => {
    const v = { x: 40, y: 20, k: 0.5 },
      at: [number, number] = [300, 200],
      next = zoomAt(v, 1, at);
    // The schema point under `at` before and after.
    const before = [(at[0] - v.x) / v.k, (at[1] - v.y) / v.k],
      after = [(at[0] - next.x) / next.k, (at[1] - next.y) / next.k];
    expect(after[0]).toBeCloseTo(before[0]);
    expect(after[1]).toBeCloseTo(before[1]);
  });
  it("holds the scale within ZOOM", () => {
    expect(zoomAt({ x: 0, y: 0, k: 1 }, 50, [0, 0]).k).toBe(ZOOM.max);
    expect(zoomAt({ x: 0, y: 0, k: 1 }, 0.001, [0, 0]).k).toBe(ZOOM.min);
  });
});

describe("reveal", () => {
  const v = { x: 0, y: 0, k: 1 };
  it("leaves a box already in view alone", () => {
    expect(reveal(v, { x: 100, y: 100, w: 200, h: 100 }, frame)).toEqual(v);
  });
  it("moves a box past the far edge in, by as little as it can", () => {
    expect(reveal(v, { x: 700, y: 450, w: 200, h: 100 }, frame)).toEqual({
      x: 800 - PAD - 900,
      y: 500 - PAD - 550,
      k: 1,
    });
  });
  it("moves a box before the near edge in", () => {
    expect(
      reveal(
        { x: -500, y: 0, k: 0.5 },
        { x: 100, y: 100, w: 100, h: 100 },
        frame,
      ),
    ).toEqual({ x: PAD - 50, y: 0, k: 0.5 });
  });
  it("shows the start of a box too large to show whole", () => {
    expect(reveal(v, { x: 300, y: 0, w: 2000, h: 100 }, frame).x).toBe(
      PAD - 300,
    );
  });
});

describe("entrance", () => {
  it("gives its documented examples", () => {
    expect(entrance(2, 5)).toEqual({
      card: 140,
      line: 260,
      arrow: 530,
      pill: 440,
    });
    expect(entrance(79, 80)).toEqual({
      card: 320,
      line: 440,
      arrow: 710,
      pill: 620,
    });
  });
  it("has a schema of any size whole within a second", () => {
    for (const n of [1, 2, 5, 6, 20, 80, 500]) {
      const last = entrance(n - 1, n);
      for (const part of ["card", "line", "arrow", "pill"] as const)
        expect(last[part] + ENTRANCE[part]).toBeLessThanOrEqual(1000);
    }
  });
  it("goes outward from the hub, a card never before one nearer", () => {
    for (const n of [1, 3, 12, 80]) {
      const starts = Array.from({ length: n }, (_, k) => entrance(k, n).card);
      expect(starts[0]).toBe(0);
      expect(starts).toEqual([...starts].sort((a, b) => a - b));
    }
  });
  it("draws a link's arrowhead as its line arrives, and never before its card", () => {
    const { card, line, arrow, pill } = entrance(3, 10);
    expect(line).toBeGreaterThan(card);
    expect(pill).toBeGreaterThan(card);
    expect(arrow).toBeGreaterThan(line);
    expect(arrow).toBeLessThan(line + ENTRANCE.line);
  });
});
