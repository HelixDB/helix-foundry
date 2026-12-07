import type { SectionId } from "./types";

// Where a section sidebar's Back goes: the last place the reader was outside
// that section. The shell keeps a trail of the sections entered, each with
// the location (path and query) it was entered from, newest last and each
// section once. Going back to the section the newest was entered from
// unwinds it, so Back never loops between two sections.

/** A section, or null for a page under none. */
export type TrailSection = SectionId | null;
export type TrailStep = {
  section: TrailSection;
  // The location the section was entered from, and its section.
  from: string;
  fromSection: TrailSection;
};

/** Where Back goes with no step to follow: the main page. */
export const TRAIL_HOME = "/ask";

/**
 * The trail once the reader leaves `from` (its section, and its last
 * location) for a page of section `to`.
 *
 * @example
 * enterSection([], { section: "ask", at: "/ask/o_1" }, "ontology")
 * // [{ section: "ontology", from: "/ask/o_1", fromSection: "ask" }]
 */
export function enterSection(
  trail: TrailStep[],
  from: { section: TrailSection; at: string },
  to: TrailSection,
): TrailStep[] {
  const top = trail[trail.length - 1];
  if (top && top.section === from.section && top.fromSection === to)
    return trail.slice(0, -1);
  return [
    ...trail.filter((s) => s.section !== to),
    { section: to, from: from.at, fromSection: from.section },
  ];
}

/** Where Back goes from a page of `section`. */
export const backFrom = (trail: TrailStep[], section: TrailSection) =>
  trail.find((s) => s.section === section)?.from ?? TRAIL_HOME;

/** A place the reader was: its section and its location (path and query). */
export type TrailPlace = { section: TrailSection; at: string };

/**
 * The trail as navigation builds it: `last`, where the reader is; `origin`,
 * where the latest navigation that stays in history (a push or pop) came
 * from, and `before`, the trail before it. A replace throws the page it
 * replaces away (a redirect, a sign-in's callback), so it is no Back
 * target: the latest navigation is taken to have come to the new page
 * from `origin`.
 */
export type TrailState = {
  trail: TrailStep[];
  last: TrailPlace | null;
  origin: TrailPlace | null;
  before: TrailStep[];
};

export const EMPTY_TRAIL: TrailState = {
  trail: [],
  last: null,
  origin: null,
  before: [],
};

/**
 * The trail once the reader reaches `to`, by a push or pop, or by a
 * replace of the page they were on.
 *
 * @example
 * const ask = navigateTrail(EMPTY_TRAIL, { section: "ask", at: "/ask" }, false);
 * const settings = navigateTrail(ask, { section: "settings", at: "/settings/slack" }, false);
 * navigateTrail(settings, { section: "data", at: "/data/slack" }, true).trail;
 * // [{ section: "data", from: "/ask", fromSection: "ask" }]
 */
export function navigateTrail(
  state: TrailState,
  to: TrailPlace,
  replace: boolean,
): TrailState {
  if (replace) {
    const { origin, before } = state;
    return {
      ...state,
      trail:
        origin && origin.section !== to.section
          ? enterSection(before, origin, to.section)
          : before,
      last: to,
    };
  }
  const from = state.last;
  return {
    trail:
      from && from.section !== to.section
        ? enterSection(state.trail, from, to.section)
        : state.trail,
    last: to,
    origin: from,
    before: state.trail,
  };
}
