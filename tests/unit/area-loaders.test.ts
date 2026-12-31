import { Suspense, createElement } from "react";
import { renderToString } from "react-dom/server";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { lazyFrom, ontologyPages, pageLoads } from "@/web/area-loaders";
import * as loaders from "@/web/area-loaders";

// Which code a page opens with, and when the other pages' is loaded.

describe("pageLoads", () => {
  // Loads by name, as the table lists them.
  const named = new Map<unknown, string>([
    ...["data", "ontology", "dashboards", "automations", "workspace"].map(
      (n) => [loaders[n as "data"], n] as const,
    ),
    ...Object.entries(ontologyPages).map(([n, load]) => [load, n] as const),
  ]);
  const of = (path: string) => pageLoads(path).map((l) => named.get(l));

  it.each([
    ["/ask", "analyst"],
    ["/", "analyst"],
    ["/ask/ont_1", "analyst"],
    ["/ask/ont_1?thread=q1#x", "analyst"],
    ["/explore/ont_1", "explorer"],
    ["/explore/ont_1/entities/e1", "explorer"],
    ["/explore/ont_1/records", "records"],
    ["/ontology/new", "wizard"],
    ["/ontology/sample", "sample"],
    ["/ontology/ont_1", "overview"],
    ["/ontology", "overview"],
    ["/ontology/ont_1/versions/v1", "version"],
    ["/ontology/ont_1/generate", "generate"],
    ["/ontology/ont_1/generations/g1", "generation"],
    ["/ontology/ont_1/plans/p1", "plan"],
    ["/ontology/ont_1/loads/l1", "loads"],
    ["/ontology/ont_1/loads/l1/rule-breaks", "ruleBreaks"],
    ["/ontology/ont_1/connections", "connections"],
    ["/ontology/ont_1/documents/d1", "document"],
    ["/ontology/ont_1/review", "review"],
    ["/ontology/ont_1/usage/w1/runs/r1", "usage"],
  ])("%s is the Ontology area's %s page", (path, page) => {
    expect(of(path)).toEqual(["ontology", page]);
  });

  it.each([
    ["/data/connections/c1", "data"],
    ["/connect/callback", "data"],
    ["/gmail/connected", "data"],
    ["/dashboards/d1", "dashboards"],
    ["/agents/new", "automations"],
    ["/settings/members", "workspace"],
  ])("%s is one module", (path, area) => {
    expect(of(path)).toEqual([area]);
  });

  it.each(["/login", "/login/sign-up", "/workspaces", "/nowhere"])(
    "%s needs none",
    (path) => expect(of(path)).toEqual([]),
  );
});

describe("lazyFrom", () => {
  // The server's renderer shows a fallback for what suspends, as the
  // browser's first render does.
  const html = (Page: ReturnType<typeof lazyFrom>) =>
    renderToString(
      createElement(Suspense, { fallback: "waiting" }, createElement(Page)),
    );
  const loads = () => ({ Page: () => createElement("h1", null, "Loads") });

  it("waits for a module that isn't in", () => {
    expect(html(lazyFrom(async () => loads(), "Page"))).toContain("waiting");
  });

  it("renders one that is in at once", async () => {
    const load = async () => loads(),
      first = lazyFrom(load, "Page");
    html(first);
    await vi.waitFor(() => expect(html(first)).toContain("<h1>Loads</h1>"));
    // Another route of the same module: no wait at all.
    expect(html(lazyFrom(load, "Page"))).toContain("<h1>Loads</h1>");
  });
});

describe("loading ahead", () => {
  let idle: (() => void)[], loaded: string[], hold: Promise<void> | undefined;
  const AREAS = ["ontology", "data", "dashboards", "automations", "workspace"],
    PAGES = [
      ["ask", "analyst"],
      ["founder-page", "founder"],
      ["home", "overview"],
      ["loads", "loads"],
      ["version", "version"],
      ["generations", "generation"],
      ["generate", "generate"],
      ["new-ontology", "wizard"],
      ["plan", "plan"],
      ["sample-tour", "sample"],
      ["load-rule-breaks", "ruleBreaks"],
    ] as const;
  const mocked = [
    ...AREAS.map((a) => [`@/web/areas/${a}`, a]),
    ...PAGES.map(([f, n]) => [`@/web/areas/ontology/${f}`, n]),
  ] as [string, string][];

  beforeEach(() => {
    idle = [];
    loaded = [];
    hold = undefined;
    vi.resetModules();
    for (const [path, name] of mocked)
      vi.doMock(path, async () => {
        loaded.push(name);
        await hold;
        return {};
      });
    vi.stubGlobal("window", {
      requestIdleCallback: (run: () => void) => idle.push(run),
      cancelIdleCallback: (id: number) => (idle[id - 1] = () => {}),
    });
    vi.stubGlobal("navigator", {});
  });
  afterEach(() => {
    vi.unstubAllGlobals();
    for (const [path] of mocked) vi.doUnmock(path);
    vi.resetModules();
  });

  const fresh = () => import("@/web/area-loaders");
  const all = [
    ...["ontology", "analyst", "overview", "data", "dashboards"],
    ...["automations", "workspace", "loads", "version", "generation"],
    ...["generate", "wizard", "plan", "sample", "ruleBreaks"],
  ];
  /** The browser is idle: what waited for that runs. */
  const rest = () => idle.at(-1)!();

  it("loads the other pages one at a time, each once the browser is idle", async () => {
    (await fresh()).preloadAreasWhenIdle();
    expect(loaded).toEqual([]);
    for (let n = 1; n <= all.length; n++) {
      await vi.waitFor(() => expect(idle).toHaveLength(n));
      rest();
      await vi.waitFor(() => expect(loaded).toEqual(all.slice(0, n)));
    }
    await new Promise((r) => setTimeout(r, 20));
    expect(idle).toHaveLength(all.length);
  });

  it("starts none while the one before is loading, and none once stopped", async () => {
    let release = () => {};
    hold = new Promise((r) => (release = r));
    const stop = (await fresh()).preloadAreasWhenIdle();
    rest();
    await vi.waitFor(() => expect(loaded).toEqual(["ontology"]));
    await new Promise((r) => setTimeout(r, 20));
    expect(idle).toHaveLength(1);
    stop();
    release();
    await new Promise((r) => setTimeout(r, 20));
    expect(idle).toHaveLength(1);
  });

  it("loads the page a path opens at once", async () => {
    (await fresh()).preloadArea("/dashboards/d1");
    await vi.waitFor(() => expect(loaded).toEqual(["dashboards"]));
  });

  it("loads nothing ahead for a browser saving data", async () => {
    vi.stubGlobal("navigator", { connection: { saveData: true } });
    const { preloadArea, preloadAreasWhenIdle } = await fresh();
    preloadArea("/ask");
    preloadAreasWhenIdle()();
    await new Promise((r) => setTimeout(r, 20));
    expect(idle).toEqual([]);
    expect(loaded).toEqual([]);
  });
});
