import { cx } from "./util";
import { formatKeys } from "./keys";

/**
 * A shortcut as a chip, named as this computer names it ("⌘K", "Ctrl+K").
 * Hidden from readers: the control it belongs to says it through
 * aria-keyshortcuts (ariaKeys).
 */
export function Kbd({
  combo,
  className,
}: {
  combo: string;
  className?: string;
}) {
  return (
    <kbd className={cx("hf-kbd", className)} aria-hidden>
      {formatKeys(combo)}
    </kbd>
  );
}
