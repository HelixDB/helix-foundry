import { useSyncExternalStore } from "react";
import { useLocation } from "react-router-dom";

// React Router moves the address at once and renders the new page in a
// transition, so while a page's code or data suspends, the old page stays on
// screen with nothing to say a click was taken. Between the two, the
// history's entry (its `key`) is already the new one while the location the
// app renders is still the old: that gap is "on its way".

const EVENT = "hf-history";
let patched = false;

// pushState and replaceState fire no event; the router's own navigations go
// through them, so each is wrapped once to say the entry changed.
function patch() {
  if (patched || typeof window === "undefined") return;
  patched = true;
  for (const name of ["pushState", "replaceState"] as const) {
    const original = window.history[name].bind(window.history);
    window.history[name] = (...args: Parameters<History["pushState"]>) => {
      original(...args);
      window.dispatchEvent(new Event(EVENT));
    };
  }
}

function subscribe(changed: () => void) {
  patch();
  window.addEventListener(EVENT, changed);
  window.addEventListener("popstate", changed);
  return () => {
    window.removeEventListener(EVENT, changed);
    window.removeEventListener("popstate", changed);
  };
}

/** The history entry's key: the address's, ahead of what is rendered. */
export const entryKey = (): string | undefined =>
  (window.history.state as { key?: string } | null)?.key;

/** Whether the address moved to a page that hasn't rendered yet. */
export function useRoutePending(): boolean {
  const key = useSyncExternalStore(subscribe, entryKey, () => undefined);
  const { key: shown } = useLocation();
  return key !== undefined && key !== shown;
}
