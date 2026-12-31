import {
  createHash,
  createHmac,
  randomBytes,
  timingSafeEqual,
} from "node:crypto";
import { CSRF_HEADER_NAME, CSRF_REJECTED_CODE } from "@/shared/csrf-contract";
import { parseReturnPath } from "@/shared/return-path";
import {
  teamRefusal,
  type TeamSignInFailure,
  type TeamSignInSettings,
} from "@/shared/team-sign-in";
import type { TeamConfig } from "./config";
import { csrfCookieName, loginCookiePrefix } from "./cookies";
import { csrfAccepted, readCookie, sameOrigin } from "./csrf";
import { loginCookieName, loginFlowId } from "./login-transaction";
import { errorResponse, handlePapiRequest } from "./papi-handler";

// A team build's sign-in and /papi (src/shared/deployment.ts). The install's
// API runs the company's OpenID Connect sign-in and keeps its sessions; this
// site only carries them:
//
// 1. /auth/login makes a state, a nonce and a PKCE verifier, keeps them in a
//    signed cookie named after the state (as a hosted sign-in keeps its
//    pending login), asks the API for the identity provider's address
//    (POST /v1/team/sign-in:start) and sends the browser there.
// 2. The identity provider sends it back to /login/callback, which checks the
//    state against that cookie and hands the code to the API
//    (POST /v1/team/sign-in:finish). The API answers a session token, kept in
//    the session cookie until the session's end.
// 3. /papi sends the session token as the bearer under the same allowlist,
//    origin and CSRF checks as the hosted site, and says how long the session
//    has left. The API refusing it signs the browser out: a team session is
//    never refreshed.
// 4. /auth/logout ends the session at the API (POST /v1/team/sign-out).
//
// The three sign-in calls carry the site token, which the API takes nowhere
// else: it is the site's credential, never a person's.

/** A session token as the install's API makes it: hxs_ and 32 random bytes. */
export const TEAM_SESSION = /^hxs_[A-Za-z0-9_-]{43}$/;

type Policy = Pick<TeamConfig, "secure">;
/** __Host-foundry-session: the session token and when it ends. */
export const teamSessionCookie = ({ secure }: Policy) =>
  `${secure ? "__Host-" : ""}foundry-session`;
export const teamLoginCookiePrefix = loginCookiePrefix;
/**
 * __Host-foundry-refusal: the API's words for why it didn't let a sign-in
 * in, from the callback to the sign-in page's GET /auth/team, which reads
 * it once (teamSettingsResponse). Never the URL's, so no link puts words on
 * the page.
 */
export const teamRefusalCookie = ({ secure }: Policy) =>
  `${secure ? "__Host-" : ""}foundry-refusal`;
export const TEAM_REFUSAL_TTL_SECONDS = 120;
export const teamCsrfCookie = csrfCookieName;

// ---------------------------------------------------------------- sign-in

export const TEAM_LOGIN_TTL_SECONDS = 10 * 60;

/** A sign-in in progress: what the callback checks and sends on. */
export type TeamLogin = {
  state: string;
  nonce: string;
  verifier: string;
  returnPath: string;
};
type StoredLogin = TeamLogin & { issuedAt: number };

const RANDOM = /^[A-Za-z0-9_-]{43}$/;
const random = () => randomBytes(32).toString("base64url");
const sign = (secret: string, payload: string) =>
  createHmac("sha256", secret).update(payload).digest();

export function sealTeamLogin(
  login: TeamLogin,
  secret: string,
  now = Date.now(),
): string | null {
  if (
    !secret ||
    ![login.state, login.nonce, login.verifier].every((v) => RANDOM.test(v)) ||
    parseReturnPath(login.returnPath) !== login.returnPath
  )
    return null;
  const payload = Buffer.from(
    JSON.stringify({ ...login, issuedAt: now } satisfies StoredLogin),
  ).toString("base64url");
  return `t1.${payload}.${sign(secret, payload).toString("base64url")}`;
}

export function openTeamLogin(
  value: string,
  secret: string,
  now = Date.now(),
): TeamLogin | null {
  if (!secret) return null;
  const [version, payload, signature, extra] = value.split(".");
  if (version !== "t1" || !payload || !signature || extra !== undefined)
    return null;
  const given = Buffer.from(signature, "base64url"),
    expected = sign(secret, payload);
  if (given.length !== expected.length || !timingSafeEqual(given, expected))
    return null;
  try {
    const s = JSON.parse(
      Buffer.from(payload, "base64url").toString("utf8"),
    ) as Partial<StoredLogin>;
    if (
      ![s.state, s.nonce, s.verifier].every(
        (v) => typeof v === "string" && RANDOM.test(v),
      ) ||
      typeof s.returnPath !== "string" ||
      parseReturnPath(s.returnPath) !== s.returnPath ||
      typeof s.issuedAt !== "number" ||
      s.issuedAt > now ||
      now - s.issuedAt > TEAM_LOGIN_TTL_SECONDS * 1000
    )
      return null;
    return {
      state: s.state!,
      nonce: s.nonce!,
      verifier: s.verifier!,
      returnPath: s.returnPath,
    };
  } catch {
    return null;
  }
}

/** The login cookie's name for `state`, or null for a state that can't be one. */
export function teamLoginCookieName(config: Policy, state: string) {
  const flowId = loginFlowId(state);
  return flowId ? loginCookieName(teamLoginCookiePrefix(config), flowId) : null;
}

/** Where the identity provider sends the browser back. */
export const teamRedirectUri = (config: Pick<TeamConfig, "origin">) =>
  `${config.origin}/login/callback`;

/** A sign-in call to the API; null when it couldn't be reached. */
async function callApi(
  config: TeamConfig,
  path: string,
  body: unknown,
  upstream: typeof fetch,
  headers: Record<string, string> = {},
): Promise<{ status: number; data: any } | null> {
  try {
    const res = await upstream(new URL(path, config.apiOrigin), {
      method: "POST",
      headers: {
        "Content-Type": "application/json",
        Authorization: `Bearer ${config.siteToken}`,
        ...headers,
      },
      body: JSON.stringify(body),
      cache: "no-store",
      redirect: "manual",
      signal: AbortSignal.timeout(30_000),
    });
    return { status: res.status, data: await res.json().catch(() => null) };
  } catch {
    return null;
  }
}

/** The identity provider's answer is an https page (http on loopback). */
function authorizationUrl(value: unknown): string | null {
  if (typeof value !== "string") return null;
  const url = URL.parse(value);
  if (!url || url.username || url.password) return null;
  const loopback = ["localhost", "127.0.0.1", "[::1]"].includes(url.hostname);
  return url.protocol === "https:" || (url.protocol === "http:" && loopback)
    ? url.href
    : null;
}

/**
 * Starts a sign-in back to `returnPath`: the identity provider's address and
 * the sign-in to keep in the login cookie, or why it couldn't start.
 */
export async function startTeamSignIn(
  config: TeamConfig,
  returnPath: string,
  upstream: typeof fetch,
): Promise<
  | { authorizationUrl: string; login: TeamLogin }
  | { failure: TeamSignInFailure }
> {
  const login: TeamLogin = {
    state: random(),
    nonce: random(),
    verifier: random(),
    returnPath,
  };
  const answer = await callApi(
    config,
    "/v1/team/sign-in:start",
    {
      redirectUri: teamRedirectUri(config),
      state: login.state,
      nonce: login.nonce,
      codeChallenge: createHash("sha256")
        .update(login.verifier)
        .digest("base64url"),
    },
    upstream,
  );
  if (answer?.status === 412) return { failure: "not_configured" };
  if (answer?.status === 502) return { failure: "provider_unavailable" };
  const to =
    answer?.status === 200 && authorizationUrl(answer.data?.authorizationUrl);
  return to ? { authorizationUrl: to, login } : { failure: "unavailable" };
}

/** A signed-in session, as the session cookie keeps it. */
export type TeamSession = { token: string; expiresAt: number };

/** Trades the identity provider's code for a session, or says why not. */
export async function finishTeamSignIn(
  config: TeamConfig,
  code: string,
  login: TeamLogin,
  upstream: typeof fetch,
): Promise<TeamSession | { failure: TeamSignInFailure; refusal?: string }> {
  const answer = await callApi(
    config,
    "/v1/team/sign-in:finish",
    {
      code,
      codeVerifier: login.verifier,
      redirectUri: teamRedirectUri(config),
      nonce: login.nonce,
    },
    upstream,
  );
  if (!answer) return { failure: "unavailable" };
  // The API words why for people: the page shows it as it comes.
  if (answer.status === 403)
    return {
      failure: "not_allowed",
      refusal: teamRefusal(answer.data?.message) || undefined,
    };
  if (answer.status === 412) return { failure: "not_configured" };
  if (answer.status === 502) return { failure: "provider_unavailable" };
  if (answer.status === 401 || answer.status === 400)
    return { failure: "exchange_failed" };
  const token = answer.data?.sessionToken,
    expiresAt = Date.parse(answer.data?.expiresAt);
  if (
    answer.status !== 200 ||
    typeof token !== "string" ||
    !TEAM_SESSION.test(token) ||
    !(expiresAt > Date.now())
  )
    return { failure: "unavailable" };
  return { token, expiresAt };
}

/** Ends a session at the API; a failure is only logged out here. */
export async function endTeamSession(
  config: TeamConfig,
  token: string,
  upstream: typeof fetch,
): Promise<void> {
  await callApi(config, "/v1/team/sign-out", {}, upstream, {
    "X-Foundry-Session": token,
  });
}

// ---------------------------------------------------------------- routes

const NO_STORE = { "Cache-Control": "no-store" } as const;

/** /login with why sign-in came back, keeping where it was going. */
export function teamSignInErrorPath(
  reason: TeamSignInFailure,
  returnPath?: string | null,
) {
  const q = new URLSearchParams({ error: reason });
  if (returnPath && returnPath !== "/") q.set("return_to", returnPath);
  return `/login?${q}`;
}

function redirect(to: string, status: 303 | 307, cookies: string[] = []) {
  const headers = new Headers({ ...NO_STORE, Location: to });
  for (const c of cookies) headers.append("Set-Cookie", c);
  return new Response(null, { status, headers });
}

const cookie = (config: Policy, name: string, value: string, maxAge: number) =>
  `${name}=${encodeURIComponent(value)}; Path=/; HttpOnly${config.secure ? "; Secure" : ""}; SameSite=Lax; Max-Age=${Math.max(0, Math.floor(maxAge))}`;

/**
 * GET /auth/login?return_to=/data: starts a sign-in with the company's
 * identity provider (startTeamSignIn) and sends the browser there; a failure
 * lands on /login with ?error=. A request on another name for the site goes
 * to the site's own first, so the login cookie comes back to it.
 */
export async function teamLoginResponse(
  request: Request,
  config: TeamConfig,
  upstream: typeof fetch,
): Promise<Response> {
  const here = onOrigin(request, config.origin);
  if (!hostAccepted(request, config.origin)) return redirect(here.href, 307);
  const returns = here.searchParams.getAll("return_to"),
    returnPath = returns.length ? parseReturnPath(returns[0]) : "/";
  const fail = (reason: TeamSignInFailure) =>
    redirect(
      new URL(teamSignInErrorPath(reason, returnPath), config.origin).href,
      303,
    );
  if (returns.length > 1 || !returnPath) return fail("request");
  const started = await startTeamSignIn(config, returnPath, upstream);
  if ("failure" in started) return fail(started.failure);
  const name = teamLoginCookieName(config, started.login.state),
    sealed = sealTeamLogin(started.login, config.secret);
  if (!name || !sealed) return fail("unavailable");
  return redirect(started.authorizationUrl, 307, [
    cookie(config, name, sealed, TEAM_LOGIN_TTL_SECONDS),
  ]);
}

/**
 * GET /login/callback?code&state from the identity provider: checks the
 * state against its login cookie, trades the code for a session
 * (finishTeamSignIn) and lands where the sign-in was going. Every failure
 * lands on /login with ?error=, one reason per cause.
 */
export async function teamCallbackResponse(
  request: Request,
  config: TeamConfig,
  upstream: typeof fetch,
): Promise<Response> {
  const here = onOrigin(request, config.origin),
    params = here.searchParams,
    code = params.get("code"),
    state = params.get("state");
  const name = state ? teamLoginCookieName(config, state) : null;
  const fail = (reason: TeamSignInFailure, returnPath?: string) =>
    redirect(
      new URL(teamSignInErrorPath(reason, returnPath), config.origin).href,
      303,
      name ? [cookie(config, name, "", 0)] : [],
    );
  // The identity provider returns with ?error= when it or the person said no.
  if (params.has("error")) return fail("provider_error");
  if (!code || !state) return fail("missing_code");
  if (!name) return fail("invalid_state");
  const sealed = cookieValue(request, name);
  if (!sealed) return fail("missing_flow_cookie");
  const login = openTeamLogin(sealed, config.secret);
  if (!login || login.state !== state) return fail("flow_cookie_invalid");
  const session = await finishTeamSignIn(config, code, login, upstream);
  if ("failure" in session) {
    const res = fail(session.failure, login.returnPath);
    if (session.refusal)
      res.headers.append(
        "Set-Cookie",
        cookie(
          config,
          teamRefusalCookie(config),
          session.refusal,
          TEAM_REFUSAL_TTL_SECONDS,
        ),
      );
    return res;
  }
  return redirect(new URL(login.returnPath, config.origin).href, 303, [
    cookie(config, name, "", 0),
    cookie(
      config,
      teamSessionCookie(config),
      teamSessionValue(session),
      (session.expiresAt - Date.now()) / 1000,
    ),
  ]);
}

/**
 * GET /auth/team: the sign-in page's settings (TeamSignInSettings): the
 * button's words, and the API's words for why the last sign-in wasn't let
 * in, read once from the refusal cookie, which it clears.
 */
export function teamSettingsResponse(
  request: Request,
  config: TeamConfig,
): Response {
  const refusal = teamRefusal(cookieValue(request, teamRefusalCookie(config)));
  const headers = new Headers(NO_STORE);
  if (refusal)
    headers.append(
      "Set-Cookie",
      cookie(config, teamRefusalCookie(config), "", 0),
    );
  return Response.json(
    {
      ssoLabel: config.ssoLabel,
      ...(refusal && { refusal }),
    } satisfies TeamSignInSettings,
    { headers },
  );
}

/**
 * POST /auth/logout (same origin, with the session's CSRF token): ends the
 * session at the API and here, and answers { logoutUrl: "/login" }, where the
 * SPA goes. The identity provider's own session is the company's.
 */
export async function teamLogoutResponse(
  request: Request,
  config: TeamConfig,
  upstream: typeof fetch,
): Promise<Response> {
  const canonical = new Request(onOrigin(request, config.origin), {
    method: request.method,
    headers: request.headers,
  });
  if (!hostAccepted(request, config.origin) || !sameOrigin(canonical))
    return errorResponse(403, "ORIGIN_REJECTED", "Request origin rejected.");
  const session = readTeamSession(
    cookieValue(request, teamSessionCookie(config)),
  );
  if (session) {
    if (
      !csrfAccepted(
        canonical,
        teamCsrfCookie(config),
        CSRF_HEADER_NAME,
        config.secret,
        teamSessionId(session.token),
      )
    )
      return errorResponse(403, CSRF_REJECTED_CODE, "CSRF validation failed.");
    await endTeamSession(config, session.token, upstream);
  }
  const headers = new Headers(NO_STORE);
  for (const c of signedOutCookies(config)) headers.append("Set-Cookie", c);
  return Response.json({ logoutUrl: "/login" }, { headers });
}

// ---------------------------------------------------------------- session

/** The session cookie's value: the token and its end, in seconds. */
export const teamSessionValue = ({ token, expiresAt }: TeamSession) =>
  `${token}.${Math.floor(expiresAt / 1000)}`;

/** The session a cookie's value holds, or null for one that holds none. */
export function readTeamSession(value: string | undefined): TeamSession | null {
  if (!value) return null;
  const at = value.lastIndexOf("."),
    token = value.slice(0, at),
    seconds = value.slice(at + 1);
  if (at < 0 || !TEAM_SESSION.test(token) || !/^\d{1,12}$/.test(seconds))
    return null;
  const expiresAt = Number(seconds) * 1000;
  return expiresAt > Date.now() ? { token, expiresAt } : null;
}

/**
 * What CSRF tokens are bound to: a hash of the session's token, never the
 * token itself, which a CSRF token's signature must not carry.
 */
export const teamSessionId = (token: string) =>
  createHash("sha256").update(token).digest("base64url");

/** A cookie's value from a request's Cookie header. */
export const cookieValue = (request: Request, name: string) =>
  readCookie(request, name) ?? undefined;

const expired = (name: string, secure: boolean) =>
  `${name}=; Path=/; HttpOnly${secure ? "; Secure" : ""}; SameSite=Lax; Max-Age=0`;

/** Set-Cookie values that end the session and its CSRF token. */
export const signedOutCookies = (config: Policy) => [
  expired(teamSessionCookie(config), config.secure),
  expired(teamCsrfCookie(config), config.secure),
];

/** The canonical URL of a request the site received, on its own origin. */
export function onOrigin(request: Request, origin: string) {
  const { pathname, search } = new URL(request.url);
  return new URL(pathname + search, origin);
}

/** The Host the site answers: the one its origin names. */
export const hostAccepted = (request: Request, origin: string) =>
  request.headers.get("host")?.toLowerCase() === new URL(origin).host;

/**
 * /papi in a team build: the session cookie's token as the bearer, the
 * hosted allowlist (whose people routes the install's directory serves too),
 * the same origin and CSRF checks, and the session's remaining seconds on every
 * answer. The API refusing the token ends the session here too.
 */
export async function handleTeamPapiRequest(
  request: Request,
  segments: string[],
  config: TeamConfig,
  upstream: typeof fetch,
): Promise<Response> {
  if (!hostAccepted(request, config.origin))
    return errorResponse(
      403,
      "HOST_REJECTED",
      `Open Foundry at ${config.origin}: it answers no other address.`,
    );
  // The standalone server builds request.url from the address it listens on
  // (0.0.0.0 in a container), not the Host header, so the origin check would
  // refuse every write. The Host is checked: rebuild the URL on the origin.
  const canonical = new Request(onOrigin(request, config.origin), {
    method: request.method,
    headers: request.headers,
    body: request.body,
    duplex: "half",
    signal: request.signal,
  } as RequestInit);
  const session = readTeamSession(
    cookieValue(request, teamSessionCookie(config)),
  );
  return handlePapiRequest(canonical, segments, {
    authenticate: async () =>
      session
        ? {
            kind: "authenticated",
            accessToken: session.token,
            sessionId: teamSessionId(session.token),
            expiresAt: session.expiresAt,
          }
        : { kind: "unauthenticated" },
    refresh: async () => ({ kind: "unauthenticated" }),
    signOut: (response) => {
      const headers = new Headers(response.headers);
      for (const c of signedOutCookies(config)) headers.append("Set-Cookie", c);
      return new Response(response.body, {
        status: response.status,
        statusText: response.statusText,
        headers,
      });
    },
    fetch: upstream,
    wfeOrigin: config.apiOrigin,
    csrfSecret: config.secret,
    csrfCookie: teamCsrfCookie(config),
  });
}
