import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { HttpMethod } from "@/shared/route-template";
import { compileTemplate, matchTemplate } from "@/shared/route-template";
import type { MockReply } from "../../mock/http";
import { routes } from "../../mock/routes";
import { db, resetState } from "../../mock/state";

// How the mock WFE keeps a person's Founder threads (mock/routes/agent.ts),
// as the backend will: pins, groups and settle marks on each thread, the
// person's groups (made once per client token, renamed, deleted) and their
// auto-settle setting, all per person and workspace, a grantee's too, read
// back with the list; what is left out of a change stays, and none of it is
// activity.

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

const A = "/v1/workspaces/ws_acme/foundry/agent";
let token = 0;
/** A new thread of `userId`'s, by its first message. */
async function thread(text = "Hi", userId = "usr_ada") {
  const r = await call(
    "POST",
    `${A}/turns`,
    { text, clientToken: `t${++token}` },
    userId,
  );
  expect(r.status).toBe(200);
  return r.body.thread.id as string;
}
const patch = (id: string, body: unknown, userId = "usr_ada") =>
  call("PATCH", `${A}/threads/${id}`, body, userId);
const group = (
  name: unknown,
  clientToken = `g${++token}`,
  userId = "usr_ada",
) => call("POST", `${A}/thread-groups`, { name, clientToken }, userId);
const list = async (userId = "usr_ada") =>
  (await call("GET", `${A}/threads`, undefined, userId)).body;
const code = (r: { status: number; body: any }) => [r.status, r.body.code];

beforeEach(() => {
  vi.useFakeTimers({ toFake: ["Date"] });
  vi.setSystemTime(new Date("2026-12-15T12:00:00Z"));
  resetState();
  token = 0;
});
afterEach(() => vi.useRealTimers());

describe("a thread's pin, group and settle mark", () => {
  it("starts with none, and lists no groups and no setting", async () => {
    const id = await thread();
    const l = await list();
    expect(l.threads[0]).not.toHaveProperty("pinnedAt");
    expect(l.threads[0]).not.toHaveProperty("groupId");
    expect(l.threads[0]).not.toHaveProperty("settleMark");
    expect(l.threads[0].id).toBe(id);
    expect(l.groups).toEqual([]);
    expect(l).not.toHaveProperty("autoSettle");
  });

  it("pins and unpins, keeping the first pin's time, and never touches updatedAt", async () => {
    const id = await thread();
    // The reply ends (its thread's last activity) before the pin, which
    // then moves nothing.
    vi.setSystemTime(new Date("2026-12-15T12:30:00Z"));
    const before = (await list()).threads[0].updatedAt;
    vi.setSystemTime(new Date("2026-12-15T13:00:00Z"));
    const pinned = await patch(id, { pinned: true });
    expect(pinned.status).toBe(200);
    expect(pinned.body.thread.pinnedAt).toBe("2026-12-15T13:00:00.000Z");
    vi.setSystemTime(new Date("2026-12-15T14:00:00Z"));
    expect((await patch(id, { pinned: true })).body.thread.pinnedAt).toBe(
      "2026-12-15T13:00:00.000Z",
    );
    const unpinned = await patch(id, { pinned: false });
    expect(unpinned.body.thread).not.toHaveProperty("pinnedAt");
    expect(unpinned.body.thread.updatedAt).toBe(before);
  });

  it("marks settled and kept at the change's time, and clears the mark", async () => {
    const id = await thread();
    const settled = await patch(id, {
      settle: "FOUNDRY_THREAD_SETTLE_SETTLED",
    });
    expect(settled.body.thread).toMatchObject({
      settleMark: "FOUNDRY_THREAD_SETTLE_SETTLED",
      settleMarkedAt: "2026-12-15T12:00:00.000Z",
    });
    const kept = await patch(id, { settle: "FOUNDRY_THREAD_SETTLE_KEPT" });
    expect(kept.body.thread.settleMark).toBe("FOUNDRY_THREAD_SETTLE_KEPT");
    const cleared = await patch(id, {
      settle: "FOUNDRY_THREAD_SETTLE_UNSPECIFIED",
    });
    expect(cleared.body.thread).not.toHaveProperty("settleMark");
    expect(cleared.body.thread).not.toHaveProperty("settleMarkedAt");
  });

  it("clears a SETTLED mark on pinning, even in the same change, and keeps a KEPT one", async () => {
    const a = await thread("a"),
      b = await thread("b");
    await patch(a, { settle: "FOUNDRY_THREAD_SETTLE_SETTLED" });
    expect((await patch(a, { pinned: true })).body.thread).not.toHaveProperty(
      "settleMark",
    );
    const both = await patch(b, {
      settle: "FOUNDRY_THREAD_SETTLE_SETTLED",
      pinned: true,
    });
    expect(both.body.thread).not.toHaveProperty("settleMark");
    await patch(b, { pinned: false, settle: "FOUNDRY_THREAD_SETTLE_KEPT" });
    expect((await patch(b, { pinned: true })).body.thread.settleMark).toBe(
      "FOUNDRY_THREAD_SETTLE_KEPT",
    );
  });

  it("changes nothing a change leaves out", async () => {
    const id = await thread();
    const g = (await group("Pricing")).body.group;
    await patch(id, {
      pinned: true,
      groupId: g.id,
      settle: "FOUNDRY_THREAD_SETTLE_KEPT",
    });
    const same = await patch(id, {});
    expect(same.body.thread).toMatchObject({
      groupId: g.id,
      settleMark: "FOUNDRY_THREAD_SETTLE_KEPT",
    });
    expect(same.body.thread.pinnedAt).toBeTruthy();
  });

  it('puts a thread in one of the person\'s groups, and takes it out with ""', async () => {
    const id = await thread();
    const g = (await group("Pricing")).body.group;
    expect((await patch(id, { groupId: g.id })).body.thread.groupId).toBe(g.id);
    expect((await list()).threads[0].groupId).toBe(g.id);
    expect((await patch(id, { groupId: "" })).body.thread).not.toHaveProperty(
      "groupId",
    );
  });

  it("refuses a group that isn't the person's, and a change it can't read", async () => {
    const id = await thread();
    const alans = (await group("Pricing", "x", "usr_alan")).body.group;
    expect(code(await patch(id, { groupId: alans.id }))).toEqual([400, 3]);
    expect(code(await patch(id, { groupId: "tgr_nope" }))).toEqual([400, 3]);
    expect(code(await patch(id, { pinned: "yes" }))).toEqual([400, 3]);
    expect(code(await patch(id, { groupId: 7 }))).toEqual([400, 3]);
    expect(code(await patch(id, { settle: "ARCHIVED" }))).toEqual([400, 3]);
    // A refused change changes nothing.
    expect((await list()).threads[0]).not.toHaveProperty("groupId");
  });

  it("keeps threads private: another person's is NOT_FOUND", async () => {
    const id = await thread();
    expect(code(await patch(id, { pinned: true }, "usr_alan"))).toEqual([
      404, 5,
    ]);
    expect(code(await patch("thr_nope", { pinned: true }))).toEqual([404, 5]);
  });
});

describe("a person's groups", () => {
  it("are made in order, trimmed, and listed with the threads", async () => {
    const a = await group("  Pricing  "),
      b = await group("Renewals");
    expect(a.body.group).toMatchObject({
      name: "Pricing",
      createdAt: "2026-12-15T12:00:00.000Z",
    });
    expect((await list()).groups.map((g: { name: string }) => g.name)).toEqual([
      "Pricing",
      "Renewals",
    ]);
    expect(b.body.group.id).not.toBe(a.body.group.id);
  });

  it("makes a group once per client token, and needs one", async () => {
    const first = await group("Pricing", "same"),
      again = await group("Pricing", "same");
    expect(again.status).toBe(200);
    expect(again.body.group.id).toBe(first.body.group.id);
    expect((await list()).groups).toHaveLength(1);
    expect(code(await group("Other", ""))).toEqual([400, 3]);
  });

  it("refuses an empty name, one over 80 characters or with a control character, and one taken whatever its case", async () => {
    expect(code(await group("   "))).toEqual([400, 3]);
    expect(code(await group(7))).toEqual([400, 3]);
    expect(code(await group("x".repeat(81)))).toEqual([400, 3]);
    expect(code(await group("Pri\ncing"))).toEqual([400, 3]);
    expect((await group("📈".repeat(80))).status).toBe(200);
    await group("Pricing");
    expect(code(await group("PRICING"))).toEqual([409, 6]);
    // Another person, or workspace, may use it.
    expect((await group("Pricing", "a1", "usr_alan")).status).toBe(200);
  });

  it("keeps at most 50", async () => {
    for (let i = 0; i < 50; i++)
      expect((await group(`Group ${i}`)).status).toBe(200);
    expect(code(await group("One more"))).toEqual([400, 9]);
  });

  it("renames a group, refusing a taken name but not its own in another case", async () => {
    const a = (await group("Pricing")).body.group;
    await group("Renewals");
    const r = await call("PATCH", `${A}/thread-groups/${a.id}`, {
      name: " pricing ",
    });
    expect(r.body.group).toMatchObject({ id: a.id, name: "pricing" });
    expect(
      code(
        await call("PATCH", `${A}/thread-groups/${a.id}`, { name: "renewals" }),
      ),
    ).toEqual([409, 6]);
    expect(
      code(await call("PATCH", `${A}/thread-groups/${a.id}`, { name: "" })),
    ).toEqual([400, 3]);
    expect(
      code(
        await call(
          "PATCH",
          `${A}/thread-groups/${a.id}`,
          { name: "Mine" },
          "usr_alan",
        ),
      ),
    ).toEqual([404, 5]);
  });

  it("deletes a group, leaving its threads in no group", async () => {
    const id = await thread();
    const g = (await group("Pricing")).body.group;
    await patch(id, { groupId: g.id });
    expect(
      code(
        await call(
          "DELETE",
          `${A}/thread-groups/${g.id}`,
          undefined,
          "usr_alan",
        ),
      ),
    ).toEqual([404, 5]);
    expect((await call("DELETE", `${A}/thread-groups/${g.id}`)).status).toBe(
      200,
    );
    const l = await list();
    expect(l.groups).toEqual([]);
    expect(l.threads[0]).not.toHaveProperty("groupId");
    expect(code(await call("DELETE", `${A}/thread-groups/${g.id}`))).toEqual([
      404, 5,
    ]);
    // Its name is free again.
    expect((await group("Pricing")).status).toBe(200);
  });

  it("are a grantee's own too", async () => {
    const r = await group("Mine", "e1", "usr_eve");
    expect(r.status).toBe(200);
    expect((await list("usr_eve")).groups).toHaveLength(1);
    expect((await list()).groups).toEqual([]);
  });
});

describe("the auto-settle setting", () => {
  it("is each person's, set and read back with the threads", async () => {
    const r = await call("PUT", `${A}/thread-settings`, {
      autoSettle: "FOUNDRY_THREAD_AUTO_SETTLE_WEEK",
    });
    expect(r.body).toEqual({ autoSettle: "FOUNDRY_THREAD_AUTO_SETTLE_WEEK" });
    expect((await list()).autoSettle).toBe("FOUNDRY_THREAD_AUTO_SETTLE_WEEK");
    expect(await list("usr_alan")).not.toHaveProperty("autoSettle");
    const off = await call(
      "PUT",
      `${A}/thread-settings`,
      { autoSettle: "FOUNDRY_THREAD_AUTO_SETTLE_OFF" },
      "usr_eve",
    );
    expect(off.status).toBe(200);
  });

  it("refuses a setting it doesn’t know, and UNSPECIFIED", async () => {
    expect(
      code(
        await call("PUT", `${A}/thread-settings`, {
          autoSettle: "FOUNDRY_THREAD_AUTO_SETTLE_YEAR",
        }),
      ),
    ).toEqual([400, 3]);
    expect(code(await call("PUT", `${A}/thread-settings`, {}))).toEqual([
      400, 3,
    ]);
    // Never choosing isn't a choice to store.
    expect(
      code(
        await call("PUT", `${A}/thread-settings`, {
          autoSettle: "FOUNDRY_THREAD_AUTO_SETTLE_UNSPECIFIED",
        }),
      ),
    ).toEqual([400, 3]);
  });

  it("starts again on reset, as do groups and marks", async () => {
    await call("PUT", `${A}/thread-settings`, {
      autoSettle: "FOUNDRY_THREAD_AUTO_SETTLE_HOUR",
    });
    await group("Pricing");
    resetState();
    const l = await list();
    expect(l).not.toHaveProperty("autoSettle");
    expect(l.groups).toEqual([]);
  });
});
