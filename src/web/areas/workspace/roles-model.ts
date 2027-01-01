import { FOUNDER } from "../../../shared/deployment";
import type {
  FoundryArea,
  FoundryAreaLevel,
  FoundryRole,
  FoundryRolePermissions,
  SetFoundryRolePermissionsRequest,
} from "../../../shared/wfe";
import type { SectionId } from "../../shell/types";
import type { WorkspaceRole } from "../../ui";

// Settings › Roles (pure, in test:coverage): what a workspace's admins and
// members may do in each area, as its owners set it. Owners may do
// everything. Each area is Hidden (not in the sidebar, the palette or its
// routes, and the API refuses its reads and writes), View (the API refuses
// its changes, and the site offers none) or Edit (as before Roles). A level
// is never above its role's default, which is what the role could do before
// Roles (backend/workspace/access/roles.go, contract/role-uses.json): a workspace
// that set nothing works as it always did.

export type AreaKey =
  | "analyst"
  | "founder"
  | "dashboards"
  | "agents"
  | "ontologies"
  | "connectors"
  | "usage"
  | "settings";
export type Level = "hidden" | "view" | "edit";
/** The roles an owner sets: owners are fixed at Edit everywhere. */
export type ConfigRole = "admin" | "member";
/** Every configurable role's level in every area. */
export type Matrix = Record<ConfigRole, Record<AreaKey, Level>>;

/** The areas, in the Roles page's order, with what each holds. */
export const AREAS: readonly {
  key: AreaKey;
  label: string;
  covers: string;
  proto: FoundryArea;
}[] = [
  {
    key: "analyst",
    label: "Analyst",
    covers: "Asking questions of a load",
    proto: "FOUNDRY_AREA_ANALYST",
  },
  {
    key: "founder",
    label: "Founder",
    covers: "Chats with Founder",
    proto: "FOUNDRY_AREA_FOUNDER",
  },
  {
    key: "dashboards",
    label: "Dashboards",
    covers: "Dashboards and their tiles",
    proto: "FOUNDRY_AREA_DASHBOARDS",
  },
  {
    key: "agents",
    label: "Agents",
    covers: "Agents that run on a schedule or an event",
    proto: "FOUNDRY_AREA_AGENTS",
  },
  {
    key: "ontologies",
    label: "Ontologies",
    covers: "Ontologies, versions, loads, reviews and the Explorer",
    proto: "FOUNDRY_AREA_ONTOLOGIES",
  },
  {
    key: "connectors",
    label: "Connectors",
    covers: "Connections, documents and API sources",
    proto: "FOUNDRY_AREA_CONNECTORS",
  },
  {
    key: "usage",
    label: "Usage & Observability",
    covers: "Use cases, AI usage and activity",
    proto: "FOUNDRY_AREA_USAGE",
  },
  {
    key: "settings",
    label: "Settings",
    covers: "Workspace settings, AI models, billing and the audit log",
    proto: "FOUNDRY_AREA_SETTINGS",
  },
];

export const LEVELS: readonly {
  key: Level;
  label: string;
  proto: FoundryAreaLevel;
}[] = [
  { key: "hidden", label: "Hidden", proto: "FOUNDRY_AREA_LEVEL_HIDDEN" },
  { key: "view", label: "View", proto: "FOUNDRY_AREA_LEVEL_VIEW" },
  { key: "edit", label: "Edit", proto: "FOUNDRY_AREA_LEVEL_EDIT" },
];

export const ROLES: readonly {
  key: ConfigRole;
  label: string;
  proto: FoundryRole;
}[] = [
  { key: "admin", label: "Admin", proto: "FOUNDRY_ROLE_ADMIN" },
  { key: "member", label: "Member", proto: "FOUNDRY_ROLE_MEMBER" },
];

const rank: Record<Level, number> = { hidden: 0, view: 1, edit: 2 };

/**
 * What each role could do before Roles, the most a level may be: admins
 * change everything a Foundry route lets them; members read the workspace's
 * ontologies, connectors, usage and settings, and use the Analyst, Founder,
 * dashboards and agents as their own.
 */
export const DEFAULTS: Matrix = {
  admin: {
    analyst: "edit",
    founder: "edit",
    dashboards: "edit",
    agents: "edit",
    ontologies: "edit",
    connectors: "edit",
    usage: "edit",
    settings: "edit",
  },
  member: {
    analyst: "edit",
    founder: "edit",
    dashboards: "edit",
    agents: "edit",
    ontologies: "view",
    connectors: "view",
    usage: "view",
    settings: "view",
  },
};

/**
 * The levels `role` may have in `area`: none above its default.
 *
 * @example
 * choices("member", "connectors"); // ["hidden", "view"]
 */
export const choices = (role: ConfigRole, area: AreaKey): Level[] =>
  LEVELS.map((l) => l.key).filter((l) => rank[l] <= rank[DEFAULTS[role][area]]);

const byProto = <K extends string, P extends string>(
  list: readonly { key: K; proto: P }[],
  proto: string | undefined,
) => list.find((x) => x.proto === proto)?.key;

/**
 * The workspace's levels as the API answers them, read without trust: a
 * cell it leaves out, or names a value this release doesn't know, or puts
 * above its default, is the default (the API refuses what it refuses
 * either way).
 *
 * @example
 * matrixOf(undefined).member.connectors; // "view"
 * matrixOf({ permissions: [{ role: "FOUNDRY_ROLE_MEMBER",
 *   area: "FOUNDRY_AREA_DASHBOARDS", level: "FOUNDRY_AREA_LEVEL_VIEW" }] })
 *   .member.dashboards; // "view"
 */
export function matrixOf(p: FoundryRolePermissions | undefined): Matrix {
  const out: Matrix = {
    admin: { ...DEFAULTS.admin },
    member: { ...DEFAULTS.member },
  };
  for (const c of p?.permissions || []) {
    const role = byProto(ROLES, c.role),
      area = byProto(AREAS, c.area),
      level = byProto(LEVELS, c.level);
    if (role && area && level && choices(role, area).includes(level))
      out[role][area] = level;
  }
  return out;
}

/**
 * A workspace role's level in `area`: an owner's is always Edit.
 *
 * @example
 * levelOf(DEFAULTS, "owner", "settings"); // "edit"
 * levelOf(DEFAULTS, "member", "settings"); // "view"
 */
export const levelOf = (
  m: Matrix,
  role: WorkspaceRole,
  area: AreaKey,
): Level => (role === "owner" ? "edit" : m[role][area]);

/**
 * The PUT that stores `m`: only the cells that aren't their default, so
 * Reset to defaults sends none.
 */
export function toRequest(m: Matrix): SetFoundryRolePermissionsRequest {
  return {
    permissions: ROLES.flatMap((r) =>
      AREAS.filter((a) => m[r.key][a.key] !== DEFAULTS[r.key][a.key]).map(
        (a) => ({
          role: r.proto,
          area: a.proto,
          level: LEVELS.find((l) => l.key === m[r.key][a.key])!.proto,
        }),
      ),
    ),
  };
}

/**
 * What saving `after` over `before` changes, one line per cell, for the
 * confirm dialog.
 *
 * @example
 * changes(DEFAULTS, { ...DEFAULTS, member: { ...DEFAULTS.member, dashboards: "view" } });
 * // ["Members: Dashboards from Edit to View"]
 */
export function changes(before: Matrix, after: Matrix): string[] {
  const label = (l: Level) => LEVELS.find((x) => x.key === l)!.label;
  return ROLES.flatMap((r) =>
    AREAS.filter((a) => before[r.key][a.key] !== after[r.key][a.key]).map(
      (a) =>
        `${r.label}s: ${a.label} from ${label(before[r.key][a.key])} to ${label(after[r.key][a.key])}`,
    ),
  );
}

/** Whether every cell of `m` is its default. */
export const isDefault = (m: Matrix) => changes(DEFAULTS, m).length === 0;

/**
 * How a page or a section's panel of `area` shows to `role` at `level`
 * (AreaScope): as it is at Edit, and at a level that is the role's default
 * (a member's View: the pages offer members no change already, and keep
 * their reads, such as Show more and Retry); nothing (a panel) or "no
 * access" (a page) at Hidden; and at a View below the default, an admin's
 * Ontologies, Connectors and Usage pages and panels as a member's, and
 * Settings' pages (not the audit log, whose filters only read, nor its
 * panel) read-only as a whole. The Analyst's and Founder's own actions,
 * Dashboards' and Agents' ask their level themselves.
 *
 * @example
 * scopeOf("member", "settings", "view"); // "as-is": a member's default
 * scopeOf("admin", "settings", "view"); // "read-only"
 * scopeOf("admin", "connectors", "view"); // "as-member"
 */
export function scopeOf(
  role: WorkspaceRole,
  area: AreaKey | undefined,
  level: Level,
  at: { panel?: boolean; audit?: boolean } = {},
): "as-is" | "none" | "no-access" | "read-only" | "as-member" {
  if (!area || level === "edit") return "as-is";
  if (level === "hidden") return at.panel ? "none" : "no-access";
  if (role === "owner" || level === DEFAULTS[role][area]) return "as-is";
  if (area === "settings") return at.audit || at.panel ? "as-is" : "read-only";
  return role === "admin" &&
    (area === "ontologies" || area === "connectors" || area === "usage")
    ? "as-member"
    : "as-is";
}

/**
 * The area a page belongs to, or undefined for one that belongs to none
 * (Personal settings, Slack's link pages, sign-in callbacks): its level
 * decides whether the page shows. / and /ask are Founder's in a build with
 * Founder, else the Analyst's; an ontology's use cases and Settings' Usage
 * and Observability are Usage's; Founder in Slack (/data/slack) and Gmail
 * (/data/gmail) are a person's own.
 *
 * @example
 * areaOfPath("/ontology/o1/usage"); // "usage"
 * areaOfPath("/ontology/o1"); // "ontologies"
 * areaOfPath("/settings/appearance"); // undefined
 */
export function areaOfPath(pathname: string): AreaKey | undefined {
  const [first = "", second, third] = pathname.split("/").filter(Boolean);
  switch (first) {
    case "":
    case "ask":
      return FOUNDER ? "founder" : "analyst";
    case "dashboards":
      return "dashboards";
    case "agents":
      return "agents";
    case "ontology":
      return third === "usage" || third === "workflows"
        ? "usage"
        : "ontologies";
    case "explore":
      return "ontologies";
    case "data":
      return second === "slack" || second === "gmail"
        ? undefined
        : "connectors";
    case "settings":
      if (second === "usage" || second === "observability") return "usage";
      return second === "appearance" ||
        second === "threads" ||
        second === "slack"
        ? undefined
        : "settings";
  }
  return undefined;
}

/**
 * The area a sidebar section opens: Ask's is Founder's or the Analyst's,
 * the Explorer's Ontologies'.
 */
export const areaOfSection = (id: SectionId): AreaKey => SECTION_AREAS[id];
const SECTION_AREAS: Record<SectionId, AreaKey> = {
  ask: FOUNDER ? "founder" : "analyst",
  dashboards: "dashboards",
  automations: "agents",
  ontology: "ontologies",
  explore: "ontologies",
  data: "connectors",
  settings: "settings",
};

/** The area of each command palette source (shell/types.ts PaletteSource). */
export const PALETTE_AREAS: Record<string, AreaKey> = {
  dashboards: "dashboards",
  automations: "agents",
  ontologies: "ontologies",
  "connector-pages": "connectors",
  connections: "connectors",
  tables: "connectors",
  documents: "connectors",
  settings: "settings",
};
