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
