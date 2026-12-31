import { describe, expect, it } from "vitest";
import {
  DOCK_WIDTH,
  DOCK_WIDTH_MAX,
  DOCK_WIDTH_MIN,
  PAGE_MIN_WIDTH,
  RAIL_WIDTH,
  SIDEBAR_WIDTH_BOOT,
  SIDEBAR_WIDTH_DEFAULT,
  SIDEBAR_WIDTH_KEY,
  SIDEBAR_WIDTH_MAX,
  SIDEBAR_WIDTH_MIN,
  clampSidebarWidth,
  dockDrawerBelow,
  storedDockWidth,
  storedSidebarWidth,
  widestBesideDock,
} from "@/web/shell/sidebar-width";

// The sidebar's width and the dock's: between their bounds, kept per
// browser; where Founder's dock gives way to a drawer, and how far either
// widens while the dock stays a column.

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

describe("SIDEBAR_WIDTH_BOOT", () => {
  // What the script sets on <html> for what is stored.
  const boot = (getItem: (key: string) => string | null) => {
    let width = "";
    const root = {
      style: { setProperty: (_: string, v: string) => (width = v) },
    };
    new Function("localStorage", "document", SIDEBAR_WIDTH_BOOT)(
      { getItem },
      { documentElement: root },
    );
    return width;
  };

  it("sets the width the sidebar then reads", () => {
    for (const stored of ["320", "100", "1e9", "300.6"])
      expect(boot((k) => (k === SIDEBAR_WIDTH_KEY ? stored : null))).toBe(
        `${storedSidebarWidth(stored)}px`,
      );
  });

  it("leaves the default for anything else, and where storage throws", () => {
    for (const bad of [null, "", " ", "wide", "NaN", "Infinity"])
      expect(boot(() => bad)).toBe("");
    expect(
      boot(() => {
        throw new Error("blocked");
      }),
    ).toBe("");
  });
});

describe("storedDockWidth", () => {
  it("starts at the default and reads a pixel count within the bounds", () => {
    expect(storedDockWidth("")).toBe(DOCK_WIDTH);
    expect(storedDockWidth("480")).toBe(480);
    expect(storedDockWidth("100")).toBe(DOCK_WIDTH_MIN);
    expect(storedDockWidth("5000")).toBe(DOCK_WIDTH_MAX);
    expect(storedDockWidth("480.6")).toBe(481);
  });

  it("reads anything else as the default", () => {
    for (const bad of [" ", "wide", "480px", "NaN", "Infinity"])
      expect(storedDockWidth(bad)).toBe(DOCK_WIDTH);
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

describe("dockDrawerBelow with a chosen dock width", () => {
  it("asks for as much more room as the dock is wider", () => {
    expect(dockDrawerBelow(SIDEBAR_WIDTH_DEFAULT, 520)).toBe(
      dockDrawerBelow(SIDEBAR_WIDTH_DEFAULT) + 120,
    );
  });
});

describe("widestBesideDock", () => {
  it("stops a column a pixel short of turning the dock into a drawer", () => {
    const sidebar = widestBesideDock(
      1200,
      DOCK_WIDTH,
      SIDEBAR_WIDTH_MIN,
      SIDEBAR_WIDTH_MAX,
    );
    expect(sidebar).toBe(335);
    // The drawer's query is `max-width: dockDrawerBelow(...)px`: it must not match.
    expect(1200).toBeGreaterThan(dockDrawerBelow(sidebar));
    expect(1200).toBe(dockDrawerBelow(sidebar) + 1);
  });

  it("gives the dock what the page doesn't need, beside the sidebars", () => {
    expect(
      widestBesideDock(1440, RAIL_WIDTH + 288, DOCK_WIDTH_MIN, DOCK_WIDTH_MAX),
    ).toBe(1440 - RAIL_WIDTH - 288 - PAGE_MIN_WIDTH - 1);
  });

  it("keeps the bounds: no wider than the max, and the min even without room", () => {
    expect(
      widestBesideDock(3000, DOCK_WIDTH, SIDEBAR_WIDTH_MIN, SIDEBAR_WIDTH_MAX),
    ).toBe(SIDEBAR_WIDTH_MAX);
    expect(
      widestBesideDock(900, DOCK_WIDTH, SIDEBAR_WIDTH_MIN, SIDEBAR_WIDTH_MAX),
    ).toBe(SIDEBAR_WIDTH_MIN);
  });
});
