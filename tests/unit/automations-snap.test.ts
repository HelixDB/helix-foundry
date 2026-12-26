import { describe, expect, it } from "vitest";
import {
  SNAP,
  lineUp,
  lockAxis,
  snapMove,
  type Other,
} from "@/web/areas/automations/snap";

// Where a step dragged on the Agents canvas lands (snap.ts): edges and
// centres in screen px at any zoom, a hold that lets go just past where it
// caught, equal spacing, the grid, ⌘/Ctrl and Shift, and what it then
// lines up with.

const box = (x: number, y: number, width = 100, height = 50) => ({
  x,
  y,
  width,
  height,
});
const step = (id: string, x: number, y: number, w = 100, h = 50): Other => ({
  id,
  ...box(x, y, w, h),
});

describe("snapMove", () => {
  const above = [step("a", 0, 0)];

  it("snaps an edge within 6 screen px, at every zoom", () => {
    // 5 px off a's left at 100%: on it.
    expect(snapMove(box(5, 300), above, { zoom: 1 }, {}).x).toBe(0);
    // 5 canvas units at 400% is 20 screen px: out of reach, so the grid.
    expect(snapMove(box(5, 300), above, { zoom: 4 }, {}).x).toBe(0);
    expect(snapMove(box(13, 300), above, { zoom: 4 }, {}).x).toBe(20);
    // 20 units at 25% is 5 screen px: in reach.
    expect(snapMove(box(-20, 300), above, { zoom: 0.25 }, {}).x).toBe(0);
  });

  it("pulls from further on touch", () => {
    // 8 px off: the grid with a mouse, held on a's left with a finger.
    expect(
      snapMove(box(8, 300), above, { zoom: 1 }, {}).held.x,
    ).toBeUndefined();
    expect(
      snapMove(box(8, 300), above, { zoom: 1, touch: true }, {}).held.x,
    ).toEqual({ at: 0, rank: 0 });
  });

  it("holds a snap until 8 px out, then lets go to the raw place", () => {
    const first = snapMove(box(4, 300), above, { zoom: 1 }, {});
    expect(first.x).toBe(0);
    // 7 px: past reach, within the release, still held.
    const held = snapMove(box(7, 300), above, { zoom: 1 }, first.held);
    expect(held.x).toBe(0);
    // 9 px: let go (and onto the grid, with nothing else in reach).
    const gone = snapMove(box(9, 300), above, { zoom: 1 }, held.held);
    expect(gone.held.x).toBeUndefined();
    expect(gone.x).toBe(0);
    expect(snapMove(box(13, 300), above, { zoom: 1 }, held.held).x).toBe(20);
  });

  it("lines up centres, and picks edges over centres on a tie", () => {
    // A narrower box whose centre is 3 off a's centre.
    expect(snapMove(box(28, 300, 50), above, { zoom: 1 }, {}).x).toBe(25);
    // Its left 3 from a's left and its centre 3 from a's: the edge wins.
    const wide = [step("a", 0, 0, 100), step("b", 300, 0, 6)];
    expect(snapMove(box(3, 300, 6), wide, { zoom: 1 }, {}).x).toBe(0);
  });

  it("snaps centred between two neighbours in its row", () => {
    const row = [step("a", 0, 0), step("b", 400, 0)];
    // Centred: 100 + (400 - 100 - 100) / 2 = 200.
    expect(snapMove(box(203, 10), row, { zoom: 1 }, {}).x).toBe(200);
  });

  it("snaps one gap of the row's spacing from a neighbour", () => {
    const row = [step("a", 0, 0), step("b", 140, 0)];
    // b's right is 240; one 40 gap on: 280.
    expect(snapMove(box(284, 0), row, { zoom: 1 }, {}).x).toBe(280);
  });

  it("only rounds while ⌘ or Ctrl is held, and leaves a locked axis alone", () => {
    expect(
      snapMove(box(4.4, 300.6), above, { zoom: 1, free: true }, {}),
    ).toEqual({ x: 4, y: 301, held: {} });
    expect(snapMove(box(4, 303), above, { zoom: 1, lock: "y" }, {}).y).toBe(
      303,
    );
  });

  it("rounds to the dot grid with nothing in reach", () => {
    expect(snapMove(box(511, 489), above, { zoom: 1 }, {})).toMatchObject({
      x: 520,
      y: 480,
    });
    expect(SNAP.grid).toBe(20);
  });
});

describe("lockAxis", () => {
  it("decides after 4 screen px, by the axis with more travel", () => {
    expect(lockAxis(3, 1, 1)).toBeUndefined();
    expect(lockAxis(30, 5, 1)).toBe("y");
    expect(lockAxis(2, 30, 1)).toBe("x");
    // 3 canvas units at 200% is 6 screen px.
    expect(lockAxis(3, 0, 2)).toBe("y");
  });
});

describe("lineUp", () => {
  it("draws one guide per shared line, spanning the steps on it, with their marks", () => {
    const { guides, aligned } = lineUp(box(0, 100), [
      step("a", 0, 0),
      step("far", 600, 600),
    ]);
    // Both edges line up, so no centre line.
    expect(guides).toEqual([
      { axis: "x", at: 0, from: 0, to: 150, marks: [100, 150, 0, 50] },
      { axis: "x", at: 100, from: 0, to: 150, marks: [100, 150, 0, 50] },
    ]);
    expect(aligned).toEqual(["a"]);
  });

  it("draws a centre line when only centres line up", () => {
    const { guides } = lineUp(box(25, 100, 50), [step("a", 0, 0)]);
    expect(guides).toEqual([
      { axis: "x", at: 50, from: 0, to: 150, marks: [125, 25] },
    ]);
  });

  it("marks gaps equal to another in its row", () => {
    const { gaps } = lineUp(box(280, 0), [step("a", 0, 0), step("b", 140, 0)]);
    expect(gaps).toEqual([
      { axis: "x", from: 240, to: 280, at: 25 },
      { axis: "x", from: 100, to: 140, at: 25 },
    ]);
    // Uneven: none.
    expect(
      lineUp(box(300, 0), [step("a", 0, 0), step("b", 140, 0)]).gaps,
    ).toEqual([]);
  });
});
