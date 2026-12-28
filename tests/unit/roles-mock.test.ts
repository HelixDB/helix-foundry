import { beforeEach, describe, expect, it } from "vitest";
import type { HttpMethod } from "@/shared/route-template";
import { compileTemplate, matchTemplate } from "@/shared/route-template";
import type { MockReply } from "../../mock/http";
import { routes } from "../../mock/routes";
import { config, db, resetState } from "../../mock/state";

// The mock's Settings › Roles behaves as the backend's (backend/server/api/roles.go):
// every member reads every cell, only an owner sets them and never above a
// role's default, and a set level refuses an admin's or member's call its
// area's use doesn't admit (contract/role-uses.json), as dashboards' and
// agents' flags say.

const compiled = routes.map((r) => ({ ...r, c: compileTemplate(r.path) }));
async function call(
  method: HttpMethod,
  path: string,
  body?: unknown,
  userId = "usr_ada",
): Promise<MockReply & { body: any }> {
  const url = new URL(path, "http://mock");
  for (const r of compiled) {
    const params = r.method === method && matchTemplate(r.c, url.pathname);
    if (!params) continue;
    return (await r.handle({
      method,
      path: url.pathname,
      params,
      query: url.searchParams,
      body,
      principal: { user: db.users.get(userId)!, sessionId: "s" },
    })) as MockReply & { body: any };
  }
  throw new Error(`no mock route for ${method} ${path}`);
}

const W = "/v1/workspaces/ws_acme/foundry",
  R = `${W}/roles`;
const reason = (r: MockReply & { body: any }) => r.body.details?.[0]?.reason;
const cell = (role: string, area: string, level: string) => ({
  role: `FOUNDRY_ROLE_${role}`,
  area: `FOUNDRY_AREA_${area}`,
  level: `FOUNDRY_AREA_LEVEL_${level}`,
});
const levelOf = (r: MockReply & { body: any }, role: string, area: string) =>
  r.body.permissions.permissions.find(
    (c: any) =>
      c.role === `FOUNDRY_ROLE_${role}` && c.area === `FOUNDRY_AREA_${area}`,
  ).level;

beforeEach(() => resetState());

describe("mock roles", () => {
  it("lets every member read every cell, owners alone change them", async () => {
    const asAlan = await call("GET", R, undefined, "usr_alan");
    expect(asAlan.status).toBe(200);
    expect(asAlan.body.permissions.permissions).toHaveLength(16);
    expect(asAlan.body.permissions.canChange).toBe(false);
    expect(levelOf(asAlan, "MEMBER", "CONNECTORS")).toBe(
      "FOUNDRY_AREA_LEVEL_VIEW",
    );
    expect((await call("GET", R)).body.permissions.canChange).toBe(true);
    Object.assign(config, { alanRole: "WORKSPACE_ROLE_ADMIN" });
    const denied = await call(
      "PUT",
      R,
      { permissions: [cell("MEMBER", "DASHBOARDS", "VIEW")] },
      "usr_alan",
    );
    expect(denied.status).toBe(403);
  });

  it("sets, refuses what it can't hold, and resets", async () => {
    for (const permissions of [
      [cell("MEMBER", "CONNECTORS", "EDIT")],
      [
        cell("MEMBER", "DASHBOARDS", "VIEW"),
        cell("MEMBER", "DASHBOARDS", "HIDDEN"),
      ],
      [cell("UNSPECIFIED", "DASHBOARDS", "VIEW")],
      // Named twice at its default, as the backend refuses it too.
      [
        cell("MEMBER", "DASHBOARDS", "EDIT"),
        cell("MEMBER", "DASHBOARDS", "EDIT"),
      ],
    ])
      expect((await call("PUT", R, { permissions })).status).toBe(400);
    const saved = await call("PUT", R, {
      permissions: [
        cell("MEMBER", "DASHBOARDS", "VIEW"),
        cell("MEMBER", "CONNECTORS", "VIEW"),
      ],
    });
    expect(saved.status).toBe(200);
    expect(levelOf(saved, "MEMBER", "DASHBOARDS")).toBe(
      "FOUNDRY_AREA_LEVEL_VIEW",
    );
    expect(saved.body.permissions.updatedAt).toBeTruthy();
    const reset = await call("PUT", R, { permissions: [] });
    expect(levelOf(reset, "MEMBER", "DASHBOARDS")).toBe(
      "FOUNDRY_AREA_LEVEL_EDIT",
    );
    expect(reset.body.permissions.updatedAt).toBeNull();
  });

  it("refuses what a level doesn't admit, and the flags say so", async () => {
    const list = () => call("GET", `${W}/dashboards`, undefined, "usr_alan");
    expect((await list()).body.canCreate).toBe(true);
    await call("PUT", R, {
      permissions: [cell("MEMBER", "DASHBOARDS", "VIEW")],
    });
    const viewed = await list();
    expect(viewed.status).toBe(200);
    expect(viewed.body.canCreate).toBe(false);
    const create = await call(
      "POST",
      `${W}/dashboards`,
      { name: "Mine", specJson: "{}", clientToken: "t1" },
      "usr_alan",
    );
    expect(create.status).toBe(403);
    expect(reason(create)).toBe("FOUNDRY_ROLE_REFUSED");
    // The owner isn't held.
    expect((await call("GET", `${W}/dashboards`)).body.canCreate).toBe(true);

    await call("PUT", R, {
      permissions: [cell("MEMBER", "DASHBOARDS", "HIDDEN")],
    });
    const hidden = await list();
    expect(hidden.status).toBe(403);
    expect(reason(hidden)).toBe("FOUNDRY_ROLE_REFUSED");
    expect(hidden.body.message).toContain("can't see Dashboards");
    // The roles themselves stay readable.
    expect((await call("GET", R, undefined, "usr_alan")).status).toBe(200);
  });

  it("holds an admin to the admins' levels", async () => {
    Object.assign(config, { alanRole: "WORKSPACE_ROLE_ADMIN" });
    await call("PUT", R, {
      permissions: [cell("ADMIN", "AGENTS", "VIEW")],
    });
    const agents = await call("GET", `${W}/automations`, undefined, "usr_alan");
    expect(agents.status).toBe(200);
    expect(agents.body.canCreate).toBe(false);
    expect((agents.body.automations || []).every((a: any) => !a.canEdit)).toBe(
      true,
    );
  });

  it("holds routes whose workspace is the body's, and Settings' flags", async () => {
    Object.assign(config, { alanRole: "WORKSPACE_ROLE_ADMIN" });
    const answers = () =>
      call("GET", `${W}/answer-settings`, undefined, "usr_alan");
    expect((await answers()).body.settings.canChange).toBe(true);
    await call("PUT", R, {
      permissions: [cell("ADMIN", "SETTINGS", "VIEW")],
    });
    expect((await answers()).body.settings.canChange).toBe(false);
    const cancel = await call(
      "POST",
      "/v1/foundry/plan:cancel",
      { workspaceId: "ws_acme" },
      "usr_alan",
    );
    expect(cancel.status).toBe(403);
    expect(reason(cancel)).toBe("FOUNDRY_ROLE_REFUSED");
  });
});
