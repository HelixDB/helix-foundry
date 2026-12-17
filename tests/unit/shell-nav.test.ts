import { afterEach, describe, expect, it, vi } from "vitest";
import {
  activeSection,
  allSections,
  granteeNav,
  linkedSections,
  navSection,
  newChat,
  primaryNav,
  secondaryNav,
  sectionPanels,
  sectionSidebars,
  sidebarBlocks,
} from "@/web/shell/nav";

// The shell's sections (src/web/shell/nav.ts): Ask has no link (New chat at
// the sidebar's top opens it) and is open on /, the main page; its threads
// show in the sidebar wherever a section has no panel, under the section's
// own content; the other sections' panels are their own sidebars beside the
// rail.

describe("the sections", () => {
  it("lists Ontologies, Agents, Dashboards and Connectors, then Settings at the foot", () => {
    expect(primaryNav.map((n) => [n.label, n.to])).toEqual([
      ["Ontologies", "/ontology"],
      ["Agents", "/agents"],
      ["Dashboards", "/dashboards"],
      ["Connectors", "/data"],
    ]);
    expect(secondaryNav.map((n) => n.label)).toEqual(["Settings"]);
    // The palette and the fallback list them in the sidebar's order, Ask
    // (New chat) first.
    expect(linkedSections.map((n) => [n.id, n.label])).toEqual([
      ["ask", "Analyst"],
      ["ontology", "Ontologies"],
      ["automations", "Agents"],
      ["dashboards", "Dashboards"],
      ["data", "Connectors"],
      ["settings", "Settings"],
    ]);
  });

  it("gives a grantee Ontologies and Dashboards, no Agents or Connectors", () => {
    expect(granteeNav.map((n) => n.id)).toEqual(["ontology", "dashboards"]);
  });

  it("keeps the Explorer a section without a link, shown as Ontologies", () => {
    expect(allSections.map((n) => n.id)).toContain("explore");
    expect(navSection("explore")).toBe("ontology");
    expect(navSection("data")).toBe("data");
    expect(navSection(undefined)).toBeUndefined();
  });
});

describe("New chat, without Founder (New thread)", () => {
  it("opens /ask's new thread off an ontology's Ask page", () => {
    expect(newChat("/dashboards", "?x=1")).toEqual({
      to: "/ask?new=1",
      current: false,
    });
    expect(newChat("/", "")).toEqual({ to: "/ask?new=1", current: false });
    expect(newChat("/ask", "")).toEqual({ to: "/ask?new=1", current: false });
  });

  it("opens a new thread about the open ontology, keeping only its load", () => {
    expect(newChat("/ask/o%201", "?thread=q1&load=l1")).toEqual({
      to: "/ask/o%201?load=l1&new=1",
      current: false,
    });
    expect(newChat("/ask/o1", "?focus=e1")).toEqual({
      to: "/ask/o1?new=1",
      current: false,
    });
  });

  it("is current on a new thread, not one about an entity", () => {
    expect(newChat("/ask/o1", "").current).toBe(true);
    expect(newChat("/ask/o1", "?new=1&load=l1").current).toBe(true);
    expect(newChat("/ask/o1", "?focus=e1").current).toBe(false);
  });
});

describe("on a build with Founder", () => {
  // The build is read as the module loads (src/shared/deployment.ts).
  afterEach(() => {
    vi.unstubAllEnvs();
    vi.resetModules();
  });

  async function founderNav() {
    vi.resetModules();
    vi.stubEnv("NEXT_PUBLIC_FOUNDRY_ASSISTANT", "1");
    return import("@/web/shell/nav");
  }

  it("names Ask Founder, with the agent's icon, and leaves a grantee's sections as they are", async () => {
    const nav = await founderNav();
    const { Bot } = await import("lucide-react");
    expect(nav.allSections.find((n) => n.id === "ask")).toMatchObject({
      label: "Founder",
      icon: Bot,
      to: "/ask",
      match: ["/ask"],
    });
    expect(nav.primaryNav.map((n) => n.id)).not.toContain("ask");
    expect(nav.granteeNav.map((n) => n.id)).toEqual(["ontology", "dashboards"]);
  });

  it("opens a new chat about the open ontology, keeping its load and side pane", async () => {
    const { newChat: founderChat } = await founderNav();
    expect(founderChat("/ask/o1", "?load=l1&chat=t1&side=t2")).toEqual({
      to: "/ask/o1?load=l1&side=t2&new=1",
      current: false,
    });
    expect(founderChat("/ask/o1", "?thread=q1").current).toBe(false);
    expect(founderChat("/ask/o1", "?about=Globex&new=1")).toEqual({
      to: "/ask/o1?new=1",
      current: true,
    });
    expect(founderChat("/agents", "")).toEqual({
      to: "/ask?new=1",
      current: false,
    });
  });
});

describe("activeSection", () => {
  it("opens Ask on /, the main page, and on its own pages", () => {
    expect(activeSection("/")).toBe("ask");
    expect(activeSection("/ask")).toBe("ask");
    expect(activeSection("/ask/ont_1")).toBe("ask");
  });

  it("marks the section a page is under, and none for any other path", () => {
    expect(activeSection("/ontology/ont_1/versions/v1")).toBe("ontology");
    expect(activeSection("/explore/ont_1/records")).toBe("explore");
    expect(activeSection("/data/connections/conn_1")).toBe("data");
    expect(activeSection("/settings/ai")).toBe("settings");
    expect(activeSection("/agents/a/runs/r")).toBe("automations");
    expect(activeSection("/asks")).toBeUndefined();
    expect(activeSection("/nowhere")).toBeUndefined();
  });
});

describe("what the sidebar shows under the sections", () => {
  it("has Ask's threads and the agents' list, and no dashboards' list", () => {
    expect(Object.keys(sectionSidebars).sort()).toEqual(["ask", "automations"]);
    expect(sectionSidebars.automations?.label).toBe("Agents");
  });

  it("shows the threads on Ask and on every section without a panel", () => {
    const threads = [sectionSidebars.ask];
    expect(sidebarBlocks("/")).toEqual(threads);
    expect(sidebarBlocks("/ask/o1")).toEqual(threads);
    expect(sidebarBlocks("/dashboards")).toEqual(threads);
    expect(sidebarBlocks("/dashboards/d1")).toEqual(threads);
    expect(sidebarBlocks("/nowhere")).toEqual(threads);
  });

  it("puts a section's own content above the threads", () => {
    expect(sidebarBlocks("/agents")).toEqual([
      sectionSidebars.automations,
      sectionSidebars.ask,
    ]);
    expect(sidebarBlocks("/agents/a1")).toEqual([
      sectionSidebars.automations,
      sectionSidebars.ask,
    ]);
    expect(sidebarBlocks("/agents/a1/runs/r1")).toEqual([
      sectionSidebars.automations,
      sectionSidebars.ask,
    ]);
  });

  it("shows nothing where the section's panel shows, and the threads where it doesn't", () => {
    expect(sidebarBlocks("/data")).toEqual([]);
    expect(sidebarBlocks("/data/connections/c1")).toEqual([]);
    expect(sidebarBlocks("/ontology")).toEqual([]);
    expect(sidebarBlocks("/ontology/o1/loads")).toEqual([]);
    expect(sidebarBlocks("/explore/o1/records")).toEqual([]);
    expect(sidebarBlocks("/settings/ai")).toEqual([]);
    // The sample's tour has no Ontologies panel.
    expect(sidebarBlocks("/ontology/sample")).toEqual([sectionSidebars.ask]);
  });
});

describe("the sections' panels", () => {
  it("gives Connectors, Ontologies, the Explorer and Settings a panel, their own sidebar beside the rail", () => {
    expect(sectionPanels.data).toMatchObject({
      kind: "component",
      label: "Connectors",
      title: "Connectors",
    });
    expect(sectionPanels.ontology).toMatchObject({
      kind: "component",
      label: "Ontologies",
      title: "Ontologies",
    });
    expect(sectionPanels.explore).toMatchObject({
      kind: "page",
      label: "Explorer panel",
      title: "Explorer",
    });
    expect(sectionPanels.settings).toBeDefined();
    for (const id of ["ask", "dashboards", "automations"] as const)
      expect(sectionPanels[id]).toBeUndefined();
    // New ontology sits in the Ontologies panel's head.
    expect(sectionPanels.ontology!.actions).toBeDefined();
    expect(sectionPanels.explore!.actions).toBeUndefined();
  });

  it("keeps the Ontologies panel off the sample's tour, and the Connectors and Explorer panels on every path", () => {
    const shows = sectionPanels.ontology!.shows!;
    expect(activeSection("/ontology/sample")).toBe("ontology");
    expect(shows("/ontology/sample")).toBe(false);
    expect(shows("/ontology")).toBe(true);
    expect(shows("/ontology/new")).toBe(true);
    expect(shows("/ontology/o_1/loads")).toBe(true);
    expect(sectionPanels.data!.shows).toBeUndefined();
    expect(sectionPanels.explore!.shows).toBeUndefined();
  });
});
