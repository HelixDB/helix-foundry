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
          "Security",
          "Connected apps",
          "AI models",
          "Observability",
        ],
      ],
      ["Billing & usage", ["Plan", "Usage", "Limits"]],
    ]);
    // An admin manages as an owner does.
    expect(m.settingsGroups("admin", false)).toEqual(
      m.settingsGroups("owner", false),
    );
    // Plan is /settings/billing, where Stripe Checkout returns.
    expect(
      m.SETTINGS_GROUPS.flatMap((g) => g.pages).find((p) => p.label === "Plan")
        ?.tab,
    ).toBe("billing");
  });

  it("leaves owners' and admins' pages out for a member", async () => {
    const m = await load({
      NEXT_PUBLIC_FOUNDRY_APPS: "1",
      NEXT_PUBLIC_HELIX_EVENTS_URL: "https://ingest.example.com",
    });
    expect(outline(m.settingsGroups("member", false))).toEqual([
      ["Personal", ["Appearance", "Threads"]],
      ["Workspace", ["General", "Members", "AI models", "Observability"]],
      ["Billing & usage", ["Plan", "Usage", "Limits"]],
    ]);
    // Still pages of the build: a link to one opens it.
    expect(m.SETTINGS_GROUPS.flatMap((g) => g.pages).map((p) => p.tab)).toEqual(
      expect.arrayContaining(["access", "apps"]),
    );
  });

  it("makes Security, the audit log, owners' and admins' in every build", async () => {
    const m = await load({
      NEXT_PUBLIC_HELIX_EVENTS_URL: "https://ingest.example.com",
    });
    const security = m.SETTINGS_GROUPS.flatMap((g) => g.pages).find(
      (p) => p.tab === "security",
    );
    expect(security).toMatchObject({ label: "Security", manage: true });
    expect(
      m
        .settingsGroups("member", false)
        .flatMap((g) => g.pages.map((p) => p.tab)),
    ).not.toContain("security");
    expect(
      m
        .settingsGroups("admin", false)
        .flatMap((g) => g.pages.map((p) => p.tab)),
    ).toContain("security");
  });

  it("has no obsolete pages, nor Connected apps where the build lacks them", async () => {
    const m = await load();
    const tabs = m.SETTINGS_GROUPS.flatMap((g) => g.pages.map((p) => p.tab));
    for (const gone of ["answers", "sharing", "enrichment", "audit", "apps"])
      expect(tabs).not.toContain(gone);
    expect(m.SETTINGS_GROUPS.map((g) => g.label)).not.toContain("AI");
  });

  it("gives every build Threads, holding Answers", async () => {
    const m = await load();
    expect(outline(m.settingsGroups("member", false))[0]).toEqual([
      "Personal",
      ["Appearance", "Threads"],
    ]);
  });

  it("gives a local build no Members, Roles, Access, plan, usage or limits", async () => {
    const m = await load({
      NEXT_PUBLIC_FOUNDRY_MODE: "local",
      NEXT_PUBLIC_FOUNDRY_ASSISTANT: "1",
      NEXT_PUBLIC_HELIX_EVENTS_URL: "https://ingest.example.com",
      NEXT_PUBLIC_FOUNDRY_APPS: "1",
    });
    expect(outline(m.settingsGroups("owner", false))).toEqual([
      ["Personal", ["Appearance", "Threads"]],
      ["Workspace", ["General", "Security", "AI models", "Observability"]],
    ]);
  });

  it("gives a team build its Members, and nothing else of Helix's", async () => {
    const m = await load({ NEXT_PUBLIC_FOUNDRY_MODE: "team" });
    expect(outline(m.settingsGroups("member", false))).toEqual([
      ["Personal", ["Appearance", "Threads"]],
      ["Workspace", ["General", "Members", "AI models", "Observability"]],
    ]);
  });

  it("gives a grantee Personal alone, whatever its role, with Threads only where Founder settles them", async () => {
    const founder = await load({ NEXT_PUBLIC_FOUNDRY_ASSISTANT: "1" });
    expect(outline(founder.settingsGroups("member", true))).toEqual([
      ["Personal", ["Appearance", "Threads"]],
    ]);
    expect(founder.settingsGroups("owner", true)).toEqual(
      founder.settingsGroups("member", true),
    );
    const without = await load();
    expect(outline(without.settingsGroups("member", true))).toEqual([
      ["Personal", ["Appearance"]],
    ]);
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
      ["Threads", "Settings › Personal", "/settings/threads"],
      ["General", "Settings › Workspace", "/settings"],
      ["Members", "Settings › Workspace", "/settings/members"],
      ["Roles", "Settings › Workspace", "/settings/roles"],
      ["Security", "Settings › Workspace", "/settings/security"],
      ["AI models", "Settings › Workspace", "/settings/ai"],
      ["Observability", "Settings › Workspace", "/settings/observability"],
    ]);
    expect(workspaceShell.panel?.settings).toMatchObject({
      kind: "component",
      label: "Settings",
      title: "Settings",
    });
  });

  it("finds a hosted build's Answers, People enrichment and limits by what they hold", async () => {
    stub({ NEXT_PUBLIC_FOUNDRY_ASSISTANT: "1" });
    const { workspaceShell } = await import("@/web/areas/workspace/shell");
    const items = await workspaceShell.palette![0]!.load("ws_1");
    const by = (title: string) => items.find((i) => i.title === title);
    expect(by("Threads")?.description).toContain("answers");
    expect(by("General")?.description).toContain("enrichment");
    expect(by("Plan")).toMatchObject({
      subtitle: "Settings › Billing & usage",
      href: "/settings/billing",
    });
    expect(by("Limits")?.href).toBe("/settings/limits");
  });
});
