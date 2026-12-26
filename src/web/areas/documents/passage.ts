// A passage selected in a document's text: what Founder is asked about it,
// and where the selection's toolbar goes (selection-toolbar.tsx). Pure.

/** The most of a passage Founder's composer is given, in characters. */
export const PASSAGE_MAX = 1500;

/**
 * Founder's composer, asked about a passage of a document: the passage
 * quoted line by line (cut to PASSAGE_MAX characters, never between a
 * pair's halves), the document named, and a blank line for the question.
 *
 * @example
 * passagePrompt("Net 30.\nLate fees apply.", "contract.md");
 * // "About this passage from “contract.md”:\n\n> Net 30.\n> Late fees apply.\n\n"
 */
export function passagePrompt(passage: string, name: string): string {
  const chars = [...passage.trim()],
    cut =
      chars.length > PASSAGE_MAX
        ? chars
            .slice(0, PASSAGE_MAX - 1)
            .join("")
            .trimEnd() + "…"
        : chars.join("");
  const quoted = cut
    .split(/\r?\n/)
    .map((line) => (line.trim() ? `> ${line.trimEnd()}` : ">"))
    .join("\n");
  return `About this passage from “${name}”:\n\n${quoted}\n\n`;
}

export type Box = { left: number; top: number; right: number; bottom: number };

// The toolbar's gap from the selection, and from the frame's edges.
const GAP = 8,
  EDGE = 8;

/**
 * Where the selection's toolbar goes, its top left corner in the viewport:
 * centred on the selection's visible lines, GAP above the first of them,
 * kept inside `frame` (the text's box) and the viewport; under the last
 * line when there's no room above, or `below` (a touch screen, whose own
 * selection menu sits above the selection).
 *
 * @example
 * toolbarPlace(
 *   [{ left: 100, top: 200, right: 300, bottom: 220 }],
 *   { left: 0, top: 0, right: 800, bottom: 2000 },
 *   { width: 120, height: 36 },
 *   { width: 1280, height: 800 },
 * ); // { x: 140, y: 156, side: "above" }
 */
export function toolbarPlace(
  lines: readonly Box[],
  frame: Box,
  size: { width: number; height: number },
  view: { width: number; height: number },
  below = false,
): { x: number; y: number; side: "above" | "below" } {
  const shown = lines.filter((r) => r.bottom > 0 && r.top < view.height),
    on = shown.length ? shown : lines;
  const first = on[0] ?? frame,
    last = on[on.length - 1] ?? frame;
  const left = Math.min(...on.map((r) => r.left)),
    right = Math.max(...on.map((r) => r.right));
  const min = Math.max(frame.left, EDGE),
    max = Math.min(frame.right, view.width - EDGE) - size.width;
  const x = Math.max(min, Math.min((left + right) / 2 - size.width / 2, max));
  const above = first.top - GAP - size.height,
    under = last.bottom + GAP,
    fitsAbove = above >= EDGE,
    fitsUnder = under + size.height <= view.height - EDGE;
  const side =
    (below && fitsUnder) || !fitsAbove
      ? ("below" as const)
      : ("above" as const);
  return {
    x: Math.round(x),
    y: Math.round(side === "above" ? above : under),
    side,
  };
}
