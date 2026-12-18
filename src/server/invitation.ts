import { type NextRequest, NextResponse } from "next/server";
import {
  type Invitation,
  type InvitationAnswer,
  invitationReturnPath,
  readInvitation,
} from "@/shared/invitation";
import { type AuthConfig, authConfig } from "./config";
import { cookieOptions, expireCookie, inviteCookieName } from "./cookies";
import { LOGIN_TRANSACTION_TTL_SECONDS } from "./login-transaction";
import { signInPath } from "@/shared/return-path";

// An emailed invitation sent from Foundry lands on GET /invited/complete
// (src/shared/invitation.ts), where the WFE's /invited sends it once it has
// accepted it. The invitation's session is a credential for a sign-up, so,
// as a reset link's token, it is kept in the __Host-foundry-invite cookie
// and the browser goes on to /login/invited, whose URL, history entry and
// analytics beacons never name it. That page reads what it may show from
// GET /auth/invited; /auth/login (?invitation=1) and
// /auth/password/complete-invitation take the session from the cookie and
// end it. An invitation without a session, already accepted for an existing
// account, opens its workspace at once, through sign-in if need be.

const NO_STORE = { "Cache-Control": "no-store" } as const;

/** The cookie's value for `invitation`: its query, base64url. */
const sealed = (invitation: Invitation) => {
  const q = new URLSearchParams({ workspace: invitation.workspace });
  if (invitation.session)
    q.set(
      invitation.session.kind === "sign_in"
        ? "invitation_session"
        : "password_setup",
      invitation.session.id,
    );
  return Buffer.from(q.toString()).toString("base64url");
};

/** The invitation this browser holds, or null. */
export function heldInvitation(
  request: NextRequest,
  config: AuthConfig,
): Invitation | null {
  const value = request.cookies.get(inviteCookieName(config))?.value;
  if (!value || value.length > 1024) return null;
  return readInvitation(
    new URLSearchParams(Buffer.from(value, "base64url").toString("utf8")),
  );
}

/** Ends the invitation's cookie on `response`: its session is spent. */
export const endInvitation = (response: NextResponse, config: AuthConfig) =>
  expireCookie(response, inviteCookieName(config), config);

/** GET /invited/complete, from the WFE's /invited. */
export function invitationLanding(request: NextRequest): Response {
  const config = authConfig(),
    invitation = readInvitation(request.nextUrl.searchParams);
  const to = (path: string) =>
    NextResponse.redirect(new URL(path, request.url), {
      status: 303,
      headers: { ...NO_STORE, "Referrer-Policy": "no-referrer" },
    });
  if (!config) return to("/login?error=unavailable");
  if (!invitation) return to("/login?error=invitation");
  // Accepted already: open the workspace, through sign-in when signed out
  // (the sign-in page sends someone signed in straight on).
  if (!invitation.session)
    return to(signInPath(invitationReturnPath(invitation.workspace)));
  const response = to("/login/invited");
  response.cookies.set({
    name: inviteCookieName(config),
    value: sealed(invitation),
    ...cookieOptions(config),
    // The WFE holds the session for as long as a pending login.
    maxAge: LOGIN_TRANSACTION_TTL_SECONDS,
  });
  return response;
}

/** GET /auth/invited: what the invitation page shows, never the session. */
export function invitationState(request: NextRequest): Response {
  const config = authConfig(),
    invitation = config && heldInvitation(request, config);
  const body: InvitationAnswer = {
    invitation: invitation?.session
      ? { workspace: invitation.workspace, signIn: invitation.session.kind }
      : null,
  };
  return NextResponse.json(body, { headers: NO_STORE });
}
