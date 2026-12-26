#!/usr/bin/env node
// check-dimensional-icons.mjs — catch what breaks a dimensional icon set before anyone sees it: icon
// lists that ask the model for two objects, text or a logo; missing anchors and references; PNGs
// still on their white background, with a white halo, touching the canvas edge, off-centre or sized
// differently from the rest of the set; and, in a codebase, <dim-icon> tags with no label, unknown
// motions, clips without a still, or more than one idle icon on a screen.
//
// Zero dependencies (PNG decoding comes from cutout.mjs).
//
//   node check-dimensional-icons.mjs icons.json icons/ src/ [--json] [--check]
//
// --json    machine-readable output
// --check   exit 1 when there are ✗ findings (CI / pre-commit)
// Arguments may be icon lists (.json with "icons"), PNGs, folders (every .png, .json and markup file), or all three.
import { readFileSync, readdirSync, statSync, existsSync } from "node:fs";
import { join, extname, dirname, resolve, relative, basename } from "node:path";
import { decodePNG, haloScore } from "./cutout.mjs";

const MOTIONS = ["press", "float", "hop", "rattle", "rock", "sway", "turn", "bob"];
const BANNED = /\b(logo|logos|brand|branded|text|lettering|letters|words?|label(?:led)?|typography|number(?:s|ed)?|emoji of)\b/i;
const TWO = /\b(and|next to|beside|on top of|holding|surrounded by|scene|set of|collection)\b/i;

export function checkList(set, base = ".") {
  const out = [], bad = m => out.push({ level: "✗", message: m }), warn = m => out.push({ level: "?", message: m });
  if (!Array.isArray(set.icons) || !set.icons.length) return [{ level: "✗", message: "icons: a non-empty array of { name, object }" }];
  const anchor = set.anchor ?? "anchor.png";
  if (!existsSync(resolve(base, anchor))) warn(`anchor ${anchor} doesn't exist yet: generate-icons.mjs --anchor-only makes it; approve it before the set`);
  const names = new Set();
  set.icons.forEach((ic, i) => {
    const at = `icons[${i}]${ic.name ? ` "${ic.name}"` : ""}`;
    if (!ic.name || !/^[a-z0-9-]+$/.test(ic.name)) bad(`${at}: name: lowercase letters, digits and hyphens (it is the file name)`);
    if (names.has(ic.name)) bad(`${at}: duplicate name`); names.add(ic.name);
    if (!ic.object || typeof ic.object !== "string") { bad(`${at}: object: the one thing the icon shows, e.g. "small adjustable desk lamp"`); return; }
    if (BANNED.test(ic.object)) bad(`${at}: "${ic.object}" asks for text, numbers or a brand; the style has none. Describe the object only`);
    if (TWO.test(ic.object)) warn(`${at}: "${ic.object}" reads like more than one object or a scene; one object per icon, or the set stops reading at 48 px`);
    if (ic.object.split(/\s+/).length > 10) warn(`${at}: a long object description; say what it is in 2–8 words and let the template do the style`);
    if (/\b(isometric|render|3d|style|lighting|background|shadow)\b/i.test(ic.object)) warn(`${at}: style words in object; the template sets the style, so they fight it`);
    for (const k of ["ref", "photo"]) if (ic[k] && !existsSync(resolve(base, ic[k]))) bad(`${at}: ${k} ${ic[k]} not found`);
  });
  if (set.icons.length > 1 && new Set(set.icons.map(i => i.ref ?? anchor)).size > 2) warn(`more than two style references: every icon should share the anchor (one fallback reference at most), or the set drifts`);
  return out;
}

/* a finished icon: square, transparent, clean edges, padded and centred like its siblings */
export function measurePNG(file) {
  const img = decodePNG(readFileSync(file)), { width: w, height: h, data } = img;
  let x0 = w, y0 = h, x1 = -1, y1 = -1, opaque = 0, borderWhite = 0, touch = false;
  for (let y = 0; y < h; y++) for (let x = 0; x < w; x++) { const o = (y * w + x) * 4, a = data[o + 3];
    if (a > 128) { opaque++; if (x < x0) x0 = x; if (x > x1) x1 = x; if (y < y0) y0 = y; if (y > y1) y1 = y; if (x === 0 || y === 0 || x === w - 1 || y === h - 1) touch = true; }
    if ((x === 0 || y === 0 || x === w - 1 || y === h - 1) && a > 200 && data[o] > 240 && data[o + 1] > 240 && data[o + 2] > 240) borderWhite++; }
  return { w, h, alpha: opaque < w * h * .98, fill: Math.max(x1 - x0 + 1, y1 - y0 + 1) / w, cx: (x0 + x1 + 1) / 2 / w, cy: (y0 + y1 + 1) / 2 / h, touch, borderWhite: borderWhite / (2 * (w + h)), halo: haloScore(img) };
}
export function checkPNGs(files) {
  const out = [], m = files.map(f => [f, measurePNG(f)]);
  for (const [f, s] of m) {
    const at = basename(f), bad = msg => out.push({ file: f, level: "✗", message: `${at}: ${msg}` }), warn = msg => out.push({ file: f, level: "?", message: `${at}: ${msg}` });
    if (s.w !== s.h) bad(`${s.w}×${s.h}: icons are square (cutout.mjs makes them so)`);
    if (s.w < 512) warn(`${s.w} px: keep masters at 1024 and let the browser scale down`);
    if (!s.alpha || s.borderWhite > .5) { bad(`still on its background: run cutout.mjs`); continue; }
    if (s.touch) bad(`the object touches the canvas edge: re-run cutout.mjs (it pads), or regenerate with room around the object`);
    if (s.halo > 6) warn(`halo ${s.halo.toFixed(1)}: the semi-transparent rim is lighter than the object; check it on a dark background`);
    if (Math.abs(s.cx - .5) > .03 || Math.abs(s.cy - .5) > .04) warn(`off centre by ${((s.cx - .5) * 100).toFixed(0)}%, ${((s.cy - .5) * 100).toFixed(0)}%: run cutout.mjs so the set lines up`);
  }
  if (m.length > 2) { const fills = m.filter(([, s]) => s.alpha).map(([, s]) => s.fill).sort((a, b) => a - b), med = fills[fills.length >> 1];
    for (const [f, s] of m) if (s.alpha && Math.abs(s.fill - med) > .08) out.push({ file: f, level: "?", message: `${basename(f)}: fills ${(s.fill * 100).toFixed(0)}% of its canvas, the set's median is ${(med * 100).toFixed(0)}%: run the set through cutout.mjs together` }); }
  return out;
}

/* ---------- CLI ---------- */
const isMain = process.argv[1] && resolve(process.argv[1]) === resolve(new URL(import.meta.url).pathname);
if (isMain) {
  const argv = process.argv.slice(2), opt = { json: argv.includes("--json"), check: argv.includes("--check") }, roots = argv.filter(a => !a.startsWith("--"));
  if (!roots.length) roots.push(".");
  const SKIP = new Set(["node_modules", ".git", "dist", "build", ".next", "out", "coverage", "vendor", ".svelte-kit", ".nuxt", ".turbo", ".cache", "raw"]);
  const files = [], walk = p => { const st = statSync(p); if (st.isDirectory()) { for (const n of readdirSync(p)) if (!SKIP.has(n) && !n.startsWith(".")) walk(join(p, n)); } else files.push(p); };
  for (const r of roots) existsSync(r) ? walk(r) : console.error(`not found: ${r}`);
  const findings = [], pngsByDir = new Map();
  for (const file of files) {
    const ext = extname(file), rel = relative(process.cwd(), file) || file;
    if (ext === ".png" && !/\.(check|sprite)\.png$/.test(file) && !/(^|[\\/])(sheet|compare|cover[-\w]*)\.png$/.test(file)) { const d = dirname(file); pngsByDir.set(d, [...(pngsByDir.get(d) ?? []), file]); }
    else if (ext === ".json") {
      let j; try { j = JSON.parse(readFileSync(file, "utf8")); } catch { continue; }
      if (Array.isArray(j?.icons) && j.icons.some(i => i && "object" in i)) for (const f of checkList(j, dirname(file))) findings.push({ file: rel, ...f });
    } else if ([".html", ".htm", ".jsx", ".tsx", ".vue", ".svelte", ".astro"].includes(ext) || ([".js", ".ts"].includes(ext) && !/dimensional-icons\.js$/.test(file))) {
      const src = readFileSync(file, "utf8"), lines = src.split("\n");
      for (const mt of src.matchAll(/<dim-icon\b([^>]*)>/g)) {
        const a = mt[1], line = src.slice(0, mt.index).split("\n").length, at = { file: `${rel}:${line}` };
        if (/^\s*(\/\/|\*|\/\*)/.test(lines[line - 1])) continue;
        if (!/\b(label|aria-label|aria-hidden)=/.test(a)) findings.push({ ...at, level: "?", message: "<dim-icon> with no label: add label=\"…\" (it becomes role=img + aria-label), or aria-hidden=\"true\" when the text beside it says the same" });
        if (!/\bsrc=/.test(a)) findings.push({ ...at, level: "✗", message: "<dim-icon> with no src: the PNG is the icon (and a clip's first and last frame); without it there is nothing to show" });
        const mo = a.match(/\b(?:motion|select-motion|idle)=["']([^"'{}]*)["']/g) ?? [];
        for (const x of mo) { const v = x.split(/=["']/)[1].replace(/["']$/, ""); if (v && !MOTIONS.includes(v)) findings.push({ ...at, level: "✗", message: `unknown motion "${v}": ${MOTIONS.join(", ")}` }); }
        if (/\bclip=["'][^"']+\.webm["']/.test(a)) findings.push({ ...at, level: "?", message: "a WebM clip: Safari can't play WebM with alpha; it falls back to the PNG motion there. For Safari, ship an MP4 on the page colour or HEVC with alpha" });
        const s = a.match(/\bsrc=["']([^"'{}]+)["']/)?.[1];
        if (s && !/^https?:|^\//.test(s) && !existsSync(join(dirname(file), s))) findings.push({ ...at, level: "?", message: `src "${s}" not found next to this file (fine if it is served from elsewhere)` });
      }
      const idle = (src.match(/<dim-icon\b[^>]*\bidle\b/g) ?? []).length;
      if (idle > 1) findings.push({ file: rel, level: "✗", message: `${idle} idle icons in one file: idle motion is for one icon at a time, or nothing feels still` });
    }
  }
  for (const [, list] of pngsByDir) for (const f of checkPNGs(list)) findings.push({ ...f, file: relative(process.cwd(), f.file) || f.file });
  if (opt.json) console.log(JSON.stringify(findings, null, 1));
  else {
    if (!findings.length) console.log("✓ no findings");
    for (const f of findings) console.log(`${f.level} ${f.file}  ${f.message}`);
    const x = findings.filter(f => f.level === "✗").length; if (findings.length) console.log(`\n${x} ✗  ${findings.length - x} ?`);
  }
  if (opt.check && findings.some(f => f.level === "✗")) process.exit(1);
}
