import { describe, expect, it } from "vitest";
import {
  band,
  creep,
  damp,
  glide,
  grownFrom,
  originIn,
  project,
  rubber,
  travel,
  unband,
  velocity,
  type Box,
} from "@/web/kit/motion";

const box = (left: number, top: number, width: number, height: number) => ({
  left,
  top,
  width,
  height,
});

describe("travel", () => {
  it("takes 240 ms for a short move and never more than 520", () => {
    expect(travel(box(0, 0, 100, 40), box(0, 0, 100, 40))).toBe(240);
    expect(travel(box(0, 0, 10, 10), box(5000, 5000, 900, 900))).toBe(520);
  });
  it("grows with the square root of the distance and size change", () => {
    // Centres 400 px apart, no size change: 160 + 7·20.
    expect(travel(box(0, 0, 100, 100), box(400, 0, 100, 100))).toBe(300);
    // Same centre, 200 px wider and 100 px taller: d = 150.
    expect(travel(box(100, 50, 100, 100), box(0, 0, 300, 200))).toBe(246);
  });
});

describe("originIn", () => {
  const menu = box(100, 140, 220, 160);
  it("grows a menu below its trigger from its top edge, under the centre", () => {
    expect(originIn(box(150, 100, 60, 32), menu)).toBe("80px 0px");
  });
  it("grows a menu flipped above its trigger from its bottom edge", () => {
    expect(originIn(box(150, 310, 60, 32), menu)).toBe("80px 160px");
  });
  it("clamps a trigger wider than the menu, or past its end, into it", () => {
    expect(originIn(box(0, 100, 1000, 32), menu).split(" ")[0]).toBe("220px");
    expect(originIn(box(0, 100, 40, 32), menu).split(" ")[0]).toBe("0px");
  });
  it("gives a context menu the corner at the point, flipped with it", () => {
    const point = (x: number, y: number) => box(x, y, 0, 0);
    expect(originIn(point(100, 140), menu)).toBe("0px 0px");
    expect(originIn(point(320, 300), menu)).toBe("220px 160px");
  });
});

describe("grownFrom", () => {
  // Where a local point of the card lands with transform-origin 0 0.
  const map = (
    to: Box,
    translate: string,
    scale: string,
    x: number,
    y: number,
  ) => {
    const [tx, ty] = translate.split(" ").map(parseFloat),
      s = +scale;
    return [to.left + tx + s * x, to.top + ty + s * y];
  };
  const inset = (clip: string) =>
    clip.match(/-?[\d.]+px/g)!.map(parseFloat) as number[];

  it("starts as exactly the trigger's box, with its radius", () => {
    const from = { ...box(40, 600, 120, 36), r: 8 },
      to = box(400, 200, 560, 420),
      g = grownFrom(from, to),
      [top, right, bottom, left, r] = inset(g.clipPath);
    // One uniform scale that covers the trigger: the larger fit.
    expect(+g.scale).toBeCloseTo(Math.max(120 / 560, 36 / 420), 4);
    const [x0, y0] = map(to, g.translate, g.scale, left, top),
      [x1, y1] = map(
        to,
        g.translate,
        g.scale,
        to.width - right,
        to.height - bottom,
      );
    expect(x0).toBeCloseTo(40, 1);
    expect(y0).toBeCloseTo(600, 1);
    expect(x1).toBeCloseTo(160, 1);
    expect(y1).toBeCloseTo(636, 1);
    expect(r * +g.scale).toBeCloseTo(8, 1);
  });

  it("never clips past the card when the trigger is larger", () => {
    const g = grownFrom(box(0, 0, 800, 600), box(100, 100, 400, 300));
    expect(
      inset(g.clipPath)
        .slice(0, 4)
        .every((v) => v >= -0.01),
    ).toBe(true);
  });
});

describe("rubber", () => {
  it("gives less and less, never the element's own size", () => {
    expect(rubber(0, 400)).toBe(0);
    expect(rubber(10, 400)).toBeGreaterThan(5);
    expect(rubber(10, 400)).toBeLessThan(10);
    expect(rubber(100_000, 400)).toBeLessThan(400);
    expect(rubber(-50, 400)).toBe(-rubber(50, 400));
  });
});

describe("velocity", () => {
  it("reads px/s from the last 100 ms only", () => {
    const samples: [number, number][] = [
      [-200, 900],
      [0, 0],
      [10, 10],
      [20, 20],
      [30, 30],
    ];
    expect(velocity(samples, 35)).toBeCloseTo(1000, 3);
    expect(
      velocity(
        samples.map(([t, x]) => [t, -x]),
        35,
      ),
    ).toBeCloseTo(-1000, 3);
  });
  it("is none for a finger that rested before lifting, or one sample", () => {
    expect(
      velocity(
        [
          [0, 0],
          [10, 20],
        ],
        60,
      ),
    ).toBe(0);
    expect(velocity([[0, 0]], 0)).toBe(0);
    expect(velocity([], 0)).toBe(0);
  });
});

describe("project", () => {
  it("carries 1000 px/s about 200 px", () => {
    expect(project(1000)).toBeCloseTo(199.5, 0);
    expect(project(-500)).toBeCloseTo(-99.75, 0);
  });
});

describe("glide", () => {
  it("does nothing for no distance", () => {
    expect(glide(0, 500)).toEqual({ duration: 0, easing: "linear" });
  });
  it("leaves at the finger's speed when it moves toward the target", () => {
    const { duration, easing } = glide(300, 1500),
      [x1, y1] = easing.match(/[\d.]+/g)!.map(Number);
    // Never longer than the distance's own time, 160 + 7·√300.
    expect(duration).toBe(281);
    // Its first slope, in progress per unit of time, is v·duration/d.
    expect(y1 / x1).toBeCloseTo((1500 * 0.281) / 300, 2);
  });
  it("takes the distance's own time moving away or at rest", () => {
    expect(glide(400, 0).duration).toBe(300);
    expect(glide(400, -800).easing).toBe("cubic-bezier(0.2, -0.12, 0.25, 1)");
  });
});

describe("damp", () => {
  it("settles on its target without passing it", () => {
    let x = 0,
      v = 0,
      max = 0;
    for (let t = 0; t < 1000; t += 16) {
      [x, v] = damp(x, v, 1, 16, 14);
      max = Math.max(max, x);
    }
    expect(max).toBeLessThanOrEqual(1);
    expect(x).toBeCloseTo(1, 3);
    // About 300 ms in, nearly there.
    expect(damp(0, 0, 1, 300, 14)[0]).toBeGreaterThan(0.9);
  });
  it("stays put at its target", () => {
    expect(damp(0.4, 0, 0.4, 100, 14)).toEqual([0.4, 0]);
  });
});

describe("creep", () => {
  it("goes half the way left each pace, slowing, never arriving", () => {
    expect(creep(0, 0.9, 2000, 2000)).toBeCloseTo(0.45);
    expect(creep(0.45, 0.9, 2000, 2000)).toBeCloseTo(0.675);
    expect(creep(0, 0.9, 60_000, 2000)).toBeLessThan(0.9);
  });
  it("never moves a target already past its cap", () => {
    expect(creep(0.95, 0.9, 1000, 2000)).toBe(0.95);
  });
});

describe("band", () => {
  it("holds a position between its limits", () => {
    expect(band(40, 0, 100, 400)).toBe(40);
  });
  it("rubber-bands past either limit, less and less, never by the frame's size", () => {
    expect(band(-50, 0, 100, 400)).toBeCloseTo(-25.73, 1);
    expect(band(150, 0, 100, 400)).toBeCloseTo(125.73, 1);
    expect(band(-1e6, 0, 100, 400)).toBeGreaterThan(-400);
  });
});

describe("unband", () => {
  it("undoes band past either limit, and leaves a position within them", () => {
    for (const x of [-300, -50, -1, 150, 900])
      expect(unband(band(x, 0, 100, 400), 0, 100, 400)).toBeCloseTo(x, 6);
    expect(unband(40, 0, 100, 400)).toBe(40);
  });
});
