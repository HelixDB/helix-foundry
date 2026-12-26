// table-behaviors.js — data tables that behave like a crafted product: sticky header and first
// column whose shadow appears only once something is under them, sorting that cycles asc → desc →
// none while the rows glide to their places, columns you can drag, double-click to fit and keep,
// checkboxes with shift-click ranges and a select-all that knows "some", a bulk bar whose count
// rolls, rows you can click without losing text selection or the buttons inside them, a keyboard
// grid with one focus ring that follows the cell, inline edits that don't move the layout, rows that
// expand to their real height, density that changes without a jump, and loading, empty, error and
// refetch states that never blank the table. Pair it with table-behaviors.css. Zero dependencies.
//
//   import { table } from "./table-behaviors.js";
//   const t = table(el, { id: "access-review", onOpen: row => go(row.dataset.key) });
//   t.sort("risk", "descending")                aria-sort, arrow rotates, visible rows glide 280 ms
//   t.density("compact")                        rows ease to 32 px; the row you're reading holds still
//   t.expand(row)                               detail row opens to its measured height and back
//   await t.refetch(() => api.list(), rows => render(rows))   rows stay; sort, selection, focus survive
//   t.loading() · t.empty({ title, body }) · t.failed({ message, retry })   inside the table frame
//
// Each behaviour is also its own export (stuck, sortable, resizable, selectable, grid, rowClick,
// expand, density, edit, copy, truncation, alignDecimals, glide, announce) for tables whose state
// lives in React, Vue or Svelte. Calls that animate return their Animation objects: pause them and
// set currentTime to scrub. Under prefers-reduced-motion nothing glides, slides or rolls; every
// state still changes, and sort, selection and bulk results are still announced.

export const EASE = "cubic-bezier(.65,0,.25,1)", OUT = "cubic-bezier(.2,0,0,1)", IN = "cubic-bezier(.4,0,1,1)", RETURN = "cubic-bezier(.4,0,.2,1)";
export const T = { sort: 280, arrive: 200, ring: 120, bar: 240, barOut: 160, roll: 220, fit: 200, density: 240, flash: 600, ramp: 12, tip: 500, busy: 300, minBusy: 500 };
export const DENSITY = { compact: 32, default: 36, comfortable: 48 };
const reduced = () => typeof matchMedia === "function" && matchMedia("(prefers-reduced-motion: reduce)").matches;
const clamp = (v, a, b) => Math.min(b, Math.max(a, v));
/* the page may be zoomed or scaled around the table (a preview, a slide): rects are visual px,
   styles are layout px. k converts one into the other */
const scale = el => { const w = el.offsetWidth; return w ? el.getBoundingClientRect().width / w : 1; };
const INTERACTIVE = "a[href],button,input,select,textarea,label,summary,[contenteditable=''],[contenteditable='true'],[role=button],[role=checkbox],[role=switch],[role=menuitem],[data-tb-stop]";
const STYLE = `.tb-sr{position:absolute;width:1px;height:1px;overflow:hidden;clip-path:inset(50%);white-space:nowrap}
.tb-ring,.tb-guide{position:absolute;left:0;top:0;pointer-events:none;opacity:0}
:where(.tb-frame){position:relative}`;
let styled;
function css() {
  if (styled || typeof document === "undefined") return;
  styled = document.createElement("style"); styled.textContent = STYLE; document.head.prepend(styled);
  try { CSS.registerProperty({ name: "--tb-row", syntax: "<length>", inherits: true, initialValue: "36px" }); } catch {}   // already in the CSS file
}

/* ---------- structure ---------- */
const head = t => t.tHead?.rows[t.tHead.rows.length - 1];
const heads = t => [...(head(t)?.cells ?? [])];
/* body rows that hold data: not detail rows, not skeleton / empty / error rows */
export const rows = t => [...(t.tBodies[0]?.rows ?? [])].filter(r => !r.classList.contains("tb-detail") && !r.hasAttribute("data-tb-state"));
const keyOf = r => r.dataset.key ?? r.rowIndex;
const frameOf = t => t.closest(".tb-frame") ?? t.parentElement;
const scrollerOf = t => t.closest(".tb-scroll") ?? t.parentElement;
const colIndex = (t, key) => heads(t).findIndex(h => (h.dataset.key ?? h.textContent.trim()) === key);
const valueOf = cell => cell ? (cell.dataset.value ?? cell.querySelector(".tb-value")?.textContent ?? cell.textContent).trim() : "";
const detailOf = r => r._tbDetail ?? (r.nextElementSibling?.classList.contains("tb-detail") ? r._tbDetail = r.nextElementSibling : null);

/* one polite live region for the whole page */
let live;
export function announce(text) {
  if (typeof document === "undefined") return;
  if (!live) { css(); live = document.createElement("div"); live.className = "tb-sr"; live.setAttribute("aria-live", "polite"); live.setAttribute("role", "status"); document.body.append(live); }
  live.textContent = ""; setTimeout(() => live.textContent = text, 60);
}

/* persisted state per table id: widths, sort and density survive reloads and refetches */
const store = id => ({
  get() { if (!id) return {}; try { return JSON.parse(localStorage.getItem("tb:" + id)) || {}; } catch { return {}; } },
  set(patch) { if (!id) return; try { localStorage.setItem("tb:" + id, JSON.stringify({ ...this.get(), ...patch })); } catch {} },
});

/* ---------- sticky header and first column ---------- */
/* --tb-top and --tb-left go 0 → 1 over the first `ramp` px of scroll: the CSS fades the header's
   shadow and the pinned column's edge in with them, so neither exists until content is under it */
export function stuck(scroller, { ramp = T.ramp } = {}) {
  const set = () => {
    scroller.style.setProperty("--tb-top", clamp(scroller.scrollTop / ramp, 0, 1).toFixed(3));
    scroller.style.setProperty("--tb-left", clamp(scroller.scrollLeft / ramp, 0, 1).toFixed(3));
  };
  scroller.addEventListener("scroll", set, { passive: true }); set();
  return { update: set, destroy: () => scroller.removeEventListener("scroll", set) };
}
/* pinned columns (th.tb-pin): each one's left offset is the sum of the pinned widths before it */
export function pin(t) {
  let left = 0; const hs = heads(t), last = hs.findLastIndex(h => h.classList.contains("tb-pin"));
  hs.forEach((h, i) => {
    if (!h.classList.contains("tb-pin")) return;
    for (const r of [...t.rows]) { const c = r.cells[i]; if (c && r.cells.length === hs.length) { c.classList.add("tb-pin"); c.style.left = left + "px"; c.classList.toggle("tb-pin-edge", i === last); } }
    left += h.offsetWidth;
  });
}

/* ---------- rows glide (a short, table-only FLIP; list-motion owns lists in general) ---------- */
/* visible rows slide from where they were to where they are; rows that weren't on screen fade in
   where they land and rows that leave the view fade out where they stood, instead of streaking
   across the table; rows off screen before and after don't animate at all */
export function glide(t, mutate, { duration = T.sort } = {}) {
  const sc = scrollerOf(t), view = sc.getBoundingClientRect(), k = scale(t);
  const all = () => [...(t.tBodies[0]?.rows ?? [])];
  const before = new Map(all().map(r => [r, r.getBoundingClientRect()]));
  all().forEach(r => { r._tbGlide?.cancel(); r._tbGlide = null; });
  mutate();
  if (reduced() || duration === 0) return [];
  const anims = [], seen = b => b.bottom > view.top && b.top < view.bottom;
  for (const r of all()) {
    const now = r.getBoundingClientRect(), was = before.get(r);
    if (!seen(now)) {                                                      // leaving the view: fade out where it stood
      if (!was || !seen(was) || !was.height) continue;
      const dy = (was.top - now.top) / k, at = `translateY(${dy}px)`;
      anims.push(r._tbGlide = r.animate([{ transform: at, opacity: 1 }, { transform: at, opacity: 0 }], { duration: T.arrive, easing: IN }));
      continue;
    }
    if (was && seen(was) && was.height) {
      const dy = (was.top - now.top) / k; if (Math.abs(dy) < .5) continue;
      r.style.position = "relative"; r.style.zIndex = String(Math.round(Math.abs(dy)));   // the row travelling furthest draws on top
      const a = r._tbGlide = r.animate([{ transform: `translateY(${dy}px)` }, { transform: "none" }], { duration, easing: EASE });
      a.onfinish = a.oncancel = () => { r.style.position = r.style.zIndex = ""; };
      anims.push(a);
    } else anims.push(r._tbGlide = r.animate([{ opacity: 0 }, { opacity: 1 }], { duration: T.arrive, delay: duration * .3, easing: OUT, fill: "backwards" }));
  }
  return anims;
}

/* ---------- sorting ---------- */
const NEXT = { none: "ascending", ascending: "descending", descending: "none" };
const collator = typeof Intl !== "undefined" ? new Intl.Collator(undefined, { numeric: true, sensitivity: "base" }) : null;
const num = v => { const s = String(v).replace(/[\s,%$€£¥]/g, ""); return s !== "" && isFinite(s) ? +s : NaN; };
const blank = v => v === "" || v === "—" || v === "-";
export function compare(a, b) {
  if (blank(a) || blank(b)) return blank(a) - blank(b);             // empty values sort last both ways (sortRows flips only the rest)
  const x = num(a), y = num(b);
  if (!isNaN(x) && !isNaN(y)) return x - y;
  return collator ? collator.compare(a, b) : a < b ? -1 : a > b ? 1 : 0;
}
/* the same order for data you render yourself (React, Vue): sortRows(rows, { key, dir }, get) */
export function sortRows(list, { key, dir } = {}, get = (row, k) => row[k]) {
  if (!key || !dir || dir === "none") return list.slice();
  const s = dir === "descending" ? -1 : 1;
  return list.map((row, i) => [row, i]).sort(([a, i], [b, j]) => {
    const va = String(get(a, key) ?? ""), vb = String(get(b, key) ?? "");
    if (blank(va) || blank(vb)) return blank(va) - blank(vb) || i - j;
    return s * compare(va, vb) || i - j;                              // stable: ties keep their order
  }).map(([row]) => row);
}
export function sortable(t, { onSort, persist, duration, compare: cmp = compare, announce: speak = true } = {}) {
  css();
  const st = { key: null, dir: "none" }, saved = persist?.get().sort;
  const tb = t.tBodies[0];
  const original = () => rows(t).forEach((r, i) => r._tbOrder ??= +(r.dataset.index ?? i));
  const apply = ({ animate = true } = {}) => {
    original();
    const i = colIndex(t, st.key), s = st.dir === "descending" ? -1 : 1;
    const list = rows(t).map(r => [r, valueOf(r.cells[i])]).sort(([a, va], [b, vb]) =>
      st.dir === "none" || i < 0 ? a._tbOrder - b._tbOrder
        : (blank(va) || blank(vb)) ? blank(va) - blank(vb) || a._tbOrder - b._tbOrder
        : s * cmp(va, vb) || a._tbOrder - b._tbOrder);
    const move = () => { for (const [r] of list) { const d = detailOf(r); tb.append(r); d && tb.append(d); } };
    return animate ? glide(t, move, { duration }) : (move(), []);
  };
  const set = (key, dir = NEXT[st.key === key ? st.dir : "none"], o = {}) => {
    st.key = dir === "none" ? null : key; st.dir = dir;
    for (const h of heads(t)) {
      const on = st.key != null && (h.dataset.key ?? h.textContent.trim()) === key;
      if (h.hasAttribute("data-sortable") || h.querySelector(".tb-sorter")) on ? h.setAttribute("aria-sort", dir) : h.removeAttribute("aria-sort");
    }
    persist?.set({ sort: { key: st.key, dir: st.dir } });
    const anims = apply(o);
    const h = heads(t)[colIndex(t, key)], name = h?.querySelector(".tb-label")?.textContent.trim() ?? h?.textContent.trim();
    if (speak && o.say !== false) announce(dir === "none" ? "Sort cleared" : `Sorted by ${name}, ${dir}`);
    onSort?.({ ...st });
    return anims;
  };
  const click = e => {
    const h = e.target.closest("th"); if (!h || h.parentElement !== head(t) || e.target.closest(".tb-resize")) return;
    if (!(e.target.closest(".tb-sorter") || h.hasAttribute("data-sortable"))) return;
    set(h.dataset.key ?? h.textContent.trim());
  };
  t.tHead?.addEventListener("click", click);
  if (saved?.key && saved.dir !== "none") set(saved.key, saved.dir, { animate: false, say: false });
  return { state: st, set, apply, destroy: () => t.tHead?.removeEventListener("click", click) };
}

/* ---------- column widths: resize, autofit, persist ---------- */
/* table-layout: fixed with a <col> per column, so widths come from the header, never from the data:
   rows loading, sorting or refetching can't move a column. One th[data-grow] column takes the slack
   when the columns are narrower than the frame */
function cols(t) {
  let g = t.querySelector(":scope > colgroup");
  if (!g) { g = document.createElement("colgroup"); heads(t).forEach(() => g.append(document.createElement("col"))); t.prepend(g); }
  return [...g.children];
}
export function resizable(t, { min = 64, max = 640, persist, onResize, step = 8 } = {}) {
  css();
  const hs = heads(t), cs = cols(t), frame = frameOf(t), sc = scrollerOf(t);
  const saved = persist?.get().widths ?? {};
  const key = h => h.dataset.key ?? h.textContent.trim();
  const base = hs.map(h => +(saved[key(h)] ?? h.dataset.width ?? (h.classList.contains("tb-check") ? 40 : Math.round(h.getBoundingClientRect().width / scale(t)))));
  const lim = (i, w) => clamp(w, +(hs[i].dataset.min ?? min), +(hs[i].dataset.max ?? max));
  const grow = hs.findIndex(h => h.hasAttribute("data-grow"));
  const widths = () => {
    const room = sc.clientWidth, sum = base.reduce((a, b) => a + b, 0), slack = grow < 0 ? 0 : Math.max(0, room - sum);
    return base.map((w, i) => i === grow ? w + slack : w);
  };
  const layout = () => { const w = widths(); w.forEach((x, i) => cs[i].style.width = x + "px"); t.style.width = w.reduce((a, b) => a + b, 0) + "px"; pin(t); return w; };
  t.style.tableLayout = "fixed"; layout();
  const ro = typeof ResizeObserver === "function" ? new ResizeObserver(layout) : null; ro?.observe(sc);
  const guide = frame.querySelector(":scope > .tb-guide") ?? frame.appendChild(Object.assign(document.createElement("div"), { className: "tb-guide" }));
  guide.setAttribute("aria-hidden", "true");
  const place = i => {
    const k = scale(t), f = frame.getBoundingClientRect(), r = hs[i].getBoundingClientRect(), s = sc.getBoundingClientRect();
    guide.style.transform = `translateX(${((r.right - f.left) / k).toFixed(2)}px)`;
    guide.style.top = ((s.top - f.top) / k) + "px"; guide.style.height = (s.height / k) + "px";
  };
  const show = (on, dur) => { guide._a?.cancel(); const o = getComputedStyle(guide).opacity; guide.style.opacity = on ? 1 : 0;
    if (!reduced()) guide._a = guide.animate([{ opacity: o }, { opacity: on ? 1 : 0 }], { duration: dur, easing: OUT }); };
  const commit = i => { persist?.set({ widths: Object.fromEntries(hs.map((h, j) => [key(h), base[j]])) }); onResize?.(key(hs[i]), base[i]); hs[i].querySelector(".tb-resize")?.setAttribute("aria-valuenow", base[i]); };
  const setWidth = (i, w) => { const before = widths()[i]; base[i] = lim(i, w - (i === grow ? before - base[i] : 0)); layout(); };

  hs.forEach((h, i) => {
    if (h.hasAttribute("data-fixed") || h.classList.contains("tb-check")) return;
    const handle = h.querySelector(".tb-resize") ?? h.appendChild(document.createElement("span"));
    handle.className = "tb-resize"; Object.assign(handle, { tabIndex: -1 });
    handle.setAttribute("role", "separator"); handle.setAttribute("aria-orientation", "vertical");
    handle.setAttribute("aria-label", `Resize ${h.querySelector(".tb-label")?.textContent.trim() ?? key(h)}`);
    handle.setAttribute("aria-valuemin", +(h.dataset.min ?? min)); handle.setAttribute("aria-valuemax", +(h.dataset.max ?? max)); handle.setAttribute("aria-valuenow", base[i]);
    let drag = null;
    handle.addEventListener("pointerdown", e => {
      if (e.button !== 0) return; e.preventDefault(); e.stopPropagation();
      try { handle.setPointerCapture(e.pointerId); } catch {}           // a synthetic or already-released pointer can't be captured
      drag = { x: e.clientX, w: widths()[i], k: scale(t) }; frame.dataset.tbResizing = ""; handle.dataset.active = ""; place(i); show(true, T.ring);
    });
    handle.addEventListener("pointermove", e => { if (!drag) return; setWidth(i, drag.w + (e.clientX - drag.x) / drag.k); place(i); });
    const end = () => { if (!drag) return; drag = null; delete frame.dataset.tbResizing; delete handle.dataset.active; show(false, 160); commit(i); };
    handle.addEventListener("pointerup", end); handle.addEventListener("pointercancel", end); handle.addEventListener("lostpointercapture", end);
    handle.addEventListener("click", e => e.stopPropagation());       // a resize is never a sort
    handle.addEventListener("dblclick", e => { e.stopPropagation(); fit(i); });
  });
  /* autofit: the widest content in the column (header included), measured from its text and leaf
     boxes, so truncated cells count at their full length */
  const natural = i => {
    const k = scale(t); let w = 0;
    for (const r of t.rows) {
      const c = r.cells[i]; if (!c || r.cells.length !== hs.length || r.hasAttribute("data-tb-state")) continue;
      const box = c.getBoundingClientRect(), p = getComputedStyle(c), pad = parseFloat(p.paddingLeft) + parseFloat(p.paddingRight);
      let lo = Infinity, hi = -Infinity; const range = document.createRange();
      const walk = n => { for (const x of n.childNodes) {
        if (x.nodeType === 3 && x.textContent.trim()) { range.selectNodeContents(x); const b = range.getBoundingClientRect(); lo = Math.min(lo, b.left); hi = Math.max(hi, b.right); }
        else if (x.nodeType === 1 && !x.classList.contains("tb-resize") && !x.classList.contains("tb-sr") && getComputedStyle(x).display !== "none") {
          if (!x.childElementCount && !x.textContent.trim() || /^(svg|img|input|button)$/i.test(x.tagName)) { const b = x.getBoundingClientRect(); if (b.width) { lo = Math.min(lo, b.left); hi = Math.max(hi, b.right); } }
          else walk(x);
        } } };
      walk(c);
      if (hi > lo) w = Math.max(w, (hi - lo) / k + pad + (c.tagName === "TH" ? 0 : 0));
    }
    return Math.ceil(w + 2);
  };
  const fit = (i, { duration = T.fit } = {}) => {
    const from = widths(); setWidth(i, natural(i)); const to = widths(); commit(i);
    if (reduced() || duration === 0) return [];
    return cs.map((c, j) => from[j] !== to[j] && c.animate([{ width: from[j] + "px" }, { width: to[j] + "px" }], { duration, easing: OUT })).filter(Boolean)
      .concat(t.animate([{ width: from.reduce((a, b) => a + b, 0) + "px" }, { width: to.reduce((a, b) => a + b, 0) + "px" }], { duration, easing: OUT }));
  };
  /* keyboard: Shift + ←/→ on a focused header cell resizes it by `step` px (grid() routes the keys) */
  const nudge = (i, dir) => { setWidth(i, widths()[i] + dir * step); commit(i); };
  return { widths, set: (i, w) => { setWidth(i, w); commit(i); }, fit, nudge, layout, guide, destroy: () => ro?.disconnect() };
}

/* ---------- selection, ranges, select-all and the bulk bar ---------- */
/* a count that rolls: the old number leaves upward, the new one comes up from below (down when it
   shrinks), clipped by its slot while the slot's width eases to the new number. text-motion's roll()
   does the per-digit version */
export function roll(el, value, { duration = T.roll } = {}) {
  const text = String(value), cur = el.querySelector(".tb-roll:last-child");
  if (cur?.textContent === text) return [];
  const prev = +(cur?.textContent ?? 0), up = +value >= prev, k = scale(el), w0 = el.getBoundingClientRect().width / k;
  el.querySelectorAll(".tb-roll").forEach(n => n !== cur && n.remove());
  const n = Object.assign(document.createElement("span"), { className: "tb-roll", textContent: text });
  el.append(n);
  if (!cur || reduced() || duration === 0) { cur?.remove(); return []; }
  const w1 = n.getBoundingClientRect().width / k, h = up ? "100%" : "-100%", g = up ? "-100%" : "100%";
  const anims = [
    cur.animate([{ transform: "none", opacity: 1 }, { transform: `translateY(${g})`, opacity: 0 }], { duration, easing: EASE, fill: "forwards" }),
    n.animate([{ transform: `translateY(${h})`, opacity: 0 }, { transform: "none", opacity: 1 }], { duration, easing: EASE }),
    el.animate([{ width: Math.max(w0, cur.getBoundingClientRect().width / k) + "px" }, { width: w1 + "px" }], { duration, easing: EASE }),
  ];
  anims[0].onfinish = () => cur.remove();
  return anims;
}
export function selectable(t, { bar, count, onChange, say = n => n ? `${n} selected` : "Selection cleared" } = {}) {
  css();
  const all = () => t.tHead?.querySelector(".tb-check input[type=checkbox]");
  const box = r => r.querySelector(".tb-check input[type=checkbox]");
  let anchor = null, timer, shown = false;
  const selected = () => rows(t).filter(r => box(r)?.checked);
  const showBar = on => {
    if (!bar || on === shown) return [];
    shown = on; bar._a?.forEach(a => a.cancel());
    const o = getComputedStyle(bar).opacity;
    if (on) { bar.hidden = false; bar.inert = false; } else bar.inert = true;
    Object.assign(bar.style, { opacity: on ? 1 : 0, transform: on ? "none" : "translateY(24px)" });
    if (reduced()) { bar._a = [bar.animate([{ opacity: o }, { opacity: on ? 1 : 0 }], { duration: 150 })]; }
    else bar._a = [bar.animate(on ? [{ opacity: o, transform: "translateY(24px)" }, { opacity: 1, transform: "none" }]
      : [{ opacity: o, transform: "none" }, { opacity: 0, transform: "translateY(24px)" }], { duration: on ? T.bar : T.barOut, easing: on ? OUT : IN })];
    bar._a[0].onfinish = () => { if (!shown) bar.hidden = true; };
    return bar._a;
  };
  const sync = ({ speak = true } = {}) => {
    const list = rows(t), n = list.filter(r => box(r)?.checked).length, a = all();
    list.forEach(r => r.setAttribute("aria-selected", String(!!box(r)?.checked)));
    if (a) { a.checked = n > 0 && n === list.length; a.indeterminate = n > 0 && n < list.length; }
    const anims = [...(n ? roll(count ?? bar?.querySelector(".tb-count") ?? document.createElement("span"), n) : []), ...showBar(n > 0)];
    if (speak) { clearTimeout(timer); timer = setTimeout(() => announce(say(n)), 400); }   // once the range settles, not per row
    onChange?.(list.filter(r => box(r)?.checked).map(keyOf));
    return anims;
  };
  const down = e => { if (e.shiftKey && e.target.closest?.(".tb-check")) e.preventDefault(); };   // shift-click must not select text
  const click = e => {
    const b = e.target.closest?.(".tb-check input[type=checkbox]"); if (!b || b.closest("table") !== t) return;
    if (b === all()) { rows(t).forEach(r => { const x = box(r); if (x) x.checked = b.checked; }); anchor = null; return sync(); }
    const list = rows(t), i = list.indexOf(b.closest("tr"));
    if (e.shiftKey && anchor != null && list.includes(anchor)) {
      const j = list.indexOf(anchor), [lo, hi] = i < j ? [i, j] : [j, i];
      for (let x = lo; x <= hi; x++) { const c = box(list[x]); if (c) c.checked = b.checked; }
    }
    anchor = list[i]; sync();
  };
  const key = e => { if (e.key === "Escape" && selected().length && !e.target.closest?.(".tb-editing")) { clear(); } };
  const clear = () => { rows(t).forEach(r => { const x = box(r); if (x) x.checked = false; }); anchor = null; return sync(); };
  t.addEventListener("mousedown", down); t.addEventListener("click", click); t.addEventListener("keydown", key); bar?.addEventListener("keydown", key);
  if (bar && !selected().length) { bar.hidden = true; bar.style.opacity = 0; }
  sync({ speak: false });
  return { selected: () => selected().map(keyOf), sync, clear,
    set(keys, on = true) { const want = new Set(keys.map(String)); rows(t).forEach(r => { const x = box(r); if (x && want.has(String(keyOf(r)))) x.checked = on; }); return sync(); },
    toggle(r, shift) { const x = box(r); if (!x) return []; x.checked = !x.checked; if (shift && anchor) click({ target: x, shiftKey: true }); else { anchor = r; return sync(); } },
    destroy() { t.removeEventListener("mousedown", down); t.removeEventListener("click", click); t.removeEventListener("keydown", key); bar?.removeEventListener("keydown", key); } };
}

/* ---------- the whole row is clickable ---------- */
/* the row opens on a click anywhere that isn't a control, isn't the end of a text selection and
   isn't a drag; ⌘/Ctrl-click and middle-click go to the row's real link in a new tab */
export function rowClick(t, open, { link = "a.tb-row-link" } = {}) {
  let down = null;
  const pd = e => { down = { x: e.clientX, y: e.clientY, sel: !getSelection()?.isCollapsed }; };
  const go = e => {
    const r = e.target.closest?.("tbody tr"); if (!r || r.closest("table") !== t || r.hasAttribute("data-tb-state") || r.classList.contains("tb-detail")) return;
    if (e.defaultPrevented || e.button > 1 || e.target.closest(INTERACTIVE) && !e.target.closest(link)) return;   // inner buttons, links, checkboxes keep their click
    const s = getSelection(); if (s && !s.isCollapsed && r.contains(s.anchorNode) || down?.sel) return;          // the user selected text, or was clearing a selection
    if (down && Math.hypot(e.clientX - down.x, e.clientY - down.y) > 4) return;                                  // a drag, not a click
    const a = r.querySelector(link);
    if (a && (e.metaKey || e.ctrlKey || e.button === 1)) { e.preventDefault(); window.open(a.href, "_blank", "noopener"); return; }
    if (e.target.closest(link)) e.preventDefault();
    open(r, e);
  };
  const aux = e => e.button === 1 && go(e);
  t.addEventListener("pointerdown", pd); t.addEventListener("click", go); t.addEventListener("auxclick", aux);
  t.classList.add("tb-clickable");
  return { destroy() { t.removeEventListener("pointerdown", pd); t.removeEventListener("click", go); t.removeEventListener("auxclick", aux); t.classList.remove("tb-clickable"); } };
}

/* ---------- keyboard grid ---------- */
/* role=grid, one tab stop (roving tabindex), arrows, Home/End (Ctrl: whole grid), PageUp/PageDown,
   Enter or F2 to edit or step into the cell's controls, Escape back out, Space selects the row,
   Ctrl/⌘+C copies the cell. One ring is drawn over the active cell and glides between cells */
export function grid(t, { onEdit, pageSize, resize, select, ring: useRing = true } = {}) {
  css();
  const frame = frameOf(t), sc = scrollerOf(t);
  t.setAttribute("role", "grid");
  t.setAttribute("aria-rowcount", String(t.rows.length));
  let at = { r: 0, c: 0 }, kbd = false;
  const ring = useRing ? frame.querySelector(":scope > .tb-ring") ?? frame.appendChild(Object.assign(document.createElement("div"), { className: "tb-ring" })) : null;
  ring?.setAttribute("aria-hidden", "true");
  const matrix = () => [...t.rows].filter(r => !r.hidden && r.closest("table") === t);
  const cellAt = ({ r, c }) => { const row = matrix()[r]; return row?.cells[Math.min(c, row.cells.length - 1)]; };
  const widgets = c => [...c.querySelectorAll(INTERACTIVE)].filter(n => !n.closest(".tb-resize"));
  const target = c => { const w = widgets(c); return w.length === 1 && (c.classList.contains("tb-check") || c.tagName === "TH") ? w[0] : c; };
  const tame = () => { for (const r of matrix()) for (const c of r.cells) { c.tabIndex = -1; widgets(c).forEach(w => w.tabIndex = -1); } const c = cellAt(at); c && (target(c).tabIndex = 0); };
  tame();
  const mo = typeof MutationObserver === "function" ? new MutationObserver(() => { t.setAttribute("aria-rowcount", String(t.rows.length)); tame(); }) : null;
  mo?.observe(t, { childList: true, subtree: true });

  const placeRing = (c, animate) => {
    if (!ring || !c) return [];
    const k = scale(t), f = frame.getBoundingClientRect(), b = c.getBoundingClientRect();
    const to = { x: (b.left - f.left) / k, y: (b.top - f.top) / k, w: b.width / k, h: b.height / k };
    const from = ring._at, show = kbd && t.contains(document.activeElement);
    ring._a?.forEach(a => a.cancel()); ring._a = [];
    Object.assign(ring.style, { transform: `translate(${to.x}px, ${to.y}px)`, width: to.w + "px", height: to.h + "px" });
    const o0 = +getComputedStyle(ring).opacity; ring.style.opacity = show ? 1 : 0;
    if (!reduced() && animate !== false) {
      if (from && show && o0 > 0) ring._a.push(ring.animate([{ transform: `translate(${from.x}px, ${from.y}px)`, width: from.w + "px", height: from.h + "px" }, {}], { duration: T.ring, easing: OUT }));
      if (o0 !== (show ? 1 : 0)) ring._a.push(ring.animate([{ opacity: o0 }, { opacity: show ? 1 : 0 }], { duration: T.ring, easing: OUT }));
    }
    ring._at = to;
    return ring._a;
  };
  /* scroll the cell into view inside the table only, clear of the sticky header and pinned columns */
  const reveal = c => {
    const k = scale(t), s = sc.getBoundingClientRect(), b = c.getBoundingClientRect();
    const top = (t.tHead?.getBoundingClientRect().height ?? 0), pinned = Math.max(0, ...[...c.parentElement.cells].filter(x => x.classList.contains("tb-pin")).map(x => x.getBoundingClientRect().right - s.left));
    if (c.parentElement.parentElement !== t.tHead) {
      if (b.top < s.top + top) sc.scrollTop -= (s.top + top - b.top) / k; else if (b.bottom > s.bottom) sc.scrollTop += (b.bottom - s.bottom) / k;
    }
    if (!c.classList.contains("tb-pin")) { if (b.left < s.left + pinned) sc.scrollLeft -= (s.left + pinned - b.left) / k; else if (b.right > s.right) sc.scrollLeft += (b.right - s.right) / k; }
  };
  const move = (next, o = {}) => {
    const rs = matrix(); next.r = clamp(next.r, 0, rs.length - 1); next.c = clamp(next.c, 0, Math.max(0, rs[next.r].cells.length - 1));
    const prev = cellAt(at), c = cellAt(next); if (!c) return [];
    if (prev) { prev.tabIndex = -1; widgets(prev).forEach(w => w.tabIndex = -1); }
    at = { r: next.r, c: next.c === Math.min(next.c, rs[next.r].cells.length - 1) && rs[next.r].cells.length === 1 ? at.c : next.c };   // a full-width detail row keeps the column
    const tg = target(c); tg.tabIndex = 0;
    if (o.focus !== false) { reveal(c); tg.focus({ preventScroll: true }); }
    return placeRing(c, o.animate);
  };
  const page = () => pageSize ?? Math.max(1, Math.floor((sc.clientHeight - (t.tHead?.offsetHeight ?? 0)) / (rows(t)[0]?.offsetHeight || 40)) - 1);
  const where = n => { const c = n.closest?.("td,th"); const rs = matrix(); const r = rs.indexOf(c?.parentElement); return r < 0 ? null : { r, c: c.cellIndex, cell: c }; };

  const keys = e => {
    kbd = true;
    const w = where(e.target); if (!w) return;
    const inside = e.target !== w.cell && e.target !== target(w.cell);       // focus is in a control inside the cell
    if (inside) { if (e.key === "Escape" && !w.cell.classList.contains("tb-editing")) { e.preventDefault(); move({ r: w.r, c: w.c }); } return; }
    const { r, c } = w, last = matrix().length - 1, ctrl = e.ctrlKey || e.metaKey;
    const go = n => { e.preventDefault(); move(n); };
    switch (e.key) {
      case "ArrowRight": if (e.shiftKey && w.cell.tagName === "TH" && resize) { e.preventDefault(); resize.nudge(c, 1); return placeRing(w.cell, false); } return go({ r, c: c + 1 });
      case "ArrowLeft": if (e.shiftKey && w.cell.tagName === "TH" && resize) { e.preventDefault(); resize.nudge(c, -1); return placeRing(w.cell, false); } return go({ r, c: c - 1 });
      case "ArrowDown": return go({ r: r + 1, c });
      case "ArrowUp": return go({ r: r - 1, c });
      case "Home": return go({ r: ctrl ? 0 : r, c: 0 });
      case "End": return go({ r: ctrl ? last : r, c: matrix()[ctrl ? last : r].cells.length - 1 });
      case "PageDown": return go({ r: Math.min(last, r + page()), c });
      case "PageUp": return go({ r: Math.max(t.tHead ? 1 : 0, r - page()), c });
      case "Enter": case "F2": {
        e.preventDefault();
        if (w.cell.hasAttribute("data-edit")) return onEdit ? onEdit(w.cell) : edit(w.cell, { done: () => move({ r, c }) });
        if (w.cell.tagName === "TH") return w.cell.querySelector(".tb-sorter")?.click();
        const ws = widgets(w.cell); if (ws.length) { ws.forEach(x => x.tabIndex = 0); ws[0].focus(); return; }
        if (e.key === "Enter") w.cell.closest("tr").click();               // a clickable row opens
        return;
      }
      case " ": if (select && w.cell.tagName === "TD") { e.preventDefault(); return select.toggle(w.cell.closest("tr"), e.shiftKey); } return;
      case "c": case "C": if (ctrl && getSelection()?.isCollapsed) { e.preventDefault(); return copy(w.cell); } return;
    }
  };
  const pointer = () => { kbd = false; if (ring) { ring._a?.forEach(a => a.cancel()); ring.style.opacity = 0; } };
  const focusin = e => { const w = where(e.target); if (!w) return; if (w.r !== at.r || w.c !== at.c) move({ r: w.r, c: w.c }, { focus: false }); else placeRing(w.cell); };
  const focusout = e => { if (!t.contains(e.relatedTarget)) placeRing(cellAt(at)); };
  const scrolled = () => placeRing(cellAt(at), false);
  t.addEventListener("keydown", keys); t.addEventListener("pointerdown", pointer); t.addEventListener("focusin", focusin); t.addEventListener("focusout", focusout);
  sc.addEventListener("scroll", scrolled, { passive: true });
  return {
    get active() { return cellAt(at); }, move: (r, c, o) => (kbd = o?.keyboard ?? kbd, move({ r, c }, o)), key: (k, o = {}) => keys({ key: k, target: target(cellAt(at)), preventDefault() {}, ...o }), placeRing,
    destroy() { mo?.disconnect(); t.removeEventListener("keydown", keys); t.removeEventListener("pointerdown", pointer); t.removeEventListener("focusin", focusin); t.removeEventListener("focusout", focusout); sc.removeEventListener("scroll", scrolled); ring?.remove(); },
  };
}

/* ---------- cells ---------- */
/* inline edit: an input laid exactly over the cell's padding box with the same font, size and
   alignment; the value underneath keeps its place (visibility: hidden), so the column, the row and
   everything after them stay still */
export function edit(cell, { commit, done, value } = {}) {
  if (cell.classList.contains("tb-editing")) return;
  let shown = cell.querySelector(".tb-value");
  if (!shown) { shown = document.createElement("span"); shown.className = "tb-value"; shown.append(...cell.childNodes); cell.append(shown); }
  const before = value ?? cell.dataset.value ?? shown.textContent.trim();
  const input = Object.assign(document.createElement("input"), { className: "tb-editor", value: before });
  input.setAttribute("aria-label", cell.closest("table")?.tHead?.rows[0]?.cells[cell.cellIndex]?.textContent.trim() || "Edit");
  cell.classList.add("tb-editing"); cell.append(input); input.focus({ preventScroll: true }); input.select();
  let over = false;
  const finish = async save => {
    if (over) return; over = true;
    input.remove(); cell.classList.remove("tb-editing");
    if (save && input.value !== before) {
      shown.textContent = input.value; cell.dataset.value = input.value;
      try { const out = await commit?.(input.value, cell); if (typeof out === "string") shown.textContent = out; cell.removeAttribute("data-tb-error"); }
      catch (err) { shown.textContent = before; cell.dataset.value = before; cell.setAttribute("data-tb-error", ""); announce(typeof err === "string" ? err : "Couldn't save the change"); }
    }
    done?.(save);
  };
  input.addEventListener("keydown", e => {
    if (e.key === "Enter") { e.preventDefault(); e.stopPropagation(); finish(true); }
    else if (e.key === "Escape") { e.preventDefault(); e.stopPropagation(); finish(false); }
    else if (e.key === "Tab") finish(true);
    else e.stopPropagation();                                              // arrows move the caret, not the grid
  });
  input.addEventListener("blur", () => finish(true));
  return { input, finish };
}
/* copy: the value (data-value or the text) to the clipboard, the cell's tint fades out over 600 ms */
export async function copy(cell, { text = valueOf(cell), say = "Copied" } = {}) {
  try { await navigator.clipboard.writeText(text); } catch { return false; }
  if (!reduced()) cell.animate([{ backgroundColor: "var(--tb-flash, color-mix(in oklab, var(--tb-select, gray) 18%, transparent))" }, { backgroundColor: "transparent" }], { duration: T.flash, easing: OUT, composite: "add" });
  announce(say); return true;
}
/* a tooltip with the full value, only on cells that are actually cut off: after 500 ms of hover,
   at once on keyboard focus */
export function truncation(t, { delay = T.tip } = {}) {
  css();
  let tip, timer, on = null;
  const cut = n => n && n.scrollWidth > n.clientWidth + 1;
  const of = c => c?.querySelector(".tb-trunc") ?? (c?.classList.contains("tb-trunc") ? c : null);
  const hide = () => { clearTimeout(timer); on = null; tip?.remove(); tip = null; };
  const show = c => {
    const n = of(c); if (!cut(n)) return;
    on = c; tip ??= Object.assign(document.createElement("div"), { className: "tb-tip", role: "tooltip" });
    tip.textContent = n.textContent.trim(); (frameOf(t)).append(tip);
    const k = scale(t), f = frameOf(t).getBoundingClientRect(), b = n.getBoundingClientRect();
    Object.assign(tip.style, { left: ((b.left - f.left) / k - 8) + "px", top: ((b.top - f.top) / k - 6) + "px" });
    if (!reduced()) tip.animate([{ opacity: 0 }, { opacity: 1 }], { duration: T.ring, easing: OUT });
  };
  const over = e => { const c = e.target.closest?.("td,th"); if (c === on) return; hide(); if (c && of(c)) timer = setTimeout(() => show(c), delay); };
  const focus = e => { const c = e.target.closest?.("td,th"); hide(); if (c && of(c)) show(c); };
  t.addEventListener("pointerover", over); t.addEventListener("pointerleave", hide); t.addEventListener("focusin", focus); t.addEventListener("focusout", hide);
  scrollerOf(t).addEventListener("scroll", hide, { passive: true });
  return { show, hide, destroy() { hide(); t.removeEventListener("pointerover", over); t.removeEventListener("pointerleave", hide); t.removeEventListener("focusin", focus); t.removeEventListener("focusout", hide); } };
}
/* decimals line up: every number in a column gets the same count of fraction digits, padded with
   hidden zeros (tabular figures, right-aligned), so the points sit in one vertical line */
export function alignDecimals(t) {
  heads(t).forEach((h, i) => {
    const cells = rows(t).map(r => r.cells[i]).filter(c => c?.classList.contains("tb-num"));
    if (!cells.length) return;
    cells.forEach(c => c.querySelector(".tb-pad")?.remove());
    const digits = c => { const v = c.textContent.trim().match(/[.,](\d+)\D*$/); return v && /\d[.,]\d+\D*$/.test(c.textContent.trim()) ? v[1].length : 0; };
    const most = Math.max(...cells.map(digits));
    for (const c of cells) {
      const d = digits(c); if (d >= most || blank(c.textContent.trim())) continue;
      const pad = Object.assign(document.createElement("span"), { className: "tb-pad", textContent: (d ? "" : ".") + "0".repeat(most - d) });
      pad.setAttribute("aria-hidden", "true"); c.append(pad);
    }
  });
}

/* ---------- expandable rows ---------- */
/* the detail row (tr.tb-detail > td[colspan] > .tb-reveal) animates its measured height, so it works
   for any content; no max-height guess. Opening takes 180 ms + 0.4 ms per px (220–360 ms), closing
   0.7× that; the contents fade in from a quarter of the way */
export function expand(row, open, { duration } = {}) {
  const d = detailOf(row); if (!d) return [];
  const inner = d.querySelector(".tb-reveal") ?? d.cells[0], body = inner.firstElementChild;
  open ??= row.getAttribute("aria-expanded") !== "true";
  const k = scale(row), h0 = d.hidden ? 0 : inner.getBoundingClientRect().height / k;
  inner._a?.forEach(a => a.cancel()); inner._a = [];
  row.setAttribute("aria-expanded", String(open));
  row.querySelector(".tb-toggle")?.setAttribute("aria-expanded", String(open));
  d.hidden = false; inner.style.height = "";
  const full = inner.getBoundingClientRect().height / k, h1 = open ? full : 0;
  const D = duration ?? Math.round(clamp(180 + .4 * full, 220, 360) * (open ? 1 : .7));
  if (reduced() || D === 0) { if (!open) d.hidden = true; return []; }
  inner.style.height = h1 + "px"; inner.style.overflow = "clip";
  const a = inner.animate([{ height: h0 + "px" }, { height: h1 + "px" }], { duration: D * (Math.abs(h1 - h0) / (full || 1)) || D, easing: open ? EASE : RETURN });
  inner._a.push(a);
  if (body) inner._a.push(open ? body.animate([{ opacity: 0 }, { opacity: 1 }], { duration: D * .6, delay: D * .25, easing: OUT, fill: "backwards" })
    : body.animate([{ opacity: 1 }, { opacity: 0 }], { duration: D * .5, easing: IN, fill: "forwards" }));
  a.onfinish = () => { inner.style.height = inner.style.overflow = ""; if (!open) d.hidden = true; inner._a.forEach(x => x.cancel()); };
  return inner._a;
}

/* ---------- density ---------- */
/* compact 32, default 36, comfortable 48 px rows. --tb-row is a registered length, so it eases
   (240 ms) instead of snapping, and the row you were reading (focus, or the first one under the
   header) is held at its place on screen through the change */
export function density(t, name, { duration = T.density, persist } = {}) {
  css();
  const sc = scrollerOf(t), k = scale(t);
  const from = getComputedStyle(t).getPropertyValue("--tb-row").trim();
  const top = sc.getBoundingClientRect().top + (t.tHead?.getBoundingClientRect().height ?? 0);
  const anchor = document.activeElement?.closest?.("tbody tr") ?? rows(t).find(r => r.getBoundingClientRect().bottom > top + 1);
  const y0 = anchor?.getBoundingClientRect().top;
  t._tbDensity?.cancel();
  t.dataset.density = name; persist?.set({ density: name });
  const to = getComputedStyle(t).getPropertyValue("--tb-row").trim();
  const hold = () => { if (anchor?.isConnected && sc.scrollTop > 0) sc.scrollTop += (anchor.getBoundingClientRect().top - y0) / k; };
  if (reduced() || duration === 0 || from === to) { hold(); return []; }
  const a = t._tbDensity = t.animate([{ "--tb-row": from }, { "--tb-row": to }], { duration, easing: EASE });
  const loop = () => { if (!t.isConnected || a.playState === "finished" || a.playState === "idle") return; hold(); requestAnimationFrame(loop); };
  if (sc.scrollTop > 0) requestAnimationFrame(loop);
  a.onfinish = hold;
  return [a];
}

/* ---------- states: loading, empty, error, refetch ---------- */
/* skeleton rows built from the columns: the same widths, numbers as short right-aligned bars, a box
   in the checkbox column, text bars of varied but stable lengths */
export function loading(t, { rows: n = 8 } = {}) {
  const tb = t.tBodies[0], hs = heads(t); t.setAttribute("aria-busy", "true");
  tb.querySelectorAll("[data-tb-state]").forEach(r => r.remove());
  if (rows(t).length) return;                                              // data on screen: refetch() keeps it
  for (let i = 0; i < n; i++) {
    const r = tb.insertRow(); r.dataset.tbState = "loading"; r.setAttribute("aria-hidden", "true");
    hs.forEach((h, j) => {
      const c = r.insertCell(); c.className = h.className.replace(/\btb-sorted\b/, "");
      const w = h.classList.contains("tb-check") ? 16 : h.classList.contains("tb-num") ? 36 + (i * 7 + j * 3) % 20 : 45 + (i * 17 + j * 29) % 40;
      c.innerHTML = `<span class="tb-skel" style="width:${h.classList.contains("tb-check") ? "16px" : w + "%"}"></span>`;
    });
  }
}
function stateRow(t, kind, html) {
  const tb = t.tBodies[0]; tb.querySelectorAll("[data-tb-state]").forEach(r => r.remove());
  const r = document.createElement("tr"); r.dataset.tbState = kind;
  r.innerHTML = `<td colspan="${heads(t).length}"><div class="tb-state">${html}</div></td>`;
  return r;
}
const esc = s => String(s ?? "").replace(/[&<>"]/g, c => ({ "&": "&amp;", "<": "&lt;", ">": "&gt;", '"': "&quot;" })[c]);
/* empty: inside the frame, under the header, as tall as a few rows; says why and what to do */
export function empty(t, { title = "Nothing here yet", body = "", action } = {}) {
  t.removeAttribute("aria-busy"); rows(t).forEach(r => { detailOf(r)?.remove(); r.remove(); });
  const r = stateRow(t, "empty", `<b>${esc(title)}</b>${body ? `<span>${esc(body)}</span>` : ""}${action ? `<button type="button" class="tb-btn">${esc(action.label)}</button>` : ""}`);
  t.tBodies[0].append(r); if (action) r.querySelector("button").onclick = action.onClick;
  return r;
}
/* error: a row with the reason and Retry. With rows on screen (a failed refetch) it goes on top and
   the stale rows stay, so nothing the user was looking at disappears */
export function failed(t, { message = "Couldn't load this table.", retry } = {}) {
  t.removeAttribute("aria-busy");
  const r = stateRow(t, "error", `<span>${esc(message)}</span>${retry ? `<button type="button" class="tb-btn">Retry</button>` : ""}`);
  t.tBodies[0].prepend(r); r.setAttribute("role", "row");
  if (retry) r.querySelector("button").onclick = () => { r.remove(); retry(); };
  announce(message);
  return r;
}
/* refetch: the rows stay, aria-busy is set, a thin progress line runs under the header if the work
   takes over 300 ms (and stays at least 500 ms once shown). render(result) puts new rows in; the
   sort is applied again, and selection, expanded rows and the focused cell come back by data-key */
export async function refetch(t, work, render, { sort, select, gridApi } = {}) {
  const frame = frameOf(t), keep = { sel: new Set(select?.selected().map(String)), open: new Set(rows(t).filter(r => r.getAttribute("aria-expanded") === "true").map(r => String(keyOf(r)))) };
  t.setAttribute("aria-busy", "true");
  let line = null, shownAt = 0;
  const timer = setTimeout(() => {
    line = frame.querySelector(":scope > .tb-progress") ?? frame.appendChild(Object.assign(document.createElement("div"), { className: "tb-progress" }));
    line.setAttribute("aria-hidden", "true");
    line.style.top = (t.tHead?.getBoundingClientRect().height ?? 0) / scale(t) + "px"; line.hidden = false; shownAt = performance.now();
  }, T.busy);
  try {
    const data = await work();
    clearTimeout(timer);
    if (line) await new Promise(r => setTimeout(r, Math.max(0, T.minBusy - (performance.now() - shownAt))));
    t.tBodies[0].querySelectorAll("[data-tb-state]").forEach(r => r.remove());
    rows(t).forEach(r => { r._tbOrder = undefined; });
    render(data);
    sort?.apply({ animate: true });
    rows(t).forEach(r => { const k = String(keyOf(r)); if (keep.open.has(k)) expand(r, true, { duration: 0 }); const b = r.querySelector(".tb-check input"); if (b) b.checked = keep.sel.has(k); });
    select?.sync({ speak: false }); alignDecimals(t); pin(t); gridApi?.placeRing(gridApi.active, false);
    return data;
  } catch (err) {
    clearTimeout(timer);
    failed(t, { message: rows(t).length ? "Couldn't refresh. Showing the last loaded rows." : "Couldn't load this table.", retry: () => refetch(t, work, render, { sort, select, gridApi }) });
    throw err;
  } finally { t.removeAttribute("aria-busy"); if (line) line.hidden = true; }
}

/* ---------- all of it, on one table ---------- */
export function table(t, o = {}) {
  css();
  const persist = o.id ? store(o.id) : null, sc = scrollerOf(t);
  if (persist?.get().density) t.dataset.density = persist.get().density;
  const st = stuck(sc);
  const res = o.resize === false ? null : resizable(t, { persist, ...o.resize });
  pin(t);
  const sort = o.sort === false ? null : sortable(t, { persist, ...o.sortOptions });
  const sel = o.select === false || !t.querySelector(".tb-check") ? null : selectable(t, { bar: o.bar, count: o.count });
  const g = o.grid === false ? null : grid(t, { resize: res, select: sel, onEdit: o.onEdit });
  const rc = o.onOpen ? rowClick(t, o.onOpen) : null;
  const tr = truncation(t);
  alignDecimals(t);
  return {
    sort: (key, dir, opt) => sort?.set(key, dir, opt), get sortState() { return sort?.state; },
    select: sel, grid: g, widths: res, expand, density: name => density(t, name, { persist }),
    loading: opt => loading(t, opt), empty: opt => empty(t, opt), failed: opt => failed(t, opt),
    refetch: (work, render) => refetch(t, work, render, { sort, select: sel, gridApi: g }),
    refresh() { sort?.apply({ animate: false }); sel?.sync({ speak: false }); alignDecimals(t); pin(t); },
    destroy() { [st, res, sort, sel, g, rc, tr].forEach(x => x?.destroy()); },
  };
}
