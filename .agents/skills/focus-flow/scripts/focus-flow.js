// focus-flow.js — keyboard accessibility for a whole product: focus that always lands somewhere
// sensible, and a key for every common action. Focus goes back to the trigger when a dialog, menu or
// popover closes (or to a sensible fallback when the trigger is gone), to the next row, the previous
// row or the empty state after a delete, to the new page's h1 after a route change (announced, with
// the scroll restored) and to the main heading after a skip link; toolbars, tab lists and listboxes are
// one tab stop with the arrows inside; modals are modal with inert, not a Tab keydown trap; one focus
// ring glides between elements on its own layer, follows their radius, shows only for :focus-visible
// and never moves on a click. On top of that, shortcuts: j/k to move, Enter or o to open, Esc to go
// back, e to archive, # to delete with an undo window instead of a confirm, x to select, / to search,
// g-then-i sequences, Space to page, ⌘/Ctrl+Enter to send and ? for a sheet of the keys that work
// where focus is, each one announced, hinted, scoped, remappable and switchable off. Pair it with
// focus-flow.css. Zero dependencies, any framework (or none).
//
//   import { ring, modal, returnFocus, leaving, routes, roving, skip, watch, keys, undoable, hint, sheet } from "./focus-flow.js";
//   ring()                                         one gliding ring for the page, keyboard focus only
//   const m = modal(dialog, { trigger })           inert behind, focus in, Escape closes, focus back
//   const back = returnFocus(menuButton); … back()  the trigger, or a sensible fallback if it's gone
//   const land = leaving(row); row.remove(); land()   next row, else previous row, else the empty state
//   const nav = routes(); … render … nav.arrived()  h1 focused, title announced, scroll restored
//   roving(toolbar)                                one tab stop; arrows, Home and End inside
//   skip()                                         skip links focus the main heading, not just scroll
//   if (import.meta.env?.DEV) watch()              warns the moment focus falls to <body>
//
//   keys(list, { "j, ArrowDown": () => rv.next(), "e": { id: "archive", label: "Archive", run, say: "Archived" } })
//   sequence(document, "g i", () => go("/inbox"))  two-key navigation
//   undoable(() => archive(row), () => restore(row), { say: "Archived" })   at once, "Press Z to undo", z works
//   hint(button, "e", { tip: "Archive" })          aria-keyshortcuts + a kbd chip in the tooltip
//   sheet()                                        ? lists the shortcuts that work where focus is
//   shortcuts({ single: false }) · remap("archive", "a")   off switch and the user's own keys (WCAG 2.1.4), kept
//
// Shortcuts never fire while typing in a field or while an IME is composing, use ⌘ on Apple platforms and
// Ctrl elsewhere, refuse the browser's and screen readers' own keys, and announce what they did.
//
// Calls that animate return their Animation objects: pause them and set currentTime to scrub.
// Under prefers-reduced-motion the ring jumps instead of gliding and the skip link appears in
// place; focus still moves exactly the same way, and every announcement is still made.

export const OUT = "cubic-bezier(.2,0,0,1)", IN = "cubic-bezier(.4,0,1,1)";
/* glide: 140 ms + 0.2 ms per px of travel, at most 260 ms; appear grows out of the edge; hide fades */
export const T = { glide: 140, perPx: 0.2, glideMax: 260, appear: 160, hide: 120, repeat: 80, typeahead: 500, announce: 100, sequence: 1200, undo: 5000 };
export const glideFor = px => Math.round(clamp(T.glide + px * T.perPx, T.glide, T.glideMax));

const clamp = (v, a, b) => Math.min(b, Math.max(a, v));
const reduced = () => typeof matchMedia === "function" && matchMedia("(prefers-reduced-motion: reduce)").matches;
const FOCUSABLE = 'a[href],area[href],button,input:not([type="hidden"]),select,textarea,iframe,summary,[tabindex],[contenteditable]:not([contenteditable="false"]),audio[controls],video[controls]';
const TEXTY = 'input:not([type=button],[type=checkbox],[type=radio],[type=range],[type=submit],[type=reset],[type=color],[type=file],[type=image]),textarea,select,[contenteditable]:not([contenteditable="false"]),[role=combobox],[role=textbox],[role=searchbox],[role=spinbutton],[role=slider]';
const STYLE = `.ff-sr{position:absolute;width:1px;height:1px;overflow:hidden;clip-path:inset(50%);white-space:nowrap}
.ff-layer{position:absolute;inset:0;pointer-events:none;z-index:2147483646}
.ff-layer[data-ff-fixed]{position:fixed}
.ff-ring{position:absolute;left:0;top:0;box-sizing:border-box;pointer-events:none;opacity:0;border:var(--ff-ring-width,2px) solid var(--ff-ring,currentColor)}`;
let styled;
function css() {
  if (styled || typeof document === "undefined") return;
  styled = document.createElement("style"); styled.textContent = STYLE; document.head.prepend(styled);
  /* an element's own ring offset and radius: registered so they don't inherit (a radius set on <main> is for <main>) */
  for (const [name, v] of [["--ff-radius", "-1px"], ["--ff-offset", "-999px"]]) try { CSS.registerProperty({ name, syntax: "<length>", inherits: false, initialValue: v }); } catch {}
}
/* rendered and reachable: not display:none, visibility:hidden, inert, disabled or inside a closed <details> */
const rendered = el => el.checkVisibility ? el.checkVisibility({ visibilityProperty: true }) : !!(el.offsetWidth || el.offsetHeight || el.getClientRects().length);
export const canFocus = el => !!el && el.nodeType === 1 && el.isConnected && !el.matches(":disabled") && !el.closest("[inert]") && rendered(el) && (el.matches(FOCUSABLE) || el.tabIndex >= 0);
export const tabbables = (root = document) => [...root.querySelectorAll(FOCUSABLE)].filter(el => el.tabIndex >= 0 && canFocus(el));
const describe = el => {
  if (!el?.tagName) return String(el);
  const name = el.getAttribute("aria-label") ?? el.textContent?.trim().replace(/\s+/g, " ").slice(0, 32);
  return `<${el.tagName.toLowerCase()}${el.id ? `#${el.id}` : ""}${el.classList[0] ? `.${el.classList[0]}` : ""}${name ? ` "${name}"` : ""}>`;
};

/* move focus there, making non-focusable targets (a heading, a region, an empty state) focusable
   for this visit only: tabindex="-1" comes off again on blur, so a click on the text later doesn't
   focus it. preventScroll by default: the caller scrolls on purpose (reveal) or not at all */
export function focus(el, { preventScroll = true, reveal = true } = {}) {
  if (!el || !el.isConnected) return null;
  if (!el.matches(FOCUSABLE) && el.tabIndex < 0) {
    el.setAttribute("tabindex", "-1"); el.setAttribute("data-ff-temp", "");
    el.addEventListener("blur", () => { if (el.hasAttribute("data-ff-temp")) { el.removeAttribute("tabindex"); el.removeAttribute("data-ff-temp"); } }, { once: true });
  }
  el.focus({ preventScroll });
  if (reveal && preventScroll) {                     // only scroll the page when the target is out of view
    const r = el.getBoundingClientRect();
    if (r.bottom < 0 || r.top > innerHeight || r.right < 0 || r.left > innerWidth) el.scrollIntoView({ block: "nearest", inline: "nearest" });
  }
  return el.ownerDocument.activeElement === el ? el : null;
}

/* one polite live region for the whole page */
let live;
export function announce(text) {
  if (typeof document === "undefined" || !text) return;
  if (!live?.isConnected) { css(); live = document.createElement("div"); live.className = "ff-sr"; live.setAttribute("role", "status"); live.setAttribute("aria-live", "polite"); document.body.append(live); }
  live.textContent = ""; setTimeout(() => { live.textContent = text; }, T.announce);
}

/* ---------- the ring: one indicator on its own layer that glides from element to element ---------- */
const radii = (cs, w, h) => ["borderTopLeftRadius", "borderTopRightRadius", "borderBottomRightRadius", "borderBottomLeftRadius"].map(p => {
  const v = String(cs[p]).split(" ")[0], n = parseFloat(v) || 0;
  return Math.min(v.endsWith("%") ? n / 100 * Math.min(w, h) : n, Math.min(w, h) / 2);
});
const kOf = el => { const w = el.offsetWidth; return w ? el.getBoundingClientRect().width / w : 1; };
const num = (v, d = 0) => { const n = parseFloat(v); return Number.isFinite(n) ? n : d; };
let rings = 0;

export function ring({ root = document, host, visible = el => el.matches(":focus-visible") } = {}) {
  css();
  const doc = root.ownerDocument ?? root, scope = root.nodeType === 9 ? root.documentElement : root, base = host ?? doc.body;
  const layer = doc.createElement("div"), el = doc.createElement("div");
  layer.className = "ff-layer"; layer.setAttribute("aria-hidden", "true"); el.className = "ff-ring"; layer.append(el);
  if (!host) layer.setAttribute("data-ff-fixed", "");
  base.append(layer);
  doc.documentElement.setAttribute("data-ff-ring", ""); rings++;
  let target = null, on = false, last = null, anims = [], pointer = false, held = false, raf = 0, still = 0;
  const ro = typeof ResizeObserver === "function" ? new ResizeObserver(() => follow()) : null;

  /* the target's box in viewport px, grown by the ring's offset and width, with its corner radii */
  const measure = t => {
    const r = t.getBoundingClientRect(), cs = getComputedStyle(t), ls = getComputedStyle(el);
    const kt = t.offsetWidth ? r.width / t.offsetWidth : 1, kl = kOf(layer);
    const mine = num(cs.getPropertyValue("--ff-offset"), -999), own = num(cs.getPropertyValue("--ff-radius"), -1);
    const off = (mine > -999 ? mine : num(ls.getPropertyValue("--ff-ring-offset"), 2)) * kl, grow = off + num(ls.borderTopWidth, 2) * kl;
    const rr = own >= 0 ? Array(4).fill(Math.min(own * kt, r.height / 2, r.width / 2)) : radii(cs, r.width / kt, r.height / kt).map(v => v * kt);
    const box = d => ({ x: r.left - d, y: r.top - d, w: r.width + 2 * d, h: r.height + 2 * d, r: rr.map(v => v > 0 ? Math.max(0, v + d) : 0) });
    return { ...box(grow), edge: box(off) };
  };
  /* viewport px → this layer's px (the layer may sit in a zoomed or scaled host) */
  const styleOf = g => {
    const lr = layer.getBoundingClientRect(), k = kOf(layer);
    return { translate: `${((g.x - lr.left) / k).toFixed(2)}px ${((g.y - lr.top) / k).toFixed(2)}px`, width: (g.w / k).toFixed(2) + "px", height: (g.h / k).toFixed(2) + "px",
      borderRadius: g.r.map(v => (v / k).toFixed(2) + "px").join(" ") };
  };
  /* where the ring is drawn right now, mid-glide included, in viewport px */
  const now = () => {
    if (!layer.getClientRects().length) return last;
    const s = getComputedStyle(el), lr = layer.getBoundingClientRect(), k = kOf(layer), [tx = 0, ty = 0] = s.translate === "none" ? [] : s.translate.split(" ").map(parseFloat);
    return { x: lr.left + tx * k, y: lr.top + ty * k, w: num(s.width) * k, h: num(s.height) * k,
      r: ["borderTopLeftRadius", "borderTopRightRadius", "borderBottomRightRadius", "borderBottomLeftRadius"].map(p => num(s[p]) * k) };
  };
  /* modal dialogs and open popovers sit in the top layer, above any z-index: the ring goes in with them */
  const lift = t => {
    let top = null;
    try { top = t.closest("dialog:modal, [popover]:popover-open"); } catch { top = t.closest("dialog[open]"); }
    const want = top ?? base;
    if (layer.parentElement === want) return;
    want.append(layer);
    top || host ? layer.removeAttribute("data-ff-fixed") : layer.setAttribute("data-ff-fixed", "");
  };

  function show(t, { instant = false } = {}) {
    const was = on ? now() : null, o0 = on ? +getComputedStyle(el).opacity : 0;
    anims.forEach(a => a.cancel()); anims = [];
    ro?.disconnect(); lift(t); ro?.observe(t);
    const g = measure(t);
    Object.assign(el.style, styleOf(g), { opacity: 1 });
    target = t; on = true; last = g;
    follow();
    if (instant || reduced()) return anims;
    const k = kOf(layer);
    if (was && o0 > .01) {
      const d = Math.hypot(g.x + g.w / 2 - was.x - was.w / 2, g.y + g.h / 2 - was.y - was.h / 2) / k;
      if (d < .5 && Math.abs(g.w - was.w) < .5 && Math.abs(g.h - was.h) < .5) return anims;
      anims.push(el.animate([{ ...styleOf(was), opacity: o0 }, { opacity: 1 }], { duration: held ? T.repeat : glideFor(d), easing: OUT }));   // a held key: short glides that chase it
    } else anims.push(el.animate([{ ...styleOf(g.edge), opacity: 0 }, { opacity: 1 }], { duration: T.appear, easing: OUT }));
    return anims;
  }
  function hide(instant = false) {
    if (!on) return [];
    const at = now(), o0 = +getComputedStyle(el).opacity;
    anims.forEach(a => a.cancel()); anims = [];
    on = false; target = null; ro?.disconnect();
    if (at) Object.assign(el.style, styleOf(at));      // fade out where it is, mid-glide included
    el.style.opacity = 0;
    if (!instant && !reduced() && o0 > 0) anims.push(el.animate([{ opacity: o0 }, { opacity: 0 }], { duration: T.hide, easing: OUT }));
    return anims;
  }
  /* follow the target while it moves (scroll, layout, a surface scaling in); stops once it holds still */
  function update() {
    if (!on || !target) return false;
    if (!target.isConnected || !rendered(target)) { hide(); return false; }
    const g = measure(target);
    if (last && ["x", "y", "w", "h"].every(p => Math.abs(g[p] - last[p]) < .1)) return false;
    last = g; Object.assign(el.style, styleOf(g)); return true;
  }
  function follow() { still = 0; if (!raf && typeof requestAnimationFrame === "function") raf = requestAnimationFrame(tick); }
  function tick() { raf = 0; if (!on) return; still = update() ? 0 : still + 1; if (still < 20) raf = requestAnimationFrame(tick); }

  const inScope = n => !!n && n.nodeType === 1 && scope.contains(n);
  const down = () => { pointer = true; hide(true); };               // a click: the ring leaves at once, never glides
  const key = e => { pointer = false; held = !!e.repeat; };
  const focusin = e => {
    const t = e.target;
    if (!inScope(t)) { hide(); return; }
    if (!visible(t)) { hide(true); return; }
    show(t, { instant: pointer });                    // fields focused by a click show the ring in place
  };
  const focusout = e => {
    if (!on || e.relatedTarget || !doc.hasFocus()) return;     // the next focusin decides; a background window keeps it
    queueMicrotask(() => { const a = (root.nodeType === 11 ? root.activeElement : null) ?? doc.activeElement; if (!a || a === doc.body || root.nodeType === 11 && !root.activeElement) hide(); });
  };
  const opts = { capture: true, passive: true }, fx = root.nodeType === 11 ? root : doc;   // a shadow root sees its own targets
  doc.addEventListener("pointerdown", down, opts); doc.addEventListener("keydown", key, opts);
  fx.addEventListener("focusin", focusin, true); fx.addEventListener("focusout", focusout, true);
  doc.addEventListener("scroll", follow, opts); doc.addEventListener("transitionrun", follow, opts); doc.addEventListener("animationstart", follow, opts);
  doc.defaultView?.addEventListener("resize", follow, { passive: true });
  const a = root.nodeType === 11 ? root.activeElement : doc.activeElement;
  if (inScope(a) && a !== doc.body && visible(a)) show(a, { instant: true });
  return {
    el, layer, show, hide, update, get target() { return target; },
    destroy() {
      anims.forEach(x => x.cancel()); ro?.disconnect(); if (raf) cancelAnimationFrame(raf);
      doc.removeEventListener("pointerdown", down, opts); doc.removeEventListener("keydown", key, opts);
      fx.removeEventListener("focusin", focusin, true); fx.removeEventListener("focusout", focusout, true);
      doc.removeEventListener("scroll", follow, opts); doc.removeEventListener("transitionrun", follow, opts); doc.removeEventListener("animationstart", follow, opts);
      doc.defaultView?.removeEventListener("resize", follow);
      layer.remove(); if (--rings <= 0) { rings = 0; doc.documentElement.removeAttribute("data-ff-ring"); }
    },
  };
}

/* ---------- return focus: the trigger, or the nearest sensible place when it's gone ---------- */
const ITEM = "[data-key],[data-ff-key],li,tr,[role=row],[role=listitem],[role=option],[role=treeitem],[role=article],article";
const usable = el => canFocus(el);
const keyOf = el => el?.getAttribute?.("data-key") ?? el?.getAttribute?.("data-ff-key") ?? el?.id ?? null;
const byKey = (k, doc = document) => !k ? null : doc.querySelector(`[data-key="${CSS.escape(k)}"],[data-ff-key="${CSS.escape(k)}"]`) ?? doc.getElementById(k);
/* the control at the same place in another item: same aria-label shape, else the same index among
   focusables, else the item itself (if it takes focus), else its first focusable */
function counterpart(item, ctl, other) {
  if (!other) return null;
  if (!ctl || ctl === item) return usable(other) ? other : tabbables(other)[0] ?? other;
  const all = [...item.querySelectorAll(FOCUSABLE)], i = all.indexOf(ctl), theirs = [...other.querySelectorAll(FOCUSABLE)].filter(canFocus);
  const role = ctl.getAttribute("data-ff-role") ?? ctl.getAttribute("data-action");
  return (role && theirs.find(e => (e.getAttribute("data-ff-role") ?? e.getAttribute("data-action")) === role))
    ?? (theirs[i]?.tagName === ctl.tagName ? theirs[i] : null) ?? (usable(other) ? other : theirs[0] ?? other);
}

export function returnFocus(trigger = document.activeElement, { fallback } = {}) {
  const doc = trigger?.ownerDocument ?? document;
  const chain = []; for (let n = trigger?.parentElement; n && n !== doc.documentElement; n = n.parentElement) chain.push(n);
  const item = trigger?.closest?.(ITEM), key = trigger?.id || trigger?.getAttribute?.("data-ff-key");
  const list = item?.parentElement, siblings = list ? [...list.children].filter(c => c !== item && c.matches(ITEM)) : [];
  const after = siblings.filter(c => item.compareDocumentPosition(c) & Node.DOCUMENT_POSITION_FOLLOWING).map(keyOf).filter(Boolean);
  const before = siblings.filter(c => item.compareDocumentPosition(c) & Node.DOCUMENT_POSITION_PRECEDING).reverse().map(keyOf).filter(Boolean);
  return function restore() {
    const pick = () => {
      if (usable(trigger)) return trigger;                                         // 1. the trigger itself
      const again = key && (doc.getElementById(key) ?? doc.querySelector(`[data-ff-key="${CSS.escape(key)}"]`));
      if (usable(again)) return again;                                             // 2. the same control, re-rendered
      const f = typeof fallback === "function" ? fallback() : typeof fallback === "string" ? doc.querySelector(fallback) : fallback;
      if (f?.isConnected) return f;                                                // 3. what the caller says
      if (item && !item.isConnected) {                                             // 4. its item is gone: the next one, else the previous
        for (const k of [...after, ...before]) { const o = byKey(k, doc); if (o?.isConnected && rendered(o)) return counterpart(item, trigger, o); }
      }
      for (const n of chain) if (n.isConnected && rendered(n) && !n.closest("[inert]")) {   // 5. the nearest ancestor still on screen
        if (n === doc.body || n.matches("main,[role=main]")) return n.querySelector("h1") ?? n;
        if (usable(n)) return n;
        if (n.matches("section,[role=region],[role=dialog],dialog,form,nav,aside,ul,ol,[role=list],[role=listbox],[role=grid],table"))
          return n.querySelector("h1,h2,h3,h4,[role=heading]") ?? n;
      }
      return doc.querySelector("main h1, h1") ?? doc.querySelector("main,[role=main]");
    };
    const t = pick();
    return t ? focus(t) : null;
  };
}

/* ---------- modal: inert outside, focus in, Escape out, focus back ---------- */
export function modal(el, { trigger = document.activeElement, initial, fallback, within, dismiss = true, onClose } = {}) {
  const doc = el.ownerDocument, back = returnFocus(trigger, { fallback }), made = [], stop = within ?? doc.body;
  const native = el.tagName === "DIALOG";
  if (native) { if (!el.open) el.showModal(); }
  else {
    el.hidden = false;
    if (!el.hasAttribute("role")) el.setAttribute("role", "dialog");
    el.setAttribute("aria-modal", "true");
    /* everything outside the dialog: the siblings of the dialog and of each of its ancestors */
    for (let n = el; n && n !== stop && n.parentElement; n = n.parentElement)
      for (const s of n.parentElement.children)
        if (s !== n && !s.inert && !s.matches("script,style,template,link,[aria-live],[role=status],[role=alert],.ff-layer")) { s.inert = true; made.push(s); }
  }
  const pickInitial = () => {
    const given = typeof initial === "string" ? el.querySelector(initial) : initial;
    if (given) return given;
    const all = tabbables(el);
    return el.querySelector("[autofocus]") ?? all.find(e => e.matches(TEXTY)) ?? all.find(e => !e.matches("[data-ff-dismiss],[aria-label=Close],[aria-label=close]")) ?? all[0] ?? el;
  };
  focus(pickInitial());
  let open = true;
  const keydown = e => { if (e.key === "Escape" && dismiss && open) { e.preventDefault(); e.stopPropagation(); close(); } };
  const cancel = e => { e.preventDefault(); if (dismiss) close(); };
  el.addEventListener("keydown", keydown);
  if (native) el.addEventListener("cancel", cancel);
  /* close: the dialog stops taking focus, the page wakes up, focus goes back at the start of the
     exit (not after it), then onClose runs the exit and the dialog hides */
  function close({ restore = true } = {}) {
    if (!open) return Promise.resolve();
    open = false; el.inert = true;
    made.forEach(s => { s.inert = false; }); made.length = 0;
    el.removeEventListener("keydown", keydown); el.removeEventListener("cancel", cancel);
    const landed = restore ? back() : null;
    const done = () => { if (native) el.close(); else el.hidden = true; el.inert = false; return landed; };
    return onClose ? Promise.resolve(onClose(el)).then(done) : Promise.resolve(done());
  }
  return { close, get open() { return open; }, restore: back };
}

/* ---------- leaving: focus moves off an item before it goes ---------- */
export function leaving(item, { items, within, empty, focus: force } = {}) {
  const doc = item.ownerDocument, active = doc.activeElement;
  const had = force ?? (item === active || item.contains(active));
  const box = within ?? item.parentElement;
  const all = () => [...(items ? box.querySelectorAll(items) : box.children)].filter(c => c !== item && !item.contains(c) && !c.contains(item) && !c.hasAttribute("data-ff-leaving") && rendered(c));
  const list = all();
  const next = list.find(c => item.compareDocumentPosition(c) & Node.DOCUMENT_POSITION_FOLLOWING);
  const prev = list.filter(c => item.compareDocumentPosition(c) & Node.DOCUMENT_POSITION_PRECEDING).at(-1);
  const keys = [next, prev].map(keyOf), ctl = had ? active : null, nodes = [next, prev];
  item.setAttribute("data-ff-leaving", "");               // a second delete during the exit skips this one
  let landed = null;
  if (had && (next || prev)) landed = focus(counterpart(item, ctl, next ?? prev));
  return function land() {
    if (!had) return null;
    const a = doc.activeElement;
    if (a && a !== doc.body && a.isConnected && !item.contains(a) && a !== item) return a;   // already there
    for (const [i, k] of keys.entries()) {                // the neighbours, or what re-rendered in their place (same key)
      const o = nodes[i]?.isConnected ? nodes[i] : byKey(k, doc);
      if (o?.isConnected && rendered(o) && o !== item) return focus(counterpart(item, ctl, o));
    }
    const e = typeof empty === "function" ? empty() : typeof empty === "string" ? doc.querySelector(empty) : empty;
    if (e?.isConnected) return focus(tabbables(e)[0] ?? e.querySelector("h1,h2,h3,h4,[role=heading]") ?? e);   // the empty state, its action first
    const head = box?.isConnected && (box.getAttribute("aria-labelledby") && doc.getElementById(box.getAttribute("aria-labelledby")));
    return focus(head || (box?.isConnected ? box : doc.querySelector("main h1, h1")));
  };
}

/* ---------- routes: focus, announcement and scroll after a client-side navigation ---------- */
export function routes({ main = "main, [role=main]", heading = "[data-ff-route-focus], h1", announce: say = true, scroll = true, key = () => location.pathname + location.search } = {}) {
  const store = (() => { try { return JSON.parse(sessionStorage.getItem("ff:routes") || "{}"); } catch { return {}; } })();
  const persist = () => { try { sessionStorage.setItem("ff:routes", JSON.stringify(store)); } catch {} };
  let pop = false, moving = false, link = null;
  if (scroll && "scrollRestoration" in history) history.scrollRestoration = "manual";
  const save = () => { if (moving) return; store[key()] = { x: scrollX, y: scrollY, link }; persist(); };
  const onPop = () => { pop = true; moving = true; };
  const onClick = e => { const a = e.target.closest?.("a[href]"); if (a && a.origin === location.origin) { link = a.getAttribute("href"); save(); moving = true; } };
  let tick = 0; const onScroll = () => { if (!tick) tick = requestAnimationFrame(() => { tick = 0; save(); }); };
  /* routers call pushState themselves: save the outgoing page before the URL changes */
  const push = history.pushState, replace = history.replaceState;
  history.pushState = function (...a) { save(); moving = true; return push.apply(this, a); };
  history.replaceState = function (...a) { return replace.apply(this, a); };
  addEventListener("popstate", onPop); addEventListener("scroll", onScroll, { passive: true }); addEventListener("pagehide", save);
  document.addEventListener("click", onClick, true);
  return {
    save,
    /* after the new page has rendered (and after its view transition, if any) */
    arrived({ root, target, title, restore = scroll } = {}) {
      const back = pop, saved = store[key()]; pop = false; moving = false;
      const where = typeof root === "string" ? document.querySelector(root) : root ?? document.querySelector(main) ?? document.body;
      if (restore) {
        const hash = location.hash && document.getElementById(decodeURIComponent(location.hash.slice(1)));
        if (back && saved) scrollTo(saved.x, saved.y); else if (hash) hash.scrollIntoView(); else scrollTo(0, 0);
      }
      const prior = back && saved?.link ? where.querySelector(`a[href="${CSS.escape(saved.link)}"]`) ?? document.querySelector(`a[href="${CSS.escape(saved.link)}"]`) : null;
      const t = (typeof target === "string" ? where.querySelector(target) : target) ?? prior ?? where.querySelector(heading) ?? where;
      const landed = focus(t, { reveal: false });
      if (say) announce(title ?? (document.title || where.querySelector("h1")?.textContent?.trim()));
      link = null;
      return landed;
    },
    destroy() {
      history.pushState = push; history.replaceState = replace;
      removeEventListener("popstate", onPop); removeEventListener("scroll", onScroll); removeEventListener("pagehide", save);
      document.removeEventListener("click", onClick, true);
    },
  };
}

/* ---------- roving tabindex: one tab stop per group, arrows inside ---------- */
const ROLE_AXIS = { menu: "vertical", listbox: "vertical", tree: "vertical", radiogroup: "both", grid: "both", tablist: "horizontal", toolbar: "horizontal", menubar: "horizontal" };
export function roving(box, { items = "[role=tab],[role=menuitem],[role=menuitemcheckbox],[role=menuitemradio],[role=option],[role=radio],[role=treeitem],[role=row],button,a[href],input,select,[data-ff-item]",
  orientation, wrap, cols, typeahead, activate = "manual", onMove } = {}) {
  const role = box.getAttribute("role");
  const axis = orientation ?? box.getAttribute("aria-orientation") ?? ROLE_AXIS[role] ?? "horizontal";
  const loop = wrap ?? !cols;
  const find = typeahead ?? /^(menu|menubar|listbox|tree)$/.test(role ?? "");
  box.setAttribute("data-ff-roving", "");
  const list = () => [...box.querySelectorAll(items)].filter(e => e.closest("[data-ff-roving]") === box && !e.matches(":disabled") && !e.hidden && rendered(e) && !e.closest("[inert]"));
  let l = list(), active = l.find(e => e.getAttribute("aria-selected") === "true" || e.getAttribute("aria-checked") === "true" || e.getAttribute("aria-current")) ?? l.find(e => e.tabIndex === 0 && e.hasAttribute("tabindex")) ?? l[0];
  let at = Math.max(0, l.indexOf(active)), buf = "", bufAt = 0;
  const sync = () => {
    l = list();
    if (!l.includes(active)) active = l[Math.min(at, l.length - 1)];   // the active one left: its neighbour takes the stop
    at = Math.max(0, l.indexOf(active));
    l.forEach(e => e.setAttribute("tabindex", e === active ? "0" : "-1"));
  };
  sync();
  function move(to, { focus: f = true } = {}) {
    const t = typeof to === "number" ? list()[to] : to;
    if (!t) return null;
    active = t; sync();
    if (f) focus(t);
    if (activate === "focus" && f) t.click();
    onMove?.(t);
    return t;
  }
  const keydown = e => {
    if (e.defaultPrevented || e.altKey || e.metaKey) return;
    const from = e.target.closest?.(items);
    if (!from || from.closest("[data-ff-roving]") !== box) return;
    if (from.matches(TEXTY) && /^(ArrowLeft|ArrowRight|Home|End)$/.test(e.key)) return;   // the caret owns those
    const n = (l = list()).length, i = l.indexOf(from); if (i < 0 || !n) return;
    const rtl = getComputedStyle(box).direction === "rtl";
    const step = { ArrowRight: rtl ? -1 : 1, ArrowLeft: rtl ? 1 : -1, ArrowDown: cols ?? 1, ArrowUp: -(cols ?? 1) }[e.key];
    const allowed = { ArrowRight: axis !== "vertical", ArrowLeft: axis !== "vertical", ArrowDown: axis !== "horizontal", ArrowUp: axis !== "horizontal" }[e.key];
    let j = null;
    if (step && allowed) { j = i + step; j = loop ? (j + n) % n : cols && Math.abs(step) === cols && (j < 0 || j >= n) ? i : clamp(j, 0, n - 1); }   // a grid row past the edge stays put
    else if (e.key === "Home" && !e.ctrlKey) j = 0;
    else if (e.key === "End" && !e.ctrlKey) j = n - 1;
    else if (find && e.key.length === 1 && /\S/.test(e.key) && !e.ctrlKey) {
      const t = e.timeStamp || performance.now(); buf = t - bufAt > T.typeahead ? e.key.toLowerCase() : buf + e.key.toLowerCase(); bufAt = t;
      const name = x => (x.getAttribute("aria-label") ?? x.textContent ?? "").trim().toLowerCase();
      const order = [...l.slice(i + (buf.length === 1 ? 1 : 0)), ...l.slice(0, i + (buf.length === 1 ? 1 : 0))];
      const hit = order.find(x => name(x).startsWith(buf)); if (hit) j = l.indexOf(hit);
    }
    if (j == null) return;
    e.preventDefault();                                   // an arrow at the end never scrolls the page either
    if (j !== i) move(l[j]);
  };
  const focusin = e => { inside = true; const t = e.target.closest?.(items); if (t && list().includes(t) && t !== active) { active = t; sync(); } };
  /* items come and go: one of them always keeps the tab stop, and if the focused one was removed
     (focus fell to <body>), its neighbour takes focus */
  let inside = false;
  const focusout = e => { if (e.relatedTarget && !box.contains(e.relatedTarget)) inside = false; };
  const mo = typeof MutationObserver === "function" ? new MutationObserver(() => {
    const lost = inside && (document.activeElement === document.body || !document.activeElement);
    sync(); if (lost && active) focus(active);
  }) : null;
  mo?.observe(box, { childList: true, subtree: true, attributes: true, attributeFilter: ["disabled", "hidden", "inert"] });
  box.addEventListener("focusout", focusout);
  box.addEventListener("keydown", keydown); box.addEventListener("focusin", focusin);
  return {
    move, items: list, get active() { return active; }, sync,
    next(by = 1) { const l = list(), i = Math.max(0, l.indexOf(active)), j = loop ? (i + by + l.length) % l.length : clamp(i + by, 0, l.length - 1); return move(l[j]); },
    prev(by = 1) { return this.next(-by); },
    key(name, init = {}) { const t = document.activeElement && box.contains(document.activeElement) ? document.activeElement : active; t?.dispatchEvent(new KeyboardEvent("keydown", { key: name, bubbles: true, cancelable: true, ...init })); },
    destroy() { mo?.disconnect(); box.removeEventListener("keydown", keydown); box.removeEventListener("focusin", focusin); box.removeEventListener("focusout", focusout); box.removeAttribute("data-ff-roving"); },
  };
}

/* ---------- skip links: focus the target's heading, scroll only if it's out of view ---------- */
export function skip({ root = document, selector = "a.ff-skip, a[data-ff-skip]" } = {}) {
  const click = e => {
    const a = e.target.closest?.(selector); if (!a) return;
    const id = decodeURIComponent((a.getAttribute("href") ?? "").replace(/^#/, ""));
    const t = id && (root.getElementById?.(id) ?? root.querySelector?.(`#${CSS.escape(id)}`) ?? document.getElementById(id));
    if (!t) return;
    e.preventDefault();                                  // the URL keeps its route; a hash would be read as one
    const h = t.matches("main,[role=main],[role=region],section,article") ? t.querySelector("[data-ff-route-focus], h1, h2") ?? t : t;
    focus(h);
  };
  root.addEventListener("click", click);
  return { destroy() { root.removeEventListener("click", click); } };
}

/* ---------- keys: a key for every common action ---------- */
/* ⌘ on Apple platforms, Ctrl elsewhere. platform("mac") forces it (a demo, a test); platform() reads it */
let plat = null;
export const isMac = () => plat ? plat === "mac" : typeof navigator !== "undefined" && /Mac|iPhone|iPad|iPod/.test(navigator.userAgentData?.platform ?? navigator.platform ?? "");
export function platform(p) { if (p !== undefined) plat = p; return isMac() ? "mac" : "other"; }
const ALIAS = { return: "enter", esc: "escape", space: " ", spacebar: " ", up: "arrowup", down: "arrowdown", left: "arrowleft", right: "arrowright", del: "delete", plus: "+", cmd: "meta", command: "meta", option: "alt", opt: "alt", control: "ctrl" };
const sym = k => k.length === 1 && !/[a-z0-9 ]/.test(k);                 // "#", "?", "/": the character is the key, shift is implied
/* "mod+Enter" → "meta+enter" (Mac) or "ctrl+enter"; "Shift+X" → "shift+x"; "#" → "#" */
export function chord(str) {
  const raw = String(str).trim(), parts = raw === "+" ? ["+"] : raw.split("+").map(s => s.trim().toLowerCase()).filter(Boolean);
  let key = parts.pop() ?? ""; key = ALIAS[key] ?? key;
  const m = new Set(parts.map(p => p === "mod" ? (isMac() ? "meta" : "ctrl") : ALIAS[p] ?? p));
  if (sym(key)) m.delete("shift");
  return ["ctrl", "alt", "shift", "meta"].filter(x => m.has(x)).concat(key).join("+");
}
function chordOf(e) {
  let key = String(e.key ?? "");
  if (!key || key === "Unidentified" || key === "Dead" || /^(shift|control|alt|meta|os|capslock)$/i.test(key)) return "";
  if (e.altKey && /^Key[A-Z]$|^Digit\d$/.test(e.code ?? "")) key = e.code.slice(-1);    // ⌥ turns letters into other characters
  key = key.toLowerCase();
  return [e.ctrlKey && "ctrl", e.altKey && "alt", e.shiftKey && !sym(key) && "shift", e.metaKey && "meta"].filter(Boolean).concat(key).join("+");
}
const single = c => c.split(" ").every(p => !/(^|\+)(ctrl|alt|meta)\+/.test(p) && p.replace(/^shift\+/, "").length === 1);
/* keys a page must never take: the browser's own, and VoiceOver's Control+Option (NVDA and JAWS use Insert or Caps Lock, which pages don't see) */
const RESERVED = /^(?:(?:ctrl|meta)\+(?:t|w|n|q|l|r|f|p|h|j|d|tab|shift\+tab|shift\+t|shift\+n|shift\+w|[0-9]|arrowleft|arrowright|\[|\])|alt\+(?:arrowleft|arrowright|home|f4|d)|ctrl\+alt\+.*|tab|shift\+tab|f5|f6|f11|f12|ctrl\+shift\+i|meta\+alt\+i)$/;
const GLYPH = { meta: "⌘", ctrl: "⌃", alt: "⌥", shift: "⇧", enter: "↵", escape: "esc", backspace: "⌫", delete: "⌦", arrowup: "↑", arrowdown: "↓", arrowleft: "←", arrowright: "→", " ": "Space", tab: "⇥", pageup: "PgUp", pagedown: "PgDn", home: "Home", end: "End" };
const WORD = { meta: "Win", ctrl: "Ctrl", alt: "Alt", shift: "Shift", enter: "Enter", escape: "Esc", backspace: "Backspace", delete: "Del", arrowup: "↑", arrowdown: "↓", arrowleft: "←", arrowright: "→", " ": "Space", tab: "Tab", pageup: "PgUp", pagedown: "PgDn", home: "Home", end: "End" };
const cap = k => k.length === 1 ? k.toUpperCase() : k[0].toUpperCase() + k.slice(1);
/* the keys of one chord, as the platform names them: ["⌘", "↵"] or ["Ctrl", "Enter"] */
export const keyNames = combo => chord(combo).split("+").map(p => (isMac() ? GLYPH : WORD)[p] ?? cap(p));
/* "mod+enter" → "⌘↵" or "Ctrl+Enter"; "g i" → "G then I" */
export const format = combo => String(combo).trim().split(/\s+/).map(c => keyNames(c).join(isMac() ? "" : "+")).join(" then ");
/* <kbd> chips: one per key, "then" between the steps of a sequence */
export const kbd = combo => String(combo).trim().split(/\s+/).map(c => keyNames(c).map(k => `<kbd>${k.replace(/[<&]/g, x => x === "<" ? "&lt;" : "&amp;")}</kbd>`).join("")).join('<span class="ff-then">then</span>');
/* aria-keyshortcuts names keys the way the spec does: Control, Meta, Shift, Alt, Enter, ArrowDown… */
const ariaOf = combo => String(combo).split(",").map(c => c.trim().split(/\s+/).map(s => chord(s).split("+").map(p => ({ ctrl: "Control", meta: "Meta", alt: "Alt", shift: "Shift", " ": "Space" })[p] ?? (p.length === 1 ? p.toUpperCase() : p.replace(/^arrow/, "Arrow").replace(/^./, x => x.toUpperCase()))).join("+")).join(" ")).join(" ");

/* settings: single-key shortcuts on or off, and the user's own keys per action; kept in localStorage */
const STORE = "ff:keys", scopes = new Set();
let prefs = (() => { try { return { single: true, map: {}, ...JSON.parse(localStorage.getItem(STORE) || "{}") }; } catch { return { single: true, map: {} }; } })();
const save = () => { try { localStorage.setItem(STORE, JSON.stringify(prefs)); } catch {} scopes.forEach(c => c.rebuild()); };
/* shortcuts() → { single, map }; shortcuts({ single: false }) turns every single-character shortcut off (WCAG 2.1.4) */
export function shortcuts(next) { if (next) { prefs = { ...prefs, ...next, map: { ...prefs.map, ...next.map } }; save(); } return { ...prefs, map: { ...prefs.map } }; }
/* remap("archive", "a") gives the action its own key; remap("archive", null) turns it off; remap("archive") restores the default */
export function remap(id, combo) { const map = { ...prefs.map }; if (combo === undefined) delete map[id]; else map[id] = combo; prefs = { ...prefs, map }; save(); }

const FIELD = TEXTY + ",[contenteditable]";
const OWNS_SPACE = "button,a[href],input,select,textarea,summary,[role=button],[role=checkbox],[role=switch],[role=radio],[role=tab],[role=menuitem],[role=menuitemcheckbox],[role=menuitemradio]";
const OWNS_ENTER = "button,a[href],input,select,textarea,summary,[role=button],[role=link],[role=menuitem],[role=tab]";
const typingIn = e => { const t = e.composedPath?.()[0] ?? e.target; return !!(t?.closest?.(FIELD) || t?.isContentEditable); };
const topModal = () => [...document.querySelectorAll("dialog[open], [aria-modal=true]")].filter(d => !d.hidden && !d.inert && rendered(d)).at(-1);

/* keys(scope, { "j, ArrowDown": next, e: { id: "archive", label: "Archive", run, say: "Archived" } }, { group })
   one listener on the scope: its keys work while focus is inside it (document: anywhere), the innermost
   scope answers first, and with a modal open only the modal's own keys work */
export function keys(scope = document, map = {}, { group } = {}) {
  const doc = scope.ownerDocument ?? scope, where = scope.nodeType === 9 ? doc : scope;
  let bindings = [], byCombo = new Map(), prefixes = new Set(), pending = null, pendingAt = 0;
  const defs = Object.entries(map).map(([combos, v]) => {
    const b = typeof v === "function" ? { run: v } : { ...v };
    b.defaults = combos.split(",").map(s => s.trim()).filter(Boolean);
    b.id ??= (b.label ?? b.defaults[0]).toLowerCase().replace(/\s+/g, "-");
    b.group ??= group;
    return b;
  });
  function rebuild() {
    byCombo = new Map(); prefixes = new Set();
    bindings = defs.map(b => {
      const own = Object.hasOwn(prefs.map, b.id) ? prefs.map[b.id] : undefined;
      const combos = (own === undefined ? b.defaults : own ? String(own).split(",").map(s => s.trim()) : []).filter(c => {
        const ok = c.split(/\s+/).every(p => !RESERVED.test(chord(p)));
        if (!ok && typeof console !== "undefined") console.warn(`[focus-flow] "${c}" belongs to the browser or a screen reader; ${b.id} won't use it.`);
        return ok;
      });
      const norm = combos.map(c => c.split(/\s+/).map(chord).join(" "));
      norm.forEach(c => { byCombo.set(c, b); if (c.includes(" ")) prefixes.add(c.split(" ")[0]); });
      return { ...b, combos, norm };
    });
  }
  rebuild();
  const onKey = e => {
    if (e.defaultPrevented || e.__ff) return;
    if (e.isComposing || e.keyCode === 229) return;                       // an IME is composing: every key is the user's
    const c = chordOf(e); if (!c) return;
    const m = topModal(); if (m && !m.contains(scope.nodeType === 9 ? doc.body : scope)) return;
    const now = e.timeStamp || performance.now(), typing = typingIn(e);
    let b = pending && now - pendingAt < T.sequence ? byCombo.get(pending + " " + c) : null;
    if (!b) {
      b = byCombo.get(c);
      if (!b && prefixes.has(c) && !typing && prefs.single) { pending = c; pendingAt = now; e.__ff = true; return; }
    }
    pending = null;
    if (!b) return;
    if (typing && !b.inputs) return;                                       // typing an "e" never archives
    if (!prefs.single && single(c)) return;
    if (e.repeat && !b.repeat) return;                                     // only movement repeats while held
    const t = e.target;
    if (/(^|\+) $/.test(c) && t?.closest?.(OWNS_SPACE)) return;            // Space presses the button it's on
    if (c === "enter" && t?.closest?.(OWNS_ENTER)) return;                 // Enter activates the control it's on
    if (b.when && !b.when(e)) return;
    e.__ff = true; e.preventDefault();
    const out = b.run(e, t);
    const words = typeof b.say === "function" ? b.say(out, e) : b.say;
    if (words) announce(words);
  };
  where.addEventListener("keydown", onKey);
  const api = {
    scope, rebuild,
    bindings: () => bindings.filter(b => b.combos.length).map(({ id, label, group, combos }) => ({ id, label, group, combos })),
    trigger(id, e) { const b = bindings.find(x => x.id === id); return b?.run(e, document.activeElement); },
    destroy() { where.removeEventListener("keydown", onKey); scopes.delete(api); },
  };
  scopes.add(api);
  return api;
}
export const sequence = (scope, combo, run, opts) => keys(scope, { [combo]: run }, opts);

/* hint(el, "e", { tip: "Archive" }): aria-keyshortcuts, a <kbd> chip inside the control, and its tooltip */
export function hint(el, combo, { tip, chip = !tip } = {}) {
  css();
  el.setAttribute("aria-keyshortcuts", ariaOf(combo));
  el.querySelectorAll(":scope > .ff-kbd, :scope > .ff-tip").forEach(n => n.remove());
  if (chip) el.insertAdjacentHTML("beforeend", `<span class="ff-kbd" aria-hidden="true">${kbd(combo)}</span>`);
  if (tip) el.insertAdjacentHTML("beforeend", `<span class="ff-tip" role="tooltip" aria-hidden="true">${tip}<span class="ff-kbd">${kbd(combo)}</span></span>`);
  return el;
}

/* undo: the action happens at once, its words are announced with the key that takes it back, and that
   key (z by default) works anywhere until the window closes. The newest action undoes first */
const undos = [];
let undoKeys = null;
export function undoable(run, revert, { say, key = "z", ms = T.undo } = {}) {
  const out = run();
  const entry = { done: false, out,
    undo() { if (entry.done) return false; entry.done = true; clearTimeout(entry.timer); undos.splice(undos.indexOf(entry), 1); revert(out); announce(say ? `${say.split(" ·")[0]} undone` : "Undone"); return true; },
    expire() { if (entry.done) return; entry.done = true; undos.splice(undos.indexOf(entry), 1); } };
  undos.push(entry);
  undoKeys ??= keys(document, { [key]: { id: "undo", label: "Undo", group: "Actions", run: () => undos.at(-1)?.undo() } });
  if (Number.isFinite(ms)) entry.timer = setTimeout(entry.expire, ms);
  announce(`${say ?? "Done"} · Press ${format(key)} to undo`);
  return entry;
}
export function clearUndo() { undos.splice(0).forEach(u => { clearTimeout(u.timer); u.done = true; }); undoKeys?.destroy(); undoKeys = null; }

/* x and Shift+x: select one, or the range from the last one */
export function selection(list, { items = "[role=option],[role=row],li", say = n => `${n} selected` } = {}) {
  let anchor = null;
  const all = () => [...list.querySelectorAll(items)].filter(rendered);
  const count = () => { const n = all().filter(i => i.getAttribute("aria-selected") === "true").length; announce(say(n)); return n; };
  return {
    toggle(item) { item.setAttribute("aria-selected", String(item.getAttribute("aria-selected") !== "true")); anchor = item; return count(); },
    extend(item) { const l = all(), a = l.indexOf(anchor ?? item), b = l.indexOf(item); l.slice(Math.min(a, b), Math.max(a, b) + 1).forEach(i => i.setAttribute("aria-selected", "true")); anchor = item; return count(); },
    selected: () => all().filter(i => i.getAttribute("aria-selected") === "true"),
    clear() { all().forEach(i => i.setAttribute("aria-selected", "false")); anchor = null; return count(); },
  };
}

/* Space and Shift+Space: a page down or up in the list's scroller, and focus moves to the first item that's
   fully in view, so the ring never stays behind off screen */
export function page(scroller, dir = 1, { items = "[role=option],[role=row],li,[tabindex]" } = {}) {
  const box = scroller === document || scroller === document.scrollingElement ? document.scrollingElement : scroller;
  const h = box === document.scrollingElement ? innerHeight : box.clientHeight;
  box.scrollBy({ top: dir * h * .85, behavior: reduced() ? "auto" : "smooth" });
  const top = box === document.scrollingElement ? 0 : box.getBoundingClientRect().top, want = box.scrollTop + dir * h * .85;
  const list = [...box.querySelectorAll(items)].filter(rendered);
  const offset = el => el.getBoundingClientRect().top - top + box.scrollTop;
  const to = (dir > 0 ? list.find(el => offset(el) >= want) : list.filter(el => offset(el) <= want + h * .15).at(-1)) ?? (dir > 0 ? list.at(-1) : list[0]);
  return to ? focus(to, { reveal: false }) : null;
}

/* the ? sheet: every shortcut that works where focus is now, grouped, as kbd chips, in a modal; it says
   how to turn single-key shortcuts off, and gives focus back when it closes */
export function sheet({ host = document.body, title = "Keyboard shortcuts", key = "?", scope = document, within } = {}) {
  css();
  let open = null;
  const build = trigger => {
    const here = trigger && trigger !== document.body ? trigger : document.body;
    const groups = new Map();
    for (const c of scopes) {
      if (c === ctl) continue;
      if (c.scope.nodeType !== 9 && !c.scope.contains(here)) continue;
      for (const b of c.bindings()) { const g = b.group ?? "General"; if (!groups.has(g)) groups.set(g, new Map()); groups.get(g).set(b.id, b); }
    }
    const el = document.createElement("div");
    el.className = "ff-sheet"; el.hidden = true; el.setAttribute("aria-labelledby", "ff-sheet-title");
    el.innerHTML = `<h2 id="ff-sheet-title">${title}</h2><div class="ff-sheet-groups">${[...groups].map(([g, m]) => `<section><h3>${g}</h3><dl>${[...m.values()].map(b =>
      `<div><dt>${b.label ?? b.id}</dt><dd>${b.combos.map(kbd).join('<span class="ff-or">or</span>')}</dd></div>`).join("")}</dl></section>`).join("")}</div>
      <p class="ff-sheet-foot">Single-key shortcuts are ${prefs.single ? "on" : "off"}. <button type="button" class="ff-sheet-toggle">Turn ${prefs.single ? "off" : "on"}</button></p>`;
    el.querySelector(".ff-sheet-toggle").addEventListener("click", () => { shortcuts({ single: !prefs.single }); api.close(); });
    host.append(el);
    return el;
  };
  const api = {
    open(trigger = document.activeElement) {
      if (open) return open.el;
      const el = build(trigger);
      const m = modal(el, { trigger, within, initial: el.querySelector("h2"), onClose: () => { el.remove(); open = null; } });   // a sheet is for reading: focus starts at its title
      open = { el, m };
      return el;
    },
    close() { return open?.m.close(); },
    get el() { return open?.el ?? null; },
    destroy() { open?.m.close(); ctl.destroy(); },
  };
  const ctl = keys(scope, { [key]: { id: "shortcuts", label: "Show shortcuts", group: "General", run: () => api.open() } });
  return api;
}

/* ---------- watch: development-time lost-focus detection ---------- */
export function watch({ overlay = true, log = (...a) => console.warn(...a) } = {}) {
  css();
  const doc = document, found = [];
  let last = null, lastRect = null;
  const flash = r => {
    if (!overlay || !r) return;
    const box = doc.createElement("div"); box.className = "ff-lost"; box.setAttribute("aria-hidden", "true");
    Object.assign(box.style, { position: "fixed", left: r.left - 3 + "px", top: r.top - 3 + "px", width: r.width + 6 + "px", height: r.height + 6 + "px", pointerEvents: "none", zIndex: 2147483647 });
    doc.body.append(box);
    (box.animate?.([{ opacity: 1 }, { opacity: 1, offset: .7 }, { opacity: 0 }], { duration: 1600 }).finished ?? Promise.resolve()).then(() => box.remove(), () => box.remove());
  };
  const report = (why, el, rect) => { found.push({ why, el }); log(`[focus-flow] ${why}`, el); flash(rect); };
  const focusin = e => {
    last = e.target; lastRect = last.getBoundingClientRect?.();
    if (last.closest?.('[aria-hidden="true"]')) report(`Focus is inside aria-hidden content: ${describe(last)} is invisible to screen readers but still takes focus. Make that content inert.`, last, lastRect);
  };
  const check = () => {
    const a = doc.activeElement;
    if (!last || !(a === doc.body || !a)) return;
    if (!last.isConnected) report(`Focus was lost: ${describe(last)} was removed while it had focus. Move focus first: leaving(item) for deletes, returnFocus(trigger) for surfaces.`, last, lastRect);
    else if (!canFocus(last)) report(`Focus was lost: ${describe(last)} became ${last.matches(":disabled") ? "disabled" : last.closest("[inert]") ? "inert" : "hidden"} while it had focus. Use aria-disabled, or move focus before hiding it.`, last, lastRect);
    else return;
    last = null;
  };
  const focusout = e => { if (!e.relatedTarget && doc.hasFocus()) setTimeout(check, 0); };
  const mo = new MutationObserver(check);
  mo.observe(doc.documentElement, { childList: true, subtree: true, attributes: true, attributeFilter: ["disabled", "hidden", "inert", "style", "class", "open"] });
  doc.addEventListener("focusin", focusin, true); doc.addEventListener("focusout", focusout, true);
  for (const el of doc.querySelectorAll("[tabindex]")) if (el.tabIndex > 0) report(`tabindex="${el.getAttribute("tabindex")}" on ${describe(el)} jumps it ahead of the page order. Use 0 and fix the DOM order, or -1.`, el, el.getBoundingClientRect());
  return {
    found,
    stop() { mo.disconnect(); doc.removeEventListener("focusin", focusin, true); doc.removeEventListener("focusout", focusout, true); },
  };
}
