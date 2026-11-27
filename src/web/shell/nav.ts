import {
  Bot,
  Cable,
  LayoutDashboard,
  Rocket,
  Scale,
  Settings,
  Shapes,
  Sparkles,
  Waypoints,
  Zap,
  type LucideIcon,
} from "lucide-react";
import { FOUNDER } from "../../shared/deployment";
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
import { decisionsShell } from "../areas/decisions/shell";
import { ontologyShell } from "../areas/ontology/shell";
import { workspaceShell } from "../areas/workspace/shell";

export type NavItem = {
  id: SectionId;
  to: string;
  label: string;
  icon: LucideIcon;
  // Path prefixes that belong to this section (nested routes stay active).
  match: string[];
  // The section's sub-pages while `pathname` is open.
  children: (pathname: string) => NavChild[];
};
const areas: AreaShell[] = [
  dataShell,
  ontologyShell,
  decisionsShell,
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
  match: string[],
): NavItem => ({ id, to, label, icon, match, children: childrenOf(id) });

// Questions about an ontology's database, the main page (/ opens it): with
// Founder in the build, Founder's page, whose answers are the Analyst's;
// else the Analyst's. Each opens the ontology last opened, and picks another
// in its header. Founder wears the agent's icon, as its dock button does.
const ask = (label: string, icon: LucideIcon) =>
  item("ask", "/ask", label, icon, ["/ask"]);
export const primaryNav: NavItem[] = [
  FOUNDER ? ask("Founder", Bot) : ask("Analyst", Sparkles),
  // What an ontology's findings runs published: insights, changes, decisions
  // and leads, each with its proof.
  item("decisions", "/decisions", "Decisions", Scale, ["/decisions"]),
  // Tiles of queries over ontologies' loads, pinned ones first.
  item("dashboards", "/dashboards", "Dashboards", LayoutDashboard, [
    "/dashboards",
  ]),
  // Steps Foundry runs for a person when a schedule or an event fires.
  item("automations", "/workflows", "Workflows", Zap, ["/workflows"]),
  item("ontology", "/ontology", "Ontologies", Shapes, ["/ontology"]),
];
// The sections at the sidebar's foot, above Feedback: where the data comes
// from, set up once and then mostly left (a grantee and an onboarding
// workspace have none).
export const footNav: NavItem[] = [
  item("data", "/data", "Connectors", Cable, ["/data"]),
];
// The Explorer has no link of its own: an ontology's row in the Ontologies
// panel opens it. Its pages keep their own section (their own panel, the
// graph's labels or Records' types) and show in the sidebar as Ontologies'.
const explorer = item("explore", "/explore", "Explorer", Waypoints, [
  "/explore",
]);
const shownAs: Partial<Record<SectionId, SectionId>> = { explore: "ontology" };
/** The sidebar's link for a section: its own, or the one it sits under. */
export const navSection = (id: SectionId | undefined) =>
  (id && shownAs[id]) || id;
// A grantee's sections (a member restricted to what source grants give):
// Ask (Founder, read-only, with Founder in the build; else the Analyst), the
// decisions found in what its grants cover, the pinned dashboards and the
// ontologies its grants cover (with their
// Explorer, whose Records read their shared loads; there is no graph for
// it). Workflows are people's: a grantee has none.
export const granteeNav: NavItem[] = primaryNav.filter(
  (n) =>
    n.id === "ask" ||
    n.id === "decisions" ||
    n.id === "dashboards" ||
    n.id === "ontology",
);
// While the workspace is onboarding, its one section: the wizard, so Settings
// (where an AI provider is chosen) has a way back.
export const onboardingNav: NavItem[] = [
  item("ontology", "/ontology/new", "Get started", Rocket, ["/ontology"]),
];
export const secondaryNav: NavItem[] = [
  item("settings", "/settings", "Settings", Settings, ["/settings"]),
];
// Every linked section, in the sidebar's order.
export const linkedSections: NavItem[] = [
  ...primaryNav,
  ...footNav,
  ...secondaryNav,
];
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
