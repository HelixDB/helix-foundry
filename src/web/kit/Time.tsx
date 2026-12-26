import { useCallback, useMemo, useSyncExternalStore } from "react";
import {
  PLAIN_DATE,
  formatDate,
  formatRelative,
  relativeChangesAt,
} from "./util";

// One clock for every relative label on the page. Each label keeps when its
// text next changes; one timer sleeps until the soonest of those, then
// tells only the labels whose edge it reached, each of which reads its own
// text again (so React redraws a label only when its words change). Nothing
// runs while the tab is hidden, and labels catch up the moment it shows.
type Label = { value: string | number | Date; future: boolean; next: number };
const labels = new Map<() => void, Label>();
let now = Date.now(),
  timer: ReturnType<typeof setTimeout> | undefined,
  queued = false;

// The time labels read. Every label drawn in one pass reads the same
// instant; it moves on when the timer runs, or when a second has passed
// since (a label mounted after a quiet spell reads the time now).
function clock() {
  const t = Date.now();
  if (t - now >= 1000) now = t;
  return now;
}
function run() {
  queued = false;
  clearTimeout(timer);
  timer = undefined;
  if (!labels.size || document.visibilityState === "hidden") return;
  now = Date.now();
  let soonest = Infinity;
  labels.forEach((label, changed) => {
    if (label.next <= now) {
      label.next = relativeChangesAt(label.value, now, label);
      changed();
    }
    soonest = Math.min(soonest, label.next);
  });
  // A little after the edge, so the label reads its new side of it.
  if (soonest < Infinity)
    timer = setTimeout(run, Math.max(soonest - now, 0) + 50);
}
// Mounting a page of labels runs the clock once, not once a label.
function queue() {
  if (queued) return;
  queued = true;
  queueMicrotask(run);
}

function subscribe(label: Omit<Label, "next">, changed: () => void) {
  if (!labels.size) document.addEventListener("visibilitychange", queue);
  labels.set(changed, {
    ...label,
    next: relativeChangesAt(label.value, now, label),
  });
  queue();
  return () => {
    labels.delete(changed);
    if (labels.size) return;
    document.removeEventListener("visibilitychange", queue);
    clearTimeout(timer);
    timer = undefined;
  };
}

/**
 * A time as how long ago it is, kept true as time passes: "Synced 5m ago"
 * becomes "Synced 6m ago" at the minute, on the page's one shared timer.
 * `future` is for a time meant to be ahead (an expiry, a next run): "in
 * 4m"; without it a time ahead of the clock reads as just now. A <time>
 * with the instant in `dateTime` and the full date, time and zone in its
 * title. `prefix` and `suffix` are words around the label, inside the
 * element; `compact` is formatRelative's list-row form. Its text changes on
 * its own and is no news, so a live region around it doesn't read it out
 * again each minute. An unreadable time renders nothing.
 *
 *     <RelativeTime value={c.syncedAt} prefix="Synced " />
 *     <RelativeTime value={a.expiresAt} prefix="Expires " future />
 */
export function RelativeTime({
  value,
  prefix,
  suffix,
  compact = false,
  future = false,
  className,
}: {
  value: string | number | Date;
  prefix?: string;
  suffix?: string;
  compact?: boolean;
  future?: boolean;
  className?: string;
}) {
  const key = value instanceof Date ? value.getTime() : value;
  // This label's own words: the same string until they change.
  const words = useMemo(() => {
      let at = NaN,
        text = "";
      return () => {
        const t = clock();
        if (t !== at) {
          at = t;
          text = formatRelative(key, t, { compact, future });
        }
        return text;
      };
    }, [key, compact, future]),
    text = useSyncExternalStore(
      useCallback(
        (changed: () => void) => subscribe({ value: key, future }, changed),
        [key, future],
      ),
      words,
      words,
    );
  const { dateTime, title } = useMemo(() => {
    const d = new Date(key);
    return {
      dateTime:
        typeof key === "string" && PLAIN_DATE.test(key)
          ? key
          : Number.isNaN(d.getTime())
            ? ""
            : d.toISOString(),
      title: formatDate(key, true, { year: "always", zone: true }),
    };
  }, [key]);
  if (!text) return null;
  return (
    <time
      className={className}
      dateTime={dateTime}
      title={title}
      aria-live="off"
    >
      {prefix}
      {text}
      {suffix}
    </time>
  );
}
