import { createContext, useContext, useEffect, useRef, useState } from "react";
import { readStorage, writeStorage } from "./util";

// The kit's React hooks, apart from ./util so its pure helpers import on the
// server.

/**
 * True inside the sidebar's page previews (shell/page-preview.tsx): a page
 * drawn there in miniature, not opened. A page's mount-time side effects
 * (the title, what it stores, analytics, focus, dialogs, global keys) check
 * it, so a preview leaves no trace.
 */
export const PreviewContext = createContext(false);
export const usePreview = () => useContext(PreviewContext);

export function useStoredState(key: string, fallback: string) {
  const preview = usePreview();
  const [value, setValue] = useState(() => readStorage(key, fallback));
  useEffect(() => {
    if (!preview) writeStorage(key, value);
  }, [key, value, preview]);
  return [value, setValue] as const;
}
// Told about every page title; the shell uses it for "recently visited".
export const PageVisitContext = createContext<(title: string) => void>(
  () => {},
);
export function useTitle(title?: string) {
  const visit = useContext(PageVisitContext),
    preview = usePreview();
  useEffect(() => {
    if (!title || preview) return;
    const previous = document.title;
    document.title = `${title} · Helix Foundry`;
    visit(title);
    return () => {
      document.title = previous;
    };
  }, [title, preview]);
}
// Tracks a media query, e.g. "(max-width: 800px)".
export function useMedia(query: string) {
  const get = () =>
    typeof window !== "undefined" && !!window.matchMedia?.(query).matches;
  const [matches, setMatches] = useState(get);
  useEffect(() => {
    const list = window.matchMedia?.(query);
    if (!list) return;
    const change = () => setMatches(list.matches);
    change();
    list.addEventListener("change", change);
    return () => list.removeEventListener("change", change);
  }, [query]);
  return matches;
}
// Re-renders every `ms` with the time, for logic that reads the clock (a
// card that expires, a step's duration). Asleep while the tab is hidden, it
// catches up when the tab shows again. A label that only says how long ago
// something was is a kit <RelativeTime>, which needs no interval.
export function useNow(ms = 30000) {
  const [now, setNow] = useState(() => Date.now());
  useEffect(() => {
    let t: ReturnType<typeof setInterval> | undefined;
    const start = () => {
      clearInterval(t);
      t =
        document.visibilityState === "hidden"
          ? undefined
          : setInterval(() => setNow(Date.now()), ms);
    };
    const shown = () => {
      if (document.visibilityState !== "hidden") setNow(Date.now());
      start();
    };
    start();
    document.addEventListener("visibilitychange", shown);
    return () => {
      clearInterval(t);
      document.removeEventListener("visibilitychange", shown);
    };
  }, [ms]);
  return now;
}

/**
 * Whether a wait's spinner shows: only once `active` has held for `delay`
 * ms, and then for at least `min` ms, so a quick answer shows nothing and a
 * slow one never blinks (.agents/skills/perceived-speed: 300 ms, 500 ms).
 */
export function useDelayedFlag(active: boolean, delay = 300, min = 500) {
  const [shown, setShown] = useState(false),
    since = useRef(0);
  useEffect(() => {
    if (active) {
      if (shown) return;
      const t = setTimeout(() => {
        since.current = Date.now();
        setShown(true);
      }, delay);
      return () => clearTimeout(t);
    }
    if (!shown) return;
    const t = setTimeout(
      () => setShown(false),
      Math.max(0, since.current + min - Date.now()),
    );
    return () => clearTimeout(t);
  }, [active, shown, delay, min]);
  return shown;
}

/** The browser asks to save data (`Save-Data`): nothing is fetched early. */
export function savingData(): boolean {
  if (typeof navigator === "undefined") return false;
  const c = (navigator as { connection?: { saveData?: boolean } }).connection;
  return !!c?.saveData;
}

/**
 * Starts what a control opens before it is pressed: a pointer resting on it
 * 65ms (not one passing over), the keyboard's focus, or the press itself
 * (a touch has no hover, so its press is the first sign). Returns a binder:
 * spread `intent(prefetch)` on each control, where `prefetch` is cheap to
 * repeat (a query's `prefetchQuery`, a chunk's import). One list shares one
 * binder, as one pointer rests on one row at a time.
 */
export function useIntentPrefetch() {
  const timer = useRef(0);
  useEffect(() => () => window.clearTimeout(timer.current), []);
  return (prefetch: () => void) => {
    const go = () => {
      if (!savingData()) prefetch();
    };
    return {
      onPointerEnter: (e: { pointerType: string }) => {
        if (e.pointerType === "touch") return;
        window.clearTimeout(timer.current);
        timer.current = window.setTimeout(go, 65);
      },
      onPointerLeave: () => window.clearTimeout(timer.current),
      onFocus: go,
      onPointerDown: go,
    };
  };
}
