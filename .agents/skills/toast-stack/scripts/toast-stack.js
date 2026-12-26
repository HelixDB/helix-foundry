// toast-stack.js — notifications that feel crafted. A new toast slides in from the stack's edge while
// the older ones step back behind it, scaled and offset (three visible at most); hovering or focusing
// the stack fans it out into a list and leaving folds it back; a toast's clock only runs while it can
// be read, and stops on hover, focus and a hidden tab; a promise toast morphs from loading to success
// or error in place, its height following; destructive actions happen at once with an Undo toast;
// repeats merge into one toast with a count; a swipe toward the stack's edge dismisses. Pair it with
// toast-stack.css. Zero dependencies, any framework (or none).
//
//   import { toast, promise, undoable, dismiss } from "./toast-stack.js";
//   toast("Invite sent to Ada Lin", { type: "success" })            polite; stays as long as it takes to read
//   toast.error("Couldn't save the draft", { action: { label: "Retry", onClick: save } })   assertive, stays
//   promise(upload(file), { loading: "Uploading…", success: f => `Uploaded ${f.name}`, error: "Upload failed" })
//   undoable("Deleted “Q4 roadmap”", { undo: () => restore(row), commit: () => api.remove(id) })
//   dismiss(handle) · dismiss()                                     one toast, or all of them
//   createToaster({ position: "top-center", max: 3, hotkey: "F8" })  a stack of its own (configure() sets the default)
//
// Every toast is announced in one of two live regions that exist from the start: role="status"
// (polite) for success, info and loading, role="alert" (assertive) for errors and warnings. Focus is
// never moved to a toast; the hotkey (F8 by default) jumps to the stack and Escape goes back. Only
// transform, opacity and clip-path move, and the stack is fixed, so the page never shifts; the one
// exception is a toast's own height while its content morphs. Under prefers-reduced-motion toasts
// fade in place: nothing slides, scales or grows.

/* a critically damped spring, x(t) = 1 − (1 + ωt)·e^(−ωt) with ω = 9.2, as a CSS linear() curve: it leaves at zero
   speed, is half way at 18% of the time and settles without overshoot. toast-stack.css uses the same curve */
const SPRING = `linear(${Array.from({ length: 61 }, (_, i) => i === 60 ? 1 : +(1 - (1 + 9.2 * i / 60) * Math.exp(-9.2 * i / 60)).toFixed(4)).join(",")})`;
export const ENTER = globalThis.CSS?.supports?.("animation-timing-function", SPRING) ? SPRING : "cubic-bezier(.2,.8,.2,1)";
export const EXIT = "cubic-bezier(.4,0,.2,1)", OUT = "cubic-bezier(.2,0,0,1)", MOVE = 440;
const reduced = () => matchMedia("(prefers-reduced-motion: reduce)").matches;
const LOUD = new Set(["error", "warning"]), ICONS = { success: "M6.3 10.3l2.5 2.5 5-5.3", error: "M10 6v4.6M10 13.9v.1", warning: "M10 6v4.6M10 13.9v.1", info: "M10 9.3v4.6M10 6.2v.1" };
const SVG = `<svg viewBox="0 0 20 20" aria-hidden="true"><circle class="ts-track" cx="10" cy="10" r="8" pathLength="1"/><circle class="ts-ring" cx="10" cy="10" r="8" pathLength="1"/><circle class="ts-disc" cx="10" cy="10" r="9"/><path class="ts-glyph" pathLength="1" d=""/></svg>`;

/* how long a toast stays, from what it says: about 55 ms per character on top of 1.8 s to notice it, never under
   4 s or over 10 s. Errors and warnings get half again; anything with an action at least 6 s; an error with an
   action (Retry) and a loading toast stay until they are dealt with */
export function readTime(text = "", type = "default", action = false) {
  if (type === "loading" || (type === "error" && action)) return Infinity;
  let ms = Math.min(10000, Math.max(4000, 1800 + 55 * String(text).replace(/\s+/g, " ").trim().length));
  if (LOUD.has(type)) ms = Math.min(15000, ms * 1.5);
  return action ? Math.max(ms, 6000) : Math.round(ms);
}

const node = (tag, cls, attrs = {}) => { const n = document.createElement(tag); if (cls) n.className = cls; for (const k in attrs) n.setAttribute(k, attrs[k]); return n; };
const px = (v, d) => Number.isFinite(parseFloat(v)) ? parseFloat(v) : d;
const editable = n => n?.closest?.("input, textarea, select, [contenteditable=''], [contenteditable='true']");
/* how far a box-shadow reaches past the box: the clip of a toast in front ends there, so its shadow and focus ring show */
const reach = el => Math.max(8, ...getComputedStyle(el).boxShadow.split(/,(?![^(]*\))/).filter(v => !/inset/.test(v))
  .map(v => { const [x = 0, y = 0, b = 0, s = 0] = (v.match(/-?[\d.]+px/g) || []).map(parseFloat); return Math.max(Math.abs(x), Math.abs(y)) + b + s; }));

let uid = 0;
export function createToaster(o = {}) {
  const opt = { position: "bottom-right", max: 3, hotkey: "F8", label: "Notifications", avoid: "[data-toast-avoid]", close: true, undoKey: true, container: document.body, ...o };
  const [vert, horiz = "center"] = opt.position.split("-"), bottom = vert === "bottom", sign = bottom ? -1 : 1;
  const dir = horiz === "right" ? [1, 0] : horiz === "left" ? [-1, 0] : [0, bottom ? 1 : -1];   // swipe toward the edge the stack sits on
  const root = node("section", "ts", { "aria-label": `${opt.label} (${opt.hotkey})`, tabindex: "-1", "data-position": opt.position });
  const list = node("ol", "ts-list"), polite = node("div", "ts-sr", { role: "status", "aria-live": "polite", "aria-atomic": "true" });
  const loud = node("div", "ts-sr", { role: "alert", "aria-live": "assertive", "aria-atomic": "true" });
  root.append(list); opt.container.append(root, polite, loud);
  const toasts = [], off = [];                                   // newest first
  let hovered = false, focused = false, tapped = false, expanded = false, back = null, dead = false, drag = null;
  const live = () => toasts.filter(t => !t.gone);
  const listen = (target, type, fn, o) => { target.addEventListener(type, fn, o); off.push(() => target.removeEventListener(type, fn, o)); };

  /* the live regions exist before anything is said in them; text lands a beat later so every screen reader hears it */
  const queue = new Map();
  function say(region, text) {
    if (!queue.has(region)) { queue.set(region, []); setTimeout(() => { if (dead) return; region.textContent = queue.get(region).join(". "); queue.delete(region); }, 120); region.textContent = ""; }
    queue.get(region).push(text);
  }
  const announce = t => say(LOUD.has(t.type) || t.important ? loud : polite, [t.title + (t.count > 1 ? ` (${t.count})` : ""), t.description].filter(Boolean).join(". "));

  /* where every toast goes. Collapsed: the front toast at the edge, the ones behind it lined up on its far edge, each
     a peek further out and 5% smaller, their content faded and anything taller than the front clipped away. Expanded:
     a list, newest nearest the edge. The list's height is the hit area, so the gaps between toasts keep the hover */
  function layout() {
    if (dead) return;
    const all = live(), cs = getComputedStyle(list), gap = px(cs.rowGap, 10), peek = px(cs.columnGap, 14), fh = all[0]?.h ?? 0;
    const r = all[0] ? px(getComputedStyle(all[0].el).borderTopLeftRadius, 12) : 12, S = all[0] ? reach(all[0].el) : 8;
    const open = `inset(${-S}px ${-S}px ${-S}px ${-S}px round ${r + S}px)`;
    let acc = 0;
    all.forEach((t, i) => {
      const shown = i < opt.max, k = Math.min(i, opt.max);
      /* every toast's box starts at the stack's edge and runs away from it (top: 0 under the list), so a height that
         changes never moves its top: a bottom stack lifts each toast by its own height with the transform instead */
      let y = bottom ? -t.h : 0, s = 1, c = 1, clip = open;
      if (expanded) { y += sign * acc; if (shown) acc += t.h + gap; }
      else if (i) {
        y = bottom ? -(fh + peek * k) : fh + peek * k - t.h; s = 1 - .05 * k; c = 0;
        const cut = Math.max(0, t.h - fh);
        clip = bottom ? `inset(0px 0px ${cut}px 0px round ${r}px)` : `inset(${cut}px 0px 0px 0px round ${r}px)`;
      }
      const d = t.drag ?? 0, size = dir[0] ? t.el.offsetWidth : t.h;
      Object.assign(t.el.style, { transform: `translate(${dir[0] * d}px, ${y + dir[1] * d}px) scale(${s})`, clipPath: clip, zIndex: String(all.length - i),
        opacity: shown ? String(+(1 - Math.min(.6, Math.max(0, d) / (size * 1.4))).toFixed(3)) : "0" });
      t.el.style.setProperty("--ts-c", String(c));
      if (!shown && t.el.contains(document.activeElement)) all[0].el.focus({ preventScroll: true });
      t.el.inert = !shown; shown ? t.el.removeAttribute("aria-hidden") : t.el.setAttribute("aria-hidden", "true");
    });
    list.style.setProperty("--ts-hit", String(expanded ? Math.max(0, acc - gap) : all.length ? fh + peek * (Math.min(all.length, opt.max) - 1) : 0));   // scales the hit area: no layout
    root.toggleAttribute("data-expanded", expanded);
    lift();
  }
  /* toasts never cover what the user came to press: a sticky action bar, a tab bar, a floating button marked
     data-toast-avoid lifts the stack above it (below it, for top stacks) wherever they overlap */
  function lift() {
    if (!opt.avoid) return;
    const r = root.getBoundingClientRect(), H = innerHeight;
    let L = 0;
    for (const a of document.querySelectorAll(opt.avoid)) {
      const b = a.getBoundingClientRect();
      if (!b.width || !b.height || b.right <= r.left || b.left >= r.right) continue;
      if (bottom && b.top > H / 2) L = Math.max(L, H - b.top); else if (!bottom && b.bottom < H / 2) L = Math.max(L, b.bottom);
    }
    root.style.setProperty("--ts-lift", L + "px");
  }

  /* a toast's clock is a Web Animation (it drains the countdown ring of an undo toast, or animates nothing), so
     pausing is exact. Only the front toast's clock runs, and only while the stack is collapsed and the tab visible:
     a toast stays until it has been readable for its whole time. Back from a pause, at least 1 s remains */
  const paused = () => hovered || focused || tapped || document.hidden || dead;
  function tick(t, ms, from = 0) {                               // a clock for ms; a ring drains on from where it is
    const ring = t.iconKind === "ring" && t.el.querySelector(".ts-ring");
    t.clock = ring ? ring.animate([{ strokeDashoffset: from }, { strokeDashoffset: -1 }], { duration: ms, fill: "both" }) : t.el.animate(null, { duration: ms });
    t.clock.pause(); t.running = false; t.clock.onfinish = () => close(t, "timeout");
  }
  function clock() {
    live().forEach((t, i) => {
      const run = i === 0 && !paused() && t.duration !== Infinity;
      if (!t.clock && t.duration !== Infinity) tick(t, t.duration);
      if (!t.clock) return;
      if (run && !t.running) {
        if (t.held && t.clock.effect.getTiming().duration - t.clock.currentTime < 1000) {
          const ring = t.iconKind === "ring" && t.el.querySelector(".ts-ring"), at = ring ? parseFloat(getComputedStyle(ring).strokeDashoffset) || 0 : 0;
          t.clock.cancel(); tick(t, 1000, at);
        }
        t.clock.play(); t.running = true;
      } else if (!run && t.running) { t.clock.pause(); t.running = false; t.held = true; }
    });
  }
  /* stop a clock; a countdown ring keeps the arc it had instead of jumping back to full */
  function stopClock(t) {
    if (!t.clock) return;
    if (t.iconKind === "ring") { const r = t.el.querySelector(".ts-ring"); r.style.strokeDashoffset = getComputedStyle(r).strokeDashoffset; }
    t.clock.cancel(); t.clock = null;
  }
  function sync() { expanded = hovered || focused || tapped; layout(); clock(); }

  /* the parts of a toast: an icon that morphs between states, the content (crossfaded as one), a close button */
  function content(t) {
    const c = node("div", "ts-content"), text = node("div", "ts-text"), title = node("div", "ts-title");
    title.textContent = t.title;
    if (t.count > 1) title.append(badge(t.count));
    text.append(title);
    if (t.description) { const d = node("div", "ts-desc"); d.textContent = t.description; text.append(d); }
    c.append(text);
    if (t.action) {
      const b = node("button", "ts-action", { type: "button" });
      b.textContent = t.action.label;
      b.addEventListener("click", e => { t.action.onClick?.(e, t.handle); if (!e.defaultPrevented && t.action.dismiss !== false) close(t, "action"); });
      c.append(b);
    }
    return c;
  }
  const badge = n => { const b = node("span", "ts-count"); b.innerHTML = `<span aria-hidden="true">×</span><span class="ts-n">${n}</span>`; return b; };
  function icon(t, from) {
    const kind = t.iconKind = t.icon === false ? null : t.icon === "ring" ? "ring" : t.type === "loading" ? "spin" : ICONS[t.type] ? "disc" : null;
    kind ? t.el.dataset.icon = kind : delete t.el.dataset.icon;
    const g = t.el.querySelector(".ts-glyph"), was = g.getAttribute("d");
    if (kind === "disc") g.setAttribute("d", ICONS[t.type]);
    if (from === undefined || !kind || (from === kind && was === g.getAttribute("d"))) return;
    if (from) t.el.dataset.from = from; else delete t.el.dataset.from;     // the ring keeps its old look while it fades
    if (reduced()) return;
    const q = s => t.el.querySelector(s), A = (n, kf, o) => n.animate(kf, { easing: OUT, fill: "backwards", ...o });
    const ringy = k => k === "spin" || k === "ring";
    if (ringy(from) && kind !== from) A(q(".ts-ring"), [{ opacity: 1, scale: 1 }, { opacity: 0, scale: .8 }], { duration: 160, fill: "none" });
    if (from === "disc" && kind !== "disc") A(q(".ts-disc"), [{ opacity: 1 }, { opacity: 0 }], { duration: 160, fill: "none" });
    if (kind === "disc") {                                         // the disc grows in, then the glyph draws itself
      if (from !== "disc") A(q(".ts-disc"), [{ opacity: 0, scale: .5 }, { opacity: 1, scale: 1 }], { duration: 320, delay: 60, easing: ENTER });
      A(g, [{ strokeDashoffset: 1 }, { strokeDashoffset: 0 }], { duration: 340, delay: from === "disc" ? 0 : 160, easing: "cubic-bezier(.65,0,.35,1)" });
    } else if (from !== kind) A(q(".ts-ring"), [{ opacity: 0 }, { opacity: 1 }], { duration: 200, delay: 80 });
  }

  function make(p) {
    const t = { id: p.id ?? `ts${++uid}`, count: 1, ...p };
    const el = t.el = node("li", "ts-toast", { tabindex: "0" });
    el.dataset.type = t.type;
    el.innerHTML = `<span class="ts-icon">${SVG}</span><div class="ts-main"></div>`;
    if (opt.close && t.close !== false) {
      const x = node("button", "ts-close", { type: "button", "aria-label": "Dismiss" });
      x.innerHTML = '<svg viewBox="0 0 20 20" aria-hidden="true"><path d="M6 6l8 8M14 6l-8 8"/></svg>';
      x.addEventListener("click", () => close(t, "close")); el.append(x);
    }
    el.querySelector(".ts-main").append(t.body = content(t));
    icon(t);
    t.handle = { id: t.id, el, get count() { return t.count; }, get open() { return !t.gone; }, update: q => update(t, q), dismiss: () => close(t, "dismiss") };
    return t;
  }
  function add(t) {
    bottom ? list.append(t.el) : list.prepend(t.el);
    t.h = t.el.offsetHeight;
    /* it enters from the edge the stack sits on: from a full height past its place, fading in on the way */
    Object.assign(t.el.style, { transform: "translate(0px, 0px) scale(1)", opacity: "0", zIndex: String(live().length + 1) });
    getComputedStyle(t.el).transform;                               // commit the start so the move is a transition
    toasts.unshift(t); sync(); announce(t);
    return t.handle;
  }

  function normalize(message, o = {}) {
    const m = typeof message === "object" && message !== null ? message : { title: message };
    const p = { type: "default", ...o, ...m, title: String(m.title ?? o.title ?? "") };
    p.duration = o.duration ?? m.duration ?? readTime([p.title, p.description].filter(Boolean).join(" "), p.type, !!p.action);
    return p;
  }
  function toast(message, o = {}) {
    if (dead) return null;
    const p = normalize(message, o);
    const same = p.id != null ? live().find(t => t.id === p.id) : null;
    if (same) { update(same, p); return same.handle; }
    const key = p.key ?? `${p.type}|${p.title}|${p.description ?? ""}`;
    const dup = p.dedupe !== false && !p.action && live().find(t => t.key === key);
    if (dup) return merge(dup);
    const t = make({ ...p, key });
    return add(t);
  }
  for (const k of ["success", "error", "warning", "info", "loading"]) toast[k] = (m, o) => toast(m, { ...o, type: k });

  /* the same message again: one toast, a count that ticks, its clock restarted, it comes to the front */
  function merge(t) {
    t.count++;
    const title = t.body.querySelector(".ts-title"), old = title.querySelector(".ts-count");
    if (!old) {
      const b = badge(t.count); title.append(b);
      if (!reduced()) b.animate([{ opacity: 0, scale: .6 }, { opacity: 1, scale: 1 }], { duration: 260, easing: ENTER, fill: "backwards" });
    } else {
      const n = old.querySelector(".ts-n"), was = n.cloneNode(true);
      n.textContent = t.count;
      if (!reduced()) {
        was.classList.add("ts-was"); old.append(was);
        was.animate([{ translate: "0 0", opacity: 1 }, { translate: "0 -.9em", opacity: 0 }], { duration: 180, easing: "cubic-bezier(.4,0,1,1)", fill: "forwards" }).onfinish = () => was.remove();
        n.animate([{ translate: "0 .9em", opacity: 0 }, { translate: "0 0", opacity: 1 }], { duration: 260, delay: 60, easing: OUT, fill: "backwards" });
        old.animate([{ scale: 1 }, { scale: 1.08, offset: .4 }, { scale: 1 }], { duration: 300, easing: OUT });
      }
    }
    stopClock(t);
    const i = toasts.indexOf(t); toasts.splice(i, 1); toasts.unshift(t);
    sync(); announce(t);
    return t.handle;
  }

  /* change a toast in place: the content crossfades (the old leaves before the new arrives), the icon morphs, the
     height follows on the same spring as the stack, and the clock starts again for the new text */
  function update(t, q = {}) {
    if (t.gone || dead) return t.handle;
    if (typeof q !== "object" || q === null) q = { title: q };
    const from = t.iconKind, h0 = t.el.offsetHeight, red = reduced(), old = t.body, has = k => k in q;
    t.type = q.type ?? t.type; t.title = String(q.title ?? t.title);
    for (const k of ["description", "action", "icon", "important", "onDismiss", "onAutoClose"]) if (has(k)) t[k] = q[k];
    t.duration = q.duration ?? (has("title") || has("type") || has("description") ? readTime([t.title, t.description].filter(Boolean).join(" "), t.type, !!t.action) : t.duration);
    t.key = q.key ?? `${t.type}|${t.title}|${t.description ?? ""}`;
    t.el.dataset.type = t.type;
    t.hAnim?.cancel(); stopClock(t);
    const next = t.body = content(t);
    old.classList.add("ts-was"); old.inert = true;
    old.after(next);
    old.animate([{ opacity: 1, translate: "0 0" }, { opacity: 0, translate: red ? "0 0" : "0 -.25em" }], { duration: red ? 100 : 140, easing: "cubic-bezier(.4,0,1,1)", fill: "forwards" })
      .finished.then(() => old.remove(), () => {});
    next.animate([{ opacity: 0, translate: red ? "0 0" : "0 .25em" }, { opacity: 1, translate: "0 0" }], { duration: 240, delay: 120, easing: OUT, fill: "backwards" });
    icon(t, from);
    t.h = t.el.offsetHeight;
    /* on the stack's own curve and time, so a bottom toast's lift (a transition) and its height stay in step */
    const cs = getComputedStyle(root), ease = cs.getPropertyValue("--ts-ease").trim() || ENTER, move = px(cs.getPropertyValue("--ts-move"), MOVE);
    if (!red && Math.abs(t.h - h0) > .5) t.hAnim = t.el.animate([{ height: h0 + "px" }, { height: t.h + "px" }], { duration: move, easing: ease });
    sync(); announce(t);
    return t.handle;
  }

  /* leaving: the front toast slides back toward its edge and fades; one behind it fades where it is; a swiped one
     carries on the way it was thrown. The others close the gap at once, on the stack's spring. Focus, if it was in
     the toast, goes to the next toast or back where it came from, never to <body> */
  function close(t, reason = "dismiss") {
    if (t.gone || dead) return;
    const was = live(), i = was.indexOf(t);
    stopClock(t); t.gone = true; t.hAnim?.cancel();
    if (t.el.contains(document.activeElement)) {
      const n = live()[0];
      (n ? n.el : back?.isConnected && back !== document.body ? back : root).focus({ preventScroll: true });
    }
    t.el.inert = true; t.el.setAttribute("aria-hidden", "true"); t.el.dataset.exit = "";
    const s = new DOMMatrix(getComputedStyle(t.el).transform);
    if (reason === "swipe") {
      t.el.dataset.swiped = "";
      const far = (dir[0] ? t.el.offsetWidth : t.h) + 40;
      t.el.style.transform = `translate(${dir[0] * far}px, ${s.f + dir[1] * far}px) scale(${s.a})`;
    } else if (i === 0 && !expanded) t.el.style.transform = `translate(0px, ${s.f - sign * t.h * .6}px) scale(${s.a * .97})`;   // back toward its edge
    else t.el.style.transform = `translate(${s.e}px, ${s.f}px) scale(${s.a * .97})`;
    t.el.style.opacity = "0";
    const anims = t.el.getAnimations().filter(a => a.transitionProperty);
    Promise.allSettled(anims.map(a => a.finished)).then(() => { t.el.remove(); const k = toasts.indexOf(t); if (k >= 0) toasts.splice(k, 1); });
    sync();
    t.onDismiss?.(reason, t.handle);
    if (reason === "timeout") t.onAutoClose?.(t.handle);
  }
  function dismiss(h) {
    if (h == null) return live().forEach(t => close(t));
    const t = toasts.find(t => t.handle === h || t.id === h || t.id === h?.id);
    if (t) close(t);
  }

  /* loading → success or error, in place. A result that comes back too fast still lets the loading state be read
     (600 ms), so the toast never flickers */
  function promise(work, m = {}, o = {}) {
    const pick = (x, v, type) => { const r = typeof x === "function" ? x(v) : x; return typeof r === "object" && r ? { type, description: null, ...r } : { type, description: null, title: r ?? (type === "error" ? "Something went wrong" : "Done") }; };
    const h = toast(m.loading ?? "Working…", { ...o, type: "loading", dedupe: false }), t0 = performance.now();
    const p = Promise.resolve().then(typeof work === "function" ? work : () => work);
    const later = fn => v => { const wait = 600 - (performance.now() - t0); wait > 0 ? setTimeout(() => fn(v), wait) : fn(v); };
    p.then(later(v => h?.update(pick(m.success, v, "success"))), later(e => h?.update(pick(m.error, e, "error"))));
    return Object.assign(p.then(v => v), { toast: h });
  }

  /* destructive actions happen at once; the toast offers the way back. undo() restores, commit() runs when the toast
     leaves without it (its time, a swipe, the close button, or the page being left). ⌘Z / Ctrl+Z undoes the newest */
  function undoable(message, o = {}) {
    let settle, done = false;
    const settled = new Promise(r => settle = r);
    const h = toast(message, {
      ...o, type: o.type ?? "default", icon: o.icon ?? "ring", dedupe: false, duration: o.duration ?? Math.max(6000, readTime(message, "default", true)),
      action: { label: o.label ?? "Undo", onClick: e => { e.preventDefault(); undo(); } },
      onDismiss: (reason, hh) => { o.onDismiss?.(reason, hh); if (!done) { done = true; Promise.resolve().then(() => o.commit?.()).then(() => settle("committed"), () => settle("failed")); } },
    });
    const t = toasts.find(x => x.handle === h);
    function undo() {                                             // at once when undo() is synchronous; after it, when it returns a promise
      if (done || t.gone) return;
      done = true; t.undo = null;
      const ok = () => { h.update({ type: "success", title: o.done ?? "Restored", description: null, action: null, icon: undefined, duration: 2400 }); settle("undone"); };
      const fail = () => { h.update({ type: "error", title: o.failed ?? "Couldn't undo", description: null, action: null, icon: undefined }); settle("failed"); };
      let r; try { r = o.undo?.(); } catch { return fail(); }
      typeof r?.then === "function" ? r.then(ok, fail) : ok();
    }
    t.undo = undo;
    return Object.assign(h, { settled, undo });
  }

  /* pointer: hover fans the stack out (a mouse or a pen; a tap does it on touch, a tap elsewhere folds it back) */
  listen(list, "pointerenter", e => { if (e.pointerType !== "touch" && !hovered) { hovered = true; sync(); } });
  listen(list, "pointerleave", e => { if (e.pointerType !== "touch" && hovered && !drag?.moved) { hovered = false; sync(); } });
  listen(document, "pointerdown", e => { if (tapped && !root.contains(e.target)) { tapped = false; sync(); } }, true);
  /* swipe toward the stack's edge to dismiss: past 35% of the toast (at most 80 px) or a quick flick. The other way
     only gives a little, like a rubber band */
  listen(list, "pointerdown", e => {
    const li = e.target.closest(".ts-toast"), t = toasts.find(x => x.el === li);
    if (!t || t.gone || e.button !== 0 || e.target.closest("button, a, input, select, textarea")) return;
    drag = { t, x: e.clientX, y: e.clientY, d: 0, v: 0, at: e.timeStamp, id: e.pointerId, moved: false };
  });
  listen(list, "pointermove", e => {
    if (!drag || e.pointerId !== drag.id) return;
    const { t } = drag, dx = e.clientX - drag.x, dy = e.clientY - drag.y, along = dx * dir[0] + dy * dir[1], across = dir[0] ? dy : dx;
    if (!drag.moved) {
      if (Math.hypot(dx, dy) < 6) return;
      if (Math.abs(across) > Math.abs(along)) { drag = null; return; }   // a scroll, not a swipe
      drag.moved = true; try { t.el.setPointerCapture(e.pointerId); } catch {} t.el.dataset.swiping = ""; t.clock?.pause();
    }
    const d = along >= 0 ? along : -24 * (1 - 1 / (1 - along / 60));
    drag.v = (d - drag.d) / Math.max(1, e.timeStamp - drag.at); drag.d = d; drag.at = e.timeStamp;
    t.drag = d; layout();
  });
  const release = e => {
    if (!drag || e.pointerId !== drag.id) return;
    const { t, moved, d, v } = drag; drag = null;
    if (!moved) { if (e.type === "pointerup" && e.pointerType === "touch" && !tapped) { tapped = true; sync(); } return; }
    delete t.el.dataset.swiping;
    const size = dir[0] ? t.el.offsetWidth : t.h;
    if (d > Math.min(80, size * .35) || (v > .45 && d > 12)) { t.drag = d; close(t, "swipe"); }
    else { t.drag = 0; sync(); }
  };
  listen(list, "pointerup", release); listen(list, "pointercancel", release);

  /* keyboard: the hotkey jumps to the newest toast and remembers where focus was; Escape goes back there */
  const keys = String(opt.hotkey || "").split("+").map(s => s.trim().toLowerCase());
  const hot = e => keys.length && keys[0] && keys.at(-1) === (e.key.length === 1 ? e.code.replace(/^Key|^Digit/, "").toLowerCase() : e.key.toLowerCase())
    && ["alt", "ctrl", "shift", "meta"].every(m => keys.includes(m) === e[m + "Key"]);
  listen(document, "keydown", e => {
    if (hot(e) && live().length) { e.preventDefault(); live()[0].el.focus({ preventScroll: true }); }
    else if (e.key === "Escape" && root.contains(document.activeElement) && back?.isConnected && back !== document.body) { e.preventDefault(); back.focus({ preventScroll: true }); }
    else if (opt.undoKey && (e.metaKey || e.ctrlKey) && !e.shiftKey && !e.altKey && e.key.toLowerCase() === "z" && !editable(e.target)) {
      const u = live().find(t => t.undo); if (u) { e.preventDefault(); u.undo(); }
    }
  });
  listen(root, "focusin", e => { if (e.relatedTarget && !root.contains(e.relatedTarget)) back = e.relatedTarget; if (!focused) { focused = true; sync(); } });
  listen(root, "focusout", e => { if (!root.contains(e.relatedTarget)) { focused = false; sync(); } });
  listen(document, "visibilitychange", clock);
  listen(window, "resize", () => { live().forEach(t => t.h = t.el.offsetHeight); layout(); });
  listen(window, "pagehide", () => live().filter(t => t.undo).forEach(t => close(t, "pagehide")));   // leaving the page commits
  document.fonts?.ready.then(() => { if (!dead) { live().forEach(t => { if (!t.hAnim || t.hAnim.playState === "finished") t.h = t.el.offsetHeight; }); layout(); } });

  function destroy() {
    dead = true; off.forEach(f => f());
    toasts.forEach(t => { t.clock?.cancel(); t.gone = true; });
    root.remove(); polite.remove(); loud.remove();
  }
  return { toast, promise, undoable, dismiss, update: (h, q) => h.update(q), destroy, el: root, get toasts() { return live().map(t => t.handle); } };
}

/* the default stack, made on first use (call configure() at startup so its live regions exist before anything is said) */
let main;
const get = () => main ??= createToaster();
export function configure(o) { main?.destroy(); return main = createToaster(o); }
export const toast = Object.assign((m, o) => get().toast(m, o),
  Object.fromEntries(["success", "error", "warning", "info", "loading"].map(k => [k, (m, o) => get().toast[k](m, o)])));
export const promise = (work, m, o) => get().promise(work, m, o);
export const undoable = (m, o) => get().undoable(m, o);
export const dismiss = h => main?.dismiss(h);
