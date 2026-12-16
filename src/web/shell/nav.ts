import {
  Bot,
  Cable,
  LayoutDashboard,
  Rocket,
  Settings,
  Shapes,
  Sparkles,
  Waypoints,
  Zap,
  type LucideIcon,
} from "lucide-react";
import { FOUNDER } from "../../shared/deployment";
import { founderParams, founderView } from "../areas/ontology/founder-model";
import type {
  AreaShell,
  NavChild,
  PaletteSource,
  SectionId,
  SectionPanel,
  SidebarSection,
} from "./types";
import { automationsShell } from "../areas/automations/shell";
import { dashboardsShell } from "../areas/dashboards/shell";
import { dataShell } from "../areas/data/shell";
import { ontologyShell } from "../areas/ontology/shell";
import { workspaceShell } from "../areas/workspace/shell";

export type NavItem = {
  id: SectionId;
  to: string;
  label: string;
  icon: LucideIcon;
  // What opening it does, in a few words: its page preview's line.
  hint: string;
  // Path prefixes that belong to this section (nested routes stay active).
  match: string[];
  // The section's sub-pages while `pathname` is open.
  children: (pathname: string) => NavChild[];
};
const areas: AreaShell[] = [
  dataShell,
  ontologyShell,
  dashboardsShell,
  automationsShell,
  workspaceShell,
];
const childrenOf = (id: SectionId) => (pathname: string) =>
  areas.flatMap((a) => {
    const sub = a.subnav?.[id];
    return typeof sub === "function" ? sub(pathname) : sub || [];
  });
const item = (
  id: SectionId,
  to: string,
  label: string,
  icon: LucideIcon,
  hint: string,
  match: string[],
): NavItem => ({
  id,
  to,
  label,
  icon,
  hint,
  match,
  children: childrenOf(id),
});

// Questions about an ontology's database, the main page (/ opens it): with
// Founder in the build, Founder's page, whose answers are the Analyst's;
// else the Analyst's. Each opens the ontology last opened, and picks another
// in its header. It has no link among the sections: New chat (newChat), at
// the sidebar's top, opens it, and its threads show in the sidebar wherever
// a section has no panel (sidebarBlocks). Founder wears the agent's icon,
// as its dock button does.
const ask = FOUNDER
  ? item("ask", "/ask", "Founder", Bot, "Opens a new chat", ["/ask"])
  : item("ask", "/ask", "Analyst", Sparkles, "Opens a new thread", ["/ask"]);
export const primaryNav: NavItem[] = [
  // Tiles of queries over ontologies' loads, pinned ones first.
  item(
    "dashboards",
    "/dashboards",
    "Dashboards",
    LayoutDashboard,
    "Opens your dashboards",
    ["/dashboards"],
  ),
  // Agents: steps Foundry runs for a person when a schedule or an event
  // fires.
  item("automations", "/agents", "Agents", Zap, "Opens your agents", [
    "/agents",
  ]),
  item("ontology", "/ontology", "Ontologies", Shapes, "Opens your ontologies", [
    "/ontology",
  ]),
  // Where the data comes from (a grantee has none).
  item("data", "/data", "Connectors", Cable, "Opens your connectors", [
    "/data",
  ]),
];
// The Explorer has no link of its own: an ontology's row in the Ontologies
// panel opens it. Its pages keep their own section (their own panel, the
// graph's labels or Records' types) and show in the sidebar as Ontologies'.
const explorer = item(
  "explore",
  "/explore",
  "Explorer",
  Waypoints,
  "Opens the graph",
  ["/explore"],
);
const shownAs: Partial<Record<SectionId, SectionId>> = { explore: "ontology" };
/** The sidebar's link for a section: its own, or the one it sits under. */
export const navSection = (id: SectionId | undefined) =>
  (id && shownAs[id]) || id;
// A grantee's sections (a member restricted to what source grants give),
// beside New chat (Founder, read-only, with Founder in the build; else the
// Analyst): the pinned dashboards and the ontologies its grants cover (with
// their Explorer, whose Records read their shared loads; there is no graph
// for it). Agents are people's and Connectors the workspace's: a grantee
// has neither.
export const granteeNav: NavItem[] = primaryNav.filter(
  (n) => n.id === "dashboards" || n.id === "ontology",
);
// While the workspace is onboarding, its one section: the wizard, so Settings
// (where an AI provider is chosen) has a way back.
export const onboardingNav: NavItem[] = [
  item("ontology", "/ontology/new", "Get started", Rocket, "Opens the setup", [
    "/ontology",
  ]),
];
export const secondaryNav: NavItem[] = [
  item(
    "settings",
    "/settings",
    "Settings",
    Settings,
    "Opens workspace settings",
    ["/settings"],
  ),
];
// Every linked section, in the sidebar's order (Ask's is New chat), for the
// command palette and the sidebar's fallback.
export const linkedSections: NavItem[] = [ask, ...primaryNav, ...secondaryNav];
// Every section, linked or not.
export const allSections: NavItem[] = [...linkedSections, explorer];
export const paletteSources: PaletteSource[] = areas.flatMap(
  (a) => a.palette || [],
);
// What the areas give each section, one area per section.
function bySection<T>(
  of: (a: AreaShell) => Partial<Record<SectionId, T>> | undefined,
  what: string,
): Partial<Record<SectionId, T>> {
  const entries = areas.flatMap((a) => Object.entries(of(a) || {}));
  if (new Set(entries.map(([id]) => id)).size !== entries.length)
    throw new Error(`Two areas give one section ${what}`);
  return Object.fromEntries(entries);
}
export const sectionPanels = bySection<SectionPanel>((a) => a.panel, "a panel");
export const sectionSidebars = bySection<SidebarSection>(
  (a) => a.sidebar,
  "sidebar content",
);

// The banner across the top of the app, one area's.
export const ShellBanner = areas.find((a) => a.banner)?.banner;

const under = (pathname: string, prefix: string) =>
  pathname === prefix || pathname.startsWith(prefix + "/");
export function activeSection(pathname: string): SectionId | undefined {
  // / opens Ask (main.tsx): its threads show while it does.
  if (pathname === "/") return "ask";
  return allSections.find((n) => n.match.some((m) => under(pathname, m)))?.id;
}
export function childActive(pathname: string, child: NavChild) {
  const path = child.to.split("?")[0]!;
  return (
    (child.end ? pathname === path : under(pathname, path)) ||
    (child.match || []).some((m) => under(pathname, m))
  );
}

/**
 * What the sidebar's New chat (New thread, without Founder) opens from the
 * page at `pathname` and `search`, and whether that page is open (it is
 * current there). On an ontology's Ask page: a new chat about it, keeping
 * its `?load=` (and Founder's side pane); anywhere else, /ask's, which opens
 * the ontology last opened and keeps the query.
 *
 * @example
 * newChat("/dashboards", ""); // { to: "/ask?new=1", current: false }
 * newChat("/ask/o1", "?chat=t1&load=l1"); // Founder: { to: "/ask/o1?load=l1&new=1", current: false }
 * newChat("/ask/o1", "?new=1"); // { to: "/ask/o1?new=1", current: true }
 */
export function newChat(
  pathname: string,
  search: string,
): { to: string; current: boolean } {
  if (!pathname.startsWith("/ask/"))
    return { to: "/ask?new=1", current: false };
  const params = new URLSearchParams(search),
    load = params.get("load");
  // The Analyst's page has no side pane, and `focus` is a new thread about
  // one entity, not New thread's page.
  const q = FOUNDER
    ? founderParams(params, { new: true })
    : new URLSearchParams(load ? { load, new: "1" } : { new: "1" });
  return {
    to: `${pathname}?${q}`,
    current: FOUNDER
      ? founderView(params).kind === "new"
      : !params.get("thread") && !params.get("focus"),
  };
}

/**
 * What the labelled sidebar shows under the sections on `pathname`, top to
 * bottom, each a block of its own in one region that scrolls: the open
 * section's own content (Agents' list), then Ask's threads. Both only where
 * the section has no panel showing (a panel is the section's sidebar, beside
 * the rail: Ontologies, the Explorer, Connectors, Settings), and each only
 * on the paths its `shows`, given, accepts.
 *
 * @example
 * sidebarBlocks("/ask/o1").map((b) => b.label); // ["Threads"]
 * sidebarBlocks("/agents/a1").map((b) => b.label); // ["Agents", "Threads"]
 * sidebarBlocks("/data"); // []
 */
export function sidebarBlocks(pathname: string): SidebarSection[] {
  const section = activeSection(pathname),
    panel = section && sectionPanels[section];
  if (panel && (!panel.shows || panel.shows(pathname))) return [];
  return [
    section && section !== "ask" ? sectionSidebars[section] : undefined,
    sectionSidebars.ask,
  ].filter((b): b is SidebarSection => !!b && (!b.shows || b.shows(pathname)));
}
