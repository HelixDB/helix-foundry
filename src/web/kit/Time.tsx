import { useCallback, useSyncExternalStore } from "react";
import { formatDate, formatRelative, relativeChangesAt } from "./util";

// One clock for every relative label on the page. Each label says when its
// text next changes; one timer sleeps until the soonest of those, then
// every label reads the new time. Nothing runs while the tab is hidden, and
// labels catch up the moment it shows again.
const labels = new Map<() => void, string | number | Date>();
let now = Date.now(),
  timer: ReturnType<typeof setTimeout> | undefined;

function tick() {
  now = Date.now();
  labels.forEach((_, changed) => changed());
  schedule();
}
function schedule() {
  clearTimeout(timer);
  timer = undefined;
  if (!labels.size || document.visibilityState === "hidden") return;
  let next = Infinity;
  labels.forEach((value) => {
    next = Math.min(next, relativeChangesAt(value, now));
  });
  // A little after the edge, so the label reads its new side of it.
  if (next < Infinity) timer = setTimeout(tick, Math.max(next - now, 0) + 50);
}
function visibility() {
  if (document.visibilityState === "visible") tick();
  else schedule();
}

function subscribe(value: string | number | Date, changed: () => void) {
  if (!labels.size) document.addEventListener("visibilitychange", visibility);
  labels.set(changed, value);
  // A label mounted after a long quiet spell reads the time now.
  now = Date.now();
  schedule();
  return () => {
    labels.delete(changed);
    if (!labels.size)
      document.removeEventListener("visibilitychange", visibility);
    schedule();
  };
}

/**
 * A time as how long ago (or how far off) it is, kept true as time passes:
 * "Synced 5m ago" becomes "Synced 6m ago" at the minute, on the page's one
 * shared timer. A <time> with the instant in `dateTime` and the full date,
 * time and zone in its title. `prefix` and `suffix` are words around the
 * label, inside the element; `compact` is formatRelative's list-row form.
 * An unreadable time renders nothing.
 *
 *     <RelativeTime value={c.syncedAt} prefix="Synced " />
 */
export function RelativeTime({
  value,
  prefix,
  suffix,
  compact,
  className,
}: {
  value: string | number | Date;
  prefix?: string;
  suffix?: string;
  compact?: boolean;
  className?: string;
}) {
  const key = value instanceof Date ? value.getTime() : value;
  const at = useSyncExternalStore(
    useCallback((changed: () => void) => subscribe(key, changed), [key]),
    () => now,
    () => now,
  );
  const text = formatRelative(value, at, { compact });
  if (!text) return null;
  const plain = typeof value === "string" && /^\d{4}-\d{2}-\d{2}$/.test(value);
  return (
    <time
      className={className}
      dateTime={plain ? value : new Date(value).toISOString()}
      title={formatDate(value, true, { year: "always", zone: true })}
    >
      {prefix}
      {text}
      {suffix}
    </time>
  );
}
