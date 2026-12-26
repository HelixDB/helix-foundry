// Where a step dragged on the Agents canvas lands, as pure functions: its
// edges and centre snap to its neighbours' (each axis on its own), it
// snaps centred between two neighbours or one gap from its row's spacing,
// and with nothing in reach it rounds to the canvas's 20-unit dot grid.
// The pull is in screen pixels (6, 10 on touch), so it is the same at every
// zoom, and a snap held lets go only 2 px further out, so a step resting at
// the edge of reach never flickers. Every move snaps the raw position (where
// the pointer puts the step), never the last snapped one. ⌘/Ctrl suspends
// it, Shift locks the move to one axis. A graph holds at most 50 steps
// (model.ts LIMITS), so each move scans them all: no index to keep sorted.
// No React, no DOM.

import type { Box } from "./model";

export const SNAP = {
  // Screen px: engage within, let go past.
  threshold: 6,
  release: 8,
  touch: 10,
  touchRelease: 12,
  // Shift's axis lock decides after this much travel, in screen px.
  lock: 4,
  // The dots behind the steps, in canvas units (canvas.tsx Background).
  grid: 20,
};

export type Axis = "x" | "y";
/** A neighbour, in canvas units. */
export type Other = Box & { id: string };
/** What an axis holds on to between moves: where the step snapped, and why. */
export type Hold = { at: number; rank: number };
export type Held = Partial<Record<Axis, Hold>>;

/** A 1 px guide through every step on one line: `at` on `axis`, from `from` to `to` across it, with a mark at each aligned point. */
export type Guide = {
  axis: Axis;
  at: number;
  from: number;
  to: number;
  marks: number[];
};
/** An equal gap on `axis`, from `from` to `to`, drawn at `at` across it. */
export type Gap = { axis: Axis; from: number; to: number; at: number };
export type Lineup = { guides: Guide[]; gaps: Gap[]; aligned: string[] };

const AXES = {
  x: { start: "x", size: "width", cross: "y", crossSize: "height" },
  y: { start: "y", size: "height", cross: "x", crossSize: "width" },
} as const;
const start = (b: Box, a: Axis) => b[AXES[a].start];
const size = (b: Box, a: Axis) => b[AXES[a].size];
const end = (b: Box, a: Axis) => start(b, a) + size(b, a);
const other = (a: Axis): Axis => (a === "x" ? "y" : "x");
// Do two boxes overlap across `a` (a row, for x)? Touching isn't.
const across = (p: Box, q: Box, a: Axis) =>
  start(p, other(a)) < end(q, other(a)) &&
  start(q, other(a)) < end(p, other(a));
const near = (p: number, q: number) => Math.abs(p - q) < 0.5;

// Ties go to edges, then centres, then gaps.
const EDGE = 0,
  CENTRE = 1,
  GAP = 2;

/** Every place on `a` the box could snap to, with why. */
function candidates(box: Box, others: readonly Other[], a: Axis) {
  const s = size(box, a),
    out: Hold[] = [];
  for (const o of others) {
    for (const line of [start(o, a), end(o, a)])
      out.push({ at: line, rank: EDGE }, { at: line - s, rank: EDGE });
    out.push({ at: start(o, a) + size(o, a) / 2 - s / 2, rank: CENTRE });
  }
  // Spacing: among the neighbours in the box's row (or column), centred
  // between the nearest either side, or one of the row's gaps from either.
  const row = others
      .filter((o) => across(o, box, a))
      .sort((p, q) => start(p, a) - start(q, a)),
    mid = start(box, a) + s / 2,
    before = row.filter((o) => end(o, a) <= mid).at(-1),
    after = row.find((o) => start(o, a) >= mid);
  if (before && after && start(after, a) - end(before, a) >= s)
    out.push({ at: (end(before, a) + start(after, a) - s) / 2, rank: GAP });
  for (const g of rowGaps(row, a)) {
    if (before) out.push({ at: end(before, a) + g, rank: GAP });
    if (after) out.push({ at: start(after, a) - g - s, rank: GAP });
  }
  return out;
}

/** The gaps between neighbours side by side in a row, each [from, to]. */
function rowGapSpans(row: readonly Box[], a: Axis): [number, number][] {
  return row.flatMap((o, i) => {
    const next = row[i + 1];
    return next && start(next, a) >= end(o, a)
      ? [[end(o, a), start(next, a)] as [number, number]]
      : [];
  });
}
const rowGaps = (row: readonly Box[], a: Axis) =>
  rowGapSpans(row, a).map(([f, t]) => t - f);

/**
 * Where a step dragged to `raw` (canvas units) lands: each axis snapped to
 * the nearest place within reach (`zoom` turns screen px into canvas
 * units), keeping the one it held while still within the release, else
 * rounded to the grid. `free` (⌘/Ctrl held) only rounds to whole units;
 * `lock` (Shift) leaves that axis where it is.
 *
 * @example
 * snapMove({ x: 104, y: 0, width: 100, height: 50 },
 *   [{ id: "a", x: 0, y: 200, width: 100, height: 50 }], { zoom: 1 }, {}).x;
 * // 100: its left onto a's right
 */
export function snapMove(
  raw: Box,
  others: readonly Other[],
  o: { zoom: number; touch?: boolean; free?: boolean; lock?: Axis },
  held: Held,
): { x: number; y: number; held: Held } {
  const reach = (o.touch ? SNAP.touch : SNAP.threshold) / o.zoom,
    release = (o.touch ? SNAP.touchRelease : SNAP.release) / o.zoom,
    next: Held = {};
  const axis = (a: Axis) => {
    const r = start(raw, a);
    if (o.free || o.lock === a) return Math.round(r);
    const was = held[a];
    if (was && Math.abs(r - was.at) <= release) {
      next[a] = was;
      return Math.round(was.at);
    }
    const best = candidates(raw, others, a)
      .filter((c) => Math.abs(r - c.at) <= reach)
      .sort(
        (p, q) => Math.abs(r - p.at) - Math.abs(r - q.at) || p.rank - q.rank,
      )[0];
    if (!best) return Math.round(r / SNAP.grid) * SNAP.grid;
    next[a] = best;
    return Math.round(best.at);
  };
  return { x: axis("x"), y: axis("y"), held: next };
}

/**
 * Shift's lock: the axis left where it was, the one with less travel from
 * where the drag began, once it has gone `SNAP.lock` screen px.
 *
 * @example
 * lockAxis(30, 5, 1); // "y": it moves across, not down
 */
export function lockAxis(
  dx: number,
  dy: number,
  zoom: number,
): Axis | undefined {
  if (Math.hypot(dx, dy) * zoom <= SNAP.lock) return undefined;
  return Math.abs(dx) >= Math.abs(dy) ? "y" : "x";
}

/**
 * What a placed box lines up with: a guide on each line it shares with its
 * neighbours (an edge or a centre; not the centre when both edges already
 * line up), spanning every step on it, and the gaps in its row equal to
 * one of its own. `aligned` names the neighbours on its guides.
 *
 * @example
 * lineUp({ x: 0, y: 100, width: 100, height: 50 },
 *   [{ id: "a", x: 0, y: 0, width: 100, height: 50 }]).aligned; // ["a"]
 */
export function lineUp(box: Box, others: readonly Other[]): Lineup {
  const guides: Guide[] = [],
    gaps: Gap[] = [],
    aligned = new Set<string>();
  for (const a of ["x", "y"] as const) {
    const c = other(a),
      lines = [
        { at: start(box, a), edge: true },
        { at: end(box, a), edge: true },
        { at: start(box, a) + size(box, a) / 2, edge: false },
      ];
    const on = lines.map(({ at, edge }) =>
      others.filter((o) =>
        edge
          ? near(start(o, a), at) || near(end(o, a), at)
          : near(start(o, a) + size(o, a) / 2, at),
      ),
    );
    const bothEdges = on[0]!.length > 0 && on[1]!.length > 0;
    lines.forEach(({ at, edge }, i) => {
      const with_ = on[i]!;
      if (!with_.length || (!edge && bothEdges)) return;
      with_.forEach((o) => aligned.add(o.id));
      const all = [box, ...with_];
      guides.push({
        axis: a,
        at,
        from: Math.min(...all.map((b) => start(b, c))),
        to: Math.max(...all.map((b) => end(b, c))),
        marks: all.flatMap((b) =>
          edge ? [start(b, c), end(b, c)] : [start(b, c) + size(b, c) / 2],
        ),
      });
    });
    // Its gaps to the nearest either side, where one equals another gap of
    // the row (or the two equal each other).
    const row = others
        .filter((o) => across(o, box, a))
        .sort((p, q) => start(p, a) - start(q, a)),
      before = row.filter((o) => end(o, a) <= start(box, a)).at(-1),
      after = row.find((o) => start(o, a) >= end(box, a)),
      own: [number, number][] = [
        ...(before
          ? [[end(before, a), start(box, a)] as [number, number]]
          : []),
        ...(after ? [[end(box, a), start(after, a)] as [number, number]] : []),
      ].filter(([f, t]) => t - f > 0),
      rest = rowGapSpans(row, a);
    const span = (p: Box, q: Box) => {
      const f = Math.max(start(p, c), start(q, c)),
        t = Math.min(end(p, c), end(q, c));
      return (f + t) / 2;
    };
    for (const g of own) {
      const width = g[1] - g[0],
        equal = [...own, ...rest].filter(
          (h) => h !== g && near(h[1] - h[0], width),
        );
      if (!equal.length) continue;
      for (const [f, t] of [g, ...equal]) {
        if (gaps.some((x) => x.axis === a && near(x.from, f) && near(x.to, t)))
          continue;
        const left = [box, ...row].find((b) => near(end(b, a), f)),
          right = [box, ...row].find((b) => near(start(b, a), t));
        gaps.push({
          axis: a,
          from: f,
          to: t,
          at:
            left && right
              ? span(left, right)
              : start(box, c) + size(box, c) / 2,
        });
      }
    }
  }
  return { guides, gaps, aligned: [...aligned] };
}
