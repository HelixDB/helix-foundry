import { useEffect, useLayoutEffect, useRef } from "react";
import { usePreview } from "./hooks";
import { creep, damp, reducedMotion } from "./motion";
import { cx } from "./util";

// A line that shows how far some work has got (.agents/skills/perceived-speed):
// it springs toward each value it is given and never goes back; with no new
// value it creeps through the stretch the work is in, slower and slower,
// never past 90% of it; at 1 it fills, holds, and fades out where it is,
// keeping its space, and leaves the accessibility tree (`onFinished` then
// lets its caller take it away). A soft glow rides its leading edge while
// it works.
// Driven by requestAnimationFrame writing the fill's transform: React only
// renders it when its props change.

/** The most each id has shown in this tab, so a line drawn again resumes. */
const shownBy = new Map<string, number>();

// The spring's pace (settles in ~300 ms), how long a value counts as news,
// how long a full line holds before it fades, and its fade (kit.css).
const OMEGA = 14,
  IDLE_MS = 800,
  HOLD_MS = 200,
  FADE_MS = 320;

export type ProgressLineProps = {
  /** The share done, 0 to 1; null while nothing measures it. 1 finishes. */
  value: number | null;
  /**
   * The stretch of the whole the work is in now: while no new value comes,
   * the line creeps toward 90% of it. Give one only while `value` doesn't
   * measure the work within it: a measured value shows as it is. Without
   * one it only moves on news.
   */
  span?: readonly [number, number] | null;
  /** How long the creep takes to go half the way left, in ms. */
  pace?: number;
  /** The work it measures; a line for the same id never shows less. */
  id?: string;
  /** What is in progress, for screen readers. */
  label: string;
  /** The value in words, for screen readers. */
  valueText?: string;
  /** Called once the line has filled and faded: its caller may drop it. */
  onFinished?: () => void;
  className?: string;
};

export function ProgressLine(props: ProgressLineProps) {
  // Another piece of work starts afresh.
  return <Line key={props.id ?? ""} {...props} />;
}

function Line({
  value,
  span,
  pace = 2300,
  id,
  label,
  valueText,
  onFinished,
  className,
}: ProgressLineProps) {
  const preview = usePreview(),
    done = value !== null && value >= 1,
    floor = Math.max(value ?? 0, span?.[0] ?? 0);
  const track = useRef<HTMLDivElement>(null),
    fill = useRef<HTMLDivElement>(null);
  // Mounted at its end with nothing shown before: it was never seen working.
  const before = id === undefined ? undefined : shownBy.get(id);
  const m = useRef({
    x: done && before === undefined ? 1 : (before ?? floor),
    v: 0,
    target: Math.max(before ?? 0, floor),
    news: 0,
    full: 0,
    finished: done && before === undefined,
    told: false,
    timer: 0,
  });
  const finished = useRef(onFinished);
  finished.current = onFinished;
  const paint = () => {
    const s = m.current,
      t = track.current;
    if (fill.current)
      fill.current.style.transform = `translateX(${((s.x - 1) * 100).toFixed(3)}%)`;
    if (t) {
      t.classList.toggle("is-finished", s.finished);
      // Faded, it says nothing more to a screen reader.
      if (s.finished) t.setAttribute("aria-hidden", "true");
      else t.removeAttribute("aria-hidden");
    }
    // Told once, as the fade ends.
    if (s.finished && !s.told) {
      s.told = true;
      s.timer = window.setTimeout(
        () => finished.current?.(),
        preview ? 0 : FADE_MS,
      );
    }
  };
  useEffect(() => () => clearTimeout(m.current.timer), []);
  // Each value raises the target, never lowers it; it is news.
  useLayoutEffect(() => {
    const s = m.current;
    s.target = Math.max(s.target, done ? 1 : floor);
    s.news = performance.now();
    if (preview) {
      s.x = s.target;
      s.finished = done;
    }
    paint();
  }, [floor, done, preview]);
  useEffect(() => {
    if (preview) return;
    const s = m.current,
      still = reducedMotion();
    let last = performance.now(),
      raf = 0;
    const tick = (now: number) => {
      const dt = Math.min(64, now - last);
      last = now;
      if (!done && span && now - s.news > IDLE_MS)
        s.target = creep(
          s.target,
          span[0] + 0.9 * (span[1] - span[0]),
          dt,
          pace,
        );
      if (still) s.x = s.target;
      else {
        const [x, v] = damp(s.x, s.v, s.target, dt, OMEGA);
        // Never past the target, never back.
        s.x = Math.min(s.target, Math.max(s.x, x));
        s.v = s.x === s.target ? 0 : v;
      }
      if (id !== undefined)
        shownBy.set(id, Math.max(shownBy.get(id) ?? 0, s.x));
      if (done && s.target - s.x < 0.002) {
        s.x = 1;
        s.full ||= now;
        if (now - s.full >= HOLD_MS) s.finished = true;
      }
      paint();
      // A finished line, or one at rest with nothing to creep toward, stops.
      if (!s.finished && (done || s.x < s.target || span))
        raf = requestAnimationFrame(tick);
    };
    raf = requestAnimationFrame(tick);
    return () => cancelAnimationFrame(raf);
  }, [floor, done, span?.[0], span?.[1], pace, preview]);
  const pct = value === null ? undefined : Math.round(Math.min(1, value) * 100);
  return (
    <div
      ref={track}
      className={cx("hf-progress", className)}
      role="progressbar"
      aria-label={label}
      aria-valuemin={0}
      aria-valuemax={100}
      aria-valuenow={pct}
      aria-valuetext={valueText}
      aria-busy={!done || undefined}
    >
      <div ref={fill} className="hf-progress-fill" />
    </div>
  );
}
