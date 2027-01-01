import "./meter.css";
import { cx } from "../../kit/util";

/** How full a meter is: with room, near its end, or at it. */
export type Level = "room" | "warn" | "full";

/**
 * A bar of how much of something is used (`fill`, 0 to 1). `said` is all it
 * shows in words, its level too, so neither the bar nor its colour is ever
 * the only way to read it.
 */
export function Meter({
  label,
  fill,
  level,
  said,
  className,
}: {
  label: string;
  fill: number;
  level: Level;
  said: string;
  className?: string;
}) {
  return (
    <span
      className={cx("wk-meter", className)}
      role="meter"
      aria-label={label}
      aria-valuemin={0}
      aria-valuemax={100}
      aria-valuenow={Math.round(fill * 100)}
      aria-valuetext={said}
    >
      <span
        className={cx("wk-meter-fill", `is-${level}`)}
        style={{ width: `${fill * 100}%` }}
      />
    </span>
  );
}
