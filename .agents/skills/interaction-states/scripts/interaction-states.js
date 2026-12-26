// interaction-states.js — every control answers at every moment: buttons that hold their width while
// a spinner works, morph it into a check and come back; press feedback for controls that aren't
// buttons; field errors with one gentle shake and a message next to the field. Pair it with
// interaction-states.css. Zero dependencies, any framework (or none).
//
//   import { pending, status, press, invalid } from "./interaction-states.js";
//   button.onclick = () => pending(button, () => save())   spinner after 100 ms, check, back to rest
//   status(button, "loading" | "success" | "idle")         the same states from your own state (React)
//   press(card)                                            press feedback + Enter/Space on a non-button
//   invalid(email, "Add the domain, like name@site.com")   aria-invalid, message under it, one shake
//   invalid(email, null)                                   clear it (also happens on input once valid)
//   del.onclick = () => confirm(del, () => api.remove(id))  first press arms, a second one inside 3 s runs it
//   copy.onclick = () => pending(copy, () => clip(text))    with an .ix-done label: "Copy" → "Copied", no jump
//   like.onclick = () => toggle(like)                      aria-pressed flips; the icon pops once turning on
//
// Any call installs one guard: clicks and submits on aria-disabled or busy controls are swallowed
// before your handlers run, so double submits can't happen. status and invalid return their
// Animation objects: pause them and set currentTime to scrub. Under prefers-reduced-motion nothing
// scales or shakes; states still change and the spinner still turns.
//
// :focus-visible needs no polyfill (Chrome 86, Firefox 85, Safari 15.4). For older Safari, the CSS
// file has an @supports fallback to :focus. Don't add the old focus-visible.js polyfill.

export const EASE = "cubic-bezier(.65,0,.25,1)", OUT = "cubic-bezier(.2,0,0,1)";
const reduced = () => matchMedia("(prefers-reduced-motion: reduce)").matches;
const wait = ms => new Promise(r => setTimeout(r, Math.max(0, ms)));

/* one path: two turns of a ring, then a check that starts on the ring. The spinner is a dash riding
   the ring; on success the dash runs off the ring into the check and grows to its length */
const C = 2 * Math.PI * 9, ARC = C * .28, LC = Math.hypot(6, 6) + Math.hypot(11, 11);
const PATH = "M3 12a9 9 0 0 0 18 0a9 9 0 0 0-18 0a9 9 0 0 0 18 0a9 9 0 0 0-18 0l6 6l11-11";
const dash = (len, at) => ({ strokeDasharray: `${len} 200`, strokeDashoffset: -at });
/* one shake: a damped sine, three swings, sampled finely enough to stay smooth at 120 Hz */
const SHAKE = Array.from({ length: 33 }, (_, i) => { const t = i / 32; return { transform: `translateX(${(.42 * Math.exp(-4.2 * t) * Math.sin(6 * Math.PI * t)).toFixed(4)}em)` }; });
const STYLE = `:where([data-ix]){position:relative}
.ix-icon{position:absolute;inset:0;margin:auto;width:1.2em;height:1.2em;opacity:0;pointer-events:none}
.ix-icon svg{display:block;width:100%;height:100%;overflow:visible}
.ix-sr{position:absolute;width:1px;height:1px;overflow:hidden;clip-path:inset(50%);white-space:nowrap}`;

let ready, live;
export function guard() {
  if (ready || typeof document === "undefined") return;
  ready = document.createElement("style"); ready.textContent = STYLE; document.head.append(ready);
  const blocked = t => t?.closest?.('[aria-disabled="true"],[data-ix-state]');
  const stop = e => { e.preventDefault(); e.stopImmediatePropagation(); };
  document.addEventListener("click", e => blocked(e.target) && stop(e), true);
  document.addEventListener("submit", e => (blocked(e.submitter) || e.target.querySelector?.("[data-ix-state]")) && stop(e), true);
  document.addEventListener("touchstart", () => {}, { passive: true });   // iOS Safari applies :active only with a touch listener
}
function say(text) {
  if (!live) { live = document.createElement("div"); live.className = "ix-sr"; live.setAttribute("aria-live", "polite"); document.body.append(live); }
  live.textContent = ""; setTimeout(() => live.textContent = text, 60);
}

/* the button keeps its label in place (opacity 0, so it keeps its width and its accessible name)
   and gets an aria-hidden icon layer centered over it */
function parts(el) {
  guard();
  if (el._ix) return el._ix;
  let label = el.querySelector(".ix-label"), icon = el.querySelector(".ix-icon");
  if (!label) { label = document.createElement("span"); label.className = "ix-label"; label.append(...el.childNodes); el.prepend(label); }
  if (!icon) { icon = document.createElement("span"); icon.className = "ix-icon"; el.append(icon); }
  icon.setAttribute("aria-hidden", "true"); el.dataset.ix = "";
  icon.innerHTML = `<svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><path d="${PATH}"/></svg>`;
  return el._ix = { label, icon, done: el.querySelector(".ix-done"), path: icon.firstChild.firstChild, shown: "idle", aria: el.getAttribute("aria-disabled") };
}
function mark(el, s, state) {
  if (state === "idle") {
    delete el.dataset.ixState; el.removeAttribute("aria-busy");
    s.aria == null ? el.removeAttribute("aria-disabled") : el.setAttribute("aria-disabled", s.aria);
  } else {
    el.dataset.ixState = state; el.setAttribute("aria-disabled", "true");      // not disabled: that would drop focus
    state === "loading" ? el.setAttribute("aria-busy", "true") : el.removeAttribute("aria-busy");
  }
}

export function status(el, state, o = {}) {
  const s = parts(el), anims = [], from = s.shown, still = o.duration === 0;
  mark(el, s, state);
  if (o.say) say(o.say);
  if (from === state) return anims;
  s.shown = state;
  const A = (n, kf, opt) => { if (still) return; const a = n.animate(kf, { duration: 200, easing: OUT, fill: "backwards", ...opt }); anims.push(a); return a; };
  const set = (n, st) => Object.assign(n.style, st);
  const at = from === "loading" ? -parseFloat(getComputedStyle(s.path).strokeDashoffset) : 0;
  if (s.done && state !== "loading" && from !== "loading") {             // a second label stacked in the same cell
    const [out, inn] = state === "success" ? [s.label, s.done] : [s.done, s.label];
    A(out, [{ opacity: 1, transform: "none" }, { opacity: 0, transform: "translateY(-.2em)" }], { duration: 120, easing: "cubic-bezier(.4,0,1,1)", fill: "none" });
    A(inn, [{ opacity: 0, transform: "translateY(.2em)" }, { opacity: 1, transform: "none" }], { duration: 220, delay: 120 });   // strictly one after the other: two labels at once read as a smudge
    set(out, { opacity: 0 }); set(inn, { opacity: 1 });
    return anims;
  }
  s.spin?.cancel(); s.spin = null;
  if (from === "idle") {                                          // label out, icon in
    A(s.label, [{ opacity: 1 }, { opacity: 0 }], { duration: 120, fill: "none" });
    A(s.icon, [{ opacity: 0, transform: "scale(.6)" }, { opacity: 1, transform: "none" }], { duration: 240 });
    set(s.label, { opacity: 0 }); set(s.icon, { opacity: 1 });
  }
  if (state === "loading") {                                      // a calm, constant dash: one turn per 900 ms
    set(s.path, dash(ARC, C / 2));
    s.spin = s.path.animate([dash(ARC, C / 2), dash(ARC, C * 1.5)], { duration: 900, iterations: Infinity });
    anims.push(s.spin);
  } else if (state === "success") {
    set(s.path, dash(LC, 2 * C));
    if (s.done) { A(s.icon, [{ opacity: 1 }, { opacity: 0 }], { duration: 160, fill: "none" }); set(s.icon, { opacity: 0 }); set(s.done, { opacity: 1 }); A(s.done, [{ opacity: 0 }, { opacity: 1 }], { duration: 240 }); }
    else if (from === "loading") A(s.path, [dash(ARC, at), dash(LC, 2 * C)], { duration: 640, easing: "cubic-bezier(.3,.3,.2,1)" });
    else A(s.path, [dash(0, 2 * C), dash(LC, 2 * C)], { duration: 360, easing: EASE });
  } else {                                                        // back to rest
    A(s.icon, [{ opacity: 1 }, { opacity: 0 }], { duration: 160, fill: "none" });
    A(s.label, [{ opacity: 0, transform: "translateY(.15em)" }, { opacity: 1, transform: "none" }], { duration: 260, delay: 80 });
    set(s.icon, { opacity: 0 }); set(s.label, { opacity: "" });
    if (s.done) { if (from === "success") A(s.done, [{ opacity: 1 }, { opacity: 0 }], { duration: 160, fill: "none" }); set(s.done, { opacity: 0 }); }
  }
  return anims;
}

export function toggle(el, on = el.getAttribute("aria-pressed") !== "true") {
  guard(); el.setAttribute("aria-pressed", String(on));
  const svg = el.querySelector("svg");
  return on && svg && !reduced() ? [svg.animate([{ transform: "none" }, { transform: "scale(1.12)", offset: .4 }, { transform: "none" }], { duration: 300, easing: OUT })] : [];
}

/* destructive actions: the first press arms the button (its .ix-confirm label, and a danger tint that
   drains away over `timeout`, inside the button's clip so it never leaves the radius); a second press inside that time runs pending(el, work). Escape, blur
   or the end of the drain disarm it. The width animates between the two labels */
export function confirm(el, work, o = {}) {
  const s = parts(el), { timeout = 3000 } = o;
  if (s.armed) { disarm(el); return pending(el, work, o); }
  let c = el.querySelector(".ix-confirm");
  if (!c) { c = document.createElement("span"); c.className = "ix-confirm"; c.textContent = o.label ?? "Click again to confirm"; s.label.after(c); }
  const anims = resize(el, () => el.dataset.ixArmed = "", o);
  const d = document.createElement("span"); d.className = "ix-drain"; d.setAttribute("aria-hidden", "true"); el.prepend(d);
  const drain = d.animate([{ transform: "scaleX(1)" }, { transform: "scaleX(0)" }], { duration: timeout, fill: "forwards" });
  drain.onfinish = () => disarm(el);
  const off = e => (e.type === "blur" || e.key === "Escape") && disarm(el);
  el.addEventListener("keydown", off); el.addEventListener("blur", off);
  s.armed = { drain, off }; say(c.textContent);
  return anims.concat(drain);
}
export function disarm(el, o = {}) {
  const s = parts(el); if (!s.armed) return [];
  s.armed.drain.cancel(); s.armed.drain.effect.target.remove(); el.removeEventListener("keydown", s.armed.off); el.removeEventListener("blur", s.armed.off); s.armed = null;
  return resize(el, () => delete el.dataset.ixArmed, o);
}
/* the width animates between the two labels. The old label stays on top, centered, and fades out
   in 90 ms; the new one fades in only once the box is wide enough to hold it, so the button's clip
   never cuts a visible letter */
const OVER = ["display", "position", "left", "top", "translate", "whiteSpace"];
function resize(el, change, o) {
  for (const n of el.querySelectorAll(".ix-label, .ix-confirm")) { n._gone?.cancel(); OVER.forEach(k => n.style[k] = ""); }   // a fade still running from the last swap
  const sel = () => el.querySelector(el.dataset.ixArmed != null ? ".ix-confirm" : ".ix-label");
  const old = sel(), w0 = el.offsetWidth; change(); const w1 = el.offsetWidth, label = sel();   // layout widths: a press scale may still be easing back
  if (o.duration === 0 || reduced() || Math.abs(w1 - w0) < .5) return [];
  Object.assign(old.style, { display: "inline", position: "absolute", left: "50%", top: "50%", translate: "-50% -50%", whiteSpace: "nowrap" });
  const gone = old._gone = old.animate([{ opacity: 1 }, { opacity: 0 }], { duration: 90, easing: "cubic-bezier(.4,0,1,1)", fill: "forwards" });
  gone.onfinish = () => { gone.cancel(); OVER.forEach(k => old.style[k] = ""); };
  return [el.animate([{ width: w0 + "px" }, { width: w1 + "px" }], { duration: 300, easing: EASE }), gone,
    label.animate([{ opacity: 0 }, { opacity: 1 }], { duration: 170, delay: w1 > w0 ? 170 : 110, easing: OUT, fill: "backwards" })];
}

/* spinner only if the work takes longer than `delay`; once shown, at least `min`; then the check
   holds for `hold` and the label comes back. A second call while busy returns the same promise */
export function pending(el, work, o = {}) {
  const s = parts(el);
  if (s.job) return s.job;
  const { delay = 100, min = 500, hold = 1100, say: words = {} } = o;
  if (s.msg?.textContent) invalid(el, null);
  mark(el, s, "loading");
  let shown = 0;
  const t = setTimeout(() => { shown = performance.now(); status(el, "loading", { say: words.loading }); }, delay);
  const settle = async () => { clearTimeout(t); if (shown) await wait(min - (performance.now() - shown)); };
  return s.job = Promise.resolve().then(typeof work === "function" ? work : () => work).then(async v => {
    await settle();
    if (hold) { status(el, "success", { say: words.success }); if (hold === Infinity) return v; await wait(hold); }
    status(el, "idle"); s.job = null; return v;
  }, async err => {
    await settle();
    status(el, "idle"); s.job = null;
    const m = typeof o.error === "function" ? o.error(err) : o.error ?? "Something went wrong. Try again.";
    if (m) invalid(el, m);
    throw err;
  });
}

export function press(el, o = {}) {
  guard();
  const native = el.matches("button, a[href], input, select, textarea, summary");
  if (!native) {
    if (!el.hasAttribute("role")) el.setAttribute("role", "button");
    if (!el.hasAttribute("tabindex")) el.tabIndex = 0;
  }
  let t0 = 0, timer;
  const off = () => el.matches('[aria-disabled="true"],[data-ix-state]');
  const down = () => { if (off()) return; clearTimeout(timer); t0 = performance.now(); el.dataset.pressed = ""; };
  const up = () => { timer = setTimeout(() => delete el.dataset.pressed, (o.min ?? 90) - (performance.now() - t0)); };
  const on = {
    pointerdown: e => e.button === 0 && down(), pointerup: up, pointercancel: up, pointerleave: e => "pressed" in el.dataset && up(),
    keydown: e => {
      if (e.repeat || e.target !== el) return;
      if (e.key === " ") { if (!native) e.preventDefault(); down(); }       // no page scroll
      if (e.key === "Enter") { down(); up(); if (!native) el.click(); }
    },
    keyup: e => { if (e.key === " " && e.target === el) { up(); if (!native) el.click(); } },
  };
  for (const k in on) el.addEventListener(k, on[k]);
  return () => { for (const k in on) el.removeEventListener(k, on[k]); delete el.dataset.pressed; };
}

/* the message goes in the element named by aria-describedby with class ix-message, or in one the
   runtime puts right after the field. Shake once per call: call it on submit, never per keystroke */
export function invalid(el, message, o = {}) {
  guard();
  const field = el.matches("input, select, textarea, [role=textbox], [role=combobox]"), anims = [], still = o.duration === 0;
  const ids = (el.getAttribute("aria-describedby") || "").split(/\s+/).filter(Boolean);
  let msg = el._ixMsg || ids.map(id => document.getElementById(id)).find(n => n?.matches(".ix-message,[data-ix-message]"));
  if (!msg && message == null) return anims;
  if (!msg) {
    msg = document.createElement("p"); msg.className = "ix-message"; msg.id = (el.id || "ix" + Math.random().toString(36).slice(2, 8)) + "-message";
    (o.after || el).after(msg); el.setAttribute("aria-describedby", [...ids, msg.id].join(" "));
  }
  el._ixMsg = msg; if (el._ix) el._ix.msg = msg;
  const A = (n, kf, opt) => { if (!still) anims.push(n.animate(kf, { easing: OUT, ...opt })); };
  if (message == null) {
    el.removeAttribute("aria-invalid");
    if (msg.textContent) A(msg, [{ opacity: 1 }, { opacity: 0 }], { duration: 160, fill: "forwards" });
    const clear = () => { msg.textContent = ""; anims[0]?.cancel(); };
    anims.length ? anims[0].onfinish = clear : clear();
    return anims;
  }
  if (field) el.setAttribute("aria-invalid", "true");
  msg.textContent = message;
  A(msg, [{ opacity: 0, transform: "translateY(-.3em)" }, { opacity: 1, transform: "none" }], { duration: 200, fill: "backwards" });
  if (o.shake !== false && !reduced()) A(el, SHAKE, { duration: 480, easing: "linear" });
  if (o.focus) el.focus(); else say(message);           // focus reads the description; don't say it twice
  if (field && !el._ixClear) {
    el._ixClear = () => (o.valid ? o.valid(el.value) : el.checkValidity()) && invalid(el, null);
    el.addEventListener("input", el._ixClear);
  }
  return anims;
}
