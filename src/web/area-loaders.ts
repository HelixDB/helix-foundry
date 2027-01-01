import { lazy, type ComponentType } from "react";
import { matchPath } from "react-router-dom";
import { FOUNDER } from "../shared/deployment";
import { savingData } from "./kit";

// The app's code beyond its shell, a module per area and, in the Ontology
// area, per page, each loaded when a page of it first opens: routes.tsx and
// the areas make their lazy route components from these (`lazyFrom`), so
// what is loaded early here is what the page then opens with. A second call
// returns the same module, so loading one early is only ever a head start.

type Load = () => Promise<unknown>;

export const data = () => import("./areas/data"),
  ontology = () => import("./areas/ontology"),
  dashboards = () => import("./areas/dashboards"),
  automations = () => import("./areas/automations"),
  workspace = () => import("./areas/workspace");

/** The Ontology area's pages: its own module holds only their routes. */
export const ontologyPages = {
  // Ask's: Founder's, else the Analyst's.
  founder: () => import("./areas/ontology/founder-page"),
  analyst: () => import("./areas/ontology/ask"),
  overview: () => import("./areas/ontology/home"),
  loads: () => import("./areas/ontology/loads"),
  version: () => import("./areas/ontology/version"),
  generation: () => import("./areas/ontology/generations"),
  generate: () => import("./areas/ontology/generate"),
  wizard: () => import("./areas/ontology/new-ontology"),
  plan: () => import("./areas/ontology/plan"),
  sample: () => import("./areas/ontology/sample-tour"),
  ruleBreaks: () => import("./areas/ontology/load-rule-breaks"),
  connections: () => import("./areas/ontology/connections"),
  document: () => import("./areas/documents"),
  explorer: () => import("./areas/explore"),
  records: () => import("./areas/records"),
  review: () => import("./areas/reviews/page"),
  usage: () => import("./areas/workflows"),
};
const ask = FOUNDER ? ontologyPages.founder : ontologyPages.analyst;

// The modules in, by what loads them.
const loaded = new Map<Load, unknown>();
async function loadModule<M>(load: () => Promise<M>): Promise<M> {
  const m = await load();
  loaded.set(load, m);
  return m;
}

/**
 * A module's route component, loaded when it first renders. One already in
 * renders at once: a promise, even a settled one, would have React show the
 * page's fallback first, and keep it up for its 300ms between reveals. So it
 * is given what it calls back at once instead.
 */
export function lazyFrom<M>(load: () => Promise<M>, name: keyof M) {
  const pick = (m: M) => ({ default: m[name] as ComponentType<any> });
  return lazy(() => {
    const m = loaded.get(load) as M | undefined;
    if (!m) return loadModule(load).then(pick);
    return {
      then: (done: (m: unknown) => void) => done(pick(m)),
    } as unknown as Promise<ReturnType<typeof pick>>;
  });
}

// What each path's page is made of: the first pattern that matches. A path
// not here (Not found, the gate pages) needs nothing more.
const o = "/ontology/:ontologyId",
  PAGES: [pattern: string, ...loads: Load[]][] = [
    // Ask is the home page.
    ["/", ontology, ask],
    ["/ask/*", ontology, ask],
    ["/explore/:ontologyId/records", ontology, ontologyPages.records],
    ["/explore/*", ontology, ontologyPages.explorer],
    ["/ontology/new", ontology, ontologyPages.wizard],
    ["/ontology/sample", ontology, ontologyPages.sample],
    [`${o}/versions/*`, ontology, ontologyPages.version],
    [`${o}/generate`, ontology, ontologyPages.generate],
    [`${o}/generations/*`, ontology, ontologyPages.generation],
    [`${o}/plans/*`, ontology, ontologyPages.plan],
    [`${o}/loads/:loadId/rule-breaks`, ontology, ontologyPages.ruleBreaks],
    [`${o}/loads/*`, ontology, ontologyPages.loads],
    [`${o}/connections`, ontology, ontologyPages.connections],
    [`${o}/documents/:documentId`, ontology, ontologyPages.document],
    [`${o}/review`, ontology, ontologyPages.review],
    [`${o}/usage/*`, ontology, ontologyPages.usage],
    ["/ontology/*", ontology, ontologyPages.overview],
    ["/data/*", data],
    ["/connect/*", data],
    ["/gmail/*", data],
    ["/dashboards/*", dashboards],
    ["/agents/*", automations],
    ["/settings/*", workspace],
  ];

/** The modules the page at `path` is made of, outermost first. */
export function pageLoads(path: string): Load[] {
  const at = path.split(/[?#]/)[0]!;
  const [, ...loads] = PAGES.find(([p]) => matchPath(p, at)) ?? [""];
  return loads;
}

// A load that fails now is tried again, and reported, when the page opens.
const quietly = (load: Load) => loadModule(load).catch(() => {});

/** Loads the code of the page a path opens, ahead of it. */
export function preloadArea(path: string) {
  if (!savingData()) pageLoads(path).forEach(quietly);
}

// The pages a first click from any page is likely to open, the likeliest
// first. The Explorer's canvas, Review, Usage and an ontology's connections
// and documents load when opened.
const LIKELY: Load[] = [
  ontology,
  ask,
  ontologyPages.overview,
  data,
  dashboards,
  automations,
  workspace,
  ontologyPages.loads,
  ontologyPages.version,
  ontologyPages.generation,
  ontologyPages.generate,
  ontologyPages.wizard,
  ontologyPages.plan,
  ontologyPages.sample,
  ontologyPages.ruleBreaks,
];

/** Runs `run` once the browser is idle; returns what cancels it. */
function whenIdle(run: () => void): () => void {
  // Safari has no requestIdleCallback: a timer stands in.
  if (typeof window.requestIdleCallback !== "function") {
    const id = setTimeout(run, 500);
    return () => clearTimeout(id);
  }
  const id = window.requestIdleCallback(run, { timeout: 4000 });
  return () => window.cancelIdleCallback(id);
}

/**
 * Loads the other pages' code while the browser is idle, so the first click
 * into one waits for no download: one at a time, each once the browser is
 * idle again, so neither fetching nor running them holds up the page open.
 * Not when the browser asks to save data. Returns what stops it.
 */
export function preloadAreasWhenIdle(): () => void {
  if (savingData()) return () => {};
  let stopped = false,
    cancel = () => {};
  const next = ([load, ...rest]: Load[]) => {
    if (!load || stopped) return;
    cancel = whenIdle(() => void quietly(load).then(() => next(rest)));
  };
  next(LIKELY);
  return () => {
    stopped = true;
    cancel();
  };
}
