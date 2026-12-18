import { parsePath, type Navigator, type To } from "react-router-dom";

// The sidebar's page previews (page-preview.tsx), their pure parts: when a
// preview opens and closes, where its card sits, and the navigator its page
// moves with.

/** How long a pointer or the focus rests on a section before its preview opens. */
export const PREVIEW_OPEN_MS = 250;
/** How long an open preview waits, once left, for the pointer to come back. */
export const PREVIEW_CLOSE_MS = 150;
/**
 * How long the pointer or the focus rests on another section, while one is
 * shown, before the card switches to it: a pointer on its way to the card
 * crosses the rows below its link, and those switch nothing.
 */
export const PREVIEW_SWITCH_MS = 100;

/**
 * Which section's preview shows: none; one about to open (the pointer or
 * the focus resting on its link); one open; one open that is about to close
 * (its link and card were left, and the pointer may yet reach the card); or
 * one open that is about to give way to `next` (the pointer or the focus
 * resting on another section's link).
 */
export type PreviewIntent<K> =
  | { at: "idle" }
  | { at: "waiting"; key: K }
  | { at: "open"; key: K }
  | { at: "closing"; key: K }
  | { at: "switching"; key: K; next: K };

/**
 * What moves it: a section's link entered (hovered, or focused from the
 * keyboard), its link or the card left, the pointer on the card, the
 * waiting time up, or a close (Escape, a click, a navigation).
 */
export type PreviewCue<K> =
  | { type: "enter"; key: K }
  | { type: "leave" }
  | { type: "hold" }
  | { type: "elapsed" }
  | { type: "close" };

/**
 * The next intent: a link entered waits before it opens; while a card
 * shows, its own link holds it and another link switches to it after a
 * shorter rest, so the rows a pointer crosses on its way to the card don't.
 * Leaving gives the pointer time to reach the card, which holds it open.
 * A cue that changes nothing returns `s` itself, so nothing re-renders.
 *
 * @example
 * previewIntent({ at: "idle" }, { type: "enter", key: "dashboards" });
 * // { at: "waiting", key: "dashboards" }
 */
export function previewIntent<K>(
  s: PreviewIntent<K>,
  cue: PreviewCue<K>,
): PreviewIntent<K> {
  switch (cue.type) {
    case "enter":
      return s.at === "waiting" && s.key === cue.key
        ? s
        : s.at === "idle" || s.at === "waiting"
          ? { at: "waiting", key: cue.key }
          : s.key === cue.key
            ? s.at === "open"
              ? s
              : { at: "open", key: s.key }
            : s.at === "switching" && s.next === cue.key
              ? s
              : { at: "switching", key: s.key, next: cue.key };
    case "leave":
      return s.at === "open" || s.at === "switching"
        ? { at: "closing", key: s.key }
        : s.at === "waiting"
          ? { at: "idle" }
          : s;
    case "hold":
      return s.at === "closing" || s.at === "switching"
        ? { at: "open", key: s.key }
        : s;
    case "elapsed":
      return s.at === "waiting"
        ? { at: "open", key: s.key }
        : s.at === "switching"
          ? { at: "open", key: s.next }
          : s.at === "closing"
            ? { at: "idle" }
            : s;
    case "close":
      return { at: "idle" };
  }
}

/** How long `s` lasts before `elapsed`, or null when it waits for a cue. */
export const intentDelay = (s: PreviewIntent<unknown>): number | null =>
  s.at === "waiting"
    ? PREVIEW_OPEN_MS
    : s.at === "closing"
      ? PREVIEW_CLOSE_MS
      : s.at === "switching"
        ? PREVIEW_SWITCH_MS
        : null;

/** The section whose card shows, if any. */
export const shownPreview = <K>(s: PreviewIntent<K>): K | null =>
  s.at === "idle" || s.at === "waiting" ? null : s.key;

/** The card's gap from the sidebar's edge, and its least from the viewport's. */
export const PREVIEW_GAP = 8,
  PREVIEW_EDGE = 8;

/**
 * Where the card goes: just right of the sidebar's edge (`edge`, its right
 * in px), its head's middle (`head` px below its top) level with the middle
 * of the link it previews (`anchor`), moved to stay in the viewport, below
 * what sits above the shell (`shellTop`, --hf-shell-top). A card taller than
 * the room starts at its top.
 *
 * @example
 * placeBeside({
 *   anchor: { top: 100, bottom: 136 },
 *   edge: 288,
 *   head: 20,
 *   card: { width: 376, height: 280 },
 *   viewport: { width: 1440, height: 900 },
 *   shellTop: 0,
 * });
 * // { left: 296, top: 98 }
 */
export function placeBeside({
  anchor,
  edge,
  head,
  card,
  viewport,
  shellTop,
}: {
  anchor: { top: number; bottom: number };
  edge: number;
  head: number;
  card: { width: number; height: number };
  viewport: { width: number; height: number };
  shellTop: number;
}): { left: number; top: number } {
  const highest = shellTop + PREVIEW_EDGE,
    lowest = viewport.height - card.height - PREVIEW_EDGE,
    top = (anchor.top + anchor.bottom) / 2 - head,
    left = edge + PREVIEW_GAP;
  return {
    left: Math.max(
      PREVIEW_EDGE,
      Math.min(left, viewport.width - card.width - PREVIEW_EDGE),
    ),
    top: Math.max(highest, Math.min(top, lowest)),
  };
}

/** Where a preview's page is: its path, query and hash. */
export type PreviewAt = { pathname: string; search: string; hash: string };

/** A link's target as a preview's address. */
export function previewAt(to: To): PreviewAt {
  const path = typeof to === "string" ? parsePath(to) : to;
  return {
    pathname: path.pathname || "/",
    search: path.search || "",
    hash: path.hash || "",
  };
}

/** The moves a preview follows before it stops, so redirects can't loop. */
export const PREVIEW_HOPS = 5;

/**
 * The navigator a preview's page moves with, in place of the router's: a
 * push or replace (a redirect, a page dropping a parameter from its address)
 * moves the preview's own address, `PREVIEW_HOPS` times at most; going back
 * or forward does nothing. Links' addresses are made as the router's are.
 * The real history is never touched, so the page's address, its page views
 * and the Back button stay as they were.
 *
 * @example
 * const nav = previewNavigator(router, setAt);
 * nav.replace("/ask/ont_1"); // setAt({ pathname: "/ask/ont_1", … })
 */
export function previewNavigator(
  real: Navigator,
  move: (at: PreviewAt) => void,
): Navigator {
  let hops = 0;
  const follow = (to: To) => {
    if (hops >= PREVIEW_HOPS) return;
    hops += 1;
    move(previewAt(to));
  };
  return {
    createHref: (to) => real.createHref(to),
    createURL: real.createURL && ((to) => real.createURL!(to)),
    encodeLocation: real.encodeLocation && ((to) => real.encodeLocation!(to)),
    go: () => {},
    push: follow,
    replace: follow,
  };
}

/**
 * Where this browser keeps whether the sidebar shows page previews
 * (Settings › Appearance): on unless it holds "off".
 */
export const PREVIEWS_KEY = "foundry.sidebar.previews";

/**
 * A stored value as the setting: only "off" turns previews off, so a
 * browser that never chose, or whose storage is blocked, shows them.
 *
 * @example
 * parsePreviews(null); // true
 * parsePreviews("off"); // false
 */
export const parsePreviews = (raw: string | null | undefined): boolean =>
  raw !== "off";
