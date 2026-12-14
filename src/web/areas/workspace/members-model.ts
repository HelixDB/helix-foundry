import type { WorkspaceRole as WfeRole } from "../../../shared/wfe";
import type { WorkspaceRole } from "../../ui";

// Who may change whom in a team install's Members (members-team.tsx), as its
// API decides (contract/directory.swagger.json): owners set any role and
// remove anyone; admins only make people admins or members, and never touch
// an owner; members change nothing; no one changes or removes themselves.
// The API still refuses what the page can't know: an owner the install names
// (FAILED_PRECONDITION) and the last owner.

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

/**
 * What someone of role `mine` may do to a person of role `theirs`: the roles
 * the person may be given (their own among them, so a select shows it) and
 * whether they may be removed. Nothing for oneself (`self`).
 *
 * @example
 * memberActions("admin", "owner", false); // { roles: [], remove: false }
 * memberActions("admin", "member", false); // { roles: ["member", "admin"], remove: true }
 */
export function memberActions(
  mine: WorkspaceRole,
  theirs: WorkspaceRole,
  self: boolean,
): { roles: WorkspaceRole[]; remove: boolean } {
  const none = { roles: [], remove: false };
  if (self || mine === "member") return none;
  if (mine === "admin" && theirs === "owner") return none;
  return { roles: givableRoles(mine), remove: true };
}

/** "an admin", "a member", "an owner": a role in a sentence. */
export const aRole = (role: WorkspaceRole) =>
  role === "member" ? "a member" : `an ${role}`;
