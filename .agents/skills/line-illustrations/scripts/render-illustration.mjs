#!/usr/bin/env node
// Validate line-illustration JSON and render it to SVG. Zero dependencies.
//   node render-illustration.mjs drawing.json            → drawing.svg next to it
//   node render-illustration.mjs set.json out/           → out/<n>-<name>.svg for each + out/index.html
//   add --static for SVGs without the drawing animation
// Input: { subject, paths: [{ d, tone, occludes }] } or { subject, parts: [...] } (see shapes.mjs),
// or an array of those / of { title, illustration }.
import { readFileSync, writeFileSync, mkdirSync } from "node:fs";
import { basename, dirname, extname, join } from "node:path";
import { expandParts } from "./shapes.mjs";

const W = 240, H = 180, ARITY = { M: 2, L: 2, C: 6, Q: 4, Z: 0 };
/* three line weights by brightness, like Linear: the solid silhouettes catch the light, interior
   marks sit back, the backing layer barely shows. Tile color is the full ink (~92% foreground). */
export const TONE = { highlight: 1, primary: 0.6, secondary: 0.3 };
const toneOf = p => p.tone === "secondary" ? "secondary" : p.occludes ? "highlight" : p.tone;
const esc = s => String(s).replace(/&/g, "&amp;").replace(/</g, "&lt;").replace(/>/g, "&gt;").replace(/"/g, "&quot;");

function pathError(d) {
  if (typeof d !== "string" || d.length < 3 || d.length > 1400) return "d must be a string of 3–1400 characters";
  if (!/^M[MLCQZ0-9.,\s+-]+$/.test(d)) return "use only absolute M, L, C, Q, Z, starting with M";
  for (const [, cmd, raw] of d.matchAll(/([MLCQZ])([^MLCQZ]*)/g)) {
    if (/^\s*,|,\s*,|,\s*$/.test(raw)) return `stray comma after ${cmd}`;
    const nums = raw.match(/[+-]?(?:\d*\.)?\d+/g) ?? [];
    if (raw.replace(/[+-]?(?:\d*\.)?\d+/g, "").replace(/[\s,]/g, "")) return `unreadable numbers after ${cmd}`;
    const n = ARITY[cmd];
    if (n === 0 ? nums.length : !nums.length || nums.length % n) return `${cmd} takes ${n || "no"} numbers per segment, got ${nums.length}`;
    const out = nums.find((v, i) => +v < 0 || +v > (i % 2 ? H : W));
    if (out !== undefined) return `coordinate ${out} is outside the ${W}×${H} canvas`;
  }
  return null;
}

/* ---- dot matrix: the one animated detail (Linear's twinkling 8px grids, or digit readouts) ---- */
const FONT = { // 3×5 digits, rows top to bottom
  0: ["111", "101", "101", "101", "111"], 1: ["010", "110", "010", "010", "111"], 2: ["111", "001", "111", "100", "111"],
  3: ["111", "001", "011", "001", "111"], 4: ["101", "101", "111", "001", "001"], 5: ["111", "100", "111", "001", "111"],
  6: ["111", "100", "111", "101", "111"], 7: ["111", "001", "010", "010", "010"], 8: ["111", "101", "111", "101", "111"],
  9: ["111", "101", "111", "001", "111"], " ": ["000", "000", "000", "000", "000"],
};
const MODES = ["twinkle", "wave", "digits"];
function matrixGrid(m) {
  if (m.mode !== "digits") return { cols: m.cols, rows: m.rows };
  const n = m.digits[0].length;
  return { cols: n * 4 - 1, rows: 5 };
}
function matrixError(m) {
  if (!MODES.includes(m.mode)) return `matrix.mode must be ${MODES.join(", ")}`;
  if (m.mode === "digits") {
    if (!Array.isArray(m.digits) || m.digits.length < 1 || m.digits.length > 12) return "matrix.digits: 1–12 frames, e.g. [\"12\", \"13\"]";
    const n = m.digits[0]?.length;
    if (!n || n > 4 || m.digits.some(f => typeof f !== "string" || f.length !== n || [...f].some(c => !(c in FONT)))) return "matrix.digits: frames of equal length (1–4), digits and spaces only";
  } else if (![m.cols, m.rows].every(v => Number.isInteger(v) && v >= 2 && v <= 12)) return "matrix.cols and rows: whole numbers 2–12";
  const { cols, rows } = matrixGrid(m), pitch = m.pitch ?? 6, r = m.r ?? 1.3;
  if (!(pitch >= 3 && pitch <= 12)) return "matrix.pitch: 3–12";
  if (!(r >= 0.6 && r <= pitch / 2)) return "matrix.r: 0.6 to half the pitch";
  if (m.affine !== undefined && !(Array.isArray(m.affine) && m.affine.length === 6 && m.affine.every(Number.isFinite))) return "matrix.affine: six numbers";
  const [bx0, by0, bx1, by1] = matrixBounds(m);
  if (!(bx0 >= 0 && by0 >= 0 && bx1 <= W && by1 <= H)) return "matrix falls outside the canvas";
  if (m.speed !== undefined && !(m.speed >= 0.25 && m.speed <= 4)) return "matrix.speed: 0.25–4";
  return null;
}
const rect = ([x0, y0, x1, y1]) => ({ d: `M${x0} ${y0}L${x1} ${y0}L${x1} ${y1}L${x0} ${y1}Z` });
/* a matrix may carry an affine (a b c d e f) that lays it onto an isometric face */
function matrixBounds(m) {
  const { cols, rows } = matrixGrid(m), pitch = m.pitch ?? 6, r = m.r ?? 1.3;
  const [a, b, c, d, e, f] = m.affine ?? [1, 0, 0, 1, 0, 0], xs = [m.x - r, m.x + (cols - 1) * pitch + r], ys = [m.y - r, m.y + (rows - 1) * pitch + r];
  const P = xs.flatMap(x => ys.map(y => [a * x + c * y + e, b * x + d * y + f]));
  return [Math.min(...P.map(p => p[0])), Math.min(...P.map(p => p[1])), Math.max(...P.map(p => p[0])), Math.max(...P.map(p => p[1]))];
}
const matrixBox = m => rect(matrixBounds(m).map(v => +v.toFixed(2)));
/* deterministic noise so a drawing twinkles the same way every time it renders */
function rng(seed) {
  let h = 2166136261;
  for (const c of seed) h = Math.imul(h ^ c.charCodeAt(0), 16777619);
  return () => { h = Math.imul(h ^ (h >>> 15), 2246822507); h = Math.imul(h ^ (h >>> 13), 3266489909); return ((h ^= h >>> 16) >>> 0) / 4294967296; };
}
function renderMatrix(m, id, seed) {
  const { cols, rows } = matrixGrid(m), pitch = m.pitch ?? 6, r = m.r ?? 1.3, speed = m.speed ?? 1, rand = rng(seed);
  const dot = (c, w, style) => `<circle cx="${+(m.x + c * pitch).toFixed(2)}" cy="${+(m.y + w * pitch).toFixed(2)}" r="${r}"${style ? ` style="${style}"` : ""}/>`;
  const f = v => +v.toFixed(2);
  let css = "", dots = "";
  if (m.mode === "twinkle") {
    css = `@keyframes ${id}tw{0%,100%{opacity:var(--b)}50%{opacity:var(--p)}}`;
    for (let w = 0; w < rows; w++) for (let c = 0; c < cols; c++) {
      const b = f(0.1 + rand() * 0.3), p = f(rand() < 0.35 ? 0.85 + rand() * 0.15 : b + 0.15), T = f((1.6 + rand() * 2.2) / speed);
      dots += dot(c, w, `--b:${b};--p:${p};opacity:${b};animation:${id}tw ${T}s ${f(-rand() * T)}s infinite ease-in-out`);
    }
  } else if (m.mode === "wave") {
    const T = f(2.4 / speed), step = T / (cols + rows);
    css = `@keyframes ${id}wv{0%,100%{opacity:.12}18%{opacity:1}40%{opacity:.12}}`;
    for (let w = 0; w < rows; w++) for (let c = 0; c < cols; c++) dots += dot(c, w, `opacity:.12;animation:${id}wv ${T}s ${f((c + w) * step - T)}s infinite ease-in-out`);
  } else {
    const N = m.digits.length, slot = 0.9 / speed, T = f(N * slot), on = f(100 / N), fade = f(Math.min(4, on / 4));
    css = `@keyframes ${id}dg{0%,${f(on - fade)}%{opacity:1}${on}%,100%{opacity:0}}`;
    for (let w = 0; w < rows; w++) for (let c = 0; c < cols; c++) dots += dot(c, w, "opacity:.12");
    m.digits.forEach((frame, i) => {
      let lit = "";
      [...frame].forEach((ch, k) => FONT[ch].forEach((row, w) => [...row].forEach((bit, c) => { if (bit === "1") lit += dot(k * 4 + c, w); })));
      dots += `<g style="opacity:${i ? 0 : 1};animation:${id}dg ${T}s ${N > 1 ? f(i * slot - T) : 0}s infinite steps(1,end)">${lit}</g>`;
    });
    if (N === 1) css = "";
  }
  css += `@media (prefers-reduced-motion:reduce){.${id}m *{animation:none!important}}`;
  return { css, svg: `<g class="${id}m" fill="currentColor" stroke="none"${m.affine ? ` transform="matrix(${m.affine.join(" ")})"` : ""}>${dots}</g>` };
}

export function validate(ill) {
  const errors = [];
  if (!ill || typeof ill !== "object") return ["not an object"];
  if (typeof ill.subject !== "string" || !ill.subject.trim() || ill.subject.length > 160) errors.push("subject: 1–160 characters");
  if (!Array.isArray(ill.paths) || ill.paths.length < 2 || ill.paths.length > 24) return [...errors, "paths: 2–24 entries"];
  ill.paths.forEach((p, i) => {
    if (p?.matrix) { const e = matrixError(p.matrix); if (e) errors.push(`paths[${i}]: ${e}`); return; }
    const e = pathError(p?.d);
    if (e) errors.push(`paths[${i}]: ${e}`);
    if (!(p?.tone in TONE)) errors.push(`paths[${i}]: tone must be highlight, primary or secondary`);
    if (p?.occludes !== undefined && typeof p.occludes !== "boolean") errors.push(`paths[${i}]: occludes must be a boolean`);
    if (p?.occludes && !e && !p.d.split(/(?=M)/).filter(Boolean).every(s => s.trimEnd().endsWith("Z"))) errors.push(`paths[${i}]: an occluding silhouette must close every subpath with Z`);
  });
  return errors;
}

/* bounding box of the drawn curve (Béziers sampled, so controls don't inflate it) */
function bbox(paths) {
  let x0 = Infinity, y0 = Infinity, x1 = -Infinity, y1 = -Infinity;
  const add = (x, y) => { x0 = Math.min(x0, x); y0 = Math.min(y0, y); x1 = Math.max(x1, x); y1 = Math.max(y1, y); };
  for (const p of paths) {
    const d = p.matrix ? matrixBox(p.matrix).d : p.d;
    let cx = 0, cy = 0, sx = 0, sy = 0;
    for (const [, cmd, raw] of d.matchAll(/([MLCQZ])([^MLCQZ]*)/g)) {
      const n = (raw.match(/[+-]?(?:\d*\.)?\d+/g) ?? []).map(Number);
      if (cmd === "Z") { cx = sx; cy = sy; continue; }
      for (let i = 0; i < n.length; i += ARITY[cmd]) {
        const s = n.slice(i, i + ARITY[cmd]);
        if (cmd === "M" || cmd === "L") { [cx, cy] = s; add(cx, cy); if (cmd === "M" && i === 0) [sx, sy] = s; continue; }
        for (let t = 0; t <= 1; t += 1 / 24) {
          const u = 1 - t;
          const p = cmd === "C"
            ? [u ** 3 * cx + 3 * u * u * t * s[0] + 3 * u * t * t * s[2] + t ** 3 * s[4], u ** 3 * cy + 3 * u * u * t * s[1] + 3 * u * t * t * s[3] + t ** 3 * s[5]]
            : [u * u * cx + 2 * u * t * s[0] + t * t * s[2], u * u * cy + 2 * u * t * s[1] + t * t * s[3]];
          add(...p);
        }
        [cx, cy] = s.slice(-2); add(cx, cy);
      }
    }
  }
  const pad = Math.max(x1 - x0, y1 - y0) / 120;
  return [x0 - pad, y0 - pad, x1 - x0 + pad * 2, y1 - y0 + pad * 2].map(v => +v.toFixed(2));
}

/* ---- the drawing animation: a technical drawing, in CSS inside the SVG, played once ----
   construction lines (the drawing's straight edges, extended past both ends so they cross at the true
   corners) draw in, the pen plots each stroke in order at a steady speed, the construction lines are
   erased, then the dot grid switches on. Each stroke is revealed by a mask: a wider, scaling copy of
   its own path with pathLength="1", so the dash runs in drawing units whatever size the SVG is shown
   at, while the visible line keeps its fixed pixel width. At rest (and under prefers-reduced-motion)
   the SVG is the finished drawing. */
function segs(d) {
  const out = []; let cur = [0, 0], start = [0, 0];
  for (const [, cmd, raw] of d.matchAll(/([MLCQZ])([^MLCQZ]*)/g)) {
    const v = (raw.match(/[+-]?(?:\d*\.)?\d+/g) ?? []).map(Number), P = [];
    for (let i = 0; i < v.length; i += 2) P.push([v[i], v[i + 1]]);
    if (cmd === "M") { cur = start = P[0]; P.slice(1).forEach(q => { out.push([cur, q]); cur = q; }); }
    else if (cmd === "Z") { out.push([cur, start]); cur = start; }
    else { const k = cmd === "L" ? 1 : cmd === "Q" ? 2 : 3; for (let i = 0; i < P.length; i += k) { out.push([cur, ...P.slice(i, i + k)]); cur = P[i + k - 1]; } }
  }
  return out;
}
function curveLength(s) {
  if (s.length === 2) return Math.hypot(s[1][0] - s[0][0], s[1][1] - s[0][1]);
  let len = 0, prev = s[0];
  for (let i = 1; i <= 16; i++) {
    const t = i / 16, u = 1 - t;
    const p = s.length === 3 ? [0, 1].map(k => u * u * s[0][k] + 2 * u * t * s[1][k] + t * t * s[2][k])
      : [0, 1].map(k => u ** 3 * s[0][k] + 3 * u * u * t * s[1][k] + 3 * u * t * t * s[2][k] + t ** 3 * s[3][k]);
    len += Math.hypot(p[0] - prev[0], p[1] - prev[1]); prev = p;
  }
  return len;
}
function guideLines(paths, size) {
  const lines = [], a = size * 0.09;
  for (const p of paths) for (const s of segs(p.d)) {
    if (s.length !== 2) continue;
    const [q0, q1] = s, dx = q1[0] - q0[0], dy = q1[1] - q0[1], len = Math.hypot(dx, dy);
    if (len < size * 0.12) continue;
    const u = [dx / len, dy / len], off = -q0[0] * u[1] + q0[1] * u[0], t0 = q0[0] * u[0] + q0[1] * u[1], t1 = t0 + len;
    const same = lines.find(l => Math.abs(l.u[0] * u[1] - l.u[1] * u[0]) < 0.01 && Math.abs(l.off - off * (l.u[0] * u[0] + l.u[1] * u[1])) < size * 0.004);
    if (same) { const k = same.u[0] * u[0] + same.u[1] * u[1], [s0, s1] = [t0 * k, t1 * k].sort((m, n) => m - n); same.t0 = Math.min(same.t0, s0); same.t1 = Math.max(same.t1, s1); }
    else lines.push({ u, off, t0, t1 });
  }
  const f = v => +v.toFixed(2);
  return lines.sort((l, m) => (m.t1 - m.t0) - (l.t1 - l.t0)).slice(0, 10).map(({ u, off, t0, t1 }) => {
    const at = t => [f(t * u[0] - off * u[1]), f(t * u[1] + off * u[0])];
    return [...at(t0 - a), ...at(t1 + a)];
  });
}
export const MOTION = { guides: 0.45, ink: 1.5, erase: 0.42 }; // seconds

export function render(ill, { id = "il", strokeWidth = 1, animate = true } = {}) {
  const P = ill.paths, masks = [], body = [], styles = [], box = bbox(P), f = v => +v.toFixed(3);
  let anim = null;
  if (animate) {
    const lens = P.map(p => p.matrix ? 0 : segs(p.d).reduce((t, s) => t + curveLength(s), 0)), total = lens.reduce((a, b) => a + b, 0) || 1;
    let t = MOTION.guides;
    const at = lens.map(l => { if (!l) return null; const d = Math.max(0.05, MOTION.ink * l / total), s = [f(t), f(d)]; t += d * 0.85; return s; });
    const done = t + 0.15, guides = guideLines(P.filter(p => !p.matrix), Math.max(box[2], box[3]));
    styles.push(`@keyframes ${id}d{from{stroke-dashoffset:1.05}to{stroke-dashoffset:0}}@keyframes ${id}ge{from{stroke-dashoffset:0}to{stroke-dashoffset:-1.05}}@keyframes ${id}in{from{opacity:0}}`
      + `.${id}p{stroke-dasharray:1 2;animation:${id}d var(--d) cubic-bezier(.4,0,.6,1) var(--t) both}`
      + `.${id}g{stroke-dasharray:1 2;stroke-dashoffset:-1.05;animation:${id}d ${MOTION.guides}s cubic-bezier(.3,0,.2,1) var(--t) both,${id}ge ${MOTION.erase}s cubic-bezier(.5,0,.75,0) var(--e) forwards}`
      + `.${id}i{animation:${id}in .4s ease ${f(done + 0.2)}s both}`
      + `@media (prefers-reduced-motion:reduce){.${id}p,.${id}g,.${id}i{animation:none}}`);
    const reveal = (key, d, cls, style) => { masks.push(`<mask id="${id}-${key}" maskUnits="userSpaceOnUse" x="-40" y="-40" width="${W + 80}" height="${H + 80}"><path d="${d}" pathLength="1" fill="none" stroke="white" stroke-width="4" class="${cls}" style="${style}"/></mask>`); return `url(#${id}-${key})`; };
    anim = { at, reveal, guides: `<g opacity=".22" stroke-width=".75">${guides.map(([x1, y1, x2, y2], i) => { const d = `M${x1} ${y1}L${x2} ${y2}`; return `<path d="${d}" vector-effect="non-scaling-stroke" mask="${reveal(`g${i}`, d, `${id}g`, `--t:${f(i * 0.03)}s;--e:${f(done + i * 0.04)}s`)}"/>`; }).join("")}</g>` };
  }
  P.forEach((p, i) => {
    const front = P.slice(i + 1).filter(q => q.occludes);
    if (front.length) masks.push(`<mask id="${id}-${i}" maskUnits="userSpaceOnUse" x="0" y="0" width="${W}" height="${H}" style="mask-type:luminance"><rect width="${W}" height="${H}" fill="white" stroke="none"/>${front.map(q => `<path d="${q.d}" fill="black" stroke="black" vector-effect="non-scaling-stroke"/>`).join("")}</mask>`);
    if (p.matrix) {
      const { css, svg } = renderMatrix(p.matrix, `${id}x${i}`, `${ill.subject}:${i}`);
      styles.push(css);
      const g = anim ? `<g class="${id}i">${svg}</g>` : svg;
      return body.push(front.length ? `<g mask="url(#${id}-${i})">${g}</g>` : g);
    }
    const a = anim?.at[i], line = `<path d="${p.d}" vector-effect="non-scaling-stroke"${TONE[toneOf(p)] < 1 ? ` opacity="${TONE[toneOf(p)]}"` : ""}${front.length ? ` mask="url(#${id}-${i})"` : ""}/>`;
    body.push(a ? `<g mask="${anim.reveal(`r${i}`, p.d, `${id}p`, `--t:${a[0]}s;--d:${a[1]}s`)}">${line}</g>` : line);
  });
  return `<svg xmlns="http://www.w3.org/2000/svg" viewBox="${box.join(" ")}" fill="none" stroke="currentColor" stroke-width="${strokeWidth}" stroke-linecap="round" stroke-linejoin="round" shape-rendering="geometricPrecision" role="img" aria-label="${esc(ill.subject)}">${styles.length ? `<style>${styles.join("")}</style>` : ""}${masks.length ? `<defs>${masks.join("")}</defs>` : ""}${anim ? anim.guides : ""}${body.join("")}</svg>`;
}

const slug = s => s.toLowerCase().normalize("NFKD").replace(/[^a-z0-9]+/g, "-").replace(/^-|-$/g, "").slice(0, 48) || "drawing";

function main(argv) {
  const animate = !argv.includes("--static"), [input, outDir] = argv.filter(a => a !== "--static");
  if (!input) { console.error("usage: render-illustration.mjs <drawing.json | set.json> [out-dir]"); process.exit(2); }
  const data = JSON.parse(readFileSync(input, "utf8"));
  let failed = 0;
  const items = (Array.isArray(data) ? data : [data]).map(x => x.illustration ? x : { title: x.subject, illustration: x }).map((x, n) => {
    try { return { ...x, illustration: expandParts(x.illustration) }; } catch (e) { failed++; console.error(`✗ ${x.title ?? `#${n + 1}`}\n  ${e.message}`); return { ...x, broken: true }; }
  });
  const rendered = items.map((it, n) => {
    if (it.broken) return null;
    const errors = validate(it.illustration);
    if (errors.length) { failed++; console.error(`✗ ${it.title ?? `#${n + 1}`}\n  ${errors.join("\n  ")}`); return null; }
    return { ...it, svg: render(it.illustration, { id: `il${n}`, animate }) };
  });
  if (failed) { console.error(`${failed} of ${items.length} failed validation; nothing written.`); process.exit(1); }

  if (!Array.isArray(data) && !outDir) {
    const file = join(dirname(input), `${basename(input, extname(input))}.svg`);
    writeFileSync(file, rendered[0].svg);
    return console.log(`✓ ${file}`);
  }
  const dir = outDir || join(dirname(input), basename(input, extname(input)));
  mkdirSync(dir, { recursive: true });
  rendered.forEach((r, n) => writeFileSync(join(dir, `${String(n + 1).padStart(2, "0")}-${slug(r.title)}.svg`), r.svg));
  const cards = theme => rendered.map(r => `<figure><div class="art">${r.svg.replace(/id="il(\d+)-/g, `id="${theme}$1-`).replace(/url\(#il(\d+)-/g, `url(#${theme}$1-`)}</div><figcaption>${esc(r.title)}</figcaption></figure>`).join("");
  writeFileSync(join(dir, "index.html"), `<!doctype html><meta charset="utf-8"><title>Line illustrations</title><style>
body{margin:0;font:13px/1.4 -apple-system,BlinkMacSystemFont,sans-serif;display:grid;grid-template-columns:1fr 1fr}
section{padding:24px;display:grid;grid-template-columns:repeat(auto-fill,minmax(180px,1fr));gap:12px;align-content:start}
.light{background:#f6f6f7;color:#1d1d1f}.dark{background:#111113;color:#ededef}
figure{margin:0;padding:14px;border-radius:14px}.light figure{background:#fff;box-shadow:0 0 0 .5px #0001}.dark figure{background:#1b1b1e;box-shadow:0 0 0 .5px #fff1}
.art{height:80px;color:color-mix(in srgb,currentColor 92%,transparent)}.art svg{width:100%;height:100%}
figcaption{margin-top:10px}</style><section class="light">${cards("l")}</section><section class="dark">${cards("d")}</section>`);
  console.log(`✓ ${rendered.length} drawings → ${dir}/ (open index.html to review)`);
}

if (import.meta.url === `file://${process.argv[1]}`) main(process.argv.slice(2));
