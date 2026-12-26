import { LoaderCircle } from "lucide-react";
import { cx } from "./util";

/**
 * A region's wait: a thin arc in the text's color that turns, arriving with
 * a short fade and scale rather than popping in. Show it through
 * useDelayedFlag, so a quick answer never flashes it. With `label`, it is a
 * status a reader hears; without, it is decoration beside words that say
 * the same.
 */
export function Spinner({
  label,
  size = 16,
  className,
}: {
  label?: string;
  size?: number;
  className?: string;
}) {
  return (
    <span
      className={cx("hf-spinner", className)}
      role={label ? "status" : undefined}
      aria-label={label}
    >
      <LoaderCircle size={size} className="hf-spin" aria-hidden />
    </span>
  );
}
