import type {
  CreateWorkspaceRequest,
  InviteWorkspaceMemberRequest,
  ListWorkspaceInvitationsResponse,
  ListWorkspaceMembersResponse,
  ListWorkspacesResponse,
  ProjectAccess,
  ResendWorkspaceInvitationResponse,
  UpdateMemberRoleRequest,
  UpdateMemberRoleResponse,
  Workspace,
  WorkspaceInvitation,
  WorkspaceMember,
  WorkspaceRole,
} from "../../src/shared/wfe";
import { fail, id, now, ok, type MockReply, type MockRoute } from "../http";
import { invited } from "../invited";
import { randomToken } from "../tokens";
import {
  LOCAL_TOKEN,
  TEAM_MODE,
  config,
  db,
  displayName,
  isReply,
  membership,
  onReset,
  type Membership,
} from "../state";
import {
  teamInvitations,
  teamInvite,
  teamRemove,
  teamRevoke,
  teamUpdateRole,
} from "./team";

// The caller's workspaces, their members and invitations, as the WFE serves
// them, with the Helix backend's slug and invitation rules.

/**
 * An invitation, as WorkOS keeps it for the WFE: pending until accepted or
 * revoked, and expired once past `expiresAt` (hosted, 7 days after it was
 * sent; a team install's never expire). A team install deletes the ones it
 * revokes and the ones taken at a first sign-in.
 */
export type MockInvitation = {
  id: string;
  workspaceId: string;
  email: string;
  role: WorkspaceRole;
  invitedBy: string;
  createdAt: string;
  updatedAt?: string;
  expiresAt?: string;
  state: "pending" | "accepted" | "revoked";
  // The token its email's link carries to the WFE's /invited (mock/invited.ts).
  token?: string;
};
// Every invitation, newest last.
export const invitations: MockInvitation[] = [];
/** "pending", "accepted", "revoked" or "expired": WorkOS's state now. */
export const stateOf = (i: MockInvitation) =>
  i.state === "pending" && i.expiresAt && Date.parse(i.expiresAt) <= Date.now()
    ? "expired"
    : i.state;
const INVITATION_TTL_MS = 7 * 86_400_000;

// Alan is a plain member of Acme: he can read it but not manage it, and
// queries its databases. `POST /__mock/config {"alanRole":
// "WORKSPACE_ROLE_ADMIN"}` makes him an admin until the next reset, for what
// admins (not owners) see; a role change through the API replaces it.
// `{"memberQueryRead": false}` takes his query access
// away: the WFE then sends his Ask and graph reads as a grantee
// (./access.ts), and refuses his query-read.
//
// Eve is a plain member of Acme without query access, restricted to what
// source grants give her (./access.ts seeds her grant: the General set).
export const MEMBER_EMAIL = "alan@example.com",
  RESTRICTED_EMAIL = "eve@example.com";
const knobs = config as typeof config & {
  alanRole?: WorkspaceRole;
  memberQueryRead?: boolean;
};
onReset(() => {
  invitations.length = 0;
  delete knobs.alanRole;
  delete knobs.memberQueryRead;
  const at = "2026-10-02T09:00:00.000Z";
  db.users.set("usr_alan", {
    id: "usr_alan",
    workosId: "user_01ALAN",
    email: MEMBER_EMAIL,
    firstName: "Alan",
    lastName: "Turing",
    createdAt: at,
  });
  db.memberships.push({
    id: "mem_alan_acme",
    workspaceId: "ws_acme",
    userId: "usr_alan",
    get role(): WorkspaceRole {
      return knobs.alanRole || "WORKSPACE_ROLE_MEMBER";
    },
    createdAt: at,
  });
  const eveAt = "2026-10-03T09:00:00.000Z";
  db.users.set("usr_eve", {
    id: "usr_eve",
    workosId: "user_01EVE",
    email: RESTRICTED_EMAIL,
    firstName: "Eve",
    lastName: "Adler",
    createdAt: eveAt,
  });
  db.memberships.push({
    id: "mem_eve_acme",
    workspaceId: "ws_acme",
    userId: "usr_eve",
    role: "WORKSPACE_ROLE_MEMBER",
    createdAt: eveAt,
  });
});

/** Owners and admins hold workspace.members.manage and workspace.billing.manage. */
export const manages = (m: Membership) =>
  m.role === "WORKSPACE_ROLE_OWNER" || m.role === "WORKSPACE_ROLE_ADMIN";

/**
 * Whether a member may query the workspace's databases: owners and admins,
 * and members unless they hold no query access (Eve; Alan with
 * `memberQueryRead: false`).
 */
export const queryReads = (m: Membership) =>
  manages(m) ||
  (m.userId !== "usr_eve" &&
    !(m.userId === "usr_alan" && knobs.memberQueryRead === false));

const ALL = { mode: "all" },
  NONE = { mode: "none" };
/**
 * A member's effective project policy, as the WFE resolves it: owners and
 * admins reach every project; a member reads them all, writes none, and
 * queries their databases while queryReads says so.
 */
export function projectAccess(m: Membership): ProjectAccess {
  const query = queryReads(m) ? ALL : NONE;
  return manages(m)
    ? { version: "2", read: ALL, write: ALL, queryRead: ALL, queryWrite: ALL }
    : {
        version: "2",
        read: ALL,
        write: NONE,
        queryRead: query,
        queryWrite: NONE,
      };
}
/**
 * The WFE's RawAccess: the member may write a project or query its
 * databases outside Foundry, so grants can't restrict what they read.
 */
export const rawAccess = (m: Membership) => {
  const a = projectAccess(m),
    reaches = (s?: { mode?: string }) => !!s?.mode && s.mode !== "none";
  return reaches(a.write) || reaches(a.queryRead) || reaches(a.queryWrite);
};

export const ROLES = new Set<WorkspaceRole>([
  "WORKSPACE_ROLE_OWNER",
  "WORKSPACE_ROLE_ADMIN",
  "WORKSPACE_ROLE_MEMBER",
]);
export const EMAIL = /^[^\s@]+@[^\s@]+\.[^\s@]+$/;
const OWNER: WorkspaceRole = "WORKSPACE_ROLE_OWNER";

/** Changes a membership's role (a seeded one's may be a getter: replaced). */
export function setRole(m: Membership, role: WorkspaceRole) {
  const i = db.memberships.indexOf(m);
  db.memberships[i] = {
    id: m.id,
    workspaceId: m.workspaceId,
    userId: m.userId,
    role,
    createdAt: m.createdAt,
  };
  return db.memberships[i]!;
}

/**
 * The directory managing a member, if any: ./access.ts, which holds Acme's
 * directory, sets it. (Importing it here would run its module, and its
 * reset, before billing's, which seeds the plan Data's reset needs.)
 */
export const memberDirectory: {
  of: (m: Membership) => { provider: string; roles: boolean } | undefined;
} = { of: () => undefined };

// What else ends with a hosted membership (the backend's
// workspacemember.Remove, whether removed or leaving): Foundry's grants and
// teams of the member (./access.ts; a restriction stays), the connector
// accounts they signed in (./data.ts, member_left) and the automations they
// own (./automations.ts, paused owner_lost_access). Those modules register
// it, as ./access.ts sets memberDirectory.
const memberLeft: ((workspaceId: string, userId: string) => void)[] = [];
/** Registers what runs whenever a member leaves or is removed (hosted). */
export const onMemberLeft = (
  run: (workspaceId: string, userId: string) => void,
) => void memberLeft.push(run);

/** A member as the WFE (or a team install's directory) answers one. */
export function member(m: Membership): WorkspaceMember {
  const user = db.users.get(m.userId)!,
    directory = TEAM_MODE ? undefined : memberDirectory.of(m);
  return {
    // A team install names a member by their user id.
    id: TEAM_MODE ? m.userId : m.id,
    workspaceId: m.workspaceId,
    role: m.role,
    user: {
      id: user.id,
      email: user.email,
      displayName: displayName(user),
      timestamps: { createdAt: user.createdAt, updatedAt: user.createdAt },
    },
    timestamps: { createdAt: m.createdAt, updatedAt: m.createdAt },
    projectAccess: projectAccess(m),
    ...(directory && {
      directoryProvider: directory.provider,
      directoryRole: directory.roles && m.role !== OWNER,
    }),
  };
}

const RESERVED = new Set([
  "access",
  "account",
  "api",
  "auth",
  "billing-success",
  "blog",
  "content",
  "create-workspace",
  "explorer",
  "invitations",
  "invited",
  "login",
  "papi",
  "personal",
  "privacy",
  "terms",
  "visualizer",
]);

function slugProblem(slug: string): string | null {
  if (!slug) return "is required";
  if (slug.length > 64) return "must be at most 64 characters";
  if (RESERVED.has(slug)) return `"${slug}" is reserved`;
  return /^[a-z0-9][a-z0-9_-]*$/.test(slug)
    ? null
    : "must start with a lowercase letter or number and contain only lowercase letters, numbers, hyphens, or underscores";
}

export const workspaceRoutes: MockRoute[] = [
  {
    method: "GET",
    path: "/v1/workspaces",
    handle: ({ query, principal: { user } }) => {
      // Pages of page.size (50 when unset or over 200, as the backend); the
      // token is an offset here, opaque to the app.
      const rawSize = query.get("page.size") || "0",
        rawToken = query.get("page.token") || "0";
      if (!/^\d+$/.test(rawSize) || !/^\d+$/.test(rawToken))
        return fail("INVALID_ARGUMENT", "invalid page");
      const size =
          Number(rawSize) > 0 && Number(rawSize) <= 200 ? Number(rawSize) : 50,
        start = Number(rawToken);
      const mine = new Set(
        db.memberships
          .filter((m) => m.userId === user.id)
          .map((m) => m.workspaceId),
      );
      const all = [...db.workspaces.values()].filter((w) => mine.has(w.id));
      return ok({
        workspaces: all.slice(start, start + size),
        nextPageToken:
          start + size < all.length ? String(start + size) : undefined,
      } satisfies ListWorkspacesResponse);
    },
  },
  {
    method: "POST",
    path: "/v1/workspaces",
    handle: ({ body, principal: { user } }) => {
      if (TEAM_MODE)
        return fail("FAILED_PRECONDITION", "this install has one workspace");
      const req = (body || {}) as Partial<CreateWorkspaceRequest>;
      const slug = (req.slug || "").trim().toLowerCase();
      const problem = slugProblem(slug);
      if (problem) return fail("INVALID_ARGUMENT", `slug: ${problem}`);
      const name = req.displayName?.trim();
      if (req.displayName !== undefined && !name)
        return fail("INVALID_ARGUMENT", "display_name: is required");
      if (!req.region) return fail("INVALID_ARGUMENT", "region is required");
      if (!config.allowedRegions.includes(req.region))
        return fail(
          "INVALID_ARGUMENT",
          `region "${req.region}" is not enabled`,
        );
      if ([...db.workspaces.values()].some((w) => w.slug === slug))
        return fail("ALREADY_EXISTS", `workspace "${slug}" already exists`);
      const at = now();
      const workspace: Workspace = {
        id: id("ws"),
        slug,
        displayName: name || slug,
        region: req.region,
        status: "RESOURCE_STATUS_ACTIVE",
        timestamps: { createdAt: at, updatedAt: at },
      };
      db.workspaces.set(workspace.id, workspace);
      db.memberships.push({
        id: id("mem"),
        workspaceId: workspace.id,
        userId: user.id,
        role: "WORKSPACE_ROLE_OWNER",
        createdAt: at,
      });
      return ok(workspace);
    },
  },
  {
    method: "GET",
    path: "/v1/workspaces/{id}",
    handle: ({ params, principal: { user } }) => {
      const m = membership(params.id!, user.id);
      return isReply(m) ? m : ok(db.workspaces.get(m.workspaceId));
    },
  },
  {
    method: "GET",
    path: "/v1/workspaces/{workspaceId}/members",
    handle: ({ params, query, principal: { user } }) => {
      const m = membership(params.workspaceId!, user.id);
      if (isReply(m)) return m;
      // Pages of page.size (default 50, at most 200), as the backend pages;
      // the token is an offset here, opaque to the app.
      const rawSize = query.get("page.size") || "0",
        rawToken = query.get("page.token") || "0";
      if (!/^\d+$/.test(rawSize) || !/^\d+$/.test(rawToken))
        return fail("INVALID_ARGUMENT", "invalid page");
      const size = Math.min(Number(rawSize) || 50, 200),
        start = Number(rawToken);
      const all = db.memberships.filter((x) => x.workspaceId === m.workspaceId);
      // A team install answers its people whole.
      if (TEAM_MODE)
        return ok({
          members: all.map(member),
          nextPageToken: "",
        } satisfies ListWorkspaceMembersResponse);
      const page = all.slice(start, start + size);
      return ok({
        members: page.map(member),
        nextPageToken:
          start + size < all.length ? String(start + size) : undefined,
      } satisfies ListWorkspaceMembersResponse);
    },
  },
  {
    method: "POST",
    path: "/v1/workspaces/{workspaceId}/members:invite",
    handle: ({ params, body, principal: { user } }) => {
      const m = membership(params.workspaceId!, user.id);
      if (isReply(m)) return m;
      // A team install sends no email: a role given to an email.
      if (TEAM_MODE)
        return teamInvite(
          m,
          (body || {}) as Partial<InviteWorkspaceMemberRequest>,
        );
      if (!manages(m)) return fail("PERMISSION_DENIED", "permission denied");
      const req = (body || {}) as Partial<InviteWorkspaceMemberRequest>;
      const email = (req.email || "").trim().toLowerCase();
      if (!EMAIL.test(email))
        return fail("INVALID_ARGUMENT", "a valid email is required");
      if (!req.role || !ROLES.has(req.role))
        return fail("INVALID_ARGUMENT", "role is required");
      if (
        req.role === "WORKSPACE_ROLE_OWNER" &&
        m.role !== "WORKSPACE_ROLE_OWNER"
      )
        return fail(
          "PERMISSION_DENIED",
          "workspace ownership management permission required",
        );
      const workspaceId = m.workspaceId;
      if (
        db.memberships.some(
          (x) =>
            x.workspaceId === workspaceId &&
            db.users.get(x.userId)?.email === email,
        )
      )
        return fail(
          "ALREADY_EXISTS",
          `${email} is already a member of this workspace`,
        );
      if (
        invitations.some(
          (i) =>
            i.workspaceId === workspaceId &&
            i.email === email &&
            stateOf(i) === "pending",
        )
      )
        return fail(
          "ALREADY_EXISTS",
          `a pending invitation already exists for ${email}`,
        );
      const at = now();
      invitations.push({
        id: id("inv"),
        workspaceId,
        email,
        role: req.role,
        invitedBy: user.id,
        createdAt: at,
        expiresAt: new Date(Date.parse(at) + INVITATION_TTL_MS).toISOString(),
        state: "pending",
        token: randomToken(),
      });
      invited(email);
      return ok({});
    },
  },
  ...memberRoutes(),
];

// ---------------------------------------------------------------- people

// Role changes, removal and pending invitations. Hosted, with the WFE's
// rules (helix-hyperscale backend/server/service/wfe/members.go and backend
// members.go): workspace.members.manage (owners and admins) for each, and
// workspace.ownership.manage (owners) to give or take the owner role,
// remove an owner, or resend or revoke an invitation that gives owner. The
// last owner stays. A member Acme's directory manages (./access.ts) is
// removed there, and keeps the role its groups give with
// `{"directoryRoles": true}`. People may change or remove themselves. In a
// team install (./team.ts), the install's rules; a local build has none.

/** The WFE's authz gate refusing someone without the permission. */
const needs = (permission: string) =>
  fail("PERMISSION_DENIED", `permission ${permission} required`);
const ownership = () =>
  fail(
    "PERMISSION_DENIED",
    "workspace ownership management permission required",
  );
const notTeam = () => fail("FAILED_PRECONDITION", "local mode has one owner");
const LOCAL_MODE = !!LOCAL_TOKEN && !TEAM_MODE;

/** WorkOS's invitation as the WFE answers it. */
const invitationOf = (i: MockInvitation): WorkspaceInvitation => ({
  id: i.id,
  workspaceId: i.workspaceId,
  email: i.email,
  role: i.role,
  expiresAt: i.expiresAt,
  timestamps: { createdAt: i.createdAt, updatedAt: i.updatedAt || i.createdAt },
});

/**
 * The caller (a manager, hosted) and the invitation the path names in their
 * workspace, or the WFE's refusal: invitations of other workspaces are
 * NOT_FOUND, as unknown ones.
 */
function invitationFor(
  params: Record<string, string>,
  userId: string,
): { caller: Membership; invitation: MockInvitation } | MockReply {
  const caller = membership(params.workspaceId!, userId);
  if (isReply(caller)) return caller;
  if (!manages(caller)) return needs("workspace.members.manage");
  const invitation = invitations.find(
    (i) => i.id === params.invitationId && i.workspaceId === caller.workspaceId,
  );
  return invitation
    ? { caller, invitation }
    : fail("NOT_FOUND", "invitation not found");
}

function memberRoutes(): MockRoute[] {
  return [
    {
      method: "PATCH",
      path: "/v1/workspaces/{workspaceId}/members/{userId}",
      handle: ({ params, body, principal: { user } }) => {
        if (LOCAL_MODE) return notTeam();
        const caller = membership(params.workspaceId!, user.id);
        if (isReply(caller)) return caller;
        const req = (body || {}) as Partial<UpdateMemberRoleRequest>;
        if (TEAM_MODE) return teamUpdateRole(caller, params.userId!, req);
        if (!manages(caller)) return needs("workspace.members.manage");
        if (!req.role || req.role === "WORKSPACE_ROLE_UNSPECIFIED")
          return fail("INVALID_ARGUMENT", "role is required");
        if (!ROLES.has(req.role))
          return fail("INVALID_ARGUMENT", "valid role is required");
        const target = db.users.get(params.userId!);
        if (!target) return fail("NOT_FOUND", "user not found");
        if (req.role !== "WORKSPACE_ROLE_MEMBER" && req.projectAccess)
          return fail(
            "INVALID_ARGUMENT",
            "owner and admin project access is derived and cannot be customized",
          );
        const existing = db.memberships.find(
          (x) => x.workspaceId === caller.workspaceId && x.userId === target.id,
        );
        const directory = existing && memberDirectory.of(existing);
        if (
          existing &&
          existing.role !== req.role &&
          existing.role !== OWNER &&
          directory?.roles
        )
          return fail(
            "FAILED_PRECONDITION",
            `${displayName(target)}'s role comes from ${
              directory.provider === "your directory"
                ? "your directory's groups"
                : `your ${directory.provider} groups`
            }; change it there`,
          );
        const changesOwnership = existing
          ? existing.role !== req.role &&
            (existing.role === OWNER || req.role === OWNER)
          : req.role === OWNER;
        if (changesOwnership && caller.role !== OWNER) return ownership();
        if (
          existing?.role === OWNER &&
          req.role !== OWNER &&
          owners(caller) <= 1
        )
          return fail(
            "FAILED_PRECONDITION",
            "cannot demote the last workspace owner",
          );
        // An upsert, as the backend's: a user not in the workspace joins it.
        const joined: Membership = {
          id: id("mem"),
          workspaceId: caller.workspaceId,
          userId: target.id,
          role: req.role,
          createdAt: now(),
        };
        if (!existing) db.memberships.push(joined);
        return ok({
          member: member(existing ? setRole(existing, req.role) : joined),
        } satisfies UpdateMemberRoleResponse);
      },
    },
    {
      method: "DELETE",
      path: "/v1/workspaces/{workspaceId}/members/{userId}",
      handle: ({ params, principal: { user } }) => {
        if (LOCAL_MODE) return notTeam();
        const caller = membership(params.workspaceId!, user.id);
        if (isReply(caller)) return caller;
        if (TEAM_MODE) return teamRemove(caller, params.userId!);
        if (!manages(caller)) return needs("workspace.members.manage");
        const target = db.memberships.find(
          (x) =>
            x.workspaceId === caller.workspaceId && x.userId === params.userId,
        );
        if (!target) return fail("NOT_FOUND", "membership not found");
        const directory = memberDirectory.of(target);
        if (directory) {
          const u = db.users.get(target.userId);
          return fail(
            "FAILED_PRECONDITION",
            `${u ? displayName(u) : "This member"} is managed by ${directory.provider}; unassign them from Helix there`,
          );
        }
        if (target.role === OWNER) {
          if (caller.role !== OWNER) return ownership();
          if (owners(caller) <= 1)
            return fail(
              "FAILED_PRECONDITION",
              "cannot remove the last workspace owner",
            );
        }
        db.memberships.splice(db.memberships.indexOf(target), 1);
        for (const run of memberLeft) run(target.workspaceId, target.userId);
        return ok({});
      },
    },
    {
      method: "GET",
      path: "/v1/workspaces/{workspaceId}/invitations",
      handle: ({ params, query, principal: { user } }) => {
        if (LOCAL_MODE) return notTeam();
        const caller = membership(params.workspaceId!, user.id);
        if (isReply(caller)) return caller;
        if (TEAM_MODE) return teamInvitations(caller);
        if (!manages(caller)) return needs("workspace.members.manage");
        // One WorkOS page (50 by default, at most 100) of every state,
        // answered with its pending ones only, so a page may hold fewer, or
        // none, and still have a next; the token is an offset here.
        const rawSize = query.get("page.size") || "0",
          rawToken = query.get("page.token") || "0";
        if (!/^\d+$/.test(rawSize) || !/^\d+$/.test(rawToken))
          return fail("INVALID_ARGUMENT", "invalid page");
        const size = Math.min(Number(rawSize) || 50, 100),
          start = Number(rawToken);
        const all = invitations.filter(
          (i) => i.workspaceId === caller.workspaceId,
        );
        return ok({
          invitations: all
            .slice(start, start + size)
            .filter((i) => stateOf(i) === "pending")
            .map(invitationOf),
          nextPageToken: start + size < all.length ? String(start + size) : "",
        } satisfies ListWorkspaceInvitationsResponse);
      },
    },
    {
      method: "DELETE",
      path: "/v1/workspaces/{workspaceId}/invitations/{invitationId}",
      handle: ({ params, principal: { user } }) => {
        if (LOCAL_MODE) return notTeam();
        if (TEAM_MODE) {
          const caller = membership(params.workspaceId!, user.id);
          return isReply(caller)
            ? caller
            : teamRevoke(caller, params.invitationId!);
        }
        const found = invitationFor(params, user.id);
        if ("status" in found) return found;
        const { caller, invitation } = found,
          state = stateOf(invitation);
        // Revoking a revoked one again succeeds, so a retry is safe.
        if (state === "revoked") return ok({});
        if (state !== "pending")
          return fail("FAILED_PRECONDITION", `invitation is ${state}`);
        if (invitation.role === OWNER && caller.role !== OWNER)
          return ownership();
        invitation.state = "revoked";
        invitation.updatedAt = now();
        return ok({});
      },
    },
    {
      method: "POST",
      path: "/v1/workspaces/{workspaceId}/invitations/{invitationId}:resend",
      handle: ({ params, principal: { user } }) => {
        // A team or local install sends no email.
        if (LOCAL_TOKEN) return fail("NOT_FOUND", "Not Found");
        const found = invitationFor(params, user.id);
        if ("status" in found) return found;
        const { caller, invitation } = found,
          state = stateOf(invitation);
        if (state !== "pending")
          return fail("FAILED_PRECONDITION", `invitation is ${state}`);
        if (invitation.role === OWNER && caller.role !== OWNER)
          return ownership();
        invitation.updatedAt = now();
        return ok({
          invitation: invitationOf(invitation),
        } satisfies ResendWorkspaceInvitationResponse);
      },
    },
  ];
}

/** How many owners the caller's workspace has. */
const owners = (caller: Membership) =>
  db.memberships.filter(
    (x) => x.workspaceId === caller.workspaceId && x.role === OWNER,
  ).length;
