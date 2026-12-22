// smart-guides.js — Figma-style smart guides and snapping for anything moved or resized on a
// canvas: edges and centres snap to the neighbours', equal gaps snap and show their distance in a
// pill, a resize snaps the dragged edge to neighbours' edges and to their widths and heights, Alt
// measures the distance to whatever is under the pointer, Shift locks the axis (or the aspect
// ratio), ⌘/Ctrl holds snapping off, and grid, baseline and whole-pixel rounding come after. The
// threshold is in screen px (6, or 10 for touch) whatever the zoom; a snap engages at 6 px and lets
// go at 8, so it feels magnetic without sticking; snapping is always computed from the raw position
// (start + pointer delta), never from the last snapped one. Every neighbour edge is sorted once per
// gesture, so each move is a binary search. Pair it with smart-guides.css. Zero dependencies.
//
//   import { guides, drag } from "./smart-guides.js";
//   const g = guides(overlayEl, { view: () => ({ zoom, x: panX, y: panY }) });
//   g.begin(selected, others)                   sorted edge lists, built once per gesture
//   const { box } = g.move({ dx, dy }, event)   raw = start + delta (canvas units); snaps, rounds, draws
//   g.resize({ dx, dy }, event, "se")           the dragged edges snap to edges, centres and sizes
//   g.end()                                     guides fade out in 160 ms; returns the final box
//   g.measure(selected, hovered, frame)         Alt: red distances to what's under the pointer
//   drag(el, { guides: g, box, others, apply, commit })   capture, one update per frame, live keys, Escape
//
// The maths is also exported on its own (index, snapMove, snapResize, measure, constrain, round)
// for editors that draw their own overlay (canvas 2D, WebGL, SVG). Boxes are { x, y, w, h, id? }
// (or width/height) in canvas units. Under prefers-reduced-motion guides appear and leave at once;
// snapping itself never animates: the object is exactly where the guide says, on the frame it says it.

export const T = { in: 80, out: 160, flash: 700 };
export const OUT = "cubic-bezier(.23,1,.32,1)", IN = "cubic-bezier(.4,0,1,1)";
/* screen px: engage, let go, per pointer type; Shift's axis decision and a click's slop */
export const SNAP = { threshold: 6, release: 8, touch: 10, pen: 8, lock: 4, slop: 3 };
const EPS = 0.5;
const reduced = () => typeof matchMedia === "function" && matchMedia("(prefers-reduced-motion: reduce)").matches;
let uid = 0;
const norm = b => ({ x: +b.x, y: +b.y, w: +(b.w ?? b.width), h: +(b.h ?? b.height), id: b.id ?? `b${uid++}`, baseline: b.baseline, ref: b.ref ?? b });
const AX = { x: { p: "x", s: "w", q: "y", z: "h" }, y: { p: "y", s: "h", q: "x", z: "w" } };
const end = (b, a) => b[a.p] + b[a.s];
export const fmt = v => { const r = Math.round(v * 10) / 10; return Number.isInteger(r) ? String(r) : r.toFixed(1); };
/* the modifier state from any event (pointer or keyboard) or a plain { shift, alt, mod } */
export const mods = (e = {}) => ({ shift: !!(e.shift ?? e.shiftKey), alt: !!(e.alt ?? e.altKey), mod: !!(e.mod ?? (e.metaKey || e.ctrlKey)) });
export const round = (b, step = 1) => {
  if (!step) return { ...b };
  const r = v => Math.round(v / step) * step, x = r(b.x), y = r(b.y);
  return { ...b, x, y, w: Math.max(step, r(b.x + b.w) - x), h: Math.max(step, r(b.y + b.h) - y) };
};

/* ---------- the index: every neighbour's start, centre and end on each axis, sorted once ---------- */
export function index(list, { centers = true } = {}) {
  const boxes = list.map(b => (b.ref && b.id != null && "w" in b ? b : norm(b)));
  const axis = a => {
    const e = [];
    for (const b of boxes) { e.push([b[a.p], 0, b]); if (centers) e.push([b[a.p] + b[a.s] / 2, 1, b]); e.push([end(b, a), 2, b]); }
    e.sort((m, n) => m[0] - n[0]);
    return { v: Float64Array.from(e, m => m[0]), kind: Uint8Array.from(e, m => m[1]), box: e.map(m => m[2]) };
  };
  /* for rows and columns: boxes by their start on each axis, and the largest size, so "everything that
     overlaps this band" is a window search too */
  const starts = a => {
    const b = boxes.slice().sort((m, n) => m[a.p] - n[a.p]);
    return { v: Float64Array.from(b, n => n[a.p]), box: b, max: b.reduce((m, n) => Math.max(m, n[a.s]), 0) };
  };
  return { boxes, x: axis(AX.x), y: axis(AX.y), sx: starts(AX.x), sy: starts(AX.y) };
}
const lower = (arr, v) => { let lo = 0, hi = arr.length; while (lo < hi) { const m = (lo + hi) >> 1; arr[m] < v ? lo = m + 1 : hi = m; } return lo; };
/* indices of the entries in [v − r, v + r]: a binary search, then a short walk */
function window_(ax, v, r) { const out = []; for (let i = lower(ax.v, v - r); i < ax.v.length && ax.v[i] <= v + r; i++) out.push(i); return out; }

/* Shift during a move: the axis with more travel wins, decided again every frame (so you can change your
   mind), and nothing locks until the pointer has moved `lock` screen px */
export function constrain(dx, dy, { shift = false, lock = SNAP.lock, zoom = 1 } = {}) {
  if (!shift) return { dx, dy, axis: null };
  if (Math.hypot(dx, dy) * zoom < lock) return { dx: 0, dy: 0, axis: null };
  return Math.abs(dx) >= Math.abs(dy) ? { dx, dy: 0, axis: "x" } : { dx: 0, dy, axis: "y" };
}

/* the best candidate on one axis. A candidate that is already held is kept out to `r` (release); a new
   one has to come within `t` (threshold). Edges beat centres, centres beat gaps and sizes on a tie */
function pick(cands, held, t, r) {
  let best = null;
  for (const c of cands) {
    const keep = held != null && Math.abs(c.p - held) < 1, lim = keep ? r : t, d = Math.abs(c.d);
    if (d > lim) continue;
    const score = d + c.pri * 1e-3 - (keep ? 1e-4 : 0);
    if (!best || score < best.score) best = { ...c, score };
  }
  return best;
}
/* the row a box is in along axis a: every neighbour that overlaps it on the other axis */
function rowOf(I, b, a) {
  const S = I["s" + a.q], lo = b[a.q] + EPS - S.max, hi = b[a.q] + b[a.z] - EPS, out = [];
  for (let i = lower(S.v, lo); i < S.v.length && S.v[i] < hi; i++) { const n = S.box[i]; if (n[a.q] + n[a.z] > b[a.q] + EPS) out.push(n); }
  return out;
}

/* equal-spacing candidates on one axis: centred between the nearest neighbours either side, or one gap
   from either neighbour for every gap the row already has (so a fourth card lands at the row's spacing) */
function gapCandidates(I, raw, a, r) {
  const row = rowOf(I, raw, a), c = raw[a.p] + raw[a.s] / 2, out = [];
  if (!row.length) return out;
  let L = null, R = null;
  for (const n of row) {
    if (end(n, a) <= c && n[a.p] + n[a.s] / 2 < c && (!L || end(n, a) > end(L, a))) L = n;
    if (n[a.p] >= c && (!R || n[a.p] < R[a.p])) R = n;
  }
  const sorted = row.slice().sort((m, n) => m[a.p] - n[a.p]), gaps = new Set();
  for (let i = 1; i < sorted.length; i++) { const g = sorted[i][a.p] - end(sorted[i - 1], a); if (g > EPS) gaps.add(Math.round(g * 100) / 100); }
  const add = (p, kind) => { const d = p - raw[a.p]; if (Math.abs(d) <= r) out.push({ p, d, pri: 2, kind }); };
  if (L && R) { const space = R[a.p] - end(L, a) - raw[a.s]; if (space >= 0) add(end(L, a) + space / 2, "between"); }
  for (const g of gaps) { if (L) add(end(L, a) + g, "gap"); if (R) add(R[a.p] - g - raw[a.s], "gap"); }
  return out;
}

function alignCandidates(I, raw, a, r, centers) {
  const out = [], ax = I[a.p], offs = centers ? [0, raw[a.s] / 2, raw[a.s]] : [0, raw[a.s]];
  offs.forEach((off, li) => {
    for (const i of window_(ax, raw[a.p] + off, r)) {
      const p = ax.v[i] - off;
      out.push({ p, d: p - raw[a.p], pri: (centers && li === 1) || ax.kind[i] === 1 ? 1 : 0, kind: "edge" });
    }
  });
  return out;
}

/* ---------- move ---------- */
/* raw is start + pointer delta, never the last snapped box. o: { zoom, threshold, release, centers,
   spacing, grid, baseline, pixel, mod, shift(axis already constrained) } held: { x, y } from the last frame */
export function snapMove(raw0, I, o = {}, held = {}) {
  const raw = norm(raw0), z = o.zoom ?? 1, t = (o.threshold ?? SNAP.threshold) / z, r = (o.release ?? SNAP.release) / z;
  const out = { ...raw }, snapped = { x: null, y: null };
  for (const k of ["x", "y"]) {
    const a = AX[k];
    if (o.lock === k) continue;                                     // Shift: this axis stays where it started
    let best = null;
    if (!o.mod && I) {
      const cands = alignCandidates(I, raw, a, r, o.centers !== false);
      if (o.spacing !== false) cands.push(...gapCandidates(I, raw, a, r));
      best = pick(cands, held[k], t, r);
    }
    if (best) { out[k] = best.p; snapped[k] = best.kind; }
    else if (!o.mod && k === "y" && o.baseline && raw.baseline != null) out.y = Math.round((raw.y + raw.baseline) / o.baseline) * o.baseline - raw.baseline;
    else if (!o.mod && o.grid) out[k] = Math.round(raw[k] / o.grid) * o.grid;
  }
  const box = { ...round(out, o.pixel ?? 1), id: raw.id, ref: raw.ref };
  return { box, snapped, held: { x: snapped.x ? box.x : null, y: snapped.y ? box.y : null }, ...(o.mod || !I ? { lines: [], gaps: [] } : visuals(I, box, o)) };
}

/* what to draw for a placed box: every line of it that sits exactly on a neighbour's line (the guide
   spans all of them, with a × on each; the centre line only when the edges don't both line up), and
   the gaps of its row that equal one of its own */
export function visuals(I, box, o = {}, axes = { x: [0, 1, 2], y: [0, 1, 2] }) {
  const lines = [], gaps = [];
  for (const k of ["x", "y"]) {
    const a = AX[k], ax = I[k];
    const val = li => box[a.p] + (li === 0 ? 0 : li === 1 ? box[a.s] / 2 : box[a.s]);
    const both = window_(ax, val(0), EPS).length && window_(ax, val(2), EPS).length;
    for (const li of axes[k]) {
      if (li === 1 && (o.centers === false || both)) continue;       // both edges line up: the centre says nothing new
      const v = val(li), hits = window_(ax, v, EPS);
      if (!hits.length) continue;
      const on = [[box, li === 1]], seen = new Set();
      for (const i of hits) if (!seen.has(ax.box[i].id)) { seen.add(ax.box[i].id); on.push([ax.box[i], ax.kind[i] === 1]); }
      let lo = Infinity, hi = -Infinity; const marks = [];
      for (const [b, mid] of on) {
        lo = Math.min(lo, b[a.q]); hi = Math.max(hi, b[a.q] + b[a.z]);
        if (mid) marks.push([b.id, b[a.q] + b[a.z] / 2]); else marks.push([b.id, b[a.q]], [b.id, b[a.q] + b[a.z]]);
      }
      if (!lines.some(l => l.axis === k && Math.abs(l.v - v) < EPS)) lines.push({ axis: k, v, from: lo, to: hi, marks });
    }
    if (o.spacing === false) continue;
    const row = rowOf(I, box, a).filter(n => n.id !== box.id).concat([box]).sort((m, n) => m[a.p] - n[a.p]);
    const pairs = [], me = row.indexOf(box);
    for (let i = 1; i < row.length; i++) { const P = row[i - 1], Q = row[i], g = Q[a.p] - end(P, a); if (g > EPS && Math.abs(i - .5 - me) < (o.reach ?? 6)) pairs.push([P, Q, g]); }   // the 6 nearest gaps each side
    const mine = pairs.filter(([P, Q]) => P === box || Q === box).map(p => p[2]);
    const equal = mine.filter(g => pairs.filter(p => Math.abs(p[2] - g) < EPS).length > 1);
    for (const [P, Q, g] of pairs) {
      if (!equal.some(e => Math.abs(e - g) < EPS)) continue;
      const lo = Math.max(P[a.q], Q[a.q]), hi = Math.min(P[a.q] + P[a.z], Q[a.q] + Q[a.z]);
      const [c1, c2] = hi > lo ? [lo, hi] : P[a.z] < Q[a.z] ? [P[a.q], P[a.q] + P[a.z]] : [Q[a.q], Q[a.q] + Q[a.z]];
      gaps.push({ axis: k, from: end(P, a), to: Q[a.p], c1, c2, value: g, ids: [P.id, Q.id] });
    }
  }
  return { lines, gaps };
}

/* ---------- resize ---------- */
/* the dragged edges follow the pointer from the start box; each snaps to neighbours' edges and centres,
   or to a neighbour's width / height. Shift keeps the start's aspect ratio (only the leading axis snaps),
   Alt resizes from the centre. Flipping past the opposite edge works. */
export function snapResize(start0, { dx = 0, dy = 0 }, handle = "se", I, o = {}, held = {}) {
  const S = norm(start0), z = o.zoom ?? 1, t = (o.threshold ?? SNAP.threshold) / z, r = (o.release ?? SNAP.release) / z;
  const E = handle.includes("e"), W = handle.includes("w"), Sd = handle.includes("s"), N = handle.includes("n");
  const e = { x1: S.x, x2: S.x + S.w, y1: S.y, y2: S.y + S.h }, cx = S.x + S.w / 2, cy = S.y + S.h / 2;
  if (E) e.x2 += dx; if (W) e.x1 += dx; if (Sd) e.y2 += dy; if (N) e.y1 += dy;
  if (o.alt) { if (E) e.x1 = 2 * cx - e.x2; if (W) e.x2 = 2 * cx - e.x1; if (Sd) e.y1 = 2 * cy - e.y2; if (N) e.y2 = 2 * cy - e.y1; }
  const ratio = S.w / S.h, corner = (E || W) && (N || Sd);
  let lead = null;
  if (o.shift) lead = corner ? (Math.abs((e.x2 - e.x1) / S.w - 1) >= Math.abs((e.y2 - e.y1) / S.h - 1) ? "x" : "y") : (E || W ? "x" : "y");
  const snapped = { x: null, y: null };
  const edge = k => (k === "x" ? (E ? "x2" : W ? "x1" : null) : (Sd ? "y2" : N ? "y1" : null));
  for (const k of ["x", "y"]) {
    const which = edge(k);
    if (!which || o.mod || !I || (lead && lead !== k)) continue;
    const a = AX[k], v = e[which], c = k === "x" ? cx : cy, far = which.endsWith("2") ? e[which.replace("2", "1")] : e[which.replace("1", "2")];
    const cands = window_(I[k], v, r).map(i => ({ p: I[k].v[i], d: I[k].v[i] - v, pri: I[k].kind[i] === 1 ? 1 : 0, kind: "edge" }));
    if (o.sizes !== false) for (const b of I.boxes) {
      const size = b[a.s], p = o.alt ? c + (which.endsWith("2") ? 1 : -1) * size / 2 : far + (which.endsWith("2") ? size : -size);
      if (Math.abs(p - v) <= r) cands.push({ p, d: p - v, pri: 2, kind: "size" });
    }
    const best = pick(cands, held[k], t, r);
    if (best) { e[which] = best.p; if (o.alt) e[which.endsWith("2") ? which.replace("2", "1") : which.replace("1", "2")] = 2 * c - best.p; snapped[k] = best.kind; }
  }
  if (lead) {                                                       // aspect ratio from the leading axis
    if (lead === "x") { const h = Math.abs(e.x2 - e.x1) / ratio; if (o.alt || !(N || Sd)) { e.y1 = cy - h / 2; e.y2 = cy + h / 2; } else if (Sd) e.y2 = e.y1 + h; else e.y1 = e.y2 - h; }
    else { const w = Math.abs(e.y2 - e.y1) * ratio; if (o.alt || !(E || W)) { e.x1 = cx - w / 2; e.x2 = cx + w / 2; } else if (E) e.x2 = e.x1 + w; else e.x1 = e.x2 - w; }
  }
  const x = Math.min(e.x1, e.x2), y = Math.min(e.y1, e.y2);
  const box = { ...round({ x, y, w: Math.abs(e.x2 - e.x1), h: Math.abs(e.y2 - e.y1) }, o.pixel ?? 1), id: S.id, ref: S.ref };
  const res = { box, snapped, held: { x: snapped.x ? (E ? box.x + box.w : box.x) : null, y: snapped.y ? (Sd ? box.y + box.h : box.y) : null }, lines: [], gaps: [], sizes: [] };
  if (o.mod || !I) return res;
  const ax = { x: E ? [2] : W ? [0] : [], y: Sd ? [2] : N ? [0] : [] };
  res.lines = visuals(I, box, { ...o, spacing: false }, ax).lines;
  for (const k of ["x", "y"]) {
    const a = AX[k];
    if (!ax[k].length && !(lead && o.shift)) continue;
    const same = I.boxes.filter(b => Math.abs(b[a.s] - box[a.s]) < EPS);
    if (same.length) res.sizes.push({ axis: k, value: box[a.s], boxes: [box, ...same] });
  }
  return res;
}

/* ---------- measure (Alt) ---------- */
/* distances from a to b: the gap on each axis they're apart on (with a dashed extension when they don't
   overlap on the other), or the four insets when one contains the other or they intersect */
export function measure(a0, b0) {
  const a = norm(a0), b = norm(b0), lines = [], dashes = [];
  const A = { x1: a.x, y1: a.y, x2: a.x + a.w, y2: a.y + a.h }, B = { x1: b.x, y1: b.y, x2: b.x + b.w, y2: b.y + b.h };
  const H = (x1, x2, y, k) => { if (Math.abs(x2 - x1) > EPS) lines.push({ k, axis: "x", from: Math.min(x1, x2), to: Math.max(x1, x2), at: y, value: Math.abs(x2 - x1) }); };
  const V = (y1, y2, x, k) => { if (Math.abs(y2 - y1) > EPS) lines.push({ k, axis: "y", from: Math.min(y1, y2), to: Math.max(y1, y2), at: x, value: Math.abs(y2 - y1) }); };
  const apartX = B.x1 >= A.x2 || B.x2 <= A.x1, apartY = B.y1 >= A.y2 || B.y2 <= A.y1;
  const cx = a.x + a.w / 2, cy = a.y + a.h / 2;
  if (!apartX && !apartY) {                                         // nested or intersecting: the four insets
    H(Math.min(A.x1, B.x1), Math.max(A.x1, B.x1), cy, "l"); H(Math.min(A.x2, B.x2), Math.max(A.x2, B.x2), cy, "r");
    V(Math.min(A.y1, B.y1), Math.max(A.y1, B.y1), cx, "t"); V(Math.min(A.y2, B.y2), Math.max(A.y2, B.y2), cx, "b");
  } else {
    if (apartX) {
      const lo = Math.max(A.y1, B.y1), hi = Math.min(A.y2, B.y2), y = hi > lo ? (lo + hi) / 2 : cy, bx = B.x1 >= A.x2 ? B.x1 : B.x2;
      H(B.x1 >= A.x2 ? A.x2 : A.x1, bx, y, "x");
      if (!(hi > lo)) dashes.push({ k: "dx", x1: bx, y1: y, x2: bx, y2: B.y1 > A.y2 ? B.y1 : B.y2 });
    }
    if (apartY) {
      const lo = Math.max(A.x1, B.x1), hi = Math.min(A.x2, B.x2), x = hi > lo ? (lo + hi) / 2 : cx, by = B.y1 >= A.y2 ? B.y1 : B.y2;
      V(B.y1 >= A.y2 ? A.y2 : A.y1, by, x, "y");
      if (!(hi > lo)) dashes.push({ k: "dy", x1: x, y1: by, x2: B.x1 > A.x2 ? B.x1 : B.x2, y2: by });
    }
  }
  return { lines, dashes, target: b };
}

/* ---------- the overlay: screen-space SVG for lines, HTML pills for numbers ---------- */
const NS = "http://www.w3.org/2000/svg";
const STYLE = `.sg-overlay{position:absolute;inset:0;pointer-events:none;overflow:visible}
.sg-overlay>svg{position:absolute;left:0;top:0;width:1px;height:1px;overflow:visible}
.sg-overlay>.sg-pills{position:absolute;left:0;top:0}`;
let styled;
function css() {
  if (styled || typeof document === "undefined") return;
  styled = document.createElement("style"); styled.textContent = STYLE; document.head.prepend(styled);
}

export function guides(root, opts = {}) {
  css();
  const o = { ...SNAP, centers: true, spacing: true, sizes: true, grid: 0, baseline: 0, pixel: 1, labels: fmt, view: { zoom: 1, x: 0, y: 0 }, ...opts };
  const view = () => (typeof o.view === "function" ? o.view() : o.view);
  root.classList.add("sg-overlay");
  const svg = document.createElementNS(NS, "svg"), pills = document.createElement("div");
  svg.setAttribute("aria-hidden", "true"); pills.className = "sg-pills"; pills.setAttribute("aria-hidden", "true");
  const layer = n => { const g = document.createElementNS(NS, "g"); g.setAttribute("class", n); svg.append(g); return g; };
  const L = { band: layer("sg-bands"), line: layer("sg-lines"), sel: layer("sg-sels") };
  root.append(svg, pills);

  /* keyed elements: a guide that stays keeps its element (no re-fade while you slide along it);
     new ones fade in 80 ms, gone ones fade out 160 ms */
  const live = new Map();
  const make = p => {
    if (p.t === "pill") { const d = document.createElement("div"); pills.append(d); return d; }
    const el = document.createElementNS(NS, p.t === "rect" || p.t === "handle" ? "rect" : "path");
    (p.t === "rect" && p.layer !== "sel" ? L.band : p.t === "handle" || p.layer === "sel" ? L.sel : L.line).append(el);
    return el;
  };
  const fade = (el, from, to, ms, ease) => (reduced() || !el.animate ? null : el.animate([{ opacity: from }, { opacity: to }], { duration: ms, easing: ease }));
  const S = v => { const { zoom = 1, x = 0, y = 0 } = view(); return [v[0] * zoom + x, v[1] * zoom + y]; };
  const px = v => Math.round(v) + .5;                                // 1 px lines on the pixel grid
  function paint(el, p) {
    const cls = p.cls;
    if (el.getAttribute("class") !== cls) el.setAttribute("class", cls);
    if (p.t === "pill") {
      const [x, y] = S([p.x, p.y]); el.style.transform = `translate(${Math.round(x)}px, ${Math.round(y)}px)`;
      if (el.dataset.side !== p.side) el.dataset.side = p.side;
      if (el.textContent !== p.text) el.textContent = p.text;
      return;
    }
    if (p.t === "rect") {
      const [x1, y1] = S([p.x, p.y]), [x2, y2] = S([p.x + p.w, p.y + p.h]);
      const r = p.layer === "sel" ? [px(x1), px(y1), Math.max(0, Math.round(x2) - Math.round(x1) - 1), Math.max(0, Math.round(y2) - Math.round(y1) - 1)]
        : [Math.round(x1), Math.round(y1), Math.max(0, Math.round(x2) - Math.round(x1)), Math.max(0, Math.round(y2) - Math.round(y1))];
      ["x", "y", "width", "height"].forEach((k, i) => el.setAttribute(k, r[i]));
      return;
    }
    if (p.t === "handle") { const [x, y] = S([p.x, p.y]); el.setAttribute("x", Math.round(x) - 3.5); el.setAttribute("y", Math.round(y) - 3.5); el.setAttribute("width", 7); el.setAttribute("height", 7); return; }
    let d = "";
    if (p.t === "line") { const [x1, y1] = S([p.x1, p.y1]), [x2, y2] = S([p.x2, p.y2]); d = p.x1 === p.x2 ? `M${px(x1)} ${Math.round(y1)}V${Math.round(y2)}` : `M${Math.round(x1)} ${px(y1)}H${Math.round(x2)}`; }
    else if (p.t === "mark") { const [x, y] = S([p.x, p.y]), X = px(x), Y = px(y); d = `M${X - 2.5} ${Y - 2.5}l5 5M${X + 2.5} ${Y - 2.5}l-5 5`; }
    else if (p.t === "ticks") { const [x1, y1] = S([p.x1, p.y1]), [x2, y2] = S([p.x2, p.y2]); d = p.axis === "x" ? `M${px(x1)} ${px(y1) - 3.5}v7M${px(x2) - 1} ${px(y1) - 3.5}v7` : `M${px(x1) - 3.5} ${px(y1)}h7M${px(x1) - 3.5} ${px(y2) - 1}h7`; }
    if (el.getAttribute("d") !== d) el.setAttribute("d", d);
  }
  /* the opacity an element is at right now, from its fade's own timing (no style read, so no layout flush
     however many guides change in one frame) */
  const now = e => {
    const a = e.out ?? e.in, p = a && a.playState !== "finished" ? a.effect.getComputedTiming().progress : null;
    if (p == null) return e.out ? 0 : 1;
    return e.from + ((e.out ? 0 : 1) - e.from) * p;
  };
  function render(list) {
    const seen = new Set();
    for (const p of list) {
      seen.add(p.k);
      let e = live.get(p.k);
      if (!e) { e = { el: make(p), out: null, from: 0 }; live.set(p.k, e); paint(e.el, p); e.in = fade(e.el, 0, 1, T.in, "linear"); continue; }
      if (e.out) { e.from = now(e); e.out.cancel(); e.out = null; e.el.style.opacity = ""; e.in = fade(e.el, e.from, 1, T.in, "linear"); }
      paint(e.el, p);
    }
    for (const [k, e] of live) if (!seen.has(k) && !e.out) {
      e.from = now(e); e.in?.cancel(); e.in = null; e.el.style.opacity = "0";
      e.out = fade(e.el, e.from, 0, T.out, IN);
      const gone = () => { if (live.get(k) === e && e.el.style.opacity === "0") { e.el.remove(); live.delete(k); } };
      e.out ? (e.out.onfinish = gone) : gone();
    }
  }

  /* primitives for one frame */
  const prims = [];
  const P = p => prims.push(p);
  function drawSelection(b, label = true) {
    P({ k: "sel", t: "rect", layer: "sel", cls: "sg-sel", x: b.x, y: b.y, w: b.w, h: b.h });
    [[0, 0], [1, 0], [0, 1], [1, 1]].forEach(([i, j]) => P({ k: `hd${i}${j}`, t: "handle", cls: "sg-handle", x: b.x + i * b.w, y: b.y + j * b.h }));
    if (label) P({ k: "size", t: "pill", cls: "sg-pill sg-size", side: "below", x: b.x + b.w / 2, y: b.y + b.h, text: `${o.labels(b.w)} × ${o.labels(b.h)}` });
  }
  function drawLines(lines) {
    for (const l of lines) {
      const k = `l${l.axis}${Math.round(l.v * 2)}`;
      P(l.axis === "x" ? { k, t: "line", cls: "sg-line", x1: l.v, y1: l.from, x2: l.v, y2: l.to } : { k, t: "line", cls: "sg-line", x1: l.from, y1: l.v, x2: l.to, y2: l.v });
      l.marks.forEach(([id, c], i) => P({ k: `${k}m${id}${i}`, t: "mark", cls: "sg-mark", x: l.axis === "x" ? l.v : c, y: l.axis === "x" ? c : l.v }));
    }
  }
  /* a distance: line, end ticks, pill; gaps also get the soft band */
  function drawSpan(k, axis, from, to, at, value, band, side = "center") {
    if (band) P(axis === "x" ? { k: k + "b", t: "rect", cls: "sg-band", x: from, y: band[0], w: to - from, h: band[1] - band[0] } : { k: k + "b", t: "rect", cls: "sg-band", x: band[0], y: from, w: band[1] - band[0], h: to - from });
    const seg = axis === "x" ? { x1: from, y1: at, x2: to, y2: at } : { x1: at, y1: from, x2: at, y2: to };
    P({ k, t: "line", cls: "sg-line", ...seg }); P({ k: k + "t", t: "ticks", cls: "sg-line", axis, ...seg });
    P({ k: k + "p", t: "pill", cls: "sg-pill", side, x: (seg.x1 + seg.x2) / 2, y: (seg.y1 + seg.y2) / 2, text: o.labels(value) });
  }
  function drawGaps(gaps) {
    for (const g of gaps) drawSpan(`g${g.axis}${g.ids.join("-")}`, g.axis, g.from, g.to, (g.c1 + g.c2) / 2, g.value, [g.c1, g.c2]);
  }
  /* equal sizes: a measured span 10 screen px outside each box, on the side away from the selection
     (the selection's own on its right, or above it), its pill outside the span so it never covers an edge */
  function drawSizes(sizes) {
    const { zoom = 1 } = view(), off = 10 / zoom;
    for (const s of sizes) {
      const me = s.boxes[0], mx = me.x + me.w / 2, my = me.y + me.h / 2;
      for (const b of s.boxes) {
        if (s.axis === "y") { const left = b !== me && b.x + b.w / 2 < mx; drawSpan(`s${s.axis}${b.id}`, "y", b.y, b.y + b.h, left ? b.x - off : b.x + b.w + off, s.value, null, left ? "left" : "right"); }
        else { const below = b !== me && b.y + b.h / 2 > my; drawSpan(`s${s.axis}${b.id}`, "x", b.x, b.x + b.w, below ? b.y + b.h + off : b.y - off, s.value, null, below ? "below-span" : "above"); }
      }
    }
  }

  let G = null, sel = null, last = null;
  const tFor = type => o[type] ?? o.threshold;
  const opt = (m, extra = {}) => {
    const z = view().zoom ?? 1, t = tFor(G?.type);
    return { ...o, zoom: z, threshold: t, release: t + (o.release - o.threshold), mod: m.mod, ...extra };
  };
  const api = {
    get gesture() { return G; },
    get zoom() { return view().zoom ?? 1; },
    /* once per gesture: the start box (rounded) and the neighbours, sorted. Pass only what can snap:
       siblings on screen, plus the parent frame (its edges and centre snap too) */
    begin(selected, others = [], { mode = "move", handle = "se", pointerType = "mouse", parent = null, viewport = null } = {}) {
      const start = { ...round(norm(selected), o.pixel), id: selected.id ?? "sel" };
      let list = others.map(norm).filter(b => b.id !== start.id);
      if (viewport) list = list.filter(b => b.x < viewport.x + viewport.w && b.x + b.w > viewport.x && b.y < viewport.y + viewport.h && b.y + b.h > viewport.y);
      if (parent) list.push(norm({ ...parent, id: parent.id ?? "parent" }));
      G = { start, I: index(list, o), held: {}, mode, handle, type: pointerType };
      last = null;
      return G;
    },
    move({ dx = 0, dy = 0 } = {}, e = {}) {
      const m = mods(e), z = view().zoom ?? 1, c = constrain(dx, dy, { shift: m.shift, lock: o.lock, zoom: z });
      const raw = { ...G.start, x: G.start.x + c.dx, y: G.start.y + c.dy };
      const res = snapMove(raw, G.I, opt(m, { lock: c.axis === "x" ? "y" : c.axis === "y" ? "x" : null }), G.held);
      G.held = res.held; last = res; sel = res.box;
      prims.length = 0; drawLines(res.lines); drawGaps(res.gaps); drawSelection(res.box); render(prims);
      return res;
    },
    resize({ dx = 0, dy = 0 } = {}, e = {}, handle = G.handle) {
      const m = mods(e), res = snapResize(G.start, { dx, dy }, handle, G.I, opt(m, { shift: m.shift, alt: m.alt }), G.held);
      G.held = res.held; last = res; sel = res.box;
      prims.length = 0; drawLines(res.lines); drawSizes(res.sizes); drawSelection(res.box); render(prims);
      return res;
    },
    /* the gesture is over: guides fade, the selection stays on the final box. cancel puts it back */
    end({ cancel = false } = {}) {
      const box = cancel || !last ? G?.start : last.box;
      G = null; last = null; if (box) api.select(box); else api.clear();
      return box;
    },
    /* Alt over another object (or the parent frame): red distances, the target outlined */
    measure(selected, target, frame = null) {
      prims.length = 0;
      if (selected) drawSelection(norm(selected), false);
      const goal = target ?? frame;
      if (selected && goal) {
        const m = measure(selected, goal), b = norm(goal);
        if (target) P({ k: "hover", t: "rect", layer: "sel", cls: "sg-hover", x: b.x, y: b.y, w: b.w, h: b.h });
        for (const d of m.dashes) P({ k: "d" + d.k, t: "line", cls: "sg-line sg-dash", ...d });
        for (const l of m.lines) drawSpan("m" + l.k, l.axis, l.from, l.to, l.at, l.value);
      }
      render(prims);
    },
    /* after an arrow-key nudge: show what it now lines up with, briefly (nudges themselves never snap) */
    nudge(box, others = [], parent = null) {
      const I = index(others.map(norm).filter(b => b.id !== box.id).concat(parent ? [norm(parent)] : []), o), b = norm(box), v = visuals(I, b, o);
      prims.length = 0; drawLines(v.lines); drawGaps(v.gaps); drawSelection(b); render(prims);
      clearTimeout(api._t); api._t = setTimeout(() => api.select(sel ?? b), T.flash);
      sel = b; return v;
    },
    select(box) { sel = box; prims.length = 0; if (box) drawSelection(norm(box)); render(prims); },
    clear() { sel = null; prims.length = 0; render(prims); },
    destroy() { clearTimeout(api._t); svg.remove(); pills.remove(); live.clear(); root.classList.remove("sg-overlay"); },
  };
  return api;
}

/* ---------- pointer wiring ---------- */
/* drag(el, opts): pointer capture, a 3 px slop so a click never nudges, one update per animation frame
   however fast pointermove fires, modifiers read on keydown/keyup too (Shift mid-drag re-snaps without
   moving the mouse), Escape puts it back. The runtime never touches your element: apply(box) does.
     guides     the guides() controller            box()      the selected box now (canvas units)
     others()   boxes that can snap (siblings on screen)    parent()  the frame it's in (optional)
     apply(box, result)  move your element (transform) on every frame    commit(box)  write it to the model
     handle     "move" (default), a handle name ("se"), or e => name | null (resize handles)
     cancel()   after Escape (apply(start) has already run) */
export function drag(el, opts) {
  const g = opts.guides, slop = opts.slop ?? SNAP.slop;
  let st = null, raf = 0;
  const update = () => {
    raf = 0;
    if (!st?.last) return;
    const p = st.last, sx = p.clientX - st.ox, sy = p.clientY - st.oy;
    if (!st.moved) {
      if (Math.hypot(sx, sy) < (p.pointerType === "touch" ? slop * 2 : slop)) return;
      st.moved = true;
      g.begin(st.box, opts.others?.() ?? [], { mode: st.handle ? "resize" : "move", handle: st.handle ?? "se", pointerType: st.type, parent: opts.parent?.(), viewport: opts.viewport?.() });
    }
    const z = g.zoom, d = { dx: sx / z, dy: sy / z };
    const res = st.handle ? g.resize(d, st.mods, st.handle) : g.move(d, st.mods);
    opts.apply?.(res.box, res);
  };
  const schedule = () => { if (!raf) raf = requestAnimationFrame(update); };
  const down = e => {
    if (e.button !== 0 || st) return;
    const h = typeof opts.handle === "function" ? opts.handle(e) : opts.handle;
    st = { id: e.pointerId, ox: e.clientX, oy: e.clientY, type: e.pointerType || "mouse", handle: h && h !== "move" ? h : null, box: opts.box(), mods: mods(e), last: null, moved: false };
    try { el.setPointerCapture?.(e.pointerId); } catch {}                // synthetic events have no live pointer
    addEventListener("keydown", key, true); addEventListener("keyup", key, true);
  };
  const move = e => { if (!st || e.pointerId !== st.id) return; st.last = e; st.mods = mods(e); schedule(); };
  const finish = cancel => {
    if (!st) return;
    if (raf) { cancelAnimationFrame(raf); raf = 0; }
    if (!cancel) update();
    const s = st; st = null;
    removeEventListener("keydown", key, true); removeEventListener("keyup", key, true);
    try { el.releasePointerCapture?.(s.id); } catch {}
    if (!s.moved) return;
    const box = g.end({ cancel });
    if (cancel) { opts.apply?.(box, null); opts.cancel?.(); } else opts.commit?.(box);
  };
  const up = e => { if (st && e.pointerId === st.id) { st.last = e; finish(false); } };
  const lost = e => { if (st && e.pointerId === st.id) finish(true); };
  function key(e) {
    if (!st) return;
    if (e.key === "Escape") { e.preventDefault(); e.stopPropagation(); finish(true); return; }
    if (!["Shift", "Alt", "Meta", "Control"].includes(e.key)) return;
    st.mods = mods(e); if (st.moved) schedule();
  }
  el.addEventListener("pointerdown", down); el.addEventListener("pointermove", move); el.addEventListener("pointerup", up);
  el.addEventListener("pointercancel", lost); el.addEventListener("lostpointercapture", lost);
  return {
    get active() { return !!st?.moved; },
    destroy() { finish(true); el.removeEventListener("pointerdown", down); el.removeEventListener("pointermove", move); el.removeEventListener("pointerup", up); el.removeEventListener("pointercancel", lost); el.removeEventListener("lostpointercapture", lost); },
  };
}
