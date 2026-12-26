// perceived-speed.js — make waiting feel short: skeletons that hand off to their content line by
// line, spinners that never flash, optimistic changes that pop now and deflate gently if they fail,
// routes that keep the old page until the new one is ready, images that come into focus out of a
// blurred placeholder, and progress that springs forward and never goes back.
// One ES module, zero dependencies, any framework (or none). Its CSS is injected once (export CSS
// for server-rendered skeletons).
//
//   import { handoff, delayedSpinner, spinner, optimistic, pop, deflate, tally,
//            swapWhenReady, revealImage, progress } from "./perceived-speed.js";
//   handoff(skeletonEl, contentEl)                    each bar resolves into its line, avatar first
//   await delayedSpinner(load(), spinnerEl)           appears after 300 ms, then stays 500 ms at least
//   optimistic(() => { liked(true); pop(heart); tally(count, n + 1) }, () => api.like(id),
//              () => { liked(false); tally(count, n) }, { key: id, el: heart, live })
//   await swapWhenReady(mainEl, renderPage(url))       old page stays (dimmed after 300 ms) until ready
//   revealImage(img)                                   comes into focus out of data-placeholder
//   const p = progress(fillEl); p.set(.4); p.done()   springs forward, never back; creeps honestly
//
// Functions that animate return their Animation objects (pause them and set currentTime to scrub).
// Under prefers-reduced-motion nothing blurs, scales, slides or springs; every timing rule still holds.

export const T = {
  handoff: { duration: 420, stagger: 40, cap: 240, blur: 4, rise: 3, out: 280 },
  sheen: 1600,                                      // one soft sweep across all skeleton bars
  spinner: { delay: 300, min: 500, enter: 200 },
  pop: { duration: 350, press: .9, over: 1.12, burst: 480 },
  deflate: 420,
  tally: { duration: 600, stagger: 30 },
  route: { pending: 300, dim: .6, enter: 160, settle: 1000 },
  reveal: { duration: 700, blur: 16, scale: 1.04 },
  progress: { omega: 14, idle: 800, cap: .9, rate: .03, hold: 200, collapse: 320 },
};
export const OUT = "cubic-bezier(.2,0,0,1)", EASE = "cubic-bezier(.65,0,.25,1)", LENS = "cubic-bezier(.25,.8,.25,1)";
export const CSS = `.ps-bone{background-color:var(--ps-bone,color-mix(in oklab,currentColor 9%,transparent));background-image:linear-gradient(100deg,#0000 40%,var(--ps-sheen,color-mix(in oklab,Canvas 32%,transparent)) 50%,#0000 60%);background-size:200vw 100%;background-repeat:no-repeat;background-attachment:fixed;animation:ps-sheen ${T.sheen}ms cubic-bezier(.4,0,.6,1) infinite}
.ps-landed,.ps-landed *{animation-play-state:paused!important}
@keyframes ps-sheen{from{background-position:-120vw 0}to{background-position:20vw 0}}
.ps-spinner{display:inline-block;width:1em;height:1em;vertical-align:-.125em}.ps-spinner svg{display:block;width:100%;height:100%;overflow:visible;animation:ps-turn 1.8s linear infinite}
.ps-spinner circle{fill:none;stroke:currentColor;stroke-width:1.6;stroke-linecap:round}.ps-spinner .ps-track{opacity:.14}
.ps-spinner .ps-arc{stroke-dasharray:6 94;animation:ps-arc 1.4s cubic-bezier(.45,0,.55,1) infinite}
@keyframes ps-turn{from{rotate:-90deg}to{rotate:270deg}}
@keyframes ps-arc{0%{stroke-dasharray:6 94;stroke-dashoffset:0}50%{stroke-dasharray:44 56;stroke-dashoffset:-20}100%{stroke-dasharray:6 94;stroke-dashoffset:-100}}
.ps-burst{position:absolute;inset:0;pointer-events:none}.ps-ring{position:absolute;inset:0;border-radius:50%;border:var(--ps-ring,1.5px) solid currentColor}
.ps-dot{position:absolute;left:50%;top:50%;width:7%;aspect-ratio:1;margin:-3.5%;border-radius:50%;background:currentColor}
.ps-tally{display:inline-flex;font-variant-numeric:tabular-nums}.ps-c{position:relative;display:inline-block;padding-block:.2em;margin-block:-.2em;overflow:hidden;white-space:pre}
.ps-c.ps-rolling{-webkit-mask:linear-gradient(#0000,#000 .25em,#000 calc(100% - .25em),#0000);mask:linear-gradient(#0000,#000 .25em,#000 calc(100% - .25em),#0000)}
.ps-r{position:absolute;left:0;top:0;height:100%;padding-top:.2em;box-sizing:border-box}.ps-sr{position:absolute;width:1px;height:1px;overflow:hidden;clip-path:inset(50%);white-space:nowrap}
.ps-glow{position:absolute;top:50%;left:0;width:var(--ps-glow,64px);height:calc(var(--ps-glow,64px) / 2.5);margin:calc(var(--ps-glow,64px) / -5) 0 0 calc(var(--ps-glow,64px) / -2);border-radius:50%;pointer-events:none;background:radial-gradient(closest-side,color-mix(in oklab,currentColor 55%,transparent),#0000);animation:ps-glow 1.2s ease-in-out infinite alternate}
@keyframes ps-glow{from{opacity:.4}to{opacity:1}}
@media (prefers-reduced-motion:reduce){.ps-bone{animation:none;background-image:none}.ps-spinner svg{animation:none}.ps-spinner .ps-arc{stroke-dasharray:30 70;animation:ps-breathe 1.6s ease-in-out infinite alternate}.ps-glow{display:none}}
@keyframes ps-breathe{to{opacity:.35}}`;

const reduced = () => typeof matchMedia === "function" && matchMedia("(prefers-reduced-motion: reduce)").matches;
const wait = ms => new Promise(r => setTimeout(r, ms));
const now = () => performance.now();
const call = x => typeof x === "function" ? x() : x;
const span = (cls, text) => { const e = document.createElement("span"); e.className = cls; if (text != null) e.textContent = text; return e; };
const css = () => { if (typeof document !== "undefined" && !document.getElementById("ps-css")) document.head.append(Object.assign(document.createElement("style"), { id: "ps-css", textContent: CSS })); };
css();

/* skeleton → content: the content is already in place (same grid cell as the skeleton, so nothing
   moves). Each line of text resolves top to bottom, 40 ms apart (capped at 240 ms), and media
   (avatars, images, icons) one step ahead of the line beside them, so the avatar leads. Each one
   crossfades out of a 4 px blur and settles 3 px, while the skeleton bar under it fades out the same
   way and the sheen stops. Multi-line plain text is split into its rendered lines for the handoff. */
export function handoff(skeleton, content, o = {}) {
  css();
  const H = { ...T.handoff, ...o }, anims = [];
  skeleton.classList.add("ps-landed"); skeleton.setAttribute("aria-hidden", "true");
  (o.busy ?? content.closest("[aria-busy]"))?.removeAttribute("aria-busy");
  if (reduced() || !H.duration) { if (H.remove !== false) skeleton.remove(); return anims; }
  const units = parts(content), text = units.filter(u => !u.media).sort((a, b) => a.rect.top - b.rect.top);
  let row = -1, top = -1e9;
  for (const u of text) { if (u.rect.top > top + 4) { row++; top = u.rect.top; } u.delay = Math.min(H.cap, (row + 1) * H.stagger); }
  for (const m of units.filter(u => u.media)) {                    // media resolve one step ahead of the line beside them
    const next = text.find(u => u.rect.top >= m.rect.top - 8);
    m.delay = Math.max(0, (next?.delay ?? H.stagger) - H.stagger);
  }
  for (const u of units) {
    const inline = getComputedStyle(u.el).display === "inline", key = inline ? "top" : "translate";
    if (inline) u.el.style.position = "relative";                 // transforms don't apply to inline boxes
    anims.push(u.el.animate([{ opacity: 0, filter: `blur(${H.blur}px)`, [key]: inline ? `${H.rise}px` : `0 ${H.rise}px` },
      { opacity: 1, filter: "blur(0px)", [key]: inline ? "0px" : "0 0" }], { duration: H.duration, delay: u.delay ?? 0, easing: OUT, fill: "backwards" }));
  }
  const bars = [...skeleton.querySelectorAll("*")].filter(b => !b.children.length);
  for (const b of bars.length ? bars : [skeleton]) {
    const r = b.getBoundingClientRect(); let best, area = 0;
    for (const u of units) { const a = Math.max(0, Math.min(r.right, u.rect.right) - Math.max(r.left, u.rect.left)) * Math.max(0, Math.min(r.bottom, u.rect.bottom) - Math.max(r.top, u.rect.top)); if (a > area) { area = a; best = u; } }
    anims.push(b.animate([{ opacity: 1, filter: "blur(0px)" }, { opacity: 0, filter: `blur(${H.blur}px)` }], { duration: H.out, delay: best?.delay ?? 0, easing: OUT, fill: "forwards" }));
  }
  Promise.all(anims.map(a => a.finished)).then(() => { if (H.remove !== false) skeleton.remove(); units.forEach(u => u.restore?.()); }, () => {});
  return anims;
}
function parts(root) {
  const out = [], hasText = el => [...el.childNodes].some(n => n.nodeType === 3 && n.textContent.trim());
  const visit = el => {
    for (const c of el.children) {
      const r = c.getBoundingClientRect();
      if (!r.width || !r.height) continue;
      if (c.matches("img,svg,video,picture,canvas,iframe,[data-media]") || (!c.children.length && !c.textContent.trim())) out.push({ el: c, media: true });
      else if (hasText(c)) out.push(...lines(c));
      else visit(c);
    }
  };
  hasText(root) ? out.push(...lines(root)) : visit(root);
  out.forEach(u => u.rect = u.el.getBoundingClientRect());
  return out;
}
function lines(el) {
  if (el.childNodes.length !== 1 || el.firstChild.nodeType !== 3) return [{ el }];        // mixed content: one unit
  const text = el.textContent, node = el.firstChild, r = document.createRange(), rows = [];
  for (const w of text.matchAll(/\S+\s*/g)) {
    r.setStart(node, w.index); r.setEnd(node, w.index + w[0].trimEnd().length);
    const top = r.getClientRects()[0]?.top ?? 0, row = rows.at(-1);
    if (row && Math.abs(row.top - top) < 2) row.end = w.index + w[0].length; else rows.push({ top, start: w.index, end: w.index + w[0].length });
  }
  if (rows.length < 2) return [{ el }];
  el.textContent = text.slice(0, rows[0].start);
  const units = rows.map(q => ({ el: el.appendChild(span("ps-line", text.slice(q.start, q.end))) }));
  units[0].restore = () => { el.textContent = text; };
  return units;
}

/* the spinner appears only if the work outlives `delay` (fading and scaling in from .9), and once
   shown it stays for `min`, so it never flashes. The result waits until the spinner has left. */
export function delayedSpinner(work, el, o = {}) {
  const { delay = T.spinner.delay, min = T.spinner.min, busy } = o;
  const show = typeof el === "function" ? el : on => { el.hidden = !on; if (on && !reduced()) el.animate({ opacity: [0, 1], scale: [.9, 1] }, { duration: T.spinner.enter, easing: OUT }); };
  let at = 0;
  busy?.setAttribute("aria-busy", "true");
  const t = setTimeout(() => { at = now(); show(true); }, delay);
  const settle = async () => {
    clearTimeout(t);
    if (at) { await wait(Math.max(0, min - (now() - at))); show(false); }
    busy?.removeAttribute("aria-busy");
  };
  return Promise.resolve().then(() => call(work)).then(async v => { await settle(); return v; }, async e => { await settle(); throw e; });
}
/* a thin arc that turns while its length breathes, in currentColor, on a faint track; 1em square */
export function spinner(label = "Loading") {
  css();
  const s = span("ps-spinner"); s.setAttribute("role", "status"); s.setAttribute("aria-label", label);
  s.innerHTML = `<svg viewBox="0 0 24 24" aria-hidden="true"><circle class="ps-track" cx="12" cy="12" r="9.5"/><circle class="ps-arc" cx="12" cy="12" r="9.5" pathLength="100"/></svg>`;
  return s;
}

/* apply now, commit in the background. On failure only the latest change for a key rolls back
   (an older request failing must not undo a newer tap), `el` deflates gently, and a polite live
   region says what happened. apply may return its own undo. */
const latest = new Map();
export async function optimistic(apply, commit, rollback, o = {}) {
  const key = o.key ?? apply, v = {};
  latest.set(key, v);
  const undo = apply(), back = rollback ?? (typeof undo === "function" ? undo : null);
  try {
    const value = await call(commit);
    if (latest.get(key) === v) latest.delete(key);
    return { ok: true, value };
  } catch (error) {
    if (latest.get(key) !== v) return { ok: false, error, stale: true };
    latest.delete(key);
    back?.(error);
    if (o.el) deflate(o.el);
    if (o.live) {
      const msg = typeof o.message === "function" ? o.message(error) : o.message ?? "That didn’t go through, so it was undone.";
      o.live.textContent = ""; requestAnimationFrame(() => o.live.textContent = msg);   // same text twice is announced twice
    }
    return { ok: false, error };
  }
}
/* the press answer for an optimistic toggle: .9 on press, over to 1.12, settle to 1 in 350 ms, with
   one thin ring and eight dots bursting out in currentColor. el is an HTML element (the button or a
   span around the icon, not the <svg>), and nothing around it may clip the burst. */
export function pop(el, o = {}) {
  const P = { ...T.pop, ...o };
  if (reduced()) return [];
  css();
  const anims = [el.animate([{ scale: 1, easing: OUT }, { scale: P.press, offset: .23, easing: OUT }, { scale: P.over, offset: .6, easing: "cubic-bezier(.45,0,.55,1)" }, { scale: 1 }], { duration: P.duration })];
  if (P.burst) {
    if (getComputedStyle(el).position === "static") el.style.position = "relative";
    const b = el.appendChild(span("ps-burst")), ring = b.appendChild(span("ps-ring")), R = el.getBoundingClientRect().width * .78;
    anims.push(ring.animate([{ scale: .55, opacity: 0 }, { opacity: .5, offset: .12 }, { scale: 1.5, opacity: 0 }], { duration: P.burst, delay: 40, easing: OUT, fill: "both" }));
    for (let i = 0; i < 8; i++) {
      const a = (i + .5) * Math.PI / 4, d = b.appendChild(span("ps-dot"));
      anims.push(d.animate([{ translate: "0 0", scale: 1, opacity: 0 }, { opacity: 1, offset: .1 }, { translate: `${Math.cos(a) * R}px ${Math.sin(a) * R}px`, scale: .2, opacity: 0 }], { duration: P.burst, delay: 40, easing: OUT, fill: "both" }));
    }
    Promise.all(anims.map(a => a.finished)).then(() => b.remove(), () => b.remove());
  }
  return anims;
}
/* the rollback answer: a gentle 0.88 dip and back, no overshoot */
export function deflate(el, o = {}) {
  if (reduced()) return [];
  return [el.animate([{ scale: 1, easing: "cubic-bezier(.4,0,.2,1)" }, { scale: .88, offset: .42, easing: "cubic-bezier(.4,0,.2,1)" }, { scale: 1 }], { duration: o.duration ?? T.deflate })];
}
/* a count that changes by one: only the changed digits roll, up when it grows, down when it shrinks;
   tabular figures, so the width holds. (text-motion's roll() does the full job: decimals, growing
   and shrinking lengths, cues.) A visually hidden copy carries the value for screen readers. */
export function tally(el, value, o = {}) {
  css();
  const text = typeof value === "number" ? new Intl.NumberFormat(o.locale).format(value) : String(value), num = t => parseFloat(String(t).replace(/[^\d.-]/g, ""));
  let st = el._psTally;
  const paint = t => { st.vis.replaceChildren(...[...t].map(ch => { const c = span("ps-c"); c.append(span("ps-g", ch)); return c; })); };
  if (!st) { st = el._psTally = { text: el.textContent.trim(), sr: span("ps-sr"), vis: span("") }; st.vis.setAttribute("aria-hidden", "true"); el.classList.add("ps-tally"); el.replaceChildren(st.sr, st.vis); st.sr.textContent = st.text; paint(st.text); }
  const was = st.text; st.text = st.sr.textContent = text;
  const a = [...was], b = [...text], D = o.duration ?? T.tally.duration;
  if (was === text) return [];
  if (a.length !== b.length || reduced() || !D) { paint(text); return []; }
  const up = (o.trend ?? (num(text) >= num(was) ? 1 : -1)) > 0, anims = [], cells = [...st.vis.children];
  for (let i = b.length - 1, k = 0; i >= 0; i--) {
    if (a[i] === b[i]) continue;
    const c = cells[i], g = c.firstChild, out = c.appendChild(span("ps-r", a[i])), inn = c.appendChild(span("ps-r", b[i]));
    g.textContent = b[i]; g.style.visibility = "hidden"; c.classList.add("ps-rolling");
    const opt = { duration: D, delay: k++ * (o.stagger ?? T.tally.stagger), easing: EASE, fill: "both" };
    anims.push(out.animate({ translate: ["0 0", `0 ${up ? -100 : 100}%`] }, opt), inn.animate({ translate: [`0 ${up ? 100 : -100}%`, "0 0"] }, opt));   // one cell per digit, like a slot
    Promise.all(anims.slice(-2).map(x => x.finished)).then(() => { out.remove(); inn.remove(); g.style.visibility = ""; c.classList.remove("ps-rolling"); }, () => {});
  }
  return anims;
}

/* route changes: the old page stays, interactive, until the new one is built and its eager images
   and fonts are ready (within `settle` ms). After `pending` ms it dims and is aria-busy. A newer
   swap on the same element supersedes an older one. Focus moves to the new page's heading. */
export async function swapWhenReady(oldEl, next, o = {}) {
  const was = "pending" in oldEl.dataset ? +getComputedStyle(oldEl).opacity : 0;   // superseding a pending swap: no un-dim flash
  oldEl._psSwap?.clear();
  const R = { ...T.route, ...o }, token = oldEl._psSwap = { clear: () => clear() };
  const live = () => oldEl._psSwap === token;
  let dim;
  const fade = (el, from, to, duration, fill) => reduced() ? null : el.animate({ opacity: [from, to] }, { duration, easing: OUT, fill });
  const pend = () => {
    oldEl.setAttribute("aria-busy", "true"); oldEl.dataset.pending = "";
    if (R.dim < 1) dim = fade(oldEl, was || 1, R.dim, 200, "forwards");
  };
  const t = was ? pend() : setTimeout(pend, R.pending);
  const clear = () => { clearTimeout(t); oldEl.removeAttribute("aria-busy"); delete oldEl.dataset.pending; dim?.cancel(); };
  let el;
  try {
    el = await call(next);
    if (typeof el === "string") { const html = el; el = oldEl.cloneNode(false); el.innerHTML = html; }
    if (live()) await ready(el, R.settle);
  } catch (e) { if (live()) clear(); throw e; }
  if (!live()) return null;
  clear(); delete oldEl._psSwap;
  oldEl.replaceWith(el);
  if (R.enter) fade(el, 0, 1, R.enter);
  if (R.scroll !== false) scrollTo({ top: 0, behavior: "instant" });
  const h = R.focus !== false && el.querySelector("h1, [data-route-focus]");
  if (h) { if (!h.hasAttribute("tabindex")) h.tabIndex = -1; h.focus({ preventScroll: true }); }
  return el;
}
function ready(el, budget) {
  const imgs = [...el.querySelectorAll("img")].filter(i => i.loading !== "lazy" && i.getAttribute("src"));
  return Promise.race([wait(budget), Promise.all([document.fonts?.ready, ...imgs.map(i => i.decode().catch(() => {}))])]);
}

/* images: the box is reserved by width/height or aspect-ratio; a tiny placeholder (data-placeholder,
   a ≤ 32 px data URL) is painted blurred but saturated, so its colors read; when the image arrives it
   comes into focus like a lens: blur 16 → 0 and scale 1.04 → 1 over 700 ms. Cached images appear at once. */
export function revealImage(img, o = {}) {
  const R = { ...T.reveal, ...o }, s = img.style, ph = o.placeholder ?? img.dataset.placeholder, color = o.color ?? img.dataset.color;
  if (!img.getAttribute("height") && getComputedStyle(img).aspectRatio === "auto")
    console.warn("revealImage: no height or aspect-ratio, so the box can't be reserved and the page will shift", img);
  if (img.complete && img.naturalWidth) return Promise.resolve(null);
  if (ph) s.background = `${/^data:/.test(ph) ? blurred(ph, img) : `url("${ph}")`} center / ${/^data:/.test(ph) ? "100% 100%" : "cover"} no-repeat`;   // an SVG image can only embed data URLs
  else if (color) s.backgroundColor = color;
  const clips = /hidden|clip/.test(getComputedStyle(img.parentElement).overflow);
  return new Promise(done => img.addEventListener("load", async () => {
    const from = { filter: `blur(${R.blur}px)`, transform: clips ? `scale(${R.scale})` : "none" };
    const still = reduced() || !R.duration;
    if (!still) { Object.assign(s, from); if (!clips) s.clipPath = "inset(0)"; }   // set before the first sharp frame
    await img.decode().catch(() => {});
    const a = still ? null : img.animate([from, { filter: "blur(0px)", transform: "none" }], { duration: R.duration, easing: LENS });
    s.filter = s.transform = "";
    const end = () => { s.background = s.clipPath = ""; done(a); };
    a ? a.finished.then(end, end) : end();
  }, { once: true }));
}
export const blurred = (src, img) => {
  const r = img.getBoundingClientRect(), w = 100, h = Math.round(100 * ((r.height || +img.getAttribute("height") || 1) / (r.width || +img.getAttribute("width") || 1)));
  const svg = `<svg xmlns='http://www.w3.org/2000/svg' viewBox='0 0 ${w} ${h}'><filter id='b' x='0' y='0' width='1' height='1' color-interpolation-filters='sRGB'><feGaussianBlur stdDeviation='3.5' edgeMode='duplicate'/><feColorMatrix type='saturate' values='1.25'/><feComponentTransfer><feFuncA type='discrete' tableValues='1'/></feComponentTransfer></filter><image href='${src}' width='${w}' height='${h}' preserveAspectRatio='xMidYMid slice' filter='url(#b)'/></svg>`;
  return `url("data:image/svg+xml;charset=utf-8,${encodeURIComponent(svg)}")`;
};

/* progress that never goes backwards: real values only raise the target, and the line follows it on
   a critically damped spring (no linear steps, no overshoot), clamped so it never passes the target
   or moves back. With no news for `idle` ms the target creeps toward `cap` (3% of the distance per
   100 ms) and never reaches it. A soft glow rides the leading edge while it works. done() fills the
   line, holds 200 ms, then collapses it; fail() stops it where it is. delay: show only if work outlives it. */
export function damp(x, v, target, dt, w = T.progress.omega) {        // exact critically damped step, dt in ms
  const s = dt / 1000, c1 = x - target, c2 = v + w * c1, e = Math.exp(-w * s);
  return [target + (c1 + c2 * s) * e, (c2 - w * (c1 + c2 * s)) * e];
}
export function progress(el, o = {}) {
  css();
  const P = { ...T.progress, ...o }, track = el.parentElement, bar = el.closest('[role="progressbar"]') ?? track, rtl = getComputedStyle(el).direction === "rtl";
  let x = 0, v = 0, target = 0, last = now(), t0 = now(), over = false, raf = 0, landed = null, visible = !P.delay;
  el.style.transformOrigin = rtl ? "right" : "left";
  if (getComputedStyle(track).position === "static") track.style.position = "relative";
  const glow = P.glow === false || reduced() ? null : track.appendChild(span("ps-glow"));
  const draw = () => {
    el.style.transform = `scaleX(${x})`;
    if (glow) glow.style.transform = `translateX(${(rtl ? -1 : 1) * x * track.clientWidth}px)`;
    bar.setAttribute("aria-valuenow", Math.round(x * 100));
  };
  const frame = ts => {
    const dt = Math.min(64, ts - t0); t0 = ts; raf = 0;
    if (!landed && P.trickle !== false && ts - last > P.idle && target < P.cap) target += (P.cap - target) * (1 - (1 - P.rate) ** (dt / 100));
    if (reduced()) { x = Math.max(x, target); v = 0; }
    else { const [nx, nv] = damp(x, v, target, dt, P.omega); x = Math.max(x, Math.min(nx, target)); v = nx >= target ? 0 : nv; }
    draw();
    if (landed && x > .999) { x = 1; draw(); landed(); return; }
    if (!over) raf = requestAnimationFrame(frame);
  };
  if (!visible) bar.style.visibility = "hidden";                      // visibility, not hidden: the space stays reserved
  const showT = visible ? 0 : setTimeout(() => { visible = true; bar.style.visibility = ""; if (!reduced()) bar.animate({ opacity: [0, 1] }, { duration: 200, easing: OUT }); }, P.delay);
  draw(); raf = requestAnimationFrame(frame);
  return {
    set(f) { if (over || landed) return; target = Math.max(target, Math.min(1, Math.max(0, +f || 0))); last = now(); },
    get value() { return x; },
    async done() {
      if (over || landed) return;
      clearTimeout(showT); target = 1;
      if (!visible) { over = true; cancelAnimationFrame(raf); return; }
      await new Promise(r => landed = r); over = true;
      glow?.animate({ opacity: [getComputedStyle(glow).opacity, 0] }, { duration: P.hold, fill: "forwards" });
      await wait(P.hold);
      if (P.hide === false) return;
      if (!reduced()) await track.animate({ opacity: [1, 0], transform: ["scaleY(1)", "scaleY(0)"] }, { duration: P.collapse, easing: EASE, fill: "forwards" }).finished;
      track.style.visibility = "hidden"; glow?.remove(); track.getAnimations().forEach(a => a.cancel());
    },
    fail() { if (!over) { over = true; cancelAnimationFrame(raf); clearTimeout(showT); glow?.remove(); bar.dataset.state = "error"; } },
  };
}
