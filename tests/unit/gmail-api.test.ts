import { beforeEach, describe, expect, it, vi } from "vitest";
import { QueryClient } from "@tanstack/react-query";
import type { FoundryGmail } from "@/shared/wfe";
import { api, ApiError } from "@/web/api";
import { trackBeforeLeaving, trackEvent } from "@/web/analytics";
import {
  GMAIL_FAILURE_COPY,
  clearGmailConnect,
  disconnectGmail,
  finishGmail,
  forgetChats,
  gmailConnect,
  gmailFailure,
  gmailFailureCopy,
  gmailQuery,
  gmailView,
  googleFailure,
  showsGmail,
  startGmail,
} from "@/web/areas/data/gmail-api";
import { SLACK_RETURN_TTL_MS } from "@/web/areas/workspace/slack-return";

// A person's own Gmail sign-in (src/web/areas/data/gmail-api.ts): what the
// page shows of the WFE's answer, each call's route and body, where Start
// keeps the workspace, the refusals read from their ErrorInfo, and what is
// reported: never an address.

vi.mock("@/web/api", async (actual) => ({
  ...(await actual<typeof import("@/web/api")>()),
  api: vi.fn(),
}));
vi.mock("@/web/analytics", () => ({
  trackEvent: vi.fn(),
  trackBeforeLeaving: vi.fn(),
}));
const call = vi.mocked(api),
  tracked = vi.mocked(trackEvent),
  beacon = vi.mocked(trackBeforeLeaving);

beforeEach(() => {
  call.mockReset();
  tracked.mockClear();
  beacon.mockClear();
});

/** The tab's storage, or one the browser blocks. */
const memory = () => {
  const items = new Map<string, string>();
  return {
    getItem: (k: string) => items.get(k) ?? null,
    setItem: (k: string, v: string) => void items.set(k, v),
    removeItem: (k: string) => void items.delete(k),
  } as unknown as Storage;
};
const no = () => {
    throw new Error("blocked");
  },
  blocked = {
    getItem: no,
    setItem: no,
    removeItem: no,
  } as unknown as Storage;

const refusal = (reason: string) =>
  new ApiError("the backend's words", 400, 9, [
    { "@type": "type.googleapis.com/google.rpc.ErrorInfo", reason },
  ]);
const NOW = 1_800_000_000_000,
  PATH = "/v1/workspaces/ws_1/foundry/gmail",
  ADDRESS = "ada@example.com",
  CONNECTED: FoundryGmail = {
    availability: "FOUNDRY_GMAIL_AVAILABILITY_OFFERED",
    state: "FOUNDRY_GMAIL_STATE_CONNECTED",
    address: ADDRESS,
    connectedAt: "2026-12-01T00:00:00Z",
  };

describe("what the page shows", () => {
  it("is off, with nothing to show, unless the WFE says otherwise", () => {
    for (const g of [
      undefined,
      {},
      { availability: "FOUNDRY_GMAIL_AVAILABILITY_OFF" as const },
      { availability: "SOMETHING_NEW" as never },
    ]) {
      expect(gmailView(g)).toEqual({
        offer: "off",
        kind: "none",
        sendOffered: false,
      });
      expect(showsGmail(gmailView(g))).toBe(false);
    }
    expect(showsGmail(undefined)).toBe(false);
  });

  it("offers a sign-in, or says why the workspace has none", () => {
    for (const [availability, offer] of [
      ["FOUNDRY_GMAIL_AVAILABILITY_OFFERED", "offered"],
      ["FOUNDRY_GMAIL_AVAILABILITY_OWN_AI_PROVIDER", "own_ai_provider"],
    ] as const) {
      const view = gmailView({
        availability,
        state: "FOUNDRY_GMAIL_STATE_NOT_CONNECTED",
      });
      expect(view).toEqual({ offer, kind: "none", sendOffered: false });
      expect(showsGmail(view)).toBe(true);
    }
  });

  it("shows a sign-in kept wherever the offer stands, live or ended", () => {
    expect(gmailView(CONNECTED)).toEqual({
      offer: "offered",
      kind: "kept",
      live: true,
      address: ADDRESS,
      connectedAt: "2026-12-01T00:00:00Z",
      sendOffered: false,
      sends: false,
    });
    expect(
      gmailView({ ...CONNECTED, sendOffered: true, sends: true }),
    ).toMatchObject({ sendOffered: true, sends: true });
    for (const availability of [
      "FOUNDRY_GMAIL_AVAILABILITY_OFF",
      "FOUNDRY_GMAIL_AVAILABILITY_OWN_AI_PROVIDER",
    ] as const)
      expect(showsGmail(gmailView({ ...CONNECTED, availability }))).toBe(true);
    expect(
      gmailView({ ...CONNECTED, state: "FOUNDRY_GMAIL_STATE_NEEDS_SIGN_IN" }),
    ).toMatchObject({ kind: "kept", live: false });
  });

  it("reads GET .../gmail, and a refused route as off", async () => {
    const q = gmailQuery("ws_1");
    call.mockResolvedValueOnce({ gmail: CONNECTED });
    expect(await q.queryFn()).toMatchObject({ kind: "kept" });
    expect(call).toHaveBeenCalledWith(PATH);
    for (const e of [
      new ApiError("permission denied", 403, 7),
      new ApiError("not found", 404, 5),
      new ApiError("unimplemented", 501, 12),
    ]) {
      call.mockRejectedValueOnce(e);
      expect(await q.queryFn()).toEqual({
        offer: "off",
        kind: "none",
        sendOffered: false,
      });
    }
    // A session that ended, a busy or failing WFE or the network isn't the
    // route's refusal.
    for (const e of [
      new ApiError("signed out", 401, 16),
      new ApiError("too many requests", 429, 8),
      new ApiError("internal", 500, 13),
      new ApiError("away", 503, 14),
      new TypeError("Failed to fetch"),
    ]) {
      call.mockRejectedValueOnce(e);
      await expect(q.queryFn()).rejects.toBe(e);
    }
  });

  it("keeps a sign-in it read through a read that fails", async () => {
    const client = new QueryClient({
        defaultOptions: { queries: { retry: false } },
      }),
      q = gmailQuery("ws_1");
    call.mockResolvedValueOnce({ gmail: CONNECTED });
    await client.fetchQuery(q);
    call.mockRejectedValueOnce(new ApiError("away", 503, 14));
    await client.refetchQueries({ queryKey: q.queryKey, type: "all" });
    expect(client.getQueryState(q.queryKey)).toMatchObject({
      status: "error",
      data: { kind: "kept", live: true, address: ADDRESS },
    });
    client.clear();
  });
});

describe("where Start keeps the workspace", () => {
  it("is read back while fresh, and forgotten", async () => {
    const storage = memory();
    call.mockResolvedValueOnce({
      authorizeUrl: "https://accounts.google.com/o/oauth2/v2/auth?state=s",
    });
    expect(await startGmail("ws_1", storage, {}, NOW)).toBe(
      "https://accounts.google.com/o/oauth2/v2/auth?state=s",
    );
    expect(call).toHaveBeenCalledWith(PATH + ":start", {});
    expect(beacon.mock.calls).toEqual([["gmail_connect_started"]]);
    expect(gmailConnect(storage, NOW + 1000)).toEqual({
      workspaceId: "ws_1",
    });
    expect(gmailConnect(storage, NOW + SLACK_RETURN_TTL_MS + 1)).toBeNull();
    // From the future: a clock that moved, or something forged.
    expect(gmailConnect(storage, NOW - 1)).toBeNull();
    clearGmailConnect(storage);
    expect(gmailConnect(storage, NOW)).toBeNull();
  });

  it.each([
    "not json",
    "null",
    "[]",
    JSON.stringify({ workspaceId: "ws/../x", at: NOW }),
    JSON.stringify({ workspaceId: 7, at: NOW }),
    JSON.stringify({ workspaceId: "ws_1", at: String(NOW) }),
  ])("reads nothing from %s", (raw) => {
    const storage = memory();
    storage.setItem("foundry.gmail.connect.v1", raw);
    expect(gmailConnect(storage, NOW)).toBeNull();
  });

  it("reads nothing without the tab's storage", () => {
    expect(gmailConnect(null, NOW)).toBeNull();
    expect(gmailConnect(blocked, NOW)).toBeNull();
    expect(() => clearGmailConnect(blocked)).not.toThrow();
  });
});

describe("signing in", () => {
  it.each(["", "javascript:alert(1)", "not a url", undefined])(
    "never sends the browser to %j",
    async (authorizeUrl) => {
      const storage = memory();
      call.mockResolvedValueOnce({ authorizeUrl });
      await expect(startGmail("ws_1", storage, {}, NOW)).rejects.toThrow(
        "Google’s page didn’t come back",
      );
      expect(gmailConnect(storage, NOW)).toBeNull();
      expect(beacon).not.toHaveBeenCalled();
    },
  );

  it("doesn't start where the tab can keep nothing: it couldn't finish", async () => {
    for (const storage of [null, blocked]) {
      call.mockResolvedValueOnce({ authorizeUrl: "https://example.com/x" });
      await expect(startGmail("ws_1", storage, {}, NOW)).rejects.toThrow(
        "blocks what the sign-in keeps",
      );
    }
    expect(beacon).not.toHaveBeenCalled();
  });

  it("finishes with what Google returned, and reports no address", async () => {
    call.mockResolvedValueOnce({ gmail: CONNECTED });
    expect(
      await finishGmail("ws_1", { code: "c1", state: "s1" }),
    ).toMatchObject({ kind: "kept", live: true });
    expect(call).toHaveBeenCalledWith(PATH + ":finish", {
      code: "c1",
      state: "s1",
    });
    expect(tracked.mock.calls).toEqual([["gmail_connected"]]);
  });

  it("reports why a finish was refused, and Google's error as what it means", async () => {
    call.mockRejectedValueOnce(refusal("FOUNDRY_GMAIL_SCOPES"));
    await expect(
      finishGmail("ws_1", { code: "c", state: "s" }),
    ).rejects.toThrow();
    expect(tracked).toHaveBeenLastCalledWith("gmail_connect_failed", {
      reason: "scopes",
    });
    for (const [error, reason] of [
      ["access_denied", "cancelled"],
      ["admin_policy_enforced", "blocked_by_admin"],
      ["org_internal", "blocked_by_admin"],
      ["server_error", "refused"],
    ] as const) {
      expect(googleFailure(error)).toBe(reason);
      call.mockRejectedValueOnce(refusal("FOUNDRY_GMAIL_CANCELLED"));
      await expect(
        finishGmail("ws_1", { error, state: "s" }),
      ).rejects.toThrow();
      expect(call).toHaveBeenLastCalledWith(PATH + ":finish", {
        error,
        state: "s",
      });
      expect(tracked).toHaveBeenLastCalledWith("gmail_connect_failed", {
        reason,
      });
    }
  });

  it("disconnects, reporting it once accepted", async () => {
    call.mockResolvedValueOnce({
      gmail: {
        availability: "FOUNDRY_GMAIL_AVAILABILITY_OFFERED",
        state: "FOUNDRY_GMAIL_STATE_NOT_CONNECTED",
      },
    });
    expect(await disconnectGmail("ws_1")).toEqual({
      offer: "offered",
      kind: "none",
      sendOffered: false,
    });
    expect(call).toHaveBeenCalledWith(PATH, undefined, "DELETE");
    call.mockRejectedValueOnce(new ApiError("not found", 404, 5));
    await expect(disconnectGmail("ws_1")).rejects.toThrow("not found");
    expect(tracked.mock.calls).toEqual([["gmail_disconnected"]]);
  });
});

describe("forgetChats", () => {
  it("drops the chats' messages and answers, and reads the list again", async () => {
    const qc = new QueryClient();
    const keys = {
      thread: ["ws_1", "agent", "thread", "t1"],
      events: ["ws_1", "agent", "events", "turn1"],
      threads: ["ws_1", "agent", "threads"],
      runtime: ["ws_1", "agent", "runtime"],
      elsewhere: ["ws_2", "agent", "thread", "t2"],
    };
    for (const queryKey of Object.values(keys)) qc.setQueryData(queryKey, "x");
    forgetChats(qc, "ws_1");
    expect(qc.getQueryData(keys.thread)).toBeUndefined();
    expect(qc.getQueryData(keys.events)).toBeUndefined();
    expect(qc.getQueryState(keys.threads)).toMatchObject({
      data: "x",
      isInvalidated: true,
    });
    for (const kept of [keys.runtime, keys.elsewhere])
      expect(qc.getQueryState(kept)).toMatchObject({
        data: "x",
        isInvalidated: false,
      });
  });
});

describe("refusals", () => {
  it.each([
    ["FOUNDRY_GMAIL_CANCELLED", "cancelled"],
    ["FOUNDRY_GMAIL_BLOCKED_BY_ADMIN", "blocked_by_admin"],
    ["FOUNDRY_GMAIL_SCOPES", "scopes"],
    ["FOUNDRY_GMAIL_CONNECT_EXPIRED", "expired"],
    ["FOUNDRY_GMAIL_REFUSED", "refused"],
    ["FOUNDRY_GMAIL_OWN_AI_PROVIDER", "own_ai_provider"],
    ["FOUNDRY_GMAIL_DISABLED", "unavailable"],
    ["FOUNDRY_AGENT_DISABLED", "unavailable"],
  ] as const)("name %s as %s, said in the page's own words", (reason, word) => {
    expect(gmailFailure(refusal(reason))).toBe(word);
    expect(gmailFailureCopy(refusal(reason))).toBe(GMAIL_FAILURE_COPY[word]);
  });

  it.each([
    refusal("SOMETHING_ELSE"),
    refusal("constructor"),
    new ApiError("away", 503, 14),
    new TypeError("Failed to fetch"),
  ])("are an error, in its own words, otherwise: %s", (e) => {
    expect(gmailFailure(e)).toBe("error");
    expect(gmailFailureCopy(e).title).toBe("Your Gmail wasn’t connected");
    expect(gmailFailureCopy(e).text).not.toBe("");
  });
});
