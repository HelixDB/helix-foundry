import type { ComponentType } from "react";
import type { LucideIcon } from "lucide-react";

// Sidebar sections, in shell/nav.ts.
export type SectionId =
  | "data"
  | "ontology"
  | "explore"
  | "ask"
  | "dashboards"
  | "automations"
  | "settings";

// A sub-page shown under its section in the sidebar while the section is active.
export type NavChild = {
  to: string;
  label: string;
  // Path prefixes that mark this child active; defaults to [to].
  match?: string[];
  // Match `to` exactly instead of as a prefix.
  end?: boolean;
};

// One result in the command palette.
export type PaletteItem = {
  id: string;
  title: string;
  subtitle?: string;
  // Also searched, never shown.
  description?: string;
  href: string;
};

// One group of command palette results. `load` runs inside the shell when
// the palette opens (cached for 30 s): keep it to one WFE list call.
export type PaletteSource = {
  id: string;
  // Group heading, e.g. "Connections".
  label: string;
  icon: LucideIcon;
  load: (workspaceId: string) => Promise<PaletteItem[]>;
};

// What a section's panel renders itself: links call `onNavigate`, set in the
// phone's drawer, as it closes the drawer even when a link changes only the
// query string. Lazy (React.lazy) to keep the area's code out of the shell's
// bundle.
type PanelComponent = ComponentType<{ onNavigate?: () => void }>;

// A section's own panel. While its section is open, the sidebar is a rail of
// section icons and the panel is the section's sidebar beside it, as wide as
// the sidebar (on a phone, the drawer shows it beside the rail), as an
// <aside> named by `label`: a head with Back (to where the reader was before
// the section) and `title`, then the panel, scrolling on its own.
// - "component": the shell renders `component` outside the page's routes,
//   so it reads what it shows from the URL and the query cache.
// - "page": the open page fills it with what only the page knows (state of
//   its own), through <PanelContent> (shell/context.ts), which portals into
//   the panel while it shows and names it; `fallback`, a component as
//   above, shows while no page does (loading, or a page with nothing there).
// `actions`, a component as above, sits at the head's end (the Ontologies
// panel's New ontology). `shows`, given, keeps it to the paths it accepts
// (the Ontologies panel, off the sample's tour, which runs as a page of its
// own).
export type SectionPanel = (
  | { kind: "component"; label: string; component: PanelComponent }
  | { kind: "page"; label: string; fallback: PanelComponent }
) & {
  title: string;
  actions?: PanelComponent;
  shows?: (pathname: string) => boolean;
};

// What a section shows in the sidebar itself, under the sections, while it
// is open and has no panel showing (Agents' list), above Ask's threads,
// which show on every such section (sidebarBlocks in nav.ts): `component`,
// rendered outside the page's routes as a "component" panel is, in a block
// named by `label`, the blocks one region that fills the rest of the
// sidebar and scrolls on its own. `shows`, given, keeps it to the paths it
// accepts.
export type SidebarSection = {
  label: string;
  component: PanelComponent;
  shows?: (pathname: string) => boolean;
};

// What each area contributes to the shell: sidebar children per section (an
// area may fill several sections), fixed or from the page's path (the pages
// of one ontology), a section's panel or what it shows in the sidebar, the
// banner across the top (one area's), and palette groups.
export type AreaShell = {
  subnav?: Partial<
    Record<SectionId, NavChild[] | ((pathname: string) => NavChild[])>
  >;
  panel?: Partial<Record<SectionId, SectionPanel>>;
  sidebar?: Partial<Record<SectionId, SidebarSection>>;
  // Above the sidebar and the page. Lazy, rendered outside the page's routes
  // as a "component" panel is, it decides from the URL and the query cache,
  // and renders one <div className="hf-banner"> or nothing: shell.css takes
  // that div's height (--hf-shell-top) off whatever is placed against the
  // viewport.
  banner?: ComponentType;
  palette?: PaletteSource[];
};
