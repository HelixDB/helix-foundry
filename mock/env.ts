// The environment for running the app against the mock WFE (pnpm dev:mock and
// pnpm e2e). Every value is a mock-only fixture: none is a secret, and none
// works anywhere but against the mock. WorkOS calls (JWKS, refresh, users,
// logout) go to the mock too, through AuthKit's WORKOS_API_* settings.

/**
 * The reminders' secret, shared by the site and the mock's door
 * (mock/reminders.ts): 64 lowercase hex digits, the form the site takes
 * (`openssl rand -hex 32`), here "mock" over and over.
 */
export const MOCK_REMINDERS_SECRET = "6d6f636b".repeat(8);

export type MockPorts = { mock: number; app: number };

// DEV_MOCK_PORT and DEV_APP_PORT move pnpm dev:mock off the defaults, so
// several checkouts can run it at once.
export const devPorts: MockPorts = {
  mock: Number(process.env.DEV_MOCK_PORT) || 4010,
  app: Number(process.env.DEV_APP_PORT) || 3000,
};
// E2E_MOCK_PORT and E2E_APP_PORT move a run off the defaults, so several
// checkouts can run the suite at once.
export const e2ePorts: MockPorts = {
  mock: Number(process.env.E2E_MOCK_PORT) || 4110,
  app: Number(process.env.E2E_APP_PORT) || 3100,
};

// The local build's suite (tests/e2e/local) runs a second app and mock.
export const e2eLocalPorts: MockPorts = {
  mock: Number(process.env.E2E_LOCAL_MOCK_PORT) || 4111,
  app: Number(process.env.E2E_LOCAL_APP_PORT) || 3101,
};

// The team build's suite (tests/e2e/team) runs a third app and mock.
export const e2eTeamPorts: MockPorts = {
  mock: Number(process.env.E2E_TEAM_MOCK_PORT) || 4112,
  app: Number(process.env.E2E_TEAM_APP_PORT) || 3102,
};

/**
 * A team build (src/shared/deployment.ts) against the mock as its install's
 * API (MOCK_TEAM): people sign in at the mock's identity provider, Ada's
 * email being the install's owner.
 */
export function teamMockEnv({ mock, app }: MockPorts): Record<string, string> {
  const mockOrigin = `http://127.0.0.1:${mock}`,
    token = "mock-only-site-token-0123456789abcdef";
  return {
    NEXT_PUBLIC_APP_ENV: "mock",
    NEXT_PUBLIC_FOUNDRY_MODE: "team",
    HELIX_WFE_ORIGIN: mockOrigin,
    FOUNDRY_ORIGIN: `http://localhost:${app}`,
    FOUNDRY_LOCAL_TOKEN: token,
    FOUNDRY_SSO_LABEL: "Sign in with Acme SSO",
    MOCK_LOCAL_TOKEN: token,
    MOCK_TEAM: "1",
    MOCK_AI_DEFAULT: "anthropic",
    MOCK_PORT: String(mock),
    MOCK_ORIGIN: mockOrigin,
    NEXT_TELEMETRY_DISABLED: "1",
  };
}

/** A local build (src/shared/deployment.ts) against the mock as its API. */
export function localMockEnv({ mock, app }: MockPorts): Record<string, string> {
  const mockOrigin = `http://127.0.0.1:${mock}`,
    token = "mock-only-local-token-0123456789abcdef";
  return {
    NEXT_PUBLIC_APP_ENV: "mock",
    NEXT_PUBLIC_FOUNDRY_MODE: "local",
    HELIX_WFE_ORIGIN: mockOrigin,
    FOUNDRY_ORIGIN: `http://localhost:${app}`,
    FOUNDRY_LOCAL_TOKEN: token,
    MOCK_LOCAL_TOKEN: token,
    // The install's AI provider, found on its machine (FoundryAI.detected),
    // or named by local/.env's FOUNDRY_AI_PROVIDER with `aiDefaultNamed:
    // true` (mock/routes/ai.ts); `aiDefault: false` takes it away.
    MOCK_AI_DEFAULT: "anthropic",
    MOCK_PORT: String(mock),
    MOCK_ORIGIN: mockOrigin,
    NEXT_TELEMETRY_DISABLED: "1",
  };
}

export function mockEnv({ mock, app }: MockPorts): Record<string, string> {
  const mockOrigin = `http://127.0.0.1:${mock}`,
    appOrigin = `http://localhost:${app}`;
  return {
    NEXT_PUBLIC_APP_ENV: "mock",
    HELIX_WFE_ORIGIN: mockOrigin,
    WORKOS_API_HOSTNAME: "127.0.0.1",
    WORKOS_API_PORT: String(mock),
    WORKOS_API_HTTPS: "false",
    WORKOS_CLIENT_ID: "client_mock_foundry",
    WORKOS_API_KEY: "sk_test_mock_foundry",
    WORKOS_COOKIE_PASSWORD: "mock-only-cookie-password-0123456789abcdef",
    // Loopback http: browsers refuse __Host- cookies without https.
    WORKOS_COOKIE_NAME: "foundry-session",
    WORKOS_COOKIE_MAX_AGE: "2592000",
    WORKOS_COOKIE_SAMESITE: "lax",
    NEXT_PUBLIC_WORKOS_REDIRECT_URI: `${appOrigin}/login/callback`,
    HELIX_CSRF_SECRET: "mock-only-csrf-secret-0123456789abcdefghij",
    // Documentation addresses (RFC 5737), never a real stamp's.
    NEXT_PUBLIC_HELIX_EGRESS_IPS: "192.0.2.10,192.0.2.11",
    // Shared dashboards' snapshots come from the mock's stand-in for
    // Foundry's door (src/server/share.ts), and the sign-in page's reminders
    // go to it (mock/reminders.ts), with its secret.
    HELIX_INGEST_ORIGIN: mockOrigin,
    FOUNDRY_REMINDERS_SECRET: MOCK_REMINDERS_SECRET,
    // Setups prepared for a company (src/server/prepared-setup.ts), the
    // mock's own fixture (mock/prepared-setups.ts).
    FOUNDRY_SETUPS_ORIGIN: mockOrigin,
    MOCK_PORT: String(mock),
    MOCK_ORIGIN: mockOrigin,
    NEXT_TELEMETRY_DISABLED: "1",
  };
}
