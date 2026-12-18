import { afterEach, describe, expect, it, vi } from "vitest";

// next.config.ts reads the environment once, when it loads: each case stubs
// it, then loads a fresh copy.
const config = async (env: Record<string, string | undefined>) => {
  for (const [name, value] of Object.entries(env)) vi.stubEnv(name, value);
  vi.resetModules();
  return (await import("../../next.config")).default;
};
const load = async (env: Record<string, string | undefined>) =>
  (await config(env)).env ?? {};

afterEach(() => vi.unstubAllEnvs());

describe("next.config.ts", () => {
  const dev = "https://ingest.dev.helix-db.com";
  const prod = "https://ingest.helix-db.com";

  it.each([
    { name: "dev", appEnv: "dev", mode: undefined, url: dev },
    { name: "an unset app env", appEnv: undefined, mode: undefined, url: dev },
    { name: "the mock", appEnv: "mock", mode: undefined, url: dev },
    { name: "prod", appEnv: "prod", mode: undefined, url: prod },
    {
      name: "prod, spaced and capitalised",
      appEnv: " Prod ",
      mode: undefined,
      url: prod,
    },
    { name: "local mode", appEnv: undefined, mode: "local", url: "" },
    { name: "local mode on dev", appEnv: "dev", mode: "local", url: "" },
    { name: "local mode on prod", appEnv: "prod", mode: "local", url: "" },
  ])(
    "sets NEXT_PUBLIC_HELIX_EVENTS_URL for $name",
    async ({ appEnv, mode, url }) => {
      const env = await load({
        NEXT_PUBLIC_APP_ENV: appEnv,
        NEXT_PUBLIC_FOUNDRY_MODE: mode,
      });
      expect(env.NEXT_PUBLIC_HELIX_EVENTS_URL).toBe(url);
    },
  );

  // Clay's HTTP API column sends no client_token, which prod's door still
  // requires, and a self-hosted build has no door: dev and the mock only.
  it.each([
    { name: "dev", appEnv: "dev", mode: undefined, on: "1" },
    { name: "the mock", appEnv: "mock", mode: undefined, on: "1" },
    {
      name: "an unset app env (e2e)",
      appEnv: undefined,
      mode: undefined,
      on: "1",
    },
    { name: "prod", appEnv: "prod", mode: undefined, on: "" },
    {
      name: "prod, spaced and capitalised",
      appEnv: " Prod ",
      mode: undefined,
      on: "",
    },
    { name: "local mode", appEnv: undefined, mode: "local", on: "" },
    { name: "local mode on dev", appEnv: "dev", mode: "local", on: "" },
    { name: "local mode on prod", appEnv: "prod", mode: "local", on: "" },
    { name: "team mode on dev", appEnv: "dev", mode: "team", on: "" },
    { name: "team mode on prod", appEnv: "prod", mode: "team", on: "" },
    { name: "team mode in the mock", appEnv: "mock", mode: "team", on: "" },
  ])("offers Clay in $name: '$on'", async ({ appEnv, mode, on }) => {
    const env = await load({
      NEXT_PUBLIC_APP_ENV: appEnv,
      NEXT_PUBLIC_FOUNDRY_MODE: mode,
    });
    expect(env.NEXT_PUBLIC_FOUNDRY_CLAY).toBe(on);
  });

  it.each([
    { name: "dev", appEnv: "dev", mode: undefined, on: "1" },
    { name: "prod", appEnv: " Prod ", mode: undefined, on: "1" },
    { name: "the mock", appEnv: "mock", mode: undefined, on: "1" },
    {
      name: "an unset app env (e2e)",
      appEnv: undefined,
      mode: undefined,
      on: "1",
    },
    { name: "local mode", appEnv: undefined, mode: "local", on: "1" },
    { name: "local mode on prod", appEnv: "prod", mode: "local", on: "1" },
  ])("offers Founder in $name: $on", async ({ appEnv, mode, on }) => {
    const env = await load({
      NEXT_PUBLIC_APP_ENV: appEnv,
      NEXT_PUBLIC_FOUNDRY_MODE: mode,
    });
    expect(env.NEXT_PUBLIC_FOUNDRY_ASSISTANT).toBe(on);
  });

  it.each([
    { name: "dev", appEnv: "dev", mode: undefined, on: "1" },
    { name: "the mock", appEnv: "mock", mode: undefined, on: "1" },
    {
      name: "an unset app env (e2e)",
      appEnv: undefined,
      mode: undefined,
      on: "1",
    },
    { name: "prod", appEnv: " Prod ", mode: undefined, on: "1" },
    { name: "local mode", appEnv: undefined, mode: "local", on: "" },
    { name: "local mode on dev", appEnv: "dev", mode: "local", on: "" },
  ])("offers connected apps in $name: '$on'", async ({ appEnv, mode, on }) => {
    const env = await load({
      NEXT_PUBLIC_APP_ENV: appEnv,
      NEXT_PUBLIC_FOUNDRY_MODE: mode,
    });
    expect(env.NEXT_PUBLIC_FOUNDRY_APPS).toBe(on);
  });

  // Databuddy's client id: each stamp's, only in a build for its own origin.
  // The "Foundry Dev" and "Foundry" sites in Databuddy.
  const DEV_ID = "a4288db1-0535-4fdd-8cae-bc525f19a172",
    PROD_ID = "81ea8e9c-0f0f-4696-885f-2fb34405e69b",
    LOCAL_ID = "a9289a6a-fb83-4fbb-80e3-41e080f65e13";
  const DEV_ORIGIN = "https://dev.foundry.helix-db.com",
    PROD_ORIGIN = "https://foundry.helix-db.com";
  it.each([
    {
      name: "dev",
      appEnv: "dev",
      mode: undefined,
      origin: DEV_ORIGIN,
      id: DEV_ID,
    },
    {
      name: "prod",
      appEnv: " Prod ",
      mode: undefined,
      origin: PROD_ORIGIN,
      id: PROD_ID,
    },
    {
      name: "prod's values on dev's origin",
      appEnv: "prod",
      mode: undefined,
      origin: DEV_ORIGIN,
      id: "",
    },
    {
      name: "pnpm dev",
      appEnv: "dev",
      mode: undefined,
      origin: "https://local.foundry.helix-db.com:3000",
      id: "",
    },
    {
      name: "pnpm docs:media",
      appEnv: "prod",
      mode: undefined,
      origin: "http://localhost:3100",
      id: "",
    },
    {
      name: "the mock",
      appEnv: "mock",
      mode: undefined,
      origin: "http://localhost:3100",
      id: "",
    },
    {
      name: "an unset app env",
      appEnv: undefined,
      mode: undefined,
      origin: PROD_ORIGIN,
      id: "",
    },
    {
      name: "no redirect URI",
      appEnv: "prod",
      mode: undefined,
      origin: undefined,
      id: "",
    },
    {
      name: "neither",
      appEnv: undefined,
      mode: undefined,
      origin: undefined,
      id: "",
    },
    {
      // The Dockerfile's build: Foundry Local, whose site forwards the
      // events (src/server/telemetry.ts).
      name: "a local install's image",
      appEnv: undefined,
      mode: "local",
      origin: undefined,
      id: LOCAL_ID,
    },
    {
      name: "local mode on prod",
      appEnv: "prod",
      mode: "local",
      origin: PROD_ORIGIN,
      id: LOCAL_ID,
    },
    {
      name: "local mode against the mock",
      appEnv: "mock",
      mode: "local",
      origin: undefined,
      id: "",
    },
  ])(
    "sets NEXT_PUBLIC_DATABUDDY_CLIENT_ID for $name",
    async ({ appEnv, mode, origin, id }) => {
      const env = await load({
        NEXT_PUBLIC_APP_ENV: appEnv,
        NEXT_PUBLIC_FOUNDRY_MODE: mode,
        NEXT_PUBLIC_WORKOS_REDIRECT_URI: origin && `${origin}/login/callback`,
      });
      expect(env.NEXT_PUBLIC_DATABUDDY_CLIENT_ID).toBe(id);
      // BotID on the reminder form runs where a stamp's own Databuddy site
      // loads, and only there: never in a local build, which has its own.
      expect(env.NEXT_PUBLIC_BOTID).toBe(id && mode !== "local" ? "1" : "");
    },
  );

  // BotID's client reaches Vercel through this origin: without the
  // rewrites (botid/next/config's withBotId) every check says bot. They go
  // before the app's own routes, beside foundry.new's.
  it.each([
    ["dev's stamp", "dev", "https://dev.foundry.helix-db.com", true],
    ["prod's stamp", "prod", "https://foundry.helix-db.com", true],
    ["pnpm dev", "dev", "https://local.foundry.helix-db.com:3000", false],
    ["the mock", "mock", "http://localhost:3100", false],
  ])("rewrites BotID's paths for %s: %s", async (_, appEnv, origin, on) => {
    const built = await config({
      NEXT_PUBLIC_APP_ENV: appEnv,
      NEXT_PUBLIC_FOUNDRY_MODE: undefined,
      NEXT_PUBLIC_WORKOS_REDIRECT_URI: `${origin}/login/callback`,
    });
    const rewrites = built.rewrites ? await built.rewrites() : [];
    const before = Array.isArray(rewrites)
      ? rewrites
      : (rewrites.beforeFiles ?? []);
    const sources = before.map((r) => r.source);
    expect(sources).toContain("/");
    expect(sources.some((s) => s.endsWith("/a-4-a/c.js"))).toBe(on);
    const headers = (await built.headers?.()) ?? [];
    expect(headers.length).toBe(on ? 3 : 2);
  });

  it("sends no referrer from a published dashboard's page, and keeps it from search and caches", async () => {
    const built = await config({ NEXT_PUBLIC_APP_ENV: "prod" });
    const share = ((await built.headers?.()) ?? []).find(
      (h) => h.source === "/share/:path*",
    );
    expect(share?.headers).toEqual([
      { key: "Referrer-Policy", value: "no-referrer" },
      { key: "X-Robots-Tag", value: "noindex, nofollow" },
      { key: "Cache-Control", value: "no-store" },
    ]);
  });

  it("names an origin the prompt can append a path to", async () => {
    const url = (await load({ NEXT_PUBLIC_APP_ENV: "dev" }))
      .NEXT_PUBLIC_HELIX_EVENTS_URL!;
    expect(new URL(url).origin).toBe(url);
  });

  // foundry.new (src/shared/setup-host.ts): `/` is the setup prompt, the
  // rest is the product's site; no other host is touched.
  it("serves the setup prompt on foundry.new, and sends the rest to the site", async () => {
    const next = await config({});
    const host = [{ type: "host", value: "foundry.new" }];
    expect(await next.redirects?.()).toEqual([
      {
        source: "/:path+",
        has: host,
        destination: "https://foundry.helix-db.com/:path+",
        permanent: false,
      },
    ]);
    expect(await next.rewrites?.()).toEqual({
      beforeFiles: [{ source: "/", has: host, destination: "/setup.md" }],
      afterFiles: [],
      fallback: [],
    });
  });
});

// A team build (src/shared/deployment.ts): a company's own install, which
// reaches none of Helix's services, whatever stamp's env it is built with.
describe("next.config.ts in a team build", () => {
  it.each(["dev", "prod", "mock", undefined])(
    "takes nothing of Helix's (app env %s)",
    async (appEnv) => {
      const next = await config({
        NEXT_PUBLIC_APP_ENV: appEnv,
        NEXT_PUBLIC_FOUNDRY_MODE: "team",
        NEXT_PUBLIC_WORKOS_REDIRECT_URI:
          "https://foundry.helix-db.com/login/callback",
      });
      expect(next.output).toBe("standalone");
      expect(next.env).toMatchObject({
        NEXT_PUBLIC_HELIX_EVENTS_URL: "",
        NEXT_PUBLIC_DATABUDDY_CLIENT_ID: "",
        NEXT_PUBLIC_FOUNDRY_APPS: "",
        NEXT_PUBLIC_HELIX_MCP_URL: "",
        NEXT_PUBLIC_SAMPLE_DB_HOST: "",
        NEXT_PUBLIC_DEFAULT_WORKSPACE_REGION: "local",
      });
    },
  );

  it("refuses a mode it doesn't know", async () => {
    await expect(config({ NEXT_PUBLIC_FOUNDRY_MODE: "teams" })).rejects.toThrow(
      /must be unset, "local" or "team"/,
    );
  });
});
