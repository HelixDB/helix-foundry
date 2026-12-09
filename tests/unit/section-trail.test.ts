import { describe, expect, it } from "vitest";
import {
  EMPTY_TRAIL,
  TRAIL_HOME,
  backFrom,
  enterSection,
  navigateTrail,
  type TrailSection,
  type TrailState,
  type TrailStep,
} from "@/web/shell/section-trail";

// Where a section sidebar's Back goes: the last place outside the section,
// never looping between two sections.

/** The trail after visiting each [section, location] in turn. */
function walk(steps: [TrailSection, string][]) {
  let trail: TrailStep[] = [],
    last: { section: TrailSection; at: string } | null = null;
  for (const [section, at] of steps) {
    if (last && last.section !== section)
      trail = enterSection(trail, last, section);
    last = { section, at };
  }
  return trail;
}

describe("backFrom", () => {
  it("goes to the main page with nothing to follow", () => {
    expect(TRAIL_HOME).toBe("/ask");
    expect(backFrom([], "ontology")).toBe(TRAIL_HOME);
    expect(backFrom(walk([["data", "/data"]]), "data")).toBe(TRAIL_HOME);
  });

  it("goes to the last location before the section, with its query", () => {
    const trail = walk([
      ["dashboards", "/dashboards"],
      ["dashboards", "/dashboards/d_1?tile=2"],
      ["ontology", "/ontology/o_1"],
      ["ontology", "/ontology/o_1/loads"],
    ]);
    expect(backFrom(trail, "ontology")).toBe("/dashboards/d_1?tile=2");
  });

  it("goes from the Explorer to the ontology it was opened from, and from there to before it", () => {
    const trail = walk([
      ["ask", "/ask/o_1"],
      ["ontology", "/ontology/o_1"],
      ["explore", "/explore/o_1"],
    ]);
    expect(backFrom(trail, "explore")).toBe("/ontology/o_1");
    expect(backFrom(trail, "ontology")).toBe("/ask/o_1");
  });

  it("goes from a page under no section too", () => {
    const trail = walk([
      [null, "/connect/slack"],
      ["data", "/data"],
    ]);
    expect(backFrom(trail, "data")).toBe("/connect/slack");
  });
});

describe("enterSection", () => {
  it("adds the section entered, with where from", () => {
    expect(
      enterSection([], { section: "ask", at: "/ask/o_1" }, "ontology"),
    ).toEqual([{ section: "ontology", from: "/ask/o_1", fromSection: "ask" }]);
  });

  it("unwinds going back to the section the newest was entered from, so Back never loops", () => {
    const trail = walk([
      ["ask", "/ask/o_1"],
      ["ontology", "/ontology/o_1"],
      ["explore", "/explore/o_1"],
      // Back from the Explorer.
      ["ontology", "/ontology/o_1"],
    ]);
    expect(trail.map((s) => s.section)).toEqual(["ontology"]);
    expect(backFrom(trail, "ontology")).toBe("/ask/o_1");
  });

  it("enters a section again from wherever the reader is now", () => {
    const trail = walk([
      ["ask", "/ask/o_1"],
      ["ontology", "/ontology/o_1"],
      ["ask", "/ask/o_1"],
      ["dashboards", "/dashboards"],
      ["ontology", "/ontology/o_2"],
    ]);
    expect(backFrom(trail, "ontology")).toBe("/dashboards");
  });

  it("keeps each section once, so the trail stays as short as the sections", () => {
    const sections: TrailSection[] = ["data", "ontology", "dashboards"];
    const trail = walk(
      Array.from(
        { length: 30 },
        (_, i) => [sections[i % 3]!, `/p${i}`] as [TrailSection, string],
      ),
    );
    expect(trail.length).toBeLessThanOrEqual(sections.length);
    expect(new Set(trail.map((s) => s.section)).size).toBe(trail.length);
    expect(backFrom(trail, "dashboards")).toBe("/p28");
  });
});

describe("a replaced page", () => {
  /** The trail after each [section, location, replace] in turn. */
  const go = (steps: [TrailSection, string, boolean?][]) =>
    steps.reduce<TrailState>(
      (t, [section, at, replace]) =>
        navigateTrail(t, { section, at }, replace === true),
      EMPTY_TRAIL,
    );

  it("is no Back target: a redirect across sections enters from the page before it", () => {
    // /settings/slack redirects to /data/slack.
    const t = go([
      ["ask", "/ask/o_1"],
      ["settings", "/settings/slack"],
      ["data", "/data/slack", true],
    ]);
    expect(t.trail).toEqual([
      { section: "data", from: "/ask/o_1", fromSection: "ask" },
    ]);
    expect(backFrom(t.trail, "data")).toBe("/ask/o_1");
    // Back leaves Connectors for good.
    const back = go([
      ["ask", "/ask/o_1"],
      ["settings", "/settings/slack"],
      ["data", "/data/slack", true],
      ["ask", "/ask/o_1"],
    ]);
    expect(back.trail).toEqual([]);
  });

  it("is no Back target when it was the first page: a callback's replace", () => {
    const t = go([
      [null, "/connect/callback"],
      ["data", "/data/connections/c_1", true],
    ]);
    expect(t.trail).toEqual([]);
    expect(backFrom(t.trail, "data")).toBe(TRAIL_HOME);
  });

  it("within a section, or twice over, keeps the step that entered it", () => {
    const t = go([
      ["ask", "/ask"],
      ["ontology", "/ontology/o_1"],
      ["ontology", "/ontology/o_1?step=goal", true],
      ["ontology", "/ontology/o_1?step=review", true],
    ]);
    expect(t.trail).toEqual([
      { section: "ontology", from: "/ask", fromSection: "ask" },
    ]);
    // A push after it goes back to the replacing page, which stays.
    const on = navigateTrail(t, { section: "data", at: "/data" }, false);
    expect(backFrom(on.trail, "data")).toBe("/ontology/o_1?step=review");
  });
});
