// marquee-select.js — marquee (lasso, rubber-band) selection for grids, file lists and canvases that
// feels like a desktop app: a drag from empty space draws a box with a soft fill once the pointer has
// moved 4 px, items light up live as the box touches them (or only when it holds them whole, with
// Alt) and let go again when it shrinks off them, the view scrolls by itself near its edges at a
// speed set by how deep the pointer is (and keeps scrolling while the pointer holds still), Shift
// adds to the selection and Cmd/Ctrl flips it, Escape puts it back, a count chip rides beside the
// pointer, and the keyboard does all of it too (arrows, Shift+arrows, Space, Cmd/Ctrl+A, Escape).
// Item rects are read once when the drag starts and kept in a sorted index, so a move costs a binary
// search and the items that changed, never a getBoundingClientRect per item. Virtualized lists pass
// their geometry (rectOf) instead of DOM nodes. Pair it with marquee-select.css. Zero dependencies.
//
//   import { marquee } from "./marquee-select.js";
//   const m = marquee(grid, { items: ".tile", bar: document.querySelector(".ms-bar"),
//     onChange: (selected, { phase }) => store.setSelection([...selected]) });
//   m.selected                                  a Set of keys (data-key, or key(el))
//   m.set(["a", "b"]) · m.all() · m.clear()     the same selection from your own code
//
//   marquee(list, { count: rows.length, rectOf: i => ({ x: 0, y: i * 36, w: 640, h: 36 }),
//     keyOf: i => rows[i].id, scroller: list })             virtualized: geometry, not nodes
//
// Every behaviour is also its own export (hit, index, gridRects, speed, edgeZone, autoscroll, roll,
// announce) for selection whose state lives in React, Vue or Svelte. clock: "manual" stops the
// runtime's own frame loop; call step(ms) to advance it (tests and recordings). Under
// prefers-reduced-motion the box, chip and bar appear and leave without fading or sliding, and
// selected items change at once; the box itself and autoscroll still work, because they are the
// pointer, not decoration.

export const EASE = "cubic-bezier(.65,0,.25,1)", OUT = "cubic-bezier(.2,0,0,1)", IN = "cubic-bezier(.4,0,1,1)", SOFT = "cubic-bezier(.23,1,.32,1)";
export const T = { box: 120, boxOut: 160, chip: 120, chipOut: 120, bar: 240, barOut: 160, roll: 220, settle: 400, longPress: 450 };
/* the edge band: up to 56 px deep (15% of a small view, never under 24 px); speed rises with the
   square of depth from 40 px/s where the band begins to 600 px/s at the edge, then linearly to
   2400 px/s 200 px past it; it eases in over 200 ms so a pointer crossing the band doesn't make the
   view lurch */
export const EDGE = { zone: 56, min: 24, share: .15, floor: 40, speed: 600, max: 2400, outside: 200, ramp: 200 };
export const THRESHOLD = 4;

const reduced = () => typeof matchMedia === "function" && matchMedia("(prefers-reduced-motion: reduce)").matches;
const clamp = (v, a, b) => Math.min(b, Math.max(a, v));
const mac = typeof navigator !== "undefined" && /Mac|iPhone|iPad|iPod/.test(navigator.userAgentData?.platform ?? navigator.platform ?? "");
/* Cmd on a Mac, Ctrl elsewhere: Ctrl-click on a Mac is the context menu */
export const modKey = e => mac ? e.metaKey : e.ctrlKey;
const CONTROLS = "a[href],button,input,select,textarea,label,summary,[contenteditable=''],[contenteditable='true'],[role=button],[role=checkbox],[role=switch],[role=slider],[role=menuitem],[data-ms-stop]";
const STYLE = `.ms-sr{position:absolute;width:1px;height:1px;overflow:hidden;clip-path:inset(50%);white-space:nowrap}
.ms-box,.ms-chip{position:absolute;left:0;top:0;pointer-events:none}`;
let styled;
function css() {
  if (styled || typeof document === "undefined") return;
  styled = document.createElement("style"); styled.textContent = STYLE; document.head.prepend(styled);
}

/* one polite live region for the whole page */
let live;
export function announce(text) {
  if (typeof document === "undefined") return;
  if (!live) { css(); live = document.createElement("div"); live.className = "ms-sr"; live.setAttribute("aria-live", "polite"); live.setAttribute("role", "status"); document.body.append(live); }
  live.textContent = ""; setTimeout(() => live.textContent = text, 60);
}

/* ---------- geometry ---------- */
/* does the box take the item? "intersect" (any overlap, the default, as in Finder and Figma) or
   "contain" (the whole item inside the box, what Alt asks for). Rects are { x, y, w, h } */
export function hit(r, b, mode = "intersect") {
  if (mode === "contain") return r.x >= b.x && r.y >= b.y && r.x + r.w <= b.x + b.w && r.y + r.h <= b.y + b.h;
  return r.x < b.x + b.w && r.x + r.w > b.x && r.y < b.y + b.h && r.y + r.h > b.y;
}
/* a sorted index over item rects, built once per drag: query(box, mode) binary-searches the rows the
   box spans and tests only those, so 10,000 items cost the same per move as 100 */
export function index(rects) {
  const n = rects.length;
  let sorted = true, maxH = 0;
  for (let i = 0; i < n; i++) { if (i && rects[i].y < rects[i - 1].y) sorted = false; if (rects[i].h > maxH) maxH = rects[i].h; }
  const order = sorted ? null : Array.from({ length: n }, (_, i) => i).sort((a, b) => rects[a].y - rects[b].y);
  const at = j => order ? order[j] : j;
  const top = j => rects[at(j)].y;
  return {
    size: n,
    query(b, mode = "intersect") {
      const out = [], from = b.y - maxH;
      let lo = 0, hi = n;
      while (lo < hi) { const m = (lo + hi) >> 1; top(m) < from ? lo = m + 1 : hi = m; }
      for (let j = lo; j < n && top(j) < b.y + b.h; j++) { const i = at(j); if (hit(rects[i], b, mode)) out.push(i); }
      return out;
    },
  };
}
/* the rects of a uniform grid (or a list: columns 1), for virtualized views that never render most items */
export function gridRects({ columns = 1, width, height, gap = 0, gapX = gap, gapY = gap, x = 0, y = 0 }) {
  return i => ({ x: x + (i % columns) * (width + gapX), y: y + Math.floor(i / columns) * (height + gapY), w: width, h: height });
}
/* how deep into the edge band the pointer is decides the speed (px/s): d is the pointer's distance
   from the edge, inside the view positive, outside negative */
export function speed(d, zone, o = EDGE) {
  if (d >= zone) return 0;
  if (d >= 0) { const p = 1 - d / zone; return o.floor + (o.speed - o.floor) * p * p; }
  return o.speed + (o.max - o.speed) * Math.min(1, -d / o.outside);
}
export const edgeZone = (size, o = EDGE) => clamp(size * o.share, o.min, o.zone);

/* ---------- the scroller: where the box lives and what autoscroll moves ---------- */
const docScroller = el => el === document.scrollingElement || el === document.documentElement || el === document.body;
function scrollParentOf(el) {
  for (let n = el; n && n.nodeType === 1; n = n.parentElement) {
    if (docScroller(n)) break;
    const s = getComputedStyle(n);
    if (/(auto|scroll|overlay)/.test(s.overflowY) && n.scrollHeight > n.clientHeight + 1 || /(auto|scroll|overlay)/.test(s.overflowX) && n.scrollWidth > n.clientWidth + 1) return n;
  }
  return document.scrollingElement;
}
/* the visible box of the scroller in client px, and k: client px per layout px (CSS zoom or a scale
   around the view; rects are client px, styles and scroll offsets are layout px) */
function viewOf(sc) {
  if (docScroller(sc)) return { left: 0, top: 0, width: document.documentElement.clientWidth, height: document.documentElement.clientHeight, k: 1, sx: scrollX, sy: scrollY };
  const r = sc.getBoundingClientRect(), k = sc.offsetWidth ? r.width / sc.offsetWidth : 1;
  return { left: r.left + sc.clientLeft * k, top: r.top + sc.clientTop * k, width: sc.clientWidth * k, height: sc.clientHeight * k, k, sx: sc.scrollLeft, sy: sc.scrollTop };
}
const scrollBy = (sc, dx, dy) => { if (docScroller(sc)) scrollTo(scrollX + dx, scrollY + dy); else { sc.scrollLeft += dx; sc.scrollTop += dy; } };
const extent = sc => docScroller(sc) ? { w: document.documentElement.scrollWidth, h: document.documentElement.scrollHeight }
  : { w: sc.scrollWidth, h: sc.scrollHeight };

/* autoscroll on its own frame loop: it runs while the pointer holds still in the band, which a
   pointermove handler never does. step(dt, pointer) returns how far it scrolled */
export function autoscroll(sc, o = {}) {
  const cfg = { ...EDGE, ...o };
  let since = 0, rx = 0, ry = 0;
  return {
    step(dt, { x, y }, view = viewOf(sc), armed = { top: true, bottom: true, left: true, right: true }) {
      const zx = edgeZone(view.width, cfg), zy = edgeZone(view.height, cfg);
      const vy = (armed.bottom ? speed(view.top + view.height - y, zy, cfg) : 0) - (armed.top ? speed(y - view.top, zy, cfg) : 0);
      const vx = (armed.right ? speed(view.left + view.width - x, zx, cfg) : 0) - (armed.left ? speed(x - view.left, zx, cfg) : 0);
      if (!vx && !vy) { since = 0; rx = ry = 0; return { dx: 0, dy: 0, active: false }; }
      since += dt; const u = Math.min(1, since / cfg.ramp), ramp = u * u * (3 - 2 * u);
      const k = view.k || 1, e = extent(sc), cw = view.width / k, ch = view.height / k;
      rx += vx * ramp * dt / 1000 / k; ry += vy * ramp * dt / 1000 / k;            // speeds are screen px/s
      /* move in whole device pixels and carry the rest: at 40 px/s a whole-px step would land every
         third frame and read as a stutter; browsers keep fractional scroll offsets at device pixels */
      const unit = 1 / ((typeof devicePixelRatio === "number" && devicePixelRatio > 0 ? devicePixelRatio : 1) * k);
      const qx = Math.trunc(rx / unit) * unit, qy = Math.trunc(ry / unit) * unit;
      rx -= qx; ry -= qy;
      const dx = clamp(qx, -view.sx, Math.max(0, e.w - cw - view.sx)), dy = clamp(qy, -view.sy, Math.max(0, e.h - ch - view.sy));
      if (dx || dy) scrollBy(sc, dx, dy);
      return { dx, dy, active: true };
    },
    reset() { since = 0; rx = ry = 0; },
  };
}

/* ---------- a count that rolls (the bulk bar's), the small version of text-motion's roll ---------- */
export function roll(el, value, { duration = T.roll } = {}) {
  const text = String(value), cur = el.querySelector(".ms-roll:last-child");
  if (cur?.textContent === text) return [];
  const prev = +(cur?.textContent ?? 0), up = +value >= prev;
  el.querySelectorAll(".ms-roll").forEach(n => n !== cur && n.remove());
  const n = Object.assign(document.createElement("span"), { className: "ms-roll", textContent: text });
  el.append(n);
  if (!cur || reduced() || duration === 0) { cur?.remove(); return []; }
  const k = el.offsetWidth ? el.getBoundingClientRect().width / el.offsetWidth : 1, w0 = cur.getBoundingClientRect().width / k, w1 = n.getBoundingClientRect().width / k;
  const a = [
    cur.animate([{ transform: "none", opacity: 1 }, { transform: `translateY(${up ? -100 : 100}%)`, opacity: 0 }], { duration, easing: EASE, fill: "forwards" }),
    n.animate([{ transform: `translateY(${up ? 100 : -100}%)`, opacity: 0 }, { transform: "none", opacity: 1 }], { duration, easing: EASE }),
    el.animate([{ width: w0 + "px" }, { width: w1 + "px" }], { duration, easing: EASE }),
  ];
  a[0].onfinish = () => cur.remove();
  return a;
}

/* ---------- the marquee ---------- */
export function marquee(container, opts = {}) {
  css();
  const o = {
    items: "[data-key]", key: el => el.dataset.key, mode: "intersect", threshold: THRESHOLD, chip: true, keyboard: true, click: true,
    touch: false, autoscroll: {}, clock: "raf", say: n => n ? `${n} selected` : "Selection cleared", ...opts,
  };
  const virtual = typeof o.count === "number" || typeof o.count === "function";
  const count = () => typeof o.count === "function" ? o.count() : o.count;
  const keyOfIndex = o.keyOf ?? (i => String(i));
  const sc = o.scroller === null ? null : o.scroller ?? scrollParentOf(container);
  const host = sc && !docScroller(sc) ? sc : sc ? document.body : container;     // the box lives in the scrolled content
  const frame = o.frame ?? (host === document.body ? document.body : host.parentElement ?? host);
  for (const el of new Set([host, frame])) if (el !== document.body && getComputedStyle(el).position === "static") el.style.position = "relative";
  const auto = sc && o.autoscroll !== false ? autoscroll(sc, o.autoscroll) : null;

  const sel = new Set();
  let anchor = null, lead = null, rangeBase = new Set();
  let drag = null, pending = null, raf = 0, last = 0, settle, barShown = false, destroyed = false;

  /* items: DOM nodes in reading order, or indexes into the virtual geometry */
  const nodes = () => [...container.querySelectorAll(o.items)];
  const keyOf = el => String(o.key(el));
  const order = () => virtual ? Array.from({ length: count() }, (_, i) => keyOfIndex(i)) : nodes().map(keyOf);
  const nodeFor = k => container.querySelector(`${o.items}[data-key="${CSS.escape(k)}"]`) ?? (virtual ? null : nodes().find(el => keyOf(el) === k));
  const paint = el => {
    const k = keyOf(el), on = sel.has(k);
    el.toggleAttribute("data-selected", on); el.setAttribute("aria-selected", String(on));
    el.toggleAttribute("data-lead", lead != null && k === lead);                // where the keyboard is: style it with :focus-visible
    if (o.keyboard) el.tabIndex = k === (lead ?? firstKey()) ? 0 : -1;
  };
  const firstKey = () => virtual ? (count() ? keyOfIndex(0) : null) : (() => { const f = container.querySelector(o.items); return f ? keyOf(f) : null; })();
  const repaint = keys => { for (const k of keys) { const el = drag?.els?.get(k) ?? nodeFor(k); if (el) paint(el); } };
  const paintAll = () => (virtual ? [...container.querySelectorAll(o.items)] : nodes()).forEach(paint);

  /* virtualized lists render rows as they scroll in: paint them as they arrive */
  const mo = virtual && typeof MutationObserver === "function" ? new MutationObserver(list => {
    for (const m of list) for (const n of m.addedNodes) if (n.nodeType === 1) { if (n.matches(o.items)) paint(n); n.querySelectorAll?.(o.items).forEach(paint); }
  }) : null;
  mo?.observe(container, { childList: true, subtree: true });

  /* ---------- the bulk bar and its rolling count ---------- */
  const bar = o.bar ?? null;
  const showBar = on => {
    if (!bar) return [];
    const n = bar.querySelector(".ms-count"); if (n && sel.size) roll(n, sel.size);
    if (on === barShown) return [];
    barShown = on; bar._ms?.forEach(a => a.cancel());
    const from = getComputedStyle(bar).opacity;
    if (on) { bar.hidden = false; bar.inert = false; } else bar.inert = true;
    Object.assign(bar.style, { opacity: on ? 1 : 0, transform: on ? "none" : "translateY(24px)" });
    bar._ms = reduced() ? [bar.animate([{ opacity: from }, { opacity: on ? 1 : 0 }], { duration: 1 })]
      : [bar.animate(on ? [{ opacity: from, transform: "translateY(24px)" }, { opacity: 1, transform: "none" }]
        : [{ opacity: from, transform: "none" }, { opacity: 0, transform: "translateY(24px)" }], { duration: on ? T.bar : T.barOut, easing: on ? OUT : IN })];
    bar._ms[0].onfinish = () => { if (!barShown) bar.hidden = true; };
    return bar._ms;
  };
  if (bar) { bar.hidden = true; bar.style.opacity = 0; }

  const changed = (phase, added = [], removed = []) => {
    if (phase !== "drag") {
      showBar(sel.size > 0);
      clearTimeout(settle); settle = setTimeout(() => announce(o.say(sel.size, phase)), phase === "all" ? 60 : T.settle);   // once it settles, not per frame
    }
    o.onChange?.(sel, { phase, added, removed });
  };
  /* replace the whole selection; returns what changed */
  const assign = (next, phase) => {
    const added = [], removed = [];
    for (const k of sel) if (!next.has(k)) removed.push(k);
    for (const k of next) if (!sel.has(k)) added.push(k);
    for (const k of removed) sel.delete(k);
    for (const k of added) sel.add(k);
    repaint(added); repaint(removed);
    if (added.length || removed.length || phase !== "drag") changed(phase, added, removed);
    return { added, removed };
  };

  /* ---------- measuring: once per drag (or key press), in the scroller's content px ---------- */
  function measure() {
    const v = sc ? viewOf(sc) : (() => { const r = container.getBoundingClientRect(), k = container.offsetWidth ? r.width / container.offsetWidth : 1; return { left: r.left + container.clientLeft * k, top: r.top + container.clientTop * k, width: container.clientWidth * k, height: container.clientHeight * k, k, sx: 0, sy: 0 }; })();
    if (virtual) {
      const n = count(), rects = new Array(n), keys = new Array(n);
      for (let i = 0; i < n; i++) { rects[i] = o.rectOf(i); keys[i] = keyOfIndex(i); }
      return { v, rects, keys, els: null };
    }
    const list = nodes(), rects = new Array(list.length), keys = new Array(list.length), els = new Map();
    for (let i = 0; i < list.length; i++) {                                    // all reads, no writes: one layout
      const el = list[i], r = (o.hitBox?.(el) ?? el).getBoundingClientRect(), k = keyOf(el);
      rects[i] = { x: (r.left - v.left) / v.k + v.sx, y: (r.top - v.top) / v.k + v.sy, w: r.width / v.k, h: r.height / v.k };
      keys[i] = k; els.set(k, el);
    }
    return { v, rects, keys, els };
  }
  const toContent = (cx, cy, v) => ({ x: (cx - v.left) / v.k + v.sx, y: (cy - v.top) / v.k + v.sy });

  /* ---------- the drag ---------- */
  const isItem = t => t.closest?.(o.items) && container.contains(t.closest(o.items));
  const canStart = e => {
    if (o.canStart) return o.canStart(e);
    const t = e.target;
    if (!container.contains(t) && t !== host) return false;
    if (t.closest?.(CONTROLS) || isItem(t)) return false;
    if (sc && !docScroller(sc) && t === sc && (e.offsetX > sc.clientWidth || e.offsetY > sc.clientHeight)) return false;   // the scrollbar
    return true;
  };
  const modeOf = m => m.shift ? "add" : m.mod ? "toggle" : "replace";
  const shapeOf = m => m.alt ? (o.mode === "contain" ? "intersect" : "contain") : o.mode;
  const mods = e => ({ shift: !!e.shiftKey, mod: modKey(e), alt: !!e.altKey });

  function begin(p) {
    const m = measure();
    const box = document.createElement("div"); box.className = "ms-box"; box.setAttribute("aria-hidden", "true");
    host.append(box);
    if (!reduced()) box.animate([{ opacity: 0 }, { opacity: 1 }], { duration: T.box, easing: SOFT });
    let chip = null;
    if (o.chip) {
      chip = typeof o.chip === "object" ? o.chip : Object.assign(document.createElement("div"), { className: "ms-chip" });
      chip.setAttribute("aria-hidden", "true"); chip.hidden = true;
      if (!chip.isConnected) frame.append(chip);
    }
    const e = sc ? extent(sc) : { w: container.scrollWidth, h: container.scrollHeight };
    const dist = { top: p.y0 - m.v.top, bottom: m.v.top + m.v.height - p.y0, left: p.x0 - m.v.left, right: m.v.left + m.v.width - p.x0 };
    drag = { ...m, idx: index(m.rects), start: p.start, base: new Set(sel), hits: new Set(), mode: null, shape: null, box, chip, chipOn: false,
      bounds: { w: e.w, h: e.h }, dist, armed: { top: false, bottom: false, left: false, right: false }, pointer: p, id: p.id };
    container.classList.add("ms-dragging");
    o.onStart?.(drag.base);
  }
  /* one frame: scroll, then the box from the start point to the pointer (both in content px), then
   only the items whose hit changed */
  function frameStep(dt) {
    if (!drag) return;
    const p = drag.pointer, v = sc ? viewOf(sc) : drag.v;
    if (sc) { drag.v = v; }
    if (auto) {
      const d = { top: p.cy - v.top, bottom: v.top + v.height - p.cy, left: p.cx - v.left, right: v.left + v.width - p.cx };
      for (const s in d) if (!drag.armed[s] && d[s] < drag.dist[s] - THRESHOLD) drag.armed[s] = true;   // only toward an edge the drag moved to
      const { dx, dy, active } = auto.step(dt, { x: p.cx, y: p.cy }, v, drag.armed);
      if (dx || dy) { v.sx += dx; v.sy += dy; }
      drag.scrolling = active;
    }
    const q = toContent(p.cx, p.cy, v), s = drag.start;
    const x0 = clamp(Math.min(s.x, q.x), 0, drag.bounds.w), y0 = clamp(Math.min(s.y, q.y), 0, drag.bounds.h);
    const x1 = clamp(Math.max(s.x, q.x), 0, drag.bounds.w), y1 = clamp(Math.max(s.y, q.y), 0, drag.bounds.h);   // never past the content: the box would grow the scroll area
    const b = { x: x0, y: y0, w: x1 - x0, h: y1 - y0 };
    const mode = modeOf(p.mods), shape = shapeOf(p.mods);
    const hits = new Set(); for (const i of drag.idx.query(b, shape)) hits.add(drag.keys[i]);
    /* result = f(was selected when the drag began, is in the box): only keys whose hit changed can
       change, unless the modifier changed, which re-decides every key the drag has touched */
    const touch = mode !== drag.mode ? new Set([...drag.base, ...drag.hits, ...hits]) : new Set();
    if (mode === drag.mode) { for (const k of hits) if (!drag.hits.has(k)) touch.add(k); for (const k of drag.hits) if (!hits.has(k)) touch.add(k); }
    const added = [], removed = [];
    for (const k of touch) {
      const was = drag.base.has(k), inBox = hits.has(k);
      const on = mode === "add" ? was || inBox : mode === "toggle" ? was !== inBox : inBox;
      if (on && !sel.has(k)) { sel.add(k); added.push(k); } else if (!on && sel.has(k)) { sel.delete(k); removed.push(k); }
    }
    drag.hits = hits; drag.mode = mode; drag.shape = shape;
    repaint(added); repaint(removed);
    if (added.length || removed.length) changed("drag", added, removed);
    /* draw: crisp on device pixels */
    const dpr = (typeof devicePixelRatio === "number" ? devicePixelRatio : 1) * (v.k || 1), px = n => Math.round(n * dpr) / dpr;
    Object.assign(drag.box.style, { transform: `translate(${px(b.x)}px, ${px(b.y)}px)`, width: px(b.w) + "px", height: px(b.h) + "px" });
    if (drag.chip) placeChip(p);
  }
  function placeChip(p) {
    const chip = drag.chip, n = sel.size;
    if (!n) { if (drag.chipOn) { drag.chipOn = false; fade(chip, false); } return; }
    const text = o.chipText ? o.chipText(n, drag.mode) : String(n);
    if (chip.textContent !== text) chip.textContent = text;
    const r = frame === document.body ? { left: -scrollX, top: -scrollY, width: innerWidth } : frame.getBoundingClientRect(), k = frame === document.body ? 1 : frame.offsetWidth ? r.width / frame.offsetWidth : 1;
    const x = (p.cx - r.left) / k, y = (p.cy - r.top) / k, w = r.width / k, h = (frame === document.body ? innerHeight : r.height) / k;
    const fx = x > w - 72, fy = y > h - 56;                                       // near the right or bottom edge it sits left of or above the pointer,
    chip.style.transform = `translate(${Math.round(x + (fx ? -14 : 14))}px, ${Math.round(y + (fy ? -14 : 18))}px)${fx || fy ? ` translate(${fx ? -100 : 0}%, ${fy ? -100 : 0}%)` : ""}`;   // so the autoscroll band never hides it
    if (!drag.chipOn) { drag.chipOn = true; chip.hidden = false; fade(chip, true); }
  }
  const fade = (el, on) => {
    el._ms?.cancel();
    if (reduced()) { el.style.opacity = on ? 1 : 0; if (!on) el.hidden = true; return; }
    el.style.opacity = on ? 1 : 0;
    el._ms = el.animate(on ? [{ opacity: 0, scale: .9 }, { opacity: 1, scale: 1 }] : [{ opacity: 1 }, { opacity: 0 }], { duration: on ? T.chip : T.chipOut, easing: on ? OUT : IN });
    if (!on) el._ms.onfinish = () => { el.hidden = true; };
  };
  function end(commit) {
    if (!drag) return;
    const d = drag; drag = null; cancelAnimationFrame(raf); raf = 0;
    container.classList.remove("ms-dragging");
    if (!commit) assign(d.base, "cancel");
    const box = d.box;
    if (reduced()) box.remove();
    else box.animate([{ opacity: 1 }, { opacity: 0 }], { duration: T.boxOut, easing: IN, fill: "forwards" }).onfinish = () => box.remove();
    if (d.chip) { if (d.chipOn) fade(d.chip, false); if (typeof o.chip !== "object") setTimeout(() => d.chip.remove(), T.chipOut + 50); }
    auto?.reset();
    if (commit) changed("end");
    o.onEnd?.(sel, { commit });
  }
  /* the loop runs while there is something to do: new input, or the pointer in an edge band; a
     pointer holding still in the middle of the view costs nothing */
  const loop = ts => {
    raf = 0; if (!drag || o.clock === "manual") return;
    const dt = last ? clamp(ts - last, 0, 34) : 16.7; last = ts;
    frameStep(dt);
    if (drag?.scrolling) raf = requestAnimationFrame(loop); else last = 0;
  };
  const kick = () => { if (o.clock !== "manual" && !raf && drag) { last = 0; raf = requestAnimationFrame(loop); } };

  /* ---------- pointer ---------- */
  function press(e, p) {
    if (!canStart(e)) return false;
    const v = sc ? viewOf(sc) : measureView();
    pending = { start: toContent(e.clientX, e.clientY, v), cx: e.clientX, cy: e.clientY, x0: e.clientX, y0: e.clientY, mods: mods(e), id: e.pointerId, type: e.pointerType };
    try { (sc && !docScroller(sc) ? sc : container).setPointerCapture?.(e.pointerId); } catch {}
    container.classList.add("ms-dragging");                                     // no text selection while the box is drawn
    if (o.keyboard && document.activeElement !== container && !container.contains(document.activeElement)) container.focus?.({ preventScroll: true });
    return true;
  }
  const measureView = () => { const r = container.getBoundingClientRect(), k = container.offsetWidth ? r.width / container.offsetWidth : 1; return { left: r.left + container.clientLeft * k, top: r.top + container.clientTop * k, width: container.clientWidth * k, height: container.clientHeight * k, k, sx: 0, sy: 0 }; };
  let longPress = null;
  const onDown = e => {
    if (destroyed || e.button !== 0 || drag) return;
    if (e.pointerType === "touch") {
      if (!o.touch || isItem(e.target)) return;
      const x = e.clientX, y = e.clientY;                                       // touch: a long press first, so a swipe still scrolls
      clearTimeout(longPress?.t);
      longPress = { x, y, t: setTimeout(() => { if (press(e)) { pending.cx = x; pending.cy = y; } }, T.longPress) };
      return;
    }
    if (o.click && isItem(e.target)) return itemDown(e);
    if (press(e)) e.preventDefault();
  };
  const onMove = e => {
    if (longPress && !pending && Math.hypot(e.clientX - longPress.x, e.clientY - longPress.y) > 8) { clearTimeout(longPress.t); longPress = null; }
    const p = drag?.pointer ?? pending; if (!p || e.pointerId !== p.id) return;
    p.cx = e.clientX; p.cy = e.clientY; p.mods = mods(e);
    if (!drag && Math.hypot(p.cx - p.x0, p.cy - p.y0) >= o.threshold) { begin(p); pending = null; }
    if (drag) { if (o.clock === "manual") return; kick(); }
  };
  const onUp = e => {
    clearTimeout(longPress?.t); longPress = null;
    if (drag && e.pointerId === drag.id) { drag.pointer.cx = e.clientX; drag.pointer.cy = e.clientY; drag.pointer.mods = mods(e); frameStep(0); end(true); return; }
    if (pending && e.pointerId === pending.id) {
      const m = pending.mods; pending = null; container.classList.remove("ms-dragging");
      if (!m.shift && !m.mod && sel.size) { anchor = null; rangeBase = new Set(); assign(new Set(), "click"); }   // a click on empty space clears
    }
  };
  const onCancel = e => { if (drag && e.pointerId === drag.id) end(false); if (pending && e.pointerId === pending.id) { pending = null; container.classList.remove("ms-dragging"); } };
  const onKeyDrag = e => {
    if (!drag) return false;
    if (e.key === "Escape") { e.preventDefault(); end(false); return true; }
    if (/^(Shift|Alt|Meta|Control)$/.test(e.key)) { drag.pointer.mods = mods(e); if (o.clock !== "manual") frameStep(0); return true; }   // the selection answers the key at once, not on the next move
    return false;
  };
  const onScroll = () => { if (drag && o.clock !== "manual") kick(); };
  const noSelect = e => { if (pending || drag) e.preventDefault(); };
  const touchMove = e => { if (drag || pending) e.preventDefault(); };          // keep the page from panning while a touch draws the box

  /* ---------- item clicks: plain, Shift (range), Cmd/Ctrl (toggle) ---------- */
  let deferred = null;
  function itemDown(e) {
    const el = e.target.closest(o.items), k = keyOf(el);
    if (e.target.closest(CONTROLS) && e.target.closest(CONTROLS) !== el) return;
    const m = mods(e);
    if (m.shift) { e.preventDefault(); extendTo(k, "click"); }
    else if (m.mod) { const next = new Set(sel); next.has(k) ? next.delete(k) : next.add(k); anchor = k; rangeBase = new Set(next); assign(next, "click"); }
    else if (sel.has(k)) deferred = { k, x: e.clientX, y: e.clientY };           // keep the group so it can be dragged; collapse on click
    else { anchor = k; rangeBase = new Set(); assign(new Set([k]), "click"); }
    setLead(k, { focus: true });
  }
  const onClick = e => {
    if (!deferred) return;
    const d = deferred; deferred = null;
    if (Math.hypot(e.clientX - d.x, e.clientY - d.y) > o.threshold) return;
    anchor = d.k; rangeBase = new Set(); assign(new Set([d.k]), "click");
  };
  const onDbl = e => { const el = e.target.closest?.(o.items); if (el && container.contains(el)) o.onOpen?.(keyOf(el), e); };

  /* ---------- keyboard ---------- */
  function setLead(k, { focus = false } = {}) {
    const prev = lead; lead = k;
    if (prev != null && prev !== k) { const p = nodeFor(prev); if (p) { p.removeAttribute("data-lead"); if (o.keyboard) p.tabIndex = -1; } }
    let el = nodeFor(k);
    if (!el && virtual) { o.scrollToIndex?.(order().indexOf(k)); el = nodeFor(k); }
    if (el) { el.setAttribute("data-lead", ""); if (o.keyboard) el.tabIndex = 0; if (focus) { el.focus({ preventScroll: true }); el.scrollIntoView?.({ block: "nearest", inline: "nearest" }); } }
    o.onFocus?.(k);
  }
  function extendTo(k, phase) {
    const keys = order(), a = anchor ?? lead ?? keys[0];
    if (anchor == null) { anchor = a; rangeBase = new Set([...sel].filter(x => x !== a)); }
    const i = keys.indexOf(a), j = keys.indexOf(k), [lo, hi] = i < j ? [i, j] : [j, i];
    const next = new Set(rangeBase); for (let x = lo; x <= hi; x++) next.add(keys[x]);
    assign(next, phase);
  }
  /* the next item in a direction, by geometry: left and right in reading order, up and down to the
   nearest row, the item there closest in x; page keys by a view's height */
  function neighbour(k, key) {
    const keys = order(), i = keys.indexOf(k);
    if (key === "Home") return keys[0];
    if (key === "End") return keys.at(-1);
    if (key === "ArrowLeft") return keys[Math.max(0, i - 1)];
    if (key === "ArrowRight") return keys[Math.min(keys.length - 1, i + 1)];
    const { rects, v } = measure(), r = rects[i], cx = r.x + r.w / 2;
    const down = key === "ArrowDown" || key === "PageDown", reach = /^Page/.test(key) ? Math.max(r.h, v.height / v.k - r.h) : 1;
    let best = -1, bestY = Infinity, bestX = Infinity;
    for (let j = 0; j < rects.length; j++) {
      const q = rects[j], dy = down ? q.y - (r.y + reach - 1) : (r.y - reach + 1) - q.y;
      if (dy < 0 || (down ? q.y <= r.y : q.y >= r.y)) continue;
      const rowD = /^Page/.test(key) ? dy : Math.abs(q.y - r.y), dx = Math.abs(q.x + q.w / 2 - cx);
      if (rowD < bestY - .5 || Math.abs(rowD - bestY) <= .5 && dx < bestX) { best = j; bestY = rowD; bestX = dx; }
    }
    if (best < 0) return /^Page/.test(key) ? (down ? keys.at(-1) : keys[0]) : k;
    return keys[best];
  }
  const NAV = /^(Arrow(Up|Down|Left|Right)|Home|End|PageUp|PageDown)$/;
  const onKey = e => {
    if (e.defaultPrevented || drag) return;                                    // Escape during a drag was the drag's
    if (e.target.closest?.("input,textarea,select,[contenteditable=''],[contenteditable='true']")) return;
    const m = mods(e);
    if ((e.key === "a" || e.key === "A") && m.mod && !m.alt) { e.preventDefault(); api.all(); return; }   // not the page's text
    if (e.key === "Escape" && sel.size) { e.preventDefault(); anchor = null; rangeBase = new Set(); assign(new Set(), "clear"); return; }
    if (!o.keyboard) return;
    const cur = lead ?? firstKey(); if (cur == null) return;
    if (NAV.test(e.key)) {
      e.preventDefault();
      const k = neighbour(cur, e.key);
      if (m.shift) { if (anchor == null) { anchor = cur; rangeBase = new Set([...sel].filter(x => x !== cur)); } setLead(k, { focus: true }); extendTo(k, "key"); }
      else if (m.mod) setLead(k, { focus: true });                                // move focus only; Space then toggles
      else { anchor = k; rangeBase = new Set(); setLead(k, { focus: true }); assign(new Set([k]), "key"); }
      return;
    }
    if (e.key === " " && !m.alt) {
      e.preventDefault();
      if (m.shift) { setLead(cur); extendTo(cur, "key"); return; }
      const next = new Set(sel); next.has(cur) ? next.delete(cur) : next.add(cur); anchor = cur; rangeBase = new Set(next); assign(next, "key");
      return;
    }
    if (e.key === "Enter" && lead != null) o.onOpen?.(lead, e);
  };
  const onKeyUp = e => { if (drag && /^(Shift|Alt|Meta|Control)$/.test(e.key)) { drag.pointer.mods = mods(e); if (o.clock !== "manual") frameStep(0); } };

  /* ---------- wiring ---------- */
  const target = sc && !docScroller(sc) ? sc : container;
  if (!container.hasAttribute("role")) container.setAttribute("role", "listbox");
  if (container.getAttribute("role") === "listbox") container.setAttribute("aria-multiselectable", "true");
  if (!virtual) nodes().forEach(el => { if (!el.hasAttribute("role")) el.setAttribute("role", "option"); });
  if (o.keyboard && !container.hasAttribute("tabindex") && !firstKey()) container.tabIndex = 0;
  target.addEventListener("pointerdown", onDown);
  addEventListener("pointermove", onMove, true); addEventListener("pointerup", onUp, true); addEventListener("pointercancel", onCancel, true);
  target.addEventListener("lostpointercapture", e => { if (drag && e.pointerId === drag.id && o.clock !== "manual") end(true); });
  container.addEventListener("click", onClick); container.addEventListener("dblclick", onDbl);
  container.addEventListener("keydown", onKey); addEventListener("keydown", onKeyDrag, true); addEventListener("keyup", onKeyUp, true);
  document.addEventListener("selectstart", noSelect);
  if (o.touch) target.addEventListener("touchmove", touchMove, { passive: false });
  if (sc) (docScroller(sc) ? window : sc).addEventListener("scroll", onScroll, { passive: true });
  paintAll();

  const api = {
    get selected() { return sel; },
    get size() { return sel.size; },
    get dragging() { return !!drag; },
    get lead() { return lead; },
    has: k => sel.has(String(k)),
    set(keys, phase = "api") { anchor = null; rangeBase = new Set(); return assign(new Set([...keys].map(String)), phase); },
    add(keys) { return assign(new Set([...sel, ...[...keys].map(String)]), "api"); },
    remove(keys) { const next = new Set(sel); for (const k of keys) next.delete(String(k)); return assign(next, "api"); },
    toggle(k) { const next = new Set(sel); k = String(k); next.has(k) ? next.delete(k) : next.add(k); return assign(next, "api"); },
    all() { anchor = null; rangeBase = new Set(); return assign(new Set(order()), "all"); },
    clear() { anchor = null; rangeBase = new Set(); return assign(new Set(), "clear"); },
    focus(k) { setLead(String(k), { focus: true }); },
    paint, refresh: paintAll,
    step(ms = 1000 / 60) { frameStep(ms); },                                    // clock: "manual"
    cancel() { end(false); },
    destroy() {
      destroyed = true; end(true); mo?.disconnect(); clearTimeout(settle);
      target.removeEventListener("pointerdown", onDown);
      removeEventListener("pointermove", onMove, true); removeEventListener("pointerup", onUp, true); removeEventListener("pointercancel", onCancel, true);
      container.removeEventListener("click", onClick); container.removeEventListener("dblclick", onDbl);
      container.removeEventListener("keydown", onKey); removeEventListener("keydown", onKeyDrag, true); removeEventListener("keyup", onKeyUp, true);
      document.removeEventListener("selectstart", noSelect); target.removeEventListener("touchmove", touchMove);
      if (sc) (docScroller(sc) ? window : sc).removeEventListener("scroll", onScroll);
    },
  };
  return api;
}
