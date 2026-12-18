import type { IncomingMessage, ServerResponse } from "node:http";
import { id, now } from "./http";
import { config, db, onReset } from "./state";
import { randomToken } from "./tokens";
import {
  invitations,
  stateOf,
  type MockInvitation,
} from "./routes/workspaces";

// An emailed invitation's link, as the WFE serves it (its /invited, which
// WorkOS's email opens with ?invitation_token=). Every invitation the mock
// sends is Foundry's, so it lands on the site's /invited/complete (the WFE's
// wfe.invited.foundry_success_url) with its workspace's slug and, as the WFE
// does: an email with no account gets an `invitation_session`, which a
// provider's sign-in carries (login:start's invitationSession, so the
// exchange takes the person into the workspace); an account accepts at once,
// and one that has never signed in gets a `password_setup` session too,
// which password:complete-invitation takes. Both sessions are single use.
// `GET /__mock/invitations` lists the links of pending invitations
// (`mock.invitationLinks()` in the e2e). `{"invitedAccounts": true}` has
// WorkOS make the invited account when the invitation is sent, as it does
// for some, so the link offers a first password.

const knobs = config as typeof config & { invitedAccounts?: boolean };

// Sessions the landing handed out: session → invitation id.
const handoffs = new Map<string, string>();
const setups = new Map<string, { invitationId: string; userId: string }>();
onReset(() => {
  handoffs.clear();
  setups.clear();
  delete knobs.invitedAccounts;
});

const userByEmail = (email: string) =>
  [...db.users.values()].find((u) => u.email === email);

/** When an invitation is sent to `email`: WorkOS may make its account. */
export function invited(email: string) {
  if (!knobs.invitedAccounts || userByEmail(email)) return;
  const user = {
    id: id("usr"),
    workosId: id("user"),
    email,
    firstName: "",
    lastName: "",
    createdAt: now(),
    neverSignedIn: true as const,
  };
  db.users.set(user.id, user);
}

/** Takes `invitation` for `userId`: a membership with its role. */
export function accept(invitation: MockInvitation, userId: string) {
  if (stateOf(invitation) !== "pending") return;
  invitation.state = "accepted";
  invitation.updatedAt = now();
  if (
    !db.memberships.some(
      (m) => m.workspaceId === invitation.workspaceId && m.userId === userId,
    )
  )
    db.memberships.push({
      id: id("mem"),
      workspaceId: invitation.workspaceId,
      userId,
      role: invitation.role,
      createdAt: now(),
    });
}

/** login:start's invitationSession: its invitation, once, or null. */
export function takeHandoff(session: string): MockInvitation | null {
  const invitationId = handoffs.get(session);
  handoffs.delete(session);
  const invitation = invitations.find((i) => i.id === invitationId);
  return invitation && stateOf(invitation) === "pending" ? invitation : null;
}

/** password:complete-invitation's session: whose first password, once. */
export function takeSetup(session: string) {
  const setup = setups.get(session);
  setups.delete(session);
  return setup ? db.users.get(setup.userId) : undefined;
}

/** The pending invitations' links, as their emails carry them. */
export const invitationLinks = () =>
  invitations
    .filter((i) => i.token && stateOf(i) === "pending")
    .map((i) => ({
      email: i.email,
      workspaceId: i.workspaceId,
      link: new URL(
        `/invited?${new URLSearchParams({ invitation_token: i.token! })}`,
        process.env.MOCK_ORIGIN,
      ).toString(),
    }));

const page = (res: ServerResponse, message: string) => {
  res.writeHead(400, {
    "Content-Type": "text/plain; charset=utf-8",
    "Cache-Control": "no-store",
  });
  res.end(message);
};

/** GET /invited?invitation_token=; false for any other request. */
export function handleInvited(
  req: IncomingMessage,
  res: ServerResponse,
  url: URL,
): boolean {
  if (url.pathname !== "/invited" || req.method !== "GET") return false;
  const token = url.searchParams.get("invitation_token") || "";
  const invitation = token && invitations.find((i) => i.token === token);
  if (!invitation) {
    page(res, "This invitation link is invalid.");
    return true;
  }
  const state = stateOf(invitation),
    workspace = db.workspaces.get(invitation.workspaceId),
    user = userByEmail(invitation.email),
    site = process.env.NEXT_PUBLIC_WORKOS_REDIRECT_URI;
  if (!workspace || !site || (state !== "pending" && state !== "accepted")) {
    page(res, "Could not finalise invitation.");
    return true;
  }
  const to = new URL("/invited/complete", site);
  to.searchParams.set("workspace", workspace.slug);
  if (!user) {
    if (state !== "pending") {
      page(res, "Could not finalise invitation.");
      return true;
    }
    const session = randomToken() + randomToken();
    handoffs.set(session, invitation.id);
    to.searchParams.set("invitation_session", session);
  } else {
    accept(invitation, user.id);
    if (user.neverSignedIn) {
      const session = randomToken() + randomToken();
      setups.set(session, { invitationId: invitation.id, userId: user.id });
      to.searchParams.set("password_setup", session);
    }
  }
  res.writeHead(303, { Location: to.toString(), "Cache-Control": "no-store" });
  res.end();
  return true;
}
