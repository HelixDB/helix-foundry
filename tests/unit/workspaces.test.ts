import { afterEach, describe, expect, it, vi } from "vitest";
import type { WhoamiResponse } from "@/shared/wfe";
import {
  createWorkspace,
  likelyWorkspace,
  shellUser,
  shellWorkspaces,
  slugify,
  workspacesBesideWhoami,
  workspacesQuery,
} from "@/web/workspaces";

afterEach(() => vi.unstubAllGlobals());

describe("workspaces", () => {
  it.each([
    ["Acme", "acme"],
    ["Acme Inc.", "acme-inc"],
    ["  Café   Ünïcode  ", "cafe-unicode"],
    ["--x--", "x"],
    ["日本", ""],
    ["a".repeat(80), "a".repeat(64)],
    ["a".repeat(63) + " b", "a".repeat(63)],
  ])("slugify(%j) is %j", (name, slug) => {
    expect(slugify(name)).toBe(slug);
    if (slug) expect(slug).toMatch(/^[a-z0-9][a-z0-9_-]{0,63}$/);
  });

  const me: WhoamiResponse = {
    user: { id: "u1", email: "ada@example.com", displayName: "Ada" },
    workspaces: [
      { workspaceId: "w1", role: "WORKSPACE_ROLE_OWNER" },
      { workspaceId: "w2", role: "WORKSPACE_ROLE_ADMIN" },
      { workspaceId: "w3" },
    ],
  };

  it("joins memberships with workspace names", () => {
    expect(
      shellWorkspaces(me, [
        { id: "w1", slug: "acme", displayName: "Acme" },
        { id: "w2", slug: "beta" },
        { id: "w3" },
        { id: "w4", slug: "gone", status: "RESOURCE_STATUS_DELETED" },
      ]),
    ).toEqual([
      { id: "w1", slug: "acme", name: "Acme", role: "owner" },
      { id: "w2", slug: "beta", name: "beta", role: "admin" },
      { id: "w3", slug: "w3", name: "w3", role: "member" },
    ]);
  });

  it("reads ahead for the linked workspace, the last chosen, or the only one", () => {
    const only: WhoamiResponse = { ...me, workspaces: [{ workspaceId: "w1" }] };
    let stored: string | null = null;
    vi.stubGlobal("localStorage", { getItem: () => stored });
    expect(likelyWorkspace(me, null)).toBeUndefined();
    expect(likelyWorkspace(only, null)).toBe("w1");
    expect(likelyWorkspace({ user: me.user }, null)).toBeUndefined();
    // A link's, only when the user belongs to it.
    expect(likelyWorkspace(me, "w2")).toBe("w2");
    expect(likelyWorkspace(me, "w9")).toBeUndefined();
    stored = "w3";
    expect(likelyWorkspace(me, null)).toBe("w3");
    expect(likelyWorkspace(me, "w9")).toBe("w3");
    expect(likelyWorkspace(me, "w1")).toBe("w1");
    // One the user has left is no one's to read.
    stored = "w9";
    expect(likelyWorkspace(me, null)).toBeUndefined();
    expect(likelyWorkspace(only, null)).toBe("w1");
  });

  it("keeps a member's query access, when the WFE says it", () => {
    const access = (queryRead?: { mode: string }) => ({
      version: "2",
      read: { mode: "all" },
      ...(queryRead ? { queryRead } : {}),
    });
    const said: WhoamiResponse = {
      user: me.user,
      workspaces: [
        {
          workspaceId: "w1",
          role: "WORKSPACE_ROLE_MEMBER",
          projectAccess: access({ mode: "none" }),
        },
        {
          workspaceId: "w2",
          role: "WORKSPACE_ROLE_MEMBER",
          projectAccess: access(),
        },
        {
          workspaceId: "w3",
          role: "WORKSPACE_ROLE_OWNER",
          projectAccess: access({ mode: "all" }),
        },
        { workspaceId: "w4", role: "WORKSPACE_ROLE_MEMBER" },
      ],
    };
    expect(
      shellWorkspaces(said, [
        { id: "w1" },
        { id: "w2" },
        { id: "w3" },
        { id: "w4" },
      ]).map((w) => w.queryRead),
    ).toEqual([{ mode: "none" }, {}, undefined, undefined]);
  });

  it("names the user", () => {
    expect(shellUser(me)).toEqual({
      id: "u1",
      email: "ada@example.com",
      name: "Ada",
    });
    expect(shellUser({ user: { id: "u", email: "e@x.test" } }).name).toBe(
      "e@x.test",
    );
  });

  it("reads every page of the user's workspaces", async () => {
    const urls: string[] = [];
    const pages = [
      { workspaces: [{ id: "w1" }, { id: "w2" }], nextPageToken: "t2" },
      { workspaces: [{ id: "w3" }], nextPageToken: "t3" },
      { workspaces: [] },
    ];
    vi.stubGlobal(
      "fetch",
      vi.fn(async (url: string) => {
        urls.push(url);
        return Response.json(pages.shift());
      }),
    );
    expect(await workspacesQuery.queryFn()).toEqual({
      workspaces: [{ id: "w1" }, { id: "w2" }, { id: "w3" }],
    });
    expect(urls).toEqual([
      "/papi/v1/workspaces?page.size=200",
      "/papi/v1/workspaces?page.size=200&page.token=t2",
      "/papi/v1/workspaces?page.size=200&page.token=t3",
    ]);
  });

  // Read beside whoami, a 401 is whoami's to answer: this read fails, and
  // the page stays where it is; the list's own read still leaves for
  // sign-in.
  it("leaves a 401 beside whoami to whoami, and only there", async () => {
    const assigned: string[] = [];
    vi.stubGlobal(
      "fetch",
      vi.fn(async () =>
        Response.json({ message: "no session" }, { status: 401 }),
      ),
    );
    vi.stubGlobal("window", {
      location: {
        pathname: "/data",
        search: "",
        hash: "",
        assign: (to: string) => assigned.push(to),
      },
    });
    await expect(workspacesBesideWhoami.queryFn()).rejects.toMatchObject({
      status: 401,
    });
    expect(assigned).toEqual([]);
    await expect(workspacesQuery.queryFn()).rejects.toMatchObject({
      status: 401,
    });
    expect(assigned).toHaveLength(1);
    expect(workspacesBesideWhoami.queryKey).toBe(workspacesQuery.queryKey);
  });

  describe("createWorkspace", () => {
    // The WFE's answers in order; the slugs it was sent.
    const replies = (...answers: Response[]) => {
      const slugs: string[] = [];
      vi.stubGlobal(
        "fetch",
        vi.fn(async (url: string, init?: RequestInit) => {
          if (url === "/papi/csrf")
            return Response.json({ token: "t", expiresInSeconds: 3600 });
          slugs.push(JSON.parse(String(init?.body)).slug);
          return answers.shift()!;
        }),
      );
      return slugs;
    };
    const refusal = (status: number, code: number, message: string) =>
      Response.json({ code, message, details: [] }, { status });

    it("sends this browser's first touch, on a retry too", async () => {
      const bodies: unknown[] = [];
      // Stored before the read's clock: a touch later than now is refused.
      const at = Date.now() - 1000;
      vi.stubGlobal("localStorage", {
        getItem: () =>
          JSON.stringify({ source: "github", landing_path: "/", at }),
      });
      vi.stubGlobal(
        "fetch",
        vi.fn(async (url: string, init?: RequestInit) => {
          if (url === "/papi/csrf")
            return Response.json({ token: "t", expiresInSeconds: 3600 });
          bodies.push(JSON.parse(String(init?.body)));
          return bodies.length === 1
            ? refusal(409, 6, "already exists")
            : Response.json({ id: "ws_4" });
        }),
      );
      await createWorkspace("Acme");
      expect(bodies).toHaveLength(2);
      for (const body of bodies)
        expect(body).toMatchObject({ attribution: { utmSource: "github" } });
    });

    it("sends no attribution without a first touch", async () => {
      const bodies: unknown[] = [];
      vi.stubGlobal(
        "fetch",
        vi.fn(async (url: string, init?: RequestInit) => {
          if (url === "/papi/csrf")
            return Response.json({ token: "t", expiresInSeconds: 3600 });
          bodies.push(JSON.parse(String(init?.body)));
          return Response.json({ id: "ws_5" });
        }),
      );
      await createWorkspace("Acme");
      expect(bodies[0]).not.toHaveProperty("attribution");
    });

    it("sends the name's slug", async () => {
      const slugs = replies(Response.json({ id: "ws_1", slug: "acme-inc" }));
      expect(await createWorkspace(" Acme Inc. ")).toMatchObject({
        id: "ws_1",
      });
      expect(slugs).toEqual(["acme-inc"]);
    });

    it.each([
      [refusal(409, 6, 'workspace "acme" already exists'), "Acme"],
      [refusal(400, 3, 'slug: "personal" is reserved'), "Personal"],
    ])("adds a suffix once when the slug is unusable", async (first, name) => {
      const slugs = replies(first, Response.json({ id: "ws_2" }));
      expect(await createWorkspace(name)).toMatchObject({ id: "ws_2" });
      expect(slugs).toHaveLength(2);
      expect(slugs[1]).toMatch(new RegExp(`^${slugify(name)}-[a-z0-9]{4}$`));
    });

    it("keeps a long slug within 64 characters", async () => {
      const slugs = replies(
        refusal(409, 6, "already exists"),
        Response.json({ id: "ws_3" }),
      );
      await createWorkspace("a".repeat(58) + "-b" + "c".repeat(10));
      // Cut at 59, where a hyphen would end it: dropped, not doubled.
      expect(slugs[1]).toMatch(/^a{58}-[a-z0-9]{4}$/);
      expect(slugs[1]!.length).toBeLessThanOrEqual(64);
    });

    it("gives up after one retry, and on any other refusal", async () => {
      const taken = refusal(409, 6, "already exists");
      replies(taken, refusal(409, 6, "already exists"));
      await expect(createWorkspace("Acme")).rejects.toMatchObject({
        status: 409,
      });
      const slugs = replies(
        refusal(400, 3, 'region "us-east-2" is not enabled'),
      );
      await expect(createWorkspace("Acme")).rejects.toMatchObject({
        message: 'region "us-east-2" is not enabled',
      });
      expect(slugs).toEqual(["acme"]);
    });
  });
});
