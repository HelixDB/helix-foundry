import { describe, expect, it } from "vitest";
import {
  DOCK_WIDTH,
  PAGE_MIN_WIDTH,
  RAIL_WIDTH,
  SIDEBAR_WIDTH_DEFAULT,
  SIDEBAR_WIDTH_MAX,
  SIDEBAR_WIDTH_MIN,
  clampSidebarWidth,
  dockDrawerBelow,
  nextSidebarWidth,
  storedSidebarWidth,
} from "@/web/shell/sidebar-width";

// The sidebar's width: between its bounds, kept per browser, moved by its
// handle's keys; and where Founder's dock gives way to a drawer.

describe("clampSidebarWidth", () => {
  it("keeps a width between the bounds", () => {
    expect(clampSidebarWidth(SIDEBAR_WIDTH_MIN)).toBe(240);
    expect(clampSidebarWidth(300)).toBe(300);
    expect(clampSidebarWidth(SIDEBAR_WIDTH_MAX)).toBe(400);
  });

  it("stops at the bounds", () => {
    expect(clampSidebarWidth(0)).toBe(SIDEBAR_WIDTH_MIN);
    expect(clampSidebarWidth(-50)).toBe(SIDEBAR_WIDTH_MIN);
    expect(clampSidebarWidth(5000)).toBe(SIDEBAR_WIDTH_MAX);
  });

  it("is a whole number of pixels, as a pointer's position may not be", () => {
    expect(clampSidebarWidth(300.4)).toBe(300);
    expect(clampSidebarWidth(300.6)).toBe(301);
  });
});

describe("storedSidebarWidth", () => {
  it("starts at the default", () => {
    expect(SIDEBAR_WIDTH_DEFAULT).toBe(288);
    expect(storedSidebarWidth("")).toBe(SIDEBAR_WIDTH_DEFAULT);
  });

  it("reads a pixel count, within the bounds", () => {
    expect(storedSidebarWidth("320")).toBe(320);
    expect(storedSidebarWidth("100")).toBe(SIDEBAR_WIDTH_MIN);
    expect(storedSidebarWidth("1e9")).toBe(SIDEBAR_WIDTH_MAX);
  });

  it("reads anything else as the default", () => {
    for (const bad of [" ", "wide", "300px", "NaN", "Infinity", "{}"])
      expect(storedSidebarWidth(bad)).toBe(SIDEBAR_WIDTH_DEFAULT);
  });
});

describe("nextSidebarWidth", () => {
  it("moves by 16 on an arrow, 64 with Shift", () => {
    expect(nextSidebarWidth("ArrowRight", false, 288)).toBe(304);
    expect(nextSidebarWidth("ArrowLeft", false, 288)).toBe(272);
    expect(nextSidebarWidth("ArrowRight", true, 288)).toBe(352);
    expect(nextSidebarWidth("ArrowLeft", true, 288)).toBe(240);
  });

  it("goes to the bounds on Home and End", () => {
    expect(nextSidebarWidth("Home", false, 300)).toBe(SIDEBAR_WIDTH_MIN);
    expect(nextSidebarWidth("End", true, 300)).toBe(SIDEBAR_WIDTH_MAX);
  });

  it("never passes the bounds", () => {
    expect(nextSidebarWidth("ArrowLeft", true, 250)).toBe(SIDEBAR_WIDTH_MIN);
    expect(nextSidebarWidth("ArrowRight", false, 396)).toBe(SIDEBAR_WIDTH_MAX);
  });

  it("leaves other keys alone", () => {
    for (const key of ["ArrowUp", "ArrowDown", "Enter", " ", "a"])
      expect(nextSidebarWidth(key, false, 288)).toBeNull();
  });
});

describe("dockDrawerBelow", () => {
  it("leaves the page its least width beside the sidebars and the dock", () => {
    expect(dockDrawerBelow(SIDEBAR_WIDTH_DEFAULT)).toBe(
      SIDEBAR_WIDTH_DEFAULT + DOCK_WIDTH + PAGE_MIN_WIDTH,
    );
    expect(dockDrawerBelow(SIDEBAR_WIDTH_DEFAULT)).toBe(1152);
  });

  it("asks for more room beside the rail and a section's sidebar, and less beside the rail alone", () => {
    const labelled = dockDrawerBelow(SIDEBAR_WIDTH_DEFAULT);
    expect(dockDrawerBelow(RAIL_WIDTH + SIDEBAR_WIDTH_DEFAULT)).toBe(
      labelled + RAIL_WIDTH,
    );
    expect(dockDrawerBelow(RAIL_WIDTH)).toBeLessThan(labelled);
  });
});
