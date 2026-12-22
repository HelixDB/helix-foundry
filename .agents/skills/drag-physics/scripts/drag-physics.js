// drag-physics.js — anything you drag follows the finger 1:1 and lets go with physics.
// Bottom sheets and drawers with snap points chosen by projected momentum, that dismiss on a flick;
// cards and toasts that swipe away while they fade with the distance; list rows that swipe to reveal
// their actions and commit past a threshold with a tick of resistance; pull to refresh with
// resistance; a floating video thrown into the nearest corner. Pointer events with pointer capture,
// translate only, no layout reads while the finger moves. Zero dependencies, any framework (or none).
//
//   import { sheet, swipe, swipeActions, pull, throwable } from "./drag-physics.js";
//   const s = sheet(sheetEl, { snaps: [.18, .5, 1] })   peek, half, full; a flick down closes it
//   swipe(toastEl, { onDismiss: () => toastEl.remove() })   flick it away; it fades with the distance
//   swipeActions(rowEl)                          [data-actions="end"] buttons; a full swipe clicks the last
//   pull(listEl, { onRefresh: () => load() })     resistance, a threshold, holds while it loads
//   throwable(videoEl)                           thrown to the corner its momentum points at
//
// Every release continues from the finger's velocity on a critically damped spring, and every motion
// can be grabbed mid-flight: it stops where it is and follows the finger again. Every gesture has a
// keyboard and button path (grabber button and arrows, Escape, focusable actions, a refresh button,
// arrow keys). Under prefers-reduced-motion the finger still moves things 1:1; releases dissolve.
// The math is exported too: spring, decay, project, rubber, band, tracker, glide, springEasing.

const clamp = (v, a, b) => Math.min(b, Math.max(a, v));
const reduced = () => globalThis.matchMedia?.("(prefers-reduced-motion: reduce)").matches ?? false;
const el$ = (v, root) => typeof v === "string" ? (root || document).querySelector(v) : v ?? null;

/* the time source: performance.now and requestAnimationFrame. Replace them to test or record frame
   by frame (stamp reads an event's time; keep it on the same clock as now). */
export const clock = {
  now: () => performance.now(),
  frame: cb => requestAnimationFrame(cb),
  cancel: id => cancelAnimationFrame(id),
  stamp: e => e.timeStamp,
};

/* deceleration rates, per millisecond, as in UIScrollView: normal for throws, quick for sheets and swipes */
export const RATE = { normal: .998, quick: .995 };
/* the springs: response is the period in seconds (ω = 2π / response); damping 1 is critical, no wobble */
export const SPRING = { sheet: { response: .42, damping: 1 }, throw: { response: .5, damping: 1 }, swipe: { response: .36, damping: 1 } };
const REST = .1, REST_V = 5;                                  // px, px/s: closer than this is landed

/* where momentum alone would carry it: the distance a velocity (px/s) covers while it decays by rate each ms */
export const project = (velocity, rate = RATE.normal) => velocity / 1000 * -1 / Math.log(rate);

/* momentum with no target: x(t) = x0 + v·(rateᵗ − 1) / ln(rate), t in ms; it ends at x0 + project(v) */
export function decay(from, velocity, rate = RATE.normal) {
  const k = Math.log(rate), v = velocity / 1000;
  return ms => {
    const vt = velocity * rate ** ms, done = Math.abs(vt) < REST_V;
    return { value: from + v * (rate ** ms - 1) / k, velocity: done ? 0 : vt, done };
  };
}

/* a damped spring from `from` to `to`, leaving at `velocity` (px/s). Closed form, so it can be read at any
   time, by any clock, and grabbed mid-flight. damping 1 (default) is critically damped: no oscillation; a
   release faster than the spring's own pace still passes the target once, softly, and comes back. */
export function spring(from, to, velocity = 0, { response = .42, damping = 1 } = {}) {
  const w = 2 * Math.PI / response, z = damping, x0 = from - to, v0 = velocity;
  let pos, vel;
  if (z < 1) {
    const wd = w * Math.sqrt(1 - z * z), a = z * w, B = (v0 + a * x0) / wd;
    pos = t => Math.exp(-a * t) * (x0 * Math.cos(wd * t) + B * Math.sin(wd * t));
    vel = t => Math.exp(-a * t) * ((B * wd - a * x0) * Math.cos(wd * t) - (x0 * wd + a * B) * Math.sin(wd * t));
  } else if (z === 1) {
    const B = v0 + w * x0;
    pos = t => (x0 + B * t) * Math.exp(-w * t);
    vel = t => (v0 - w * B * t) * Math.exp(-w * t);
  } else {
    const s = Math.sqrt(z * z - 1), r1 = -w * (z - s), r2 = -w * (z + s), c2 = (v0 - r1 * x0) / (r2 - r1), c1 = x0 - c2;
    pos = t => c1 * Math.exp(r1 * t) + c2 * Math.exp(r2 * t);
    vel = t => c1 * r1 * Math.exp(r1 * t) + c2 * r2 * Math.exp(r2 * t);
  }
  return ms => {
    const t = ms / 1000, x = pos(t), v = vel(t), done = Math.abs(x) < REST && Math.abs(v) < REST_V;
    return done ? { value: to, velocity: 0, done } : { value: to + x, velocity: v, done };
  };
}

/* rubber band: past a limit, `over` px of finger travel moves (1 − 1 / (over·c / dim + 1))·dim. It starts at
   c (.55) of the finger's speed and gives less the further it goes, and never reaches dim. */
export const rubber = (over, dim, c = .55) => Math.sign(over) * (1 - 1 / (Math.abs(over) * c / dim + 1)) * dim;
export const unrubber = (y, dim, c = .55) => Math.sign(y) * dim / c * (1 / (1 - Math.min(Math.abs(y), dim * .999) / dim) - 1);
/* free between min and max, rubber-banded past them */
export const band = (x, min, max, dim, c) => x < min ? min + rubber(x - min, dim, c) : x > max ? max + rubber(x - max, dim, c) : x;

/* velocity from the last 100 ms of samples: a least-squares quadratic (a line for two points), read at the
   newest sample. A finger that rested 40 ms before lifting has no velocity. px/s. */
export function tracker(horizon = 100, rest = 40) {
  const s = [];
  const fit = k => {
    const last = s.at(-1), pts = s.filter(p => last[0] - p[0] <= horizon);
    if (pts.length < 2) return 0;
    const T = pts.map(p => p[0] - last[0]), X = pts.map(p => p[k]);
    if (pts.length === 2 || T[0] > -8) return (X.at(-1) - X[0]) / (T.at(-1) - T[0]) * 1000;
    let S0 = 0, S1 = 0, S2 = 0, S3 = 0, S4 = 0, Y0 = 0, Y1 = 0, Y2 = 0;
    pts.forEach((_, i) => { const t = T[i], x = X[i]; S0++; S1 += t; S2 += t * t; S3 += t ** 3; S4 += t ** 4; Y0 += x; Y1 += x * t; Y2 += x * t * t; });
    const det = (a, b, c, d, e, f, g, h, i) => a * (e * i - f * h) - b * (d * i - f * g) + c * (d * h - e * g);
    const D = det(S0, S1, S2, S1, S2, S3, S2, S3, S4);
    if (Math.abs(D) < 1e-9) return (X.at(-1) - X[0]) / (T.at(-1) - T[0]) * 1000;
    return det(S0, Y0, S2, S1, Y1, S3, S2, Y2, S4) / D * 1000;   // Cramer's rule for b in x = a + b·t + c·t²
  };
  return {
    add(t, x, y = 0) {
      const p = s.at(-1);
      if (p && p[1] === x && p[2] === y) return;               // pointerup at the same place is not a sample
      if (p && t <= p[0]) s.pop();                              // same timestamp: keep the newer position
      s.push([t, x, y]);
      while (s.length > 2 && t - s[0][0] > horizon * 2) s.shift();
    },
    velocity(now = s.at(-1)?.[0]) {
      if (s.length < 2 || now - s.at(-1)[0] > rest) return [0, 0];
      return [fit(1), fit(2)].map(v => clamp(v, -12000, 12000));
    },
    reset() { s.length = 0; },
  };
}

/* cubic-bezier(x1, y1, x2, y2) as a function of progress */
export function bezier(x1, y1, x2, y2) {
  const B = (a, b, s) => 3 * a * s * (1 - s) ** 2 + 3 * b * s * s * (1 - s) + s ** 3;
  return t => { let lo = 0, hi = 1; for (let i = 0; i < 40; i++) { const m = (lo + hi) / 2; B(x1, x2, m) < t ? lo = m : hi = m; } return B(y1, y2, (lo + hi) / 2); };
}

/* for CSS transitions and libraries that take a duration and an easing: a duration matched to the velocity
   and a cubic-bezier whose first slope is exactly that velocity, so the release continues the finger. */
export function glide(distance, velocity = 0, { min = 200, max } = {}) {
  const d = Math.abs(distance), D0 = max ?? clamp(160 + 7 * Math.sqrt(d), 240, 520);
  if (d < .5) return { duration: 0, easing: "linear" };
  const toward = velocity * Math.sign(distance);               // > 0: moving toward the target
  const duration = Math.round(toward > 0 ? clamp(2 * d / toward * 1000, min, D0) : D0);
  const slope = toward * duration / 1000 / d;                  // normalized: progress per unit of time at t = 0
  let x1 = .2, y1 = slope * x1;
  if (y1 > 1) { y1 = 1; x1 = 1 / slope; }
  y1 = Math.max(y1, -.5);
  return { duration, easing: `cubic-bezier(${+x1.toFixed(4)},${+y1.toFixed(4)},.25,1)` };
}

/* the spring as a CSS linear() easing and its duration, for el.animate() or a transition: exact physics,
   initial velocity included */
export function springEasing(distance, velocity = 0, opts) {
  if (Math.abs(distance) < .5) return { duration: 0, easing: "linear" };
  const f = spring(0, distance, velocity, opts);
  let duration = 0; while (!f(duration).done && duration < 3000) duration += 8;
  const pts = Array.from({ length: 41 }, (_, i) => +(f(duration * i / 40).value / distance).toFixed(4));
  pts[40] = 1;
  return { duration, easing: `linear(${pts.join(",")})` };
}

/* ---------- moving things: raw position (where the finger says) → display (after rubber band, notch) ---------- */

/* one animated body of n axes. pos is the raw position; write(pos, info) renders it (translate only).
   to() starts a spring (or a dissolve under reduced motion) from where it is now, with a velocity. */
function body(n, write) {
  const m = { pos: Array(n).fill(0), anim: null, id: 0 };
  const step = now => {
    const a = m.anim, s = a.step(now - a.t0);
    m.pos = s.pos; write(m.pos, s);
    return s.done || a.until?.(m.pos);
  };
  const loop = () => { m.id = clock.frame(() => {
    if (!m.anim) return;
    if (!step(clock.now())) return loop();
    const d = m.anim.done; m.anim = null; d?.();
  }); };
  m.set = p => { m.stop(); m.pos = p.slice(); write(m.pos, {}); };
  /* stop where it is right now, read from the solver (no layout read), and return that place */
  m.stop = () => { if (m.anim) { step(clock.now()); clock.cancel(m.id); m.anim = null; } return m.pos.slice(); };
  m.to = (target, velocity = [], o = {}, done, until) => {
    m.stop();
    const from = m.pos.slice(), far = target.some((t, i) => Math.abs(t - from[i]) > .5);
    if (!far) { m.pos = target.slice(); write(m.pos, {}); done?.(); return; }
    if (o.duration === 0) { m.pos = target.slice(); write(m.pos, {}); done?.(); return; }
    let stepf;
    if (reduced()) {                                         // a dissolve in place: out 75 ms, move, in 75 ms
      stepf = t => t < 75 ? { pos: from, fade: 1 - t / 75 } : t < 150 ? { pos: target, fade: (t - 75) / 75 } : { pos: target, fade: 1, done: true };
      until = null;
    } else {
      const f = target.map((T, i) => spring(from[i], T, velocity[i] ?? 0, o));
      stepf = t => { const s = f.map(g => g(t)); return { pos: s.map(r => r.value), vel: s.map(r => r.velocity), done: s.every(r => r.done) }; };
    }
    m.anim = { t0: clock.now(), step: stepf, done, until };
    loop();
  };
  return m;
}

/* the pointer: capture on down, 1:1 moves, velocity on up. A drag of more than 6 px is not a click. */
const live = new WeakMap();
function gesture(target, o) {
  let id = null, x0 = 0, y0 = 0, moved = false, tr;
  const down = e => {
    if (id !== null || (e.pointerType === "mouse" && (e.button !== 0 || o.mouse === false))) return;
    if (o.begin?.(e) === false) return;
    id = e.pointerId; x0 = e.clientX; y0 = e.clientY; moved = false;
    tr = tracker(); tr.add(clock.stamp(e), x0, y0);
    try { target.setPointerCapture(id); } catch {}               // synthetic or already-released pointers
    target.setAttribute("data-dragging", "");
    o.start(e);
  };
  const move = e => {
    if (e.pointerId !== id) return;
    const list = e.getCoalescedEvents?.() ?? [];
    for (const c of list.length ? list : [e]) tr.add(clock.stamp(c), c.clientX, c.clientY);
    const dx = e.clientX - x0, dy = e.clientY - y0;
    if (!moved && Math.hypot(dx, dy) > 6) moved = true;
    o.move(dx, dy, e);
  };
  const up = e => {
    if (e.pointerId !== id) return;
    const t = clock.stamp(e), cancel = e.type !== "pointerup";
    if (!cancel) tr.add(t, e.clientX, e.clientY);
    const [vx, vy] = cancel ? [0, 0] : tr.velocity(t);
    id = null; target.removeAttribute("data-dragging");
    try { target.releasePointerCapture(e.pointerId); } catch {}
    o.end(vx, vy, cancel);
    if (moved) setTimeout(() => { moved = false; });             // only the click this release fires is swallowed
  };
  const click = e => { if (moved && e.detail) { e.preventDefault(); e.stopPropagation(); moved = false; } };   // keyboard and el.click() (detail 0) always pass
  const on = [["pointerdown", down], ["pointermove", move], ["pointerup", up], ["pointercancel", up], ["lostpointercapture", up], ["click", click, true]];
  on.forEach(([k, f, c]) => target.addEventListener(k, f, c));
  return { get active() { return id !== null; }, off: () => on.forEach(([k, f, c]) => target.removeEventListener(k, f, c)) };
}

/* transitions off for as long as the runtime moves the element (it would smear every frame) */
const still = el => { if (!el.style.transition.includes("none")) el.style.transition = "none"; };
const setup = (el, cls, axis, touch) => {
  el.classList.add(cls);
  el.dataset.dpAxis = axis;
  if (getComputedStyle(el).touchAction === "auto") el.style.touchAction = touch;   // once, at setup; the CSS file sets it before JS runs
  still(el);
};
const key = (el, map) => { const f = e => { const k = map[e.key]; if (k && k(e) !== false) e.preventDefault(); }; el.addEventListener("keydown", f); return () => el.removeEventListener("keydown", f); };
const ensureFocusable = el => {
  if (!el || el.matches("button,a[href],input,select,textarea,[tabindex]")) return;
  el.tabIndex = 0; if (!el.getAttribute("role")) el.setAttribute("role", "button");
  el.addEventListener("keydown", e => { if ((e.key === "Enter" || e.key === " ") && e.target === el) { e.preventDefault(); el.click(); } });   // like a native button
};
const tween = (from, to, ms, set) => {                         // a small value tween on the same clock (armed states)
  const t0 = clock.now(), e = bezier(.2, 0, 0, 1); let id;
  const go = () => { const k = ms ? clamp((clock.now() - t0) / ms, 0, 1) : 1; set(from + (to - from) * e(k)); if (k < 1) id = clock.frame(go); };
  go();
  return () => clock.cancel(id);
};

/* ---------- sheets and drawers ---------- */

/* a sheet anchored to the bottom (or edge: "top" | "left" | "right") at its full size, moved by translate.
   snaps: visible sizes, as fractions of its own size (≤ 1) or px; the nearest to the projected release wins.
   dismissible adds the closed stop, so a flick closes it from any height. */
export function sheet(el, o = {}) {
  const edge = o.edge ?? "bottom", axis = edge === "bottom" || edge === "top" ? "y" : "x", sign = edge === "bottom" || edge === "right" ? 1 : -1;
  const handle = el$(o.handle, el) ?? el, grabber = el$(o.grabber ?? "[data-grabber]", el), dismissible = o.dismissible ?? true;
  const sp = { ...SPRING.sheet, ...o.spring }, rate = o.rate ?? RATE.quick;
  setup(handle, "dp-sheet", axis, "none"); if (handle !== el) { el.classList.add("dp-sheet"); still(el); }
  let size = 1, stops = [], index = o.start ?? 0, start = 0, gone = false;
  const measure = () => {
    size = (axis === "y" ? el.offsetHeight : el.offsetWidth) || 1;
    const snaps = (o.snaps ?? [.18, .5, 1]).map(s => clamp(size - (s <= 1 ? s * size : s), 0, size)).sort((a, b) => b - a);
    stops = snaps.map((off, i) => ({ off, i }));                   // off: how far it is pushed toward its edge
    if (dismissible) stops.unshift({ off: size, i: -1 });
  };
  const lo = () => 0, hi = () => dismissible ? size : stops[0].off;
  const write = (p, s) => {
    const off = band(p[0], lo(), hi(), size);
    el.style.translate = axis === "y" ? `0 ${off * sign}px` : `${off * sign}px 0`;
    if (s.fade !== undefined) el.style.opacity = s.fade;
    el.style.setProperty("--dp-open", (1 - clamp(off / size, 0, 1)).toFixed(4));
  };
  const m = body(1, write);
  const stopOf = i => stops.find(s => s.i === i) ?? stops.at(-1);
  const go = (i, v = 0, opts) => {
    const s = stopOf(i); index = s.i; el.dataset.snap = s.i;
    gone = false;
    m.to([s.off], [v], { ...sp, ...opts }, () => { if (s.i === -1) { gone = true; o.onClose?.(); } else o.onSnap?.(s.i); });
  };
  measure();
  m.set([stopOf(index).off]); el.dataset.snap = index;
  const g = gesture(handle, {
    mouse: o.mouse,
    begin: e => !(o.ignore && e.target.closest(o.ignore)),
    start: () => { start = m.stop()[0]; measure(); },
    move: (dx, dy) => { m.pos = [start + (axis === "y" ? dy : dx) * sign]; write(m.pos, {}); },
    end: (vx, vy, cancel) => {
      const v = (axis === "y" ? vy : vx) * sign, p = m.pos[0] + (cancel ? 0 : project(v, rate));
      const s = stops.reduce((a, b) => Math.abs(b.off - p) < Math.abs(a.off - p) ? b : a);
      go(s.i, v);
    },
  });
  /* keyboard and buttons: the grabber steps up through the snaps and wraps to the lowest; arrows step; Escape closes */
  const snapIdx = () => stops.filter(s => s.i >= 0).map(s => s.i);
  const stepBy = d => { const ids = snapIdx(), k = ids.indexOf(index); if (k + d < 0) { if (dismissible) go(-1); } else go(ids[Math.min(ids.length - 1, k + d)]); };
  ensureFocusable(grabber);
  if (grabber && !grabber.getAttribute("aria-label")) grabber.setAttribute("aria-label", "Resize sheet");
  const onGrab = e => { if (e.defaultPrevented) return; const ids = snapIdx(); go(index === ids.at(-1) ? ids[0] : ids[ids.indexOf(index) + 1] ?? ids[0]); };
  grabber?.addEventListener("click", onGrab);
  const fwd = axis === "y" ? (sign > 0 ? ["ArrowUp", "ArrowDown"] : ["ArrowDown", "ArrowUp"]) : (sign > 0 ? ["ArrowLeft", "ArrowRight"] : ["ArrowRight", "ArrowLeft"]);
  const offKeys = key(el, { [fwd[0]]: e => e.target === grabber && stepBy(1), [fwd[1]]: e => e.target === grabber && stepBy(-1), Escape: () => dismissible && !gone ? go(-1) : false });
  const ro = globalThis.ResizeObserver && new ResizeObserver(() => { if (g.active || m.anim) return; measure(); m.set([stopOf(index).off]); });
  ro?.observe(el);
  return {
    get index() { return index; }, get offset() { return m.pos[0]; },
    snapTo: (i, opts) => go(i, 0, opts), close: opts => go(-1, 0, opts), open: (i = o.start ?? 0, opts) => go(i, 0, opts),
    destroy() { g.off(); offKeys(); ro?.disconnect(); grabber?.removeEventListener("click", onGrab); m.stop(); },
  };
}

/* ---------- swipe to dismiss: cards, toasts, notifications ---------- */

export function swipe(el, o = {}) {
  const axis = o.axis ?? "x", dir = { both: 0, right: 1, down: 1, end: 1, left: -1, up: -1, start: -1 }[o.direction ?? "both"] ?? o.direction;
  const threshold = o.threshold ?? .5, sp = { ...SPRING.swipe, ...o.spring }, rate = o.rate ?? RATE.quick;
  setup(el, "dp-swipe", axis, axis === "x" ? "pan-y" : "pan-x");   // the page still scrolls the other way
  let size = 1, start = 0, done = false, fade = 1;
  const lo = () => dir === 1 ? 0 : -Infinity, hi = () => dir === -1 ? 0 : Infinity;
  const write = (p, s) => {
    const d = band(p[0], lo(), hi(), size);
    if (s.fade !== undefined) fade = s.fade;
    el.style.translate = axis === "x" ? `${d}px 0` : `0 ${d}px`;
    el.style.opacity = ((1 - clamp(Math.abs(d) / size, 0, 1)) * fade).toFixed(4);   // the opacity follows the distance
  };
  const m = body(1, write);
  const measure = () => { size = (axis === "x" ? el.offsetWidth : el.offsetHeight) || 1; };
  measure();
  const out = (s, v = 0) => {
    if (done) return; done = true; el.setAttribute("data-dismissed", "");
    m.to([s * size * 1.6], [v], sp, finish, p => Math.abs(p[0]) >= size);   // ends as it reaches its own width (opacity 0), still moving
  };
  const finish = () => { el.style.opacity = 0; o.onDismiss?.(Math.sign(m.pos[0]) || 1); };
  const g = gesture(el, {
    mouse: o.mouse,
    begin: e => !done && !(o.ignore && e.target.closest(o.ignore)) && !e.target.closest("button,a,input,textarea,select,[data-dismiss]"),
    start: () => { start = m.stop()[0]; measure(); },
    move: (dx, dy) => { m.pos = [start + (axis === "x" ? dx : dy)]; write(m.pos, {}); },
    end: (vx, vy, cancel) => {
      const v = axis === "x" ? vx : vy, p = m.pos[0] + (cancel ? 0 : project(v, rate)), s = Math.sign(p);
      if (!cancel && Math.abs(p) >= threshold * size && (!dir || s === dir)) out(s, v); else m.to([0], [v], sp);
    },
  });
  const dismiss = (s = dir || 1) => out(s);
  const btn = el.querySelector("[data-dismiss]"), onBtn = () => dismiss();
  btn?.addEventListener("click", onBtn);
  const offKeys = key(el, { Escape: () => dismiss(), Delete: () => dismiss(), Backspace: e => e.target === el ? dismiss() : false });
  return {
    dismiss, reset: () => { done = false; el.removeAttribute("data-dismissed"); fade = 1; m.to([0], [0], sp); },
    destroy() { g.off(); offKeys(); btn?.removeEventListener("click", onBtn); m.stop(); },
  };
}

/* ---------- swipe actions on list rows ---------- */

/* the row holds a [data-content] layer over trays of buttons: [data-actions="end"] (revealed by swiping
   toward the start) and [data-actions="start"]. A short swipe opens the tray; past `threshold` of the width
   the edge-most button arms (a tick of resistance, it grows over the tray) and the release clicks it. */
let openRow = null;
export function swipeActions(row, o = {}) {
  const content = el$(o.content ?? "[data-content]", row) ?? row.firstElementChild, slot = o.slot ?? 76, threshold = o.threshold ?? .55;
  const sp = { ...SPRING.swipe, ...o.spring }, rate = o.rate ?? RATE.quick;
  const trays = { end: row.querySelector('[data-actions="end"]'), start: row.querySelector('[data-actions="start"]') };
  for (const [side, t] of Object.entries(trays)) if (t) { t.dataset.side = side; [...t.children].forEach((b, i, all) => { b.style.setProperty("--i", i); b.style.setProperty("--n", all.length); }); }
  const n = s => trays[s]?.children.length ?? 0, commitOk = s => n(s) && o.commit !== false && trays[s].dataset.commit !== "false";
  setup(row, "dp-row", "x", "pan-y"); still(content);
  let W = 1, start = 0, armed = null, armV = { end: 0, start: 0 }, stopTween = {};
  const sideOf = d => d < 0 ? "end" : d > 0 ? "start" : null;
  /* the tick: within ±w of the threshold, the row moves at .4 of the finger, then catches up (monotonic) */
  const notch = d => {
    const s = sideOf(d); if (!s || !commitOk(s)) return d;
    const T = threshold * W, a = Math.abs(d), w = clamp(.035 * W, 14, 40), u = (a - T) / w;
    return Math.abs(u) >= 1 ? d : Math.sign(d) * (a - .6 * (a - T) * (1 - Math.abs(u)) ** 2);
  };
  const display = p => notch(band(p, n("end") ? -W : 0, n("start") ? W : 0, W));
  const arm = s => {
    if (armed === s) return;
    const prev = armed; armed = s;
    for (const side of ["end", "start"]) {
      const on = side === s; if (!trays[side] || (side !== s && side !== prev)) continue;
      trays[side].toggleAttribute("data-armed", on);
      stopTween[side]?.(); stopTween[side] = tween(armV[side], on ? 1 : 0, on ? 180 : 140, v => { armV[side] = v; trays[side].style.setProperty("--dp-armed", v.toFixed(4)); });
    }
    if (s && o.haptics !== false) try { navigator.vibrate?.(8); } catch {}
  };
  const write = (p, s) => {
    const d = display(p[0]), side = sideOf(d);
    content.style.translate = `${d}px 0`;
    if (s.fade !== undefined) content.style.opacity = s.fade;
    for (const k of ["end", "start"]) trays[k]?.style.setProperty("--dp-reveal", (k === side ? Math.abs(d) : 0).toFixed(2));
    row.toggleAttribute("data-open", Math.abs(d) > .5);
    const T = threshold * W, a = Math.abs(d);
    if (s.live) arm(side && commitOk(side) && (a >= T || (armed === side && a >= T - .02 * W)) ? side : null);
  };
  const m = body(1, write);
  const openAt = s => s === "end" ? -n("end") * slot : n("start") * slot;
  const to = (x, v = 0, done) => { if (x !== 0) { if (openRow && openRow !== api) openRow.close(); openRow = api; } else if (openRow === api) openRow = null; m.to([x], [v], sp, done); };
  const commit = (s, v = 0) => {
    const b = s === "end" ? trays.end.lastElementChild : trays.start.firstElementChild;
    arm(s); if (openRow === api) openRow = null;
    m.to([s === "end" ? -W : W], [v], sp, () => { b.click(); o.onCommit?.(s, b); });
  };
  const measure = () => { W = row.offsetWidth || 1; };
  measure();
  const g = gesture(row, {
    mouse: o.mouse,
    begin: e => !(trays.end?.contains(e.target) || trays.start?.contains(e.target)),
    start: () => { start = m.stop()[0]; measure(); },
    move: dx => { m.pos = [start + dx]; write(m.pos, { live: true }); },
    end: (vx, vy, cancel) => {
      if (!cancel && armed) return commit(armed, vx);
      arm(null);
      const p = m.pos[0] + (cancel ? 0 : project(vx, rate)), xs = [0, ...(n("end") ? [openAt("end")] : []), ...(n("start") ? [openAt("start")] : [])];
      to(xs.reduce((a, b) => Math.abs(b - p) < Math.abs(a - p) ? b : a), vx);
    },
  });
  /* a tap on an open row closes it instead of opening the row */
  const tap = e => { if (Math.abs(m.pos[0]) > .5 && content.contains(e.target)) { e.preventDefault(); e.stopPropagation(); to(0); } };
  row.addEventListener("click", tap, true);
  /* keyboard: Tab into the actions opens their tray, Escape closes it, focus leaving the row closes it */
  const fin = e => { for (const s of ["end", "start"]) if (trays[s]?.contains(e.target)) to(openAt(s)); };
  const fout = e => { if (!row.contains(e.relatedTarget)) to(0); };
  row.addEventListener("focusin", fin); row.addEventListener("focusout", fout);
  const offKeys = key(row, { Escape: () => Math.abs(m.pos[0]) > .5 ? (to(0), content.querySelector("[tabindex],a,button")?.focus?.()) : false });
  const api = {
    open: (s = trays.end ? "end" : "start") => to(openAt(s)), close: () => { arm(null); to(0); }, commit: s => commit(s ?? (trays.end ? "end" : "start")),
    get offset() { return display(m.pos[0]); },
    destroy() { g.off(); offKeys(); row.removeEventListener("click", tap, true); row.removeEventListener("focusin", fin); row.removeEventListener("focusout", fout); m.stop(); },
  };
  return api;
}

/* ---------- pull to refresh ---------- */

/* the content moves with resistance from the first pixel (rubber band over the scroller's height); past
   `threshold` (displayed px) it arms; released armed, it holds at `hold` while onRefresh runs (return a
   promise, or call done()), then springs back. Touch only by default: a mouse drag selects text. */
export function pull(scroller, o = {}) {
  const content = el$(o.content ?? "[data-pull-content]", scroller) ?? scroller.firstElementChild;
  const threshold = o.threshold ?? 72, hold = o.hold ?? threshold * .8, sp = { ...SPRING.sheet, ...o.spring };
  const panDown = globalThis.CSS?.supports?.("touch-action", "pan-down") ?? false;
  scroller.classList.add("dp-pull"); scroller.style.overscrollBehaviorY = "contain"; still(content);
  let dim = 1, start = 0, armed = false, busy = false, top = null;
  const measure = () => { dim = scroller.clientHeight || 1; };
  /* touch-action: at the top, a pull down is ours (pan-down only lets the browser scroll the other way) */
  const ta = () => { const t = scroller.scrollTop <= 0; if (t !== top) { top = t; if (panDown) scroller.style.touchAction = t ? "pan-x pan-down" : "pan-x pan-y"; } };
  const write = (p, s) => {
    const d = rubber(Math.max(0, p[0]), dim);
    content.style.translate = `0 ${d}px`;
    if (s.fade !== undefined) content.style.opacity = s.fade;
    scroller.style.setProperty("--dp-pull", (d / threshold).toFixed(4));
    scroller.style.setProperty("--dp-pull-px", d.toFixed(2));
    if (s.live) { const a = !busy && (d >= threshold || (armed && d >= threshold - 4)); if (a !== armed) { armed = a; scroller.toggleAttribute("data-armed", a); if (a && o.haptics !== false) try { navigator.vibrate?.(8); } catch {} } }
  };
  const m = body(1, write);
  measure(); ta();
  const onScroll = () => {
    ta();
    if (!panDown && scroller.scrollTop < 0) {                   // Safari and Firefox: no pan-down, follow the native overscroll
      const d = -scroller.scrollTop;
      scroller.style.setProperty("--dp-pull", (d / threshold).toFixed(4));
      if (d >= threshold && !busy) refresh({ native: true });
    }
  };
  scroller.addEventListener("scroll", onScroll, { passive: true });
  const g = gesture(scroller, {
    mouse: o.mouse ?? false,
    begin: e => scroller.scrollTop <= 0 && !e.target.closest("button,a,input,textarea,select"),
    start: () => { start = m.stop()[0]; measure(); },
    move: (dx, dy) => { m.pos = [Math.max(0, start + dy)]; write(m.pos, { live: true }); },
    end: (vx, vy) => {
      if (armed && !busy) { armed = false; scroller.removeAttribute("data-armed"); refresh({ v: vy }); }
      else m.to([busy ? unrubber(hold, dim) : 0], [vy], sp);
    },
  });
  const done = () => {
    if (!busy) return; busy = false; scroller.removeAttribute("data-refreshing"); scroller.removeAttribute("aria-busy");
    if (!g.active) m.to([0], [0], sp);
  };
  function refresh({ v = 0, native = false } = {}) {
    if (busy) return; busy = true;
    scroller.setAttribute("data-refreshing", ""); scroller.setAttribute("aria-busy", "true");
    if (!native && scroller.scrollTop <= 0) m.to([unrubber(hold, dim)], [v], sp);
    const r = o.onRefresh?.();
    if (r?.then) r.then(done, done);
  }
  const btn = el$(o.button), onBtn = () => refresh();
  btn?.addEventListener("click", onBtn);
  return { refresh: () => refresh(), done, get busy() { return busy; },
    destroy() { g.off(); scroller.removeEventListener("scroll", onScroll); btn?.removeEventListener("click", onBtn); m.stop(); } };
}

/* ---------- throwable: a floating video, a PiP card, a chat head ---------- */

/* positioned at the top left of `within` (left: 0; top: 0) and moved by translate. On release its position
   plus project(velocity) picks the nearest anchor (the four corners, `inset` px in), and it springs there
   with the throw's velocity. Arrow keys move it corner to corner. */
export function throwable(el, o = {}) {
  const within = el$(o.within) ?? el.offsetParent ?? document.documentElement, inset = o.inset ?? 16;
  const sp = { ...SPRING.throw, ...o.spring }, rate = o.rate ?? RATE.normal;
  setup(el, "dp-throw", "both", "none"); ensureFocusable(el);
  let W = 1, H = 1, w = 0, h = 0, anchors = [], index = o.start ?? 3, start = [0, 0];
  const measure = () => {
    W = within.clientWidth; H = within.clientHeight; w = el.offsetWidth; h = el.offsetHeight;
    anchors = o.anchors ? o.anchors({ W, H, w, h, inset }) : [[inset, inset], [W - w - inset, inset], [inset, H - h - inset], [W - w - inset, H - h - inset]];
  };
  const write = (p, s) => {
    el.style.translate = `${band(p[0], 0, W - w, W)}px ${band(p[1], 0, H - h, H)}px`;
    if (s.fade !== undefined) el.style.opacity = s.fade;
  };
  const m = body(2, write);
  const go = (i, v = [0, 0], opts) => { index = i; el.dataset.anchor = i; m.to(anchors[i], v, { ...sp, ...opts }, () => o.onSettle?.(i)); };
  measure(); m.set(anchors[index]); el.dataset.anchor = index;
  const g = gesture(el, {
    mouse: o.mouse,
    begin: e => !(o.ignore && e.target.closest(o.ignore)),
    start: () => { start = m.stop(); measure(); },
    move: (dx, dy) => { m.pos = [start[0] + dx, start[1] + dy]; write(m.pos, {}); },
    end: (vx, vy, cancel) => {
      const px = m.pos[0] + (cancel ? 0 : project(vx, rate)), py = m.pos[1] + (cancel ? 0 : project(vy, rate));
      let best = 0; anchors.forEach((a, i) => { if (Math.hypot(a[0] - px, a[1] - py) < Math.hypot(anchors[best][0] - px, anchors[best][1] - py)) best = i; });
      go(best, [vx, vy]);
    },
  });
  /* arrows: the nearest anchor in that direction */
  const toward = (ux, uy) => {
    const [x, y] = anchors[index]; let best = -1, bd = Infinity;
    anchors.forEach(([ax, ay], i) => { const dx = ax - x, dy = ay - y, along = dx * ux + dy * uy, across = Math.abs(dx * uy - dy * ux); if (along > 1 && along + 2 * across < bd) { bd = along + 2 * across; best = i; } });
    if (best < 0) return false; go(best);
  };
  const offKeys = key(el, { ArrowLeft: () => toward(-1, 0), ArrowRight: () => toward(1, 0), ArrowUp: () => toward(0, -1), ArrowDown: () => toward(0, 1) });
  const ro = globalThis.ResizeObserver && new ResizeObserver(() => { if (g.active || m.anim) return; measure(); m.set(anchors[index]); });
  ro?.observe(within);
  return { get index() { return index; }, get position() { return m.pos.slice(); }, moveTo: (i, opts) => go(i, [0, 0], opts),
    destroy() { g.off(); offKeys(); ro?.disconnect(); m.stop(); } };
}
