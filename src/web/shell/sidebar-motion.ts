import type { SectionId } from "./types";

// How the sidebar moves between its two forms: the labelled sidebar, and the
// rail with the open section's own sidebar beside it (Shell.tsx). Going
// between them eases the sidebar's width while the names fade (the icons stay
// put: Sidebar.tsx), and the section's sidebar slides out from behind the
// rail, or back under it. Moving from one section's sidebar to another's
// swaps them in place.

/** How long a move takes (--hf-sidebar-motion in shell.css). */
export const SIDEBAR_MOTION_MS = 200;

/**
 * What the sidebar shows: the rail or the labelled sidebar, and the section
 * whose own sidebar is beside the rail (null when none is, or it is hidden).
 */
export type SidebarForm = { rail: boolean; beside: SectionId | null };

export type SidebarMotion = {
  // The sidebar's width eases between its own and the rail's.
  resize: boolean;
  // The section's sidebar sliding out from behind the rail.
  entering: SectionId | null;
  // The section's sidebar going back under it, kept until it has.
  leaving: SectionId | null;
};

/**
 * How the sidebar moves from one form to the next, or null when it doesn't
 * (nothing changed, or one section's sidebar replaced another's).
 *
 * @example sidebarMotion({ rail: false, beside: null }, { rail: true, beside: "data" })
 * // { resize: true, entering: "data", leaving: null }
 */
export function sidebarMotion(
  from: SidebarForm,
  to: SidebarForm,
): SidebarMotion | null {
  const resize = from.rail !== to.rail,
    entering = !from.beside && to.beside ? to.beside : null,
    leaving = from.beside && !to.beside ? from.beside : null;
  return resize || entering || leaving ? { resize, entering, leaving } : null;
}
