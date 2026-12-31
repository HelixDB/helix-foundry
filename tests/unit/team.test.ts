import { createHash } from "node:crypto";
import { describe, expect, it, vi } from "vitest";
import { teamConfig } from "@/server/config";
import { createCsrfToken } from "@/server/csrf";
import {
  finishTeamSignIn,
  handleTeamPapiRequest,
  openTeamLogin,
  readTeamSession,
  sealTeamLogin,
  startTeamSignIn,
  teamCallbackResponse,
  teamLoginCookieName,
  teamLoginResponse,
  teamLogoutResponse,
  teamSettingsResponse,
  teamSessionId,
  teamSessionValue,
  type TeamLogin,
} from "@/server/team";

// A team build's sign-in and /papi (src/server/team.ts): the install's API
// runs the company's OIDC sign-in with the site token, and the site carries
// its sessions under the hosted site's checks.

const SITE = "https://foundry.acme.com",
  API = "http://foundry-api:8081",
  SITE_TOKEN = "site-token-0123456789abcdefghijklmnop";
const config = teamConfig({
  HELIX_WFE_ORIGIN: API,
  FOUNDRY_ORIGIN: SITE,
  FOUNDRY_LOCAL_TOKEN: SITE_TOKEN,
  FOUNDRY_SSO_LABEL: "  Sign in with Acme SSO  ",
} as unknown as NodeJS.ProcessEnv)!;

const TOKEN = `hxs_${"a".repeat(43)}`;
const random = (c: string) => c.repeat(43);
const login: TeamLogin = {
  state: random("s"),
  nonce: random("n"),
  verifier: random("v"),
  returnPath: "/data",
};

type Reply = { status?: number; body?: unknown };
/** A fake API: answers each call with the next reply, records the calls. */
function api(...replies: (Reply | Error)[]) {
  return vi.fn(async (_url: URL | RequestInfo, _init?: RequestInit) => {
    const next = replies.shift() ?? { status: 500 };
    if (next instanceof Error) throw next;
    return Response.json(next.body ?? {}, { status: next.status ?? 200 });
  });
}
const bodyOf = (fetch: ReturnType<typeof api>, i = 0) =>
  JSON.parse(String(fetch.mock.calls[i]![1]!.body));
const headerOf = (fetch: ReturnType<typeof api>, name: string, i = 0) =>
  new Headers(fetch.mock.calls[i]![1]!.headers).get(name);

describe("teamConfig", () => {
  it("reads the install's settings", () => {
    expect(config).toMatchObject({
      apiOrigin: API,
      siteToken: SITE_TOKEN,
      origin: SITE,
      secure: true,
      ssoLabel: "Sign in with Acme SSO",
    });
    expect(config.secret).toMatch(/^[A-Za-z0-9_-]{43}$/);
    expect(config.secret).not.toContain(SITE_TOKEN);
  });

  it.each([
    [
      "a plain http site off loopback",
      { FOUNDRY_ORIGIN: "http://foundry.acme.com" },
    ],
    ["a site with a path", { FOUNDRY_ORIGIN: `${SITE}/app` }],
    ["a short token", { FOUNDRY_LOCAL_TOKEN: "short" }],
    ["no API", { HELIX_WFE_ORIGIN: "" }],
  ])("refuses %s", (_, change) => {
    expect(
      teamConfig({
        HELIX_WFE_ORIGIN: API,
        FOUNDRY_ORIGIN: SITE,
        FOUNDRY_LOCAL_TOKEN: SITE_TOKEN,
        ...change,
      } as unknown as NodeJS.ProcessEnv),
    ).toBeNull();
  });

  it("takes loopback http, with insecure cookies, and a default label", () => {
    const local = teamConfig({
      HELIX_WFE_ORIGIN: API,
      FOUNDRY_ORIGIN: "http://localhost:3102",
      FOUNDRY_LOCAL_TOKEN: SITE_TOKEN,
    } as unknown as NodeJS.ProcessEnv)!;
    expect(local.secure).toBe(false);
    expect(local.ssoLabel).toBe("Sign in with SSO");
  });
});

describe("a sign-in in progress", () => {
  it("opens as it was sealed", () => {
    const sealed = sealTeamLogin(login, config.secret)!;
    expect(openTeamLogin(sealed, config.secret)).toEqual(login);
  });

  it("opens nothing tampered, of another secret or past its 10 minutes", () => {
    const sealed = sealTeamLogin(login, config.secret, 1_000_000)!;
    const [v, payload, sig] = sealed.split(".");
    expect(openTeamLogin(`${v}.${payload}x.${sig}`, config.secret)).toBeNull();
    expect(openTeamLogin(sealed, "another secret", 1_000_000)).toBeNull();
    expect(
      openTeamLogin(sealed, config.secret, 1_000_000 + 601_000),
    ).toBeNull();
    expect(openTeamLogin(sealed, config.secret, 1_000_000 + 599_000)).toEqual(
      login,
    );
  });

  it("refuses a return path that leaves the site", () => {
    expect(
      sealTeamLogin({ ...login, returnPath: "//evil.example" }, config.secret),
    ).toBeNull();
  });
});

describe("startTeamSignIn", () => {
  it("asks the API for the identity provider with PKCE, as the site", async () => {
    const fetch = api({
      body: {
        authorizationUrl: "https://acme.okta.com/oauth2/v1/authorize?x=1",
      },
    });
    const started = await startTeamSignIn(config, "/data", fetch as never);
    if (!("login" in started)) throw new Error(started.failure);
    expect(started.authorizationUrl).toBe(
      "https://acme.okta.com/oauth2/v1/authorize?x=1",
    );
    expect(String(fetch.mock.calls[0]![0])).toBe(
      `${API}/v1/team/sign-in:start`,
    );
    expect(headerOf(fetch, "authorization")).toBe(`Bearer ${SITE_TOKEN}`);
    const body = bodyOf(fetch);
    expect(body).toEqual({
      redirectUri: `${SITE}/login/callback`,
      state: started.login.state,
      nonce: started.login.nonce,
      codeChallenge: createHash("sha256")
        .update(started.login.verifier)
        .digest("base64url"),
    });
    expect(started.login.returnPath).toBe("/data");
  });

  it.each([
    [{ status: 412, body: { code: "not_configured" } }, "not_configured"],
    [
      { status: 502, body: { code: "provider_unavailable" } },
      "provider_unavailable",
    ],
    [{ status: 500 }, "unavailable"],
    [{ body: { authorizationUrl: "javascript:alert(1)" } }, "unavailable"],
    [
      { body: { authorizationUrl: "http://acme.okta.com/authorize" } },
      "unavailable",
    ],
    [new Error("down"), "unavailable"],
  ] as const)("says why it couldn't start: %o", async (reply, failure) => {
    expect(
      await startTeamSignIn(config, "/", api(reply as Reply) as never),
    ).toEqual({ failure });
  });
});

describe("finishTeamSignIn", () => {
  it("trades the code for a session", async () => {
    const expiresAt = new Date(Date.now() + 3_600_000).toISOString();
    const fetch = api({
      body: { sessionToken: TOKEN, expiresAt, user: { id: "usr_1" } },
    });
    expect(
      await finishTeamSignIn(config, "code-1", login, fetch as never),
    ).toEqual({
      token: TOKEN,
      expiresAt: Date.parse(expiresAt),
    });
    expect(bodyOf(fetch)).toEqual({
      code: "code-1",
      codeVerifier: login.verifier,
      redirectUri: `${SITE}/login/callback`,
      nonce: login.nonce,
    });
  });

  it.each([
    [{ status: 403 }, "not_allowed"],
    [{ status: 412 }, "not_configured"],
    [{ status: 401 }, "exchange_failed"],
    [{ status: 502 }, "provider_unavailable"],
    [{ status: 503 }, "unavailable"],
    [
      {
        body: {
          sessionToken: "not-a-session",
          expiresAt: "2999-01-01T00:00:00Z",
        },
      },
      "unavailable",
    ],
    [
      { body: { sessionToken: TOKEN, expiresAt: "2001-01-01T00:00:00Z" } },
      "unavailable",
    ],
  ] as const)("says why it couldn't finish: %o", async (reply, failure) => {
    expect(
      await finishTeamSignIn(config, "c", login, api(reply as Reply) as never),
    ).toEqual({ failure });
  });
});

describe("the session cookie", () => {
  it("keeps the token and its end", () => {
    const expiresAt = Math.floor(Date.now() / 1000 + 3600) * 1000;
    expect(
      readTeamSession(teamSessionValue({ token: TOKEN, expiresAt })),
    ).toEqual({
      token: TOKEN,
      expiresAt,
    });
  });

  it.each([
    undefined,
    "",
    TOKEN,
    `${TOKEN}.abc`,
    `hxs_short.${Math.floor(Date.now() / 1000) + 60}`,
    `${TOKEN}.${Math.floor(Date.now() / 1000) - 60}`,
  ])("holds no session in %o", (value) => {
    expect(readTeamSession(value)).toBeNull();
  });
});

const cookieHeader = (res: Response) => res.headers.getSetCookie();

describe("GET /auth/login", () => {
  const request = (path: string, host = "foundry.acme.com") =>
    new Request(`http://0.0.0.0:3000${path}`, { headers: { host } });

  it("sends the browser to the identity provider with its login cookie", async () => {
    const fetch = api({
      body: { authorizationUrl: "https://acme.okta.com/authorize?s=1" },
    });
    const res = await teamLoginResponse(
      request("/auth/login?return_to=%2Fdata"),
      config,
      fetch as never,
    );
    expect(res.status).toBe(307);
    expect(res.headers.get("location")).toBe(
      "https://acme.okta.com/authorize?s=1",
    );
    const state = bodyOf(fetch).state;
    const [set] = cookieHeader(res);
    expect(set).toMatch(
      new RegExp(`^${teamLoginCookieName(config, state)}=t1\\.`),
    );
    expect(set).toMatch(/; HttpOnly; Secure; SameSite=Lax; Max-Age=600$/);
    expect(set!.startsWith("__Host-foundry-login-")).toBe(true);
  });

  it("lands back on sign-in, on the site's own origin, when it can't start", async () => {
    const res = await teamLoginResponse(
      request("/auth/login?return_to=%2Fdata"),
      config,
      api({ status: 412 }) as never,
    );
    expect(res.status).toBe(303);
    expect(res.headers.get("location")).toBe(
      `${SITE}/login?error=not_configured&return_to=%2Fdata`,
    );
  });

  it("refuses a return path off the site", async () => {
    const res = await teamLoginResponse(
      request("/auth/login?return_to=https%3A%2F%2Fevil.example"),
      config,
      api() as never,
    );
    expect(res.headers.get("location")).toBe(`${SITE}/login?error=request`);
  });

  it("starts on the site's own name", async () => {
    const res = await teamLoginResponse(
      request("/auth/login", "10.0.0.5:3000"),
      config,
      api() as never,
    );
    expect(res.status).toBe(307);
    expect(res.headers.get("location")).toBe(`${SITE}/auth/login`);
  });
});

describe("GET /login/callback", () => {
  const sealed = sealTeamLogin(login, config.secret)!,
    name = teamLoginCookieName(config, login.state)!;
  const callback = (
    query: string,
    cookie: string | null = `${name}=${sealed}`,
  ) =>
    new Request(`http://0.0.0.0:3000/login/callback?${query}`, {
      headers: { host: "foundry.acme.com", ...(cookie && { cookie }) },
    });

  it("opens the session and lands where the sign-in was going", async () => {
    const expiresAt = new Date(Date.now() + 3_600_000).toISOString();
    const fetch = api({ body: { sessionToken: TOKEN, expiresAt } });
    const res = await teamCallbackResponse(
      callback(`code=c1&state=${login.state}`),
      config,
      fetch as never,
    );
    expect(res.status).toBe(303);
    expect(res.headers.get("location")).toBe(`${SITE}/data`);
    const cookies = cookieHeader(res);
    expect(cookies[0]).toMatch(new RegExp(`^${name}=; .*Max-Age=0$`));
    expect(cookies[1]).toMatch(
      new RegExp(
        `^__Host-foundry-session=${TOKEN}\\.\\d+; Path=/; HttpOnly; Secure; SameSite=Lax; Max-Age=(3599|3600)$`,
      ),
    );
    expect(bodyOf(fetch).codeVerifier).toBe(login.verifier);
  });

  it.each([
    [
      "the identity provider's own error",
      `error=access_denied&state=${login.state}`,
      undefined,
      "provider_error",
    ],
    ["no code", `state=${login.state}`, undefined, "missing_code"],
    [
      "no login cookie",
      `code=c&state=${login.state}`,
      null,
      "missing_flow_cookie",
    ],
    [
      "another sign-in's cookie",
      `code=c&state=${login.state}`,
      `${name}=${sealTeamLogin({ ...login, state: random("x") }, config.secret)}`,
      "flow_cookie_invalid",
    ],
  ] as const)("lands on sign-in for %s", async (_, query, cookie, reason) => {
    const res = await teamCallbackResponse(
      callback(query, cookie === undefined ? `${name}=${sealed}` : cookie),
      config,
      api() as never,
    );
    expect(res.headers.get("location")).toBe(`${SITE}/login?error=${reason}`);
  });

  it("keeps where it was going when the account isn't let in", async () => {
    const res = await teamCallbackResponse(
      callback(`code=c&state=${login.state}`),
      config,
      api({ status: 403 }) as never,
    );
    expect(res.headers.get("location")).toBe(
      `${SITE}/login?error=not_allowed&return_to=%2Fdata`,
    );
    expect(cookieHeader(res)).toHaveLength(1);
  });

  it("hands the API's words for a refusal to the sign-in page, once, never in the URL", async () => {
    const res = await teamCallbackResponse(
      callback(`code=c&state=${login.state}`),
      config,
      api({
        status: 403,
        body: {
          code: "not_allowed",
          message: "You were removed from this Foundry.‮\n",
        },
      }) as never,
    );
    expect(res.headers.get("location")).not.toContain("removed");
    const kept = cookieHeader(res).find((c) =>
      c.startsWith("__Host-foundry-refusal="),
    )!;
    expect(kept).toMatch(/; HttpOnly; Secure; SameSite=Lax; Max-Age=120$/);

    const value = kept.slice(kept.indexOf("=") + 1, kept.indexOf(";"));
    const settings = teamSettingsResponse(
      new Request(`${SITE}/auth/team`, {
        headers: { cookie: `__Host-foundry-refusal=${value}` },
      }),
      config,
    );
    expect(await settings.json()).toEqual({
      ssoLabel: "Sign in with Acme SSO",
      refusal: "You were removed from this Foundry.",
    });
    expect(cookieHeader(settings)[0]).toMatch(
      /^__Host-foundry-refusal=; .*Max-Age=0$/,
    );
    // Without the cookie, the label alone.
    expect(
      await teamSettingsResponse(
        new Request(`${SITE}/auth/team`),
        config,
      ).json(),
    ).toEqual({ ssoLabel: "Sign in with Acme SSO" });
  });
});

const session = `__Host-foundry-session=${TOKEN}.${Math.floor(Date.now() / 1000) + 3600}`;

describe("/papi in a team build", () => {
  function call(
    path: string,
    init: RequestInit & { cookie?: string | null; host?: string } = {},
    reply: () => Response = () => Response.json({ ok: true }),
  ) {
    const { cookie = session, host = "foundry.acme.com", ...rest } = init;
    const headers = new Headers(rest.headers);
    headers.set("host", host);
    headers.set("origin", SITE);
    if (cookie) headers.set("cookie", cookie);
    const upstream = vi.fn(
      async (_url: URL | RequestInfo, _init?: RequestInit) => reply(),
    );
    return handleTeamPapiRequest(
      new Request(`http://0.0.0.0:3000/papi${path}`, { ...rest, headers }),
      path.slice(1).split("/"),
      config,
      upstream as unknown as typeof fetch,
    ).then((res) => ({ res, upstream }));
  }

  it("forwards with the session as the bearer and says how long it has left", async () => {
    const { res, upstream } = await call("/v1/whoami");
    expect(res.status).toBe(200);
    expect(String(upstream.mock.calls[0]![0])).toBe(`${API}/v1/whoami`);
    expect(
      new Headers(upstream.mock.calls[0]![1]!.headers).get("authorization"),
    ).toBe(`Bearer ${TOKEN}`);
    const left = Number(res.headers.get("x-foundry-session-expires-in"));
    expect(left).toBeGreaterThan(3500);
    expect(left).toBeLessThanOrEqual(3600);
  });

  it("is unauthenticated without a session", async () => {
    const { res, upstream } = await call("/v1/whoami", { cookie: null });
    expect(res.status).toBe(401);
    expect(upstream).not.toHaveBeenCalled();
  });

  it("signs out when the API refuses the session", async () => {
    const { res } = await call("/v1/whoami", {}, () =>
      Response.json({ code: 16 }, { status: 401 }),
    );
    expect(res.status).toBe(401);
    expect(cookieHeader(res).join("\n")).toMatch(
      /__Host-foundry-session=; .*Max-Age=0/,
    );
  });

  it("takes role changes and removal, with CSRF", async () => {
    const csrf = createCsrfToken(config.secret, teamSessionId(TOKEN));
    const { res, upstream } = await call("/v1/workspaces/ws_1/members/usr_2", {
      method: "DELETE",
      cookie: `${session}; __Host-foundry-csrf=${csrf}`,
      headers: { "x-helix-csrf": csrf },
    });
    expect(res.status).toBe(200);
    expect(upstream.mock.calls[0]![1]!.method).toBe("DELETE");
  });

  it("ends a graph read at the API once its browser has gone", async () => {
    const csrf = createCsrfToken(config.secret, teamSessionId(TOKEN));
    const gone = new AbortController();
    const { upstream } = await call(
      "/v1/workspaces/ws_1/foundry/ontologies/ont_1/loads/load_1:read",
      {
        method: "POST",
        body: "{}",
        signal: gone.signal,
        cookie: `${session}; __Host-foundry-csrf=${csrf}`,
        headers: { "x-helix-csrf": csrf },
      },
    );
    const { signal } = upstream.mock.calls[0]![1]!;
    expect(signal!.aborted).toBe(false);
    gone.abort();
    expect(signal!.aborted).toBe(true);
  });

  it("refuses a removal without a CSRF token", async () => {
    const { res, upstream } = await call("/v1/workspaces/ws_1/members/usr_2", {
      method: "DELETE",
    });
    expect(res.status).toBe(403);
    expect(upstream).not.toHaveBeenCalled();
  });

  it("answers its own name only, in any case", async () => {
    const ok = await call("/v1/whoami", { host: "FOUNDRY.ACME.COM" });
    expect(ok.res.status).toBe(200);
    expect(ok.upstream).toHaveBeenCalledTimes(1);

    for (const host of ["10.0.0.5:3000", "foundry.acme.com:3000"]) {
      const { res, upstream } = await call("/v1/whoami", { host });
      expect(res.status).toBe(403);
      expect((await res.json()).code).toBe("HOST_REJECTED");
      expect(upstream).not.toHaveBeenCalled();
    }
  });
});

describe("POST /auth/logout", () => {
  const logout = (headers: Record<string, string>) =>
    new Request("http://0.0.0.0:3000/auth/logout", {
      method: "POST",
      headers: { host: "foundry.acme.com", origin: SITE, ...headers },
    });

  it("ends the session at the API and here", async () => {
    const csrf = createCsrfToken(config.secret, teamSessionId(TOKEN));
    const fetch = api({ status: 204 });
    const res = await teamLogoutResponse(
      logout({
        cookie: `${session}; __Host-foundry-csrf=${csrf}`,
        "x-helix-csrf": csrf,
      }),
      config,
      fetch as never,
    );
    expect(res.status).toBe(200);
    expect(await res.json()).toEqual({ logoutUrl: "/login" });
    expect(String(fetch.mock.calls[0]![0])).toBe(`${API}/v1/team/sign-out`);
    expect(headerOf(fetch, "x-foundry-session")).toBe(TOKEN);
    expect(headerOf(fetch, "authorization")).toBe(`Bearer ${SITE_TOKEN}`);
    expect(cookieHeader(res).join("\n")).toMatch(/__Host-foundry-session=; /);
  });

  it("ends nothing without the session's CSRF token", async () => {
    const fetch = api();
    const res = await teamLogoutResponse(
      logout({ cookie: session }),
      config,
      fetch as never,
    );
    expect(res.status).toBe(403);
    expect(fetch).not.toHaveBeenCalled();
  });

  it("refuses another origin", async () => {
    const res = await teamLogoutResponse(
      new Request("http://0.0.0.0:3000/auth/logout", {
        method: "POST",
        headers: { host: "foundry.acme.com", origin: "https://evil.example" },
      }),
      config,
      api() as never,
    );
    expect(res.status).toBe(403);
  });
});
