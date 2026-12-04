import { useLayoutEffect, useState, type RefObject } from "react";
import { cx } from "../../kit";

// The soft connectors between cards (the Board's workflow and its steps,
// the Workbench's cards): cubic curves in one SVG laid over `root`, which
// is positioned. Each end is an element inside it marked
// data-wire="<key>"; the curves are measured from where those sit and
// measured again whenever the root or an end changes size. Decoration: the
// cards say what they join in their own words, so the SVG is aria-hidden.

/** A connector from one marked element to another; `lit` while it is in use. */
export type Wire = { from: string; to: string; lit?: boolean };

type Drawn = { key: string; d: string; lit: boolean; a: Pt; b: Pt };
type Pt = { x: number; y: number };

export function Wires({
  root,
  wires,
  dir = "x",
}: {
  root: RefObject<HTMLElement | null>;
  wires: Wire[];
  // x: from the right of one to the left of the next; y: bottom to top.
  dir?: "x" | "y";
}) {
  const [drawn, setDrawn] = useState<Drawn[]>([]);
  const key = wires.map((w) => `${w.from}>${w.to}:${!!w.lit}`).join("|");
  useLayoutEffect(() => {
    const el = root.current;
    if (!el) return;
    const find = (k: string) =>
      el.querySelector<HTMLElement>(`[data-wire="${CSS.escape(k)}"]`);
    const measure = () => {
      const box = el.getBoundingClientRect(),
        at = (r: DOMRect, side: "start" | "end"): Pt =>
          dir === "x"
            ? {
                x:
                  (side === "end" ? r.right : r.left) -
                  box.left +
                  el.scrollLeft,
                y: r.top + r.height / 2 - box.top + el.scrollTop,
              }
            : {
                x: r.left + r.width / 2 - box.left + el.scrollLeft,
                y: (side === "end" ? r.bottom : r.top) - box.top + el.scrollTop,
              };
      setDrawn(
        wires.flatMap((w) => {
          const from = find(w.from),
            to = find(w.to);
          // An end that isn't shown (hidden on a phone) draws nothing.
          if (!from?.offsetParent || !to?.offsetParent) return [];
          const a = at(from.getBoundingClientRect(), "end"),
            b = at(to.getBoundingClientRect(), "start");
          const d =
            dir === "x"
              ? `M${a.x},${a.y} C${(a.x + b.x) / 2},${a.y} ${(a.x + b.x) / 2},${b.y} ${b.x},${b.y}`
              : `M${a.x},${a.y} C${a.x},${(a.y + b.y) / 2} ${b.x},${(a.y + b.y) / 2} ${b.x},${b.y}`;
          return [{ key: `${w.from}>${w.to}`, d, lit: !!w.lit, a, b }];
        }),
      );
    };
    measure();
    const seen = new ResizeObserver(measure);
    seen.observe(el);
    for (const w of wires)
      for (const k of [w.from, w.to]) {
        const end = find(k);
        if (end) seen.observe(end);
      }
    return () => seen.disconnect();
  }, [root, key, dir]);
  return (
    <svg className="au-wires" aria-hidden focusable="false">
      {drawn.map((w) => (
        <g key={w.key} className={cx("au-wire", w.lit && "is-lit")}>
          <path d={w.d} />
          <circle cx={w.a.x} cy={w.a.y} r={3.5} />
          <circle cx={w.b.x} cy={w.b.y} r={3.5} />
        </g>
      ))}
    </svg>
  );
}
