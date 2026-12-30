// How wide the sidebar is, in pixels: the labelled sidebar, or a section's
// sidebar beside the rail (the same width). The reader drags or keys its
// right edge between the bounds; this browser keeps the choice.

export const SIDEBAR_WIDTH_KEY = "foundry.sidebar.width",
  SIDEBAR_WIDTH_DEFAULT = 288,
  SIDEBAR_WIDTH_MIN = 240,
  SIDEBAR_WIDTH_MAX = 400,
  // The rail of section icons beside a section's sidebar
  // (--hf-sidebar-collapsed in workspace.css).
  RAIL_WIDTH = 60,
  // Founder's dock column, as wide as this browser chose by its left edge,
  // and the least the page keeps beside it before the dock is a drawer
  // instead.
  DOCK_WIDTH_KEY = "foundry.agent.dock.width",
  DOCK_WIDTH = 400,
  DOCK_WIDTH_MIN = 360,
  DOCK_WIDTH_MAX = 640,
  PAGE_MIN_WIDTH = 464;

export const clampSidebarWidth = (width: number) =>
  Math.round(Math.min(Math.max(width, SIDEBAR_WIDTH_MIN), SIDEBAR_WIDTH_MAX));

/** What localStorage holds: anything but a pixel count is the default. */
export function storedSidebarWidth(stored: string) {
  const width = Number(stored);
  return stored.trim() && Number.isFinite(width)
    ? clampSidebarWidth(width)
    : SIDEBAR_WIDTH_DEFAULT;
}

/**
 * The inline script the app's layout runs in <head>, beside THEME_BOOT: the
 * stored width as storedSidebarWidth reads it, set on <html> before anything
 * paints, so the skeleton in the page's HTML (shell-skeleton.tsx) is as wide
 * as the sidebar that follows it. Storage can throw (blocked, private mode);
 * then the default (workspace.css).
 */
export const SIDEBAR_WIDTH_BOOT = `try{var w=localStorage.getItem(${JSON.stringify(SIDEBAR_WIDTH_KEY)}),n=Number(w);if(w!==null&&w.trim()&&isFinite(n))document.documentElement.style.setProperty("--hf-sidebar-width",Math.round(Math.min(Math.max(n,${SIDEBAR_WIDTH_MIN}),${SIDEBAR_WIDTH_MAX}))+"px")}catch(e){}`;

/** The dock's stored width: anything but a pixel count is the default. */
export function storedDockWidth(stored: string) {
  const width = Number(stored);
  return stored.trim() && Number.isFinite(width)
    ? Math.round(Math.min(Math.max(width, DOCK_WIDTH_MIN), DOCK_WIDTH_MAX))
    : DOCK_WIDTH;
}

/**
 * The widest window where Founder's dock is a drawer rather than a column:
 * under it, the sidebars left of the page (`left` pixels) and the dock
 * (`dock` pixels) would leave the page less than its least width.
 */
export const dockDrawerBelow = (left: number, dock = DOCK_WIDTH) =>
  left + dock + PAGE_MIN_WIDTH;

/**
 * The most a column may take, between its bounds, in a window `windowWidth`
 * wide beside columns `others` pixels wide, while the dock stays a column:
 * the page keeps its least width. So widening the sidebar, or the dock,
 * stops at the dock's room rather than turning it into a drawer.
 *
 * @example widestBesideDock(1200, 400, 240, 400) // 335
 */
export const widestBesideDock = (
  windowWidth: number,
  others: number,
  min: number,
  max: number,
) =>
  // A pixel under the drawer's line: its query matches at the line itself.
  Math.max(min, Math.min(max, windowWidth - others - PAGE_MIN_WIDTH - 1));
