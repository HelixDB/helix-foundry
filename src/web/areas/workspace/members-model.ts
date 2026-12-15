import type { WorkspaceRole as WfeRole } from "../../../shared/wfe";
import type { WorkspaceRole } from "../../ui";

// Who may change whom in Settings › Members (members.tsx), as the API
// decides. Hosted, the WFE's UpdateMemberRole and RemoveWorkspaceMember
// (backend UpsertWorkspaceMember, DeleteWorkspaceMember); in a team build,
// the install's directory (contract/directory.swagger.json):
//
// - owners and admins hold workspace.members.manage; members change nothing;
// - only owners hold workspace.ownership.manage: an admin never gives the
//   owner role, nor changes or removes an owner;
// - the last owner is never moved down or removed;
// - hosted, a member a directory manages (`directoryProvider`) is removed
//   there, and one whose role comes from its groups (`directoryRole`) keeps
//   that role; owners and admins may change or remove themselves (a
//   member, without workspace.members.manage, can't even leave);
// - a team install lets no one change or remove themselves.
//
// The API still refuses what the page can't know: a team install's owners
// named by the install (FAILED_PRECONDITION), and owners on a page of the
// list not loaded yet (`owners` unknown).

export const wfeRoles: Record<WorkspaceRole, WfeRole> = {
  owner: "WORKSPACE_ROLE_OWNER",
  admin: "WORKSPACE_ROLE_ADMIN",
  member: "WORKSPACE_ROLE_MEMBER",
};

/** The roles someone of role `mine` may give: [] when none. */
export function givableRoles(mine: WorkspaceRole): WorkspaceRole[] {
  return mine === "owner"
    ? ["member", "admin", "owner"]
    : mine === "admin"
      ? ["member", "admin"]
      : [];
}

/** The person a row shows, as the actions need them. */
export type Person = {
  role: WorkspaceRole;
  /** The signed-in user. */
  self: boolean;
  /**
   * The directory managing them, by the name the WFE gives it ("Okta", or
   * "your directory"), and whether their role comes from its groups.
   */
  directory?: { by: string; role: boolean };
};

/**
 * What a caller may do to a person: the roles they may be given (theirs
 * among them, so a select shows it; [] when it can't change), whether they
 * may be removed, and why not, when the caller manages people but something
 * here is the API's to refuse. `none` for a caller who manages no one, and
 * for oneself in a team install.
 */
export type MemberActions =
  | { kind: "none" }
  | {
      kind: "manage";
      roles: WorkspaceRole[];
      remove: boolean;
      why?: string;
    };

/**
 * What someone of role `mine` may do to `person`. `owners` is how many
 * owners the workspace has, undefined while the list isn't all loaded;
 * `team` is a team install's rules.
 *
 * @example
 * memberActions("admin", { role: "owner", self: false }, { owners: 2, team: false });
 * // { kind: "manage", roles: [], remove: false, why: "Only an owner changes or removes an owner." }
 * memberActions("admin", { role: "member", self: false }, { owners: 1, team: false });
 * // { kind: "manage", roles: ["member", "admin"], remove: true }
 */
export function memberActions(
  mine: WorkspaceRole,
  person: Person,
  { owners, team }: { owners?: number; team: boolean },
): MemberActions {
  if (mine === "member" || (team && person.self)) return { kind: "none" };
  const owner = person.role === "owner",
    directory = person.directory;
  if (mine === "admin" && owner)
    return {
      kind: "manage",
      roles: [],
      remove: false,
      why: "Only an owner changes or removes an owner.",
    };
  // Only oneself can be the last owner an owner sees.
  if (owner && owners === 1)
    return {
      kind: "manage",
      roles: [],
      remove: false,
      why: "You’re the only owner: make someone else an owner first.",
    };
  if (directory)
    return {
      kind: "manage",
      roles: directory.role ? [] : givableRoles(mine),
      remove: false,
      why: directory.role
        ? `Managed by ${directory.by}: ${groupsOf(directory.by)} set their role, and they’re removed there.`
        : `Managed by ${directory.by}: they’re removed there.`,
    };
  return { kind: "manage", roles: givableRoles(mine), remove: true };
}

/** "your Okta groups", or "your directory's groups": the WFE's words. */
const groupsOf = (by: string) =>
  by === "your directory" ? "your directory’s groups" : `your ${by} groups`;

/** Whether moving from `from` to `to` gives up rights: Admin to Member. */
export const lowers = (from: WorkspaceRole, to: WorkspaceRole) =>
  givableRoles(to).length < givableRoles(from).length;

/** "an admin", "a member", "an owner": a role in a sentence. */
export const aRole = (role: WorkspaceRole) =>
  role === "member" ? "a member" : `an ${role}`;
