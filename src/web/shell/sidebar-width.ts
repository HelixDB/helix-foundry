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
  // Founder's dock column, and the least the page keeps beside it before the
  // dock is a drawer instead.
  DOCK_WIDTH = 400,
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
 * Where a key on the handle moves the edge: the arrows by 16 (64 with
 * Shift), Home and End to the bounds; null for any other key.
 *
 * @example nextSidebarWidth("ArrowRight", true, 288) // 352
 */
export function nextSidebarWidth(key: string, shift: boolean, width: number) {
  const step = shift ? 64 : 16;
  const to =
    key === "ArrowLeft"
      ? width - step
      : key === "ArrowRight"
        ? width + step
        : key === "Home"
          ? SIDEBAR_WIDTH_MIN
          : key === "End"
            ? SIDEBAR_WIDTH_MAX
            : null;
  return to === null ? null : clampSidebarWidth(to);
}

/**
 * The widest window where Founder's dock is a drawer rather than a column:
 * under it, the sidebars left of the page (`left` pixels) and the dock would
 * leave the page less than its least width.
 */
export const dockDrawerBelow = (left: number) =>
  left + DOCK_WIDTH + PAGE_MIN_WIDTH;
