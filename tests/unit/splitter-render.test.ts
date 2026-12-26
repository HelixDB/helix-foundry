import { createElement } from "react";
import { renderToStaticMarkup } from "react-dom/server";
import { afterEach, describe, expect, it, vi } from "vitest";
import { Splitter } from "@/web/kit/Splitter";
import {
  inspectorOver,
  usePane,
} from "@/web/areas/explore/explorer/useExplorerLayout";

// The kit's Splitter as a screen reader meets it, and the Explorer's panes
// restored from storage in their first render (no flash of the defaults).

afterEach(() => vi.unstubAllGlobals());

describe("Splitter", () => {
  const render = (props: Partial<Parameters<typeof Splitter>[0]> = {}) =>
    renderToStaticMarkup(
      createElement(Splitter, {
        side: "right",
        label: "Resize sidebar",
        value: 520,
        min: 240,
        max: () => 400,
        defaultValue: 288,
        controls: "sidebar",
        valueText: (w: number) => `Sidebar ${w} pixels`,
        onPreview: () => {},
        onCommit: () => {},
        ...props,
      }),
    );

  it("is a focusable separator naming what it resizes and its value in words", () => {
    const html = render();
    expect(html).toContain('role="separator"');
    expect(html).toContain('tabindex="0"');
    expect(html).toContain('aria-orientation="vertical"');
    expect(html).toContain('aria-label="Resize sidebar"');
    expect(html).toContain('aria-controls="sidebar"');
    expect(html).toContain('aria-valuemin="240"');
    expect(html).toContain('aria-valuemax="400"');
    // A kept value past the room left reads as what shows.
    expect(html).toContain('aria-valuenow="400"');
    expect(html).toContain('aria-valuetext="Sidebar 400 pixels"');
  });

  it("lies across a pane on its top or bottom", () => {
    const html = render({ side: "top", min: 0, max: 300, value: 28 });
    expect(html).toContain('aria-orientation="horizontal"');
    expect(html).toContain('data-side="top"');
    expect(html).toContain('aria-valuenow="28"');
  });
});

describe("usePane", () => {
  const stored = (values: Record<string, string>) =>
    vi.stubGlobal("window", {
      localStorage: {
        getItem: (key: string) => values[key] ?? null,
        setItem: () => {},
        removeItem: () => {},
      },
    });
  const Width = ({ id }: { id: string }) => {
    const pane = usePane(
      id,
      { open: true, width: 360 },
      { min: 300, max: 520 },
    );
    return createElement("i", null, `${pane.open} ${pane.width}`);
  };

  it("renders the stored width at once, within its bounds", () => {
    stored({
      a: JSON.stringify({ open: true, width: 480 }),
      b: JSON.stringify({ open: false, width: 9000 }),
    });
    expect(renderToStaticMarkup(createElement(Width, { id: "a" }))).toBe(
      "<i>true 480</i>",
    );
    expect(renderToStaticMarkup(createElement(Width, { id: "b" }))).toBe(
      "<i>false 520</i>",
    );
  });

  it("starts from the defaults with nothing, or nothing readable, stored", () => {
    stored({ bad: "{" });
    expect(renderToStaticMarkup(createElement(Width, { id: "none" }))).toBe(
      "<i>true 360</i>",
    );
    expect(renderToStaticMarkup(createElement(Width, { id: "bad" }))).toBe(
      "<i>true 360</i>",
    );
  });
});

describe("inspectorOver", () => {
  it("lies over the canvas only where the labels' least width leaves no room", () => {
    // 208 labels + 360 canvas + 300 inspector.
    expect(inspectorOver(868, true)).toBe(false);
    expect(inspectorOver(867, true)).toBe(true);
    // Without the labels column, the canvas and inspector alone.
    expect(inspectorOver(660, false)).toBe(false);
    expect(inspectorOver(659, false)).toBe(true);
  });
});
