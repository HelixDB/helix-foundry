import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { NextRequest, type NextResponse } from "next/server";
import {
  loginFlowId,
  openLoginTransaction,
  sealLoginTransaction,
  type LoginTransaction,
} from "@/server/login-transaction";
import { refusal, sentence, type PasswordAction } from "@/server/password";
import { exchangeFailure, verifyFailure } from "@/server/sign-in";
import { readInvitation } from "@/shared/invitation";

// The callback's two answers without tokens, over a stubbed WFE and AuthKit:
// WorkOS emailing a code (the callback keeps the login, /auth/verify-email
// takes the code) and the email's company requiring its single sign-on (a
// new login through it, once). And signing in with an email and password
// (/auth/password/*), which takes the same two detours.

const saveSession = vi.fn(),
  getUser = vi.fn();
vi.mock("@workos-inc/authkit-nextjs", () => ({
  getWorkOS: () => ({ userManagement: { getUser } }),
  saveSession: (...a: unknown[]) => saveSession(...a),
}));
vi.mock("next/server", async (original) => ({
  ...(await original<typeof import("next/server")>()),
  after: vi.fn(),
}));

const SITE = "http://localhost:3000",
  WFE = "http://localhost:4010",
  PASSWORD = "p".repeat(40),
  PREFIX = "foundry-login-",
  STATE = "s".repeat(43),
  SESSION = "a".repeat(40);
const flow = loginFlowId(STATE)!,
  cookie = PREFIX + flow;

// A WorkOS access token, for its subject only.
const accessToken = `h.${Buffer.from(JSON.stringify({ sub: "user_1" })).toString("base64url")}.s`;

type Call = { path: string; body: Record<string, unknown> };
let calls: Call[];
let answers: Record<string, (body: Record<string, unknown>) => Response>;

beforeEach(() => {
  vi.stubEnv("HELIX_WFE_ORIGIN", WFE);
  vi.stubEnv("NEXT_PUBLIC_WORKOS_REDIRECT_URI", `${SITE}/login/callback`);
  vi.stubEnv("WORKOS_CLIENT_ID", "client_1");
  vi.stubEnv("WORKOS_API_KEY", "sk_test");
  vi.stubEnv("WORKOS_COOKIE_PASSWORD", PASSWORD);
  vi.stubEnv("HELIX_CSRF_SECRET", "c".repeat(40));
  vi.stubEnv("WORKOS_COOKIE_NAME", "foundry-session");
  vi.stubEnv("WORKOS_COOKIE_DOMAIN", "");
  calls = [];
  answers = {};
  getUser.mockResolvedValue({ id: "user_1", email: "ada@example.com" });
  saveSession.mockReset();
  vi.stubGlobal(
    "fetch",
    vi.fn(async (input: URL | string, init?: RequestInit) => {
      const path = new URL(input).pathname,
        body = JSON.parse(String(init?.body ?? "{}"));
      calls.push({ path, body });
      const reply = answers[path];
      if (!reply) throw new Error(`unexpected WFE call ${path}`);
      return reply(body);
    }),
  );
});
afterEach(() => {
  vi.unstubAllEnvs();
  vi.unstubAllGlobals();
});

const json = (body: unknown, status = 200) => Response.json(body, { status });
const grpc = (code: number, status: number) =>
  json({ code, message: "refused", details: [] }, status);

function loginCookie(transaction: Partial<LoginTransaction> = {}) {
  return sealLoginTransaction(
    { sessionId: SESSION, returnPath: "/data", ...transaction },
    PASSWORD,
  )!;
}

function request(
  path: string,
  init: { method?: string; body?: unknown; cookies?: string; origin?: string },
) {
  const headers = new Headers();
  if (init.cookies) headers.set("cookie", init.cookies);
  if (init.origin !== undefined) headers.set("origin", init.origin);
  if (init.body !== undefined) headers.set("content-type", "application/json");
  return new NextRequest(new URL(path, SITE), {
    method: init.method ?? "GET",
    headers,
    ...(init.body !== undefined && { body: JSON.stringify(init.body) }),
  });
}

const callback = async (sealed = loginCookie()) => {
  const { GET } = await import("@/app/login/callback/route");
  return GET(
    request(`/login/callback?code=c0de&state=${STATE}`, {
      cookies: `${cookie}=${sealed}`,
    }),
  );
};

const verify = async (body: unknown, sealed: string, origin = SITE) => {
  const { POST } = await import("@/app/auth/verify-email/route");
  return POST(
    request("/auth/verify-email", {
      method: "POST",
      body,
      origin,
      cookies: `${cookie}=${sealed}`,
    }),
  );
};

/** The value `response` sets `name` to, or "" when it expires it. */
const setCookie = (response: NextResponse | Response, name: string) =>
  (response as NextResponse).cookies.get(name)?.value;

describe("an exchange WorkOS wants the emailed code for", () => {
  beforeEach(() => {
    answers["/v1/auth/exchange"] = () =>
      json({ email: "grace@example.com", emailVerificationRequired: true });
  });

  it("keeps the sign-in and asks for the code", async () => {
    const res = await callback();
    expect(res.status).toBe(303);
    expect(res.headers.get("location")).toBe(
      `${SITE}/login/verify?flow=${flow}`,
    );
    const kept = openLoginTransaction(setCookie(res, cookie)!, PASSWORD);
    expect(kept).toEqual({
      sessionId: SESSION,
      returnPath: "/data",
      verifyEmail: "grace@example.com",
    });
    expect(saveSession).not.toHaveBeenCalled();

    // The page reads which address it waits for.
    const { GET } = await import("@/app/auth/verify-email/route");
    const waiting = await GET(
      request(`/auth/verify-email?flow=${flow}`, {
        cookies: `${cookie}=${setCookie(res, cookie)}`,
      }),
    );
    expect(waiting.headers.get("cache-control")).toBe("no-store");
    expect(await waiting.json()).toEqual({
      email: "grace@example.com",
      returnTo: "/data",
    });
  });

  it("signs in once the code is right, keeping the sign-in for a wrong one", async () => {
    const sealed = loginCookie({ verifyEmail: "grace@example.com" });
    answers["/v1/auth/verify-email"] = (body) =>
      body.code === "424242"
        ? json({ accessToken, refreshToken: "rt_1" })
        : grpc(3, 400);

    const wrong = await verify({ flow, code: "111111" }, sealed);
    expect(wrong.status).toBe(400);
    expect(await wrong.json()).toEqual({ error: "code" });
    expect(setCookie(wrong, cookie)).toBeUndefined();

    const right = await verify({ flow, code: " 424 242 " }, sealed);
    expect(await right.json()).toEqual({ redirectTo: "/data" });
    expect(setCookie(right, cookie)).toBe("");
    expect(calls.at(-1)).toEqual({
      path: "/v1/auth/verify-email",
      body: { sessionId: SESSION, code: "424242" },
    });
    expect(saveSession).toHaveBeenCalledWith(
      {
        accessToken,
        refreshToken: "rt_1",
        user: { id: "user_1", email: "ada@example.com" },
      },
      expect.anything(),
    );
  });

  it.each([
    [grpc(16, 401), "/login?error=verify&return_to=%2Fdata"],
    [grpc(7, 403), "/login?error=denied&return_to=%2Fdata"],
  ])(
    "ends the sign-in when the WFE no longer can (%#)",
    async (reply, redirectTo) => {
      answers["/v1/auth/verify-email"] = () => reply;
      const res = await verify(
        { flow, code: "424242" },
        loginCookie({ verifyEmail: "" }),
      );
      expect(await res.json()).toEqual({ redirectTo });
      expect(setCookie(res, cookie)).toBe("");
    },
  );

  it("says to try again while the WFE is away", async () => {
    answers["/v1/auth/verify-email"] = () => grpc(14, 503);
    const res = await verify(
      { flow, code: "424242" },
      loginCookie({ verifyEmail: "" }),
    );
    expect(res.status).toBe(503);
    expect(await res.json()).toEqual({ error: "unavailable" });
    expect(setCookie(res, cookie)).toBeUndefined();
  });

  it("checks no code for a sign-in that isn't waiting for one, or another origin", async () => {
    const notWaiting = await verify({ flow, code: "424242" }, loginCookie());
    expect(await notWaiting.json()).toEqual({
      redirectTo: "/login?error=verify&return_to=%2Fdata",
    });
    const forged = await verify(
      { flow, code: "424242" },
      loginCookie({ verifyEmail: "" }),
      "https://evil.example",
    );
    expect(forged.status).toBe(403);
    expect(calls).toEqual([]);
  });
});

describe("an exchange whose company requires single sign-on", () => {
  const SSO_URL = `${WFE}/mock/authorize?state=${"t".repeat(43)}`;
  beforeEach(() => {
    answers["/v1/auth/exchange"] = () =>
      json({ email: "grace@sso.example", ssoRequired: true });
    answers["/v1/auth/login:start"] = () =>
      json({ url: SSO_URL, sessionId: "b".repeat(40) });
  });

  it("starts a sign-in through it, in place of the first", async () => {
    const res = await callback();
    expect(res.status).toBe(303);
    expect(res.headers.get("location")).toBe(SSO_URL);
    expect(calls.at(-1)).toEqual({
      path: "/v1/auth/login:start",
      body: {
        redirectUri: `${SITE}/login/callback`,
        provider: "AUTH_PROVIDER_SSO",
        application: "AUTH_APPLICATION_FOUNDRY",
        email: "grace@sso.example",
      },
    });
    const next = PREFIX + loginFlowId("t".repeat(43));
    expect(openLoginTransaction(setCookie(res, next)!, PASSWORD)).toEqual({
      sessionId: "b".repeat(40),
      returnPath: "/data",
      sso: true,
    });
    expect(setCookie(res, cookie)).toBe("");
  });

  it("stops when the single sign-on is refused for it too", async () => {
    const res = await callback(loginCookie({ sso: true }));
    expect(res.headers.get("location")).toBe(
      `${SITE}/login?error=sso&return_to=%2Fdata`,
    );
    expect(calls.map((c) => c.path)).toEqual(["/v1/auth/exchange"]);
  });

  it("says so when the WFE can't start it", async () => {
    answers["/v1/auth/login:start"] = () => grpc(9, 400);
    const res = await callback();
    expect(res.headers.get("location")).toBe(
      `${SITE}/login?error=sso&return_to=%2Fdata`,
    );
  });
});

describe("a callback that fails", () => {
  const signedIn = () =>
    json({ accessToken, refreshToken: "r", email: "ada@example.com" });
  const at = async (path: string, cookies?: string) => {
    const { GET } = await import("@/app/login/callback/route");
    return GET(request(path, { cookies }));
  };
  const reason = (res: Response) =>
    new URL(res.headers.get("location")!).searchParams.get("error");

  it("says the provider declined, and drops its sign-in", async () => {
    const res = await at(
      `/login/callback?error=access_denied&state=${STATE}`,
      `${cookie}=${loginCookie()}`,
    );
    expect(reason(res)).toBe("provider_error");
    expect(setCookie(res, cookie)).toBe("");
    expect(calls).toEqual([]);
  });

  it.each([
    ["no code", `/login/callback?state=${STATE}`, "missing_code"],
    ["no state", "/login/callback?code=c0de", "missing_code"],
    [
      "a state too long to name a sign-in",
      `/login/callback?code=c0de&state=${"s".repeat(2049)}`,
      "invalid_state",
    ],
    [
      "no cookie for its sign-in",
      `/login/callback?code=c0de&state=${STATE}`,
      "missing_flow_cookie",
    ],
  ])("says so for %s", async (_, path, why) => {
    expect(reason(await at(path))).toBe(why);
    expect(calls).toEqual([]);
  });

  it.each([
    ["tampered", () => loginCookie().slice(0, -2) + "xx"],
    [
      "out of time",
      () =>
        sealLoginTransaction(
          { sessionId: SESSION, returnPath: "/data" },
          PASSWORD,
          Date.now() - 11 * 60 * 1000,
        )!,
    ],
  ])("refuses a %s cookie", async (_, sealed) => {
    const res = await at(
      `/login/callback?code=c0de&state=${STATE}`,
      `${cookie}=${sealed()}`,
    );
    expect(reason(res)).toBe("flow_cookie_invalid");
    expect(setCookie(res, cookie)).toBe("");
    expect(calls).toEqual([]);
  });

  it.each([
    [
      "the WFE no longer holds the sign-in",
      () =>
        json(
          {
            code: 16,
            message: "login session expired or unknown — start a new login",
          },
          401,
        ),
      "login_session_unknown",
    ],
    [
      "the state isn't the sign-in's",
      () => json({ code: 16, message: "state mismatch" }, 401),
      "state_mismatch",
    ],
    ["WorkOS refuses the code", () => grpc(3, 400), "code_exchange_failed"],
    ["the WFE is away", () => grpc(14, 503), "exchange_unavailable"],
    [
      "a proxy answers for the WFE",
      () => new Response("bad gateway", { status: 502 }),
      "exchange_unavailable",
    ],
    ["the email isn't let in", () => grpc(7, 403), "denied"],
    [
      "the WFE can't be reached",
      () => {
        throw new TypeError("fetch failed");
      },
      "exchange_unavailable",
    ],
  ])("says why when %s", async (_, answer, why) => {
    answers["/v1/auth/exchange"] = answer;
    const res = await callback();
    expect(reason(res)).toBe(why);
    expect(setCookie(res, cookie)).toBe("");
  });

  it("says when the emailed code's sign-in can't be kept", async () => {
    answers["/v1/auth/exchange"] = () =>
      json({ email: "no-at-sign", emailVerificationRequired: true });
    expect(reason(await callback())).toBe("verify_start_failed");
  });

  it("says when WorkOS doesn't know the user it signed in", async () => {
    answers["/v1/auth/exchange"] = signedIn;
    getUser.mockRejectedValue(new Error("not found"));
    const res = await callback();
    expect(reason(res)).toBe("session_failed");
    expect(saveSession).not.toHaveBeenCalled();
  });

  it("signs in when nothing fails", async () => {
    answers["/v1/auth/exchange"] = signedIn;
    const res = await callback();
    expect(res.headers.get("location")).toBe(`${SITE}/data`);
    expect(saveSession).toHaveBeenCalledOnce();
    // Signed in, an invitation this browser held is spent.
    expect(setCookie(res, "foundry-invite")).toBe("");
  });
});

describe("exchangeFailure", () => {
  it.each([
    [403, { code: 7, message: "refused" }, "denied"],
    [400, { code: 7 }, "denied"],
    [503, { code: 14 }, "exchange_unavailable"],
    [400, { code: 14 }, "exchange_unavailable"],
    [502, null, "exchange_unavailable"],
    [
      401,
      {
        code: 16,
        message: "login session expired or unknown — start a new login",
      },
      "login_session_unknown",
    ],
    [401, { code: 16, message: "state mismatch" }, "state_mismatch"],
    [
      401,
      { code: 16, message: "exchange: invalid_grant" },
      "code_exchange_failed",
    ],
    [401, { code: 16 }, "code_exchange_failed"],
    [400, { code: 3, message: "state mismatch" }, "code_exchange_failed"],
    [400, { code: 9 }, "code_exchange_failed"],
    [400, "not json", "code_exchange_failed"],
  ] as const)("reads %s %o as %s", (status, body, failure) => {
    expect(exchangeFailure(status, body)).toBe(failure);
  });
});

describe("verifyFailure", () => {
  it.each([
    [400, { code: 3 }, "code"],
    [401, { code: 16 }, "expired"],
    [400, { code: 9 }, "expired"],
    [403, { code: 7 }, "denied"],
    [503, { code: 14 }, "unavailable"],
    [502, null, "unavailable"],
    [400, "not json", "expired"],
  ] as const)("reads %s %o as %s", (status, body, failure) => {
    expect(verifyFailure(status, body)).toBe(failure);
  });
});

const passwordRoutes = {
  "sign-in": () => import("@/app/auth/password/sign-in/route"),
  "sign-up": () => import("@/app/auth/password/sign-up/route"),
  forgot: () => import("@/app/auth/password/forgot/route"),
  reset: () => import("@/app/auth/password/reset/route"),
  "complete-invitation": () =>
    import("@/app/auth/password/complete-invitation/route"),
};

const password = async (
  action: PasswordAction,
  body: unknown,
  init: { origin?: string; raw?: string; cookies?: string } = {},
) => {
  const { POST } = await passwordRoutes[action]();
  const headers = new Headers({
    "content-type": "application/json",
    origin: init.origin ?? SITE,
  });
  if (init.cookies) headers.set("cookie", init.cookies);
  return POST(
    new NextRequest(new URL(`/auth/password/${action}`, SITE), {
      method: "POST",
      headers,
      body: init.raw ?? JSON.stringify(body),
    }),
  );
};

describe("signing in with a password", () => {
  const form = {
    email: " ada@example.com ",
    password: "correct-horse-battery",
    returnTo: "/data",
  };

  it("signs in as the Foundry application and returns to the page", async () => {
    answers["/v1/auth/password:sign-in"] = () =>
      json({ accessToken, refreshToken: "rt_1", email: "ada@example.com" });
    const res = await password("sign-in", form);
    expect(res.status).toBe(200);
    expect(res.headers.get("cache-control")).toBe("no-store");
    expect(await res.json()).toEqual({ redirectTo: "/data" });
    expect(calls).toEqual([
      {
        path: "/v1/auth/password:sign-in",
        body: {
          email: "ada@example.com",
          password: "correct-horse-battery",
          application: "AUTH_APPLICATION_FOUNDRY",
        },
      },
    ]);
    expect(saveSession).toHaveBeenCalledWith(
      {
        accessToken,
        refreshToken: "rt_1",
        user: { id: "user_1", email: "ada@example.com" },
      },
      expect.anything(),
    );
  });

  it.each([["//evil.example"], ["https://evil.example"], [42], [undefined]])(
    "lands on / for a return path that isn't one (%o)",
    async (returnTo) => {
      answers["/v1/auth/password:sign-in"] = () =>
        json({ accessToken, refreshToken: "rt_1" });
      const res = await password("sign-in", { ...form, returnTo });
      expect(await res.json()).toEqual({ redirectTo: "/" });
    },
  );

  it.each([
    [grpc(16, 401), 401, { error: "credentials" }],
    [grpc(7, 403), 403, { error: "denied" }],
    [grpc(14, 503), 503, { error: "unavailable" }],
    [
      json({ code: 8, message: "slow down" }, 429),
      503,
      { error: "unavailable" },
    ],
    [
      json({ code: 3, message: "password is too long" }, 400),
      400,
      { error: "refused", message: "Password is too long." },
    ],
  ])("says why the WFE refused it (%#)", async (reply, status, body) => {
    answers["/v1/auth/password:sign-in"] = () => reply;
    const res = await password("sign-in", form);
    expect(res.status).toBe(status);
    expect(await res.json()).toEqual(body);
    expect(saveSession).not.toHaveBeenCalled();
  });

  it("says sign-in is away when the WFE can't be reached or WorkOS doesn't know the user", async () => {
    answers["/v1/auth/password:sign-in"] = () => {
      throw new TypeError("fetch failed");
    };
    expect(await (await password("sign-in", form)).json()).toEqual({
      error: "unavailable",
    });
    answers["/v1/auth/password:sign-in"] = () =>
      json({ accessToken, refreshToken: "rt_1" });
    getUser.mockRejectedValueOnce(new Error("not found"));
    const res = await password("sign-in", form);
    expect(res.status).toBe(503);
    expect(saveSession).not.toHaveBeenCalled();
  });

  it("keeps the sign-in for the emailed code, which /auth/verify-email then takes", async () => {
    answers["/v1/auth/password:sign-in"] = () =>
      json({
        email: "grace@example.com",
        emailVerificationRequired: true,
        sessionId: SESSION,
      });
    const res = await password("sign-in", form);
    const kept = PREFIX + loginFlowId(SESSION)!;
    expect(await res.json()).toEqual({
      redirectTo: `/login/verify?flow=${loginFlowId(SESSION)}`,
    });
    const sealed = setCookie(res, kept)!;
    expect(openLoginTransaction(sealed, PASSWORD)).toEqual({
      sessionId: SESSION,
      returnPath: "/data",
      verifyEmail: "grace@example.com",
    });
    expect(saveSession).not.toHaveBeenCalled();

    answers["/v1/auth/verify-email"] = () =>
      json({ accessToken, refreshToken: "rt_2" });
    const { POST } = await import("@/app/auth/verify-email/route");
    const verified = await POST(
      request("/auth/verify-email", {
        method: "POST",
        body: { flow: loginFlowId(SESSION), code: "424242" },
        origin: SITE,
        cookies: `${kept}=${sealed}`,
      }),
    );
    expect(await verified.json()).toEqual({ redirectTo: "/data" });
    expect(calls.at(-1)).toEqual({
      path: "/v1/auth/verify-email",
      body: { sessionId: SESSION, code: "424242" },
    });
  });

  it("refuses a code detour without a session to keep", async () => {
    answers["/v1/auth/password:sign-in"] = () =>
      json({ email: "grace@example.com", emailVerificationRequired: true });
    const res = await password("sign-in", form);
    expect(res.status).toBe(503);
    expect(await res.json()).toEqual({ error: "unavailable" });
  });

  it("goes through the company's single sign-on when it requires it", async () => {
    const SSO_URL = `${WFE}/mock/authorize?state=${"t".repeat(43)}`;
    answers["/v1/auth/password:sign-in"] = () =>
      json({ email: "grace@sso.example", ssoRequired: true });
    answers["/v1/auth/login:start"] = () =>
      json({ url: SSO_URL, sessionId: "b".repeat(40) });
    const res = await password("sign-in", form);
    expect(await res.json()).toEqual({ redirectTo: SSO_URL });
    expect(calls.at(-1)?.body).toMatchObject({
      provider: "AUTH_PROVIDER_SSO",
      email: "grace@sso.example",
    });
    const next = PREFIX + loginFlowId("t".repeat(43));
    expect(openLoginTransaction(setCookie(res, next)!, PASSWORD)).toEqual({
      sessionId: "b".repeat(40),
      returnPath: "/data",
      sso: true,
    });

    answers["/v1/auth/login:start"] = () => grpc(9, 400);
    const refused = await password("sign-in", form);
    expect(await refused.json()).toEqual({
      redirectTo: "/login?error=sso&return_to=%2Fdata",
    });
  });

  it.each([
    ["another origin", { origin: "https://evil.example" }, 403],
    ["a body too large", { raw: JSON.stringify({ x: "x".repeat(5000) }) }, 400],
    ["a body that isn't an object", { raw: "[1]" }, 400],
    ["a body that isn't JSON", { raw: "email=a" }, 400],
  ])("refuses %s without calling the WFE", async (_, init, status) => {
    const res = await password("sign-in", form, init);
    expect(res.status).toBe(status);
    expect(calls).toEqual([]);
  });

  it.each([
    [{ ...form, email: "ada" }, "Enter your email."],
    [{ ...form, email: "a@".padEnd(321, "x") }, "Enter your email."],
    [{ ...form, password: "" }, "Enter a password."],
    [{ ...form, password: 7 }, "Enter a password."],
  ])(
    "asks for what's missing without calling the WFE (%#)",
    async (body, message) => {
      const res = await password("sign-in", body);
      expect(res.status).toBe(400);
      expect(await res.json()).toEqual({ error: "refused", message });
      expect(calls).toEqual([]);
    },
  );

  it("says sign-in is away while the site isn't set up for it", async () => {
    vi.stubEnv("WORKOS_COOKIE_PASSWORD", "");
    const res = await password("sign-in", form);
    expect(res.status).toBe(503);
    expect(calls).toEqual([]);
  });
});

describe("creating an account with a password", () => {
  const form = {
    name: "  Grace  Brewster Hopper ",
    email: "grace@example.com",
    password: "a-long-password",
  };

  it("names the user and signs in", async () => {
    answers["/v1/auth/password:sign-up"] = () =>
      json({ accessToken, refreshToken: "rt_1" });
    const res = await password("sign-up", form);
    expect(await res.json()).toEqual({ redirectTo: "/" });
    expect(calls[0]).toEqual({
      path: "/v1/auth/password:sign-up",
      body: {
        email: "grace@example.com",
        password: "a-long-password",
        firstName: "Grace",
        lastName: "Brewster Hopper",
        application: "AUTH_APPLICATION_FOUNDRY",
      },
    });
  });

  it("sends a one-word name as the first name only", async () => {
    answers["/v1/auth/password:sign-up"] = () =>
      json({ accessToken, refreshToken: "rt_1" });
    await password("sign-up", { ...form, name: "Grace" });
    expect(calls[0]?.body).not.toHaveProperty("lastName");
    expect(calls[0]?.body.firstName).toBe("Grace");
  });

  it.each([[""], ["   "], ["x".repeat(129)], [undefined]])(
    "asks for a name (%o)",
    async (name) => {
      const res = await password("sign-up", { ...form, name });
      expect(await res.json()).toEqual({
        error: "refused",
        message: "Enter your name.",
      });
      expect(calls).toEqual([]);
    },
  );

  it.each([
    [grpc(6, 409), 409, { error: "exists" }],
    [
      json(
        { code: 3, message: "Password must be at least 10 characters long." },
        400,
      ),
      400,
      {
        error: "refused",
        message: "Password must be at least 10 characters long.",
      },
    ],
    [
      json(
        {
          code: 16,
          message: "account created but sign-in failed; try signing in",
        },
        401,
      ),
      400,
      {
        error: "refused",
        message: "Account created but sign-in failed. Try signing in.",
      },
    ],
  ])("says why the WFE refused it (%#)", async (reply, status, body) => {
    answers["/v1/auth/password:sign-up"] = () => reply;
    const res = await password("sign-up", form);
    expect(res.status).toBe(status);
    expect(await res.json()).toEqual(body);
  });
});

describe("resetting a password", () => {
  it("asks the WFE to email the Foundry application's link", async () => {
    answers["/v1/auth/password:forgot"] = () => json({});
    const res = await password("forgot", { email: "ada@example.com" });
    expect(await res.json()).toEqual({ sent: true });
    expect(calls).toEqual([
      {
        path: "/v1/auth/password:forgot",
        body: {
          email: "ada@example.com",
          application: "AUTH_APPLICATION_FOUNDRY",
        },
      },
    ]);
  });

  it("asks for an email, and says when the WFE can't send one", async () => {
    const blank = await password("forgot", { email: "" });
    expect(await blank.json()).toEqual({
      error: "refused",
      message: "Enter your email.",
    });
    expect(calls).toEqual([]);
    answers["/v1/auth/password:forgot"] = () => grpc(14, 503);
    const away = await password("forgot", { email: "ada@example.com" });
    expect(away.status).toBe(503);
    answers["/v1/auth/password:forgot"] = () =>
      json({ code: 3, message: "a valid email is required" }, 400);
    expect(
      await (await password("forgot", { email: "ada@example" })).json(),
    ).toEqual({ error: "refused", message: "A valid email is required." });
  });

  const RESET = "foundry-reset",
    kept = (token: string) =>
      `${RESET}=${Buffer.from(token).toString("base64url")}`;

  it("keeps the emailed link's token out of the page's URL", async () => {
    const { GET } = await import("@/app/reset-password/route");
    const res = GET(request("/reset-password?token=tok%3B1", {}));
    expect(res.status).toBe(303);
    expect(res.headers.get("location")).toBe(`${SITE}/login/reset`);
    expect(res.headers.get("referrer-policy")).toBe("no-referrer");
    expect(res.headers.get("cache-control")).toBe("no-store");
    const cookie = (res as NextResponse).cookies.get(RESET)!;
    expect(Buffer.from(cookie.value, "base64url").toString()).toBe("tok;1");
    expect(cookie).toMatchObject({
      httpOnly: true,
      sameSite: "lax",
      path: "/",
    });

    // A link without one, or one too long, keeps what an earlier link kept.
    for (const q of ["", `?token=${"t".repeat(2049)}`]) {
      const other = GET(request(`/reset-password${q}`, {}));
      expect(other.headers.get("location")).toBe(`${SITE}/login/reset`);
      expect(setCookie(other, RESET)).toBeUndefined();
    }
  });

  it("sets the new password with the kept token, then forgets it", async () => {
    answers["/v1/auth/password:reset"] = () => json({});
    const res = await password(
      "reset",
      { password: "a-new-password", token: "ignored" },
      { cookies: kept("tok_1") },
    );
    expect(await res.json()).toEqual({ reset: true });
    expect(calls).toEqual([
      {
        path: "/v1/auth/password:reset",
        body: { token: "tok_1", newPassword: "a-new-password" },
      },
    ]);
    expect(setCookie(res, RESET)).toBe("");
    expect(saveSession).not.toHaveBeenCalled();
  });

  it("says why a reset was refused, keeping the token for another try", async () => {
    answers["/v1/auth/password:reset"] = () =>
      json({ code: 3, message: "reset link is invalid or expired" }, 400);
    const res = await password(
      "reset",
      { password: "p" },
      { cookies: kept("t") },
    );
    expect(await res.json()).toEqual({
      error: "refused",
      message: "Reset link is invalid or expired.",
    });
    expect(setCookie(res, RESET)).toBeUndefined();
    answers["/v1/auth/password:reset"] = () => grpc(14, 503);
    expect(
      (await password("reset", { password: "p" }, { cookies: kept("t") }))
        .status,
    ).toBe(503);
  });

  it("refuses without a kept token, or no password, without calling the WFE", async () => {
    const noToken = await password("reset", { password: "a-new-password" });
    expect(await noToken.json()).toEqual({
      error: "refused",
      message:
        "This reset link has run out. Ask for a new one, then open it in this browser.",
    });
    const noPassword = await password("reset", {}, { cookies: kept("t") });
    expect(await noPassword.json()).toEqual({
      error: "refused",
      message: "Enter a password.",
    });
    expect(calls).toEqual([]);
  });
});

describe("refusal and sentence", () => {
  it.each([
    ["sign-in", 16, "x", { error: "credentials" }],
    ["sign-up", 16, "x", { error: "refused", message: "X." }],
    ["sign-up", 6, "x", { error: "exists" }],
    ["sign-in", 6, "x", { error: "unavailable" }],
    ["reset", 7, "", { error: "denied" }],
    ["reset", 9, "gone", { error: "refused", message: "Gone." }],
    ["reset", 3, "  ", { error: "unavailable" }],
    ["forgot", 0, "teapot", { error: "unavailable" }],
  ] as const)("reads %s's %i %o", (action, code, message, answer) => {
    expect(refusal(action, code, message)).toEqual(answer);
  });

  it.each([
    ["reset link is invalid or expired", "Reset link is invalid or expired."],
    ["Already a sentence!", "Already a sentence!"],
    ["one; two;  three", "One. Two. Three."],
    ["x".repeat(400), `${"X" + "x".repeat(299)}.`],
  ])("makes %o a sentence", (message, text) => {
    expect(sentence(message)).toBe(text);
  });
});

describe("an emailed invitation", () => {
  const INVITE = "foundry-invite",
    TOKEN = "i".repeat(43),
    held = (q: string) => `${INVITE}=${Buffer.from(q).toString("base64url")}`,
    landing = async (q: string) => {
      const { GET } = await import("@/app/invited/complete/route");
      return GET(request(`/invited/complete?${q}`, {}));
    },
    state = async (cookies?: string) => {
      const { GET } = await import("@/app/auth/invited/route");
      return GET(request("/auth/invited", { cookies }));
    },
    login = async (q: string, cookies?: string) => {
      const { GET } = await import("@/app/auth/login/route");
      return GET(request(`/auth/login?${q}`, { cookies }));
    };

  it.each([
    ["workspace=Acme", { workspace: "acme" }],
    [
      `workspace=acme&invitation_session=${TOKEN}`,
      { workspace: "acme", session: { kind: "sign_in", id: TOKEN } },
    ],
    [
      `workspace=acme&password_setup=${TOKEN}&onboarding=invite-or-create`,
      { workspace: "acme", session: { kind: "password_setup", id: TOKEN } },
    ],
    ["", null],
    ["workspace=../acme", null],
    ["workspace=acme&workspace=globex", null],
    [`workspace=acme&invitation_session=short`, null],
    [
      `workspace=acme&invitation_session=${TOKEN}&password_setup=${TOKEN}`,
      null,
    ],
    [`workspace=acme&password_setup=${TOKEN}&password_setup=${TOKEN}`, null],
  ])("reads what the WFE's landing names (%s)", (q, invitation) => {
    expect(readInvitation(new URLSearchParams(q))).toEqual(invitation);
  });

  it("keeps the session out of the page's URL", async () => {
    const res = await landing(`workspace=acme&invitation_session=${TOKEN}`);
    expect(res.status).toBe(303);
    expect(res.headers.get("location")).toBe(`${SITE}/login/invited`);
    expect(res.headers.get("referrer-policy")).toBe("no-referrer");
    expect(res.headers.get("cache-control")).toBe("no-store");
    const kept = (res as NextResponse).cookies.get(INVITE)!;
    expect(kept).toMatchObject({ httpOnly: true, sameSite: "lax", path: "/" });
    expect(Buffer.from(kept.value, "base64url").toString()).toBe(
      `workspace=acme&invitation_session=${TOKEN}`,
    );
    // The page learns how to sign in, never the session.
    const answer = await (await state(`${INVITE}=${kept.value}`)).json();
    expect(answer).toEqual({
      invitation: { workspace: "acme", signIn: "sign_in" },
    });
  });

  it("opens the workspace of an invitation already accepted, through sign-in", async () => {
    const res = await landing("workspace=acme");
    expect(res.headers.get("location")).toBe(
      `${SITE}/login?return_to=%2F%3Fworkspace%3Dacme`,
    );
    expect(setCookie(res, INVITE)).toBeUndefined();
  });

  it("says a link that isn't one didn't work", async () => {
    const res = await landing("workspace=../x");
    expect(res.headers.get("location")).toBe(`${SITE}/login?error=invitation`);
  });

  it("holds nothing for a browser without the invitation, or a tampered one", async () => {
    for (const cookies of [
      undefined,
      `${INVITE}=!!!`,
      held("workspace=acme"),
      held(`workspace=..&invitation_session=${TOKEN}`),
    ])
      expect(await (await state(cookies)).json()).toEqual({ invitation: null });
  });

  it("carries the invitation's session on a provider's sign-in, once", async () => {
    answers["/v1/auth/login:start"] = () =>
      json({
        url: `https://auth.example.com/authorize?state=${STATE}`,
        sessionId: SESSION,
      });
    const res = await login(
      "provider=google&return_to=%2F%3Fworkspace%3Dacme&invitation=1",
      held(`workspace=acme&invitation_session=${TOKEN}`),
    );
    expect(res.status).toBe(307);
    expect(calls).toEqual([
      {
        path: "/v1/auth/login:start",
        body: {
          redirectUri: `${SITE}/login/callback`,
          provider: "AUTH_PROVIDER_GOOGLE",
          application: "AUTH_APPLICATION_FOUNDRY",
          invitationSession: TOKEN,
        },
      },
    ]);
    expect(
      openLoginTransaction(setCookie(res, cookie)!, PASSWORD)?.returnPath,
    ).toBe("/?workspace=acme");
    expect(setCookie(res, INVITE)).toBe("");
  });

  it("says the invitation ran out when this browser no longer holds it, or the WFE refuses it", async () => {
    // Held for a first password, not a sign-in's session: none to carry.
    for (const cookies of [
      undefined,
      held(`workspace=acme&password_setup=${TOKEN}`),
    ]) {
      const res = await login("provider=google&invitation=1", cookies);
      expect(res.headers.get("location")).toBe(
        `${SITE}/login?error=invitation`,
      );
    }
    expect(calls).toEqual([]);
    answers["/v1/auth/login:start"] = () => grpc(9, 400);
    const refused = await login(
      "provider=google&invitation=1",
      held(`workspace=acme&invitation_session=${TOKEN}`),
    );
    expect(refused.headers.get("location")).toBe(
      `${SITE}/login?error=invitation`,
    );
    expect(setCookie(refused, INVITE)).toBe("");
    // Without an invitation, a refusal is sign-in being away, as before.
    const plain = await login("provider=google");
    expect(plain.headers.get("location")).toBe(
      `${SITE}/login?error=unavailable`,
    );
    const odd = await login("provider=google&invitation=yes");
    expect(odd.headers.get("location")).toBe(`${SITE}/login?error=request`);
  });

  it("sets an invited account's first password and opens its workspace", async () => {
    answers["/v1/auth/password:complete-invitation"] = () =>
      json({ accessToken, refreshToken: "rt_1", email: "grace@example.com" });
    const res = await password(
      "complete-invitation",
      { name: "Grace Hopper", password: "a-new-password" },
      { cookies: held(`workspace=acme&password_setup=${TOKEN}`) },
    );
    expect(await res.json()).toEqual({ redirectTo: "/?workspace=acme" });
    expect(calls).toEqual([
      {
        path: "/v1/auth/password:complete-invitation",
        body: {
          session: TOKEN,
          password: "a-new-password",
          firstName: "Grace",
          lastName: "Hopper",
          application: "AUTH_APPLICATION_FOUNDRY",
        },
      },
    ]);
    expect(saveSession).toHaveBeenCalled();
    expect(setCookie(res, INVITE)).toBe("");
  });

  it("says why a first password was refused, without a call it can't make", async () => {
    const form = { name: "Grace", password: "a-new-password" };
    for (const cookies of [
      undefined,
      held(`workspace=acme&invitation_session=${TOKEN}`),
    ])
      expect(
        await (await password("complete-invitation", form, { cookies })).json(),
      ).toEqual({
        error: "refused",
        message:
          "This invitation link has run out. Open it again from the email.",
      });
    const setup = held(`workspace=acme&password_setup=${TOKEN}`);
    expect(
      await (
        await password(
          "complete-invitation",
          { ...form, name: " " },
          { cookies: setup },
        )
      ).json(),
    ).toEqual({ error: "refused", message: "Enter your name." });
    expect(calls).toEqual([]);
    answers["/v1/auth/password:complete-invitation"] = () =>
      json({ code: 9, message: "invitation password setup expired" }, 400);
    const res = await password("complete-invitation", form, {
      cookies: setup,
    });
    expect(res.status).toBe(400);
    expect(await res.json()).toEqual({
      error: "refused",
      message: "Invitation password setup expired.",
    });
    expect(saveSession).not.toHaveBeenCalled();
  });
});
