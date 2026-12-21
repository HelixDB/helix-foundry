#!/usr/bin/env node
// cutout.mjs — turn icons generated on a white background into clean transparent PNGs, cropped and
// re-centred on one square canvas with the same padding and optical size, so a set lines up.
// Zero dependencies (node:zlib PNG decode and encode).
//
//   node cutout.mjs raw/*.png --out icons/                 → icons/<name>.png, 1024², 10% padding
//   node cutout.mjs raw/lamp.png --size 512 --pad 0.12      → a smaller canvas, more air
//   node cutout.mjs raw/*.png --out icons/ --no-shadow      → drop the soft contact shading
//   node cutout.mjs raw/*.png --out icons/ --preview        → also <name>.check.png on white, grey and black
//   node cutout.mjs clips/lamp.mp4 --out icons/ --trim 0,3.2  → icons/lamp.webm: a clip on white → WebM with alpha (ffmpeg),
//                                                              every frame cut out with the first frame's crop, 60 fps
//                                                              (--spill: light the object throws on the floor is shading, not object)
//
// How: the background colour is read from the corners. Everything reachable from the border through
// near-background pixels is background; holes in the object (a handle, the gap under a lamp arm) are
// background when they are big and flat. The object is opaque. Its antialiased rim is unmixed
// against the colour just inside it, so the rim keeps the object's colour (no white halo on dark).
// Faint grey shading on the background next to the object becomes translucent black, so the
// contact shading the model drew survives on any background. Then: crop, scale so dense shapes and
// airy shapes look the same size (optical size), centre, and pad.
import { readFileSync, writeFileSync, mkdirSync } from "node:fs";
import { basename, extname, join, resolve, dirname } from "node:path";
import { inflateSync, deflateSync } from "node:zlib";
import { execFileSync } from "node:child_process";
import { mkdtempSync, readdirSync, rmSync } from "node:fs";
import { tmpdir } from "node:os";

/* ---------- PNG ---------- */
const CRC = new Int32Array(256).map((_, n) => { let c = n; for (let k = 0; k < 8; k++) c = c & 1 ? 0xedb88320 ^ (c >>> 1) : c >>> 1; return c; });
const crc32 = buf => { let c = -1; for (const b of buf) c = CRC[(c ^ b) & 255] ^ (c >>> 8); return (c ^ -1) >>> 0; };
/* decode → { width, height, data: Uint8Array RGBA } ; 8- and 16-bit gray, gray+alpha, RGB, RGBA and palette, not interlaced */
export function decodePNG(buf) {
  if (buf.readUInt32BE(0) !== 0x89504e47) throw new Error("not a PNG");
  let p = 8, w, h, depth, type, inter, pal = null, trns = null; const idat = [];
  while (p < buf.length) {
    const len = buf.readUInt32BE(p), t = buf.toString("latin1", p + 4, p + 8), d = buf.subarray(p + 8, p + 8 + len); p += 12 + len;
    if (t === "IHDR") { w = d.readUInt32BE(0); h = d.readUInt32BE(4); depth = d[8]; type = d[9]; inter = d[12]; }
    else if (t === "PLTE") pal = d; else if (t === "tRNS") trns = d; else if (t === "IDAT") idat.push(d); else if (t === "IEND") break;
  }
  if (inter) throw new Error("interlaced PNGs aren't supported; re-save without interlacing");
  const ch = { 0: 1, 2: 3, 3: 1, 4: 2, 6: 4 }[type], bpp = Math.max(1, ch * depth / 8), stride = Math.ceil(w * ch * depth / 8);
  const raw = inflateSync(Buffer.concat(idat)), px = new Uint8Array(stride * h);
  for (let y = 0; y < h; y++) {
    const f = raw[y * (stride + 1)], src = raw.subarray(y * (stride + 1) + 1, (y + 1) * (stride + 1)), row = px.subarray(y * stride, (y + 1) * stride), up = y ? px.subarray((y - 1) * stride, y * stride) : null;
    for (let x = 0; x < stride; x++) {
      const a = x >= bpp ? row[x - bpp] : 0, b = up ? up[x] : 0, c = up && x >= bpp ? up[x - bpp] : 0;
      let v = src[x];
      if (f === 1) v += a; else if (f === 2) v += b; else if (f === 3) v += (a + b) >> 1;
      else if (f === 4) { const pp = a + b - c, pa = Math.abs(pp - a), pb = Math.abs(pp - b), pc = Math.abs(pp - c); v += pa <= pb && pa <= pc ? a : pb <= pc ? b : c; }
      row[x] = v & 255;
    }
  }
  const out = new Uint8Array(w * h * 4), sample = (y, i) => depth === 16 ? px[y * stride + i * 2] : depth === 8 ? px[y * stride + i] : (px[y * stride + (i * depth >> 3)] >> (8 - depth - (i * depth & 7))) & ((1 << depth) - 1);
  for (let y = 0; y < h; y++) for (let x = 0; x < w; x++) {
    const o = (y * w + x) * 4;
    if (type === 3) { const k = sample(y, x); out[o] = pal[k * 3]; out[o + 1] = pal[k * 3 + 1]; out[o + 2] = pal[k * 3 + 2]; out[o + 3] = trns && k < trns.length ? trns[k] : 255; continue; }
    const s = i => sample(y, x * ch + i), scale = depth < 8 ? 255 / ((1 << depth) - 1) : 1;
    if (ch <= 2) { const g = s(0) * scale; out[o] = out[o + 1] = out[o + 2] = g; out[o + 3] = ch === 2 ? s(1) : 255; }
    else { out[o] = s(0); out[o + 1] = s(1); out[o + 2] = s(2); out[o + 3] = ch === 4 ? s(3) : 255; }
  }
  return { width: w, height: h, data: out };
}
export function encodePNG({ width: w, height: h, data }) {
  const stride = w * 4, raw = Buffer.alloc((stride + 1) * h);
  for (let y = 0; y < h; y++) { // Paeth on every row: small files, no choices to tune
    raw[y * (stride + 1)] = 4;
    for (let x = 0; x < stride; x++) {
      const i = y * stride + x, a = x >= 4 ? data[i - 4] : 0, b = y ? data[i - stride] : 0, c = x >= 4 && y ? data[i - stride - 4] : 0;
      const p = a + b - c, pa = Math.abs(p - a), pb = Math.abs(p - b), pc = Math.abs(p - c);
      raw[y * (stride + 1) + 1 + x] = (data[i] - (pa <= pb && pa <= pc ? a : pb <= pc ? b : c)) & 255;
    }
  }
  const chunk = (t, d) => { const b = Buffer.alloc(12 + d.length); b.writeUInt32BE(d.length, 0); b.write(t, 4, "latin1"); d.copy(b, 8); b.writeUInt32BE(crc32(b.subarray(4, 8 + d.length)), 8 + d.length); return b; };
  const ihdr = Buffer.alloc(13); ihdr.writeUInt32BE(w, 0); ihdr.writeUInt32BE(h, 4); ihdr[8] = 8; ihdr[9] = 6;
  return Buffer.concat([Buffer.from([0x89, 0x50, 0x4e, 0x47, 0x0d, 0x0a, 0x1a, 0x0a]), chunk("IHDR", ihdr), chunk("IDAT", deflateSync(raw, { level: 9 })), chunk("IEND", Buffer.alloc(0))]);
}

/* ---------- background → alpha ---------- */
export function cutout(img, { shadow = true, tolerance = 12, spill = false } = {}) {
  const { width: w, height: h, data } = img, n = w * h;
  if (data.some((v, i) => i % 4 === 3 && v < 250)) return { ...img, data: data.slice(), already: true }; // already transparent: leave it
  // background colour: the median of the four corner patches
  const pick = []; for (const [cx, cy] of [[0, 0], [w - 12, 0], [0, h - 12], [w - 12, h - 12]]) for (let y = cy; y < cy + 12; y++) for (let x = cx; x < cx + 12; x++) pick.push(y * w + x);
  const B = [0, 1, 2].map(c => pick.map(i => data[i * 4 + c]).sort((a, b) => a - b)[pick.length >> 1]);
  const dist = new Float32Array(n); // how far below the background each pixel is (white bg: darkness), and its chroma
  for (let i = 0; i < n; i++) dist[i] = Math.max(B[0] - data[i * 4], B[1] - data[i * 4 + 1], B[2] - data[i * 4 + 2], Math.abs(data[i * 4] - data[i * 4 + 1]) * .6, Math.abs(data[i * 4 + 1] - data[i * 4 + 2]) * .6, 0);
  // 1. background = near-background pixels connected to the border
  const bg = new Uint8Array(n), q = new Int32Array(n); let qh = 0, qt = 0;
  const push = i => { if (!bg[i] && dist[i] <= tolerance) { bg[i] = 1; q[qt++] = i; } };
  for (let x = 0; x < w; x++) { push(x); push((h - 1) * w + x); } for (let y = 0; y < h; y++) { push(y * w); push(y * w + w - 1); }
  while (qh < qt) { const i = q[qh++], x = i % w, y = (i / w) | 0; if (x) push(i - 1); if (x < w - 1) push(i + 1); if (y) push(i - w); if (y < h - 1) push(i + w); }
  // 1b. contact shading: smooth, neutral grey reachable from the background through small steps (a silhouette edge is a big step)
  const shade = new Uint8Array(n);
  { const neutral = i => Math.max(data[i * 4], data[i * 4 + 1], data[i * 4 + 2]) - Math.min(data[i * 4], data[i * 4 + 1], data[i * 4 + 2]) < (spill ? 48 : 7); // spill: warm light thrown on the floor (a lamp switching on) counts too
    const dark = i => Math.max(0, B[0] - data[i * 4], B[1] - data[i * 4 + 1], B[2] - data[i * 4 + 2]);
    qh = qt = 0; for (let i = 0; i < n; i++) if (bg[i]) q[qt++] = i;
    while (qh < qt) { const i = q[qh++], x = i % w, y = (i / w) | 0;
      for (const j of [x ? i - 1 : -1, x < w - 1 ? i + 1 : -1, y ? i - w : -1, y < h - 1 ? i + w : -1])
        if (j >= 0 && !bg[j] && !shade[j] && neutral(j) && dark(j) <= tolerance * 2.7 && Math.abs(dark(j) - dark(i)) < 4) { shade[j] = 1; q[qt++] = j; } }
    for (let i = 0; i < n; i++) if (shade[i]) bg[i] = 1; }
  // 2. holes: enclosed near-background regions that are big and flat (a handle's opening), not highlights
  const seen = new Uint8Array(n), minHole = Math.round(n * 0.0004);
  for (let s = 0; s < n; s++) {
    if (bg[s] || seen[s] || dist[s] > tolerance * .5) continue;
    const comp = []; let sum = 0; qh = qt = 0; q[qt++] = s; seen[s] = 1;
    while (qh < qt) { const i = q[qh++]; comp.push(i); sum += dist[i]; const x = i % w, y = (i / w) | 0;
      for (const j of [x ? i - 1 : -1, x < w - 1 ? i + 1 : -1, y ? i - w : -1, y < h - 1 ? i + w : -1]) if (j >= 0 && !seen[j] && !bg[j] && dist[j] <= tolerance * .5) { seen[j] = 1; q[qt++] = j; } }
    if (comp.length < minHole || sum / comp.length >= tolerance * .2) continue;
    // a real hole is ringed by clearly darker object pixels 3 px out; a highlight fades into its surroundings
    const inC = new Uint8Array(n); for (const i of comp) inC[i] = 1; let ring = 0, rn = 0;
    for (const i of comp) { const x = i % w, y = (i / w) | 0; for (const [dx, dy] of [[3, 0], [-3, 0], [0, 3], [0, -3]]) { const xx = x + dx, yy = y + dy; if (xx < 0 || yy < 0 || xx >= w || yy >= h) continue; const j = yy * w + xx; if (!inC[j] && !bg[j]) { ring += dist[j]; rn++; } } }
    if (rn && ring / rn > tolerance * 2.3) for (const i of comp) bg[i] = 1;
  }
  // 3. close tiny bites the flood took out of bright rims (radius 2)
  const obj = new Uint8Array(n); for (let i = 0; i < n; i++) obj[i] = bg[i] ? 0 : 1;
  const morph = (src, grow) => { const o = new Uint8Array(n); for (let y = 0; y < h; y++) for (let x = 0; x < w; x++) { let v = grow ? 0 : 1; for (let dy = -2; dy <= 2 && (grow ? !v : v); dy++) for (let dx = -2; dx <= 2; dx++) { if (dx * dx + dy * dy > 5) continue; const xx = x + dx, yy = y + dy; const s2 = xx < 0 || yy < 0 || xx >= w || yy >= h ? 0 : src[yy * w + xx]; if (grow ? s2 : !s2) { v = grow ? 1 : 0; break; } } o[y * w + x] = v; } return o; };
  const solid = morph(morph(obj, true), false);
  // 4. alpha: object opaque; its rim unmixed against the colour just inside; shading → translucent black
  const out = new Uint8Array(n * 4), inside = (x, y) => x >= 0 && y >= 0 && x < w && y < h && solid[y * w + x];
  const db = new Uint8Array(n).fill(9); // distance from the background into the object, up to 3 px
  { const Q = []; for (let i = 0; i < n; i++) if (!solid[i]) { db[i] = 0; Q.push(i); } for (let k = 0; k < Q.length; k++) { const i = Q[k], x = i % w, y = (i / w) | 0; if (db[i] >= 3) continue;
      for (const j of [x ? i - 1 : -1, x < w - 1 ? i + 1 : -1, y ? i - w : -1, y < h - 1 ? i + w : -1]) if (j >= 0 && db[j] > db[i] + 1) { db[j] = db[i] + 1; Q.push(j); } } }
  const dt = new Float32Array(n).fill(1e9); // distance to the object (for the shading falloff)
  { const Q = []; for (let i = 0; i < n; i++) if (solid[i]) { dt[i] = 0; Q.push(i); } for (let k = 0; k < Q.length; k++) { const i = Q[k], x = i % w, y = (i / w) | 0; if (dt[i] > 90) continue;
      for (const j of [x ? i - 1 : -1, x < w - 1 ? i + 1 : -1, y ? i - w : -1, y < h - 1 ? i + w : -1]) if (j >= 0 && dt[j] > dt[i] + 1) { dt[j] = dt[i] + 1; Q.push(j); } } }
  for (let y = 0; y < h; y++) for (let x = 0; x < w; x++) {
    const i = y * w + x, o = i * 4, C = [data[o], data[o + 1], data[o + 2]];
    const rim = solid[i] ? db[i] <= 3 : dt[i] <= 2; // a 3 px band each side: antialiasing and soft light bevels fading into the background
    if (!rim) {
      if (solid[i]) { out[o] = C[0]; out[o + 1] = C[1]; out[o + 2] = C[2]; out[o + 3] = 255; continue; }
      const dk = Math.max(0, B[0] - C[0], B[1] - C[1], B[2] - C[2]) - 2; // contact shading, as black with alpha
      out[o + 3] = shadow && dk > 0 && dt[i] < 90 ? Math.round(Math.min(255, dk / B[1] * 255) * (1 - dt[i] / 90)) : 0;
      continue;
    }
    // the colour just inside: average of solid pixels 2–5 px away, past the band
    let F = [0, 0, 0], cnt = 0;
    for (let dy = -6; dy <= 6; dy++) for (let dx = -6; dx <= 6; dx++) { const r2 = dx * dx + dy * dy; if (r2 < 4 || r2 > 36) continue; const xx = x + dx, yy = y + dy;
      if (inside(xx, yy) && db[yy * w + xx] > 3) { const k = (yy * w + xx) * 4; F[0] += data[k]; F[1] += data[k + 1]; F[2] += data[k + 2]; cnt++; } }
    if (!cnt) { if (solid[i]) { out[o] = C[0]; out[o + 1] = C[1]; out[o + 2] = C[2]; out[o + 3] = 255; } continue; }
    F = F.map(v => v / cnt);
    const BF = [B[0] - F[0], B[1] - F[1], B[2] - F[2]], BC = [B[0] - C[0], B[1] - C[1], B[2] - C[2]], len2 = BF[0] ** 2 + BF[1] ** 2 + BF[2] ** 2;
    // project the pixel onto the line from the background to the inside colour: that's its coverage
    let a = len2 > 400 ? (BC[0] * BF[0] + BC[1] * BF[1] + BC[2] * BF[2]) / len2 : Math.max(...BC) / Math.max(8, Math.max(...BF)); // near-white parts: by darkness
    a = Math.max(0, Math.min(1, a)); if (solid[i] && db[i] >= 3) a = Math.max(a, .6); // the band's inner edge never goes thin
    if (a < 0.02) { out[o + 3] = 0; continue; }
    // unmix: what colour would give C over the background at this coverage (clamped towards F, no white fringe)
    for (let c = 0; c < 3; c++) { const u = B[c] - BC[c] / a; out[o + c] = Math.round(Math.max(0, Math.min(255, a > .85 ? u : F[c] + (u - F[c]) * a))); }
    out[o + 3] = Math.round(a * 255);
  }
  return { width: w, height: h, data: out, background: B };
}

/* ---------- crop, optical size, centre ---------- */
function bounds({ width: w, height: h, data }, min) {
  let x0 = w, y0 = h, x1 = -1, y1 = -1, area = 0;
  for (let y = 0; y < h; y++) for (let x = 0; x < w; x++) { const a = data[(y * w + x) * 4 + 3]; if (a >= min) { if (x < x0) x0 = x; if (x > x1) x1 = x; if (y < y0) y0 = y; if (y > y1) y1 = y; } if (a > 128) area++; }
  return x1 < 0 ? null : { x0, y0, x1: x1 + 1, y1: y1 + 1, area };
}
/* separable Lanczos-3 on premultiplied colour: good both up and down */
function resample(img, sx, sy, sw, sh, dw, dh) {
  const { width: w, data } = img, lz = x => x === 0 ? 1 : Math.abs(x) >= 3 ? 0 : 3 * Math.sin(Math.PI * x) * Math.sin(Math.PI * x / 3) / (Math.PI * Math.PI * x * x);
  const pass = (srcLen, dstLen, start, span) => { const s = span / dstLen, sup = 3 * Math.max(1, s), taps = [];
    for (let d = 0; d < dstLen; d++) { const c = start + (d + .5) * s - .5, lo = Math.floor(c - sup), hi = Math.ceil(c + sup), ws = []; let tot = 0;
      for (let k = lo; k <= hi; k++) { const wt = lz((k - c) / Math.max(1, s)); if (wt) { ws.push([Math.min(srcLen - 1, Math.max(0, k)), wt]); tot += wt; } } taps.push(ws.map(([k, wt]) => [k, wt / tot])); } return taps; };
  const tx = pass(w, dw, sx, sw), ty = pass(img.height, dh, sy, sh), rowsNeeded = new Set(ty.flatMap(t => t.map(([k]) => k)));
  const mid = new Map();
  for (const y of rowsNeeded) { const r = new Float32Array(dw * 4);
    for (let x = 0; x < dw; x++) { let R = 0, G = 0, Bc = 0, A = 0; for (const [k, wt] of tx[x]) { const o = (y * w + k) * 4, a = data[o + 3] / 255; R += data[o] * a * wt; G += data[o + 1] * a * wt; Bc += data[o + 2] * a * wt; A += a * wt; } r.set([R, G, Bc, A], x * 4); }
    mid.set(y, r); }
  const out = new Uint8Array(dw * dh * 4);
  for (let y = 0; y < dh; y++) for (let x = 0; x < dw; x++) { let R = 0, G = 0, Bc = 0, A = 0; for (const [k, wt] of ty[y]) { const r = mid.get(k); R += r[x * 4] * wt; G += r[x * 4 + 1] * wt; Bc += r[x * 4 + 2] * wt; A += r[x * 4 + 3] * wt; }
    const o = (y * dw + x) * 4; A = Math.max(0, Math.min(1, A)); out[o + 3] = Math.round(A * 255); if (A > 1e-4) { out[o] = Math.max(0, Math.min(255, Math.round(R / A))); out[o + 1] = Math.max(0, Math.min(255, Math.round(G / A))); out[o + 2] = Math.max(0, Math.min(255, Math.round(Bc / A))); } }
  return out;
}
/* every icon on the same square canvas (lock: reuse another frame's crop, so the frames of a clip stay aligned): same padding, the same optical size (a dense box ends up a
   little smaller than an airy lamp, so they look the same size), centred on the object (not its shadow) */
export function fit(img, { size = 1024, pad = 0.1, lock = null } = {}) {
  if (lock) { const half = size / 2 / lock.scale; return { width: size, height: size, data: resample(img, lock.cx - half, lock.cy - half, half * 2, half * 2, size, size), scale: lock.scale, lock }; }
  const ob = bounds(img, 128), all = bounds(img, 6); if (!ob) throw new Error("nothing left after the cutout: is the background white?");
  const target = size * (1 - 2 * pad), side = Math.max(ob.x1 - ob.x0, ob.y1 - ob.y0), optical = Math.sqrt(side * Math.sqrt(ob.area / 0.7));
  const scale = Math.min(target / side, target / optical);
  const cx = (ob.x0 + ob.x1) / 2, cy = (ob.y0 + ob.y1) / 2;
  const half = size / 2 / scale; // the source square that maps onto the canvas
  const out = resample(img, cx - half, cy - half, half * 2, half * 2, size, size);
  return { width: size, height: size, data: out, scale, fill: side * scale / size, shadowClipped: all && (all.y1 - cy) * scale > size / 2, lock: { cx, cy, scale } };
}

/* halo score for the checker: how bright the semi-transparent rim is compared with the opaque edge just inside */
export function haloScore({ width: w, height: h, data }) {
  let rim = 0, n = 0;
  for (let y = 1; y < h - 1; y++) for (let x = 1; x < w - 1; x++) { const o = (y * w + x) * 4, a = data[o + 3]; if (a < 40 || a > 215) continue;
    let inner = null; for (const [dx, dy] of [[1, 0], [-1, 0], [0, 1], [0, -1], [2, 0], [-2, 0], [0, 2], [0, -2]]) { const k = ((y + dy) * w + x + dx) * 4; if (data[k + 3] === 255) { inner = k; break; } }
    if (inner === null) continue; const L = (data[o] + data[o + 1] + data[o + 2]) / 3, Li = (data[inner] + data[inner + 1] + data[inner + 2]) / 3; rim += Math.max(0, L - Li - 12); n++; }
  return n ? rim / n : 0;
}

/* a check image: the icon on white, mid grey and near-black, side by side */
export function preview(img) {
  const { width: w, height: h, data } = img, bgs = [[255, 255, 255], [128, 128, 132], [17, 17, 19]], out = new Uint8Array(w * 3 * h * 4);
  for (let k = 0; k < 3; k++) for (let y = 0; y < h; y++) for (let x = 0; x < w; x++) { const s = (y * w + x) * 4, d = (y * w * 3 + k * w + x) * 4, a = data[s + 3] / 255;
    for (let c = 0; c < 3; c++) out[d + c] = Math.round(data[s + c] * a + bgs[k][c] * (1 - a)); out[d + 3] = 255; }
  return { width: w * 3, height: h, data: out };
}

/* ---------- CLI ---------- */
const isMain = process.argv[1] && resolve(process.argv[1]) === resolve(new URL(import.meta.url).pathname);
if (isMain) {
  const argv = process.argv.slice(2), files = [], opt = { out: null, size: 1024, pad: .1, shadow: true, preview: false, trim: null, fps: 60, spill: false };
  for (let i = 0; i < argv.length; i++) { const a = argv[i];
    if (a === "--out") opt.out = argv[++i]; else if (a === "--size") opt.size = +argv[++i]; else if (a === "--pad") opt.pad = +argv[++i];
    else if (a === "--no-shadow") opt.shadow = false; else if (a === "--preview") opt.preview = true; else if (a === "--trim") opt.trim = argv[++i].split(","); else if (a === "--spill") opt.spill = true; else if (a === "--fps") opt.fps = +argv[++i]; else if (a.startsWith("--")) { console.error(`unknown option ${a}`); process.exit(2); } else files.push(a); }
  if (!files.length) { console.error("usage: node cutout.mjs raw/*.png --out icons/ [--size 1024] [--pad 0.1] [--no-shadow] [--preview]"); process.exit(2); }
  for (const f of files) {
    if (/\.(mp4|mov|webm|m4v)$/i.test(f)) { video(f, opt); continue; }
    const t0 = Date.now(), cut = cutout(decodePNG(readFileSync(f)), { shadow: opt.shadow }), fitted = fit(cut, opt);
    const dir = resolve(opt.out ?? dirname(f)); mkdirSync(dir, { recursive: true });
    const name = basename(f, extname(f)), file = join(dir, `${name}.png`);
    if (resolve(file) === resolve(f)) { console.error(`${f}: would overwrite the input; pass --out`); process.exit(1); }
    writeFileSync(file, encodePNG(fitted));
    if (opt.preview) writeFileSync(join(dir, `${name}.check.png`), encodePNG(preview(fitted)));
    const halo = haloScore(fitted);
    console.log(`${halo > 6 ? "?" : "✓"} ${file}  fill ${(fitted.fill * 100).toFixed(0)}%  halo ${halo.toFixed(1)}${cut.already ? "  (already transparent)" : ""}${fitted.shadowClipped ? "  shading clipped by the padding" : ""}  ${((Date.now() - t0) / 1000).toFixed(1)} s`);
  }
}

/* a clip generated from the icon (image-to-video, on white) → WebM with alpha that lines up with the PNG.
   Frames are blended up to --fps, so a 24 fps clip doesn't step; the crop is locked to the first frame. */
function video(f, opt) {
  const dir = mkdtempSync(join(tmpdir(), "cutout-in-")), od = mkdtempSync(join(tmpdir(), "cutout-out-")), name = basename(f, extname(f)), out = resolve(opt.out ?? dirname(f), `${name}.webm`);
  try {
    execFileSync("ffmpeg", ["-loglevel", "error", ...(opt.trim ? ["-ss", opt.trim[0], "-to", opt.trim[1]] : []), "-i", f, "-vf", `framerate=fps=${opt.fps}`, join(dir, "f%05d.png")]);
  } catch { console.error(`${f}: ffmpeg couldn't read it (is ffmpeg installed?)`); process.exit(1); }
  const frames = readdirSync(dir).filter(x => x.endsWith(".png")).sort(); let lock = null; const t0 = Date.now();
  for (const x of frames) { const fitted = fit(cutout(decodePNG(readFileSync(join(dir, x))), { shadow: opt.shadow, spill: opt.spill }), { size: opt.size, pad: opt.pad, lock }); lock ??= fitted.lock; writeFileSync(join(od, x), encodePNG(fitted)); }
  mkdirSync(dirname(out), { recursive: true });
  execFileSync("ffmpeg", ["-loglevel", "error", "-y", "-framerate", String(opt.fps), "-i", join(od, "f%05d.png"), "-c:v", "libvpx-vp9", "-pix_fmt", "yuva420p", "-b:v", "0", "-crf", "26", "-auto-alt-ref", "0", "-row-mt", "1", out]);
  rmSync(dir, { recursive: true, force: true }); rmSync(od, { recursive: true, force: true });
  console.log(`✓ ${out}  ${frames.length} frames at ${opt.fps} fps, crop locked to the first frame  ${((Date.now() - t0) / 1000).toFixed(0)} s`);
}
