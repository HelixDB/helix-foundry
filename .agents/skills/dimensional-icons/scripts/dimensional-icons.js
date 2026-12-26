// dimensional-icons.js — <dim-icon>: a rendered 3D icon (a transparent PNG) that acts out one small,
// real action when it's tapped or selected, with the timings measured from Airbnb's 2025 tab icons.
// The PNG moves as one rigid object (press, float, rock, rattle, hop, sway, a turn), a highlight
// sweeps across it, and a contact shadow drawn in CSS stays on the floor and tightens or fades as the
// object lifts. For richer motion it can play a short pre-rendered clip of the same icon (WebM with
// alpha, or MP4 on the page colour): a lamp switching on, a fan spinning up. Zero dependencies.
//
//   import { define } from "./dimensional-icons.js"; define();
//   <dim-icon src="icons/bell.png" motion="press" label="Services"></dim-icon>
//   <dim-icon src="icons/lamp.png" clip="icons/lamp.webm" clip-on="select" selected></dim-icon>
//   icon.play()                  plays its tap motion (or clip) once; resolves when it lands
//   icon.selected = true         plays select and holds its end (a lit lamp); false eases back
//   icon.seek("tap", 420)        draws that exact moment, paused (screenshots, recordings, tests)
//
// Under prefers-reduced-motion nothing moves: tap does nothing visible, select shows its end state
// at once (the clip's last frame), idle never starts.

/* ---------- motion, measured ---------- */
const bez = ([x1, y1, x2, y2]) => { const B = (a, b, s) => 3 * a * s * (1 - s) ** 2 + 3 * b * s * s * (1 - s) + s ** 3;
  return t => { if (t <= 0) return 0; if (t >= 1) return 1; let lo = 0, hi = 1; for (let i = 0; i < 26; i++) { const m = (lo + hi) / 2; B(x1, x2, m) < t ? lo = m : hi = m; } return B(y1, y2, (lo + hi) / 2); }; };
const spring = (z, w) => { const f = x => { const wd = w * Math.sqrt(1 - z * z); return 1 - Math.exp(-z * w * x) * (Math.cos(wd * x) + z * w / wd * Math.sin(wd * x)); }; const e = f(1); return t => t <= 0 ? 0 : t >= 1 ? 1 : f(t) + (1 - e) * t ** 3; };
export const EASE = { out: bez([.22, .8, .3, 1]), in: bez([.5, 0, .8, .4]), inOut: bez([.65, 0, .35, 1]), spring: spring(.5, 11), settle: t => t >= 1 ? 1 : 1 - (1 + 9 * t) * Math.exp(-9 * t) + t ** 4 * 10 * Math.exp(-9) };
/* keys: [ms, value, ease into this key]; values are in % of the icon's size (y, x) or degrees (r, ry) */
const track = keys => t => { if (t <= keys[0][0]) return keys[0][1]; for (let i = 1; i < keys.length; i++) if (t <= keys[i][0]) { const [t0, a] = keys[i - 1], [t1, b, e] = keys[i]; return a + (b - a) * EASE[e ?? "inOut"]((t - t0) / (t1 - t0)); } return keys.at(-1)[1]; };
/* Each motion: duration, and per-time y (lift, % of the icon, up is negative), r (tilt, deg, about the
   base), s (scale), ry (turn, deg), sheen (0–1 progress of the highlight sweep, or null). */
export const MOTIONS = {
  // the bell's dome: down 9% of its height in ~110 ms, springs back just past rest, settles by ~900 ms
  press: { ms: 900, y: track([[0, 0], [110, 3.2, "in"], [900, 0, "spring"]]), s: track([[0, 1], [110, .97, "in"], [900, 1, "spring"]]), sheen: [80, 620] },
  // the balloon: up ~9% in 330 ms, sinks ~4% below rest by ~760 ms, settles at 1300 ms
  float: { ms: 1300, y: track([[0, 0], [330, -8, "out"], [760, 3.5, "inOut"], [1300, 0, "inOut"]]) },
  // a lid or a small object that lifts and lands
  hop: { ms: 800, y: track([[0, 0], [260, -7, "out"], [560, 0, "in"], [680, .8, "out"], [800, 0, "inOut"]]) },
  // three swings about the base, decaying (a clock ringing, a bell rattling)
  rattle: { ms: 800, r: track([[0, 0], [90, 6, "out"], [240, -4.2, "inOut"], [400, 2.4, "inOut"], [560, -1.1, "inOut"], [800, 0, "inOut"]]) },
  // the bell's slow idle rock: ±2.2° over 1.7 s
  rock: { ms: 1700, r: track([[0, 0], [420, 2.2, "inOut"], [1000, -1.8, "inOut"], [1700, 0, "inOut"]]) },
  // a pendulum sway from the base, decaying
  sway: { ms: 1100, r: track([[0, 0], [220, 4, "out"], [520, -2.4, "inOut"], [800, 1, "inOut"], [1100, 0, "inOut"]]) },
  // Homes turning to face you: from a three-quarter turn to front, no overshoot (850 ms); a PNG can only hint it
  turn: { ms: 850, ry: track([[0, -22], [850, 0, "settle"]]), sheen: [200, 850] },
  // a slow hover, looping (idle only)
  bob: { ms: 3200, loop: true, y: track([[0, 0], [1600, -2.2, "inOut"], [3200, 0, "inOut"]]) },
};
export const DURATION = Object.fromEntries(Object.entries(MOTIONS).map(([k, m]) => [k, m.ms]));
const FADE = 150; // ms: the PNG and the clip crossfade, so a slightly softer video frame never pops in
const reducedMotion = () => globalThis.matchMedia?.("(prefers-reduced-motion: reduce)").matches;

/* the pose at time t (ms) of a motion: what the element's layers get */
export function pose(name, t) {
  const m = MOTIONS[name]; if (!m) return { y: 0, r: 0, s: 1, ry: 0, sheen: null, lift: 0 };
  const tt = m.loop ? t % m.ms : Math.min(t, m.ms), y = m.y?.(tt) ?? 0;
  const sheen = m.sheen && tt >= m.sheen[0] && tt <= m.sheen[1] ? (tt - m.sheen[0]) / (m.sheen[1] - m.sheen[0]) : null;
  return { y, r: m.r?.(tt) ?? 0, s: m.s?.(tt) ?? 1, ry: m.ry?.(tt) ?? 0, sheen, lift: Math.max(0, -y) };
}

/* ---------- <dim-icon> ---------- */
const CSS = `:host{display:inline-block;width:48px;height:48px;position:relative;line-height:0;-webkit-tap-highlight-color:transparent;contain:layout}
.stage{position:absolute;inset:0;perspective:600px}
.floor{position:absolute;left:var(--sx,50%);top:var(--sy,90%);width:var(--sw,60%);height:calc(var(--sw,60%) * .12);translate:-50% -50%;border-radius:50%;
  background:radial-gradient(closest-side,rgb(0 0 0 / var(--sa,.22)),rgb(0 0 0 / calc(var(--sa,.22) * .45)) 55%,transparent);filter:blur(calc(var(--px,48px) * .012));pointer-events:none}
:host([shadow="none"]) .floor{display:none}
.obj{position:absolute;inset:0;transform-origin:var(--sx,50%) var(--sy,90%);will-change:transform}
img,video{position:absolute;inset:0;width:100%;height:100%;object-fit:contain;display:block;pointer-events:none;user-select:none}
video{opacity:0}
.sheen{position:absolute;inset:0;opacity:0;pointer-events:none;mix-blend-mode:soft-light;
  background:linear-gradient(105deg,transparent 35%,rgb(255 255 255 / .9) 50%,transparent 65%) no-repeat;background-size:300% 100%;
  -webkit-mask:var(--mask) center/contain no-repeat;mask:var(--mask) center/contain no-repeat}`;

export class DimIcon extends (globalThis.HTMLElement ?? class {}) {
  static observedAttributes = ["src", "clip", "selected", "label", "idle", "motion", "floor"];
  #img; #video; #obj; #floor; #sheen; #raf = 0; #run = null; #state = "rest"; #base = null; #done = null; #clipReady = false;
  constructor() {
    super();
    const root = this.attachShadow({ mode: "open" });
    root.innerHTML = `<style>${CSS}</style><div class="stage"><div class="floor"></div><div class="obj"><img alt=""><video muted playsinline preload="auto"></video><div class="sheen"></div></div></div>`;
    this.#floor = root.querySelector(".floor"); this.#obj = root.querySelector(".obj"); this.#img = root.querySelector("img");
    this.#video = root.querySelector("video"); this.#sheen = root.querySelector(".sheen");
  }
  connectedCallback() { if (this.hasAttribute("label") && !this.hasAttribute("role")) this.setAttribute("role", "img"); this.#loop(); }
  disconnectedCallback() { cancelAnimationFrame(this.#raf); }
  attributeChangedCallback(name, old, val) {
    if (name === "label") { val ? this.setAttribute("aria-label", val) : this.removeAttribute("aria-label"); if (val && !this.hasAttribute("role")) this.setAttribute("role", "img"); }
    else if (name === "src") { this.#img.src = val ?? ""; this.#sheen.style.setProperty("--mask", val ? `url("${new URL(val, document.baseURI).href}")` : "none"); this.#base = null; this.#img.decode?.().then(() => this.#measure()).catch(() => {}); }
    else if (name === "clip") { this.#clipReady = false; this.#video.src = val ?? ""; if (val) this.#video.addEventListener("loadeddata", () => { this.#clipReady = true; if (this.#state === "selected" && this.#clipOn() === "select") this.#showClipEnd(); }, { once: true }); }
    else if (name === "selected") { const on = val !== null; if ((this.#state === "selected") !== on) { this.#state = on ? "selected" : "rest"; if (this.isConnected) this.play(on ? "select" : "deselect"); } }
    else if (name === "idle") this.#loop();
    else if (name === "floor" && val) { const [x, y, w] = val.split(/[\s,]+/).map(Number); this.#base = { x, y, w }; this.style.setProperty("--sx", `${x * 100}%`); this.style.setProperty("--sy", `${y * 100 - .6}%`); this.style.setProperty("--sw", `${w * 92}%`); }
  }
  get selected() { return this.hasAttribute("selected"); }
  set selected(v) { this.toggleAttribute("selected", !!v); }
  #clipOn() { return this.getAttribute("clip-on") ?? "tap"; }
  /* where the object stands: the lowest opaque row of the PNG, and how wide it is there */
  #measure() {
    if (this.hasAttribute("floor")) return;
    try {
      const im = this.#img, n = 96, c = document.createElement("canvas"); c.width = c.height = n; const g = c.getContext("2d", { willReadFrequently: true }); g.drawImage(im, 0, 0, n, n);
      const d = g.getImageData(0, 0, n, n).data; let bottom = -1, x0 = n, x1 = 0;
      for (let y = n - 1; y >= 0 && bottom < 0; y--) for (let x = 0; x < n; x++) if (d[(y * n + x) * 4 + 3] > 160) { bottom = y; break; }
      for (let y = Math.max(0, bottom - 6); y <= bottom; y++) for (let x = 0; x < n; x++) if (d[(y * n + x) * 4 + 3] > 160) { x0 = Math.min(x0, x); x1 = Math.max(x1, x); }
      if (bottom < 0) return;
      this.#base = { x: (x0 + x1 + 1) / 2 / n, y: (bottom + 1) / n, w: (x1 - x0 + 1) / n };
      this.style.setProperty("--sx", `${this.#base.x * 100}%`); this.style.setProperty("--sy", `${this.#base.y * 100 - .6}%`); this.style.setProperty("--sw", `${this.#base.w * 92}%`);
    } catch { /* a cross-origin PNG without CORS: set floor="x y width" (fractions of the icon) yourself */ }
  }
  /* play: "tap" (the motion attribute's motion, or the clip if clip-on="tap"), "select", "deselect", or a motion name */
  play(name = "tap") {
    cancelAnimationFrame(this.#raf); this.#done?.(); this.#done = null;
    const motion = name === "tap" || name === "select" ? (this.getAttribute(name === "select" ? "select-motion" : "motion") ?? (name === "select" ? "turn" : "press")) : name;
    const useClip = this.#clipReady && (name === this.#clipOn() || (name === "tap" && this.#clipOn() === "tap"));
    if (reducedMotion()) { this.#apply(pose("", 0)); if (name === "select" && useClip) this.#showClipEnd(); if (name === "deselect") this.#hideClip(); return Promise.resolve(); }
    if (name === "deselect") { this.#hideClip(150); return Promise.resolve(); }
    if (useClip) return this.#playClip(name);
    this.#run = { motion, t0: performance.now() }; this.#loop();
    return new Promise(r => { this.#done = r; });
  }
  /* draw the exact moment t (ms) of a motion or of the clip, paused; returns a promise that settles when the clip frame is ready */
  seek(name, t) {
    cancelAnimationFrame(this.#raf); this.#run = null;
    if (name === "clip") { const v = this.#video, k = Math.min(1, Math.max(0, t / FADE)); v.pause(); v.style.transition = this.#img.style.transition = "none"; v.style.opacity = k; this.#img.style.opacity = 1 - k * .999; const to = Math.min(t / 1000, Math.max(0, v.duration - .001 || 0));
      if (Math.abs(v.currentTime - to) < 1e-4) return Promise.resolve(); return new Promise(r => { v.addEventListener("seeked", r, { once: true }); v.currentTime = to; }); }
    this.#apply(pose(name, t)); return Promise.resolve();
  }
  #playClip(name) {
    const v = this.#video; v.currentTime = 0; v.loop = false; this.#apply(pose("", 0));
    return v.play().then(() => { v.style.transition = this.#img.style.transition = `opacity ${FADE}ms`; v.style.opacity = 1; this.#img.style.opacity = 0; return new Promise(r => v.addEventListener("ended", r, { once: true })); })
      .then(() => { if (name !== "select") this.#hideClip(FADE); }).catch(() => {});
  }
  #showClipEnd() { const v = this.#video; const go = () => { v.currentTime = Math.max(0, v.duration - .05); v.style.opacity = 1; this.#img.style.opacity = 0; }; v.readyState >= 1 ? go() : v.addEventListener("loadedmetadata", go, { once: true }); }
  #hideClip(ms = 0) { const v = this.#video; v.style.transition = `opacity ${ms}ms`; this.#img.style.transition = `opacity ${ms}ms`; v.style.opacity = 0; this.#img.style.opacity = 1; v.pause(); }
  #loop = () => {
    cancelAnimationFrame(this.#raf);
    const now = performance.now(), idle = this.getAttribute("idle"), reduced = reducedMotion();
    if (this.#run) {
      const t = now - this.#run.t0, m = MOTIONS[this.#run.motion]; this.#apply(pose(this.#run.motion, t));
      if (!m || t >= m.ms) { this.#run = null; this.#apply(pose("", 0)); this.#done?.(); this.#done = null; }
    } else if (idle !== null && !reduced && MOTIONS[idle || "bob"]) this.#apply(pose(idle || "bob", now));
    if (this.#run || (idle !== null && !reduced)) this.#raf = requestAnimationFrame(this.#loop);
  };
  #apply({ y, r, s, ry, sheen, lift }) {
    const size = this.clientWidth || 48;
    this.#obj.style.transform = `translateY(${y}%) rotateY(${ry}deg) rotate(${r}deg) scale(${s})`;
    // the floor stays put: a lifted object's shadow shrinks and fades; a pressed one darkens a little
    const k = Math.min(1, lift / 9);
    this.#floor.style.transform = `scale(${1 - .3 * k + (s < 1 ? (1 - s) * 1.5 : 0)})`; this.#floor.style.opacity = String(1 - .55 * k);
    this.#floor.style.setProperty("--px", `${size}px`);
    if (sheen === null) this.#sheen.style.opacity = 0;
    else { this.#sheen.style.opacity = String(Math.sin(Math.PI * sheen) * .75); this.#sheen.style.backgroundPosition = `${130 - 160 * sheen}% 0`; }
  }
}

export function define(tag = "dim-icon") { if (globalThis.customElements && !customElements.get(tag)) customElements.define(tag, class extends DimIcon {}); }
