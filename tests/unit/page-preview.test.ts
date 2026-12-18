import { describe, expect, it, vi } from "vitest";
import type { Navigator } from "react-router-dom";
import {
  PREVIEW_CLOSE_MS,
  PREVIEW_EDGE,
  PREVIEW_GAP,
  PREVIEW_HOPS,
  PREVIEW_OPEN_MS,
  PREVIEW_SWITCH_MS,
  intentDelay,
  placeBeside,
  previewAt,
  previewIntent,
  previewNavigator,
  shownPreview,
  type PreviewIntent,
} from "@/web/shell/page-preview-model";

// The sidebar's page previews: when one opens and closes, where its card
// sits, and how its page moves without moving the app.

const idle: PreviewIntent<string> = { at: "idle" };
const run = (cues: Parameters<typeof previewIntent<string>>[1][]) =>
  cues.reduce(previewIntent<string>, idle);

describe("previewIntent", () => {
  it("waits on a link, then opens (the doc example)", () => {
    expect(previewIntent(idle, { type: "enter", key: "dashboards" })).toEqual({
      at: "waiting",
      key: "dashboards",
    });
    expect(
      run([{ type: "enter", key: "dashboards" }, { type: "elapsed" }]),
    ).toEqual({ at: "open", key: "dashboards" });
  });

  it("forgets a link left before it opened, and waits again on the next", () => {
    expect(run([{ type: "enter", key: "ask" }, { type: "leave" }])).toEqual(
      idle,
    );
    expect(
      run([
        { type: "enter", key: "ask" },
        { type: "leave" },
        { type: "enter", key: "data" },
      ]),
    ).toEqual({ at: "waiting", key: "data" });
  });

  it("switches to another link after a short rest while one shows, and back to its own at once", () => {
    const open = run([{ type: "enter", key: "ask" }, { type: "elapsed" }]);
    const switching = previewIntent(open, { type: "enter", key: "data" });
    expect(switching).toEqual({ at: "switching", key: "ask", next: "data" });
    expect(previewIntent(switching, { type: "elapsed" })).toEqual({
      at: "open",
      key: "data",
    });
    // Entering the same link again keeps the wait running.
    expect(previewIntent(switching, { type: "enter", key: "data" })).toBe(
      switching,
    );
    expect(previewIntent(switching, { type: "enter", key: "bills" })).toEqual({
      at: "switching",
      key: "ask",
      next: "bills",
    });
    expect(previewIntent(switching, { type: "enter", key: "ask" })).toEqual({
      at: "open",
      key: "ask",
    });
    const closing = previewIntent(open, { type: "leave" });
    expect(previewIntent(closing, { type: "enter", key: "data" })).toEqual({
      at: "switching",
      key: "ask",
      next: "data",
    });
    expect(previewIntent(closing, { type: "enter", key: "ask" })).toEqual({
      at: "open",
      key: "ask",
    });
    // A cue that changes nothing is the same state, so nothing re-renders.
    expect(previewIntent(open, { type: "enter", key: "ask" })).toBe(open);
    const waiting = run([{ type: "enter", key: "ask" }]);
    expect(previewIntent(waiting, { type: "enter", key: "ask" })).toBe(waiting);
  });

  it("keeps the card shown while the pointer crosses other rows on its way to it", () => {
    // Founder open; the pointer crosses Dashboards and Agents, then the card.
    expect(
      run([
        { type: "enter", key: "ask" },
        { type: "elapsed" },
        { type: "leave" },
        { type: "enter", key: "dashboards" },
        { type: "leave" },
        { type: "enter", key: "agents" },
        { type: "leave" },
        { type: "hold" },
      ]),
    ).toEqual({ at: "open", key: "ask" });
    // The card reached straight from a row crossed holds it too.
    expect(
      run([
        { type: "enter", key: "ask" },
        { type: "elapsed" },
        { type: "leave" },
        { type: "enter", key: "dashboards" },
        { type: "hold" },
      ]),
    ).toEqual({ at: "open", key: "ask" });
  });

  it("gives the pointer time to reach the card, which holds it open", () => {
    const closing = run([
      { type: "enter", key: "ask" },
      { type: "elapsed" },
      { type: "leave" },
    ]);
    expect(closing).toEqual({ at: "closing", key: "ask" });
    expect(previewIntent(closing, { type: "hold" })).toEqual({
      at: "open",
      key: "ask",
    });
    expect(previewIntent(closing, { type: "elapsed" })).toEqual(idle);
  });

  it("holds nothing that isn't shown, and ignores a stale timer", () => {
    const waiting = run([{ type: "enter", key: "ask" }]),
      open = previewIntent(waiting, { type: "elapsed" });
    expect(previewIntent(waiting, { type: "hold" })).toBe(waiting);
    expect(previewIntent(open, { type: "hold" })).toBe(open);
    expect(previewIntent(open, { type: "elapsed" })).toBe(open);
    expect(previewIntent(idle, { type: "elapsed" })).toBe(idle);
    expect(previewIntent(idle, { type: "leave" })).toBe(idle);
    expect(previewIntent(idle, { type: "hold" })).toBe(idle);
    const closing = previewIntent(open, { type: "leave" });
    expect(previewIntent(closing, { type: "leave" })).toBe(closing);
  });

  it("closes from anywhere", () => {
    for (const s of [
      idle,
      run([{ type: "enter", key: "ask" }]),
      run([{ type: "enter", key: "ask" }, { type: "elapsed" }]),
      run([
        { type: "enter", key: "ask" },
        { type: "elapsed" },
        { type: "leave" },
      ]),
      run([
        { type: "enter", key: "ask" },
        { type: "elapsed" },
        { type: "enter", key: "data" },
      ]),
    ])
      expect(previewIntent(s, { type: "close" })).toEqual(idle);
  });

  it("times waiting, closing and switching, and shows the card while open, closing or switching", () => {
    expect(intentDelay(idle)).toBeNull();
    expect(intentDelay({ at: "waiting", key: "a" })).toBe(PREVIEW_OPEN_MS);
    expect(intentDelay({ at: "open", key: "a" })).toBeNull();
    expect(intentDelay({ at: "closing", key: "a" })).toBe(PREVIEW_CLOSE_MS);
    expect(intentDelay({ at: "switching", key: "a", next: "b" })).toBe(
      PREVIEW_SWITCH_MS,
    );
    expect(PREVIEW_OPEN_MS).toBe(250);
    expect(PREVIEW_CLOSE_MS).toBe(150);
    expect(PREVIEW_SWITCH_MS).toBe(100);
    expect(shownPreview(idle)).toBeNull();
    expect(shownPreview({ at: "waiting", key: "a" })).toBeNull();
    expect(shownPreview({ at: "open", key: "a" })).toBe("a");
    expect(shownPreview({ at: "closing", key: "a" })).toBe("a");
    expect(shownPreview({ at: "switching", key: "a", next: "b" })).toBe("a");
  });
});

describe("placeBeside", () => {
  const base = {
    anchor: { top: 100, bottom: 136 },
    edge: 288,
    head: 20,
    card: { width: 376, height: 280 },
    viewport: { width: 1440, height: 900 },
    shellTop: 0,
  };

  it("puts the card's head level with the link, right of the sidebar (the doc example)", () => {
    expect(placeBeside(base)).toEqual({ left: 296, top: 98 });
    expect(PREVIEW_GAP).toBe(8);
  });

  it("keeps it below what sits above the shell", () => {
    expect(
      placeBeside({ ...base, anchor: { top: 0, bottom: 36 }, shellTop: 36 }),
    ).toEqual({ left: 296, top: 36 + PREVIEW_EDGE });
    expect(placeBeside({ ...base, anchor: { top: 0, bottom: 20 } }).top).toBe(
      PREVIEW_EDGE,
    );
  });

  it("keeps it above the viewport's bottom", () => {
    expect(
      placeBeside({ ...base, anchor: { top: 860, bottom: 896 } }).top,
    ).toBe(900 - 280 - PREVIEW_EDGE);
  });

  it("starts a card taller than the room at its top", () => {
    expect(
      placeBeside({ ...base, viewport: { width: 1440, height: 200 } }).top,
    ).toBe(PREVIEW_EDGE);
  });

  it("keeps it inside a narrow viewport", () => {
    expect(
      placeBeside({ ...base, viewport: { width: 600, height: 900 } }).left,
    ).toBe(600 - 376 - PREVIEW_EDGE);
    expect(
      placeBeside({ ...base, viewport: { width: 300, height: 900 } }).left,
    ).toBe(PREVIEW_EDGE);
  });
});

describe("previewAt", () => {
  it("reads a link's target, a string or a path", () => {
    expect(previewAt("/ask")).toEqual({
      pathname: "/ask",
      search: "",
      hash: "",
    });
    expect(previewAt("/data?add=1#top")).toEqual({
      pathname: "/data",
      search: "?add=1",
      hash: "#top",
    });
    expect(previewAt({ pathname: "/ontology/o1" })).toEqual({
      pathname: "/ontology/o1",
      search: "",
      hash: "",
    });
    expect(previewAt({ search: "?x=1" })).toEqual({
      pathname: "/",
      search: "?x=1",
      hash: "",
    });
  });
});

describe("previewNavigator", () => {
  const router = (): Navigator => ({
    createHref: vi.fn(
      (to) => `/href${typeof to === "string" ? to : to.pathname}`,
    ),
    createURL: vi.fn((to) => new URL(String(to), "https://example.com")),
    encodeLocation: vi.fn(() => ({ pathname: "/e", search: "", hash: "" })),
    go: vi.fn(),
    push: vi.fn(),
    replace: vi.fn(),
  });

  it("follows a redirect in the preview, never in the router (the doc example)", () => {
    const real = router(),
      move = vi.fn(),
      nav = previewNavigator(real, move);
    nav.replace("/ask/ont_1");
    nav.push({ pathname: "/ontology/o1", search: "?new-load=1" });
    expect(move.mock.calls).toEqual([
      [{ pathname: "/ask/ont_1", search: "", hash: "" }],
      [{ pathname: "/ontology/o1", search: "?new-load=1", hash: "" }],
    ]);
    nav.go(-1);
    expect(real.push).not.toHaveBeenCalled();
    expect(real.replace).not.toHaveBeenCalled();
    expect(real.go).not.toHaveBeenCalled();
  });

  it("stops after PREVIEW_HOPS moves, so a loop of redirects ends", () => {
    const move = vi.fn(),
      nav = previewNavigator(router(), move);
    for (let i = 0; i < PREVIEW_HOPS + 3; i++) nav.replace(`/loop/${i}`);
    expect(move).toHaveBeenCalledTimes(PREVIEW_HOPS);
  });

  it("makes links' addresses as the router does", () => {
    const real = router(),
      nav = previewNavigator(real, vi.fn());
    expect(nav.createHref({ pathname: "/data" })).toBe("/href/data");
    expect(nav.createURL!("/x").href).toBe("https://example.com/x");
    expect(nav.encodeLocation!("/x")).toEqual({
      pathname: "/e",
      search: "",
      hash: "",
    });
    const bare = previewNavigator(
      { ...real, createURL: undefined, encodeLocation: undefined },
      vi.fn(),
    );
    expect(bare.createURL).toBeUndefined();
    expect(bare.encodeLocation).toBeUndefined();
  });
});
