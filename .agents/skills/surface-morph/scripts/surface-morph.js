// surface-morph.js — surfaces that open from where they came from and close back into it.
// Menus, popovers and tooltips scale from their trigger; dialogs grow out of the button that
// opened them; sheets slide from their edge; a card expands into its detail and collapses back;
// a one-line input grows into a composer in place. One ES module on the Web Animations API.
// Zero dependencies, any framework (or none).
//
//   import { openFrom, morph, growInPlace, viewMorph } from "./surface-morph.js";
//   const menu = openFrom(button, menuEl)       scales from the point nearest the button
//   menu.close()                                 shrinks back into it, faster; reverses mid-flight
//   openFrom(button, dialogEl)                   <dialog> or aria-modal: grows out of the button
//   const d = morph(cardEl, detailEl)            the card becomes the detail; d.close() collapses it
//   growInPlace(composerEl)                      toggles data-open; clips from the old box to the new
//   viewMorph(cardEl, () => renderDetail())      a View Transition where supported, FLIP otherwise
//
// Each call returns { open, animations, finished, close(), toggle() }. The surface starts hidden
// (the hidden attribute, a closed <dialog> or a [popover]); the runtime shows it, moves focus in,
// and hides it when the exit lands. Only translate, scale, opacity, filter and clip-path animate.
// duration: 0 changes state in place. Under prefers-reduced-motion everything crossfades.

/* open: a critically damped spring, x(t) = 1 − (1 + ωt)·e^(−ωt) with ω = 9.2 over the duration, written as a CSS linear()
   curve: it leaves at zero speed, peaks early and settles without overshoot. cubic-bezier(.2,.8,.2,1) where linear() is
   missing. close: quicker, eased both ends. */
const SPRING = `linear(${Array.from({ length: 61 }, (_, i) => i === 60 ? 1 : +(1 - (1 + 9.2 * i / 60) * Math.exp(-9.2 * i / 60)).toFixed(4)).join(",")})`;
export const ENTER = globalThis.CSS?.supports?.("animation-timing-function", SPRING) ? SPRING : "cubic-bezier(.2,.8,.2,1)", RETURN = "cubic-bezier(.4,0,.2,1)";
const reduced = () => matchMedia("(prefers-reduced-motion: reduce)").matches;
const box = el => el.getBoundingClientRect ? el.getBoundingClientRect() : el;
const clamp = (v, a, b) => Math.min(b, Math.max(a, v));
const radius = (el, r = box(el)) => Math.min(parseFloat(getComputedStyle(el).borderTopLeftRadius) || 0, r.width / 2, r.height / 2);
const FOCUS = "[autofocus],button:not([disabled]),[href],input:not([disabled]),select,textarea,[tabindex]:not([tabindex='-1'])";
const PROPS = ["translate", "scale", "transformOrigin", "clipPath", "opacity", "filter"];

/* durations by distance: d is how far the centre travels plus half the change in size, in CSS px */
export function duration(a, b) {
  a = box(a); b = box(b);
  const d = Math.hypot(a.x + a.width / 2 - b.x - b.width / 2, a.y + a.height / 2 - b.y - b.height / 2) + (Math.abs(a.width - b.width) + Math.abs(a.height - b.height)) / 2;
  return Math.round(clamp(160 + 7 * Math.sqrt(d), 240, 520));
}

/* origin math: the trigger's centre clamped into the surface's box, in the surface's own pixels. A menu
   under a button grows from its top edge right below the button; a tooltip above it from its bottom edge.
   A positioning transform (Floating UI's translate) is added back, since scale applies after it. */
export function origin(trigger, surface) {
  const t = box(trigger), s = box(surface), m = new DOMMatrix(getComputedStyle(surface).transform);
  return `${clamp(t.x + t.width / 2 - s.x, 0, s.width) + m.e}px ${clamp(t.y + t.height / 2 - s.y, 0, s.height) + m.f}px`;
}

const stack = [];                                            // open surfaces; Escape and outside clicks close the top one
function state(el) { return el._sm ??= { el, open: false, anims: [], undo: [] }; }
function handle(st) {
  return st.h ??= { get open() { return st.open; }, get animations() { return st.anims; }, get finished() { return st.done; },
    close: o => run(st, false, o), toggle: o => run(st, !st.open, o) };
}

/* stop what is running; remember where each animated layer is right now and how far the last move got,
   so the next move starts there (interruptible: reverse mid-flight, never jump) */
function freeze(st) {
  const snap = {}, main = st.anims[0];
  let k = 1;
  if (main && /running|paused/.test(main.playState)) k = clamp(main.effect.getComputedTiming().progress ?? 1, .2, 1);
  for (const a of st.anims) {
    const cs = getComputedStyle(a.effect.target, a.effect.pseudoElement), v = snap[a.slot] = {};
    for (const p of Object.keys(a.effect.getKeyframes()[0])) if (PROPS.includes(p)) v[p] = cs[p];
  }
  st.anims.forEach(a => a.cancel());
  st.anims = [];
  return { snap, k };
}

/* a track: [slot, node, closed keyframe, open keyframe, open timing, close timing, pseudo, hold].
   Timings are [delay, length] as fractions of the move, so a reversal scales them together. */
function run(st, open, o = {}) {
  if (open === st.open) return handle(st);
  const { snap, k } = freeze(st), red = reduced(), token = st.token = {};
  st.open = open;
  if (open) st.enter(o); else st.leave(o);
  const { tracks, D: d0 } = st.build(red, open, o);
  let D = red ? (open ? 150 : 100) : (o.duration ?? d0) * (open ? 1 : .7);
  if (k < 1) D *= k;
  const ease = o.easing ?? (open ? ENTER : RETURN);
  for (const [slot, n, closed, opened, ti = [0, 1], tc = [0, 1], pseudoElement, hold, via] of tracks) {
    const [from, to] = open ? [closed, opened] : [opened, closed], [dl, len] = open ? ti : tc, now = snap[slot] || {};
    for (const p in now) if (!(p in to)) delete now[p];
    /* via: the clip meets the box at 99.5% of the eased move, then opens past it for the shadow, so the edge never stops hard */
    const frames = via && !Object.keys(now).length ? [from, { ...via, offset: open ? .995 : .005 }, to] : [{ ...from, ...now }, to];
    const a = n.animate(frames, { duration: D * len, delay: D * dl, easing: ease, fill: "both", pseudoElement });
    a.slot = slot; a.hold = hold && open; st.anims.push(a);
  }
  const finish = () => {
    if (st.token !== token) return;
    if (!open) st.hide();
    st.anims = st.anims.filter(a => a.hold || a.cancel());
  };
  if (!D) { st.anims.forEach(a => a.finish()); finish(); st.done = Promise.resolve(); }
  else st.done = Promise.all(st.anims.map(a => a.finished)).then(finish, () => {});
  return handle(st);
}

function show(n, modal) {
  if (n.tagName === "DIALOG") { if (!n.open) modal ? n.showModal() : n.show(); }
  else if (n.popover) { if (!n.matches(":popover-open")) n.showPopover(); }
  else n.hidden = false;
}
function hide(st, n) {
  st.hiding = true;
  if (n.tagName === "DIALOG") n.close(); else if (n.popover) n.matches(":popover-open") && n.hidePopover(); else n.hidden = true;
  n.getAnimations().forEach(a => /^(display|overlay)$/.test(a.transitionProperty) && a.cancel());   // end the light-dismiss hold now
  n.style.transition = ""; st.hiding = false; st.refocus?.();
}

/* open/close plumbing shared by openFrom and morph: aria-expanded, inert, focus in and back, dismissal */
function wire(st, trigger, surface, o, host = surface.closest("dialog,[popover]") || surface) {
  const role = surface.getAttribute("role") || "", modal = o.modal ?? (host.tagName === "DIALOG" || surface.getAttribute("aria-modal") === "true");
  const t = trigger instanceof Element ? trigger : null;
  const key = e => e.key === "Escape" && stack.at(-1) === st && (e.preventDefault(), run(st, false));
  const down = e => {                                        // outside, or on a <dialog>'s backdrop; never the trigger (its click toggles)
    const r = box(surface);
    if (stack.at(-1) === st && !t?.contains(e.target) && (!host.contains(e.target) || e.clientX < r.left || e.clientX > r.right || e.clientY < r.top || e.clientY > r.bottom)) run(st, false);
  };
  st.modal = modal; st.hide = () => { hide(st, host); if (o.backdrop) o.backdrop.hidden = true; };
  if (!st.wired) {
    st.wired = true;
    host.addEventListener("cancel", e => { e.preventDefault(); run(st, false); });
    host.addEventListener("beforetoggle", e => {
      if (e.newState !== "closed" || st.hiding) return;   // native light dismiss: keep it painted until the exit lands
      host.style.transition = "display .6s allow-discrete, overlay .6s allow-discrete"; if (st.open) run(st, false);
    });
  }
  st.enter = () => {
    if (!host.contains(document.activeElement)) { st.prev = document.activeElement; st.back = t || st.prev; }   // before showModal() moves focus; Safari never focuses a clicked button
    show(host, modal); if (o.backdrop) o.backdrop.hidden = false;
    if (t && role !== "tooltip") t.setAttribute("aria-expanded", "true");
    if (modal && host.tagName !== "DIALOG") {
      surface.setAttribute("aria-modal", "true");
      for (let e = host; e.parentElement && e !== document.body; e = e.parentElement)
        for (const s of e.parentElement.children) if (s !== e && !s.inert && !/^(SCRIPT|STYLE|LINK)$/.test(s.tagName)) { s.inert = true; st.undo.push(s); }
    }
    const f = o.focus ?? (modal || /menu|listbox/.test(role));
    if (f) (surface.querySelector(/menu|listbox/.test(role) ? "[role^=menuitem],[role=option]" : FOCUS) || surface).focus({ preventScroll: true });
    if (o.dismiss !== false) { st.off?.(); stack.push(st); addEventListener("keydown", key); addEventListener("pointerdown", down, true);
      st.off = () => { stack.splice(stack.indexOf(st), 1); removeEventListener("keydown", key); removeEventListener("pointerdown", down, true); }; }
  };
  st.leave = () => {
    st.off?.(); st.off = null; o.onClose?.();               // Escape and outside clicks close it here: tell the app's state
    st.undo.forEach(s => s.inert = false); st.undo = [];
    if (t && role !== "tooltip") t.setAttribute("aria-expanded", "false");
    st.refocus();                                            // again after hide: a modal <dialog> keeps the page inert until it closes
  };
  st.refocus = () => { const a = document.activeElement; if (st.back?.isConnected && (!a || a === document.body || a === st.prev || host.contains(a))) st.back.focus({ preventScroll: true }); };
}

/* the shared-element move: `to` sits at its final place; it starts as the `from` box (translate + one
   uniform scale + a clip, so text never stretches) and becomes itself. anchor "top" lines up the tops
   (a card's image and title); "center" covers the from box like object-fit: cover (images, buttons). */
function flip(F, to, anchor) {
  const T = box(to), cs = getComputedStyle(to), m = new DOMMatrix(cs.transform), center = anchor === "center", g = [0, 0], S = reach(to);
  if (cs.translate !== "none") { const k = to.style.translate; to.style.translate = "none"; const b = box(to); to.style.translate = k; g[0] = T.x - b.x; g[1] = T.y - b.y; }   // its own translate (a centred -50%) is replaced while it moves
  const s = center ? Math.max(F.width / T.width, F.height / T.height) : F.width / T.width;
  const w = F.width / s, h = F.height / s, x0 = center ? (T.width - w) / 2 : 0, y0 = center ? (T.height - h) / 2 : 0;
  const r = (F.r ?? 0) / s, f = v => Math.round(v * 100) / 100 + "px";
  return [
    { translate: `${f(F.x - T.x - s * x0 + (1 - s) * m.e + g[0])} ${f(F.y - T.y - s * y0 + (1 - s) * m.f + g[1])}`, scale: `${s}`, transformOrigin: "0 0",
      clipPath: `inset(${f(y0)} ${f(T.width - x0 - w)} ${f(Math.max(0, T.height - y0 - h))} ${f(x0)} round ${f(r)})` },
    { translate: `${f(g[0])} ${f(g[1])}`, scale: "1", transformOrigin: "0 0", clipPath: `inset(${f(-S)} round ${f(radius(to, T))})` },   // ends past its shadow: nothing snaps when dropped
    { clipPath: `inset(0px round ${f(radius(to, T))})` }];
}
const gone = el => { if (!(el instanceof Element)) return false; const r = box(el); return !el.isConnected || !r.width || r.bottom < 0 || r.top > innerHeight || r.right < 0 || r.left > innerWidth; };
const rectOf = el => el instanceof Element ? Object.assign(box(el).toJSON(), { r: radius(el) }) : el;
const fade = (slot, n, ti, tc, pseudo) => [slot, n, { opacity: 0 }, { opacity: 1 }, ti, tc, pseudo];
/* the content inside a surface (rows, meta, controls, tools) fades and lifts in just after the surface, one row
   about 25 ms after the next (squeezed so the last still lands with the surface), and leaves first on close */
const reveals = (els, red, D = 200) => {
  const step = Math.min(25 / D, .25 / Math.max(1, els.length - 1));
  return els.map((n, i) => red ? fade("reveal" + i, n)
    : ["reveal" + i, n, { opacity: 0, translate: "0 .3em" }, { opacity: 1, translate: "0 0" }, [.25 + i * step, .5], [0, .35]]);
};
/* how far an element's outer shadows reach: a clip that ends there has let the whole shadow in before it is dropped */
const reach = el => Math.min(120, Math.max(0, ...getComputedStyle(el).boxShadow.split(/,(?![^(]*\))/).filter(v => !/inset/.test(v))
  .map(v => { const [x = 0, y = 0, b = 0, sp = 0] = (v.match(/-?[\d.]+px/g) || []).map(parseFloat); return Math.max(Math.abs(x), Math.abs(y)) + b + sp; })));

/* menus, popovers, tooltips, sheets and dialogs */
export function openFrom(trigger, surface, o = {}) {
  const st = state(surface);
  wire(st, trigger, surface, o);
  st.build = (red, open) => {
    const host = surface.closest("dialog") || surface, back = [...(host.tagName === "DIALOG" && st.modal ? [fade("backdrop", host, [0, 1], [0, 1], "::backdrop")] : []), ...(o.backdrop ? [fade("scrim", o.backdrop)] : [])];
    const rows = [...surface.querySelectorAll(o.reveal ?? "[data-reveal]")];
    if (red) return { tracks: [fade("surface", surface), ...back, ...reveals(rows, true)], D: 150 };
    const role = surface.getAttribute("role"), T = box(surface), W = innerWidth, H = innerHeight;
    const edge = o.edge ?? (T.right >= W - 1 && T.left > 0 && T.height > H * .9 ? "right" : T.left <= 1 && T.right < W && T.height > H * .9 ? "left"
      : T.bottom >= H - 1 && T.top > 0 && T.width > W * .9 ? "bottom" : T.top <= 1 && T.bottom < H && T.width > W * .9 ? "top" : null);
    if (edge) {                                              // a sheet slides from the edge it is attached to
      const v = { right: "100% 0", left: "-100% 0", bottom: "0 100%", top: "0 -100%" }[edge];
      const D = duration(T, { ...T.toJSON(), x: T.x + (edge === "right" ? T.width : edge === "left" ? -T.width : 0), y: T.y + (edge === "bottom" ? T.height : edge === "top" ? -T.height : 0) });
      return { tracks: [["surface", surface, { translate: v }, { translate: "0 0" }], ...back, ...reveals(rows, false, D)], D };
    }
    if (st.modal && !(open === false && gone(trigger))) {   // a dialog grows out of the button
      const F = rectOf(trigger), D = duration(F, T);
      const [c, op, via] = flip(F, surface, "center");
      return { tracks: [["surface", surface, c, op, , , , , via], fade("fade", surface, [0, .25], [.6, .4]), ...back, ...reveals(rows, false, D)], D };
    }
    const tip = role === "tooltip", O = origin(trigger, surface), s = o.scale ?? (tip ? .98 : .96);
    const D = tip ? 140 : 200;
    return { tracks: [["surface", surface, { scale: `${s}`, transformOrigin: O }, { scale: "1", transformOrigin: O }], fade("fade", surface, [0, .6], [0, 1]), ...reveals(rows, false, D)], D };
  };
  return run(st, true, o);
}

/* a card into its detail, an image into its lightbox; `from` may also be a DOMRect when it is gone */
export function morph(from, to, o = {}) {
  const st = state(to), same = from.tagName === "IMG" && to.tagName === "IMG", anchor = o.anchor ?? (same ? "center" : "top");
  wire(st, from, to, o);
  st.build = (red, open) => {
    const host = to.closest("dialog") || to, el = from instanceof Element ? [from] : [];
    const back = [...(host.tagName === "DIALOG" ? [fade("backdrop", host, [0, 1], [0, 1], "::backdrop")] : []), ...(o.backdrop ? [fade("scrim", o.backdrop)] : [])];
    const hold = el.map(n => ["from", n, same ? { opacity: 1 } : { opacity: 1, filter: "blur(0px)" }, same ? { opacity: 0 } : { opacity: 0, filter: `blur(${o.blur ?? 4}px)` }, same ? [0, 0] : [0, .3], same ? [1, 0] : [.55, .45], undefined, true]);
    const rows = [...to.querySelectorAll(o.reveal ?? "[data-reveal]")];
    if (red) return { tracks: [fade("fade", to), ...back, ...reveals(rows, true)], D: 150 };
    if (!open && gone(from)) return { tracks: [["surface", to, { scale: ".96", opacity: 0 }, { scale: "1", opacity: 1 }], ...back], D: 240 };
    const F = rectOf(from), D = duration(F, box(to));
    const [c, op, via] = flip(F, to, anchor);
    return { tracks: [["surface", to, c, op, , , , , via], ...hold, ...(same ? [] : [fade("fade", to, [0, .25], [.6, .4])]), ...back, ...reveals(rows, false, D)], D };
  };
  return run(st, true, o);
}

/* the element changes layout itself (data-open); the runtime keeps the eye on it: the box is clipped from
   its old size to its new one, children that moved slide from their old place, [data-reveal] parts fade in */
export function growInPlace(el, o = {}) {
  const st = state(el), attr = o.attr ?? "data-open", reveal = o.reveal ?? "[data-reveal]";
  st.hide = () => el.removeAttribute(attr);
  st.enter = () => el.setAttribute(attr, "");
  st.leave = () => {};
  st.build = red => {
    const kids = [...(o.items ?? el.children)].filter(n => !n.matches(reveal)), shown = [...el.querySelectorAll(reveal)];
    if (red) return { tracks: reveals(shown, true), D: 150 };
    el.removeAttribute(attr);
    const C = box(el), cr = radius(el, C), ck = kids.map(box);
    el.setAttribute(attr, "");                              // the move runs in the open layout; closing removes data-open as it lands
    const O = box(el), f = v => Math.round(v * 100) / 100 + "px", S = reach(el), D = duration(C, O);
    const tracks = [["box", el, { clipPath: `inset(${f(C.top - O.top)} ${f(O.right - C.right)} ${f(O.bottom - C.bottom)} ${f(C.left - O.left)} round ${f(cr)})` },
      { clipPath: `inset(${f(-S)} round ${f(radius(el, O))})` }, , , , , { clipPath: `inset(0px round ${f(radius(el, O))})` }], ...reveals(shown, false, D)];
    kids.forEach((n, i) => { const b = box(n), a = ck[i]; if (a.width && b.width && (a.x !== b.x || a.y !== b.y)) tracks.push(["item" + i, n, { translate: `${f(a.x - b.x)} ${f(a.y - b.y)}` }, { translate: "0px 0px" }]); });
    return { tracks, D };
  };
  return run(st, o.open ?? !st.open, o);
}

/* route changes, where the card is gone once the detail renders: a View Transition shares the element.
   Without the API (or under reduced motion) it renders, then runs morph() from the rect the card had. */
export async function viewMorph(from, update, o = {}) {
  const name = o.name ?? "sm-morph";
  if (!document.startViewTransition || reduced()) { const F = rectOf(from), to = await update(); return to && morph(F, to, o); }
  if (!document.getElementById("sm-vt")) document.head.append(Object.assign(document.createElement("style"), { id: "sm-vt",
    textContent: `::view-transition-group(*){animation-duration:${o.duration ?? 420}ms;animation-timing-function:${ENTER}}` }));
  from.style.viewTransitionName = name;
  let to;
  const vt = document.startViewTransition(async () => { from.style.viewTransitionName = ""; to = await update(); if (to) to.style.viewTransitionName = name; });
  vt.finished.finally(() => to && (to.style.viewTransitionName = ""));
  return vt;
}
