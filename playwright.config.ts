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
const builds = [
  {
    name: "hosted",
    tests: { testIgnore: ["support/**", "local/**", "team/**"] },
    ports: e2ePorts,
    page: "/login",
    env: { ...mockEnv(e2ePorts), NEXT_DIST_DIR: ".next-e2e" },
  },
  {
    name: "local",
    tests: { testMatch: "local/**/*.spec.ts" },
    ports: e2eLocalPorts,
    page: "/",
    // A local build stars helixdb/helix-foundry with the shell's GitHub token
    // (src/server/github-star.ts): the tests' site has none, whatever this
    // shell has.
    env: {
      ...localMockEnv(e2eLocalPorts),
      NEXT_DIST_DIR: ".next-e2e-local",
      GH_TOKEN: "",
      GITHUB_TOKEN: "",
    },
  },
  {
    name: "team",
    tests: { testMatch: "team/**/*.spec.ts" },
    ports: e2eTeamPorts,
    page: "/login",
    env: { ...teamMockEnv(e2eTeamPorts), NEXT_DIST_DIR: ".next-e2e-team" },
  },
];

// E2E_PROJECTS (hosted,local) builds and tests only those: unlike --project,
// which starts every server whatever it tests. Each of CI's shards names its
// own.
const names = process.env.E2E_PROJECTS?.split(",") ?? builds.map((b) => b.name),
  chosen = builds.filter((b) => names.includes(b.name));
if (chosen.length !== names.length)
  throw new Error(`E2E_PROJECTS names an unknown build: ${names.join(",")}`);

export default defineConfig({
  testDir: "tests/e2e",
  timeout: 60_000,
  // The mock WFE holds one shared state, so one worker runs the tests in
  // turn, each from a freshly reset mock (the `fresh` fixtures).
  workers: 1,
  // Lets CI split a file's tests across its shards (scripts/e2e-shard.ts).
  fullyParallel: true,
  forbidOnly: !!process.env.CI,
  retries: process.env.CI ? 1 : 0,
  reporter: process.env.CI ? [["list"], ["html", { open: "never" }]] : "list",
  use: {
    viewport: { width: 1440, height: 900 },
    trace: "retain-on-failure",
    actionTimeout: 15_000,
  },
  projects: chosen.map(({ name, tests, ports }) => ({
    name,
    ...tests,
    use: { baseURL: `http://localhost:${ports.app}` },
  })),
  webServer: chosen.flatMap(({ ports, page, env }) => [
    {
      command: "tsx mock/server.ts",
      url: `http://127.0.0.1:${ports.mock}/__mock/stats`,
      env,
      reuseExistingServer: false,
    },
    {
      command: `next build && next start --port ${ports.app}`,
      url: `http://localhost:${ports.app}${page}`,
      env,
      timeout: 240_000,
      reuseExistingServer: false,
    },
  ]),
});
