// How the kit's menus, dialogs and drawers move: a surface opens from what
// opened it and closes back into it, faster than it opened, moving only
// translate, scale, opacity and clip-path (.agents/skills/surface-morph). A
// drawer follows the finger and closes on a flick (.agents/skills/drag-physics).
// The math is pure; the DOM is touched only when a function is called.

/** A box in viewport pixels, with its corner radius where it matters. */
export type Box = {
  left: number;
  top: number;
  width: number;
  height: number;
  r?: number;
};

const clamp = (v: number, min: number, max: number) =>
  Math.min(max, Math.max(min, v));

// A critically damped spring, x(t) = 1 − (1 + kt)·e^(−kt) with k = 9.2 over
// the duration, as a CSS linear() curve: it leaves at zero speed, is half way
// at 18% of the time and settles without overshoot. workspace.css holds the
// same curve as --hf-ease-spring.
const SPRING = `linear(${Array.from({ length: 61 }, (_, i) =>
  i === 60
    ? 1
    : +(1 - (1 + (9.2 * i) / 60) * Math.exp((-9.2 * i) / 60)).toFixed(4),
).join(",")})`;
/** The easing a surface opens on: the spring, else its nearest cubic-bezier. */
export const enterEasing = () =>
  typeof CSS !== "undefined" &&
  CSS.supports("animation-timing-function", SPRING)
    ? SPRING
    : "cubic-bezier(0.2, 0.8, 0.2, 1)";
/** The easing a surface closes on: eased at both ends, so it lands. */
export const RETURN = "cubic-bezier(0.4, 0, 0.2, 1)";

/** Whether the reader asked for less motion: surfaces then only fade. */
export const reducedMotion = () =>
  typeof matchMedia !== "undefined" &&
  matchMedia("(prefers-reduced-motion: reduce)").matches;

/**
 * How long a surface takes to travel from one box to another:
 * clamp(240, 160 + 7·√d, 520) ms, d being how far its centre moves plus half
 * the change in its size. A close takes 0.7 of it.
 */
export function travel(a: Box, b: Box) {
  const d =
    Math.hypot(
      a.left + a.width / 2 - b.left - b.width / 2,
      a.top + a.height / 2 - b.top - b.height / 2,
    ) +
    (Math.abs(a.width - b.width) + Math.abs(a.height - b.height)) / 2;
  return Math.round(clamp(160 + 7 * Math.sqrt(d), 240, 520));
}

/**
 * Where a placed surface grows from, in its own pixels: the trigger's centre
 * clamped into the surface. A menu below its button grows from its top edge
 * under the button's centre; flipped above it, from its bottom edge. A point
 * (a zero-size trigger) gives the corner a context menu opened at.
 */
export function originIn(trigger: Box, surface: Box) {
  const x = clamp(
      trigger.left + trigger.width / 2 - surface.left,
      0,
      surface.width,
    ),
    y = clamp(
      trigger.top + trigger.height / 2 - surface.top,
      0,
      surface.height,
    );
  return `${Math.round(x)}px ${Math.round(y)}px`;
}

/**
 * The frame a dialog grows out of its trigger from (container transform): one
 * uniform scale, so text never stretches, that covers the trigger's box, a
 * translate that puts the scaled card over it and a clip that crops the card
 * to the trigger's box and radius. Its transform-origin is the card's top left.
 */
export function grownFrom(from: Box, to: Box) {
  const s = Math.max(from.width / to.width, from.height / to.height),
    w = from.width / s,
    h = from.height / s,
    x0 = (to.width - w) / 2,
    y0 = (to.height - h) / 2,
    px = (v: number) => `${Math.round(v * 100) / 100}px`;
  return {
    translate: `${px(from.left - to.left - s * x0)} ${px(from.top - to.top - s * y0)}`,
    scale: `${Math.round(s * 10000) / 10000}`,
    clipPath: `inset(${px(y0)} ${px(to.width - x0 - w)} ${px(to.height - y0 - h)} ${px(x0)} round ${px((from.r ?? 0) / s)})`,
  };
}

/**
 * A pull past a limit: `over` px of finger travel moves less and less, never
 * reaching `dim` (the element's own size). There is no wall anywhere.
 */
export const rubber = (over: number, dim: number) =>
  Math.sign(over) * (1 - 1 / ((Math.abs(over) * 0.55) / dim + 1)) * dim;

/**
 * A drag's velocity in px/s from its samples ([time ms, position px], oldest
 * first): the least-squares slope of the last 100 ms, read when the finger
 * lifted at `now`. A finger that rested 40 ms before lifting has none.
 */
export function velocity(samples: readonly [number, number][], now: number) {
  const last = samples.at(-1);
  if (!last || now - last[0] > 40) return 0;
  const pts = samples.filter(([t]) => last[0] - t <= 100);
  if (pts.length < 2) return 0;
  const n = pts.length,
    mt = pts.reduce((a, [t]) => a + t, 0) / n,
    mx = pts.reduce((a, [, x]) => a + x, 0) / n,
    den = pts.reduce((a, [t]) => a + (t - mt) ** 2, 0);
  return den
    ? (pts.reduce((a, [t, x]) => a + (t - mt) * (x - mx), 0) / den) * 1000
    : 0;
}

/**
 * How far momentum alone carries a release, for a drawer or sheet: a velocity
 * losing half a percent of itself each millisecond (1000 px/s carries 200 px).
 */
export const project = (v: number) => -v / 1000 / Math.log(0.995);

/**
 * A settle that leaves at the finger's speed: a duration matched to it and a
 * cubic-bezier whose first slope is exactly that speed, toward a target
 * `distance` px away.
 */
export function glide(distance: number, v: number) {
  const d = Math.abs(distance),
    D0 = clamp(160 + 7 * Math.sqrt(d), 240, 520);
  if (d < 0.5) return { duration: 0, easing: "linear" };
  const toward = v * Math.sign(distance),
    duration = Math.round(
      toward > 0 ? clamp(((2 * d) / toward) * 1000, 200, D0) : D0,
    ),
    slope = (toward * duration) / 1000 / d;
  let x1 = 0.2,
    y1 = slope * x1;
  if (y1 > 1) [x1, y1] = [1 / slope, 1];
  y1 = Math.max(y1, -0.5);
  return {
    duration,
    easing: `cubic-bezier(${+x1.toFixed(4)}, ${+y1.toFixed(4)}, 0.25, 1)`,
  };
}

/** An element's box and its corner radius (at most half its shorter side). */
export function boxOf(el: Element): Box {
  const { left, top, width, height } = el.getBoundingClientRect();
  return {
    left,
    top,
    width,
    height,
    r: Math.min(
      parseFloat(getComputedStyle(el).borderTopLeftRadius) || 0,
      width / 2,
      height / 2,
    ),
  };
}

/** Whether a box is on screen, so a surface can come from or go into it. */
export const onScreen = (b: Box) =>
  b.width > 0 &&
  b.height > 0 &&
  b.top + b.height > 0 &&
  b.left + b.width > 0 &&
  b.top < innerHeight &&
  b.left < innerWidth;

/**
 * One step of a critically damped spring toward `target`, exactly: where it
 * is (`x`) and how fast it moves (`v`, per second) after `dt` ms, at a pace of
 * `omega` per second (14 settles in about 300 ms). It never oscillates.
 *
 * @example
 * damp(0, 0, 1, 1000, 14) // [≈1, ≈0]
 */
export function damp(
  x: number,
  v: number,
  target: number,
  dt: number,
  omega: number,
): [number, number] {
  const t = dt / 1000,
    d = x - target,
    e = Math.exp(-omega * t),
    c = v + omega * d;
  return [target + (d + c * t) * e, (v - omega * c * t) * e];
}

/**
 * Where a progress line's target creeps to while no news comes: half the
 * way left to `cap` every `pace` ms, so it slows down and never arrives.
 *
 * @example
 * creep(0, 0.9, 2000, 2000) // 0.45
 */
export const creep = (target: number, cap: number, dt: number, pace: number) =>
  target < cap ? cap - (cap - target) * 2 ** (-dt / pace) : target;

/**
 * A position held between `min` and `max`, rubber-banded past either: what
 * a drag shows where a rest would clamp it (`dim` is the frame's size).
 *
 * @example
 * band(-50, 0, 100, 400) // ≈ −25.7: about half the pull, less the further
 */
export const band = (x: number, min: number, max: number, dim: number) =>
  x < min
    ? min + rubber(x - min, dim)
    : x > max
      ? max + rubber(x - max, dim)
      : x;

/**
 * The position band() shows at `y`, undone: where a drag grabbed while past
 * a limit (a snap back caught mid-flight) starts, so nothing jumps.
 *
 * @example
 * unband(band(-50, 0, 100, 400), 0, 100, 400) // ≈ −50
 */
export function unband(y: number, min: number, max: number, dim: number) {
  const out = y < min ? min - y : y > max ? y - max : 0;
  if (!out) return y;
  // rubber's inverse, held short of the frame's size it never reaches.
  const over = (dim / 0.55) * (1 / (1 - Math.min(out, dim * 0.999) / dim) - 1);
  return y < min ? min - over : max + over;
}
