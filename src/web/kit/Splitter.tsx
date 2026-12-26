import {
  useEffect,
  useRef,
  type KeyboardEvent,
  type PointerEvent,
} from "react";

// A divider between two panes (kit.css "Splitter"): a 12px target (24px on a
// touch screen) around the pane's own border, whose bar shows once the
// pointer stays 120ms. It sits on one side of its positioned parent.
//
// A drag follows the pointer 1:1, measured once at pointerdown and written
// once a frame through `onPreview` (a CSS variable, a style: never React
// state), then handed to `onCommit` once on release. Escape puts it back,
// a double-click (or Enter) takes it to `defaultValue`, and the keys step it:
// the arrows along its axis by `step` (`bigStep` with Shift), Home and End to
// its bounds. A bound may be a function, read at pointerdown and on each key,
// for limits that hang on the room left (the window, another pane).

/** A bound, or a function read when a drag or a key starts. */
export type SplitterBound = number | (() => number);
export type SplitterSide = "left" | "right" | "top" | "bottom";

/** The bounds now, a max under the min being the min. */
export function splitterBounds(
  min: SplitterBound,
  max: SplitterBound,
): [number, number] {
  const lo = typeof min === "function" ? min() : min,
    hi = typeof max === "function" ? max() : max;
  return [lo, Math.max(lo, hi)];
}

/**
 * `value` within the bounds, to `precision` decimals.
 *
 * @example clampSplit(530.4, [300, 520]) // 520
 */
export function clampSplit(
  value: number,
  [lo, hi]: [number, number],
  precision = 0,
) {
  const f = 10 ** precision;
  return Math.round(Math.min(hi, Math.max(lo, value)) * f) / f;
}

/**
 * Where a key moves the value, or null for a key the splitter doesn't take.
 * The arrows go along the line's axis in the direction they point: right or
 * down grows the value unless it is `reverse`d (a pane on the line's far
 * side). Home and End take it to its bounds, Enter to its default.
 *
 * @example splitterKey("ArrowLeft", false, 360, { vertical: true, reverse: true, step: 16, bigStep: 64, bounds: [300, 520], defaultValue: 360 }) // 376
 */
export function splitterKey(
  key: string,
  shift: boolean,
  value: number,
  o: {
    vertical: boolean;
    reverse: boolean;
    step: number;
    bigStep: number;
    bounds: [number, number];
    defaultValue: number;
    precision?: number;
  },
): number | null {
  const [back, forward] = o.vertical
      ? ["ArrowLeft", "ArrowRight"]
      : ["ArrowUp", "ArrowDown"],
    by = (shift ? o.bigStep : o.step) * (o.reverse ? -1 : 1);
  const to =
    key === forward
      ? value + by
      : key === back
        ? value - by
        : key === "Home"
          ? o.bounds[0]
          : key === "End"
            ? o.bounds[1]
            : key === "Enter"
              ? o.defaultValue
              : null;
  return to === null ? null : clampSplit(to, o.bounds, o.precision);
}

/**
 * Which way the line can no longer go: "start" when it is as far left (or
 * up) as it goes, "end" as far right (or down), null between, and with no
 * room either way.
 */
export function splitterLimit(
  value: number,
  [lo, hi]: [number, number],
  reverse: boolean,
): "start" | "end" | null {
  if (lo === hi) return null;
  const low = value <= lo ? "start" : value >= hi ? "end" : null;
  return low && reverse ? (low === "start" ? "end" : "start") : low;
}

interface Drag {
  pointer: number;
  start: number;
  at: number;
  from: number;
  value: number;
  bounds: [number, number];
  scale: number;
  frame: number;
  stop: () => void;
}

export function Splitter({
  side,
  label,
  value,
  min,
  max,
  defaultValue,
  reverse = false,
  step = 16,
  bigStep = 64,
  scale,
  precision = 0,
  controls,
  valueText,
  onPreview,
  onCommit,
  className,
}: {
  /** The side of its positioned parent it sits on. */
  side: SplitterSide;
  /** Its accessible name ("Resize sidebar"). */
  label: string;
  /** The committed value. */
  value: number;
  min: SplitterBound;
  max: SplitterBound;
  defaultValue: number;
  /** The value grows as the line moves left or up. */
  reverse?: boolean;
  step?: number;
  bigStep?: number;
  /** Pixels a unit of the value takes, read at pointerdown (1: pixels). */
  scale?: () => number;
  precision?: number;
  /** The id of the pane it resizes. */
  controls?: string;
  /** The value in words ("Sidebar 288 pixels"). */
  valueText: (value: number) => string;
  /** Each frame of a drag, and its cancel: write it where it shows. */
  onPreview: (value: number) => void;
  /** A drag's release, a key, a double-click: keep it. */
  onCommit: (value: number) => void;
  className?: string;
}) {
  const ref = useRef<HTMLDivElement>(null),
    drag = useRef<Drag | null>(null),
    // The props a drag reads as it goes, the latest render's.
    live = useRef({ valueText, onPreview, onCommit, reverse });
  live.current = { valueText, onPreview, onCommit, reverse };
  const vertical = side === "left" || side === "right",
    axis = vertical ? "col" : "row",
    bounds = splitterBounds(min, max),
    now = clampSplit(value, bounds, precision);

  // What a frame of the drag writes: the value where the separator says it
  // and the cursor that says which way it can still go.
  const paint = (d: Drag, to: number) => {
    const el = ref.current;
    el?.setAttribute("aria-valuenow", String(to));
    el?.setAttribute("aria-valuetext", live.current.valueText(to));
    const limit = splitterLimit(to, d.bounds, live.current.reverse);
    document.documentElement.dataset.hfDragging = limit
      ? `${axis}-${limit}`
      : axis;
    live.current.onPreview(to);
  };
  // Where the pointer has taken it: from where it started, never by steps,
  // so nothing drifts.
  const dragged = (d: Drag) =>
    clampSplit(
      d.from + ((d.at - d.start) / d.scale) * (live.current.reverse ? -1 : 1),
      d.bounds,
      precision,
    );
  const end = (commit: boolean) => {
    const d = drag.current;
    if (!d) return;
    drag.current = null;
    cancelAnimationFrame(d.frame);
    d.stop();
    // A move that came after the last frame counts; a cancel goes back.
    const to = commit ? dragged(d) : d.from;
    if (to !== d.value) paint(d, to);
    delete document.documentElement.dataset.hfDragging;
    ref.current?.removeAttribute("data-active");
    if (commit && to !== d.from) live.current.onCommit(to);
  };
  // A splitter that goes mid-drag leaves nothing behind.
  useEffect(() => () => end(false), []);

  const coord = (e: PointerEvent) => (vertical ? e.clientX : e.clientY);
  return (
    <div
      ref={ref}
      role="separator"
      className={className ? `hf-splitter ${className}` : "hf-splitter"}
      data-side={side}
      aria-orientation={vertical ? "vertical" : "horizontal"}
      aria-label={label}
      aria-controls={controls}
      aria-valuemin={bounds[0]}
      aria-valuemax={bounds[1]}
      aria-valuenow={now}
      aria-valuetext={valueText(now)}
      tabIndex={0}
      onFocus={(e) => {
        // Bounds that hang on the room left (unmeasured in the first
        // render) are read again as it's reached, and the value within them.
        const b = splitterBounds(min, max),
          at = clampSplit(value, b, precision),
          el = e.currentTarget;
        el.setAttribute("aria-valuemin", String(b[0]));
        el.setAttribute("aria-valuemax", String(b[1]));
        el.setAttribute("aria-valuenow", String(at));
        el.setAttribute("aria-valuetext", valueText(at));
      }}
      onPointerDown={(e) => {
        if (e.button !== 0 || drag.current) return;
        e.preventDefault();
        const el = e.currentTarget;
        el.setPointerCapture(e.pointerId);
        const b = splitterBounds(min, max),
          from = clampSplit(value, b, precision),
          escape = (k: globalThis.KeyboardEvent) => {
            if (k.key !== "Escape") return;
            k.preventDefault();
            k.stopPropagation();
            const pointer = drag.current?.pointer;
            end(false);
            if (pointer !== undefined && el.hasPointerCapture(pointer))
              el.releasePointerCapture(pointer);
          };
        window.addEventListener("keydown", escape, true);
        const d: Drag = {
          pointer: e.pointerId,
          start: coord(e),
          at: coord(e),
          from,
          value: from,
          bounds: b,
          scale: scale?.() || 1,
          frame: 0,
          stop: () => window.removeEventListener("keydown", escape, true),
        };
        drag.current = d;
        el.setAttribute("data-active", "");
        el.setAttribute("aria-valuemin", String(b[0]));
        el.setAttribute("aria-valuemax", String(b[1]));
        paint(d, from);
      }}
      onPointerMove={(e) => {
        const d = drag.current;
        if (!d || e.pointerId !== d.pointer) return;
        d.at = coord(e);
        if (d.frame) return;
        d.frame = requestAnimationFrame(() => {
          d.frame = 0;
          if (drag.current !== d) return;
          const to = dragged(d);
          if (to === d.value) return;
          d.value = to;
          paint(d, to);
        });
      }}
      onLostPointerCapture={() => end(true)}
      onDoubleClick={() => {
        // Against the value kept, not the render's reading of it, whose
        // bounds may have been measured before there was room to measure.
        const to = clampSplit(
          defaultValue,
          splitterBounds(min, max),
          precision,
        );
        if (to !== value) onCommit(to);
      }}
      onKeyDown={(e: KeyboardEvent<HTMLDivElement>) => {
        if (drag.current) return;
        const b = splitterBounds(min, max),
          to = splitterKey(e.key, e.shiftKey, clampSplit(value, b, precision), {
            vertical,
            reverse,
            step,
            bigStep,
            bounds: b,
            defaultValue,
            precision,
          });
        if (to === null) return;
        e.preventDefault();
        e.currentTarget.setAttribute("aria-valuemin", String(b[0]));
        e.currentTarget.setAttribute("aria-valuemax", String(b[1]));
        if (to !== value) onCommit(to);
      }}
    />
  );
}
