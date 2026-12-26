#!/usr/bin/env node
// storyboard.mjs — make the scrub-preview thumbnails for a video: sprite sheets of small frames taken
// every few seconds, plus the WebVTT file that maps each stretch of time to its tile
// ("sheet-001.jpg#xywh=320,0,160,90"), which media-controls.js (thumbnails: "storyboard.vtt"), Video.js,
// Vidstack, Plyr, JW Player and Mux all read. Also writes chapters.vtt from a plain list.
//
// Zero npm dependencies; needs ffmpeg and ffprobe on the PATH.
//
//   node storyboard.mjs film.mp4 [outdir] [--every 5] [--width 160] [--cols 10] [--rows 10] [--quality 4]
//   node storyboard.mjs --chapters chapters.txt [outdir] [--duration 1120]
//
// --every     seconds between frames (default: 2 under 2 min, 5 under 30 min, 10 above)
// --width     tile width in px; height follows the video's aspect (default 160: crisp at a 2× preview of 176 css px
//             is 352, so pass --width 320 for retina-sharp previews at the cost of 4× the bytes)
// --cols/--rows  tiles per sheet (default 10 × 10: one request covers 100 frames)
// --quality   JPEG quality, 2 (best) to 31 (default 4)
// --chapters  a text file with one "m:ss Title" per line; writes chapters.vtt

import { execFileSync } from "node:child_process";
import fs from "node:fs";
import path from "node:path";

const argv = process.argv.slice(2), opt = { every: null, width: 160, cols: 10, rows: 10, quality: 4, chapters: null, duration: null }, pos = [];
for (let i = 0; i < argv.length; i++) {
  const a = argv[i];
  if (a === "--every") opt.every = +argv[++i]; else if (a === "--width") opt.width = +argv[++i]; else if (a === "--cols") opt.cols = +argv[++i];
  else if (a === "--rows") opt.rows = +argv[++i]; else if (a === "--quality") opt.quality = +argv[++i]; else if (a === "--chapters") opt.chapters = argv[++i];
  else if (a === "--duration") opt.duration = +argv[++i]; else pos.push(a);
}
const stamp = s => { s = Math.max(0, s); const h = Math.floor(s / 3600), m = Math.floor(s / 60) % 60, sec = s % 60; return `${String(h).padStart(2, "0")}:${String(m).padStart(2, "0")}:${sec.toFixed(3).padStart(6, "0")}`; };

if (opt.chapters) {
  const out = pos[0] ?? ".", list = fs.readFileSync(opt.chapters, "utf8").split("\n").map(l => l.trim()).filter(Boolean).map(l => {
    const m = l.match(/^(\d+(?::\d+){0,2})\s+(.+)$/); if (!m) throw new Error(`can't read "${l}": use "m:ss Title"`);
    return { start: m[1].split(":").map(Number).reduce((a, v) => a * 60 + v, 0), title: m[2] };
  }).sort((a, b) => a.start - b.start);
  if (list[0].start !== 0) console.warn("! the first chapter doesn't start at 0:00; players show an untitled stretch before it");
  const end = opt.duration ?? list.at(-1).start + 1;
  const vtt = "WEBVTT\n\n" + list.map((c, i) => `${i + 1}\n${stamp(c.start)} --> ${stamp(list[i + 1]?.start ?? end)}\n${c.title}\n`).join("\n");
  fs.mkdirSync(out, { recursive: true }); fs.writeFileSync(path.join(out, "chapters.vtt"), vtt);
  console.log(`✓ ${path.join(out, "chapters.vtt")}  ${list.length} chapters${opt.duration ? "" : "  (pass --duration so the last one ends with the video)"}`);
  process.exit(0);
}

const src = pos[0]; if (!src) { console.error("usage: node storyboard.mjs film.mp4 [outdir] [--every 5] [--width 160]"); process.exit(2); }
const out = pos[1] ?? path.join(path.dirname(src), "storyboard");
const probe = JSON.parse(execFileSync("ffprobe", ["-v", "error", "-select_streams", "v:0", "-show_entries", "stream=width,height:format=duration", "-of", "json", src], { encoding: "utf8" }));
const duration = +probe.format.duration, vw = probe.streams[0].width, vh = probe.streams[0].height;
const every = opt.every ?? (duration < 120 ? 2 : duration < 1800 ? 5 : 10);
const w = opt.width, h = Math.round(w * vh / vw / 2) * 2, per = opt.cols * opt.rows, count = Math.ceil(duration / every);
fs.mkdirSync(out, { recursive: true });
/* one frame from the middle of each stretch (fps=1/every picks them), scaled with a sharp filter, tiled */
execFileSync("ffmpeg", ["-v", "error", "-y", "-i", src, "-vf", `fps=1/${every},scale=${w}:${h}:flags=lanczos,tile=${opt.cols}x${opt.rows}`, "-q:v", String(opt.quality), path.join(out, "sheet-%03d.jpg")], { stdio: "inherit" });
let vtt = "WEBVTT\n\n";
for (let i = 0; i < count; i++) {
  const sheet = Math.floor(i / per) + 1, k = i % per, x = (k % opt.cols) * w, y = Math.floor(k / opt.cols) * h;
  vtt += `${stamp(i * every)} --> ${stamp(Math.min(duration, (i + 1) * every))}\nsheet-${String(sheet).padStart(3, "0")}.jpg#xywh=${x},${y},${w},${h}\n\n`;
}
fs.writeFileSync(path.join(out, "storyboard.vtt"), vtt);
const bytes = fs.readdirSync(out).filter(f => f.endsWith(".jpg")).reduce((a, f) => a + fs.statSync(path.join(out, f)).size, 0);
console.log(`✓ ${path.join(out, "storyboard.vtt")}\n  ${count} frames every ${every} s, ${w}×${h}, ${Math.ceil(count / per)} sheet${count > per ? "s" : ""}, ${(bytes / 1024).toFixed(0)} KB`);
