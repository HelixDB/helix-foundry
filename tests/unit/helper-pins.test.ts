import { readFileSync } from "node:fs";
import { describe, expect, it } from "vitest";
import { HELPER_PACKAGE } from "../../src/web/areas/agent/model";

// The Assistant's helper is pinned in four places, which move together: the
// backend's pair command (agent.HelperPackage), the site's run and install
// commands (HELPER_PACKAGE), the helper's own package (its install unit runs
// that version) and the mock's pairing. One that drifts gives people a
// command for a helper that isn't the one Foundry pairs with.

const read = (path: string) =>
  readFileSync(new URL(`../../${path}`, import.meta.url), "utf8");

describe("the helper's pins", () => {
  it("name one package at one version", () => {
    const backend = /^const HelperPackage = "([^"]+)"$/m.exec(
      read("backend/agent/host.go"),
    )?.[1];
    const version = /^export const VERSION = "([^"]+)";$/m.exec(
      read("agent-host/src/version.ts"),
    )?.[1];
    const pkg = JSON.parse(read("agent-host/package.json")) as {
      name: string;
      version: string;
    };
    const mock = /npx -y (\S+) pair/.exec(
      read("mock/routes/agent-hosts.ts"),
    )?.[1];
    expect(version).toBe(pkg.version);
    expect(HELPER_PACKAGE).toBe(`${pkg.name}@${pkg.version}`);
    expect(backend).toBe(HELPER_PACKAGE);
    expect(mock).toBe(HELPER_PACKAGE);
  });
});
