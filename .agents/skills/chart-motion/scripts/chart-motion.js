// chart-motion.js — charts that move with the data instead of redrawing: lines that morph between
// datasets (time-aligned, so a range switch reads as the camera moving, and resampled for any two
// paths), axes that rescale on the same clock as the data with ticks that glide, fade in and fade out,
// bars that grow from their baseline once and then only ever move from where they are, rows that
// re-sort by gliding, a crosshair that snaps to the nearest point and glides between points with its
// tooltip riding along, legends that toggle series while the rest rescale, number labels that roll
// only the digits that changed, and live data that scrolls at a constant speed without a jump per
// tick. Pair it with chart-motion.css. Zero dependencies, plain SVG and HTML.
//
//   import { scale, axis, series, crosshair } from "./chart-motion.js";
//   const x = scale([t0, t1], [0, 640]), y = scale(domain(values), [220, 0]);
//   const xa = axis(gx, { scale: x, orient: "bottom", time: true }), ya = axis(gy, { scale: y, grid: 640 });
//   const s = series(path, { x, y, area, dot });  s.update(data);                 first draw, no motion
//   s.update(next, { x: x2, y: y2 }); xa.update(x2); ya.update(y2);               one clock, 480 ms
//   crosshair(svg, { at: i => ({ x, ys }), count, guide, dots, tip, render })     nearest point, glides
//
// Every function that animates returns its Animation objects (Web Animations), so a test or a demo
// can pause them and set currentTime to scrub. Under prefers-reduced-motion nothing glides, morphs,
// rolls or scrolls: every state still changes at once, and the crosshair still reads out values.

export const EASE = "cubic-bezier(.65,0,.25,1)", OUT = "cubic-bezier(.2,0,0,1)", IN = "cubic-bezier(.4,0,1,1)", LINEAR = "linear";
export const T = {
  morph: 480,       // line, area, axis and bars when the data or the range changes
  enter: 560,       // bars growing from the baseline the first time, ease-out
  stagger: 24,      // between bars on enter, capped by staggerMax
  staggerMax: 240,
  sort: 420,        // rows or bars gliding to a new rank
  follow: 120,      // the crosshair guide and dots, from point to point
  tip: 160,         // the tooltip, a beat behind the guide
  show: 120,        // crosshair in
  hide: 160,        // crosshair out
  grace: 80,        // pointer leaves: wait this long before hiding (it may come straight back)
  flip: 200,        // the tooltip changing sides
  fade: 200,        // a series hidden or shown from the legend
  roll: 320,        // a changing number, per digit
  rollFast: 160,    // the same inside a moving tooltip
  rescale: 600,     // a live chart's y axis
};
const SVG = "http://www.w3.org/2000/svg";
const reducedQuery = typeof matchMedia === "function" ? matchMedia("(prefers-reduced-motion: reduce)") : null;
export const reduced = () => !!reducedQuery?.matches;
const clamp = (v, a, b) => Math.min(b, Math.max(a, v));
const lerp = (a, b, p) => a + (b - a) * p;
const r2 = v => Math.round(v * 100) / 100;
const dur = ms => reduced() ? 0 : ms;

/* ---------- easing, evaluated in JS where a morph is interrupted half way ---------- */
const bezier = (x1, y1, x2, y2) => t => {
  if (t <= 0) return 0; if (t >= 1) return 1;
  const B = (a, b, s) => 3 * a * s * (1 - s) ** 2 + 3 * b * s * s * (1 - s) + s ** 3;
  let lo = 0, hi = 1; for (let i = 0; i < 28; i++) { const m = (lo + hi) / 2; B(x1, x2, m) < t ? lo = m : hi = m; }
  return B(y1, y2, (lo + hi) / 2);
};
const curves = new Map();
export function ease(easing = EASE) {
  if (typeof easing === "function") return easing;
  if (!curves.has(easing)) {
    const m = String(easing).match(/cubic-bezier\(([^)]+)\)/);
    curves.set(easing, m ? bezier(...m[1].split(",").map(Number)) : easing === "ease-out" ? bezier(0, 0, .58, 1) : t => t);
  }
  return curves.get(easing);
}
/* how far an animation has come, eased: 0 before it starts, 1 when it's done or missing */
const progress = (a, easing) => {
  if (!a || a.playState === "finished" || a.playState === "idle") return 1;
  const { duration, delay = 0 } = a.effect.getTiming(), t = (a.currentTime ?? 0) - delay;
  return ease(easing)(clamp(duration ? t / duration : 1, 0, 1));
};

/* ---------- scales: px = k·v + b, so two scales interpolate exactly ---------- */
export function scale(domain, range) {
  const [d0, d1] = domain.map(Number), [r0, r1] = range;
  const k = (r1 - r0) / ((d1 - d0) || 1), b = r0 - k * d0;
  return affine(k, b, [d0, d1], [r0, r1]);
}
function affine(k, b, domain, range) {
  const s = v => k * v + b;
  Object.assign(s, { k, b, domain, range, invert: px => (px - b) / k, copy: () => affine(k, b, domain, range) });
  return s;
}
/* the scale a morph is showing p of the way from a to b (pixel maps lerp, domains follow) */
export function lerpScale(a, b, p) {
  const k = lerp(a.k, b.k, p), c = lerp(a.b, b.b, p), r = b.range;
  return affine(k, c, r.map(px => (px - c) / k), r);
}

/* nice steps: 1, 2, 2.5, 5 × 10^n. ticks() lands on them; domain() rounds a range out to them */
const STEPS = [1, 2, 2.5, 5, 10];
export function niceStep(span, count = 4) {
  const raw = Math.abs(span) / Math.max(1, count), mag = 10 ** Math.floor(Math.log10(raw || 1));
  return STEPS.find(s => s * mag >= raw - 1e-12) * mag;
}
export function ticks(lo, hi, count = 4) {
  const step = niceStep(hi - lo, count), out = [];
  for (let v = Math.ceil(lo / step - 1e-9) * step; v <= hi + step * 1e-9; v += step) out.push(+v.toPrecision(12));
  return out;
}
/* the y domain for a set of values: from zero (bars and areas must start there), rounded out to a
   nice step, and kept as it is while the data still fits and fills more than `keep` of it, so small
   changes don't rescale the axis at all */
export function domain(values, { current, zero = true, count = 4, keep = .6, pad = .04 } = {}) {
  const vs = values.filter(Number.isFinite);
  let lo = Math.min(...vs), hi = Math.max(...vs);
  if (!vs.length) lo = 0, hi = 1;
  if (zero) lo = Math.min(0, lo), hi = Math.max(0, hi);
  if (current) {
    const [c0, c1] = current, span = c1 - c0;
    if (lo >= c0 && hi <= c1 && (hi - lo) >= keep * span) return current;
  }
  const span = (hi - lo) || Math.abs(hi) || 1; hi += span * pad; if (!zero) lo -= span * pad;
  const step = niceStep(hi - lo, count);
  return [Math.floor(lo / step + 1e-9) * step, Math.ceil(hi / step - 1e-9) * step];
}

/* time ticks: the smallest calendar step that keeps labels `min` px apart, aligned to fixed
   boundaries (midnight, Mondays, the 1st) so the ticks two ranges share are the same ticks and glide */
const H = 36e5, D = 864e5, MONDAY = Date.UTC(2024, 0, 1);
const TSTEPS = [[H, "hour"], [3 * H, "hour"], [6 * H, "hour"], [12 * H, "hour"], [D, "day"], [2 * D, "day"], [7 * D, "week"], [14 * D, "week"], [30 * D, "month"], [91 * D, "quarter"], [365 * D, "year"]];
export function timeTicks(t0, t1, width, { min = 64, utc = true } = {}) {
  const span = t1 - t0, need = span * min / Math.max(1, width);
  const [step, unit] = TSTEPS.find(([s]) => s >= need) ?? TSTEPS.at(-1);
  const off = utc ? 0 : new Date(t0).getTimezoneOffset() * 6e4, out = [];
  if (unit === "month" || unit === "quarter" || unit === "year") {
    const every = unit === "month" ? 1 : unit === "quarter" ? 3 : 12, d = new Date(t0);
    let y = utc ? d.getUTCFullYear() : d.getFullYear(), m = (utc ? d.getUTCMonth() : d.getMonth());
    m = Math.ceil(m / every) * every;
    for (let i = 0; i < 400; i++) {
      const t = utc ? Date.UTC(y, m, 1) : new Date(y, m, 1).getTime();
      if (t > t1) break; if (t >= t0) out.push(t); m += every;
    }
    return { values: out, unit };
  }
  const base = unit === "week" ? MONDAY + off : off;
  for (let t = base + Math.ceil((t0 - base) / step) * step; t <= t1; t += step) out.push(t);
  return { values: out, unit };
}
const fmt = new Map();
export function timeFormat(unit, { utc = true, locale } = {}) {
  const key = unit + utc + locale;
  if (!fmt.has(key)) {
    const o = unit === "hour" ? { hour: "numeric" } : unit === "month" || unit === "quarter" ? { month: "short" } : unit === "year" ? { year: "numeric" } : { month: "short", day: "numeric" };
    const f = new Intl.DateTimeFormat(locale, { ...o, ...(utc ? { timeZone: "UTC" } : {}) });
    fmt.set(key, t => f.format(t));
  }
  return fmt.get(key);
}

/* ---------- paths ---------- */
const n2 = v => String(r2(v));
/* monotone cubic (Fritsch–Carlson, as d3's curveMonotoneX): never overshoots a data point. Every
   segment is a C, linear ones too, so a line can morph between curves without changing shape class */
function tangents(P) {
  const n = P.length, t = new Array(n).fill(0);
  if (n < 2) return t;
  const h = [], s = [];
  for (let i = 0; i < n - 1; i++) { h[i] = P[i + 1][0] - P[i][0]; s[i] = h[i] ? (P[i + 1][1] - P[i][1]) / h[i] : 0; }
  for (let i = 1; i < n - 1; i++) {
    const p = (h[i - 1] + h[i]) ? (s[i - 1] * h[i] + s[i] * h[i - 1]) / (h[i - 1] + h[i]) : 0;
    t[i] = (Math.sign(s[i - 1]) + Math.sign(s[i])) * Math.min(Math.abs(s[i - 1]), Math.abs(s[i]), .5 * Math.abs(p)) || 0;
  }
  t[0] = n > 2 && h[0] ? (3 * s[0] - t[1]) / 2 : s[0];
  t[n - 1] = n > 2 && h[n - 2] ? (3 * s[n - 2] - t[n - 2]) / 2 : s[n - 2];
  if (n > 2) { if (Math.sign(t[0]) !== Math.sign(s[0])) t[0] = 0; if (Math.sign(t[n - 1]) !== Math.sign(s[n - 2])) t[n - 1] = 0; }
  return t;
}
/* points [[x, y], …] → segments [[c1x, c1y, c2x, c2y, x, y], …] after the first point */
export function segments(P, curve = "monotone") {
  const t = curve === "monotone" ? tangents(P) : null, out = [];
  for (let i = 1; i < P.length; i++) {
    const [x0, y0] = P[i - 1], [x1, y1] = P[i], h = (x1 - x0) / 3;
    out.push(t ? [x0 + h, y0 + t[i - 1] * h, x1 - h, y1 - t[i] * h, x1, y1] : [x0 + h, y0 + (y1 - y0) / 3, x1 - h, y1 - (y1 - y0) / 3, x1, y1]);
  }
  return out;
}
export function linePath(P, curve = "monotone") {
  if (!P.length) return "";
  return "M" + n2(P[0][0]) + " " + n2(P[0][1]) + segments(P, curve).map(s => "C" + s.map(n2).join(" ")).join("");
}
/* an area under the same curve, closed along `base` (the y of zero) */
export function areaPath(P, base, curve = "monotone") {
  if (!P.length) return "";
  return linePath(P, curve) + "L" + n2(P.at(-1)[0]) + " " + n2(base) + "L" + n2(P[0][0]) + " " + n2(base) + "Z";
}
/* a bar with its data end rounded (4 px) and its baseline end square; the same commands at every
   size, so any two bars morph into each other, including a bar of height 0 */
export function barPath(x, y, w, h, { r = 4, orient = "y" } = {}) {
  if (orient === "x") {                    // horizontal: grows right from x
    const rr = Math.max(0, Math.min(r, w, h / 2)), x1 = x + w;
    return `M${n2(x)} ${n2(y)}H${n2(x1 - rr)}Q${n2(x1)} ${n2(y)} ${n2(x1)} ${n2(y + rr)}V${n2(y + h - rr)}Q${n2(x1)} ${n2(y + h)} ${n2(x1 - rr)} ${n2(y + h)}H${n2(x)}Z`;
  }
  const rr = Math.max(0, Math.min(r, h, w / 2)), top = y - h;   // vertical: y is the baseline
  return `M${n2(x)} ${n2(y)}V${n2(top + rr)}Q${n2(x)} ${n2(top)} ${n2(x + rr)} ${n2(top)}H${n2(x + w - rr)}Q${n2(x + w)} ${n2(top)} ${n2(x + w)} ${n2(top + rr)}V${n2(y)}Z`;
}

/* parse any path into absolute commands; flatten() turns them into polylines (one per subpath) */
const ARGS = { M: 2, L: 2, H: 1, V: 1, C: 6, S: 4, Q: 4, T: 2, A: 7, Z: 0 };
export function parsePath(d) {
  const out = [], re = /([MLHVCSQTAZmlhvcsqtaz])|(-?(?:\d*\.\d+|\d+\.?)(?:e[-+]?\d+)?)/g;
  let cmd = null, nums = [], m;
  const flush = () => {
    if (!cmd) return;
    const n = ARGS[cmd.toUpperCase()];
    if (!n) { out.push([cmd]); return; }
    for (let i = 0; i + n <= nums.length; i += n) out.push([i && cmd.toUpperCase() === "M" ? (cmd === "m" ? "l" : "L") : cmd, ...nums.slice(i, i + n)]);
  };
  while ((m = re.exec(d))) { if (m[1]) { flush(); cmd = m[1]; nums = []; } else nums.push(+m[2]); }
  flush();
  return out;
}
const shape = d => parsePath(d).map(c => c[0].toUpperCase() + (c.length - 1)).join("");
export function flatten(d, { steps = 16 } = {}) {
  const paths = []; let P = null, x = 0, y = 0, sx = 0, sy = 0, lc = null, lq = null;
  for (const c of parsePath(d)) {
    const k = c[0], rel = k !== k.toUpperCase(), K = k.toUpperCase(), a = c.slice(1);
    const ax = i => a[i] + (rel ? x : 0), ay = i => a[i] + (rel ? y : 0);
    const cubic = (x1, y1, x2, y2, x3, y3) => { for (let i = 1; i <= steps; i++) { const t = i / steps, u = 1 - t; P.push([u * u * u * x + 3 * u * u * t * x1 + 3 * u * t * t * x2 + t * t * t * x3, u * u * u * y + 3 * u * u * t * y1 + 3 * u * t * t * y2 + t * t * t * y3]); } lc = [x2, y2]; x = x3; y = y3; };
    const quad = (x1, y1, x2, y2) => { for (let i = 1; i <= steps; i++) { const t = i / steps, u = 1 - t; P.push([u * u * x + 2 * u * t * x1 + t * t * x2, u * u * y + 2 * u * t * y1 + t * t * y2]); } lq = [x1, y1]; x = x2; y = y2; };
    if (K === "M") { x = ax(0); y = ay(1); sx = x; sy = y; P = [[x, y]]; paths.push(P); lc = lq = null; continue; }
    if (!P) { P = [[x, y]]; paths.push(P); }
    if (K === "L") { x = ax(0); y = ay(1); P.push([x, y]); }
    else if (K === "H") { x = a[0] + (rel ? x : 0); P.push([x, y]); }
    else if (K === "V") { y = a[0] + (rel ? y : 0); P.push([x, y]); }
    else if (K === "C") cubic(ax(0), ay(1), ax(2), ay(3), ax(4), ay(5));
    else if (K === "S") { const [px, py] = lc ? [2 * x - lc[0], 2 * y - lc[1]] : [x, y]; cubic(px, py, ax(0), ay(1), ax(2), ay(3)); }
    else if (K === "Q") quad(ax(0), ay(1), ax(2), ay(3));
    else if (K === "T") { const [px, py] = lq ? [2 * x - lq[0], 2 * y - lq[1]] : [x, y]; quad(px, py, ax(0), ay(1)); }
    else if (K === "A") arc(P, x, y, a[0], a[1], a[2], a[3], a[4], ax(5), ay(6), steps), x = ax(5), y = ay(6);
    else if (K === "Z") { x = sx; y = sy; P.push([x, y]); }
    if (K !== "C" && K !== "S") lc = null; if (K !== "Q" && K !== "T") lq = null;
  }
  return paths;
}
function arc(P, x0, y0, rx, ry, rot, large, sweep, x1, y1, steps) {   // endpoint → centre parameterisation (SVG F.6.5)
  rx = Math.abs(rx); ry = Math.abs(ry);
  if (!rx || !ry) { P.push([x1, y1]); return; }
  const phi = rot * Math.PI / 180, cs = Math.cos(phi), sn = Math.sin(phi);
  const dx = (x0 - x1) / 2, dy = (y0 - y1) / 2, xp = cs * dx + sn * dy, yp = -sn * dx + cs * dy;
  const lam = xp * xp / (rx * rx) + yp * yp / (ry * ry); if (lam > 1) { rx *= Math.sqrt(lam); ry *= Math.sqrt(lam); }
  const sg = large === sweep ? -1 : 1, num = rx * rx * ry * ry - rx * rx * yp * yp - ry * ry * xp * xp;
  const co = sg * Math.sqrt(Math.max(0, num / (rx * rx * yp * yp + ry * ry * xp * xp)));
  const cxp = co * rx * yp / ry, cyp = -co * ry * xp / rx, cx = cs * cxp - sn * cyp + (x0 + x1) / 2, cy = sn * cxp + cs * cyp + (y0 + y1) / 2;
  const ang = (ux, uy, vx, vy) => Math.atan2(ux * vy - uy * vx, ux * vx + uy * vy);
  const t1 = ang(1, 0, (xp - cxp) / rx, (yp - cyp) / ry); let dt = ang((xp - cxp) / rx, (yp - cyp) / ry, (-xp - cxp) / rx, (-yp - cyp) / ry);
  if (!sweep && dt > 0) dt -= 2 * Math.PI; if (sweep && dt < 0) dt += 2 * Math.PI;
  const n = Math.max(2, Math.ceil(Math.abs(dt) / (Math.PI / 2) * steps / 2));
  for (let i = 1; i <= n; i++) { const t = t1 + dt * i / n; P.push([cx + rx * Math.cos(t) * cs - ry * Math.sin(t) * sn, cy + rx * Math.cos(t) * sn + ry * Math.sin(t) * cs]); }
}
/* resample a polyline to n points: by x (a line chart: point i sits at the same fraction of the plot
   width in both paths, so every column moves straight up or down) or by length (any shape) */
export function resample(P, n, by = "x") {
  if (P.length < 2) return Array.from({ length: n }, () => [...(P[0] ?? [0, 0])]);
  const out = [];
  if (by === "x" && P.every((p, i) => !i || p[0] >= P[i - 1][0])) {
    const x0 = P[0][0], x1 = P.at(-1)[0]; let j = 0;
    for (let i = 0; i < n; i++) {
      const x = lerp(x0, x1, n > 1 ? i / (n - 1) : 0);
      while (j < P.length - 2 && P[j + 1][0] < x) j++;
      const [ax, ay] = P[j], [bx, by2] = P[j + 1], u = bx - ax ? clamp((x - ax) / (bx - ax), 0, 1) : 0;
      out.push([x, lerp(ay, by2, u)]);
    }
    return out;
  }
  const L = [0]; for (let i = 1; i < P.length; i++) L.push(L[i - 1] + Math.hypot(P[i][0] - P[i - 1][0], P[i][1] - P[i - 1][1]));
  let j = 0;
  for (let i = 0; i < n; i++) {
    const s = L.at(-1) * (n > 1 ? i / (n - 1) : 0);
    while (j < L.length - 2 && L[j + 1] < s) j++;
    const u = L[j + 1] - L[j] ? (s - L[j]) / (L[j + 1] - L[j]) : 0;
    out.push([lerp(P[j][0], P[j + 1][0], u), lerp(P[j][1], P[j + 1][1], u)]);
  }
  return out;
}
/* any two paths → two strings with the same commands, and a function for any point in between.
   Paths that already share their commands interpolate number by number (exact); others are
   flattened and resampled to `samples` points (default: one per 2 px of the wider path) */
export function interpolatePath(a, b, { samples, by = "x" } = {}) {
  let A, B;
  if (shape(a) === shape(b)) { A = a; B = b; }
  else {
    const pa = flatten(a), pb = flatten(b), cnt = Math.max(pa.length, pb.length), sa = [], sb = [];
    for (let i = 0; i < cnt; i++) {
      const p = pa[Math.min(i, pa.length - 1)] ?? [[0, 0]], q = pb[Math.min(i, pb.length - 1)] ?? [[0, 0]];
      const w = Math.max(...[p, q].map(P => Math.max(...P.map(v => v[0])) - Math.min(...P.map(v => v[0])))) || 100;
      const n = samples ?? clamp(Math.round(w / 2), 48, 600), closed = /z\s*$/i.test(a) && /z\s*$/i.test(b);
      const mode = closed ? "length" : by;
      sa.push("M" + resample(p, n, mode).map(v => v.map(n2).join(" ")).join("L") + (closed ? "Z" : ""));
      sb.push("M" + resample(q, n, mode).map(v => v.map(n2).join(" ")).join("L") + (closed ? "Z" : ""));
    }
    A = sa.join(""); B = sb.join("");
  }
  const na = A.match(/-?(?:\d*\.\d+|\d+\.?)(?:e[-+]?\d+)?/g)?.map(Number) ?? [], nb = B.match(/-?(?:\d*\.\d+|\d+\.?)(?:e[-+]?\d+)?/g)?.map(Number) ?? [];
  const parts = B.split(/-?(?:\d*\.\d+|\d+\.?)(?:e[-+]?\d+)?/);
  const at = t => { let s = parts[0]; for (let i = 0; i < nb.length; i++) s += n2(lerp(na[i] ?? nb[i], nb[i], t)) + parts[i + 1]; return s; };
  at.from = A; at.to = B;
  return at;
}

/* ---------- animating d ---------- */
const nativeD = typeof CSS !== "undefined" && CSS.supports?.("d", 'path("M0 0")');
/* what a path shows right now, mid-animation included */
export function currentD(path) {
  if (path.getAnimations?.().length) { const d = getComputedStyle(path).d; if (d && d !== "none") return d.replace(/^path\(["']?|["']?\)$/g, ""); }
  return path.getAttribute("d") ?? "";
}
/* a rAF tween that quacks like an Animation (pause, currentTime, finished, cancel), for browsers
   without CSS d (Safari): the attribute is written every frame */
function tween(el, fn, { duration, easing = EASE, delay = 0 }) {
  const e = ease(easing); let start = null, paused = false, t = 0, raf, done;
  const finished = new Promise(r => done = r);
  const a = {
    effect: { getTiming: () => ({ duration, delay }), getComputedTiming: () => ({ progress: clamp((t - delay) / duration, 0, 1) }) },
    get currentTime() { return t; }, set currentTime(v) { t = v; fn(e(clamp((t - delay) / duration, 0, 1))); if (paused) start = null; },
    get playState() { return t >= delay + duration ? "finished" : paused ? "paused" : "running"; },
    pause() { paused = true; cancelAnimationFrame(raf); }, play() { paused = false; start = null; raf = requestAnimationFrame(step); },
    cancel() { cancelAnimationFrame(raf); paused = true; }, finished,
  };
  const step = now => {
    if (paused) return; start ??= now - t; t = now - start;
    fn(e(clamp((t - delay) / duration, 0, 1)));
    if (t < delay + duration) raf = requestAnimationFrame(step); else done(a);
  };
  fn(e(0)); raf = requestAnimationFrame(step);
  el._cmTweens = [...(el._cmTweens ?? []).filter(x => x.playState !== "finished"), a];
  return a;
}
/* morph path from what it shows now (or `from`) to `to`; the attribute holds `to` at once */
export function morph(path, to, { from, duration = T.morph, easing = EASE, delay = 0, samples, by } = {}) {
  from ??= currentD(path);
  path.getAnimations?.().forEach(a => a.cancel()); (path._cmTweens ?? []).forEach(a => a.cancel());
  if (!dur(duration) || !from || from === to) { path.setAttribute("d", to); return null; }
  const f = interpolatePath(from, to, { samples, by });
  if (nativeD) {
    path.setAttribute("d", f.to === to ? to : f.to);
    const a = path.animate([{ d: `path("${f.from}")` }, { d: `path("${f.to}")` }], { duration, easing, delay, fill: "backwards" });
    if (f.to !== to) a.finished.then(() => path.getAttribute("d") === f.to && path.setAttribute("d", to), () => {});
    return a;
  }
  return tween(path, p => path.setAttribute("d", p >= 1 ? to : f(p)), { duration, easing, delay });
}

/* move an element (an SVG g or an HTML box) to a translate, from wherever it is now */
const translateOf = el => {
  const t = getComputedStyle(el).transform;
  if (!t || t === "none") return [0, 0];
  const m = t.match(/matrix(3d)?\(([^)]+)\)/); if (!m) return [0, 0];
  const v = m[2].split(",").map(Number); return m[1] ? [v[12], v[13]] : [v[4], v[5]];
};
export function moveTo(el, x, y, { duration = T.morph, easing = EASE, delay = 0, from } = {}) {
  const [fx, fy] = from ?? translateOf(el);
  el.getAnimations().filter(a => a.effect?.getKeyframes?.().some(k => "transform" in k)).forEach(a => a.cancel());
  el.style.transform = `translate(${r2(x)}px, ${r2(y)}px)`;
  if (!dur(duration) || (Math.abs(fx - x) < .01 && Math.abs(fy - y) < .01)) return null;
  return el.animate([{ transform: `translate(${r2(fx)}px, ${r2(fy)}px)` }, { transform: el.style.transform }], { duration, easing, delay, fill: "backwards" });
}
/* fade from the current opacity to `to` */
export function fade(el, to, { duration = T.fade, easing = OUT, delay = 0 } = {}) {
  const from = +getComputedStyle(el).opacity;
  el.getAnimations().filter(a => a.effect?.getKeyframes?.().some(k => "opacity" in k)).forEach(a => a.cancel());
  el.style.opacity = String(to);
  if (!dur(duration) || Math.abs(from - to) < .001) return null;
  return el.animate([{ opacity: from }, { opacity: to }], { duration, easing, delay, fill: "backwards" });
}

/* ---------- a series: a line (and its area and end dot) that morphs in time ---------- */
/* sorted [[t, v], …] → v at t by linear interpolation, or undefined outside the data */
const valueAt = (data, t) => {
  if (!data.length || t < data[0][0] || t > data.at(-1)[0]) return undefined;
  let lo = 0, hi = data.length - 1;
  while (hi - lo > 1) { const m = (lo + hi) >> 1; data[m][0] <= t ? lo = m : hi = m; }
  const [t0, v0] = data[lo], [t1, v1] = data[hi];
  return t1 === t0 ? v1 : lerp(v0, v1, (t - t0) / (t1 - t0));
};
const edge = (data, t) => !data.length ? 0 : t < data[0][0] ? data[0][1] : data.at(-1)[1];
/* Both paths are drawn through the same instants (every timestamp of the old data and the new), so
   point i is the same moment in both: lerping them moves each moment along x by the change of scale
   and along y by the change of value. A range switch reads as the camera moving; a new metric reads
   as the line reshaping in place. The old data stands in for times the new data doesn't cover (and
   the other way round), so history slides in and out with its real shape. */
export function series(path, { x, y, area, dot, curve = "monotone", base } = {}) {
  let data = null, sx = x, sy = y, anim = [], last = null;
  const baseOf = s => base ?? s(Math.max(s.domain[0], Math.min(0, s.domain[1])));
  const layout = (pts, sx, sy) => pts.map(([t, v]) => [sx(t), sy(v)]);
  const api = {
    get data() { return data; }, get x() { return sx; }, get y() { return sy; },
    /* the point at the latest timestamp, where it is drawn now */
    end: () => last,
    update(next, { x: nx = sx, y: ny = sy, duration = T.morph, easing = EASE, delay = 0 } = {}) {
      next = [...next].sort((a, b) => a[0] - b[0]);
      const first = !data;
      const prev = data ?? next, times = [...new Set([...prev.map(d => +d[0]), ...next.map(d => +d[0])])].sort((a, b) => a - b);
      const B = times.map(t => [t, valueAt(next, t) ?? valueAt(prev, t) ?? edge(next, t)]);
      const A = times.map(t => [t, valueAt(prev, t) ?? valueAt(next, t) ?? edge(prev, t)]);
      const running = anim.some(a => a && a.playState !== "finished" && a.playState !== "idle");
      const lineA = running ? undefined : linePath(layout(A, sx, sy), curve), lineB = linePath(layout(B, nx, ny), curve);
      const out = [];
      if (first || !dur(duration)) path.setAttribute("d", lineB), path.getAnimations?.().forEach(a => a.cancel());
      else out.push(morph(path, lineB, { from: lineA, duration, easing, delay }));
      if (area) {
        const areaA = running ? undefined : areaPath(layout(A, sx, sy), baseOf(sy), curve), areaB = areaPath(layout(B, nx, ny), baseOf(ny), curve);
        if (first || !dur(duration)) area.setAttribute("d", areaB); else out.push(morph(area, areaB, { from: areaA, duration, easing, delay }));
      }
      const tEnd = next.at(-1)?.[0], e = [nx(tEnd), ny(next.at(-1)?.[1] ?? 0)];
      if (dot) out.push(moveTo(dot, e[0], e[1], { duration: first ? 0 : duration, easing, delay, from: first ? e : undefined }));
      last = e; data = next; sx = nx; sy = ny; anim = out.filter(Boolean);
      return anim;
    },
    destroy() { anim.forEach(a => a.cancel?.()); },
  };
  return api;
}

/* ---------- axes: ticks keyed by value glide on the data's clock ---------- */
/* A tick both scales share glides from its old place to its new one. A tick that's leaving glides to
   where it would be on the new scale while it fades out over the first half; a tick that's arriving
   starts where it would have been on the old scale and fades in over 60% of the time from a quarter
   of the way, so the two overlap and the axis is never bare. Every label moves exactly as the data
   under it moves, and no label ever pops. */
export function axis(g, { scale: s, orient = "left", count = 4, time = false, format, grid = 0, min = 64, inset = 0, utc = true, values } = {}) {
  const ticksOf = s => {
    if (values) return { values: values(s), unit: null };
    if (time) { const r = s.range, w = Math.abs(r[1] - r[0]), t = timeTicks(Math.min(...s.domain), Math.max(...s.domain), w, { min, utc }); t.values = t.values.filter(v => { const p = s(v); return p >= Math.min(...r) + inset - .5 && p <= Math.max(...r) - inset + .5; }); return t; }
    return { values: ticks(Math.min(...s.domain), Math.max(...s.domain), count), unit: null };
  };
  const label = (v, unit) => format ? format(v, unit) : time ? timeFormat(unit, { utc })(v) : String(v);
  const horiz = orient === "bottom" || orient === "top";
  const at = (s, v) => horiz ? [s(v), 0] : [0, s(v)];
  const live = new Map();
  g.classList.add("cm-axis", "cm-" + orient);
  const make = (v, unit) => {
    const t = document.createElementNS(SVG, "g"); t.setAttribute("class", "cm-tick"); t.dataset.v = v;
    if (grid) { const l = document.createElementNS(SVG, "line"); l.setAttribute("class", "cm-grid" + (v === 0 && !horiz ? " cm-zero" : "")); horiz ? l.setAttribute("y2", -grid) : l.setAttribute("x2", grid); t.append(l); }
    const tx = document.createElementNS(SVG, "text"); tx.textContent = label(v, unit);
    if (orient === "left") tx.setAttribute("x", -10), tx.setAttribute("dy", ".34em"), tx.setAttribute("text-anchor", "end");
    else if (orient === "right") tx.setAttribute("x", 10), tx.setAttribute("dy", ".34em");
    else if (orient === "bottom") tx.setAttribute("y", 20), tx.setAttribute("text-anchor", "middle");
    else tx.setAttribute("y", -10), tx.setAttribute("text-anchor", "middle");
    t.append(tx); g.append(t); return t;
  };
  const api = {
    get scale() { return s; },
    update(ns = s, { duration = T.morph, easing = EASE, delay = 0 } = {}) {
      const old = s, { values: vals, unit } = ticksOf(ns), keep = new Set(vals.map(String)), out = [];
      const d = dur(duration);
      for (const [k, el] of live) if (!keep.has(k)) {                       // leaving
        live.delete(k); el.classList.add("cm-leaving");
        out.push(moveTo(el, ...at(ns, +k), { duration, easing, delay }), fade(el, 0, { duration: duration * .5, easing: OUT, delay }));
        const done = () => el.remove();
        d ? Promise.all(el.getAnimations().map(a => a.finished)).then(done, () => {}) : done();
      }
      for (const v of vals) {
        const k = String(v);
        let el = live.get(k);
        if (el) { el.querySelector("text").textContent = label(v, unit); out.push(moveTo(el, ...at(ns, v), { duration, easing, delay })); continue; }
        el = make(v, unit); live.set(k, el);                                   // arriving
        const from = old === ns || !d ? at(ns, v) : at(old, v);
        el.style.opacity = "0";
        out.push(moveTo(el, ...at(ns, v), { duration, easing, delay, from }), fade(el, 1, { duration: d ? duration * .6 : 0, easing: OUT, delay: delay + duration * .25 }));
      }
      s = ns; return out.filter(Boolean);
    },
  };
  api.update(s, { duration: 0 });
  return api;
}

/* ---------- bars ---------- */
/* bars(items, opts): each item { el, value, x?, width? } on an SVG path (drawn with barPath) or an
   HTML box (its width or height). The first call grows every bar from the baseline (ease-out,
   staggered); every later call moves each bar from where it is now, never from zero again. */
export function bars(items, { scale: s, orient = "y", base, band, r = 4, duration, easing, stagger = T.stagger, maxStagger = T.staggerMax } = {}) {
  const out = [];
  items.forEach((it, i) => {
    const { el } = it, first = !el._cmBar;
    const d = first ? T.enter : T.morph, e = first ? OUT : EASE, delay = first ? Math.min(i * stagger, maxStagger) : 0;
    const len = Math.max(0, Math.abs(s(it.value) - s(0)));
    if (el instanceof SVGElement) {
      const b = base ?? s(0), w = it.width ?? band ?? 16, x = it.x ?? 0;
      const to = orient === "x" ? barPath(b, x, len, w, { r, orient }) : barPath(x, b, w, len, { r, orient });
      const from = first ? (orient === "x" ? barPath(b, x, 0, w, { r, orient }) : barPath(x, b, w, 0, { r, orient })) : undefined;
      out.push(morph(el, to, { from, duration: duration ?? d, easing: easing ?? e, delay }));
    } else {
      const prop = orient === "x" ? "width" : "height", now = first ? 0 : parseFloat(getComputedStyle(el)[prop]) || 0;
      el.getAnimations().filter(a => a.effect?.getKeyframes?.().some(k => prop in k)).forEach(a => a.cancel());
      el.style[prop] = r2(len) + "px";
      if (dur(duration ?? d) && Math.abs(now - len) > .01) out.push(el.animate([{ [prop]: r2(now) + "px" }, { [prop]: r2(len) + "px" }], { duration: duration ?? d, easing: easing ?? e, delay, fill: "backwards" }));
    }
    el._cmBar = true;
  });
  return out.filter(Boolean);
}

/* order(container, mutate): rows (a leaderboard, bars in a list) glide to their new rank. Measure,
   let mutate() reorder the DOM, then play each row from its old place. Rows that climb draw over
   rows that fall (the news is what rose), the furthest climber on top. A row with --cm-lift set (a
   box-shadow) lifts on the way: the shadow is in by a third of the glide and gone by two thirds.
   Rows carry .cm-sorting while they move; nothing but transform (and that shadow) moves. */
const zoomOf = el => { const w = el.offsetWidth; return w ? el.getBoundingClientRect().width / w : 1; };
export function order(container, mutate, { duration = T.sort, easing = EASE, selector = ":scope > *" } = {}) {
  const before = new Map([...container.querySelectorAll(selector)].map(el => [el, el.getBoundingClientRect()]));
  mutate();
  const k = zoomOf(container) || 1, out = [];
  for (const el of container.querySelectorAll(selector)) {
    const a = before.get(el); if (!a) continue;
    const b = el.getBoundingClientRect(), dx = (a.left - b.left) / k, dy = (a.top - b.top) / k;
    el.getAnimations().filter(x => x.effect?.getKeyframes?.().some(f => "transform" in f)).forEach(x => x.cancel());
    if (!dur(duration) || (Math.abs(dx) < .5 && Math.abs(dy) < .5)) continue;
    el.style.zIndex = String(1000 + Math.round(dy)); el.classList.add("cm-sorting");
    const an = el.animate([{ transform: `translate(${r2(dx)}px, ${r2(dy)}px)` }, { transform: "translate(0, 0)" }], { duration, easing });
    an.finished.then(() => { el.style.zIndex = ""; el.classList.remove("cm-sorting"); }, () => {});
    out.push(an);
    const lift = getComputedStyle(el).getPropertyValue("--cm-lift").trim();
    if (lift) { const rest = getComputedStyle(el).boxShadow; out.push(el.animate([{ boxShadow: rest }, { boxShadow: lift, offset: .33 }, { boxShadow: lift, offset: .66 }, { boxShadow: rest }], { duration, easing: LINEAR })); }
  }
  return out;
}

/* ---------- number labels that roll ---------- */
/* roll(el, text): only the characters that changed move. Digits are matched from the right (units
   stay put), the new digit comes up from below when the number grows and down from above when it
   shrinks, the old one leaves the other way, each slot eases its width, and a roll interrupted half
   way carries on from where its glyphs are. */
const digitsOf = s => +String(s).replace(/[^\d.-]/g, "") || 0;
const split = s => { const c = [...s], a = c.findIndex(ch => /\d/.test(ch)), b = c.length - [...c].reverse().findIndex(ch => /\d/.test(ch)); return a < 0 ? [c, [], []] : [c.slice(0, a), c.slice(a, b), c.slice(b)]; };
const widthOf = el => parseFloat(getComputedStyle(el).width) || 0;
export function roll(el, text, { duration = T.roll, easing = EASE, stagger = 18, dir } = {}) {
  text = String(text);
  const prev = el._cmText;
  el.setAttribute("aria-label", text);
  if (prev === undefined || reduced() || !duration) {
    el._cmText = text; el.classList.add("cm-roll");
    el.replaceChildren(...(el._cmSlots = [...text].map(ch => slot(ch)))); return [];
  }
  if (prev === text) return [];
  el._cmText = text;
  const up = dir ?? (digitsOf(text) >= digitsOf(prev) ? 1 : -1), out = [];
  /* match the new characters to the old slots: prefix and suffix from the left, the number from the right */
  const [p0, c0] = split(prev), [p1, c1, s1] = split(text), old = el._cmSlots;
  const oPre = old.slice(0, p0.length), oCore = old.slice(p0.length, p0.length + c0.length), oSuf = old.slice(p0.length + c0.length);
  const next = [...p1.map((ch, i) => [ch, oPre[i]]), ...c1.map((ch, i) => [ch, oCore[oCore.length - (c1.length - i)]]), ...s1.map((ch, i) => [ch, oSuf[i]])];
  const kept = new Set(next.map(n => n[1]).filter(Boolean));
  /* new slots go in before the next slot that stays; slots that go shrink to nothing where they are */
  next.forEach((n, i) => {
    if (n[1]) return;
    n[1] = slot("");
    const ref = next.slice(i + 1).find(m => m[1] && kept.has(m[1]))?.[1];
    ref ? el.insertBefore(n[1], ref) : el.append(n[1]);
  });
  let k = 0;
  for (let i = next.length - 1; i >= 0; i--) {
    const [ch, s] = next[i];
    if (s._ch !== ch) out.push(...swap(s, ch, up, { duration, easing, delay: k++ * stagger }));
  }
  for (const s of old) if (!kept.has(s)) {
    out.push(...swap(s, "", up, { duration, easing }));
    Promise.all(s.getAnimations({ subtree: true }).map(a => a.finished)).then(() => s.remove(), () => {});
  }
  el._cmSlots = next.map(n => n[1]);
  return out;
}
function slot(ch) {
  const s = document.createElement("span"); s.className = "cm-slot"; s._ch = ch; s.setAttribute("aria-hidden", "true");
  if (ch) { const g = document.createElement("span"); g.className = "cm-glyph"; g.textContent = ch; s.append(g); }
  return s;
}
function swap(s, ch, up, { duration, easing, delay = 0 }) {
  const out = [], w0 = s._ch === "" && !s.firstChild ? 0 : widthOf(s);
  for (const g of [...s.querySelectorAll(".cm-glyph:not(.cm-out)")]) {           // the glyph leaving, from where it is now
    const [, ty] = translateOf(g), o = +getComputedStyle(g).opacity;
    g.getAnimations().forEach(a => a.cancel());
    g.classList.add("cm-out"); g.style.transform = `translateY(${-up * .5}em)`; g.style.opacity = "0";
    const a = g.animate([{ transform: `translateY(${r2(ty)}px)`, opacity: o }, { transform: g.style.transform, opacity: 0 }], { duration: duration * .8, easing, delay, fill: "backwards" });
    a.finished.then(() => g.remove(), () => {}); out.push(a);
  }
  s._ch = ch;
  if (ch) {
    const g = document.createElement("span"); g.className = "cm-glyph"; g.textContent = ch; s.append(g);
    out.push(g.animate([{ transform: `translateY(${up * .5}em)`, opacity: 0 }, { transform: "none", opacity: 1 }], { duration, easing, delay, fill: "backwards" }));
  }
  s.getAnimations().forEach(a => a.cancel());
  s.style.width = ch ? "" : "0px";
  const w1 = ch ? widthOf(s) : 0;
  if (Math.abs(w1 - w0) > .2) out.push(s.animate([{ width: r2(w0) + "px" }, { width: r2(w1) + "px" }], { duration, easing, delay, fill: "backwards" }));
  return out;
}

/* ---------- the crosshair ---------- */
/* crosshair(svg, opts): the guide snaps to the nearest point by x (the reader aims at a date, never at
   a 2 px line), then glides there in 120 ms; the dots ride the guide; the tooltip rides along the top
   of the plot a beat behind (160 ms), never chasing the line up and down, and changes sides with a
   200 ms glide when it would leave the plot. Leaving the plot hides it after an 80 ms grace. Arrow
   keys, Home and End move it from the keyboard; on touch, press and drag scrubs.
     count            number of points           at(i) → { x, ys: [y per dot] } in the svg's units
     guide            a <line> (or g) to move    dots: [<circle>…] one per series (null for hidden)
     tip              an HTML element, absolutely positioned in the svg's offset parent
     render(i, tip)   fill the tooltip           plot: [x0, y0, x1, y1] the plot area in svg units
     gap              tooltip offset from the guide (px), default 12 */
export function crosshair(svg, { count, at, guide, dots = [], tip, render, plot, gap = 12, onMove, say } = {}) {
  let i = -1, shown = false, side = 1, last = null;
  const vb = () => svg.viewBox?.baseVal?.width ? svg.viewBox.baseVal : { x: 0, y: 0, width: svg.clientWidth, height: svg.clientHeight };
  const toSvgX = clientX => { const r = svg.getBoundingClientRect(), v = vb(); return v.x + (clientX - r.left) * v.width / r.width; };
  /* svg units → px in the tooltip's offset parent (layout px, so a zoomed or scaled page still lines up) */
  const toPx = (x, y) => {
    const h = tip?.offsetParent ?? svg.parentElement, hr = h.getBoundingClientRect(), k = hr.width / (h.offsetWidth || hr.width) || 1;
    const r = svg.getBoundingClientRect(), v = vb(), u = r.width / v.width;
    return [(r.left - hr.left + (x - v.x) * u) / k - h.clientLeft, (r.top - hr.top + (y - v.y) * u) / k - h.clientTop];
  };
  const nearest = x => { let lo = 0, hi = count() - 1; while (hi - lo > 1) { const m = (lo + hi) >> 1; at(m).x <= x ? lo = m : hi = m; } return hi < 0 ? -1 : Math.abs(at(lo).x - x) <= Math.abs(at(hi).x - x) ? lo : hi; };
  const els = () => [guide, ...dots, tip].filter(Boolean);
  const place = (j, instant) => {
    const p = at(j), D = instant ? 0 : T.follow, Dt = instant ? 0 : T.tip, out = [];
    if (guide) out.push(moveTo(guide, p.x, 0, { duration: D, easing: OUT }));
    dots.forEach((d, k) => d && p.ys[k] != null && out.push(moveTo(d, p.x, p.ys[k], { duration: D, easing: OUT })));
    if (tip) {
      render?.(j, tip, { instant });
      const [gx] = toPx(p.x, 0), [, top] = toPx(0, plot?.[1] ?? 0), [px0] = toPx(plot?.[0] ?? 0, 0), [px1] = toPx(plot?.[2] ?? vb().width, 0);
      const w = tip.offsetWidth;
      /* change sides only when it no longer fits, with 24 px of hysteresis so it doesn't flicker */
      if (side > 0 && gx + gap + w > px1) side = -1; else if (side < 0 && gx - gap - w < px0 - 24 && gx + gap + w <= px1 - 24) side = 1;
      const tx = side > 0 ? gx + gap : gx - gap - w, flipped = last && last.side !== side;
      out.push(moveTo(tip, tx, top, { duration: instant ? 0 : flipped ? T.flip : Dt, easing: flipped ? EASE : OUT }));
      last = { side };
    }
    return out;
  };
  const show = (j, o = {}) => {
    if (j < 0) return [];
    const was = shown, out = [];
    if (j !== i || !was) { i = j; out.push(...place(j, !was)); onMove?.(j); say && announce(say(j)); }
    if (!was) { shown = true; svg.classList.add("cm-active"); els().forEach(e => out.push(fade(e, 1, { duration: T.show, easing: OUT }))); }
    else els().forEach(e => +e.style.opacity < 1 && out.push(fade(e, 1, { duration: T.show, easing: OUT })));
    return out.filter(Boolean);
  };
  const hide = ({ grace = T.grace } = {}) => {
    if (!shown) return [];
    shown = false; svg.classList.remove("cm-active");
    return els().map(e => fade(e, 0, { duration: T.hide, easing: OUT, delay: grace })).filter(Boolean);
  };
  els().forEach(e => e.style.opacity = "0");
  const move = e => {
    if (e.pointerType === "touch" && !e.buttons && e.type !== "pointerdown") return;
    const x = toSvgX(e.clientX);
    if (plot && (x < plot[0] - gap || x > plot[2] + gap)) return hide();
    show(nearest(x));
  };
  const leave = e => { if (e.pointerType !== "touch" || e.type !== "pointermove") hide(); };
  const key = e => {
    const n = count(), map = { ArrowRight: 1, ArrowLeft: -1, ArrowUp: 0, ArrowDown: 0 };
    let j = e.key === "Home" ? 0 : e.key === "End" ? n - 1 : e.key in map && map[e.key] ? clamp((i < 0 ? n - 1 : i) + map[e.key] * (e.shiftKey ? 7 : 1), 0, n - 1) : null;
    if (e.key === "Escape") { hide({ grace: 0 }); return; }
    if (j == null) return; e.preventDefault(); show(j);
  };
  svg.addEventListener("pointermove", move); svg.addEventListener("pointerdown", move);
  svg.addEventListener("pointerleave", leave); svg.addEventListener("pointerup", e => e.pointerType === "touch" && hide({ grace: 1200 }));
  const focus = () => { if (!shown && svg.matches(":focus-visible")) show(i < 0 ? count() - 1 : i); };
  const blur = () => hide({ grace: 0 });
  svg.addEventListener("keydown", key); svg.addEventListener("focus", focus); svg.addEventListener("blur", blur);
  if (!svg.hasAttribute("tabindex")) svg.setAttribute("tabindex", "0");
  return {
    get index() { return i; }, get shown() { return shown; },
    show, hide, refresh: () => shown && i >= 0 ? place(Math.min(i, count() - 1), false) : [],
    destroy() { for (const [t, f] of [["pointermove", move], ["pointerdown", move], ["pointerleave", leave], ["keydown", key], ["focus", focus], ["blur", blur]]) svg.removeEventListener(t, f); },
  };
}

/* ---------- legend ---------- */
/* legend(root, { onChange }): buttons with data-series (and data-name, what's announced) toggle their series (aria-pressed). The last
   visible series can't be hidden; Alt/Option-click shows only that one. onChange(visible, key)
   is where you fade the series and rescale the rest on one clock (see toggle in SKILL.md). */
export function legend(root, { onChange, min = 1 } = {}) {
  const buttons = () => [...root.querySelectorAll("[data-series]")];
  const visible = () => new Set(buttons().filter(b => b.getAttribute("aria-pressed") !== "false").map(b => b.dataset.series));
  buttons().forEach(b => b.hasAttribute("aria-pressed") || b.setAttribute("aria-pressed", "true"));
  const set = (key, on, solo) => {
    const bs = buttons(), b = bs.find(x => x.dataset.series === key); if (!b) return;
    if (solo) bs.forEach(x => x.setAttribute("aria-pressed", String(x === b)));
    else { if (!on && visible().size <= min) return; b.setAttribute("aria-pressed", String(on)); }
    const v = visible(); onChange?.(v, key);
    announce(`${b.dataset.name ?? b.getAttribute("aria-label") ?? b.textContent.trim()} ${solo ? "shown alone" : on ? "shown" : "hidden"}`);
    return v;
  };
  const click = e => { const b = e.target.closest("[data-series]"); if (!b || !root.contains(b)) return; set(b.dataset.series, b.getAttribute("aria-pressed") === "false", e.altKey); };
  root.addEventListener("click", click);
  return { visible, set, toggle: key => set(key, !visible().has(key)), destroy: () => root.removeEventListener("click", click) };
}
/* hide or show one series: it fades on the legend's clock while it moves with the new scale */
export function toggle(el, on, opts = {}) { return [fade(el, on ? 1 : 0, { duration: T.fade, easing: OUT, ...opts })].filter(Boolean); }

/* ---------- live data ---------- */
/* stream(path, opts): a line that scrolls at a constant speed. Each value is drawn one step beyond
   the right edge (the line lags the data by one interval), and the line's group slides left by one
   step per interval, linear, so it never stops and never jumps. A new point redraws the path one step
   to the left and resets the slide, which looks like nothing at all. The y axis rescales through a
   transform on the line (non-scaling stroke), so it eases in 600 ms without redrawing the line, and
   only when a value leaves the domain or the data shrinks below 60% of it.
     lift    the <g> that rescales y (holds scroll and dot)    scroll  the <g> inside it that slides (path, area)
     width   the plot width              step  px per value      interval  ms per value
     y       the starting scale          axis  an axis() for y   dot  an element in lift for the latest value,
     drawn with vector-effect: non-scaling-stroke (a zero-length round-capped path) so the lift doesn't squash it */
export function stream(path, { scroll, lift, area, width, step, interval = 1000, y, axis: ya, dot, curve = "monotone", keep = .6, count = 4, onScale } = {}) {
  let values = [], base = y, sy = y, slide = null, rescale = null, dotAnim = null;
  const cap = Math.ceil(width / step) + 3;
  /* y in the base scale (what the path is drawn in); the lift maps base → current */
  const liftFor = s => { const k = s.k / base.k, c = s.b - k * base.b; return `translate(0px, ${r2(c)}px) scale(1, ${+k.toFixed(5)})`; };
  const draw = () => {
    const n = values.length, pts = values.map((val, i) => [width + step - (n - 1 - i) * step, base(val)]);
    path.setAttribute("d", linePath(pts, curve));
    area?.setAttribute("d", areaPath(pts, base(Math.max(base.domain[0], 0)), curve));
    return { n, pts };
  };
  const api = {
    get values() { return values; }, get y() { return sy; },
    /* fill the buffer without motion (the history a live chart opens with) */
    seed(vs) {
      values = vs.slice(-cap); slide?.cancel(); slide = null; scroll.style.transform = `translate(${-step}px, 0)`;
      sy = scale(domain(values.slice(-Math.ceil(width / step) - 1), { count }), sy.range); base = sy; draw();
      if (lift) lift.style.transform = liftFor(sy);
      ya?.update(sy, { duration: 0 });
      if (dot) dot.style.transform = `translate(${r2(width)}px, ${r2(base(values.at(-1)))}px)`;
    },
    push(v) {
      values.push(v); if (values.length > cap) values.shift();
      const { n, pts } = draw();
      const out = [];
      /* the slide: continue at constant speed from wherever it is, one step further left */
      const [tx] = slide && slide.playState !== "finished" ? translateOf(scroll) : [-step];
      const start = tx + step, D = dur(interval) ? interval * (start + step) / step : 0;
      slide?.cancel();
      scroll.style.transform = `translate(${-step}px, 0)`;
      slide = D ? scroll.animate([{ transform: `translate(${r2(start)}px, 0)` }, { transform: `translate(${-step}px, 0)` }], { duration: D, easing: LINEAR }) : null;
      out.push(slide);
      /* the y axis: only when the data leaves the domain or uses less than `keep` of it */
      const nd = domain(values.slice(-Math.ceil(width / step) - 1), { current: sy.domain, keep, count });
      if (nd !== sy.domain) {
        const ns = scale(nd, sy.range);
        const cur = rescale && rescale.playState !== "finished" ? lerpScale(rescale._from, rescale._to, progress(rescale, EASE)) : sy;
        rescale?.cancel(); lift.style.transform = liftFor(ns);
        if (dur(T.rescale)) { rescale = lift.animate([{ transform: liftFor(cur) }, { transform: liftFor(ns) }], { duration: T.rescale, easing: EASE }); rescale._from = cur; rescale._to = ns; out.push(rescale); }
        out.push(...(ya?.update(ns, { duration: T.rescale }) ?? []));
        sy = ns; onScale?.(ns);
      }
      /* the latest-value dot rides the right edge along the curve: the path x under the edge goes from
         width − start to width + step over the slide, linear, so the dot never leaves the line */
      if (dot) {
        const segs = segments(pts, curve), yAt = X => {
          if (n < 2) return pts[0][1];
          let i = pts.findIndex((p, j) => j < n - 1 && pts[j + 1][0] >= X); if (i < 0) i = n - 2;
          const u = solveX(pts[i][0], segs[i], clamp(X, pts[i][0], pts[i + 1][0])); return bez1(pts[i][1], segs[i][1], segs[i][3], segs[i][5], u);
        };
        const frames = Array.from({ length: 13 }, (_, f) => ({ transform: `translate(${r2(width)}px, ${r2(yAt(lerp(width - start, width + step, f / 12)))}px)` }));
        dotAnim?.cancel(); dot.style.transform = frames.at(-1).transform;
        if (D) { dotAnim = dot.animate(frames, { duration: D, easing: LINEAR }); out.push(dotAnim); }
      }
      return out.filter(Boolean);
    },
    destroy() { slide?.cancel(); rescale?.cancel(); dotAnim?.cancel(); },
  };
  if (lift) lift.style.transform = liftFor(sy);
  return api;
}
const bez1 = (a, b, c, d, u) => (1 - u) ** 3 * a + 3 * (1 - u) ** 2 * u * b + 3 * (1 - u) * u * u * c + u ** 3 * d;
function solveX(x0, seg, x) { let lo = 0, hi = 1; for (let i = 0; i < 24; i++) { const m = (lo + hi) / 2; bez1(x0, seg[0], seg[2], seg[4], m) < x ? lo = m : hi = m; } return (lo + hi) / 2; }

/* ---------- announcements ---------- */
let live;
export function announce(text) {
  if (typeof document === "undefined" || !text) return;
  if (!live) { live = document.createElement("div"); live.className = "cm-sr"; live.setAttribute("role", "status"); live.setAttribute("aria-live", "polite"); document.body.append(live); }
  clearTimeout(live._t); live._t = setTimeout(() => live.textContent = text, 250);
}
