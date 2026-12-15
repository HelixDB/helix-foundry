import type { ReactNode } from "react";
import { useQuery } from "@tanstack/react-query";
import { useLocation } from "react-router-dom";
import { Lock } from "lucide-react";
import { LOCAL } from "../../../shared/deployment";
import { EmptyState, Page } from "../../kit";
import { WorkspaceContext, useWorkspace } from "../../ui";
import { paths } from "../../paths";
import { rolesQuery } from "./roles-api";
import {
  AREAS,
  areaOfPath,
  levelOf,
  matrixOf,
  type AreaKey,
  type Level,
} from "./roles-model";

// What the signed-in user's role may do in each area (Settings › Roles),
// for the shell and the pages: what is Hidden leaves the sidebar, the
// palette and the routes, and what is View offers no change. The API
// refuses the same either way; this only keeps the site from offering what
// it refuses. A local build has one owner, so everything is Edit.

/**
 * The user's level in an area, as a function: Edit for no area (a page of
 * none, as Personal settings), for an owner and in a local build. Until the
 * workspace's levels are read (main.tsx waits for them) they are the
 * defaults.
 */
export function useAreaLevels(): (area: AreaKey | undefined) => Level {
  const { id, role } = useWorkspace(),
    q = useQuery({ ...rolesQuery(id), enabled: !LOCAL && !!id }),
    m = matrixOf(q.data);
  return (area) => (LOCAL || !area ? "edit" : levelOf(m, role, area));
}

/** The user's level in `area` (useAreaLevels). */
export const useAreaAccess = (area: AreaKey | undefined): Level =>
  useAreaLevels()(area);

/**
 * The page in place of one whose area the user's role has Hidden: says so,
 * and who can change it.
 */
export function NoAccess({ area }: { area: AreaKey }) {
  const label = AREAS.find((a) => a.key === area)!.label;
  return (
    <Page width="narrow">
      <h1 className="hf-sr-only">No access</h1>
      <EmptyState
        size="lg"
        icon={Lock}
        title={`You don’t have access to ${label}`}
        text="An owner of this workspace hid it for your role in Settings › Roles. Ask them if you need it."
      />
    </Page>
  );
}

/**
 * In place of a composer whose area (the Analyst, Founder) the user's role
 * has at View: says why there's no asking here.
 */
export function ViewOnly({ area }: { area: AreaKey }) {
  const label = AREAS.find((a) => a.key === area)!.label;
  return (
    <p className="muted" role="note">
      You can read {label} here but not ask: an owner set your role to View in
      Settings › Roles.
    </p>
  );
}

/**
 * `children` (a page, or a section's panel) as the user's level in `area`
 * allows: nothing but NoAccess where it is Hidden (a panel shows nothing),
 * and where it is View, an admin's pages and panels in Ontologies,
 * Connectors and Usage read the role as a member's (they offer members no
 * change), and Settings' pages (but the audit log, whose filters only
 * read) are disabled as a whole. Dashboards and Agents read what the API
 * answers each may do; the Analyst's and Founder's composers ask
 * useAreaAccess themselves.
 */
export function AreaScope({
  area,
  panel,
  audit,
  children,
}: {
  area: AreaKey | undefined;
  // A section's panel: Hidden shows nothing.
  panel?: boolean;
  // Settings › Audit log, which View leaves alone.
  audit?: boolean;
  children: ReactNode;
}) {
  const ws = useWorkspace(),
    level = useAreaAccess(area);
  if (!area || level === "edit") return children;
  if (level === "hidden") return panel ? null : <NoAccess area={area} />;
  if (area === "settings")
    return audit || panel ? (
      children
    ) : (
      <fieldset disabled className="plain-fieldset">
        {children}
      </fieldset>
    );
  if (
    ws.role !== "admin" ||
    !["ontologies", "connectors", "usage"].includes(area)
  )
    return children;
  return (
    <WorkspaceContext.Provider value={{ ...ws, role: "member" }}>
      {children}
    </WorkspaceContext.Provider>
  );
}

/**
 * The workspace's pages as the user's level in the open page's area allows
 * (AreaScope, by areaOfPath): main.tsx's route table sits in it. / is left
 * to the routes, which open the first section the role has where Ask is
 * Hidden.
 */
export function PageScope({ children }: { children: ReactNode }) {
  const { pathname } = useLocation();
  return (
    <AreaScope
      area={pathname === "/" ? undefined : areaOfPath(pathname)}
      audit={pathname === paths.settings("audit")}
    >
      {children}
    </AreaScope>
  );
}
