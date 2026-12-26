#!/usr/bin/env node
// Expand shape "parts" into line-illustration paths, so a drawing names its parts
// instead of computing every Bézier corner. Zero dependencies.
//   node shapes.mjs parts.json            → prints { subject, paths } (or an array of them)
// Also imported by render-illustration.mjs, which accepts "parts" wherever it accepts "paths".
import { readFileSync } from "node:fs";

const K = 0.5523; // quarter-circle Bézier handle
const n = v => +v.toFixed(2);
const pt = (x, y) => `${n(x)} ${n(y)}`;

/* rounded rectangle; r defaults to 8 (main contours), use 1–3 for small controls */
function rect([x, y, w, h], r = 8) {
  r = Math.min(r, w / 2, h / 2);
  const k = r * K, X = x + w, Y = y + h;
  if (!r) return `M${pt(x, y)}L${pt(X, y)}L${pt(X, Y)}L${pt(x, Y)}Z`;
  return `M${pt(x, y + r)}C${pt(x, y + r - k)} ${pt(x + r - k, y)} ${pt(x + r, y)}L${pt(X - r, y)}C${pt(X - r + k, y)} ${pt(X, y + r - k)} ${pt(X, y + r)}`
    + `L${pt(X, Y - r)}C${pt(X, Y - r + k)} ${pt(X - r + k, Y)} ${pt(X - r, Y)}L${pt(x + r, Y)}C${pt(x + r - k, Y)} ${pt(x, Y - r + k)} ${pt(x, Y - r)}Z`;
}

function ellipse([cx, cy, rx, ry = rx]) {
  const a = rx * K, b = ry * K;
  return `M${pt(cx, cy - ry)}C${pt(cx + a, cy - ry)} ${pt(cx + rx, cy - b)} ${pt(cx + rx, cy)}C${pt(cx + rx, cy + b)} ${pt(cx + a, cy + ry)} ${pt(cx, cy + ry)}`
    + `C${pt(cx - a, cy + ry)} ${pt(cx - rx, cy + b)} ${pt(cx - rx, cy)}C${pt(cx - rx, cy - b)} ${pt(cx - a, cy - ry)} ${pt(cx, cy - ry)}Z`;
}

/* polyline through points; r rounds every interior corner (and every corner when closed) */
function line(points, r = 0, closed = false) {
  if (!r || points.length < 3) return `M${points.map(p => pt(...p)).join("L")}${closed ? "Z" : ""}`;
  const P = points, m = P.length, corner = i => {
    const [x, y] = P[i], [px, py] = P[(i - 1 + m) % m], [nx, ny] = P[(i + 1) % m];
    const d1 = Math.hypot(x - px, y - py), d2 = Math.hypot(nx - x, ny - y), rr = Math.min(r, d1 / 2, d2 / 2);
    return [[x - (x - px) / d1 * rr, y - (y - py) / d1 * rr], [x, y], [x + (nx - x) / d2 * rr, y + (ny - y) / d2 * rr]];
  };
  if (closed) {
    const cs = P.map((_, i) => corner(i));
    return `M${pt(...cs[0][2])}` + cs.slice(1).concat([cs[0]]).map(([a, c, b]) => `L${pt(...a)}Q${pt(...c)} ${pt(...b)}`).join("") + "Z";
  }
  let d = `M${pt(...P[0])}`;
  for (let i = 1; i < m - 1; i++) { const [a, c, b] = corner(i); d += `L${pt(...a)}Q${pt(...c)} ${pt(...b)}`; }
  return d + `L${pt(...P[m - 1])}`;
}

/* arc in degrees: 0 = right, 90 = bottom (screen y down), drawn from → to */
function arcPath([cx, cy, r, from, to]) {
  const rad = d => d * Math.PI / 180, sweep = to - from, segs = Math.max(1, Math.ceil(Math.abs(sweep) / 90));
  const step = rad(sweep / segs), h = 4 / 3 * Math.tan(step / 4) * r;
  let a = rad(from), d = `M${pt(cx + r * Math.cos(a), cy + r * Math.sin(a))}`;
  for (let i = 0; i < segs; i++) {
    const b = a + step;
    d += `C${pt(cx + r * Math.cos(a) - h * Math.sin(a), cy + r * Math.sin(a) + h * Math.cos(a))} ${pt(cx + r * Math.cos(b) + h * Math.sin(b), cy + r * Math.sin(b) - h * Math.cos(b))} ${pt(cx + r * Math.cos(b), cy + r * Math.sin(b))}`;
    a = b;
  }
  return d;
}

/* an open arrowhead whose tip sits at (x, y), pointing along angle (radians) */
function head(x, y, angle, size) {
  const arm = s => [x - size * Math.cos(angle + s), y - size * Math.sin(angle + s)];
  return `M${pt(...arm(0.7))}L${pt(x, y)}L${pt(...arm(-0.7))}`;
}

/* check: short descending entry, longer rising exit, inside the box [x, y, size] */
const check = ([x, y, s]) => line([[x, y + s * 0.55], [x + s * 0.32, y + s * 0.87], [x + s, y]], Math.max(1, s * 0.06));
const cross = ([cx, cy, s]) => `M${pt(cx - s / 2, cy - s / 2)}L${pt(cx + s / 2, cy + s / 2)}M${pt(cx - s / 2, cy + s / 2)}L${pt(cx + s / 2, cy - s / 2)}`;
/* chevron pointing right/left/up/down, tip at (x, y) */
function chevron([x, y, s], dir = "right") {
  const a = { right: 0, down: Math.PI / 2, left: Math.PI, up: -Math.PI / 2 }[dir];
  return head(x, y, a, s);
}

function shift(d, dx, dy) {
  let i = 0;
  return d.replace(/-?\d+(?:\.\d+)?/g, v => n(+v + (i++ % 2 ? dy : dx)));
}

/* one part → its paths (back copy first, then the shape, then any arrowheads) */
function expand(part, depth) {
  const out = [], tone = part.tone ?? "primary";
  let d, closed = !!(part.rect || part.circle || part.ellipse);
  if (part.rect) d = rect(part.rect, part.r ?? 8);
  else if (part.circle) d = ellipse([part.circle[0], part.circle[1], part.circle[2]]);
  else if (part.ellipse) d = ellipse(part.ellipse);
  else if (part.line) { d = line(part.line, part.r ?? 0, !!part.closed); closed = !!part.closed; }
  else if (part.arc) d = arcPath(part.arc);
  else if (part.check) d = check(part.check);
  else if (part.cross) d = cross(part.cross);
  else if (part.chevron) d = chevron(part.chevron, part.dir);
  else if (part.path) { d = part.path; closed = /Z\s*$/.test(d); }
  else if (part.matrix) {
    const [x, y, cols, rows] = part.matrix, { matrix, back, solid, arrow, ...opts } = part;
    return [{ matrix: { x, y, ...(cols ? { cols, rows } : {}), mode: "twinkle", ...opts }, tone: part.tone ?? "primary" }];
  }
  else throw new Error(`unknown part: ${JSON.stringify(part)}`);
  if (part.solid && !closed) throw new Error(`only a closed shape can be solid: ${JSON.stringify(part)}`);
  if (part.back) out.push({ d: shift(d, ...(Array.isArray(part.back) ? part.back : depth)), tone: "secondary", occludes: false });
  out.push({ d, tone, occludes: !!part.solid });

  const arrow = part.arrow, size = part.arrowSize ?? 6;
  if (arrow && (part.arc || part.line)) {
    const ends = [];
    if (part.arc) {
      const [cx, cy, r, from, to] = part.arc, rad = v => v * Math.PI / 180, dir = Math.sign(to - from);
      ends.push(["end", cx + r * Math.cos(rad(to)), cy + r * Math.sin(rad(to)), rad(to) + dir * Math.PI / 2]);
      ends.push(["start", cx + r * Math.cos(rad(from)), cy + r * Math.sin(rad(from)), rad(from) - dir * Math.PI / 2]);
    } else {
      const P = part.line, [a, b] = P.slice(-2), [c, e] = P.slice(0, 2);
      ends.push(["end", b[0], b[1], Math.atan2(b[1] - a[1], b[0] - a[0])]);
      ends.push(["start", c[0], c[1], Math.atan2(c[1] - e[1], c[0] - e[0])]);
    }
    for (const [which, x, y, ang] of ends) if (arrow === which || arrow === "both") out.push({ d: head(x, y, ang, size), tone, occludes: false });
  }
  return out;
}

/* ---- isometric view (2:1, like Linear's figures): x runs right-down, y left-down, z up ---- */
const ZK = 1.2247; // vertical scale that keeps x, y and z equally long in a 2:1 dimetric view
const iso = ([x, y, z]) => [x - y, (x + y) / 2 - ZK * z];
const mapPath = (d, f) => { const v = d.match(/-?\d+(?:\.\d+)?/g).map(Number); let i = 0; return d.replace(/-?\d+(?:\.\d+)?/g, () => { const k = i++; return k % 2 ? n(f(v[k - 1], v[k])[1]) : n(f(v[k], v[k + 1])[0]); }); };

/* parse an absolute M/L/C/Q/Z path into segments of points */
function segments(d) {
  const segs = []; let cur, start;
  for (const [, cmd, raw] of d.matchAll(/([MLCQZ])([^MLCQZ]*)/g)) {
    const v = (raw.match(/-?\d+(?:\.\d+)?/g) ?? []).map(Number), P = []; for (let i = 0; i < v.length; i += 2) P.push([v[i], v[i + 1]]);
    if (cmd === "M") { if (segs.length) throw new Error("only a single closed outline can be extruded (h)"); cur = start = P[0]; P.slice(1).forEach(p => { segs.push([cur, p]); cur = p; }); }
    else if (cmd === "Z") { if (Math.hypot(cur[0] - start[0], cur[1] - start[1]) > 0.01) segs.push([cur, start]); cur = start; }
    else { const k = cmd === "L" ? 1 : cmd === "Q" ? 2 : 3; for (let i = 0; i < P.length; i += k) { segs.push([cur, ...P.slice(i, i + k)]); cur = P[i + k - 1]; } }
  }
  return segs;
}
const lerp = (a, b, t) => [a[0] + (b[0] - a[0]) * t, a[1] + (b[1] - a[1]) * t];
function split(seg, t) { // de Casteljau
  let pts = seg, left = [pts[0]], right = [pts[pts.length - 1]];
  while (pts.length > 1) { pts = pts.slice(1).map((p, i) => lerp(pts[i], p, t)); left.push(pts[0]); right.unshift(pts[pts.length - 1]); }
  return [left, right];
}
/* split every curve where its screen x (x − y) turns, so the silhouette's sides land on nodes */
function splitAtTurns(segs) {
  const f = p => p[0] - p[1], out = [];
  for (let seg of segs) {
    const F = seg.map(f); let ts = [];
    if (seg.length === 3) { const den = F[0] - 2 * F[1] + F[2]; if (Math.abs(den) > 1e-9) ts = [(F[0] - F[1]) / den]; }
    if (seg.length === 4) {
      const a = F[1] - F[0], b = F[2] - F[1], c = F[3] - F[2], A = a - 2 * b + c, B = 2 * (b - a), disc = B * B - 4 * A * a;
      if (Math.abs(A) < 1e-9) { if (Math.abs(B) > 1e-9) ts = [-a / B]; } else if (disc >= 0) ts = [(-B - Math.sqrt(disc)) / (2 * A), (-B + Math.sqrt(disc)) / (2 * A)];
    }
    ts = ts.filter(t => t > 0.001 && t < 0.999).sort((p, q) => p - q);
    let last = 0;
    for (const t of ts) { const [l, r] = split(seg, (t - last) / (1 - last)); out.push(l); seg = r; last = t; }
    out.push(seg);
  }
  return out;
}
const draw = (segs, f, move = true) => (move ? `M${pt(...f(segs[0][0]))}` : "") + segs.map(s => (s.length === 2 ? "L" : s.length === 3 ? "Q" : "C") + s.slice(1).map(p => pt(...f(p))).join(" ")).join("");

/* one closed top-plane outline at height z, extruded h units up, as a single solid: the walls that face
   the viewer (one ribbon per run, back ones first) and then the whole top face, so a non-convex outline
   (a bubble with its tail, a cloud) has no seams; only real creases show */
function extrude(d, z, h) {
  let segs = splitAtTurns(segments(d));
  const area = segs.reduce((s, q) => s + q[0][0] * q[q.length - 1][1] - q[q.length - 1][0] * q[0][1], 0);
  if (area < 0) segs = segs.map(q => [...q].reverse()).reverse(); // clockwise on screen (y down)
  const sx = p => p[0] - p[1], facing = q => sx(q[q.length - 1]) < sx(q[0]) - 1e-6, m = segs.length;
  let s0 = segs.findIndex((q, i) => facing(q) && !facing(segs[(i - 1 + m) % m]));
  const runs = [];
  if (s0 < 0) s0 = 0;
  for (let k = 0, run = null; k < m; k++) {
    const q = segs[(s0 + k) % m];
    if (facing(q)) { (run ??= runs[runs.push([]) - 1]).push(q); } else run = null;
  }
  const top = p => iso([p[0], p[1], z + h]), bottom = p => iso([p[0], p[1], z]);
  const depth = run => run.reduce((t, q) => t + q[0][0] + q[0][1], 0) / run.length;
  const ribbon = run => draw(run, top) + `L${pt(...bottom(run[run.length - 1].at(-1)))}` + draw(run.map(q => [...q].reverse()).reverse(), bottom, false) + "Z";
  return [...runs.sort((p, q) => depth(p) - depth(q)).map(run => ({ d: ribbon(run), tone: "primary", occludes: true })),
    { d: draw(segs, top) + "Z", tone: "primary", occludes: true }];
}

/* a part in the isometric view: drawn on the top plane at height z (default), or with plane "xz"
   on the upright face at y = at, where v runs down from height z */
function expandIso(part) {
  const z = part.z ?? 0, at = part.at ?? 0;
  const world = part.plane === "xz" ? (u, v) => [u, at, z - v] : (u, v) => [u, v, z];
  const map = (u, v) => iso(world(u, v));
  const { back, solid, h, z: _z, plane, at: _at, ...flat } = part;
  if (part.matrix) {
    const [m] = expand(flat, [0, 0]), o = map(0, 0), ex = map(1, 0), ey = map(0, 1);
    return [{ ...m, matrix: { ...m.matrix, affine: [ex[0] - o[0], ex[1] - o[1], ey[0] - o[0], ey[1] - o[1], o[0], o[1]] } }];
  }
  if (h) {
    if (part.plane === "xz") throw new Error("extrude (h) only from the top plane");
    const [shape, ...rest] = expand({ ...flat, arrow: undefined }, [0, 0]);
    if (!/Z\s*$/.test(shape.d)) throw new Error(`only a closed shape can be extruded: ${JSON.stringify(part)}`);
    return extrude(shape.d, z, h);
  }
  return expand({ ...flat, ...(solid ? { solid } : {}) }, [0, 0]).map(p => ({ ...p, d: mapPath(p.d, map) }));
}

/* scale and center an isometric drawing into the drawing area (x 28–212, y 22–158) */
function fit(paths) {
  let x0 = Infinity, y0 = Infinity, x1 = -Infinity, y1 = -Infinity;
  const add = (x, y) => { x0 = Math.min(x0, x); x1 = Math.max(x1, x); y0 = Math.min(y0, y); y1 = Math.max(y1, y); };
  const corners = m => { const [a, b, c, d, e, f] = m.affine, cols = m.cols ?? (m.digits[0].length * 4 - 1), rows = m.rows ?? 5, p = m.pitch ?? 6, r = m.r ?? 1.3;
    return [[-r, -r], [(cols - 1) * p + r, -r], [-r, (rows - 1) * p + r], [(cols - 1) * p + r, (rows - 1) * p + r]].map(([u, v]) => [a * (m.x + u) + c * (m.y + v) + e, b * (m.x + u) + d * (m.y + v) + f]); };
  for (const p of paths) {
    if (p.matrix) corners(p.matrix).forEach(q => add(...q));
    else { const v = p.d.match(/-?\d+(?:\.\d+)?/g).map(Number); for (let i = 0; i < v.length; i += 2) add(v[i], v[i + 1]); }
  }
  const s = Math.min(184 / (x1 - x0), 136 / (y1 - y0)), tx = 120 - s * (x0 + x1) / 2, ty = 90 - s * (y0 + y1) / 2;
  return paths.map(p => {
    if (!p.matrix) return { ...p, d: mapPath(p.d, (x, y) => [s * x + tx, s * y + ty]) };
    const [a, b, c, d, e, f] = p.matrix.affine;
    return { ...p, matrix: { ...p.matrix, affine: [a * s, b * s, c * s, d * s, e * s + tx, f * s + ty].map(n) } };
  });
}

export function expandParts(ill) {
  if (!ill || ill.paths || !Array.isArray(ill.parts)) return ill;
  if (ill.view === "iso") return { subject: ill.subject, paths: fit(ill.parts.flatMap(expandIso)) };
  const depth = ill.depth ?? [5, 6];
  return { subject: ill.subject, paths: ill.parts.flatMap(p => expand(p, depth)) };
}

if (import.meta.url === `file://${process.argv[1]}`) {
  const file = process.argv[2];
  if (!file) { console.error("usage: shapes.mjs parts.json"); process.exit(2); }
  const data = JSON.parse(readFileSync(file, "utf8"));
  const conv = x => x.illustration ? { ...x, illustration: expandParts(x.illustration) } : expandParts(x);
  console.log(JSON.stringify(Array.isArray(data) ? data.map(conv) : conv(data), null, 1));
}
