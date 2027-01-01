import { readFileSync } from "node:fs";
import { describe, expect, it } from "vitest";
import {
  AREAS,
  DEFAULTS,
  PALETTE_AREAS,
  ROLES,
  areaOfPath,
  areaOfSection,
  changes,
  choices,
  isDefault,
  levelOf,
  matrixOf,
  scopeOf,
  toRequest,
  type Matrix,
} from "@/web/areas/workspace/roles-model";
import type { SectionId } from "@/web/shell/types";
import { FOUNDER } from "@/shared/deployment";
import { paletteSources } from "@/web/shell/nav";

// Settings › Roles' model: the site's defaults are the backend's (its
// golden file, contract/role-uses.json), a level never goes above them, and
// every page and section has its area.

const contract = JSON.parse(
  readFileSync("contract/role-uses.json", "utf8"),
) as {
  defaults: Record<string, Record<string, string>>;
  uses: Record<string, { need: string; areas?: string[] }>;
};

// / and /ask are Founder's where the build has it, else the Analyst's.
const ASK = FOUNDER ? "founder" : "analyst";

const set = (
  role: "admin" | "member",
  area: string,
  level: string,
): Matrix => ({
  ...DEFAULTS,
  [role]: { ...DEFAULTS[role], [area]: level },
});

describe("roles model", () => {
  it("has the backend's areas and defaults", () => {
    expect(DEFAULTS).toEqual(contract.defaults);
    expect(AREAS.map((a) => a.key).sort()).toEqual(
      Object.keys(contract.defaults.admin!).sort(),
    );
    const named = new Set(
      Object.values(contract.uses).flatMap((u) => u.areas || []),
    );
    expect([...named].sort()).toEqual(AREAS.map((a) => a.key).sort());
  });

  it("offers no level above a role's default", () => {
    expect(choices("admin", "connectors")).toEqual(["hidden", "view", "edit"]);
    expect(choices("member", "connectors")).toEqual(["hidden", "view"]);
    expect(choices("member", "dashboards")).toEqual(["hidden", "view", "edit"]);
  });

  it("reads the API's cells without trust", () => {
    expect(matrixOf(undefined)).toEqual(DEFAULTS);
    expect(matrixOf({})).toEqual(DEFAULTS);
    const m = matrixOf({
      permissions: [
        {
          role: "FOUNDRY_ROLE_MEMBER",
          area: "FOUNDRY_AREA_DASHBOARDS",
          level: "FOUNDRY_AREA_LEVEL_VIEW",
        },
        {
          role: "FOUNDRY_ROLE_ADMIN",
          area: "FOUNDRY_AREA_SETTINGS",
          level: "FOUNDRY_AREA_LEVEL_HIDDEN",
        },
        // Above its default: the default.
        {
          role: "FOUNDRY_ROLE_MEMBER",
          area: "FOUNDRY_AREA_CONNECTORS",
          level: "FOUNDRY_AREA_LEVEL_EDIT",
        },
        // Values this release doesn't know.
        {
          role: "FOUNDRY_ROLE_UNSPECIFIED",
          area: "FOUNDRY_AREA_AGENTS",
          level: "FOUNDRY_AREA_LEVEL_HIDDEN",
        },
        {
          role: "FOUNDRY_ROLE_MEMBER",
          area: "FOUNDRY_AREA_UNSPECIFIED",
          level: "FOUNDRY_AREA_LEVEL_HIDDEN",
        },
        { role: "FOUNDRY_ROLE_MEMBER", area: "FOUNDRY_AREA_AGENTS" },
      ],
    });
    expect(m.member.dashboards).toBe("view");
    expect(m.admin.settings).toBe("hidden");
    expect(m.member.connectors).toBe("view");
    expect(m.member.agents).toBe("edit");
    expect(m.admin.agents).toBe("edit");
  });

  it("gives owners everything", () => {
    const hidden = set("admin", "settings", "hidden");
    expect(levelOf(hidden, "owner", "settings")).toBe("edit");
    expect(levelOf(hidden, "admin", "settings")).toBe("hidden");
    expect(levelOf(hidden, "member", "settings")).toBe("view");
  });

  it("stores only cells that aren't their default", () => {
    expect(toRequest(DEFAULTS)).toEqual({ permissions: [] });
    expect(toRequest(set("member", "dashboards", "view"))).toEqual({
      permissions: [
        {
          role: "FOUNDRY_ROLE_MEMBER",
          area: "FOUNDRY_AREA_DASHBOARDS",
          level: "FOUNDRY_AREA_LEVEL_VIEW",
        },
      ],
    });
    // What it stores reads back the same.
    const m = set("admin", "usage", "hidden");
    expect(
      matrixOf({
        permissions: toRequest(m).permissions,
      }),
    ).toEqual(m);
  });

  it("says what a save changes", () => {
    expect(changes(DEFAULTS, DEFAULTS)).toEqual([]);
    expect(isDefault(DEFAULTS)).toBe(true);
    const m = set("member", "dashboards", "view");
    expect(isDefault(m)).toBe(false);
    expect(changes(DEFAULTS, m)).toEqual([
      "Members: Dashboards from Edit to View",
    ]);
    expect(changes(m, DEFAULTS)).toEqual([
      "Members: Dashboards from View to Edit",
    ]);
    expect(
      changes(DEFAULTS, {
        admin: { ...DEFAULTS.admin, connectors: "hidden" },
        member: { ...DEFAULTS.member, usage: "hidden" },
      }),
    ).toEqual([
      "Admins: Connectors from Edit to Hidden",
      "Members: Usage & Observability from View to Hidden",
    ]);
  });

  it.each([
    ["/", ASK],
    ["/ask/o1", ASK],
    ["/dashboards/d1", "dashboards"],
    ["/agents/a1/runs", "agents"],
    ["/ontology", "ontologies"],
    ["/ontology/o1/loads", "ontologies"],
    ["/ontology/o1/usage/w1", "usage"],
    ["/ontology/o1/workflows", "usage"],
    ["/explore/o1/records", "ontologies"],
    ["/data", "connectors"],
    ["/data/connections/c1", "connectors"],
    ["/data/slack", undefined],
    ["/data/gmail", undefined],
    ["/gmail/connected", undefined],
    ["/settings", "settings"],
    ["/settings/roles", "settings"],
    ["/settings/security", "settings"],
    ["/settings/usage", "usage"],
    ["/settings/observability", "usage"],
    ["/settings/appearance", undefined],
    ["/settings/threads", undefined],
    ["/settings/slack", undefined],
    ["/slack/link", undefined],
    ["/connect/callback", undefined],
  ])("puts %s in %s", (path, area) => {
    expect(areaOfPath(path)).toBe(area);
  });

  it("gives every section and palette source an area", () => {
    const sections: SectionId[] = [
      "ask",
      "dashboards",
      "automations",
      "ontology",
      "explore",
      "data",
      "settings",
    ];
    expect(sections.map(areaOfSection)).toEqual([
      ASK,
      "dashboards",
      "agents",
      "ontologies",
      "ontologies",
      "connectors",
      "settings",
    ]);
    for (const s of paletteSources) expect(PALETTE_AREAS[s.id]).toBeDefined();
    expect(ROLES.map((r) => r.key)).toEqual(["admin", "member"]);
  });

  it("leaves a role's default as it is, and narrows only below it", () => {
    // With nothing stored a member's Settings is View: its pages keep their
    // reads (Show more, Retry), as before Roles.
    expect(scopeOf("member", "settings", DEFAULTS.member.settings)).toBe(
      "as-is",
    );
    expect(scopeOf("member", "connectors", "view")).toBe("as-is");
    expect(scopeOf("owner", "settings", "edit")).toBe("as-is");
    expect(scopeOf("admin", undefined, "hidden")).toBe("as-is");
    expect(scopeOf("admin", "settings", "view")).toBe("read-only");
    expect(scopeOf("admin", "settings", "view", { audit: true })).toBe("as-is");
    expect(scopeOf("admin", "settings", "view", { panel: true })).toBe("as-is");
    expect(scopeOf("admin", "usage", "view")).toBe("as-member");
    expect(scopeOf("admin", "dashboards", "view")).toBe("as-is");
    expect(scopeOf("member", "dashboards", "hidden")).toBe("no-access");
    expect(scopeOf("member", "dashboards", "hidden", { panel: true })).toBe(
      "none",
    );
  });

  it("scopes a section's panel by its section, not the page open", () => {
    // Settings' panel on /settings/usage is Settings', so an admin with
    // Usage at View keeps an admin's Settings pages there.
    expect(areaOfPath("/settings/usage")).toBe("usage");
    expect(areaOfSection("settings")).toBe("settings");
    expect(
      scopeOf("admin", areaOfSection("settings"), "edit", { panel: true }),
    ).toBe("as-is");
    expect(scopeOf("admin", "usage", "view", { panel: true })).toBe(
      "as-member",
    );
  });
});
