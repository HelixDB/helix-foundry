import { savingData } from "./kit";

// Each area's code, loaded when a page of it first opens (routes.tsx makes
// its lazy route components from these). A second call returns the same
// module, so loading one early is only ever a head start.
export const data = () => import("./areas/data"),
  ontology = () => import("./areas/ontology"),
  dashboards = () => import("./areas/dashboards"),
  automations = () => import("./areas/automations"),
  workspace = () => import("./areas/workspace");

const BY_PREFIX: [string, () => Promise<unknown>][] = [
  ["/data", data],
  ["/connect", data],
  ["/ontology", ontology],
  ["/explore", ontology],
  ["/ask", ontology],
  ["/dashboards", dashboards],
  ["/agents", automations],
  ["/settings", workspace],
];

// A load that fails now is tried again, and reported, when the page opens.
const quietly = (load: () => Promise<unknown>) => void load().catch(() => {});

/** Loads the code of the area a path opens, ahead of the click. */
export function preloadArea(path: string) {
  if (savingData()) return;
  const at = path.split(/[?#]/)[0];
  const hit = BY_PREFIX.find(([p]) => at === p || at.startsWith(`${p}/`));
  if (hit) quietly(hit[1]);
}

/**
 * Loads every area's code once the browser is idle after the shell opens, so
 * the first click into an area waits for no download. Not when the browser
 * asks to save data.
 */
export function preloadAreasWhenIdle(): () => void {
  if (savingData()) return () => {};
  const run = () =>
    [ontology, data, dashboards, automations, workspace].forEach(quietly);
  // Safari has no requestIdleCallback: a timer stands in.
  if (typeof window.requestIdleCallback === "function") {
    const id = window.requestIdleCallback(run, { timeout: 4000 });
    return () => window.cancelIdleCallback(id);
  }
  const id = setTimeout(run, 2000);
  return () => clearTimeout(id);
}
