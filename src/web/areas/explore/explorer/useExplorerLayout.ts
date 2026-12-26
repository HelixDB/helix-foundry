import {
  useCallback,
  useEffect,
  useRef,
  useState,
  useSyncExternalStore,
} from "react";

import {
  asPane,
  readStored,
  writeStored,
  type StoredPane,
} from "./lib/storage";

/**
 * desktop ≥1280: rail, canvas and inspector side by side.
 * laptop 1024–1279: the rail folds into an icon strip with a flyout; inspector 320px.
 * tablet 768–1023: the rail is a left sheet and the inspector overlays the canvas.
 * mobile <768: full canvas with a bottom tab bar opening bottom sheets.
 */
export type ViewportMode = "desktop" | "laptop" | "tablet" | "mobile";

const QUERIES: [ViewportMode, string][] = [
  ["desktop", "(min-width: 1280px)"],
  ["laptop", "(min-width: 1024px)"],
  ["tablet", "(min-width: 768px)"],
];

function currentMode(): ViewportMode {
  for (const [mode, query] of QUERIES)
    if (window.matchMedia(query).matches) return mode;
  return "mobile";
}

function subscribe(onChange: () => void): () => void {
  const lists = QUERIES.map(([, query]) => window.matchMedia(query));
  for (const list of lists) list.addEventListener("change", onChange);
  return () => {
    for (const list of lists) list.removeEventListener("change", onChange);
  };
}

export function useViewportMode(): ViewportMode {
  return useSyncExternalStore(subscribe, currentMode, () => "desktop");
}

/** Whether the primary pointer can't hover (touch): row actions stay visible. */
export function useCoarsePointer(): boolean {
  return useSyncExternalStore(
    (onChange) => {
      const list = window.matchMedia("(hover: none)");
      list.addEventListener("change", onChange);
      return () => list.removeEventListener("change", onChange);
    },
    () => window.matchMedia("(hover: none)").matches,
    () => false,
  );
}

/** The labels' and the inspector's widths, as a drag or a key may set them. */
export const RAIL_BOUNDS = { min: 208, max: 400 },
  INSPECTOR_BOUNDS = { min: 300, max: 520 },
  // What the canvas always keeps beside the inspector and labels: where it
  // can't, the inspector lies over it instead (as on a tablet).
  CANVAS_MIN = 360;

/**
 * Whether the inspector lies over the canvas in a body this wide: where
 * even the labels' least width (CSS shrinks them so far, whatever width
 * they keep) leaves the inspector less than its own beside the canvas's.
 * Measured against that least width, not the labels' rendered one, which
 * grows back once the inspector is over: so it docks again where it left.
 *
 * @example inspectorOver(867, true) // true
 * @example inspectorOver(868, true) // false
 */
export const inspectorOver = (body: number, labels: boolean) =>
  body - (labels ? RAIL_BOUNDS.min : 0) - CANVAS_MIN < INSPECTOR_BOUNDS.min;

export interface PaneState extends StoredPane {
  setOpen: (open: boolean | ((open: boolean) => boolean)) => void;
  setWidth: (width: number) => void;
}

/**
 * A side panel's open state and width, remembered per database. The stored
 * pane is read as the panel first renders, and again when the database
 * changes, before that render paints: no flash of the defaults.
 */
export function usePane(
  storageKey: string,
  defaults: StoredPane,
  bounds: { min: number; max: number },
): PaneState {
  const { min, max } = bounds;
  const read = (key: string) => {
    const stored = readStored(key, asPane);
    // A database with nothing remembered starts from the defaults, not the last one's panes.
    return stored
      ? { open: stored.open, width: clamp(stored.width, min, max) }
      : defaults;
  };
  const [state, setState] = useState(() => ({
    key: storageKey,
    pane: read(storageKey),
  }));
  // Another database: its own panes, in this render.
  let current = state;
  if (state.key !== storageKey) {
    current = { key: storageKey, pane: read(storageKey) };
    setState(current);
  }
  // Written once the reader changes it: the state read at mount isn't (under
  // StrictMode its effect runs twice on that same state).
  const mounted = useRef(state);
  useEffect(() => {
    if (state !== mounted.current) writeStored(state.key, state.pane);
  }, [state]);

  const setOpen = useCallback(
    (open: boolean | ((open: boolean) => boolean)) => {
      setState((s) => {
        const next = typeof open === "function" ? open(s.pane.open) : open;
        return next === s.pane.open
          ? s
          : { key: s.key, pane: { ...s.pane, open: next } };
      });
    },
    [],
  );
  const setWidth = useCallback(
    (width: number) =>
      setState((s) => {
        const next = clamp(width, min, max);
        return next === s.pane.width
          ? s
          : { key: s.key, pane: { ...s.pane, width: next } };
      }),
    [min, max],
  );
  return { ...current.pane, setOpen, setWidth };
}

function clamp(value: number, min: number, max: number): number {
  return Math.round(Math.min(max, Math.max(min, value)));
}
