import type {
  CompleteInvitationSignUpRequest,
  ExchangeAuthCodeRequest,
  ExchangeAuthCodeResponse,
  PasswordAuthResponse,
  RequestPasswordResetRequest,
  ResetPasswordRequest,
  SignInWithPasswordRequest,
  SignUpWithPasswordRequest,
  StartLoginRequest,
  StartLoginResponse,
  VerifyEmailRequest,
  VerifyEmailResponse,
  WhoamiResponse,
} from "../../src/shared/wfe";
import { FOUNDRY_APPLICATION } from "../../src/shared/wfe";
import { fail, id, now, ok, type MockReply, type MockRoute } from "../http";
import { accept, takeHandoff, takeSetup } from "../invited";
import { invitations } from "./workspaces";
import {
  config,
  db,
  displayName,
  EMAIL_CODE,
  LOCAL_TOKEN,
  PASSWORD_MIN,
  sendsMail,
  SSO_DOMAIN,
  stats,
  type MockUser,
} from "../state";
import { randomToken, startSession } from "../tokens";
import { projectAccess } from "./workspaces";

// Sign-in as the WFE brokers it: login:start returns an authorize URL (the
// mock's own sign-in page, mock/workos.ts) and exchange trades the code for
// WorkOS tokens. Foundry must sign in as the Foundry application. As
// WorkOS does, an exchange answers without tokens when the address isn't
// verified yet (emailVerificationRequired: verify-email takes the code,
// EMAIL_CODE) or its company requires single sign-on (ssoRequired: a login
// with AUTH_PROVIDER_SSO and the email), by mock/state.ts's rules.
//
// The password calls sign in without a page, as the WFE's do through
// WorkOS's AuthenticateWithPassword, with an exchange's two detours: an
// unverified address answers emailVerificationRequired with the sessionId
// verify-email takes. A sign-up makes an unverified user; forgot keeps a
// reset token for a known address (GET /__mock/password-resets) and
// answers the same for any; reset sets the password once per token.
//
// An emailed invitation (mock/invited.ts) hands the site a session: a
// login started with it (invitationSession) signs in as the invited email
// and the exchange takes the invitation; complete-invitation sets an
// invited account's first password.

const providers = new Set([
  "AUTH_PROVIDER_GITHUB",
  "AUTH_PROVIDER_GOOGLE",
  "AUTH_PROVIDER_MICROSOFT",
  "AUTH_PROVIDER_SSO",
]);

const domainOf = (email: string) =>
  email.slice(email.lastIndexOf("@") + 1).toLowerCase();

/** The WFE's auth.allowed_emails: exact addresses and "@domain" rules. */
function allowed(email: string) {
  const address = email.toLowerCase(),
    rules = config.allowedEmails.map((r) => r.toLowerCase());
  return (
    !rules.length ||
    rules.includes(address) ||
    rules.includes(address.slice(address.lastIndexOf("@")))
  );
}

const refused = () =>
  fail("PERMISSION_DENIED", "email not permitted in this environment");

/** Tokens for `user`, as an exchange or a verified code answers them. */
async function signedIn(user: MockUser): Promise<MockReply> {
  delete user.neverSignedIn;
  const tokens = await startSession(user);
  return ok({
    accessToken: tokens.accessToken,
    refreshToken: tokens.refreshToken,
    email: user.email,
  } satisfies ExchangeAuthCodeResponse & VerifyEmailResponse);
}

const foundryOnly = (application: unknown) =>
  application === FOUNDRY_APPLICATION
    ? null
    : fail("INVALID_ARGUMENT", "application must be AUTH_APPLICATION_FOUNDRY");

const userByEmail = (email: string) =>
  [...db.users.values()].find((u) => u.email === email);

// WorkOS's password policy, as the WFE passes its reason on.
const weak = (password: string) =>
  password.length < PASSWORD_MIN
    ? fail(
        "INVALID_ARGUMENT",
        `Password must be at least ${PASSWORD_MIN} characters long.`,
      )
    : null;

/** A password sign-in's answer for `user`, once its password matched. */
async function passwordSignedIn(user: MockUser): Promise<MockReply> {
  if (domainOf(user.email) === SSO_DOMAIN)
    return ok({
      email: user.email,
      ssoRequired: true,
    } satisfies PasswordAuthResponse);
  if (user.emailUnverified) {
    const sessionId = randomToken() + randomToken();
    db.verifications.set(sessionId, { userId: user.id });
    return ok({
      email: user.email,
      emailVerificationRequired: true,
      sessionId,
    } satisfies PasswordAuthResponse);
  }
  return signedIn(user);
}

export const authRoutes: MockRoute[] = [
  {
    method: "POST",
    path: "/v1/auth/login:start",
    public: true,
    handle: ({ body }) => {
      const req = (body || {}) as Partial<StartLoginRequest>;
      if (req.application !== FOUNDRY_APPLICATION)
        return fail(
          "INVALID_ARGUMENT",
          "application must be AUTH_APPLICATION_FOUNDRY",
        );
      if (!req.provider || !providers.has(req.provider))
        return fail("INVALID_ARGUMENT", "unsupported provider");
      if (!req.redirectUri) return fail("INVALID_ARGUMENT", "redirect_uri");
      const sso = req.provider === "AUTH_PROVIDER_SSO",
        email = (req.email || "").trim().toLowerCase();
      if (sso && !email.includes("@"))
        return fail(
          "INVALID_ARGUMENT",
          "a valid work email is required for single sign-on",
        );
      if (sso && domainOf(email) !== SSO_DOMAIN)
        return fail(
          "FAILED_PRECONDITION",
          `single sign-on is not set up for ${domainOf(email)}; sign in another way`,
        );
      const invitation = req.invitationSession
        ? takeHandoff(req.invitationSession)
        : undefined;
      if (invitation === null)
        return fail(
          "FAILED_PRECONDITION",
          "invitation session expired or already used",
        );
      stats.loginStarts += 1;
      const state = randomToken() + randomToken(),
        sessionId = randomToken() + randomToken();
      db.logins.set(state, {
        sessionId,
        state,
        redirectUri: req.redirectUri,
        provider: req.provider,
        ...(sso && { email }),
        ...(invitation && {
          email: invitation.email,
          invitationId: invitation.id,
        }),
      });
      const url = new URL("/mock/authorize", process.env.MOCK_ORIGIN);
      url.searchParams.set("state", state);
      url.searchParams.set("provider", req.provider);
      return ok({
        url: url.toString(),
        sessionId,
      } satisfies StartLoginResponse);
    },
  },
  {
    method: "POST",
    path: "/v1/auth/exchange",
    public: true,
    handle: async ({ body }) => {
      const req = (body || {}) as Partial<ExchangeAuthCodeRequest>;
      const login = req.state ? db.logins.get(req.state) : undefined;
      if (
        !login ||
        !login.code ||
        login.code !== req.code ||
        login.sessionId !== req.sessionId
      )
        return fail("INVALID_ARGUMENT", "invalid or expired authorization");
      db.logins.delete(login.state);
      const user = db.users.get(login.userId!)!;
      if (!allowed(user.email)) return refused();
      // WorkOS signs an invitation's person up into its workspace, its
      // address verified by the email that carried it.
      const invitation = invitations.find((i) => i.id === login.invitationId);
      if (invitation && invitation.email === user.email) {
        accept(invitation, user.id);
        delete user.emailUnverified;
      }
      // WorkOS counts an address its company's SSO signed in as verified.
      if (login.provider === "AUTH_PROVIDER_SSO") delete user.emailUnverified;
      // The company's IdP alone signs its people in.
      if (
        login.provider !== "AUTH_PROVIDER_SSO" &&
        domainOf(user.email) === SSO_DOMAIN
      )
        return ok({
          email: user.email,
          ssoRequired: true,
        } satisfies ExchangeAuthCodeResponse);
      if (user.emailUnverified) {
        db.verifications.set(login.sessionId, { userId: user.id });
        return ok({
          email: user.email,
          emailVerificationRequired: true,
        } satisfies ExchangeAuthCodeResponse);
      }
      return signedIn(user);
    },
  },
  {
    method: "POST",
    path: "/v1/auth/verify-email",
    public: true,
    handle: async ({ body }) => {
      const req = (body || {}) as Partial<VerifyEmailRequest>;
      if (!req.sessionId || !req.code)
        return fail("INVALID_ARGUMENT", "session_id and code are required");
      const waiting = db.verifications.get(req.sessionId);
      const user = waiting && db.users.get(waiting.userId);
      if (!user)
        return fail(
          "UNAUTHENTICATED",
          "login session expired or unknown — start a new login",
        );
      // A mistyped code leaves the pending authentication usable.
      if (req.code !== EMAIL_CODE)
        return fail("INVALID_ARGUMENT", "verification code is incorrect");
      db.verifications.delete(req.sessionId);
      delete user.emailUnverified;
      if (!allowed(user.email)) return refused();
      return signedIn(user);
    },
  },
  {
    method: "POST",
    path: "/v1/auth/password:sign-in",
    public: true,
    handle: ({ body }) => {
      const req = (body || {}) as Partial<SignInWithPasswordRequest>;
      const email = (req.email || "").trim().toLowerCase();
      if (!email.includes("@") || !req.password)
        return fail("INVALID_ARGUMENT", "email and password are required");
      if (!allowed(email)) return refused();
      const wrongApp = foundryOnly(req.application);
      if (wrongApp) return wrongApp;
      const user = userByEmail(email);
      if (!user?.password || user.password !== req.password)
        return fail("UNAUTHENTICATED", "invalid email or password");
      return passwordSignedIn(user);
    },
  },
  {
    method: "POST",
    path: "/v1/auth/password:sign-up",
    public: true,
    handle: ({ body }) => {
      const req = (body || {}) as Partial<SignUpWithPasswordRequest>;
      const email = (req.email || "").trim().toLowerCase();
      if (!email.includes("@") || !req.password)
        return fail("INVALID_ARGUMENT", "email and password are required");
      if (!allowed(email)) return refused();
      const wrongApp = foundryOnly(req.application);
      if (wrongApp) return wrongApp;
      const tooWeak = weak(req.password);
      if (tooWeak) return tooWeak;
      if (userByEmail(email))
        return fail(
          "ALREADY_EXISTS",
          "an account with this email already exists; sign in with your password or GitHub, or reset your password",
        );
      const user: MockUser = {
        id: id("usr"),
        workosId: id("user"),
        email,
        firstName: (req.firstName || "").trim(),
        lastName: (req.lastName || "").trim(),
        createdAt: now(),
        emailUnverified: true,
        password: req.password,
      };
      db.users.set(user.id, user);
      return passwordSignedIn(user);
    },
  },
  {
    method: "POST",
    path: "/v1/auth/password:complete-invitation",
    public: true,
    handle: ({ body }) => {
      const req = (body || {}) as Partial<CompleteInvitationSignUpRequest>;
      if (!req.session || !req.password)
        return fail("INVALID_ARGUMENT", "session and password are required");
      const wrongApp = foundryOnly(req.application);
      if (wrongApp) return wrongApp;
      const tooWeak = weak(req.password);
      if (tooWeak) return tooWeak;
      const user = takeSetup(req.session);
      if (!user?.neverSignedIn)
        return fail(
          "FAILED_PRECONDITION",
          "invitation password setup expired or already used",
        );
      if (!allowed(user.email)) return refused();
      user.password = req.password;
      user.firstName = (req.firstName || "").trim();
      user.lastName = (req.lastName || "").trim();
      return signedIn(user);
    },
  },
  {
    method: "POST",
    path: "/v1/auth/password:forgot",
    public: true,
    handle: ({ body }) => {
      const req = (body || {}) as Partial<RequestPasswordResetRequest>;
      const email = (req.email || "").trim().toLowerCase();
      if (!email.includes("@"))
        return fail("INVALID_ARGUMENT", "a valid email is required");
      const wrongApp = foundryOnly(req.application);
      if (wrongApp) return wrongApp;
      const user = userByEmail(email);
      if (user) db.passwordResets.set(randomToken(), user.id);
      return ok({});
    },
  },
  {
    method: "POST",
    path: "/v1/auth/password:reset",
    public: true,
    handle: ({ body }) => {
      const req = (body || {}) as Partial<ResetPasswordRequest>;
      if (!req.token || !req.newPassword)
        return fail("INVALID_ARGUMENT", "token and new_password are required");
      const user = db.users.get(db.passwordResets.get(req.token) ?? "");
      if (!user)
        return fail("INVALID_ARGUMENT", "reset link is invalid or expired");
      const tooWeak = weak(req.newPassword);
      if (tooWeak) return tooWeak;
      db.passwordResets.delete(req.token);
      user.password = req.newPassword;
      return ok({});
    },
  },
  {
    method: "GET",
    path: "/v1/whoami",
    handle: ({ principal: { user } }) =>
      ok({
        user: {
          id: user.id,
          email: user.email,
          displayName: displayName(user),
          timestamps: { createdAt: user.createdAt, updatedAt: user.createdAt },
        },
        workspaces: db.memberships
          .filter((m) => m.userId === user.id)
          .map((m) => ({
            id: m.id,
            workspaceId: m.workspaceId,
            role: m.role,
            timestamps: { createdAt: m.createdAt, updatedAt: now() },
            projectAccess: projectAccess(m),
          })),
        // A local or team install's directory says whether it emails.
        ...(LOCAL_TOKEN && { sendsEmail: sendsMail() }),
      } satisfies WhoamiResponse),
  },
];
