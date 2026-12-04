import { useLayoutEffect, useRef, useState } from "react";
import { cx } from "../../kit";

// The soft connectors between cards (the Board's workflow and its steps,
// the Workbench's cards): cubic curves in one SVG that fills its
// positioned ancestor, the cards' container. Each end is an element inside it marked
// data-wire="<key>"; the curves are measured from where those sit, again
// whenever the container or an end changes size, and after every render, since
// an end can move without changing size (the Board's steps follow the card
// selected). Decoration: the cards say what they join in their own words, so
// the SVG is aria-hidden.

/** A connector from one marked element to another; `lit` while it is in use. */
export type Wire = { from: string; to: string; lit?: boolean };

type Drawn = { key: string; d: string; lit: boolean; a: Pt; b: Pt };
type Pt = { x: number; y: number };

export function Wires({
  wires,
  dir = "x",
}: {
  wires: Wire[];
  // x: from the right of one to the left of the next; y: bottom to top.
  dir?: "x" | "y";
}) {
  const svg = useRef<SVGSVGElement>(null),
    measured = useRef<() => void>(undefined),
    [drawn, setDrawn] = useState<Drawn[]>([]);
  const key = wires.map((w) => `${w.from}>${w.to}:${!!w.lit}`).join("|");
  useLayoutEffect(() => {
    // The cards' container: the SVG's positioned ancestor, which it fills.
    let host = svg.current?.parentElement;
    while (host && getComputedStyle(host).position === "static")
      host = host.parentElement;
    const el = host,
      own = svg.current;
    if (!el || !own) return;
    const find = (k: string) =>
      el.querySelector<HTMLElement>(`[data-wire="${CSS.escape(k)}"]`);
    const measure = () => {
      const box = own.getBoundingClientRect(),
        at = (r: DOMRect, side: "start" | "end"): Pt =>
          dir === "x"
            ? {
                x: (side === "end" ? r.right : r.left) - box.left,
                y: r.top + r.height / 2 - box.top,
              }
            : {
                x: r.left + r.width / 2 - box.left,
                y: (side === "end" ? r.bottom : r.top) - box.top,
              };
      const next = wires.flatMap((w) => {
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
        same = (ws: Drawn[]) => ws.map((w) => `${w.d}:${w.lit}`).join("|");
      // Unchanged, keep what is drawn: no render, so no measuring loop.
      setDrawn((prev) => (same(prev) === same(next) ? prev : next));
    };
    measured.current = measure;
    measure();
    const seen = new ResizeObserver(measure);
    seen.observe(el);
    for (const w of wires)
      for (const k of [w.from, w.to]) {
        const end = find(k);
        if (end) seen.observe(end);
      }
    return () => seen.disconnect();
  }, [key, dir]);
  // After every render: an end may have moved without changing size.
  useLayoutEffect(() => measured.current?.());
  return (
    <svg ref={svg} className="au-wires" aria-hidden focusable="false">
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
