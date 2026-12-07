import { readFileSync } from "node:fs";
import { describe, expect, it } from "vitest";
import {
  SIDEBAR_MOTION_MS,
  sidebarMotion,
  type SidebarForm,
} from "@/web/shell/sidebar-motion";

// How the sidebar moves between the labelled sidebar and the rail with a
// section's own sidebar beside it.

const labelled: SidebarForm = { rail: false, beside: null },
  connectors: SidebarForm = { rail: true, beside: "data" },
  ontologies: SidebarForm = { rail: true, beside: "ontology" },
  bare: SidebarForm = { rail: true, beside: null };

describe("sidebarMotion", () => {
  it("narrows to the rail as a section's sidebar comes out from behind it", () => {
    expect(sidebarMotion(labelled, connectors)).toEqual({
      resize: true,
      entering: "data",
      leaving: null,
    });
  });

  it("widens out of the rail as the section's sidebar goes back under it", () => {
    expect(sidebarMotion(connectors, labelled)).toEqual({
      resize: true,
      entering: null,
      leaving: "data",
    });
  });

  it("swaps one section's sidebar for another's in place", () => {
    expect(sidebarMotion(connectors, ontologies)).toBeNull();
    expect(sidebarMotion(ontologies, connectors)).toBeNull();
  });

  it("slides a hidden section's sidebar out and back in without resizing", () => {
    expect(sidebarMotion(connectors, bare)).toEqual({
      resize: false,
      entering: null,
      leaving: "data",
    });
    expect(sidebarMotion(bare, connectors)).toEqual({
      resize: false,
      entering: "data",
      leaving: null,
    });
  });

  it("widens out of a rail whose section's sidebar was hidden, and back", () => {
    expect(sidebarMotion(bare, labelled)).toEqual({
      resize: true,
      entering: null,
      leaving: null,
    });
    expect(sidebarMotion(labelled, bare)).toEqual({
      resize: true,
      entering: null,
      leaving: null,
    });
  });

  it("doesn't move when nothing changed", () => {
    for (const form of [labelled, connectors, bare])
      expect(sidebarMotion(form, { ...form })).toBeNull();
  });

  it("lasts as long as the CSS says", () => {
    const css = readFileSync("src/web/shell/shell.css", "utf8");
    expect(css).toContain(`--hf-sidebar-motion: ${SIDEBAR_MOTION_MS}ms;`);
  });
});
