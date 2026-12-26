// The physics of swiping the walk's card on a touch screen (review-card.tsx
// useCardSwipe): where a release goes from where the finger left it and how
// fast, and how the card moves when it doesn't follow the finger. Pure, so
// a test can check every case; the hook owns the element.

/** A pointer sample: its x in px and its time in ms. */
export type Sample = { x: number; t: number };

// Samples older than this before the newest don't count toward velocity,
// and a finger that rested this long before lifting has none.
const WINDOW = 100,
  REST = 40;

/**
 * The finger's speed in px/s at release (`at`, ms), the least-squares
 * slope of the last 100 ms of samples; 0 after a 40 ms rest or with fewer
 * than two samples.
 *
 * @example
 * velocity([{ x: 0, t: 0 }, { x: 10, t: 10 }, { x: 20, t: 20 }], 20); // 1000
 */
export function velocity(samples: readonly Sample[], at: number): number {
  const last = samples[samples.length - 1];
  if (!last || at - last.t > REST) return 0;
  const recent = samples.filter((s) => last.t - s.t <= WINDOW);
  if (recent.length < 2) return 0;
  const n = recent.length,
    mt = recent.reduce((a, s) => a + s.t, 0) / n,
    mx = recent.reduce((a, s) => a + s.x, 0) / n,
    den = recent.reduce((a, s) => a + (s.t - mt) ** 2, 0);
  return den
    ? (recent.reduce((a, s) => a + (s.t - mt) * (s.x - mx), 0) / den) * 1000
    : 0;
}

/**
 * How far momentum alone carries a release of `v` px/s, losing half a
 * percent of itself every ms (UIScrollView's quick rate: about 0.2 s of v).
 *
 * @example
 * Math.round(project(1000)); // 200
 */
export const project = (v: number) => (v / 1000) * (-1 / Math.log(0.995));

/**
 * Where a card `width` px wide shows when the finger has moved `x` past a
 * limit: 55% of the finger at first, less and less, never its own width.
 *
 * @example
 * Math.round(rubber(100, 400)); // 48
 */
export function rubber(x: number, width: number): number {
  const over = Math.abs(x);
  return Math.sign(x) * (1 - 1 / ((over * 0.55) / width + 1)) * width;
}

/**
 * What a release does, from where it is and where momentum would carry it:
 * past half the width to the left skips (or goes to the next card), to the
 * right goes back when there is a card to go back to; anything short of it
 * comes back to rest.
 *
 * @example
 * swipeOutcome(-120, -900, 400, true); // "skip": -120 - 180 passes -200
 * swipeOutcome(-120, 0, 400, true); // "rest"
 */
export function swipeOutcome(
  x: number,
  v: number,
  width: number,
  canBack: boolean,
): "skip" | "back" | "rest" {
  const to = x + project(v);
  if (to <= -width / 2) return "skip";
  if (to >= width / 2 && canBack) return "back";
  return "rest";
}

// The swipe's spring: critically damped, a .36 s response.
const OMEGA = (2 * Math.PI) / 0.36;

/**
 * Where the card is `t` seconds after a release at `x0` px moving `v0` px/s,
 * springing back to 0 without bouncing.
 *
 * @example
 * springAt(100, 0, 0); // 100
 */
export const springAt = (x0: number, v0: number, t: number) =>
  (x0 + (v0 + OMEGA * x0) * t) * Math.exp(-OMEGA * t);
