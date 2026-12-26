// resizable-panels.js — split panes that resize like a crafted desktop app: a 1 px line with a 12 px
// hit area, a pointer drag applied once per frame (never once per pointermove), min and max sizes
// solved across the whole group, snap points that ease the edge onto them instead of teleporting,
// sidebars that rubber-band at their minimum and then spring shut to an icon rail (or to nothing)
// once you pull past the threshold, double-click to reset, a keyboard separator (role=separator,
// aria-valuenow, arrows, Home/End, Enter to collapse), sizes that persist, nested horizontal and
// vertical groups, and collapse animations whose content never rewraps. Pair it with
// resizable-panels.css. Zero dependencies.
//
//   import { panels } from "./resizable-panels.js";
//   const layout = panels(document.querySelector(".rp-group"), { id: "workbench" });
//   layout.toggle("sidebar")                    spring shut to its rail, spring open to where it was
//   layout.resize("inspector", 360)             eased; clamped by the group's constraints
//   layout.reset()                              every panel back to its default size
//   layout.sizes                                { sidebar: 240, main: 712, inspector: 300 }
//
// Pure helpers are exported too (solve, snapTo, spring, springEasing, rubber) for layouts whose
// state lives in React, Vue or Svelte. Under prefers-reduced-motion nothing springs or eases; every
// size still changes, and the separator still reports its value.

export const T = { snap: 140, step: 120, intent: 120 };                        // ms: snap catch-up, keyboard step, hover intent (CSS)
export const SPRING = {
  collapse: { response: 380, damping: 0.86 },   // shut and open past the threshold: ~0.5% overshoot, calm
  reset: { response: 420, damping: 1 },         // double-click, reset(), resize(): critically damped
  release: { response: 300, damping: 1 },       // let go inside the rubber band: back to the minimum
};
export const SIZES = { snap: 8, step: 8, bigStep: 40, rubber: 16, give: 10, hysteresis: 8 };   // px
export const OUT = "cubic-bezier(.23,1,.32,1)";

const reduced = () => typeof matchMedia === "function" && matchMedia("(prefers-reduced-motion: reduce)").matches;
const clamp = (v, a, b) => Math.min(b, Math.max(a, v));
const sum = a => a.reduce((s, v) => s + v, 0);

/* ---------- curves ---------- */

/** A cubic-bezier as a function of progress 0..1. */
export function bezier(x1, y1, x2, y2) {
  const B = (a, b, s) => 3 * a * s * (1 - s) ** 2 + 3 * b * s * s * (1 - s) + s ** 3;
  return t => {
    if (t <= 0) return 0; if (t >= 1) return 1;
    let lo = 0, hi = 1; for (let i = 0; i < 28; i++) { const m = (lo + hi) / 2; B(x1, x2, m) < t ? lo = m : hi = m; }
    return B(y1, y2, (lo + hi) / 2);
  };
}
const easeOut = bezier(.23, 1, .32, 1);

/** A damped spring from 0 to 1, as SwiftUI describes one: response (ms, the period it would ring at
 *  undamped) and damping (1 = no overshoot). Returns { at(ms) → value, duration } where duration is
 *  when it has settled within 0.05%. */
export function spring({ response = 380, damping = 0.86 } = {}) {
  const w = 2 * Math.PI / (response / 1000), z = damping;
  const f = z < 1
    ? (t => { const wd = w * Math.sqrt(1 - z * z); return 1 - Math.exp(-z * w * t) * (Math.cos(wd * t) + (z * w / wd) * Math.sin(wd * t)); })
    : (t => 1 - Math.exp(-w * t) * (1 + w * t));
  let duration = 0;
  for (let t = 0; t < 4000; t += 4) if (Math.abs(1 - f(t / 1000)) > 0.0005) duration = t + 4;
  return { at: ms => ms >= duration ? 1 : f(ms / 1000), duration };
}

/** The same spring as a CSS easing, for transitions you write yourself:
 *  `transition: grid-template-columns ${s.duration}ms ${s.easing}`. */
export function springEasing(opts) {
  const s = spring(opts), n = 40, pts = [];
  for (let i = 0; i <= n; i++) pts.push(+s.at(s.duration * i / n).toFixed(4));
  return { duration: s.duration, easing: `linear(${pts.join(", ")})` };
}

/** Rubber band: x px of pull past a limit shows as at most `max` px of give, 1:2 at first. */
export const rubber = (x, max = SIZES.rubber) => x <= 0 ? 0 : max * (1 - 1 / (x * 0.55 / max + 1));

/* ---------- the constraint solver ---------- */

/** Move the divider after panel h by delta px (+ toward the end). items: [{ min, max }], base: the sizes
 *  when the drag started (always solve from the start, never incrementally, so nothing drifts). The
 *  panels on the shrinking side give way nearest first down to their minimums, the growing side takes
 *  it nearest first up to their maximums; the move is whatever both sides allow. */
export function solve(items, base, h, delta) {
  const s = base.slice(), n = s.length; if (!delta) return s;
  const before = [], after = [];
  for (let i = h; i >= 0; i--) before.push(i);
  for (let i = h + 1; i < n; i++) after.push(i);
  const grow = delta > 0 ? before : after, shrink = delta > 0 ? after : before;
  const room = sum(shrink.map(i => Math.max(0, s[i] - items[i].min))), take = sum(grow.map(i => Math.max(0, items[i].max - s[i])));
  const amount = Math.min(Math.abs(delta), room, take);
  let left = amount;
  for (const i of shrink) { const d = Math.min(left, Math.max(0, s[i] - items[i].min)); s[i] -= d; left -= d; }
  left = amount;
  for (const i of grow) { const d = Math.min(left, Math.max(0, items[i].max - s[i])); s[i] += d; left -= d; }
  return s;
}

/** The snap point within `distance` of value, or null. */
export function snapTo(value, points, distance = SIZES.snap) {
  let best = null;
  for (const p of points) if (Math.abs(value - p) <= distance && (best === null || Math.abs(value - p) < Math.abs(value - best))) best = p;
  return best;
}

/* ---------- the layout ---------- */

const num = (v, S) => v == null || v === "" ? null : /%$/.test(String(v).trim()) ? parseFloat(v) / 100 * S : parseFloat(v);
const STYLE = `[data-rp-dragging]{user-select:none;-webkit-user-select:none}
[data-rp-dragging] iframe,[data-rp-dragging] webview,[data-rp-dragging] embed,[data-rp-dragging] object{pointer-events:none}`;
let styled;

/**
 * panels(group, opts) → controller. group: .rp-group with .rp-panel children (handles between them are
 * found, or added). Panel attributes: data-id, data-size ("240" | "30%"), data-min, data-max, data-fill
 * (takes the slack; default: the panel without data-size), data-collapsible, data-collapsed-size
 * (0, or a rail like 52), data-collapse-at (px of pull past min; default halfway to collapsed),
 * data-snaps ("320, 50%"; the default size always snaps), data-label, data-collapsed.
 */
export function panels(group, opts = {}) {
  if (!styled && typeof document !== "undefined") { styled = document.createElement("style"); styled.textContent = STYLE; document.head.prepend(styled); }
  const o = {
    id: group.dataset.persist || null, storage: typeof localStorage !== "undefined" ? localStorage : null,
    snap: SIZES.snap, step: SIZES.step, bigStep: SIZES.bigStep, slow: 1,
    schedule: cb => requestAnimationFrame(cb), now: () => performance.now(),
    onChange: null, onCollapse: null, ...opts,
  };
  const vertical = (o.orientation ?? group.dataset.orientation) === "vertical";
  group.dataset.orientation = vertical ? "vertical" : "horizontal";
  const client = vertical ? "clientY" : "clientX";
  const rtl = () => !vertical && getComputedStyle(group).direction === "rtl";      // the visual order runs right to left

  /* panels and handles, in order */
  const els = [...group.children].filter(c => c.classList.contains("rp-panel"));
  const handles = [];
  for (let i = 0; i < els.length - 1; i++) {
    let hd = els[i].nextElementSibling;
    if (!hd || !hd.classList.contains("rp-handle")) { hd = document.createElement("div"); hd.className = "rp-handle"; els[i].after(hd); }
    handles.push(hd);
  }
  const fillAt = (() => { const f = els.findIndex(e => e.hasAttribute("data-fill")); if (f >= 0) return f; const u = els.findIndex(e => !e.dataset.size); return u >= 0 ? u : els.length - 1; })();
  const P = els.map((el, i) => ({
    el, i, id: el.dataset.id || el.id || `panel-${i}`, fill: i === fillAt,
    spec: el.dataset.size ?? null, pct: /%$/.test(el.dataset.size ?? ""),
    minSpec: el.dataset.min ?? 0, maxSpec: el.dataset.max ?? null,
    collapsible: el.hasAttribute("data-collapsible"), collapsedSize: +(el.dataset.collapsedSize ?? 0),
    atSpec: el.dataset.collapseAt ?? null, snapSpec: (el.dataset.snaps ?? "").split(",").map(s => s.trim()).filter(Boolean),
    label: el.dataset.label || el.getAttribute("aria-label") || el.dataset.id || "panel",
    collapsed: el.hasAttribute("data-collapsed"), frac: 0,
  }));
  const gid = group.id || o.id || "rp" + Math.random().toString(36).slice(2, 7);
  P.forEach(p => {
    if (!p.el.id) p.el.id = `${gid}-${p.id}`;
    p.el.dataset.rpAnchor = p.i < fillAt ? "start" : p.i > fillAt ? "end" : "fill";
  });

  /* measure: the room the panels share (layout px) and the visual/layout scale (zoom, transforms) */
  let S = 0, k = 1;
  const measure = () => {
    const r = group.getBoundingClientRect(), off = vertical ? group.clientHeight : group.clientWidth;
    k = off ? (vertical ? r.height : r.width) / off : 1;
    S = off - sum(handles.map(h => vertical ? h.offsetHeight : h.offsetWidth));
  };
  const minOf = p => num(p.minSpec, S) ?? 0;
  const maxOf = p => p.fill ? Infinity : (num(p.maxSpec, S) ?? Infinity);
  const defOf = p => p.fill ? null : clamp(num(p.spec, S) ?? minOf(p), minOf(p), maxOf(p));
  const atOf = p => num(p.atSpec, S) ?? (minOf(p) - p.collapsedSize) / 2;
  const snapsOf = p => [defOf(p), ...p.snapSpec.map(s => num(s, S))].filter(v => v != null && v >= minOf(p) && v <= maxOf(p));

  /* state: target sizes (where things are going) and shown sizes (what is on screen this frame) */
  let target = [], shown = [], blend = null, drag = null, raf = false, saveTimer = 0, keyTimer = 0;
  const fillSize = s => S - sum(s.filter((_, i) => i !== fillAt));
  const withFill = s => { const c = s.slice(); c[fillAt] = 0; c[fillAt] = fillSize(c); return c; };

  /* restore before the first paint: storage, else the markup */
  measure();
  let saved = null;
  try { saved = o.id && o.storage ? JSON.parse(o.storage.getItem("rp:" + o.id) || "null") : null; } catch {}
  target = withFill(P.map(p => {
    if (p.fill) return 0;
    const v = saved?.sizes?.[p.id];
    if (saved?.collapsed) p.collapsed = saved.collapsed.includes(p.id) && p.collapsible;
    const open = clamp(v != null ? num(v, S) : defOf(p), minOf(p), maxOf(p));
    p.open = open;                                                    // the size it reopens to
    return p.collapsed ? p.collapsedSize : open;
  }));
  P.forEach(p => { if (p.pct) p.frac = (p.collapsed ? p.open : target[p.i]) / S; });
  target = fit(target);
  shown = target.slice();

  /* the group can't be smaller than its minimums: the fill pane gives up to its min, then the other
     panels down to theirs, then collapsible panels close from the end (data-priority: lower closes first) */
  function fit(s) {
    s = withFill(s);
    let deficit = minOf(P[fillAt]) - s[fillAt];
    if (deficit > 0) {
      const order = P.filter(p => !p.fill && !p.collapsed).sort((a, b) => (+(a.el.dataset.priority ?? 0) - +(b.el.dataset.priority ?? 0)) || b.i - a.i);
      for (const p of order) { const d = Math.min(deficit, Math.max(0, s[p.i] - minOf(p))); s[p.i] -= d; deficit -= d; if (deficit <= 0) break; }
      for (const p of order) { if (deficit <= 0) break; if (p.collapsible) { deficit -= s[p.i] - p.collapsedSize; s[p.i] = p.collapsedSize; setCollapsed(p, true, true); p.auto = true; } }
      s = withFill(s);
    }
    /* panels the group closed for lack of room come back, in reverse order, once there's room again */
    for (const p of P.filter(p => p.auto && p.collapsed).sort((a, b) => a.i - b.i)) {
      const need = Math.max(minOf(p), p.open) - p.collapsedSize;
      if (s[fillAt] - minOf(P[fillAt]) < need) break;
      setCollapsed(p, false, true); p.auto = false; s[p.i] = Math.max(minOf(p), p.open); s = withFill(s);
    }
    return s;
  }

  /* render: one write per panel per frame, only when it changed */
  const last = [];
  function render() {
    P.forEach(p => {
      const v = Math.max(0, shown[p.i]);
      if (!p.fill && last[p.i] !== v) { p.el.style.flexBasis = v.toFixed(2) + "px"; last[p.i] = v; }
      if (p.collapsible) {
        const mn = minOf(p), open = clamp((v - p.collapsedSize) / Math.max(1, mn - p.collapsedSize), 0, 1);
        if (p._open !== open) { p.el.style.setProperty("--rp-open", open.toFixed(3)); p._open = open; }
      }
      if (p._min !== minOf(p)) { p._min = minOf(p); p.el.style.setProperty("--rp-min", p._min + "px"); }
    });
  }
  /* the separator, for keyboards and screen readers: its value is the primary panel's share of the group */
  const primary = h => { const a = P[h], b = P[h + 1]; return a.fill ? b : b.fill ? a : a; };
  function aria() {
    handles.forEach((hd, h) => {
      const p = primary(h), pct = v => String(Math.round(clamp(v / S * 100, 0, 100)));
      hd.setAttribute("aria-valuenow", pct(target[p.i]));
      hd.setAttribute("aria-valuemin", pct(p.collapsible ? p.collapsedSize : minOf(p)));
      hd.setAttribute("aria-valuemax", pct(Math.min(maxOf(p), target[p.i] + target[fillAt] - minOf(P[fillAt]))));
      hd.setAttribute("aria-valuetext", p.collapsed ? `${p.label} collapsed` : `${p.label} ${Math.round(target[p.i])} pixels`);
      const toEnd = solve(items(), target, h, 1), toStart = solve(items(), target, h, -1);
      const stuckEnd = toEnd[h] === target[h] && !(P[h + 1].collapsible && !P[h + 1].collapsed), stuckStart = toStart[h] === target[h] && !(P[h].collapsible && !P[h].collapsed);
      const lim = stuckEnd && stuckStart ? "both" : stuckEnd ? "end" : stuckStart ? "start" : "";
      lim ? hd.dataset.rpLimit = lim : delete hd.dataset.rpLimit;
    });
  }
  const items = () => P.map(p => ({ min: p.collapsed ? p.collapsedSize : minOf(p), max: p.collapsed ? p.collapsedSize : maxOf(p) }));

  function setCollapsed(p, on, quiet) {
    if (p.collapsed === on) return;
    p.collapsed = on;
    on ? p.el.setAttribute("data-rp-collapsed", "") : p.el.removeAttribute("data-rp-collapsed");
    /* focus inside a panel that is closing moves to its divider, never to <body> */
    if (on && p.collapsedSize === 0 && p.el.contains(document.activeElement)) handles[p.i < fillAt ? p.i : p.i - 1]?.focus({ preventScroll: true });
    if (!on) p.el.inert = false;
    if (!quiet) p.auto = false;
    if (!quiet) o.onCollapse?.(p.id, on);
  }
  /* collapsed-to-nothing panels leave the tab order once they're shut */
  const settleInert = () => P.forEach(p => { p.el.inert = p.collapsed && p.collapsedSize === 0 && !blend; });

  /* start a blend from what's on screen toward the target: a spring, or a short ease-out */
  function animate(curve) {
    if (reduced()) { blend = null; shown = target.slice(); settleInert(); return; }
    const slow = o.slow;
    blend = curve === "snap" || curve === "step"
      ? { from: shown.slice(), start: o.now(), dur: T[curve] * slow, at: t => easeOut(t / (T[curve] * slow)) }
      : (() => { const sp = spring({ ...SPRING[curve], response: SPRING[curve].response * slow }); return { from: shown.slice(), start: o.now(), dur: sp.duration, at: sp.at }; })();
  }
  function tick() {
    raf = false;
    const now = o.now();
    if (drag && drag.pending != null) { dragTo(drag.pending); drag.pending = null; }
    if (blend) {
      const e = now - blend.start;
      if (e >= blend.dur) { blend = null; shown = target.slice(); settleInert(); }
      else { const u = blend.at(e); shown = target.map((v, i) => blend.from[i] + (v - blend.from[i]) * u); }
    } else shown = target.slice();
    shown = withFill(shown);
    render();
    if (blend) frame();
  }
  const frame = () => { if (!raf) { raf = true; o.schedule(tick); } };

  /* ---------- dragging ---------- */
  function dragTo(pos) {
    const d = drag, delta = d.dir * (pos - d.start) / k, h = d.h, amount = Math.abs(delta), sign = Math.sign(delta);
    const it = d.items.map(x => ({ ...x })), base = d.base;
    const gi = delta > 0 ? h : h + 1, si = delta > 0 ? h + 1 : h;   // nearest growing / shrinking panel
    const g = P[gi], sh = P[si];
    let move = delta, shut = null, opened = null, give = false, band = null;
    if (amount && g.collapsible && d.was[gi]) {                     // pulling a collapsed panel open
      if (amount >= atOf(g) - (d.opened === gi ? SIZES.hysteresis : 0)) {
        it[gi] = { min: minOf(g), max: maxOf(g) }; move = sign * Math.max(amount, minOf(g) - g.collapsedSize); opened = gi;
      } else { move = sign * rubber(amount, SIZES.give); give = true; }
    } else if (amount && sh.collapsible && !d.was[si]) {             // pushing an open one shut
      const over = minOf(sh) - (base[si] - amount);
      if (over > 0) {
        if (over >= atOf(sh) - (d.shut === si ? SIZES.hysteresis : 0)) {
          it[si] = { min: sh.collapsedSize, max: sh.collapsedSize }; move = sign * (base[si] - sh.collapsedSize); shut = si;
        } else {                                                    // the band: a little give, then it lets go
          it[si] = { min: minOf(sh) - SIZES.rubber, max: maxOf(sh) }; move = sign * (base[si] - minOf(sh) + rubber(over));
          band = sign * (base[si] - minOf(sh));
        }
      }
    }
    let s = solve(it, base, h, move);
    /* snap: the primary panel eases onto a snap point within reach and holds there */
    let snapped = null;
    const p = primary(h);
    if (shut == null && band == null && !give && !(d.was[p.i] && opened !== p.i)) {
      const pt = snapTo(s[p.i], snapsOf(p), o.snap);
      if (pt != null) {
        const t2 = solve(it, base, h, p.i <= h ? pt - base[p.i] : base[p.i] - pt);
        if (Math.abs(t2[p.i] - pt) < .5) { s = t2; snapped = pt; }
      }
    }
    /* at a hard limit the cursor turns one-way, as a native split view's does */
    const moved = sum(s.slice(0, h + 1)) - sum(base.slice(0, h + 1));
    const limit = shut == null && band == null && !give && opened == null && snapped == null && amount - Math.abs(moved) > 1 ? (delta > 0 ? "-end" : "-start") : "";
    document.documentElement.dataset.rpDragging = (vertical ? "row" : "col") + limit;
    /* discontinuities spring or ease; everything else follows the pointer 1:1 */
    if (shut !== d.shut || opened !== d.opened) {
      if (d.shut != null && shut == null) setCollapsed(P[d.shut], false);
      if (shut != null) setCollapsed(P[shut], true);
      if (d.opened != null && opened == null) setCollapsed(P[d.opened], true);
      if (opened != null) setCollapsed(P[opened], false);
      target = withFill(s); animate("collapse");
    } else if (snapped !== d.snapped) { target = withFill(s); animate("snap"); }
    else target = withFill(s);
    Object.assign(d, { shut, opened, snapped, give, band, it });
    snapped != null ? handles[h].dataset.rpSnapped = "" : delete handles[h].dataset.rpSnapped;
  }

  function down(e) {
    if (e.button !== 0 || drag) return;
    const h = handles.indexOf(e.currentTarget);
    e.preventDefault();
    try { e.currentTarget.setPointerCapture(e.pointerId); } catch {}
    measure();
    if (blend) { target = shown.slice(); blend = null; }           // grab it where it is, mid-animation
    drag = { h, dir: rtl() ? -1 : 1, start: e[client], base: target.slice(), items: items(), was: P.map(p => p.collapsed), shut: null, opened: null, snapped: null, rubber: false, pending: null, id: e.pointerId };
    e.currentTarget.dataset.rpActive = "";
    document.documentElement.dataset.rpDragging = vertical ? "row" : "col";
    addEventListener("pointermove", move); addEventListener("pointerup", up); addEventListener("pointercancel", up); addEventListener("keydown", esc, true);
  }
  function move(e) { if (!drag || e.pointerId !== drag.id) return; drag.pending = e[client]; frame(); }   // stored; applied on the next frame
  function end() {
    removeEventListener("pointermove", move); removeEventListener("pointerup", up); removeEventListener("pointercancel", up); removeEventListener("keydown", esc, true);
    delete handles[drag.h].dataset.rpActive; delete handles[drag.h].dataset.rpSnapped;
    delete document.documentElement.dataset.rpDragging;
  }
  function up(e) {
    if (!drag || (e.pointerId != null && e.pointerId !== drag.id)) return;
    if (drag.pending != null) { dragTo(drag.pending); drag.pending = null; }
    const d = drag; end(); drag = null;
    if (d.band != null) { target = withFill(solve(d.it, d.base, d.h, d.band)); animate("release"); }   // let go in the band: back to the minimum
    else if (d.give) { target = d.base.slice(); animate("release"); }                                  // not far enough to open: stays shut
    commit(); frame();
  }
  function esc(e) {
    if (e.key !== "Escape" || !drag) return;
    e.preventDefault(); e.stopPropagation();
    const was = drag; end(); drag = null;
    P.forEach((p, i) => setCollapsed(p, was.was[i]));
    target = was.base.slice(); animate("reset"); frame();
  }

  /* ---------- keyboard, double-click, programmatic ---------- */
  function key(e) {
    const h = handles.indexOf(e.currentTarget), p = primary(h), flip = rtl();
    const fwd = vertical ? "ArrowDown" : flip ? "ArrowLeft" : "ArrowRight", back = vertical ? "ArrowUp" : flip ? "ArrowRight" : "ArrowLeft";
    let step = 0;
    if (e.key === fwd || e.key === back) step = (e.key === fwd ? 1 : -1) * (e.shiftKey ? o.bigStep : o.step);
    else if (e.key === "Home" || e.key === "End") {
      const toward = (e.key === "End") === (p.i <= h) ? maxOf(p) : minOf(p);   // End: the primary panel's far edge
      step = p.i <= h ? toward - target[p.i] : target[p.i] - toward;
      if (!isFinite(step)) step = (p.i <= h ? 1 : -1) * (e.key === "End" ? 1 : -1) * S;
    } else if (e.key === "Enter") { e.preventDefault(); p.collapsible ? toggle(p.id) : reset(p.id); return; }
    else return;
    e.preventDefault();
    if (p.collapsed) { if ((p.i <= h) === step > 0) expand(p.id); return; }
    const s = solve(items(), target, h, step);
    target = withFill(s); animate("step"); frame();
    clearTimeout(keyTimer); keyTimer = setTimeout(commit, 300); aria();
  }
  function dbl(e) { const h = handles.indexOf(e.currentTarget), p = primary(h); reset(p.id); }

  const byId = id => P.find(p => p.id === id) || (() => { throw new Error(`resizable-panels: no panel "${id}"`); })();
  /* move one panel to v px, taking the room from (or giving it to) the fill pane first, then the rest */
  function place(p, v) {
    if (p.fill) return;
    const h = p.i < fillAt ? p.i : p.i - 1;                     // the handle on the fill pane's side
    const delta = p.i < fillAt ? v - target[p.i] : target[p.i] - v;
    target = withFill(solve(items(), target, h, delta));
  }
  function resize(id, v, { animate: a = true } = {}) {
    const p = byId(id); measure();
    if (p.collapsed) setCollapsed(p, false);
    place(p, clamp(v, minOf(p), maxOf(p))); p.open = target[p.i];
    a ? animate("reset") : (blend = null, shown = target.slice()); frame(); commit();
  }
  function collapse(id) {
    const p = byId(id); if (!p.collapsible || p.collapsed) return;
    measure(); p.open = target[p.i];
    const it = items(); setCollapsed(p, true); it[p.i] = { min: p.collapsedSize, max: p.collapsedSize };
    const h = p.i < fillAt ? p.i : p.i - 1, delta = p.i < fillAt ? p.collapsedSize - target[p.i] : target[p.i] - p.collapsedSize;
    target = withFill(solve(it, target, h, delta)); target[p.i] = p.collapsedSize; target = withFill(target);
    animate("collapse"); frame(); commit();
  }
  function expand(id, to) {
    const p = byId(id); if (!p.collapsed) return;
    measure(); setCollapsed(p, false);
    const v = clamp(to ?? p.open ?? defOf(p), minOf(p), maxOf(p));
    target[p.i] = p.collapsedSize; place(p, v);
    animate("collapse"); frame(); commit();
  }
  const toggle = id => byId(id).collapsed ? expand(id) : collapse(id);
  function reset(id) {
    measure();
    for (const p of id ? [byId(id)] : P) {
      if (p.fill) continue;
      if (p.collapsed && !p.el.hasAttribute("data-collapsed")) setCollapsed(p, false);
      if (!p.collapsed) { place(p, defOf(p)); p.open = target[p.i]; }
    }
    animate("reset"); frame(); commit();
  }

  /* ---------- persistence and change ---------- */
  function commit() {
    P.forEach(p => { if (!p.collapsed && !p.fill) p.open = target[p.i]; if (p.pct && !p.collapsed) p.frac = target[p.i] / S; });
    aria();
    const sizes = api.sizes;
    if (o.id && o.storage) {
      clearTimeout(saveTimer);
      saveTimer = setTimeout(() => { try {
        o.storage.setItem("rp:" + o.id, JSON.stringify({ v: 1,
          sizes: Object.fromEntries(P.filter(p => !p.fill).map(p => [p.id, p.pct ? +(p.open / S * 100).toFixed(3) + "%" : Math.round(p.open)])),
          collapsed: P.filter(p => p.collapsed).map(p => p.id) }));
      } catch {} }, 0);
    }
    o.onChange?.(sizes, { final: true });
  }

  /* the container changed size (window, or the outer group of a nested split): proportional panels keep
     their share, fixed ones their pixels, the fill pane takes the difference */
  let lastS = S;
  const ro = typeof ResizeObserver !== "undefined" ? new ResizeObserver(() => {
    if (drag) return;                                               // the group being dragged keeps its own size
    measure(); if (Math.abs(S - lastS) < .5) return; lastS = S;
    target = fit(P.map((p, i) => p.fill ? 0 : p.collapsed ? p.collapsedSize : p.pct ? clamp(p.frac * S, minOf(p), maxOf(p)) : target[i]));
    blend = null; shown = target.slice(); render(); aria();
  }) : null;
  ro?.observe(group);

  /* wire the separators */
  handles.forEach((hd, h) => {
    const p = primary(h);
    hd.setAttribute("role", "separator");
    hd.tabIndex = 0;
    hd.setAttribute("aria-orientation", vertical ? "horizontal" : "vertical");
    hd.setAttribute("aria-controls", p.el.id);
    if (!hd.hasAttribute("aria-label")) hd.setAttribute("aria-label", `Resize ${p.label}`);
    hd.addEventListener("pointerdown", down);
    hd.addEventListener("dblclick", dbl);
    hd.addEventListener("keydown", key);
  });
  P.forEach(p => { if (p.collapsed) { p.el.setAttribute("data-rp-collapsed", ""); if (p.collapsedSize === 0) p.el.inert = true; } });
  render(); aria();

  const api = {
    get sizes() { return Object.fromEntries(P.map(p => [p.id, Math.round(target[p.i] * 100) / 100])); },
    get collapsed() { return P.filter(p => p.collapsed).map(p => p.id); },
    get dragging() { return !!drag; },
    resize, collapse, expand, toggle, reset,
    /* run the pending frame now (tests, recorded demos that drive their own clock) */
    flush: tick,
    destroy() {
      ro?.disconnect(); if (drag) { end(); drag = null; }
      handles.forEach(hd => { hd.removeEventListener("pointerdown", down); hd.removeEventListener("dblclick", dbl); hd.removeEventListener("keydown", key); });
    },
    group, panels: P, handles,
  };
  return api;
}

/** Every .rp-group under root, outer groups first, so nested groups measure their final container. */
export function panelsAll(root = document, opts = {}) {
  return [...root.querySelectorAll(".rp-group")].map(g => panels(g, { ...opts, id: g.dataset.persist || (opts.id ? `${opts.id}:${g.id}` : null) }));
}
