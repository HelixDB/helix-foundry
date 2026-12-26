// What the shell does with scroll and focus when the URL changes
// (Shell.tsx RouteFocus; .agents/skills/focus-flow): a new page starts at the
// top (or its #hash) with focus on its heading, Back and Forward put the
// reader back where they were on that page, at the control they followed, and
// a change of the query alone (a tab, a filter, a picker) leaves both alone.
// Pure, so it is tested apart from the DOM.

/** Where a history entry was left: its scroll offset and what was followed. */
export type Spot = { y: number; followed?: Followed };
/**
 * The control a page was left by, found again on Back: by its id, else its
 * data-focus-key (a DataGrid row), else the link's href.
 */
export type Followed =
  | { by: "id"; value: string }
  | { by: "key"; value: string }
  | { by: "href"; value: string };

/** What a URL change is to scroll and focus. */
export type Arrival =
  // The same page: the query or hash changed, or nothing did.
  | { kind: "same" }
  // A page opened by a link or a redirect: the top, else its #hash.
  | { kind: "new"; hash: string }
  // Back or Forward to an entry: where it was left, if known.
  | { kind: "back"; spot: Spot | null };

/**
 * Reads a URL change: `type` is react-router's navigation type, `spots` the
 * entries' saved places by history key.
 *
 * @example arrival({ pathname: "/a" }, { pathname: "/b", hash: "", key: "k" }, "PUSH", {})
 * // { kind: "new", hash: "" }
 */
export function arrival(
  from: { pathname: string },
  to: { pathname: string; hash: string; key: string },
  type: string,
  spots: Readonly<Record<string, Spot>>,
): Arrival {
  if (from.pathname === to.pathname) return { kind: "same" };
  if (type === "POP") return { kind: "back", spot: spots[to.key] ?? null };
  return { kind: "new", hash: to.hash.replace(/^#/, "") };
}

/** Where the saved places live, for this tab's history (sessionStorage). */
export const SPOTS_KEY = "foundry.scroll.v1";
// Entries kept: the newest, as a long visit walks through many.
const KEEP = 100;

/** The saved places, dropping anything that doesn't read as one. */
export function readSpots(raw: string | null): Record<string, Spot> {
  let parsed: unknown;
  try {
    parsed = JSON.parse(raw ?? "{}");
  } catch {
    return {};
  }
  if (!parsed || typeof parsed !== "object" || Array.isArray(parsed)) return {};
  const spots: Record<string, Spot> = {};
  for (const [key, value] of Object.entries(parsed)) {
    const v = value as {
      y?: unknown;
      followed?: { by?: unknown; value?: unknown };
    };
    if (typeof v?.y !== "number" || !Number.isFinite(v.y) || v.y < 0) continue;
    const f = v.followed,
      followed =
        f &&
        (f.by === "id" || f.by === "key" || f.by === "href") &&
        typeof f.value === "string" &&
        f.value
          ? ({ by: f.by, value: f.value } as Followed)
          : undefined;
    spots[key] = followed ? { y: v.y, followed } : { y: v.y };
  }
  return spots;
}

/**
 * The saved places with one entry's set, the oldest dropped past what is
 * kept.
 *
 * @example keepSpot({}, "k", { y: 120 }) // { k: { y: 120 } }
 */
export function keepSpot(
  spots: Readonly<Record<string, Spot>>,
  key: string,
  spot: Spot,
): Record<string, Spot> {
  const rest = Object.entries(spots).filter(([k]) => k !== key);
  return Object.fromEntries([...rest.slice(-(KEEP - 1)), [key, spot]]);
}
