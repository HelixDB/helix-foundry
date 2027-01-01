import type { IncomingMessage, ServerResponse } from "node:http";
import { beforeEach, describe, expect, it } from "vitest";
import { compileTemplate, matchTemplate } from "@/shared/route-template";
import type { MockReply, MockRequest } from "../../mock/http";
import { routes } from "../../mock/routes";
import {
  handleBillingPage,
  isFoundryPro,
  setFoundryPlan,
} from "../../mock/routes/billing";
import { invitations } from "../../mock/routes/workspaces";
import { config, db, resetState, type MockUser } from "../../mock/state";

// The mock WFE's workspace routes keep the Helix backend's rules, so the
// UI is tested against the same refusals it meets on the dev stamp.

process.env.MOCK_ORIGIN = "http://127.0.0.1:4999";
process.env.NEXT_PUBLIC_WORKOS_REDIRECT_URI =
  "http://localhost:3999/login/callback";

const user = (id: string): MockUser => db.users.get(id)!;
async function call(
  method: string,
  path: string,
  as: string,
  body?: unknown,
): Promise<MockReply> {
  const [pathname, search = ""] = path.split("?");
  for (const r of routes) {
    const params =
      r.method === method && matchTemplate(compileTemplate(r.path), pathname!);
    if (!params) continue;
    const req: MockRequest = {
      method: r.method,
      path: pathname!,
      params,
      query: new URLSearchParams(search),
      body,
      principal: { user: user(as), sessionId: "s" },
    };
    return r.handle(req);
  }
  throw new Error(`no mock route for ${method} ${path}`);
}
const body = (r: MockReply) => r.body as any;

beforeEach(() => resetState());

describe("workspaces", () => {
  it("lists the caller's workspaces in pages", async () => {
    for (const n of [1, 2, 3, 4]) {
      db.workspaces.set(`ws_${n}`, { id: `ws_${n}`, slug: `w${n}` });
      db.memberships.push({
        id: `mw${n}`,
        workspaceId: `ws_${n}`,
        userId: "usr_ada",
        role: "WORKSPACE_ROLE_MEMBER",
        createdAt: "2026-10-01T00:00:00Z",
      });
    }
    const first = await call("GET", "/v1/workspaces?page.size=2", "usr_ada");
    expect(body(first).workspaces.map((w: any) => w.id)).toEqual([
      "ws_acme",
      "ws_1",
    ]);
    expect(body(first).nextPageToken).toBe("2");
    const last = await call(
      "GET",
      "/v1/workspaces?page.size=2&page.token=4",
      "usr_ada",
    );
    expect(body(last).workspaces.map((w: any) => w.id)).toEqual(["ws_4"]);
    expect(body(last).nextPageToken).toBeUndefined();
    // Unset or over 200 is 50, as the backend.
    const all = await call("GET", "/v1/workspaces?page.size=500", "usr_ada");
    expect(body(all).workspaces).toHaveLength(5);
    expect(
      (await call("GET", "/v1/workspaces?page.token=x", "usr_ada")).status,
    ).toBe(400);
  });
});

describe("members", () => {
  it("lists a workspace's members in pages", async () => {
    for (const n of [1, 2, 3]) {
      db.users.set(`u${n}`, {
        id: `u${n}`,
        workosId: `w${n}`,
        email: `u${n}@example.com`,
        firstName: `User${n}`,
        lastName: "",
        createdAt: "2026-10-01T00:00:00Z",
      });
      db.memberships.push({
        id: `m${n}`,
        workspaceId: "ws_acme",
        userId: `u${n}`,
        role: "WORKSPACE_ROLE_MEMBER",
        createdAt: "2026-10-01T00:00:00Z",
      });
    }
    const first = await call(
      "GET",
      "/v1/workspaces/ws_acme/members?page.size=3",
      "usr_ada",
    );
    expect(first.status).toBe(200);
    expect(body(first).members.map((m: any) => m.user.email)).toEqual([
      "ada@example.com",
      "alan@example.com",
      "eve@example.com",
    ]);
    expect(body(first).nextPageToken).toBe("3");
    const rest = await call(
      "GET",
      "/v1/workspaces/ws_acme/members?page.size=3&page.token=3",
      "usr_ada",
    );
    expect(body(rest).members).toHaveLength(3);
    expect(body(rest).nextPageToken).toBeUndefined();
    expect(body(rest).members[1]).toMatchObject({
      workspaceId: "ws_acme",
      role: "WORKSPACE_ROLE_MEMBER",
      user: { id: "u2", displayName: "User2" },
      projectAccess: { queryRead: { mode: "all" }, write: { mode: "none" } },
    });
  });

  it("refuses a page it did not hand out", async () => {
    for (const q of ["page.size=-5", "page.token=abc", "page.size=1.5"])
      expect(
        (await call("GET", `/v1/workspaces/ws_acme/members?${q}`, "usr_ada"))
          .status,
        q,
      ).toBe(400);
  });

  it("refuses a workspace the caller is not in", async () => {
    db.users.set("usr_mallory", { ...user("usr_ada"), id: "usr_mallory" });
    const r = await call(
      "GET",
      "/v1/workspaces/ws_acme/members",
      "usr_mallory",
    );
    expect(r.status).toBe(403);
  });

  it("makes Alan an admin of Acme with the alanRole knob, until a reset", async () => {
    const alan = async () =>
      body(
        await call("GET", "/v1/workspaces/ws_acme/members", "usr_ada"),
      ).members.find((m: any) => m.user.id === "usr_alan").role;
    const invite = () =>
      call("POST", "/v1/workspaces/ws_acme/members:invite", "usr_alan", {
        email: "kay@example.com",
        role: "WORKSPACE_ROLE_MEMBER",
      });
    expect(await alan()).toBe("WORKSPACE_ROLE_MEMBER");
    expect((await invite()).status).toBe(403);
    Object.assign(config, { alanRole: "WORKSPACE_ROLE_ADMIN" });
    expect(await alan()).toBe("WORKSPACE_ROLE_ADMIN");
    expect((await invite()).status).toBe(200);
    resetState();
    expect(await alan()).toBe("WORKSPACE_ROLE_MEMBER");
  });
});

describe("invitations", () => {
  const invite = (as: string, email: string, role?: string) =>
    call("POST", "/v1/workspaces/ws_acme/members:invite", as, { email, role });

  it("sends one invitation per email", async () => {
    expect(
      (await invite("usr_ada", " Grace@Example.com ", "WORKSPACE_ROLE_MEMBER"))
        .status,
    ).toBe(200);
    const again = await invite(
      "usr_ada",
      "grace@example.com",
      "WORKSPACE_ROLE_ADMIN",
    );
    expect(again.status).toBe(409);
    expect(body(again).message).toContain("pending invitation");
    const member = await invite(
      "usr_ada",
      "alan@example.com",
      "WORKSPACE_ROLE_MEMBER",
    );
    expect(member.status).toBe(409);
    expect(body(member).message).toContain("already a member");
  });

  it("checks the email, the role and who is asking", async () => {
    expect(
      (await invite("usr_ada", "not-an-email", "WORKSPACE_ROLE_MEMBER")).status,
    ).toBe(400);
    expect((await invite("usr_ada", "g@example.com")).status).toBe(400);
    expect(
      (await invite("usr_ada", "g@example.com", "WORKSPACE_ROLE_UNSPECIFIED"))
        .status,
    ).toBe(400);
    // Members cannot invite; admins cannot invite owners; owners can.
    expect(
      (await invite("usr_alan", "g@example.com", "WORKSPACE_ROLE_MEMBER"))
        .status,
    ).toBe(403);
    Object.assign(config, { alanRole: "WORKSPACE_ROLE_ADMIN" });
    expect(
      (await invite("usr_alan", "g@example.com", "WORKSPACE_ROLE_OWNER"))
        .status,
    ).toBe(403);
    expect(
      (await invite("usr_ada", "g@example.com", "WORKSPACE_ROLE_OWNER")).status,
    ).toBe(200);
  });
});

describe("role changes and removal", () => {
  const A = "/v1/workspaces/ws_acme/members";
  const patch = (as: string, userId: string, role?: string, more = {}) =>
    call("PATCH", `${A}/${userId}`, as, { role, ...more });
  const remove = (as: string, userId: string) =>
    call("DELETE", `${A}/${userId}`, as);
  const roleOf = async (userId: string) =>
    body(await call("GET", A, "usr_ada")).members.find(
      (m: any) => m.user.id === userId,
    )?.role;
  const admin = () =>
    Object.assign(config, { alanRole: "WORKSPACE_ROLE_ADMIN" });

  it("changes a role and answers the member", async () => {
    const r = await patch("usr_ada", "usr_alan", "WORKSPACE_ROLE_ADMIN");
    expect(r.status).toBe(200);
    expect(body(r).member).toMatchObject({
      role: "WORKSPACE_ROLE_ADMIN",
      user: { id: "usr_alan" },
    });
    expect(await roleOf("usr_alan")).toBe("WORKSPACE_ROLE_ADMIN");
    // A reset brings the seed back.
    resetState();
    expect(await roleOf("usr_alan")).toBe("WORKSPACE_ROLE_MEMBER");
  });

  it("checks the role and who is asking", async () => {
    expect((await patch("usr_ada", "usr_alan")).status).toBe(400);
    expect(
      (await patch("usr_ada", "usr_alan", "WORKSPACE_ROLE_UNSPECIFIED")).status,
    ).toBe(400);
    expect(
      (await patch("usr_ada", "usr_alan", "WORKSPACE_ROLE_X")).status,
    ).toBe(400);
    const member = await patch("usr_alan", "usr_eve", "WORKSPACE_ROLE_ADMIN");
    expect(member.status).toBe(403);
    expect(body(member).message).toBe(
      "permission workspace.members.manage required",
    );
    expect((await remove("usr_alan", "usr_eve")).status).toBe(403);
    expect(
      (await patch("usr_ada", "usr_nobody", "WORKSPACE_ROLE_ADMIN")).status,
    ).toBe(404);
    // Owners and admins carry no custom project access.
    expect(
      (
        await patch("usr_ada", "usr_eve", "WORKSPACE_ROLE_ADMIN", {
          projectAccess: { read: { mode: "all" } },
        })
      ).status,
    ).toBe(400);
  });

  it("lets only an owner give, take or remove the owner role", async () => {
    admin();
    const own = await patch("usr_alan", "usr_eve", "WORKSPACE_ROLE_OWNER");
    expect(own.status).toBe(403);
    expect(body(own).message).toBe(
      "workspace ownership management permission required",
    );
    expect(
      (await patch("usr_alan", "usr_ada", "WORKSPACE_ROLE_ADMIN")).status,
    ).toBe(403);
    expect((await remove("usr_alan", "usr_ada")).status).toBe(403);
    // Admins move members and admins, themselves included.
    expect(
      (await patch("usr_alan", "usr_eve", "WORKSPACE_ROLE_ADMIN")).status,
    ).toBe(200);
    expect(
      (await patch("usr_alan", "usr_alan", "WORKSPACE_ROLE_MEMBER")).status,
    ).toBe(200);
    expect(await roleOf("usr_alan")).toBe("WORKSPACE_ROLE_MEMBER");
  });

  it("keeps the last owner", async () => {
    const demote = await patch("usr_ada", "usr_ada", "WORKSPACE_ROLE_ADMIN");
    expect(demote.status).toBe(400);
    expect(body(demote).code).toBe(9);
    expect(body(demote).message).toBe("cannot demote the last workspace owner");
    const leave = await remove("usr_ada", "usr_ada");
    expect(leave.status).toBe(400);
    expect(body(leave).message).toBe("cannot remove the last workspace owner");
    // With a second owner, the first may step down or leave.
    expect(
      (await patch("usr_ada", "usr_alan", "WORKSPACE_ROLE_OWNER")).status,
    ).toBe(200);
    expect(
      (await patch("usr_ada", "usr_ada", "WORKSPACE_ROLE_ADMIN")).status,
    ).toBe(200);
    expect((await remove("usr_alan", "usr_ada")).status).toBe(200);
    expect(await call("GET", A, "usr_ada")).toMatchObject({ status: 403 });
  });

  it("removes a member, who then reads nothing of the workspace", async () => {
    expect((await remove("usr_ada", "usr_eve")).status).toBe(200);
    expect((await call("GET", A, "usr_eve")).status).toBe(403);
    expect((await remove("usr_ada", "usr_eve")).status).toBe(404);
    expect(body(await remove("usr_ada", "usr_eve")).message).toBe(
      "membership not found",
    );
  });

  it("takes what grants gave a removed member, keeping their restriction", async () => {
    const ACCESS = "/v1/workspaces/ws_acme/foundry/access";
    expect(
      (
        await call("POST", `${ACCESS}/teams`, "usr_ada", {
          name: "Support",
          memberUserIds: ["usr_eve", "usr_alan"],
        })
      ).status,
    ).toBe(200);
    const access = async () => body(await call("GET", ACCESS, "usr_ada"));
    const held = (a: any) =>
      a.grants.filter((g: any) => g.principal.id === "usr_eve");
    expect(held(await access())).toHaveLength(1);
    expect((await remove("usr_ada", "usr_eve")).status).toBe(200);
    let after = await access();
    expect(held(after)).toEqual([]);
    expect(after.teams.map((t: any) => t.memberUserIds)).toEqual([
      ["usr_alan"],
    ]);
    expect(after.restrictedUserIds).toEqual(["usr_eve"]);
    // Let back in, she is still restricted, with nothing granted.
    expect(
      (await patch("usr_ada", "usr_eve", "WORKSPACE_ROLE_MEMBER")).status,
    ).toBe(200);
    after = await access();
    expect(held(after)).toEqual([]);
    expect(after.restrictedUserIds).toEqual(["usr_eve"]);
  });

  it("adds a user not in the workspace, as the backend's upsert does", async () => {
    db.users.set("usr_kay", { ...user("usr_alan"), id: "usr_kay" });
    expect(
      (await patch("usr_ada", "usr_kay", "WORKSPACE_ROLE_MEMBER")).status,
    ).toBe(200);
    expect(await roleOf("usr_kay")).toBe("WORKSPACE_ROLE_MEMBER");
    admin();
    // Making them an owner is an ownership change.
    db.users.set("usr_lee", { ...user("usr_alan"), id: "usr_lee" });
    expect(
      (await patch("usr_alan", "usr_lee", "WORKSPACE_ROLE_OWNER")).status,
    ).toBe(403);
  });

  it("leaves Acme's directory people to Okta once it is synced", async () => {
    expect(body(await call("GET", A, "usr_ada")).members[0]).not.toHaveProperty(
      "directoryProvider",
    );
    Object.assign(config, { directoryTeams: true });
    const members = body(await call("GET", A, "usr_ada")).members;
    expect(
      members.map((m: any) => [
        m.user.id,
        m.directoryProvider,
        m.directoryRole,
      ]),
    ).toEqual([
      ["usr_ada", "Okta", false],
      ["usr_alan", "Okta", false],
      ["usr_eve", "Okta", false],
    ]);
    const r = await remove("usr_ada", "usr_eve");
    expect(r.status).toBe(400);
    expect(body(r).message).toBe(
      "Eve Adler is managed by Okta; unassign them from Helix there",
    );
    // Roles from groups: the role stays, an owner's aside.
    expect(
      (await patch("usr_ada", "usr_eve", "WORKSPACE_ROLE_ADMIN")).status,
    ).toBe(200);
    Object.assign(config, { directoryRoles: true });
    const roles = await patch("usr_ada", "usr_eve", "WORKSPACE_ROLE_MEMBER");
    expect(roles.status).toBe(400);
    expect(body(roles).message).toBe(
      "Eve Adler's role comes from your Okta groups; change it there",
    );
    expect(
      body(await call("GET", A, "usr_ada")).members.map(
        (m: any) => m.directoryRole,
      ),
    ).toEqual([false, true, true]);
  });
});

describe("pending invitations", () => {
  const I = "/v1/workspaces/ws_acme/invitations";
  const invite = (
    email: string,
    role = "WORKSPACE_ROLE_MEMBER",
    as = "usr_ada",
  ) =>
    call("POST", "/v1/workspaces/ws_acme/members:invite", as, { email, role });
  const list = async (as = "usr_ada", q = "") =>
    body(await call("GET", `${I}${q}`, as));
  const idOf = async (email: string) =>
    (await list()).invitations.find((i: any) => i.email === email).id;

  it("lists the pending ones, with when they lapse", async () => {
    await invite("grace@example.com", "WORKSPACE_ROLE_ADMIN");
    const [grace] = (await list()).invitations;
    expect(grace).toMatchObject({
      workspaceId: "ws_acme",
      email: "grace@example.com",
      role: "WORKSPACE_ROLE_ADMIN",
    });
    expect(
      Date.parse(grace.expiresAt) - Date.parse(grace.timestamps.createdAt),
    ).toBe(7 * 86_400_000);
    // Members can't read them.
    const alan = await call("GET", I, "usr_alan");
    expect(alan.status).toBe(403);
  });

  it("pages WorkOS's invitations of every state, answering the pending", async () => {
    for (const n of [1, 2, 3]) await invite(`p${n}@example.com`);
    await call("DELETE", `${I}/${await idOf("p1@example.com")}`, "usr_ada");
    const first = await list("usr_ada", "?page.size=2");
    expect(first.invitations.map((i: any) => i.email)).toEqual([
      "p2@example.com",
    ]);
    expect(first.nextPageToken).toBe("2");
    const rest = await list("usr_ada", "?page.size=2&page.token=2");
    expect(rest.invitations.map((i: any) => i.email)).toEqual([
      "p3@example.com",
    ]);
    expect(rest.nextPageToken).toBe("");
    expect((await call("GET", `${I}?page.token=x`, "usr_ada")).status).toBe(
      400,
    );
  });

  it("resends a pending invitation", async () => {
    await invite("grace@example.com");
    const id = await idOf("grace@example.com");
    const r = await call("POST", `${I}/${id}:resend`, "usr_ada", {});
    expect(r.status).toBe(200);
    expect(body(r).invitation).toMatchObject({
      id,
      email: "grace@example.com",
    });
    expect(
      (await call("POST", `${I}/inv_nope:resend`, "usr_ada", {})).status,
    ).toBe(404);
  });

  it("revokes once, and again as a retry", async () => {
    await invite("grace@example.com");
    const id = await idOf("grace@example.com");
    expect((await call("DELETE", `${I}/${id}`, "usr_ada")).status).toBe(200);
    expect((await list()).invitations).toEqual([]);
    expect((await call("DELETE", `${I}/${id}`, "usr_ada")).status).toBe(200);
    const resend = await call("POST", `${I}/${id}:resend`, "usr_ada", {});
    expect(resend.status).toBe(400);
    expect(body(resend).message).toBe("invitation is revoked");
    // A revoked invitation no longer stands in the way of a new one.
    expect((await invite("grace@example.com")).status).toBe(200);
  });

  it("refuses an expired or accepted invitation", async () => {
    await invite("grace@example.com");
    await invite("kay@example.com");
    const grace = invitations.find((i) => i.email === "grace@example.com")!,
      kay = invitations.find((i) => i.email === "kay@example.com")!;
    grace.expiresAt = new Date(Date.now() - 1000).toISOString();
    kay.state = "accepted";
    expect((await list()).invitations).toEqual([]);
    for (const [inv, state] of [
      [grace, "expired"],
      [kay, "accepted"],
    ] as const) {
      for (const [method, path] of [
        ["DELETE", `${I}/${inv.id}`],
        ["POST", `${I}/${inv.id}:resend`],
      ]) {
        const r = await call(method!, path!, "usr_ada", {});
        expect(r.status, `${method} ${state}`).toBe(400);
        expect(body(r).message).toBe(`invitation is ${state}`);
      }
    }
    // An expired invitation no longer stands in the way of a new one.
    expect((await invite("grace@example.com")).status).toBe(200);
  });

  it("lets only an owner resend or revoke an owner's invitation", async () => {
    await invite("kay@example.com", "WORKSPACE_ROLE_OWNER");
    await invite("lee@example.com", "WORKSPACE_ROLE_ADMIN");
    Object.assign(config, { alanRole: "WORKSPACE_ROLE_ADMIN" });
    const kay = await idOf("kay@example.com"),
      lee = await idOf("lee@example.com");
    for (const [method, path] of [
      ["DELETE", `${I}/${kay}`],
      ["POST", `${I}/${kay}:resend`],
    ] as const)
      expect((await call(method, path, "usr_alan", {})).status).toBe(403);
    expect(
      (await call("POST", `${I}/${lee}:resend`, "usr_alan", {})).status,
    ).toBe(200);
    expect((await call("DELETE", `${I}/${lee}`, "usr_alan")).status).toBe(200);
    expect((await call("DELETE", `${I}/${kay}`, "usr_ada")).status).toBe(200);
  });

  it("hides another workspace's invitation", async () => {
    await invite("grace@example.com");
    const id = await idOf("grace@example.com");
    db.workspaces.set("ws_other", { id: "ws_other", slug: "other" });
    db.memberships.push({
      id: "m_other",
      workspaceId: "ws_other",
      userId: "usr_ada",
      role: "WORKSPACE_ROLE_OWNER",
      createdAt: "2026-10-01T00:00:00Z",
    });
    const r = await call(
      "DELETE",
      `/v1/workspaces/ws_other/invitations/${id}`,
      "usr_ada",
    );
    expect(r.status).toBe(404);
    expect(body(r).message).toBe("invitation not found");
  });
});

describe("Foundry plan", () => {
  const plan = async (as = "usr_ada") =>
    body(await call("GET", "/v1/foundry/plan?workspaceId=ws_acme", as)).plan;
  const post = (path: string, data: unknown, as = "usr_ada") =>
    call("POST", path, as, data);

  it("seeds Acme on Pro, which the Data routes' gate reads", async () => {
    expect(await plan()).toMatchObject({
      tier: "FOUNDRY_TIER_PRO",
      cancelAtPeriodEnd: false,
    });
    expect(isFoundryPro("ws_acme")).toBe(true);
    // Max passes the gate as Pro does.
    setFoundryPlan("ws_acme", "FOUNDRY_TIER_MAX");
    expect(isFoundryPro("ws_acme")).toBe(true);
    expect((await plan()).tier).toBe("FOUNDRY_TIER_MAX");
    setFoundryPlan("ws_acme", "FOUNDRY_TIER_FREE");
    expect(isFoundryPro("ws_acme")).toBe(false);
    expect(await plan()).toEqual({ tier: "FOUNDRY_TIER_FREE" });
  });

  describe("from Free", () => {
    // Acme is seeded on Pro; these start it on Free.
    beforeEach(() => setFoundryPlan("ws_acme", "FOUNDRY_TIER_FREE"));

    it("starts Free and needs a workspace", async () => {
      expect(await plan()).toEqual({ tier: "FOUNDRY_TIER_FREE" });
      // Members can read it.
      expect(await plan("usr_alan")).toEqual({ tier: "FOUNDRY_TIER_FREE" });
      expect((await call("GET", "/v1/foundry/plan", "usr_ada")).status).toBe(
        400,
      );
    });

    it("checks out through the checkout page and returns to billing", async () => {
      const r = await post("/v1/foundry/plan:checkout", {
        workspaceId: "ws_acme",
        clientToken: "t1",
        promoCode: "FOUNDRYTEST50",
      });
      const url = new URL(body(r).checkoutUrl);
      expect(url.origin + url.pathname).toBe(
        "http://127.0.0.1:4999/mock/checkout",
      );
      expect(body(r).plan).toEqual({ tier: "FOUNDRY_TIER_FREE" });

      const page = fakeResponse();
      expect(
        handleBillingPage(
          { method: "GET" } as IncomingMessage,
          page.res,
          url,
          "",
        ),
      ).toBe(true);
      expect(page.status).toBe(200);
      expect(page.body).toContain("<h1>Foundry Pro</h1>");
      expect(page.body).toContain("Pay and subscribe");

      const paid = fakeResponse();
      handleBillingPage(
        { method: "POST" } as IncomingMessage,
        paid.res,
        new URL("/mock/checkout", process.env.MOCK_ORIGIN),
        "session=" + url.searchParams.get("session"),
      );
      expect(paid.status).toBe(303);
      expect(paid.headers.Location).toBe(
        "http://localhost:3999/settings/billing",
      );
      expect(await plan()).toMatchObject({
        tier: "FOUNDRY_TIER_PRO",
        cancelAtPeriodEnd: false,
        pastDue: false,
      });
      // A session pays once.
      const again = fakeResponse();
      handleBillingPage(
        { method: "POST" } as IncomingMessage,
        again.res,
        new URL("/mock/checkout", process.env.MOCK_ORIGIN),
        "session=" + url.searchParams.get("session"),
      );
      expect(again.status).toBe(404);
      // Already Pro: checkout attaches nothing.
      const held = await post("/v1/foundry/plan:checkout", {
        workspaceId: "ws_acme",
        clientToken: "t2",
      });
      expect(body(held).checkoutUrl).toBeUndefined();
      expect(body(held).plan.tier).toBe("FOUNDRY_TIER_PRO");
    });

    it("buys Max through the checkout page", async () => {
      const r = await post("/v1/foundry/plan:checkout", {
        workspaceId: "ws_acme",
        clientToken: "t1",
        tier: "FOUNDRY_TIER_MAX",
      });
      const url = new URL(body(r).checkoutUrl);
      const page = fakeResponse();
      handleBillingPage(
        { method: "GET" } as IncomingMessage,
        page.res,
        url,
        "",
      );
      expect(page.body).toContain("<h1>Foundry Max</h1>");
      handleBillingPage(
        { method: "POST" } as IncomingMessage,
        fakeResponse().res,
        new URL("/mock/checkout", process.env.MOCK_ORIGIN),
        "session=" + url.searchParams.get("session"),
      );
      expect(await plan()).toMatchObject({
        tier: "FOUNDRY_TIER_MAX",
        cancelAtPeriodEnd: false,
      });
      expect(isFoundryPro("ws_acme")).toBe(true);
    });

    it("reads an unset or UNSPECIFIED tier as Pro and refuses others", async () => {
      config.checkoutCardOnFile = true;
      for (const tier of [
        "FOUNDRY_TIER_FREE",
        "FOUNDRY_TIER_BUSINESS",
        "constructor",
      ]) {
        const r = await post("/v1/foundry/plan:checkout", {
          workspaceId: "ws_acme",
          clientToken: `t-${tier}`,
          tier,
        });
        expect(r.status, tier).toBe(400);
        expect(body(r).message).toBe(
          "tier must be FOUNDRY_TIER_PRO or FOUNDRY_TIER_MAX",
        );
      }
      await post("/v1/foundry/plan:checkout", {
        workspaceId: "ws_acme",
        clientToken: "t1",
        tier: "FOUNDRY_TIER_UNSPECIFIED",
      });
      await plan();
      expect((await plan()).tier).toBe("FOUNDRY_TIER_PRO");
    });

    it("refuses a bad code, a repeated token and non-managers", async () => {
      const bad = await post("/v1/foundry/plan:checkout", {
        workspaceId: "ws_acme",
        clientToken: "t1",
        promoCode: "NOPE",
      });
      expect(bad.status).toBe(400);
      expect(
        (await post("/v1/foundry/plan:checkout", { workspaceId: "ws_acme" }))
          .status,
      ).toBe(400);
      // The refused code charged nothing, so its token is still unused.
      expect(
        (
          await post("/v1/foundry/plan:checkout", {
            workspaceId: "ws_acme",
            clientToken: "t1",
          })
        ).status,
      ).toBe(200);
      const repeat = await post("/v1/foundry/plan:checkout", {
        workspaceId: "ws_acme",
        clientToken: "t1",
      });
      expect(repeat.status).toBe(503);
      for (const path of [
        "/v1/foundry/plan:checkout",
        "/v1/foundry/plan:cancel",
        "/v1/foundry/plan:resume",
        "/v1/billing/portal",
      ])
        expect(
          (
            await post(
              path,
              { workspaceId: "ws_acme", clientToken: "t9" },
              "usr_alan",
            )
          ).status,
          path,
        ).toBe(403);
    });

    it("charges a card on file, reading Free once", async () => {
      config.checkoutCardOnFile = true;
      const r = await post("/v1/foundry/plan:checkout", {
        workspaceId: "ws_acme",
        clientToken: "t1",
      });
      expect(body(r)).toEqual({ plan: { tier: "FOUNDRY_TIER_FREE" } });
      expect((await plan()).tier).toBe("FOUNDRY_TIER_FREE");
      expect((await plan()).tier).toBe("FOUNDRY_TIER_PRO");
    });

    it("cancels and resumes a paid plan only", async () => {
      const ws = { workspaceId: "ws_acme" };
      expect((await post("/v1/foundry/plan:cancel", ws)).status).toBe(400);
      expect((await post("/v1/foundry/plan:resume", ws)).status).toBe(400);
      config.checkoutCardOnFile = true;
      await post("/v1/foundry/plan:checkout", { ...ws, clientToken: "t" });
      const cancelled = await post("/v1/foundry/plan:cancel", ws);
      expect(body(cancelled).plan).toMatchObject({
        tier: "FOUNDRY_TIER_PRO",
        cancelAtPeriodEnd: true,
      });
      const resumed = await post("/v1/foundry/plan:resume", ws);
      expect(body(resumed).plan.cancelAtPeriodEnd).toBe(false);
    });
  });

  describe("switching between Pro and Max", () => {
    const checkout = (clientToken: string, tier?: string) =>
      post("/v1/foundry/plan:checkout", {
        workspaceId: "ws_acme",
        clientToken,
        tier,
      });

    it("switches to Max at once, reading the old plan once, and to Pro with the period", async () => {
      const up = await checkout("t1", "FOUNDRY_TIER_MAX");
      // A switch charges the card on file: no checkout page.
      expect(body(up).checkoutUrl).toBeUndefined();
      expect(body(up).plan.tier).toBe("FOUNDRY_TIER_PRO");
      expect((await plan()).tier).toBe("FOUNDRY_TIER_PRO");
      expect(await plan()).toMatchObject({
        tier: "FOUNDRY_TIER_MAX",
        cancelAtPeriodEnd: false,
      });
      expect(isFoundryPro("ws_acme")).toBe(true);
      // The same token again is one purchase, not a second switch.
      expect((await checkout("t1", "FOUNDRY_TIER_PRO")).status).toBe(503);

      const down = await checkout("t2", "FOUNDRY_TIER_PRO");
      expect(body(down).checkoutUrl).toBeUndefined();
      const switching = {
        tier: "FOUNDRY_TIER_MAX",
        cancelAtPeriodEnd: true,
        nextPlanCode: "pro",
      };
      expect(body(down).plan).toMatchObject(switching);
      expect(await plan()).toMatchObject(switching);
      Object.assign(config, { foundryPeriodEnded: true });
      expect((await plan()).tier).toBe("FOUNDRY_TIER_PRO");
      expect(isFoundryPro("ws_acme")).toBe(true);
    });

    it("attaches nothing for the tier held, Pro when unset", async () => {
      const pro = await checkout("t1");
      expect(body(pro)).toEqual({ plan: await plan() });
      expect(body(pro).plan.tier).toBe("FOUNDRY_TIER_PRO");
      setFoundryPlan("ws_acme", "FOUNDRY_TIER_MAX");
      const max = await checkout("t2", "FOUNDRY_TIER_MAX");
      expect(body(max).checkoutUrl).toBeUndefined();
      expect(body(max).plan.tier).toBe("FOUNDRY_TIER_MAX");
      // Neither used its token.
      expect((await checkout("t1", "FOUNDRY_TIER_PRO")).status).toBe(200);
    });

    it("cancels and resumes Max, and a switch renews a cancelled plan", async () => {
      setFoundryPlan("ws_acme", "FOUNDRY_TIER_MAX");
      const ws = { workspaceId: "ws_acme" };
      expect(
        body(await post("/v1/foundry/plan:cancel", ws)).plan,
      ).toMatchObject({
        tier: "FOUNDRY_TIER_MAX",
        cancelAtPeriodEnd: true,
      });
      expect(
        body(await post("/v1/foundry/plan:resume", ws)).plan,
      ).toMatchObject({
        tier: "FOUNDRY_TIER_MAX",
        cancelAtPeriodEnd: false,
      });
      await post("/v1/foundry/plan:cancel", ws);
      setFoundryPlan("ws_acme", "FOUNDRY_TIER_PRO");
      await post("/v1/foundry/plan:cancel", ws);
      await checkout("t1", "FOUNDRY_TIER_MAX");
      await plan();
      expect(await plan()).toMatchObject({
        tier: "FOUNDRY_TIER_MAX",
        cancelAtPeriodEnd: false,
      });
    });

    it("refuses members", async () => {
      expect(
        (
          await post(
            "/v1/foundry/plan:checkout",
            {
              workspaceId: "ws_acme",
              clientToken: "t",
              tier: "FOUNDRY_TIER_MAX",
            },
            "usr_alan",
          )
        ).status,
      ).toBe(403);
      expect((await plan()).tier).toBe("FOUNDRY_TIER_PRO");
    });
  });

  it("opens the billing portal page", async () => {
    const r = await post("/v1/billing/portal", { workspaceId: "ws_acme" });
    const url = new URL(body(r).portalUrl);
    const page = fakeResponse();
    expect(
      handleBillingPage(
        { method: "GET" } as IncomingMessage,
        page.res,
        url,
        "",
      ),
    ).toBe(true);
    expect(page.body).toContain("Acme");
    expect(
      handleBillingPage(
        { method: "GET" } as IncomingMessage,
        fakeResponse().res,
        new URL("/mock/elsewhere", process.env.MOCK_ORIGIN),
        "",
      ),
    ).toBe(false);
  });
});

function fakeResponse() {
  const out = {
    status: 0,
    headers: {} as Record<string, string>,
    body: "",
    res: undefined as unknown as ServerResponse,
  };
  out.res = {
    writeHead(status: number, headers: Record<string, string> = {}) {
      out.status = status;
      out.headers = headers;
      return this;
    },
    end(chunk?: string) {
      out.body = chunk || "";
      return this;
    },
  } as unknown as ServerResponse;
  return out;
}
