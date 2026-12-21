// media-controls.js — a controls layer over a native <video> or <audio> that feels like a premium
// player: a timeline split into chapters whose segment grows under the pointer, a frame preview
// that slides with the pointer (WebVTT storyboard sprites or your own function), buffered ranges,
// progress that moves every frame instead of four times a second, seeks that glide instead of
// teleporting, a volume slider on a loudness curve that remembers where it was when you unmute,
// playback speed in a menu and on < >, the YouTube keyboard (Space/K, J/L, arrows, M, C, F, I,
// 0–9, Home/End, , and . to step frames), on-screen feedback for each key, captions you can toggle
// that rise above the controls instead of hiding under them, picture-in-picture, full screen on the
// player (so the controls come too), controls that hide after 2.5 s of stillness and come back on
// the first move, never while the keyboard is inside them, and real accessible names everywhere.
// Pair it with media-controls.css. Zero dependencies.
//
//   import { player } from "./media-controls.js";
//   const p = player(document.querySelector("video"), {
//     chapters: [{ start: 0, title: "Intro" }, { start: 94, title: "Setup" }],   // or <track kind="chapters">
//     thumbnails: "/media/storyboard.vtt",                                     // sprite cues: sprite.jpg#xywh=0,0,160,90
//   });
//   p.seek(120) · p.skip(-10) · p.rate(1.5) · p.volume(.6) · p.mute() · p.captions(true) · p.controls(false)
//
// Without JavaScript the <video controls> keeps the browser's own controls: the runtime removes the
// attribute only once its layer is in place. Every timing lives in T (slow them 1.5× for a cover or
// a TV); every animation is a Web Animation or a CSS transition, so they can be paused and scrubbed.
// Under prefers-reduced-motion nothing slides, grows or glides; every state still changes.

export const EASE = "cubic-bezier(.65,0,.25,1)", OUT = "cubic-bezier(.23,1,.32,1)", IN = "cubic-bezier(.4,0,1,1)";
export const T = { idle: 2500, leave: 800, glide: 160, glideLong: 120, swap: 220, osdIn: 120, osdHold: 650, osdOut: 300, pulse: 560, menu: 180, menuOut: 120, cue: 200, spinner: 500, fresh: 240 };
export const RATES = [0.5, 0.75, 1, 1.25, 1.5, 1.75, 2];
export const STEP = { arrow: 5, jump: 10, volume: 0.05, frame: 1 / 30 };
/* slider position → gain. Loudness follows the log of the gain, so a linear slider does everything in its
   bottom fifth and nothing above half; p² is close to how a volume knob feels */
export const CURVE = 2;

/* a cubic-bezier as a function, for motion sampled into keyframes */
const bezier = (x1, y1, x2, y2) => t => {
  const B = (a, b, s) => 3 * a * s * (1 - s) ** 2 + 3 * b * s * s * (1 - s) + s ** 3;
  let lo = 0, hi = 1; for (let i = 0; i < 24; i++) { const m = (lo + hi) / 2; B(x1, x2, m) < t ? lo = m : hi = m; }
  return B(y1, y2, (lo + hi) / 2);
};
const outEase = bezier(.23, 1, .32, 1);
const reduced = () => typeof matchMedia === "function" && matchMedia("(prefers-reduced-motion: reduce)").matches;
const clamp = (v, a, b) => Math.min(b, Math.max(a, v));
const esc = s => String(s).replace(/[&<>"]/g, c => ({ "&": "&amp;", "<": "&lt;", ">": "&gt;", '"': "&quot;" })[c]);
/* the page may be zoomed or scaled around the player (a preview, a slide): rects are visual px, styles are
   layout px; k converts one into the other */
const scaleOf = el => { const w = el.offsetWidth; return w ? el.getBoundingClientRect().width / w : 1; };
const finite = v => Number.isFinite(v) && v > 0;

/* ---------- time ---------- */
/* 4:05, 18:40, 1:02:09. Pass the duration so every time in one player has the same shape */
export function formatTime(t, d = t) {
  t = Math.max(0, Math.floor(t || 0));
  const h = Math.floor(t / 3600), m = Math.floor(t / 60) % 60, s = String(t % 60).padStart(2, "0");
  return (d >= 3600 ? `${h}:${String(m).padStart(2, "0")}` : String(Math.floor(t / 60))) + ":" + s;
}
/* "4 minutes 5 seconds" for aria-valuetext: screen readers read "4:05" as a ratio or a clock */
export function spokenTime(t) {
  t = Math.max(0, Math.floor(t || 0));
  const h = Math.floor(t / 3600), m = Math.floor(t / 60) % 60, s = t % 60, part = (n, w) => n ? `${n} ${w}${n === 1 ? "" : "s"}` : "";
  return [part(h, "hour"), part(m, "minute"), part(s, "second")].filter(Boolean).join(" ") || "0 seconds";
}

/* ---------- WebVTT (chapters, storyboard thumbnails) ---------- */
const stamp = s => { const p = s.trim().split(":").map(Number); return p.reduce((a, v) => a * 60 + v, 0); };
export function parseVTT(text) {
  const cues = [];
  for (const block of text.replace(/\r/g, "").split(/\n{2,}/)) {
    const lines = block.split("\n"), i = lines.findIndex(l => l.includes("-->"));
    if (i < 0) continue;
    const [a, b] = lines[i].split("-->");
    cues.push({ start: stamp(a), end: stamp(b.trim().split(/\s+/)[0]), text: lines.slice(i + 1).join("\n").trim() });
  }
  return cues;
}
/* storyboard cues: "sprite.jpg#xywh=0,0,160,90", resolved against the VTT's own URL */
export async function storyboard(url) {
  const res = await fetch(url), base = new URL(url, location.href);
  return parseVTT(await res.text()).map(c => {
    const [src, frag = ""] = c.text.split("#"), m = frag.match(/xywh=(\d+),(\d+),(\d+),(\d+)/);
    return { start: c.start, end: c.end, src: new URL(src, base).href, ...(m ? { x: +m[1], y: +m[2], w: +m[3], h: +m[4] } : {}) };
  });
}
const cueAt = (cues, t) => {                                             // cues sorted by start: binary search
  let lo = 0, hi = cues.length - 1, hit = null;
  while (lo <= hi) { const m = (lo + hi) >> 1; if (cues[m].start <= t) { hit = cues[m]; lo = m + 1; } else hi = m - 1; }
  return hit && t < hit.end ? hit : null;
};

/* one polite live region for the whole page */
let live;
export function announce(text) {
  if (typeof document === "undefined") return;
  if (!live) { live = document.createElement("div"); live.className = "mc-sr"; live.setAttribute("role", "status"); live.setAttribute("aria-live", "polite"); document.body.append(live); }
  live.textContent = ""; setTimeout(() => live.textContent = text, 60);
}

/* text that changes in place (the chapter name, the speed label): the old words leave upward, the new
   ones arrive from below in the same grid cell, so nothing beside them jumps and nothing blinks */
export function swap(el, text, { duration = T.swap, dir = 1 } = {}) {
  if (el._mcText === text) return [];
  const first = el._mcText === undefined; el._mcText = text;
  el.querySelectorAll(".mc-out").forEach(n => n.remove());
  const old = el.querySelector(".mc-in"), n = document.createElement("span");
  n.className = "mc-in"; n.textContent = text;
  if (first || reduced() || !duration) { el.replaceChildren(n); return []; }
  const anims = [];
  if (old) {
    old.className = "mc-out"; old.setAttribute("aria-hidden", "true");
    const a = old.animate([{ opacity: 1, transform: "none" }, { opacity: 0, transform: `translateY(${-dir * .4}em)` }], { duration: duration * .6, easing: IN, fill: "forwards" });
    a.onfinish = () => old.remove(); anims.push(a);
  }
  el.append(n);
  anims.push(n.animate([{ opacity: 0, transform: `translateY(${dir * .4}em)` }, { opacity: 1, transform: "none" }], { duration, delay: duration * .3, easing: OUT, fill: "backwards" }));
  return anims;
}

/* ---------- icons (24 px grid, drawn for 20 px) ---------- */
const svg = (body, cls = "") => `<svg class="mc-i ${cls}" viewBox="0 0 24 24" aria-hidden="true" focusable="false">${body}</svg>`;
export const ICONS = {
  play: '<path class="mc-fillpath" d="M8 5.8v12.4a1.1 1.1 0 0 0 1.68.94l9.9-6.2a1.1 1.1 0 0 0 0-1.88l-9.9-6.2A1.1 1.1 0 0 0 8 5.8z"/>',
  pause: '<rect class="mc-fillpath" x="6.3" y="5" width="4.1" height="14" rx="1.3"/><rect class="mc-fillpath" x="13.6" y="5" width="4.1" height="14" rx="1.3"/>',
  replay: '<path d="M4.8 12a7.2 7.2 0 1 0 2.1-5.1"/><path d="M5 3.8v3.6h3.6"/>',
  volume: '<path class="mc-fillpath" d="M3.8 9.6v4.8c0 .6.5 1.1 1.1 1.1h2.5l4 3.3c.6.5 1.6.1 1.6-.7V5.9c0-.8-1-1.2-1.6-.7l-4 3.3H4.9c-.6 0-1.1.5-1.1 1.1z"/><path class="mc-w1" d="M15.8 9.3a3.9 3.9 0 0 1 0 5.4"/><path class="mc-w2" d="M18.4 6.8a7.5 7.5 0 0 1 0 10.4"/><path class="mc-x" d="M16.3 9.6l4.8 4.8m0-4.8-4.8 4.8"/>',
  cc: '<rect x="3" y="5.5" width="18" height="13" rx="3.2"/><path d="M10.4 10.3a2.1 2.1 0 1 0 0 3.4M16.4 10.3a2.1 2.1 0 1 0 0 3.4"/>',
  pip: '<path d="M20.5 11V7.5a2.5 2.5 0 0 0-2.5-2.5H6a2.5 2.5 0 0 0-2.5 2.5v9A2.5 2.5 0 0 0 6 19h4"/><rect class="mc-fillpath" x="13" y="13" width="8.5" height="6.5" rx="1.6"/>',
  full: '<path d="M4 9V6.6A2.6 2.6 0 0 1 6.6 4H9M15 4h2.4A2.6 2.6 0 0 1 20 6.6V9M20 15v2.4a2.6 2.6 0 0 1-2.6 2.6H15M9 20H6.6A2.6 2.6 0 0 1 4 17.4V15"/>',
  exit: '<path d="M9 4v2.4A2.6 2.6 0 0 1 6.4 9H4M20 9h-2.4A2.6 2.6 0 0 1 15 6.4V4M15 20v-2.4a2.6 2.6 0 0 1 2.6-2.6H20M4 15h2.4A2.6 2.6 0 0 1 9 17.6V20"/>',
  check: '<path d="M5.5 12.5l4.2 4.2L18.5 8"/>',
  ahead: '<path d="M6 7l5 5-5 5M12.5 7l5 5-5 5"/>',
  back: '<path d="M18 7l-5 5 5 5M11.5 7l-5 5 5 5"/>',
};
const ic = (name, cls) => svg(ICONS[name], cls);

/* ---------- the player ---------- */
export function player(media, o = {}) {
  const isVideo = media instanceof HTMLVideoElement || media.localName === "video";
  const opt = { idle: T.idle, keys: "focus", remember: "media-controls", rememberRate: false, rates: RATES, curve: CURVE, label: isVideo ? "Video player" : "Audio player", ...o };
  let root = media.closest(".mc");
  if (!root) { root = document.createElement("div"); root.className = "mc"; media.before(root); root.append(media); }   // one task: the media doesn't pause
  root.classList.toggle("mc-audio", !isVideo);
  if (!root.hasAttribute("role")) { root.setAttribute("role", "region"); root.setAttribute("aria-label", opt.label); }
  if (!root.hasAttribute("tabindex")) root.tabIndex = -1;
  media.setAttribute("playsinline", ""); media.classList.add("mc-media");

  const has = { pip: isVideo && typeof document !== "undefined" && document.pictureInPictureEnabled && !media.disablePictureInPicture,
    full: isVideo && !!(root.requestFullscreen || root.webkitRequestFullscreen || media.webkitEnterFullscreen) };
  const layer = document.createElement("div");
  layer.className = "mc-layer";
  layer.innerHTML = `${isVideo ? `<div class="mc-captions" aria-hidden="true"><span class="mc-cue" hidden></span></div>
    <div class="mc-osd" aria-hidden="true"><div class="mc-osd-pulse"></div><div class="mc-osd-seek" data-side="back">${ic("back")}<span></span></div><div class="mc-osd-seek" data-side="ahead">${ic("ahead")}<span></span></div><div class="mc-osd-pill"></div></div>
    <div class="mc-spinner" aria-hidden="true"></div><div class="mc-pip-note" aria-hidden="true">${ic("pip")}<span>Playing in picture in picture</span></div>
    <button class="mc-big" type="button" aria-label="Play" tabindex="-1">${ic("play")}</button>` : ""}
    <div class="mc-chrome"><div class="mc-scrim" aria-hidden="true"></div><div class="mc-bar">
      <div class="mc-timeline" role="slider" tabindex="0" aria-label="Seek" aria-valuemin="0" aria-valuemax="0" aria-valuenow="0" aria-valuetext="0 seconds">
        <div class="mc-track"></div><div class="mc-knob" aria-hidden="true"><i></i></div>
        <div class="mc-preview" aria-hidden="true"><div class="mc-frame"></div><div class="mc-pv-text"><span class="mc-pv-title mc-swap"></span><span class="mc-pv-time"></span></div></div>
      </div>
      <div class="mc-row">
        <button class="mc-btn mc-play" type="button" aria-label="Play" aria-keyshortcuts="k">${ic("play", "mc-i-play")}${ic("pause", "mc-i-pause")}${ic("replay", "mc-i-replay")}</button>
        <div class="mc-vol"><button class="mc-btn mc-mute" type="button" aria-label="Mute" aria-keyshortcuts="m">${ic("volume")}</button>
          <div class="mc-vslider" role="slider" tabindex="0" aria-label="Volume" aria-valuemin="0" aria-valuemax="100" aria-valuenow="100" aria-valuetext="100%"><i class="mc-vtrack"><i class="mc-vfill"></i></i><i class="mc-vknob"></i></div></div>
        <button class="mc-time" type="button" aria-label="Show time remaining"><span class="mc-now">0:00</span><span class="mc-of"> / </span><span class="mc-dur">0:00</span></button>
        <span class="mc-chapter" aria-hidden="true"><span class="mc-dot">·</span><span class="mc-ch mc-swap"></span></span>
        <span class="mc-spacer"></span>
        ${isVideo ? `<button class="mc-btn mc-cc" type="button" aria-label="Captions" aria-pressed="false" aria-keyshortcuts="c" hidden>${ic("cc")}<i class="mc-under"></i></button>` : ""}
        <button class="mc-btn mc-rate" type="button" aria-label="Playback speed, normal" aria-haspopup="menu" aria-expanded="false"><span class="mc-rate-label mc-swap"></span></button>
        ${has.pip ? `<button class="mc-btn mc-pip" type="button" aria-label="Picture in picture" aria-keyshortcuts="i">${ic("pip")}</button>` : ""}
        ${has.full ? `<button class="mc-btn mc-fs" type="button" aria-label="Full screen" aria-keyshortcuts="f">${ic("full", "mc-i-full")}${ic("exit", "mc-i-exit")}</button>` : ""}
      </div></div>
      <div class="mc-menu" role="menu" aria-label="Playback speed" hidden>${opt.rates.map(r => `<button class="mc-item" type="button" role="menuitemradio" aria-checked="false" tabindex="-1" data-rate="${r}">${ic("check")}<span>${r === 1 ? "Normal" : r + "×"}</span></button>`).join("")}</div>
    </div>`;
  root.append(layer);
  media.removeAttribute("controls");
  const $ = s => layer.querySelector(s);
  const el = { timeline: $(".mc-timeline"), track: $(".mc-track"), knob: $(".mc-knob"), preview: $(".mc-preview"), frame: $(".mc-frame"), pvTitle: $(".mc-pv-title"), pvTime: $(".mc-pv-time"),
    play: $(".mc-play"), mute: $(".mc-mute"), vslider: $(".mc-vslider"), vfill: $(".mc-vfill"), vknob: $(".mc-vknob"), now: $(".mc-now"), dur: $(".mc-dur"), time: $(".mc-time"),
    chapter: $(".mc-ch"), cc: $(".mc-cc"), rate: $(".mc-rate"), rateLabel: $(".mc-rate-label"), pip: $(".mc-pip"), fs: $(".mc-fs"), menu: $(".mc-menu"), bar: $(".mc-bar"),
    cue: $(".mc-cue"), big: $(".mc-big"), pulse: $(".mc-osd-pulse"), seekBack: $('.mc-osd-seek[data-side="back"]'), seekAhead: $('.mc-osd-seek[data-side="ahead"]'), pill: $(".mc-osd-pill") };
  const flag = (name, on) => on ? root.setAttribute("data-" + name, "") : root.removeAttribute("data-" + name);

  /* ---------- remembered settings ---------- */
  const key = opt.remember === true ? "media-controls" : opt.remember;
  const saved = (() => { if (!key) return {}; try { return JSON.parse(localStorage.getItem(key)) || {}; } catch { return {}; } })();
  const save = patch => { if (!key) return; try { localStorage.setItem(key, JSON.stringify(Object.assign(saved, patch))); } catch {} };
  let lastLevel = clamp(saved.level ?? Math.pow(media.volume || 1, 1 / opt.curve), .05, 1);   // the slider's position before a mute
  if (saved.level != null) media.volume = Math.pow(saved.level, opt.curve);
  if (saved.muted && !media.autoplay) media.muted = true;
  if (opt.rememberRate && saved.rate) media.playbackRate = media.defaultPlaybackRate = saved.rate;
  if (media.autoplay) media.muted = true;                                // unmuted autoplay is blocked; muted autoplay isn't

  /* ---------- chapters and the timeline's segments ---------- */
  let chapters = [], segs = [], thumbs = typeof opt.thumbnails === "function" ? opt.thumbnails : null, thumbCues = Array.isArray(opt.thumbnails) ? opt.thumbnails : null;
  const dur = () => finite(media.duration) ? media.duration : 0;
  const chapterAt = t => { let c = chapters[0]; for (const x of chapters) if (x.start <= t) c = x; return c; };
  const build = () => {
    const d = dur(), list = (opt.chapters ?? chapterTrack() ?? []).map(c => ({ start: +(c.start ?? c.time ?? 0), title: c.title ?? c.text ?? "" })).filter(c => c.start < (d || Infinity)).sort((a, b) => a.start - b.start);
    if (!list.length || list[0].start > 0) list.unshift({ start: 0, title: "" });           // the stretch before the first chapter
    chapters = list.map((c, i) => ({ ...c, end: list[i + 1]?.start ?? d }));
    el.track.innerHTML = chapters.map((c, i) => `<div class="mc-seg" data-i="${i}" style="flex:${Math.max(.0001, (c.end - c.start) || 1)} 1 0"><i class="mc-buf"></i><i class="mc-hov"></i><i class="mc-fill"></i></div>`).join("");
    segs = [...el.track.children].map((n, i) => ({ n, fill: n.querySelector(".mc-fill"), hov: n.querySelector(".mc-hov"), buf: n.querySelector(".mc-buf"), c: chapters[i] }));
    root.toggleAttribute("data-chapters", chapters.length > 1);
    el.timeline.setAttribute("aria-valuemax", String(Math.floor(d)));
    el.dur.textContent = formatTime(d, d);
    el.now.style.minWidth = el.dur.style.minWidth = (formatTime(d, d).length - .5) + "ch";   // tabular figures in a reserved width: nothing shifts as digits change
    measure(); render(true);
  };
  function chapterTrack() {
    const tr = [...(media.textTracks ?? [])].find(t => t.kind === "chapters");
    if (!tr) return null;
    if (tr.mode === "disabled") tr.mode = "hidden";
    return tr.cues?.length ? [...tr.cues].map(c => ({ start: c.startTime, title: c.text })) : null;
  }
  media.querySelectorAll?.("track[kind=chapters]").forEach(t => t.addEventListener("load", () => build()));

  /* geometry: the segments' layout boxes, so time ↔ x skips the gaps between chapters */
  let geo = { W: 0, segs: [] };
  function measure() {
    geo = { W: el.timeline.offsetWidth, segs: segs.map(s => ({ left: s.n.offsetLeft, width: s.n.offsetWidth })) };
    root.style.setProperty("--mc-bar-h", el.bar.offsetHeight + "px");
  }
  const xOf = t => {
    const d = dur(); if (!d || !segs.length) return 0;
    const i = Math.max(0, chapters.findLastIndex(c => c.start <= t)), c = chapters[i], g = geo.segs[i];
    return g.left + clamp((t - c.start) / ((c.end - c.start) || 1), 0, 1) * g.width;
  };
  const timeOf = x => {
    const d = dur(); if (!d || !segs.length) return 0;
    for (let i = 0; i < segs.length; i++) {
      const g = geo.segs[i], c = chapters[i], next = geo.segs[i + 1];
      if (x < g.left + g.width || !next) return clamp(c.start + clamp((x - g.left) / g.width, 0, 1) * (c.end - c.start), 0, d);
      if (x < next.left) return x - (g.left + g.width) < next.left - x ? c.end : chapters[i + 1].start;   // in a gap: the nearer edge
    }
    return d;
  };
  const ro = typeof ResizeObserver === "function" ? new ResizeObserver(() => { measure(); render(true); }) : null;
  ro?.observe(el.timeline); ro?.observe(el.bar);

  /* ---------- painting: one function, called every frame while playing ---------- */
  let shown = { sec: -1, ch: null, cue: null, buf: "", aria: -1 }, gliding = 0;
  function render(force) {
    const d = dur(), t = media.currentTime || 0;
    for (const s of segs) {                                               // transform only: the compositor moves it
      const f = clamp((t - s.c.start) / ((s.c.end - s.c.start) || 1), 0, 1);
      s.fill.style.transform = `scaleX(${f})`;
    }
    el.knob.style.transform = `translateX(${xOf(t).toFixed(2)}px)`;
    const sec = Math.floor(t);
    if (sec !== shown.sec || force) { shown.sec = sec; el.now.textContent = root.hasAttribute("data-remaining") ? "−" + formatTime(d - t, d) : formatTime(t, d); }
    if (Math.abs(sec - shown.aria) >= 1 || force) {
      shown.aria = sec; const c = chapterAt(t);
      el.timeline.setAttribute("aria-valuenow", String(sec));
      el.timeline.setAttribute("aria-valuetext", `${spokenTime(t)} of ${spokenTime(d)}${c?.title ? `, ${c.title}` : ""}`);
    }
    const c = chapterAt(t);
    if (c && c !== shown.ch) { const dir = shown.ch && c.start < shown.ch.start ? -1 : 1; shown.ch = c; swap(el.chapter, c.title || "", { duration: force ? 0 : T.swap, dir }); root.toggleAttribute("data-has-chapter", !!c.title); }
    paintBuffered(d);
    paintCue(t);
  }
  function paintBuffered(d) {
    const b = media.buffered; if (!d || !b) return;
    let sig = ""; for (let i = 0; i < b.length; i++) sig += b.start(i).toFixed(1) + "-" + b.end(i).toFixed(1) + ",";
    if (sig === shown.buf) return; shown.buf = sig;
    for (const s of segs) {                                               // the range under the playhead, else the first that reaches this chapter
      let a = 0, z = 0; const t = media.currentTime || 0;
      for (let i = 0; i < b.length; i++) { const lo = Math.max(b.start(i), s.c.start), hi = Math.min(b.end(i), s.c.end); if (hi > lo && (!z || (b.start(i) <= t && t <= b.end(i)))) { a = lo; z = hi; } }
      const len = (s.c.end - s.c.start) || 1;
      s.buf.style.transform = z > a ? `translateX(${((a - s.c.start) / len * 100).toFixed(3)}%) scaleX(${((z - a) / len).toFixed(4)})` : "scaleX(0)";
    }
  }
  /* captions: the runtime draws the cue itself (the track is "hidden"), so it can rise above the controls */
  let ccTrack = null;
  function paintCue(t) {
    if (!el.cue) return;
    const cues = ccTrack && ccTrack.mode !== "disabled" ? ccTrack.cues : null;
    let cue = null; if (cues) for (let i = 0; i < cues.length; i++) { const c = cues[i]; if (c.startTime <= t && t < c.endTime) { cue = c; break; } }
    if (cue === shown.cue) return; shown.cue = cue;
    if (!cue) { el.cue.replaceChildren(); el.cue.hidden = true; return; }
    el.cue.hidden = false;
    if (cue.getCueAsHTML) el.cue.replaceChildren(cue.getCueAsHTML()); else el.cue.textContent = cue.text;
    if (!reduced()) el.cue.animate([{ opacity: 0 }, { opacity: 1 }], { duration: T.cue, easing: "cubic-bezier(.4,0,.2,1)" });   // an even fade: an ease-out would land in three frames
  }
  let raf = 0;
  const loop = () => { render(); raf = !media.paused && !media.ended ? requestAnimationFrame(loop) : 0; };
  const kick = () => { if (!raf) raf = requestAnimationFrame(loop); };

  /* a seek you asked for glides there instead of teleporting (160 ms, up to 280 ms across the whole bar); the
     media is already there. The drawn time runs from old to new on the ease-out, so the fill sweeps through the
     chapters in order instead of every segment filling at once */
  function glideFrom(t0) {
    if (reduced() || !segs.length) return [];
    const t1 = media.currentTime || 0; if (Math.abs(t1 - t0) < .05) return [];
    const dx = Math.abs(xOf(t1) - xOf(t0)), duration = T.glide + T.glideLong * Math.min(1, dx / (geo.W || 1)), N = 16, anims = [];
    const at = k => t0 + (t1 - t0) * outEase(k / N), opts = { duration, easing: "linear" };
    segs.forEach(s => {
      const f = t => clamp((t - s.c.start) / ((s.c.end - s.c.start) || 1), 0, 1);
      if (f(t0) !== f(t1)) anims.push(s.fill.animate(Array.from({ length: N + 1 }, (_, k) => ({ transform: `scaleX(${f(at(k)).toFixed(4)})` })), opts));
    });
    anims.push(el.knob.animate(Array.from({ length: N + 1 }, (_, k) => ({ transform: `translateX(${xOf(at(k)).toFixed(2)}px)` })), opts));
    return anims;
  }

  /* ---------- state ---------- */
  const syncPlay = () => {
    const paused = media.paused, ended = media.ended;
    flag("paused", paused); flag("ended", ended);
    el.play.setAttribute("aria-label", ended ? "Replay" : paused ? "Play" : "Pause");
    if (!paused) { flag("fresh", false); kick(); }
    wake();
  };
  const syncVolume = () => {
    const level = media.muted ? 0 : Math.pow(media.volume, 1 / opt.curve);
    root.style.setProperty("--mc-level", level.toFixed(4));
    flag("muted", media.muted || media.volume === 0);
    root.setAttribute("data-level", level === 0 ? "0" : level < .5 ? "1" : "2");
    el.mute.setAttribute("aria-label", media.muted || media.volume === 0 ? "Unmute" : "Mute");
    const pct = Math.round(level * 100);
    el.vslider.setAttribute("aria-valuenow", String(pct)); el.vslider.setAttribute("aria-valuetext", media.muted ? "Muted" : pct + "%");
  };
  const rateText = r => r === 1 ? "1×" : `${r}×`;
  const syncRate = () => {
    const r = media.playbackRate;
    swap(el.rateLabel, rateText(r), { dir: r > (el._lastRate ?? r) ? 1 : -1, duration: el._lastRate === undefined ? 0 : T.swap }); el._lastRate = r;
    el.rate.setAttribute("aria-label", `Playback speed, ${r === 1 ? "normal" : r + " times"}`);
    el.menu.querySelectorAll(".mc-item").forEach(b => b.setAttribute("aria-checked", String(+b.dataset.rate === r)));
  };
  const on = (t, ev, fn, o) => { t.addEventListener(ev, fn, o); offs.push(() => t.removeEventListener(ev, fn, o)); };
  const offs = [];
  on(media, "play", syncPlay); on(media, "pause", syncPlay); on(media, "ended", syncPlay); on(media, "playing", () => { waiting(false); syncPlay(); });
  on(media, "volumechange", syncVolume); on(media, "ratechange", syncRate);
  on(media, "loadedmetadata", build); on(media, "durationchange", build);
  on(media, "progress", () => paintBuffered(dur())); on(media, "timeupdate", () => media.paused && render());
  on(media, "seeked", () => { waiting(false); render(); });
  /* a spinner only for a real stall: not for the 80 ms a seek takes */
  let waitTimer = 0;
  const waiting = w => { clearTimeout(waitTimer); if (w) waitTimer = setTimeout(() => flag("waiting", true), T.spinner); else flag("waiting", false); };
  on(media, "waiting", () => waiting(true));

  /* ---------- controls: show on any move, hide after stillness, never under the keyboard ---------- */
  let idleTimer = 0, scrubbing = false, overBar = false, menuOpen = false, keyboard = false, manual = null;
  const canHide = () => isVideo && !media.paused && !scrubbing && !overBar && !menuOpen && !(keyboard && layer.contains(document.activeElement));
  function setControls(v) {
    const was = root.hasAttribute("data-controls");
    flag("controls", v); flag("idle", !v && !media.paused);
    if (v && !was) measure();
  }
  function wake(ms = opt.idle) {
    if (manual !== null) return;
    setControls(true); clearTimeout(idleTimer);
    if (ms && finite(ms) && canHide()) idleTimer = setTimeout(() => canHide() && setControls(false), ms);
  }
  let lx = -1, ly = -1, lastType = "mouse";
  on(root, "pointermove", e => {
    lastType = e.pointerType || "mouse";
    if (Math.abs(e.clientX - lx) + Math.abs(e.clientY - ly) < 3) return;   // a resting hand's jitter doesn't count
    lx = e.clientX; ly = e.clientY; keyboard = false; if (lastType !== "touch") wake();
  });
  on(root, "pointerdown", e => { lastType = e.pointerType || "mouse"; }, true);   // a tap without a move still counts as touch
  on(root, "pointerleave", e => { if (e.pointerType !== "touch") { overBar = false; wake(T.leave); } });
  on(el.bar, "pointerenter", () => { overBar = true; wake(); });
  on(el.bar, "pointerleave", () => { overBar = false; wake(); });
  on(root, "focusin", e => { if (keyboard || e.target.matches?.(":focus-visible")) { keyboard = true; wake(); } });   // tabbing in brings them back
  on(root, "focusout", () => setTimeout(() => wake(), 0));

  /* ---------- the timeline: hover preview, click, drag ---------- */
  let hoverT = null;
  const localX = e => (e.clientX - el.timeline.getBoundingClientRect().left) / scaleOf(el.timeline);
  function hover(x) {
    if (x === null) { hoverT = null; root.removeAttribute("data-preview"); segs.forEach(s => { s.n.removeAttribute("data-hover"); s.hov.style.transform = "scaleX(0)"; }); return; }
    const t = timeOf(x); hoverT = t;
    root.setAttribute("data-preview", "");
    const i = Math.max(0, chapters.findLastIndex(c => c.start <= t));
    segs.forEach((s, j) => {
      s.n.toggleAttribute("data-hover", j === i);
      s.hov.style.transform = `scaleX(${clamp((t - s.c.start) / ((s.c.end - s.c.start) || 1), 0, 1)})`;
    });
    preview(t, x);
  }
  let sbLoading = null;                                                   // a storyboard URL loads on the first hover, not with the page
  function preview(t, x) {
    if (typeof opt.thumbnails === "string" && !thumbCues && !sbLoading) sbLoading = storyboard(opt.thumbnails).then(c => { thumbCues = c; if (hoverT !== null) preview(hoverT, xOf(hoverT)); }).catch(() => {});
    const pw = el.preview.offsetWidth, pad = 8, d = dur();
    el.preview.style.transform = `translateX(${clamp(x - pw / 2, pad - el.timeline.offsetLeft, geo.W - pw - pad + (root.clientWidth - el.timeline.offsetLeft - geo.W)).toFixed(2)}px)`;
    el.pvTime.textContent = formatTime(t, d);
    const c = chapterAt(t); swap(el.pvTitle, c?.title || "", { duration: T.swap * .6, dir: el._pvLast !== undefined && t < el._pvLast ? -1 : 1 }); el._pvLast = t;
    root.toggleAttribute("data-pv-title", !!c?.title);
    const cue = thumbs ? thumbs(t) : thumbCues ? cueAt(thumbCues, t) : null;
    root.toggleAttribute("data-thumbs", !!cue);
    if (cue) paintThumb(cue);
  }
  const sizes = new Map();
  function paintThumb(cue) {
    const f = el.frame, bw = f.offsetWidth, bh = f.offsetHeight;
    if (!cue.w) { f.style.backgroundImage = `url("${cue.src}")`; f.style.backgroundSize = "cover"; f.style.backgroundPosition = "center"; return; }
    let nat = sizes.get(cue.src);
    if (!nat) { const im = new Image(); im.src = cue.src; nat = { w: im.naturalWidth, h: im.naturalHeight, im }; sizes.set(cue.src, nat); im.onload = () => { nat.w = im.naturalWidth; nat.h = im.naturalHeight; if (hoverT !== null) preview(hoverT, xOf(hoverT)); }; }
    if (!nat.w) return;
    const k = Math.max(bw / cue.w, bh / cue.h);                          // the tile covers the box, centered
    f.style.backgroundImage = `url("${cue.src}")`;
    f.style.backgroundSize = `${(nat.w * k).toFixed(2)}px ${(nat.h * k).toFixed(2)}px`;
    f.style.backgroundPosition = `${(-cue.x * k - (cue.w * k - bw) / 2).toFixed(2)}px ${(-cue.y * k - (cue.h * k - bh) / 2).toFixed(2)}px`;
  }
  let wasPlaying = false;
  on(el.timeline, "pointermove", e => { if (e.pointerType === "touch" && !scrubbing) return; hover(localX(e)); if (scrubbing) { startDrag(localX(e)); if (dragged) scrubTo(localX(e)); } });
  on(el.timeline, "pointerleave", () => { if (!scrubbing) hover(null); });
  on(el.timeline, "pointerdown", e => {
    if (e.button !== 0) return;
    e.preventDefault(); el.timeline.focus({ preventScroll: true });
    try { el.timeline.setPointerCapture(e.pointerId); } catch {}
    scrubbing = true; dragged = false; downX = localX(e); wasPlaying = !media.paused;
    const t0 = media.currentTime; hover(downX); seekRaw(timeOf(downX)); glideFrom(t0);
  });
  /* a click seeks and keeps playing; only a real drag (over 3 px) pauses, grows the knob and follows the pointer */
  let dragged = false, downX = 0;
  const startDrag = x => { if (dragged || Math.abs(x - downX) < 3) return; dragged = true; flag("scrubbing", true); if (wasPlaying) media.pause(); };
  const endScrub = e => {
    if (!scrubbing) return; scrubbing = false; flag("scrubbing", false);
    if (e?.type === "pointerup") media.currentTime = timeOf(localX(e));   // the exact frame on release
    if (e?.pointerType === "touch") hover(null);
    if (wasPlaying && dragged) play(); dragged = false; render(); wake();
  };
  on(el.timeline, "pointerup", endScrub); on(el.timeline, "pointercancel", endScrub); on(el.timeline, "lostpointercapture", () => endScrub());
  function scrubTo(x) { seekRaw(timeOf(x)); render(); }
  /* while dragging, fastSeek lands on the nearest keyframe (cheap); the release seeks exactly */
  const seekRaw = t => { if (scrubbing && media.fastSeek) media.fastSeek(t); else media.currentTime = t; render(); };

  /* ---------- volume ---------- */
  function setLevel(p, { quiet } = {}) {
    p = clamp(p, 0, 1);
    if (p === 0) media.muted = true;
    else { media.muted = false; media.volume = Math.pow(p, opt.curve); lastLevel = p; }
    save({ level: lastLevel, muted: media.muted });
    if (!quiet) osdVolume();
  }
  function toggleMute(force) {
    const mute = force ?? !(media.muted || media.volume === 0);
    if (mute) media.muted = true;
    else { media.muted = false; if (media.volume === 0) media.volume = Math.pow(Math.max(lastLevel, .1), opt.curve); }   // unmute returns to where it was
    save({ muted: media.muted, level: lastLevel });
  }
  let vdrag = false;
  const vlocal = e => { const r = el.vslider.getBoundingClientRect(); return clamp((e.clientX - r.left) / r.width, 0, 1); };
  on(el.vslider, "pointerdown", e => { if (e.button !== 0) return; e.preventDefault(); vdrag = true; flag("vdrag", true); try { el.vslider.setPointerCapture(e.pointerId); } catch {} setLevel(vlocal(e), { quiet: true }); });
  on(el.vslider, "pointermove", e => { if (vdrag) setLevel(vlocal(e), { quiet: true }); });
  const vend = () => { vdrag = false; flag("vdrag", false); };
  on(el.vslider, "pointerup", vend); on(el.vslider, "pointercancel", vend);
  on(el.vslider, "wheel", e => { e.preventDefault(); setLevel(Math.pow(media.muted ? 0 : media.volume, 1 / opt.curve) - Math.sign(e.deltaY) * STEP.volume, { quiet: true }); }, { passive: false });
  on(el.mute, "click", () => toggleMute());

  /* ---------- buttons ---------- */
  function play() { const p = media.play(); p?.catch?.(err => { if (err.name === "NotAllowedError" && !media.muted) { media.muted = true; media.play().catch(() => {}); pill(`${ic("volume")}<span>Tap to unmute</span>`); } }); return p; }
  const toggle = () => media.ended ? (media.currentTime = 0, play()) : media.paused ? play() : media.pause();
  on(el.play, "click", () => toggle());
  el.big && on(el.big, "click", () => play());
  on(el.time, "click", () => { root.toggleAttribute("data-remaining"); el.time.setAttribute("aria-label", root.hasAttribute("data-remaining") ? "Show elapsed time" : "Show time remaining"); render(true); });
  /* clicking the picture plays and pauses (mouse); a tap shows or hides the controls; double-click is full screen */
  on(media, "click", () => { if (lastType === "touch") { root.hasAttribute("data-controls") && !media.paused ? (manual = null, clearTimeout(idleTimer), setControls(false)) : wake(); return; } toggle(); osdPulse(); root.focus({ preventScroll: true }); });
  on(media, "dblclick", e => { if (lastType !== "touch") fullscreen(); });
  /* double-tap the left or right third to skip, like every phone player */
  let lastTap = { t: 0, x: 0 };
  on(media, "pointerup", e => {
    if (e.pointerType !== "touch") return;
    const r = media.getBoundingClientRect(), x = (e.clientX - r.left) / r.width, now = e.timeStamp;
    if (now - lastTap.t < 300 && Math.abs(x - lastTap.x) < .15 && (x < 1 / 3 || x > 2 / 3)) skip(x < .5 ? -STEP.jump : STEP.jump);
    lastTap = { t: now, x };
  });
  el.cc && on(el.cc, "click", () => captions());
  el.pip && on(el.pip, "click", () => pip());
  el.fs && on(el.fs, "click", () => fullscreen());
  on(media, "enterpictureinpicture", () => flag("pip", true)); on(media, "leavepictureinpicture", () => flag("pip", false));
  on(document, "fullscreenchange", () => {
    const fs = document.fullscreenElement === root; flag("fullscreen", fs);
    el.fs?.setAttribute("aria-label", fs ? "Exit full screen" : "Full screen"); measure();
  });

  /* ---------- the speed menu ---------- */
  let menuAnim = null;
  function openMenu(byKey) {
    if (menuOpen) return; menuOpen = true;
    const k = scaleOf(root), rb = el.rate.getBoundingClientRect(), r = root.getBoundingClientRect();
    el.menu.style.right = Math.max(8, (r.right - rb.right) / k - 4) + "px";
    el.menu.style.bottom = ((r.bottom - Math.min(rb.top, el.timeline.getBoundingClientRect().top)) / k + 6) + "px";   // above the timeline, never over it
    el.menu.hidden = false; el.rate.setAttribute("aria-expanded", "true"); flag("menu", true);
    menuAnim?.cancel();
    if (!reduced()) menuAnim = el.menu.animate([{ opacity: 0, transform: "translateY(6px) scale(.97)" }, { opacity: 1, transform: "none" }], { duration: T.menu, easing: OUT });
    const cur = el.menu.querySelector('[aria-checked="true"]') ?? el.menu.firstElementChild;
    if (byKey) cur.focus(); wake();
  }
  function closeMenu(refocus) {
    if (!menuOpen) return; menuOpen = false;
    el.rate.setAttribute("aria-expanded", "false"); flag("menu", false);
    menuAnim?.cancel();
    const done = () => { if (!menuOpen) el.menu.hidden = true; };
    if (reduced()) done(); else { menuAnim = el.menu.animate([{ opacity: 1, transform: "none" }, { opacity: 0, transform: "translateY(4px) scale(.98)" }], { duration: T.menuOut, easing: IN, fill: "forwards" }); menuAnim.onfinish = done; }
    if (refocus) el.rate.focus(); wake();
  }
  on(el.rate, "click", e => menuOpen ? closeMenu() : openMenu(e.detail === 0));
  on(el.menu, "click", e => { const b = e.target.closest(".mc-item"); if (!b) return; rate(+b.dataset.rate); closeMenu(e.detail === 0); });
  on(el.menu, "keydown", e => {
    const items = [...el.menu.querySelectorAll(".mc-item")], i = items.indexOf(document.activeElement);
    const go = j => { e.preventDefault(); items[(j + items.length) % items.length].focus(); };
    if (e.key === "ArrowDown") go(i + 1); else if (e.key === "ArrowUp") go(i - 1); else if (e.key === "Home") go(0); else if (e.key === "End") go(items.length - 1);
    else if (e.key === "Escape" || e.key === "Tab") { e.preventDefault(); e.stopPropagation(); closeMenu(true); }
  });
  on(document, "pointerdown", e => { if (menuOpen && !el.menu.contains(e.target) && !el.rate.contains(e.target)) closeMenu(); });

  /* ---------- on-screen feedback ---------- */
  const fade = (n, hold = T.osdHold) => {
    const visible = n._mcAnim && n._mcAnim.playState !== "finished" && n._mcAnim.currentTime < T.osdIn + hold;
    n._mcAnim?.cancel();
    const total = T.osdIn + hold + T.osdOut;
    n._mcAnim = n.animate([{ opacity: visible ? 1 : 0, offset: 0 }, { opacity: 1, offset: T.osdIn / total }, { opacity: 1, offset: (T.osdIn + hold) / total }, { opacity: 0, offset: 1 }], { duration: reduced() ? total * .6 : total, easing: "linear", fill: "forwards" });
    return visible;
  };
  function osdPulse() {
    if (!el.pulse) return;
    el.pulse.innerHTML = ic(media.paused ? "pause" : "play");              // the icon for what just happened
    el.pulse._mcAnim?.cancel();
    el.pulse._mcAnim = el.pulse.animate(reduced() ? [{ opacity: .9 }, { opacity: 0 }] : [{ opacity: 0, transform: "scale(.82)" }, { opacity: 1, transform: "scale(1)", offset: .2 }, { opacity: 0, transform: "scale(1.18)" }], { duration: T.pulse, easing: "cubic-bezier(.2,0,.2,1)", fill: "forwards" });
  }
  function osdSeek(dt) {
    const n = dt < 0 ? el.seekBack : el.seekAhead, other = dt < 0 ? el.seekAhead : el.seekBack; if (!n) return;
    other._mcAnim?.cancel(); other._mcSum = 0;
    const again = n._mcAnim && n._mcAnim.playState !== "finished" && n._mcAnim.currentTime < T.osdIn + T.osdHold;
    n._mcSum = (again ? n._mcSum || 0 : 0) + Math.abs(dt);
    n.querySelector("span").textContent = `${n._mcSum} seconds`;
    fade(n);
    if (!reduced()) n.querySelectorAll("svg").forEach(s => s.animate([{ transform: `translateX(${dt < 0 ? 4 : -4}px)`, opacity: .4 }, { transform: "none", opacity: 1 }], { duration: 260, easing: OUT }));
  }
  /* a new kind of pill while one shows: the old one fades out where it is and the new one fades in, so the
     words and the width never change in one frame */
  function pill(html) {
    if (!el.pill) return;
    const a = el.pill._mcAnim, showing = a && a.playState !== "finished" && el.pill.innerHTML !== html;
    if (showing) {
      const old = el.pill.cloneNode(true), from = +getComputedStyle(el.pill).opacity;
      el.pill.before(old); a.cancel(); el.pill._mcAnim = null;          // under the new one
      old.animate([{ opacity: from }, { opacity: 0 }], { duration: T.osdIn * 1.5, easing: IN, fill: "forwards" }).onfinish = () => old.remove();
    }
    el.pill.innerHTML = html; fade(el.pill);
  }
  const osdVolume = () => {
    const level = media.muted ? 0 : Math.pow(media.volume, 1 / opt.curve);
    if (el.pill?.querySelector(".mc-pill-vol") && el.pill._mcAnim?.playState === "running") {
      swap(el.pill.querySelector(".mc-pill-n"), media.muted ? "Muted" : Math.round(level * 100) + "%", { duration: T.swap * .6, dir: media.muted || level < (el.pill._mcLevel ?? 1) ? -1 : 1 }); el.pill._mcLevel = level; fade(el.pill); return;
    }
    pill(`<span class="mc-pill-vol">${ic("volume")}<i class="mc-pill-bar"><i></i></i><span class="mc-pill-n mc-swap"><span class="mc-in">${media.muted ? "Muted" : Math.round(level * 100) + "%"}</span></span></span>`); el.pill._mcLevel = level;
    el.pill.querySelector(".mc-pill-n")._mcText = media.muted ? "Muted" : Math.round(level * 100) + "%";
  };

  /* ---------- keyboard ---------- */
  function onKey(e) {
    if (e.defaultPrevented || e.metaKey || e.ctrlKey || e.altKey) return;
    const tg = e.target, k = e.key;
    if (k === "Tab") { keyboard = true; return; }                          // focus arriving by keyboard keeps the controls up
    if (tg.closest?.("input, textarea, select, [contenteditable=''], [contenteditable='true']") || el.menu.contains(tg)) return;
    const onButton = tg.closest?.("button") && root.contains(tg), onVolume = tg === el.vslider;
    const act = (fn, show = true) => { e.preventDefault(); keyboard = true; fn(); if (show) wake(); };
    switch (k === " " ? " " : k.length === 1 ? k.toLowerCase() : k) {
      case " ": if (onButton) return; act(() => { toggle(); osdPulse(); }); break;   // Space on a button presses that button
      case "k": act(() => { toggle(); osdPulse(); }); break;
      case "j": act(() => skip(-STEP.jump)); break;
      case "l": act(() => skip(STEP.jump)); break;
      case "ArrowLeft": act(() => onVolume ? setLevel(level() - STEP.volume) : skip(-STEP.arrow)); break;
      case "ArrowRight": act(() => onVolume ? setLevel(media.muted ? lastLevel : level() + STEP.volume) : skip(STEP.arrow)); break;
      case "ArrowUp": act(() => setLevel(media.muted ? lastLevel : level() + STEP.volume)); break;   // muted: back to where it was
      case "ArrowDown": act(() => setLevel(level() - STEP.volume)); break;
      case "Home": act(() => seek(0)); break;
      case "End": act(() => seek(dur())); break;
      case "m": act(() => { toggleMute(); osdVolume(); }); break;
      case "c": if (el.cc && !el.cc.hidden) act(() => captions()); break;
      case "f": if (el.fs) act(() => fullscreen()); break;
      case "i": if (el.pip) act(() => pip()); break;
      case ">": act(() => stepRate(1)); break;
      case "<": act(() => stepRate(-1)); break;
      case ".": if (media.paused) act(() => skip(STEP.frame, { quiet: true })); break;
      case ",": if (media.paused) act(() => skip(-STEP.frame, { quiet: true })); break;
      default: if (/^[0-9]$/.test(k) && !onVolume) act(() => seek(dur() * +k / 10));
    }
  }
  const level = () => media.muted ? 0 : Math.pow(media.volume, 1 / opt.curve);
  on(root, "keydown", onKey);
  if (opt.keys === "page") on(document, "keydown", e => { if (!root.contains(e.target) && (e.target === document.body || e.target === document.documentElement)) onKey(e); });

  /* ---------- the controller ---------- */
  function seek(t, { glide = true } = {}) { const t0 = media.currentTime || 0; media.currentTime = clamp(t, 0, dur() || t); render(); const a = glide ? glideFrom(t0) : []; wake(); return a; }
  function skip(dt, { quiet } = {}) { seek((media.currentTime || 0) + dt); if (!quiet && isVideo) osdSeek(dt); }
  function rate(r, { quiet } = {}) {
    media.playbackRate = media.defaultPlaybackRate = r; media.preservesPitch = true;
    if (opt.rememberRate) save({ rate: r });
    if (!quiet) { pill(`<span class="mc-pill-rate">${rateText(r)}</span>`); announce(`Speed ${r === 1 ? "normal" : r + " times"}`); }
  }
  function stepRate(d) { const rs = opt.rates, i = rs.findIndex(r => r >= media.playbackRate - 1e-6); rate(rs[clamp((i < 0 ? rs.length - 1 : i) + d, 0, rs.length - 1)]); }
  function captions(want) {
    const tracks = [...(media.textTracks ?? [])].filter(t => t.kind === "subtitles" || t.kind === "captions");
    if (!tracks.length) return false;
    const onNow = !!ccTrack && ccTrack.mode !== "disabled", next = want ?? !onNow;
    tracks.forEach(t => t.mode = "disabled");
    ccTrack = next ? tracks.find(t => t.language === saved.captions) ?? tracks.find(t => t.mode === "showing") ?? tracks[0] : null;
    if (ccTrack) ccTrack.mode = "hidden";                                // cues load, the browser doesn't draw them: the runtime does
    flag("captions", next); el.cc.setAttribute("aria-pressed", String(next));
    save({ captions: next ? ccTrack.language || "on" : null });
    shown.cue = undefined; paintCue(media.currentTime || 0);
    pill(`${ic("cc")}<span>${next ? `Captions on${ccTrack.label ? ` · ${esc(ccTrack.label)}` : ""}` : "Captions off"}</span>`);
    announce(next ? "Captions on" : "Captions off");
    return next;
  }
  async function pip() {
    try { document.pictureInPictureElement === media ? await document.exitPictureInPicture() : await media.requestPictureInPicture(); }
    catch { media.webkitSetPresentationMode?.(media.webkitPresentationMode === "picture-in-picture" ? "inline" : "picture-in-picture"); }
  }
  async function fullscreen() {
    if (document.fullscreenElement === root) return document.exitFullscreen();
    if (root.requestFullscreen) return root.requestFullscreen().catch(() => {});
    if (root.webkitRequestFullscreen) return root.webkitRequestFullscreen();
    media.webkitEnterFullscreen?.();                                     // iPhone: only the video itself goes full screen, with the system's controls
  }
  const syncTracks = () => {
    const any = [...(media.textTracks ?? [])].some(t => t.kind === "subtitles" || t.kind === "captions");
    if (el.cc) el.cc.hidden = !any;
    if (any && saved.captions && !ccTrack) { captions(true); el.pill?._mcAnim?.cancel(); }
  };
  media.textTracks?.addEventListener?.("addtrack", syncTracks);

  flag("fresh", media.paused && !(media.currentTime > 0)); flag("controls", true);
  syncPlay(); syncVolume(); syncRate(); syncTracks();
  build();

  const api = {
    root, media, chapters: () => chapters, chapterAt,
    play, pause: () => media.pause(), toggle, seek, skip, rate, stepRate,
    volume: (p, o) => p === undefined ? level() : setLevel(p, o), mute: m => toggleMute(m),
    captions, pip, fullscreen, menu: v => v === false ? closeMenu() : openMenu(),
    /* controls(true | false) pins them shown or hidden (a cover, a tour); controls(null) hands them back to the idle timer */
    controls(v) { manual = v ?? null; clearTimeout(idleTimer); if (v === null || v === undefined) wake(); else setControls(v); },
    hover: x => hover(x), preview: t => (hover(xOf(t)), t), osd: { pulse: osdPulse, seek: osdSeek, pill }, render: (force = true) => (measure(), render(force)), refresh: build,
    destroy() {
      offs.forEach(f => f()); ro?.disconnect(); cancelAnimationFrame(raf); clearTimeout(idleTimer); clearTimeout(waitTimer);
      layer.remove(); media.setAttribute("controls", ""); [...root.attributes].forEach(a => a.name.startsWith("data-") && root.removeAttribute(a.name));
    },
  };
  return api;
}
