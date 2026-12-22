import {
  createContext,
  useCallback,
  useContext,
  useEffect,
  useRef,
  useState,
  type SetStateAction,
} from "react";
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

/**
 * State kept in localStorage under `key`, `fallback` while nothing is. The
 * value always belongs to the key given now: under another one (the shell
 * stays as the workspace switches) it is that key's own from the first render
 * on, and none is ever written under a key it wasn't read from or set for. A
 * setter kept from an earlier key changes nothing.
 */
export function useStoredState(key: string, fallback: string) {
  const preview = usePreview();
  const read = () => ({ key, value: readStorage(key, fallback) });
  const [held, setHeld] = useState(read);
  let now = held;
  if (held.key !== key) setHeld((now = read()));
  useEffect(() => {
    if (!preview) writeStorage(held.key, held.value);
  }, [held, preview]);
  const setValue = useCallback(
    (next: SetStateAction<string>) =>
      setHeld((h) => {
        if (h.key !== key) return h;
        const value = typeof next === "function" ? next(h.value) : next;
        return value === h.value ? h : { key, value };
      }),
    [key],
  );
  return [now.value, setValue] as const;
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

/**
 * How a recharts chart moves (.agents/skills/chart-motion), to spread on its
 * series and its Tooltip. A series stays still for the data it was first
 * given, however many renders recharts takes to place its marks (it sizes
 * itself in effects of its own), so bars and lines are there, never drawn
 * in; once `data` reads otherwise (compared as JSON, so a new array of the
 * same values is no change) it moves from what is on screen to the new data
 * in `duration` ms, eased at both ends (360 for a sparkline), and is still
 * again once there. A chart that
 * swaps one kind of chart for another remounts with it (a `key`), so the
 * new one is still too. The tooltip glides after the pointer in 160ms.
 * Nothing moves under reduced motion, which recharts' own check doesn't
 * cover once animation is asked for by name.
 */
export function useChartMotion(data: unknown, duration = 480) {
  const reduce = useMedia("(prefers-reduced-motion: reduce)");
  const shape = JSON.stringify(data);
  // The data drawn, and the data being moved to while it moves: derived in
  // render (React's way to follow a prop), so the render that draws new data
  // is the one that animates it, and only for as long as that takes, so a
  // resize afterwards redraws at once.
  const [seen, setSeen] = useState(shape),
    [moving, setMoving] = useState<string | null>(null);
  if (shape !== seen) {
    setSeen(shape);
    setMoving(shape);
  }
  useEffect(() => {
    if (!moving) return;
    const t = setTimeout(() => setMoving(null), duration + 60);
    return () => clearTimeout(t);
  }, [moving, duration]);
  return {
    series: {
      isAnimationActive: moving === shape && !reduce,
      animationDuration: duration,
      animationEasing: "cubic-bezier(0.65,0,0.25,1)" as const,
    },
    tip: {
      isAnimationActive: !reduce,
      animationDuration: 160,
      animationEasing: "cubic-bezier(0.2,0,0,1)" as const,
    },
  };
}
