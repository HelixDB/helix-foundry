// The schema canvas's view (suggested-ontology.tsx): where the drawn schema
// sits in its frame and how large. Pure, so the pan and zoom rules are
// tested without a browser.

/** A translation (px, in the frame) and a scale, applied in that order. */
export type View = { x: number; y: number; k: number };
export type Size = { w: number; h: number };
export type Point = [number, number];

/** The scales the reader may zoom between. */
export const ZOOM = { min: 0.2, max: 2 } as const;
/** Room kept between the schema and the frame's edges. */
export const PAD = 24;
/**
 * The strip the zoom toolbar takes at the frame's foot, kept clear below
 * PAD, so the toolbar never covers a card at rest.
 */
export const TOOLBAR = 44;

/** How long each part of the schema takes to appear, in ms. */
export const ENTRANCE = {
  card: 500,
  line: 450,
  arrow: 250,
  pill: 300,
} as const;

/**
 * When the `k`th of `n` cards (from the hub outward) appears, and the links
 * that wait for it, in ms after the schema mounts: its lines are drawn as it
 * settles, their arrowheads as they arrive, their names meanwhile. The cards
 * follow one another by 70 ms, or by less so that the last starts at 320 ms:
 * a schema of any size is whole within a second (each part's `ENTRANCE`
 * included).
 *
 * @example
 * entrance(2, 5) // { card: 140, line: 260, arrow: 530, pill: 440 }
 * entrance(79, 80) // { card: 320, line: 440, arrow: 710, pill: 620 }
 */
export function entrance(
  k: number,
  n: number,
): Record<keyof typeof ENTRANCE, number> {
  const card = Math.round(k * Math.min(70, 320 / Math.max(1, n - 1)));
  return { card, line: card + 120, arrow: card + 390, pill: card + 300 };
}

const clampK = (k: number) => Math.min(ZOOM.max, Math.max(ZOOM.min, k));

/**
 * The whole schema filling the frame, centred above the toolbar's strip: as
 * large as the frame's tighter side allows, within ZOOM.
 *
 * @example
 * fit({ w: 1000, h: 500 }, { w: 524, h: 444 }) // { x: 24, y: 81, k: 0.476 }
 */
export function fit(content: Size, frame: Size): View {
  const k = clampK(
    Math.min(
      (frame.w - 2 * PAD) / content.w,
      (frame.h - 2 * PAD - TOOLBAR) / content.h,
    ),
  );
  return clamp({ x: PAD, y: PAD, k }, content, frame);
}

/**
 * Where the schema may rest at scale `k`, per axis: its least and most
 * translation. Along an axis it fits, both are the centred place; along one
 * it overflows, its edges come no further in than PAD (and its foot no
 * further up than the toolbar's strip), as a scrolled box's are.
 *
 * @example
 * limits(1, { w: 1000, h: 100 }, { w: 400, h: 344 })
 * // { x: [-624, 24], y: [100, 100] }
 */
export function limits(
  k: number,
  content: Size,
  frame: Size,
): { x: Point; y: Point } {
  const axis = (size: number, room: number): Point => {
    const drawn = size * k;
    if (drawn + 2 * PAD <= room)
      return [(room - drawn) / 2, (room - drawn) / 2];
    return [room - drawn - PAD, PAD];
  };
  return {
    x: axis(content.w, frame.w),
    y: axis(content.h, frame.h - TOOLBAR),
  };
}

/** Whether a drag can move the schema along each axis at scale `k`. */
export function pans(k: number, content: Size, frame: Size) {
  const { x, y } = limits(k, content, frame);
  return { x: x[0] < x[1], y: y[0] < y[1] };
}

/**
 * Keeps the schema where it can be read, within its limits(). A pan that
 * clamp() undoes is one the frame can't make, so the page may scroll
 * instead.
 *
 * @example
 * clamp({ x: 500, y: 0, k: 1 }, { w: 1000, h: 100 }, { w: 400, h: 344 })
 * // { x: 24, y: 100, k: 1 }: the left edge PAD in, the height centred
 */
export function clamp(v: View, content: Size, frame: Size): View {
  const { x, y } = limits(v.k, content, frame),
    hold = (at: number, [lo, hi]: Point) => Math.min(hi, Math.max(lo, at));
  return { x: hold(v.x, x), y: hold(v.y, y), k: v.k };
}

/**
 * Zooms to `k` (within ZOOM) about `at`, a point in the frame, which stays
 * under the pointer or between the fingers.
 *
 * @example
 * zoomAt({ x: 0, y: 0, k: 1 }, 2, [100, 50]) // { x: -100, y: -50, k: 2 }
 */
export function zoomAt(v: View, k: number, at: Point): View {
  const next = clampK(k),
    r = next / v.k;
  return {
    x: at[0] - (at[0] - v.x) * r,
    y: at[1] - (at[1] - v.y) * r,
    k: next,
  };
}

/**
 * The view that shows `box` (in the schema's units) whole, moving as little
 * as it can, or `v` itself when it already does: a card the keyboard
 * reaches comes into view, above the toolbar's strip.
 *
 * @example
 * reveal({ x: 0, y: 0, k: 1 }, { x: 900, y: 0, w: 200, h: 100 }, { w: 1000, h: 544 })
 * // { x: -124, y: 24, k: 1 }
 */
export function reveal(
  v: View,
  box: { x: number; y: number; w: number; h: number },
  frame: Size,
): View {
  const axis = (at: number, start: number, size: number, room: number) => {
    const lo = at + start * v.k,
      hi = lo + size * v.k;
    if (lo >= PAD && hi <= room - PAD) return at;
    // Too large to show whole: its start comes into view.
    if (hi - lo > room - 2 * PAD || lo < PAD) return at + PAD - lo;
    return at - (hi - (room - PAD));
  };
  return {
    x: axis(v.x, box.x, box.w, frame.w),
    y: axis(v.y, box.y, box.h, frame.h - TOOLBAR),
    k: v.k,
  };
}
