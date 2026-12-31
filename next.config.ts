import { withBotId } from "botid/next/config";
import type { NextConfig } from "next";
import { PROD_ORIGIN, SETUP_HOST } from "./src/shared/setup-host";

// dev | prod; anything else (local, mock) behaves like dev.
const appEnv = process.env.NEXT_PUBLIC_APP_ENV?.trim().toLowerCase();

// src/shared/deployment.ts: unset is the hosted site; a typo must not build it.
const mode = process.env.NEXT_PUBLIC_FOUNDRY_MODE;
if (mode && mode !== "local" && mode !== "team")
  throw new Error(
    `NEXT_PUBLIC_FOUNDRY_MODE must be unset, "local" or "team", not "${mode}"`,
  );
// A local or team build runs outside Helix's cloud: none of Helix's services.
const selfHosted = mode === "local" || mode === "team";

// Databuddy, Foundry's product analytics (src/web/analytics.ts), each site
// by its client id, which is public. A stamp's only in a build for the
// stamp's own origin (its WorkOS redirect URI's), so its values built
// anywhere else (pnpm docs:media builds prod's against the mock, pnpm dev
// dev's) load no tracker. A local install's image (the Dockerfile's build)
// has "Foundry Local"'s, which its owner may turn off at run time
// (src/server/telemetry.ts); a local build against the mock has none.
const DATABUDDY = {
  local: { clientId: "a9289a6a-fb83-4fbb-80e3-41e080f65e13" },
  dev: {
    origin: "https://dev.foundry.helix-db.com",
    clientId: "a4288db1-0535-4fdd-8cae-bc525f19a172",
  },
  prod: {
    origin: "https://foundry.helix-db.com",
    clientId: "81ea8e9c-0f0f-4696-885f-2fb34405e69b",
  },
};
const databuddy =
  appEnv === "dev" || appEnv === "prod" ? DATABUDDY[appEnv] : undefined;
const origin = URL.parse(
  process.env.NEXT_PUBLIC_WORKOS_REDIRECT_URI ?? "",
)?.origin;

// Vercel BotID on the sign-in page's reminder form (src/app/remind,
// src/web/botid.ts): only in a stamp's own build on Vercel, where Databuddy's
// stamp site loads, since anywhere else its checks can't pass. A build
// without it takes no reminders but for the mock's door on loopback
// (formConfig in src/server/reminders.ts). A local or team build has no
// reminders.
const botid = !selfHosted && !!databuddy && databuddy.origin === origin;

const nextConfig: NextConfig = {
  // e2e builds into its own directory so it never clobbers `pnpm dev`.
  distDir: process.env.NEXT_DIST_DIR || ".next",
  // A local or team build runs as its own container (Dockerfile): only what
  // it needs.
  output: selfHosted ? "standalone" : undefined,
  // `pnpm dev` serves https://local.foundry.helix-db.com:3000.
  allowedDevOrigins: ["local.foundry.helix-db.com"],
  poweredByHeader: false,
  // AGENTS.md is ours: next dev must not write its own.
  agentRules: false,
  // The dev badge sits over the sidebar's account menu.
  devIndicators: false,
  env: {
    // CreateWorkspace requires a region; the stamp's default workspace region,
    // or a local API's only one.
    NEXT_PUBLIC_DEFAULT_WORKSPACE_REGION: selfHosted
      ? "local"
      : appEnv === "prod"
        ? "us-east-1"
        : "us-east-2",
    // Where role changes, member removal and invitations live.
    NEXT_PUBLIC_HELIX_DASHBOARD_URL:
      appEnv === "prod"
        ? "https://app.helix-db.com"
        : "https://dev.app.helix-db.com",
    // The Helix MCP, which "Set up with your agent"'s prompt has agents add.
    // A team install offers its people none yet.
    NEXT_PUBLIC_HELIX_MCP_URL:
      mode === "team"
        ? ""
        : mode === "local"
          ? "http://localhost:8081/mcp"
          : appEnv === "prod"
            ? "https://mcp.helix-db.com/mcp"
            : "https://mcp.dev.helix-db.com/mcp",
    // Acme Corp's PostgreSQL database, which "Use the sample" connects
    // (src/web/areas/ontology/sample.ts): the local stack's acme-db, or
    // the stamp's own (helix-hyperscale backend/infra/sample-db). A team
    // install has none, so it offers no sample.
    NEXT_PUBLIC_SAMPLE_DB_HOST:
      mode === "team"
        ? ""
        : mode === "local"
          ? "acme-db"
          : appEnv === "prod"
            ? "helix-prod-sample.csf4assug8lo.us-east-1.rds.amazonaws.com"
            : "helix-dev-sample.cdmqgow4207f.us-east-2.rds.amazonaws.com",
    // Where API sources take pieces over HTTP (Foundry's foundry-events
    // role), an origin with no trailing slash. Empty in a local or team
    // build: hides HTTP.
    NEXT_PUBLIC_HELIX_EVENTS_URL: selfHosted
      ? ""
      : appEnv === "prod"
        ? "https://ingest.helix-db.com"
        : "https://ingest.dev.helix-db.com",
    // Clay (src/shared/deployment.ts CLAY): its HTTP API column sends no
    // client_token, which only a door that makes one takes. Prod's door
    // requires one until its backend is bumped, so prod (and a local or team
    // build, which has no door) offers none.
    NEXT_PUBLIC_FOUNDRY_CLAY: selfHosted || appEnv === "prod" ? "" : "1",
    // A team install reports nothing to Helix.
    NEXT_PUBLIC_DATABUDDY_CLIENT_ID:
      mode === "team"
        ? ""
        : mode === "local"
          ? appEnv === "mock"
            ? ""
            : DATABUDDY.local.clientId
          : databuddy && databuddy.origin === origin
            ? databuddy.clientId
            : "",
    NEXT_PUBLIC_BOTID: botid ? "1" : "",
    // Founder (src/web/areas/agent): every build's, since every backend
    // serves it (prod's from helixsvc with foundry.agent on).
    NEXT_PUBLIC_FOUNDRY_ASSISTANT: "1",
    // Connected apps (src/web/areas/workspace/partner-apps.ts): partner
    // integrations reading a workspace through Helix's OAuth on the MCP
    // host, offered where Helix runs it (dev, prod and the mock), never a
    // local or team build.
    NEXT_PUBLIC_FOUNDRY_APPS: selfHosted ? "" : "1",
  },
  // foundry.new, the setup address (src/shared/setup-host.ts): its `/` is
  // the setup prompt, before the app's own `/`; any other path is the
  // product's site, where sign-in's cookies and redirect URIs are.
  async redirects() {
    return [
      {
        source: "/:path+",
        has: [{ type: "host", value: SETUP_HOST }],
        destination: `${PROD_ORIGIN}/:path+`,
        permanent: false,
      },
    ];
  },
  async rewrites() {
    return {
      beforeFiles: [
        {
          source: "/",
          has: [{ type: "host", value: SETUP_HOST }],
          destination: "/setup.md",
        },
      ],
      afterFiles: [],
      fallback: [],
    };
  },
  async headers() {
    return [
      {
        source: "/:path*",
        headers: [
          { key: "X-Frame-Options", value: "DENY" },
          { key: "Content-Security-Policy", value: "frame-ancestors 'none'" },
          { key: "X-Content-Type-Options", value: "nosniff" },
          { key: "Referrer-Policy", value: "strict-origin-when-cross-origin" },
        ],
      },
      // A published dashboard's page: its address is the link's token, so it
      // sends no referrer anywhere, and it is no page for a search engine or
      // a cache.
      {
        source: "/share/:path*",
        headers: [
          { key: "Referrer-Policy", value: "no-referrer" },
          { key: "X-Robots-Tag", value: "noindex, nofollow" },
          { key: "Cache-Control", value: "no-store" },
        ],
      },
      // A setup prepared for a company: the same, for the same reasons.
      {
        source: "/for/:path*",
        headers: [
          { key: "Referrer-Policy", value: "no-referrer" },
          { key: "X-Robots-Tag", value: "noindex, nofollow" },
          { key: "Cache-Control", value: "no-store" },
        ],
      },
    ];
  },
};

// BotID's client loads its challenge from, and reports to, paths of this
// origin, which withBotId rewrites to Vercel's bot protection (before the
// app's routes, whose catch-all would answer them) and lets Vercel's frame
// load. Without them checkBotId takes every visitor for a bot. Other builds
// get none of it.
export default botid ? withBotId(nextConfig) : nextConfig;
