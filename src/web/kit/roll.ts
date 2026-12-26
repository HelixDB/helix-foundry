// What a rolling number moves when its text changes (RollingNumber.tsx), pure.
// The glyphs before the first digit (a "$", a minus) keep their own slots,
// keyed from the left; the rest are keyed by their place from the right, so
// units stay under units: $9.99 → $10.00 rolls three digits and grows one,
// the $ and the point staying put. Only digits roll; any other glyph that
// changes leaves its slot as the new one enters it.

/** One glyph's slot and what happens to it. */
export type RollSlot =
  | { key: number; char: string; move: "still" }
  // A digit that changed: it rolls from `was`.
  | { key: number; char: string; move: "roll"; was: string }
  // New at its place, or replacing a glyph of another kind (`was`).
  | { key: number; char: string; move: "enter"; was?: string };

const DIGIT = /^\d$/;

/**
 * The slots of `next`, left to right, from `prev` (null on the first draw,
 * when nothing moves), and the places of `prev` it no longer has.
 *
 *     rollPlan("9", "10")
 *     // { slots: [{ key: 1, char: "1", move: "enter" },
 *     //   { key: 0, char: "0", move: "roll", was: "9" }], gone: [] }
 */
export function rollPlan(prev: string | null, next: string) {
  // Each glyph's key, left to right: -1, -2… for the prefix, then the
  // place from the right.
  const at = (text: string) => {
    const chars = [...text],
      lead = chars.findIndex((c) => DIGIT.test(c));
    const prefix = lead < 0 ? chars.length : lead;
    return new Map(
      chars.map((c, i) => [i < prefix ? -1 - i : chars.length - 1 - i, c]),
    );
  };
  const before = prev === null ? null : at(prev),
    after = at(next);
  const slots: RollSlot[] = [...after].map(([key, char]): RollSlot => {
    const was = before?.get(key);
    if (!before || was === char) return { key, char, move: "still" };
    if (was === undefined) return { key, char, move: "enter" };
    return DIGIT.test(was) && DIGIT.test(char)
      ? { key, char, move: "roll", was }
      : { key, char, move: "enter", was };
  });
  const gone = before ? [...before.keys()].filter((k) => !after.has(k)) : [];
  return { slots, gone };
}

/**
 * Which way digits roll: up when the number grew (new digits come from
 * below), down when it shrank. Text that isn't one number rolls up.
 *
 *     rollsUp("1,280", "999") // false
 */
export function rollsUp(prev: string, next: string) {
  const value = (t: string) => Number(t.replace(/[^\d.-]/g, ""));
  const a = value(prev),
    b = value(next);
  return Number.isNaN(a) || Number.isNaN(b) || b >= a;
}
