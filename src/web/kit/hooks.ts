import { createContext, useContext, useEffect, useState } from "react";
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
