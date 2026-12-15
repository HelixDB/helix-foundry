import { afterEach, describe, expect, it, vi } from "vitest";

// Settings' pages in the Settings panel's groups
// (src/web/areas/workspace/settings-pages.ts): what each build has, what a
// member sees, and the palette's list. The build is read as the module
// loads (src/shared/deployment.ts), so each build imports it afresh.

// A hosted build without Founder, public links or connected apps, but for
// what `env` says.
const stub = (env: Record<string, string>) => {
  vi.resetModules();
  for (const [k, v] of Object.entries({
    NEXT_PUBLIC_FOUNDRY_MODE: "",
    NEXT_PUBLIC_FOUNDRY_ASSISTANT: "",
    NEXT_PUBLIC_HELIX_EVENTS_URL: "",
    NEXT_PUBLIC_FOUNDRY_APPS: "",
    ...env,
  }))
    vi.stubEnv(k, v);
};
const load = async (env: Record<string, string> = {}) => {
  stub(env);
  return import("@/web/areas/workspace/settings-pages");
};
type Pages = Awaited<ReturnType<typeof load>>;
const outline = (groups: ReturnType<Pages["settingsGroups"]>) =>
  groups.map((g) => [g.label, g.pages.map((p) => p.label)]);

afterEach(() => {
  vi.unstubAllEnvs();
  vi.resetModules();
});

describe("Settings' groups", () => {
  it("gives a hosted owner every page, in the panel's order", async () => {
    const m = await load({
      NEXT_PUBLIC_FOUNDRY_ASSISTANT: "1",
      NEXT_PUBLIC_HELIX_EVENTS_URL: "https://ingest.example.com",
      NEXT_PUBLIC_FOUNDRY_APPS: "1",
    });
    expect(outline(m.settingsGroups("owner", false))).toEqual([
      ["Personal", ["Appearance", "Threads"]],
      [
        "Workspace",
        [
          "General",
          "Members",
          "Roles",
          "Access",
          "Audit log",
          "Sharing",
          "Connected apps",
        ],
      ],
      ["AI", ["AI models", "Answers", "People enrichment"]],
      ["Billing & usage", ["Plan & billing", "Usage", "Observability"]],
    ]);
    // An admin manages as an owner does.
    expect(m.settingsGroups("admin", false)).toEqual(
      m.settingsGroups("owner", false),
    );
  });

  it("leaves Access and Connected apps out for a member", async () => {
    const m = await load({ NEXT_PUBLIC_FOUNDRY_APPS: "1" });
    expect(
      m.settingsGroups("member", false).find((g) => g.label === "Workspace")
        ?.pages,
    ).toEqual([
      expect.objectContaining({ tab: undefined, label: "General" }),
      expect.objectContaining({ tab: "members", label: "Members" }),
    ]);
    // Still a page of the build: a link to it opens it.
    expect(
      m.SETTINGS_GROUPS.flatMap((g) => g.pages).map((p) => p.tab),
    ).toContain("access");
  });

  it("has no Threads without Founder, nor Sharing or Connected apps where the build lacks them", async () => {
    const m = await load();
    const tabs = m.SETTINGS_GROUPS.flatMap((g) => g.pages.map((p) => p.tab));
    expect(tabs).not.toContain("threads");
    expect(tabs).not.toContain("sharing");
    expect(tabs).not.toContain("apps");
  });

  it("gives a local build no Members, Roles, Access, People enrichment, plan or usage", async () => {
    const m = await load({
      NEXT_PUBLIC_FOUNDRY_MODE: "local",
      NEXT_PUBLIC_FOUNDRY_ASSISTANT: "1",
      NEXT_PUBLIC_HELIX_EVENTS_URL: "https://ingest.example.com",
      NEXT_PUBLIC_FOUNDRY_APPS: "1",
    });
    expect(outline(m.settingsGroups("owner", false))).toEqual([
      ["Personal", ["Appearance", "Threads"]],
      ["Workspace", ["General", "Audit log"]],
      ["AI", ["AI models", "Answers"]],
      ["Billing & usage", ["Observability"]],
    ]);
  });

  it("gives a team build its Members, and nothing else of Helix's", async () => {
    const m = await load({ NEXT_PUBLIC_FOUNDRY_MODE: "team" });
    expect(outline(m.settingsGroups("member", false))).toEqual([
      ["Personal", ["Appearance"]],
      ["Workspace", ["General", "Members"]],
      ["AI", ["AI models", "Answers"]],
      ["Billing & usage", ["Observability"]],
    ]);
  });

  it("gives a grantee Personal alone, whatever its role", async () => {
    const m = await load({ NEXT_PUBLIC_FOUNDRY_ASSISTANT: "1" });
    expect(outline(m.settingsGroups("member", true))).toEqual([
      ["Personal", ["Appearance", "Threads"]],
    ]);
    expect(m.settingsGroups("owner", true)).toEqual(
      m.settingsGroups("member", true),
    );
  });

  it("names General by no tab", async () => {
    const m = await load({ NEXT_PUBLIC_FOUNDRY_MODE: "local" });
    const pages = m.SETTINGS_GROUPS.flatMap((g) => g.pages);
    expect(pages.find((p) => p.tab === undefined)?.label).toBe("General");
    expect(pages.some((p) => p.tab === "billing")).toBe(false);
  });
});

describe("the palette's Settings", () => {
  it("lists every page the build has, under its group, with its URL", async () => {
    stub({ NEXT_PUBLIC_FOUNDRY_MODE: "team" });
    const { workspaceShell } = await import("@/web/areas/workspace/shell");
    const items = await workspaceShell.palette![0]!.load("ws_1");
    expect(items.map((i) => [i.title, i.subtitle, i.href])).toEqual([
      ["Appearance", "Settings › Personal", "/settings/appearance"],
      ["General", "Settings › Workspace", "/settings"],
      ["Members", "Settings › Workspace", "/settings/members"],
      ["Roles", "Settings › Workspace", "/settings/roles"],
      ["Audit log", "Settings › Workspace", "/settings/audit"],
      ["AI models", "Settings › AI", "/settings/ai"],
      ["Answers", "Settings › AI", "/settings/answers"],
      [
        "Observability",
        "Settings › Billing & usage",
        "/settings/observability",
      ],
    ]);
    expect(workspaceShell.panel?.settings).toMatchObject({
      kind: "component",
      label: "Settings",
      title: "Settings",
    });
  });
});
