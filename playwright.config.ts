import { defineConfig } from "@playwright/test";
import {
  e2eLocalPorts,
  e2ePorts,
  e2eTeamPorts,
  localMockEnv,
  mockEnv,
  teamMockEnv,
} from "./mock/env";

// pnpm e2e: production builds of the app against the mock WFE, on their own
// ports and build directories so a running `pnpm dev:mock` is left alone. The
// hosted site runs tests/e2e; a local build (src/shared/deployment.ts), with
// its own mock as its API, runs tests/e2e/local, and a team build, with its
// own mock as its install's API, tests/e2e/team.
// A local build stars helixdb/helix-foundry with the shell's GitHub token
// (src/server/github-star.ts): the tests' site has none, whatever this
// shell has.
const env = { ...mockEnv(e2ePorts), NEXT_DIST_DIR: ".next-e2e" },
  local = {
    ...localMockEnv(e2eLocalPorts),
    NEXT_DIST_DIR: ".next-e2e-local",
    GH_TOKEN: "",
    GITHUB_TOKEN: "",
  },
  team = { ...teamMockEnv(e2eTeamPorts), NEXT_DIST_DIR: ".next-e2e-team" };

export default defineConfig({
  testDir: "tests/e2e",
  timeout: 60_000,
  // The mock WFE holds one shared state, so one worker runs the tests in
  // turn, each from a freshly reset mock (the `fresh` fixtures). Tests rather
  // than whole files are split across CI's shards (--shard), so a long file
  // no longer holds up one shard.
  workers: 1,
  fullyParallel: true,
  forbidOnly: !!process.env.CI,
  retries: process.env.CI ? 1 : 0,
  reporter: process.env.CI ? [["list"], ["html", { open: "never" }]] : "list",
  use: {
    viewport: { width: 1440, height: 900 },
    trace: "retain-on-failure",
    actionTimeout: 15_000,
  },
  projects: [
    {
      name: "hosted",
      testIgnore: ["support/**", "local/**", "team/**"],
      use: { baseURL: `http://localhost:${e2ePorts.app}` },
    },
    {
      name: "local",
      testMatch: "local/**/*.spec.ts",
      use: { baseURL: `http://localhost:${e2eLocalPorts.app}` },
    },
    {
      name: "team",
      testMatch: "team/**/*.spec.ts",
      use: { baseURL: `http://localhost:${e2eTeamPorts.app}` },
    },
  ],
  webServer: [
    {
      command: "tsx mock/server.ts",
      url: `http://127.0.0.1:${e2ePorts.mock}/__mock/stats`,
      env,
      reuseExistingServer: false,
    },
    {
      command: `next build && next start --port ${e2ePorts.app}`,
      url: `http://localhost:${e2ePorts.app}/login`,
      env,
      timeout: 240_000,
      reuseExistingServer: false,
    },
    {
      command: "tsx mock/server.ts",
      url: `http://127.0.0.1:${e2eLocalPorts.mock}/__mock/stats`,
      env: local,
      reuseExistingServer: false,
    },
    {
      command: `next build && next start --port ${e2eLocalPorts.app}`,
      url: `http://localhost:${e2eLocalPorts.app}/`,
      env: local,
      timeout: 240_000,
      reuseExistingServer: false,
    },
    {
      command: "tsx mock/server.ts",
      url: `http://127.0.0.1:${e2eTeamPorts.mock}/__mock/stats`,
      env: team,
      reuseExistingServer: false,
    },
    {
      command: `next build && next start --port ${e2eTeamPorts.app}`,
      url: `http://localhost:${e2eTeamPorts.app}/login`,
      env: team,
      timeout: 240_000,
      reuseExistingServer: false,
    },
  ],
});
