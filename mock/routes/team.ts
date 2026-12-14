import { createHash, randomBytes } from "node:crypto";
import type { IncomingMessage, ServerResponse } from "node:http";
import type {
  InviteWorkspaceMemberRequest,
  ListWorkspaceInvitationsResponse,
  UpdateMemberRoleRequest,
  WorkspaceMember,
  WorkspaceRole,
} from "../../src/shared/wfe";
import {
  fail,
  id,
  now,
  ok,
  type MockReply,
  type MockRoute,
  type Principal,
} from "../http";
import { escape, page, send } from "../pages";
import {
  LOCAL_TOKEN,
  TEAM_MODE,
  config,
  db,
  displayName,
  isReply,
  membership,
  onReset,
  SEED_EMAIL,
  type Membership,
  type MockUser,
} from "../state";
import { invitations, manages, projectAccess } from "./workspaces";

// A team install's sign-in and people (MOCK_TEAM, mock/state.ts), with the
// install's rules (the team build's contract: /v1/team/* and the directory's
// member routes):
//
// - POST /v1/team/sign-in:start, :finish and /v1/team/sign-out take the
//   site token alone. Start answers the mock identity provider's page,
//   /mock/oidc/authorize, which signs anyone in by the email and name typed
//   (Cancel comes back with ?error=access_denied); finish checks the code,
//   the redirect URI, the nonce and the PKCE verifier, then answers a
//   session (hxs_…) of 7 days.
// - An address containing "unverified" has no verified email (403
//   not_allowed); `teamAllowedDomains` (["example.com"]) lets only those
//   domains in; a removed person is refused until invited again or an
//   owner email; `teamNotConfigured: true` answers 412 not_configured, as an
//   install still waiting for its client secret, and `teamProviderDown: true`
//   502 provider_unavailable, its identity provider's settings unreadable;
//   a 403's message is for people, as the install's are.
// - `teamOwnerEmails` (Ada's by default) are owners at every sign-in and
//   can't be moved down or removed; a first sign-in otherwise takes the role
//   an invitation gave its email, else member.
// - Members: owners give any role, admins only admin or member and never to
//   or from an owner, no one changes or removes themselves, and the last
//   owner stays. An invitation is a role given to an email, sent nowhere;
//   inviting someone already in changes their role.

type Knobs = {
  teamNotConfigured?: boolean;
  // The identity provider's discovery document can't be read (502).
  teamProviderDown?: boolean;
  teamAllowedDomains?: string[];
  teamOwnerEmails?: string[];
};
const knobs = config as typeof config & Knobs;

const ISSUER = "mock-oidc";
const SESSION_MS = 7 * 86_400_000,
  CODE_TTL_MS = 10 * 60_000;
// The install's one workspace: Acme, or a fresh install's ("freshInstall").
const workspace = () => [...db.workspaces.keys()][0] ?? "";

type Started = {
  redirectUri: string;
  nonce: string;
  challenge: string;
  at: number;
};
type Code = Started & { email: string; name: string; state: string };

const state = {
  started: new Map<string, Started>(),
  codes: new Map<string, Code>(),
  // Token → session.
  sessions: new Map<string, { userId: string; expiresAt: number }>(),
  // Users removed from the install, who sign in again only when invited.
  removed: new Set<string>(),
};

onReset(() => {
  state.started.clear();
  state.codes.clear();
  state.sessions.clear();
  state.removed.clear();
  delete knobs.teamNotConfigured;
  delete knobs.teamProviderDown;
  delete knobs.teamAllowedDomains;
  delete knobs.teamOwnerEmails;
});

const ownerEmails = () =>
  (knobs.teamOwnerEmails || [SEED_EMAIL]).map((e) => e.toLowerCase());
const isOwnerEmail = (email: string) =>
  ownerEmails().includes(email.toLowerCase());

/** The caller a session token names, or null: the site token names no one. */
export function teamPrincipal(token: string): Principal | null {
  const session = state.sessions.get(token);
  if (!session || session.expiresAt <= Date.now()) return null;
  const user = db.users.get(session.userId);
  return user ? { user, sessionId: token.slice(0, 12) } : null;
}

function json(res: ServerResponse, status: number, body?: unknown) {
  res.writeHead(status, {
    "Content-Type": "application/json",
    "Cache-Control": "no-store",
  });
  res.end(body === undefined ? "" : JSON.stringify(body));
}
const refuse = (
  res: ServerResponse,
  status: number,
  code: string,
  message: string,
): true => {
  json(res, status, { code, message });
  return true;
};

const S256 = (verifier: string) =>
  createHash("sha256").update(verifier).digest("base64url");
const RANDOM = /^[A-Za-z0-9_-]{43}$/;

/** The role a person signing in gets, or why they can't. */
function signIn(email: string, name: string): MockUser | string {
  const lower = email.trim().toLowerCase();
  if (!lower.includes("@") || lower.includes("unverified"))
    return "Your company's sign-in gave no verified email.";
  const domain = lower.split("@").pop()!;
  const allowed = knobs.teamAllowedDomains || [];
  if (allowed.length && !allowed.includes(domain))
    return `${domain} addresses can't sign in to this Foundry.`;
  let user = [...db.users.values()].find((u) => u.email === lower);
  const invited = invitations.find(
    (i) => i.workspaceId === workspace() && i.email === lower,
  );
  if (user && state.removed.has(user.id) && !invited && !isOwnerEmail(lower))
    return "You were removed from this Foundry. Ask an owner or admin to add you again.";
  if (!user) {
    const [first, ...rest] = (name.trim() || lower.split("@")[0]!).split(/\s+/);
    user = {
      id: id("usr"),
      workosId: `${ISSUER}:${lower}`,
      email: lower,
      firstName: first || "",
      lastName: rest.join(" "),
      createdAt: now(),
    };
    db.users.set(user.id, user);
  }
  state.removed.delete(user.id);
  const role: WorkspaceRole = isOwnerEmail(lower)
    ? "WORKSPACE_ROLE_OWNER"
    : invited?.role || "WORKSPACE_ROLE_MEMBER";
  const m = db.memberships.find(
    (x) => x.workspaceId === workspace() && x.userId === user!.id,
  );
  if (!m)
    db.memberships.push({
      id: id("mem"),
      workspaceId: workspace(),
      userId: user.id,
      role,
      createdAt: now(),
    });
  else if (isOwnerEmail(lower) || invited) setRole(m, role);
  if (invited) invitations.splice(invitations.indexOf(invited), 1);
  return user;
}

/** Changes a membership's role (a seeded one's may be a getter: replaced). */
function setRole(m: Membership, role: WorkspaceRole) {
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
 * The install's sign-in endpoints and its identity provider's page; true
 * when it answered.
 */
export function handleTeam(
  req: IncomingMessage,
  res: ServerResponse,
  url: URL,
  raw: string,
): boolean {
  if (!TEAM_MODE) return false;
  if (url.pathname === "/mock/oidc/authorize") {
    authorizePage(req, res, url, raw);
    return true;
  }
  if (!url.pathname.startsWith("/v1/team/")) return false;
  if (req.method !== "POST") {
    refuse(res, 405, "method_not_allowed", "POST only");
    return true;
  }
  if (req.headers.authorization !== `Bearer ${LOCAL_TOKEN}`) {
    refuse(res, 401, "unauthenticated", "the site token is required");
    return true;
  }
  let body: Record<string, unknown> = {};
  try {
    body = raw ? JSON.parse(raw) : {};
  } catch {
    refuse(res, 400, "invalid_request", "invalid JSON");
    return true;
  }
  const str = (k: string) =>
    typeof body[k] === "string" ? (body[k] as string) : "";
  switch (url.pathname) {
    case "/v1/team/sign-in:start": {
      if (knobs.teamProviderDown)
        return refuse(
          res,
          502,
          "provider_unavailable",
          "the identity provider's discovery document can't be read",
        );
      if (knobs.teamNotConfigured)
        return refuse(
          res,
          412,
          "not_configured",
          "put the OIDC client secret in foundry/acme/oidc-client-secret",
        );
      const redirectUri = str("redirectUri"),
        s = str("state"),
        nonce = str("nonce"),
        challenge = str("codeChallenge");
      if (
        !redirectUri.endsWith("/login/callback") ||
        ![s, nonce, challenge].every((v) => RANDOM.test(v))
      )
        return refuse(res, 400, "invalid_request", "invalid sign-in");
      state.started.set(s, { redirectUri, nonce, challenge, at: Date.now() });
      const to = new URL("/mock/oidc/authorize", process.env.MOCK_ORIGIN);
      to.searchParams.set("state", s);
      json(res, 200, { authorizationUrl: to.toString() });
      return true;
    }
    case "/v1/team/sign-in:finish": {
      if (knobs.teamNotConfigured)
        return refuse(res, 412, "not_configured", "not configured");
      const code = state.codes.get(str("code"));
      if (code) state.codes.delete(str("code"));
      if (
        !code ||
        Date.now() - code.at > CODE_TTL_MS ||
        code.redirectUri !== str("redirectUri") ||
        code.nonce !== str("nonce") ||
        S256(str("codeVerifier")) !== code.challenge
      )
        return refuse(res, 401, "exchange_failed", "the code didn't verify");
      const user = signIn(code.email, code.name);
      if (typeof user === "string")
        return refuse(res, 403, "not_allowed", user);
      const token = `hxs_${randomBytes(32).toString("base64url")}`,
        expiresAt = Date.now() + SESSION_MS;
      state.sessions.set(token, { userId: user.id, expiresAt });
      json(res, 200, {
        sessionToken: token,
        expiresAt: new Date(expiresAt).toISOString(),
        user: {
          id: user.id,
          email: user.email,
          displayName: displayName(user),
        },
      });
      return true;
    }
    case "/v1/team/sign-out": {
      const token = req.headers["x-foundry-session"];
      if (typeof token === "string") state.sessions.delete(token);
      json(res, 204);
      return true;
    }
  }
  refuse(res, 404, "not_found", "Not Found");
  return true;
}

/** The mock identity provider: signs anyone in by the email typed. */
function authorizePage(
  req: IncomingMessage,
  res: ServerResponse,
  url: URL,
  raw: string,
) {
  const expired = () =>
    send(res, 404, page("Acme SSO", "<h1>This sign-in has expired</h1>"));
  if (req.method === "GET") {
    const s = url.searchParams.get("state") || "";
    if (!state.started.has(s)) return expired();
    return send(
      res,
      200,
      page(
        "Acme SSO",
        `<h1>Acme SSO</h1><p>Mock identity provider. Sign in to Helix Foundry as anyone.</p>
<form method="post" action="/mock/oidc/authorize"><input type="hidden" name="state" value="${escape(s)}">
<label>Email<input name="email" type="email" value="${escape(SEED_EMAIL)}" required></label>
<label>Name<input name="name" value=""></label>
<button type="submit" name="choice" value="sign-in">Sign in</button><button type="submit" class="secondary" name="choice" value="cancel">Cancel</button></form>`,
      ),
    );
  }
  const form = new URLSearchParams(raw),
    s = form.get("state") || "",
    started = state.started.get(s);
  if (!started) return expired();
  state.started.delete(s);
  const back = new URL(started.redirectUri);
  if (form.get("choice") === "sign-in") {
    const code = randomBytes(16).toString("hex");
    state.codes.set(code, {
      ...started,
      at: Date.now(),
      state: s,
      email: form.get("email") || "",
      name: form.get("name") || "",
    });
    back.searchParams.set("code", code);
  } else back.searchParams.set("error", "access_denied");
  back.searchParams.set("state", s);
  res.writeHead(303, { Location: back.toString() });
  res.end();
}

// ---------------------------------------------------------------- people

const ROLES = new Set<WorkspaceRole>([
  "WORKSPACE_ROLE_OWNER",
  "WORKSPACE_ROLE_ADMIN",
  "WORKSPACE_ROLE_MEMBER",
]);
const EMAIL = /^[^\s@]+@[^\s@]+\.[^\s@]+$/;
const OWNER: WorkspaceRole = "WORKSPACE_ROLE_OWNER";

function member(m: Membership): WorkspaceMember {
  const user = db.users.get(m.userId)!;
  return {
    // The install names a member by their user id.
    id: m.userId,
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
  };
}

/** A local or hosted API answers the team's people routes so. */
const notTeam = () => fail("FAILED_PRECONDITION", "local mode has one owner");

/**
 * Whether `caller` may move `target` to `role` (undefined: remove them),
 * as the install decides; the refusal when not.
 */
function mayChange(
  caller: Membership,
  target: Membership,
  role?: WorkspaceRole,
): MockReply | null {
  if (!manages(caller)) return fail("PERMISSION_DENIED", "permission denied");
  if (caller.userId === target.userId)
    return fail(
      "FAILED_PRECONDITION",
      role ? "you can't change your own role" : "you can't remove yourself",
    );
  const email = db.users.get(target.userId)?.email || "";
  if (caller.role !== OWNER && (target.role === OWNER || role === OWNER))
    return fail(
      "PERMISSION_DENIED",
      "workspace ownership management permission required",
    );
  if (target.role === OWNER && role !== OWNER) {
    if (isOwnerEmail(email))
      return fail(
        "FAILED_PRECONDITION",
        `${email} is an owner set by the install`,
      );
    const owners = db.memberships.filter(
      (x) => x.workspaceId === target.workspaceId && x.role === OWNER,
    );
    if (owners.length <= 1)
      return fail("FAILED_PRECONDITION", "the workspace needs an owner");
  }
  return null;
}

/** An admin changing or revoking an invitation that gives owner, refused. */
const ownerInvitation = () =>
  fail(
    "PERMISSION_DENIED",
    "only an owner can change or revoke an owner's invitation",
  );

/** POST .../members:invite in a team install: a role given to an email. */
export function teamInvite(
  caller: Membership,
  body: Partial<InviteWorkspaceMemberRequest>,
): MockReply {
  if (!manages(caller)) return fail("PERMISSION_DENIED", "permission denied");
  const email = (body.email || "").trim().toLowerCase();
  if (!EMAIL.test(email))
    return fail("INVALID_ARGUMENT", "a valid email is required");
  if (!body.role || !ROLES.has(body.role))
    return fail("INVALID_ARGUMENT", "role is required");
  if (body.role === OWNER && caller.role !== OWNER)
    return fail(
      "PERMISSION_DENIED",
      "workspace ownership management permission required",
    );
  const existing = db.memberships.find(
    (x) =>
      x.workspaceId === caller.workspaceId &&
      db.users.get(x.userId)?.email === email &&
      !state.removed.has(x.userId),
  );
  if (existing) {
    const refused = mayChange(caller, existing, body.role);
    if (refused) return refused;
    setRole(existing, body.role);
    return ok({});
  }
  const pending = invitations.find(
    (i) => i.workspaceId === caller.workspaceId && i.email === email,
  );
  if (pending?.role === OWNER && caller.role !== OWNER)
    return ownerInvitation();
  if (pending) pending.role = body.role;
  else
    invitations.push({
      id: id("inv"),
      workspaceId: caller.workspaceId,
      email,
      role: body.role,
      invitedBy: caller.userId,
    });
  return ok({});
}

const at = new Map<string, string>();
const invitedAt = (inviteId: string) => {
  if (!at.has(inviteId)) at.set(inviteId, now());
  return at.get(inviteId)!;
};

export const teamRoutes: MockRoute[] = [
  {
    method: "GET",
    path: "/v1/workspaces/{workspaceId}/invitations",
    handle: ({ params, principal: { user } }) => {
      if (!TEAM_MODE) return notTeam();
      const m = membership(params.workspaceId!, user.id);
      if (isReply(m)) return m;
      if (!manages(m)) return fail("PERMISSION_DENIED", "permission denied");
      return ok({
        invitations: invitations
          .filter((i) => i.workspaceId === m.workspaceId)
          .map((i) => ({
            id: i.id,
            workspaceId: i.workspaceId,
            email: i.email,
            role: i.role,
            timestamps: { createdAt: invitedAt(i.id) },
          })),
        nextPageToken: "",
      } satisfies ListWorkspaceInvitationsResponse);
    },
  },
  {
    method: "DELETE",
    path: "/v1/workspaces/{workspaceId}/invitations/{invitationId}",
    handle: ({ params, principal: { user } }) => {
      if (!TEAM_MODE) return notTeam();
      const m = membership(params.workspaceId!, user.id);
      if (isReply(m)) return m;
      if (!manages(m)) return fail("PERMISSION_DENIED", "permission denied");
      const i = invitations.findIndex(
        (x) => x.id === params.invitationId && x.workspaceId === m.workspaceId,
      );
      if (i < 0) return fail("NOT_FOUND", "invitation not found");
      if (invitations[i]!.role === OWNER && m.role !== OWNER)
        return ownerInvitation();
      invitations.splice(i, 1);
      return ok({});
    },
  },
  {
    method: "PATCH",
    path: "/v1/workspaces/{workspaceId}/members/{userId}",
    handle: ({ params, body, principal: { user } }) => {
      if (!TEAM_MODE) return notTeam();
      const m = membership(params.workspaceId!, user.id);
      if (isReply(m)) return m;
      const target = db.memberships.find(
        (x) => x.workspaceId === m.workspaceId && x.userId === params.userId,
      );
      if (!target || state.removed.has(target.userId))
        return fail("NOT_FOUND", "member not found");
      const role = (body as Partial<UpdateMemberRoleRequest> | undefined)?.role;
      if (!role || !ROLES.has(role))
        return fail("INVALID_ARGUMENT", "role is required");
      const refused = mayChange(m, target, role);
      if (refused) return refused;
      return ok({ member: member(setRole(target, role)) });
    },
  },
  {
    method: "DELETE",
    path: "/v1/workspaces/{workspaceId}/members/{userId}",
    handle: ({ params, principal: { user } }) => {
      if (!TEAM_MODE) return notTeam();
      const m = membership(params.workspaceId!, user.id);
      if (isReply(m)) return m;
      const target = db.memberships.find(
        (x) => x.workspaceId === m.workspaceId && x.userId === params.userId,
      );
      if (!target || state.removed.has(target.userId))
        return fail("NOT_FOUND", "member not found");
      const refused = mayChange(m, target);
      if (refused) return refused;
      db.memberships.splice(db.memberships.indexOf(target), 1);
      state.removed.add(target.userId);
      for (const [token, s] of state.sessions)
        if (s.userId === target.userId) state.sessions.delete(token);
      return ok({});
    },
  },
];
