import { describe, expect, it } from "vitest";
import { ILLUSTRATIONS } from "@/web/kit/illustrations/geometry";
// @ts-expect-error: a plain ES module script, without types.
import { build } from "../../scripts/illustrations.mjs";

// The kit's line illustrations are the line-illustrations skill's geometry,
// expanded once by scripts/illustrations.mjs: these hold what the kit
// renders to the skill's rules, and to the source it came from.

const W = 240,
  H = 180,
  ARITY: Record<string, number> = { M: 2, L: 2, C: 6, Q: 4, Z: 0 };

describe("illustrations", () => {
  it("are what parts.json builds", () => {
    expect(build()).toEqual(ILLUSTRATIONS);
  });

  for (const [name, g] of Object.entries(ILLUSTRATIONS))
    it(`${name} keeps to the skill's format`, () => {
      expect(g.subject.length).toBeGreaterThan(0);
      expect(g.paths.length).toBeGreaterThanOrEqual(2);
      expect(g.paths.length + ("matrix" in g ? 1 : 0)).toBeLessThanOrEqual(24);
      for (const p of g.paths) {
        // Absolute M, L, C, Q and Z only, each with whole segments, on the
        // canvas.
        expect(p.d).toMatch(/^M[MLCQZ0-9.\s-]+$/);
        for (const [, cmd, raw] of p.d.matchAll(/([MLCQZ])([^MLCQZ]*)/g)) {
          const nums = (raw.match(/-?(?:\d*\.)?\d+/g) ?? []).map(Number);
          if (ARITY[cmd] === 0) expect(nums).toEqual([]);
          else expect(nums.length % ARITY[cmd]).toBe(0);
          nums.forEach((v, i) => {
            expect(v).toBeGreaterThanOrEqual(0);
            expect(v).toBeLessThanOrEqual(i % 2 ? H : W);
          });
        }
        // A solid silhouette closes every subpath.
        if (p.occludes)
          for (const sub of p.d.split(/(?=M)/))
            expect(sub.trimEnd().endsWith("Z")).toBe(true);
        expect(p.draw[0]).toBeGreaterThanOrEqual(0);
        expect(p.draw[1]).toBeGreaterThan(0);
      }
      const [x, y, w, h] = g.viewBox.split(" ").map(Number);
      expect(x).toBeGreaterThanOrEqual(0);
      expect(y).toBeGreaterThanOrEqual(0);
      expect(x + w).toBeLessThanOrEqual(W);
      expect(y + h).toBeLessThanOrEqual(H);
    });

  it("move on few drawings: a dot grid is one detail, never most of them", () => {
    const moving = Object.values(ILLUSTRATIONS).filter((g) => "matrix" in g);
    expect(moving.length).toBeGreaterThan(0);
    expect(moving.length).toBeLessThanOrEqual(4);
    for (const g of moving) {
      const m = g.matrix!;
      expect(m.cols * m.rows).toBeLessThanOrEqual(144);
      expect(m.affine).toHaveLength(6);
    }
  });
});
