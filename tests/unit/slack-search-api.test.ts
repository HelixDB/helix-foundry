import { beforeEach, describe, expect, it, vi } from "vitest";
import { api, ApiError } from "@/web/api";
import { trackBeforeLeaving, trackEvent } from "@/web/analytics";
import {
  CONVERSATION_WORDS,
  clearSlackConnect,
  connectFailure,
  disconnectSlackSearch,
  finishSlackSearch,
  slackConnectCopy,
  slackConnectWorkspace,
  slackKey,
  slackReason,
  slackSearchQuery,
  slackSearchView,
  startSlackSearch,
} from "@/web/areas/workspace/slack-api";
import { SLACK_RETURN_TTL_MS } from "@/web/areas/workspace/slack-return";

// A member's own Slack sign-in for Founder's search
// (src/web/areas/workspace/slack-api.ts): the panel's state from the WFE's
// answer, each call's route and body, where Start keeps the workspace, the
// refusals read from their ErrorInfo, and the analytics each reports
// (never an id or a name).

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

class Memory implements Storage {
  private items = new Map<string, string>();
  get length() {
    return this.items.size;
  }
  clear() {
    this.items.clear();
  }
  getItem(key: string) {
    return this.items.get(key) ?? null;
  }
  key(i: number) {
    return [...this.items.keys()][i] ?? null;
  }
  removeItem(key: string) {
    this.items.delete(key);
  }
  setItem(key: string, value: string) {
    this.items.set(key, value);
  }
}
const blocked = {
  getItem: () => {
    throw new Error("blocked");
  },
  setItem: () => {
    throw new Error("blocked");
  },
  removeItem: () => {
    throw new Error("blocked");
  },
} as unknown as Storage;

const refusal = (reason: string) =>
  new ApiError("refused", 400, 9, [
    { "@type": "type.googleapis.com/google.rpc.ErrorInfo", reason },
  ]);
const NOW = 1_800_000_000_000;
const PATH = "/v1/workspaces/ws_1/foundry/slack/user-search";

describe("the panel's state", () => {
  it("hides while it isn't offered and there is no sign-in", () => {
    expect(slackSearchView(undefined)).toEqual({ kind: "unavailable" });
    expect(slackSearchView({})).toEqual({ kind: "unavailable" });
    expect(slackSearchView({ available: true })).toEqual({
      kind: "available",
    });
  });

  it("shows a sign-in, offered or not, with the kinds it lets Founder search in Slack's order", () => {
    expect(
      slackSearchView({
        available: true,
        connected: true,
        slackUserId: "U0ADA",
        slackName: "Ada",
        scopes: ["search:read.im", "search:read.public"],
        conversationTypes: [
          "FOUNDRY_SLACK_CONVERSATION_TYPE_DIRECT_MESSAGE",
          "FOUNDRY_SLACK_CONVERSATION_TYPE_PUBLIC_CHANNEL",
          "FOUNDRY_SLACK_CONVERSATION_TYPE_PUBLIC_CHANNEL",
          "FOUNDRY_SLACK_CONVERSATION_TYPE_UNSPECIFIED",
          "SOMETHING_NEW" as never,
        ],
        connectedAt: "2026-12-01T00:00:00Z",
      }),
    ).toEqual({
      kind: "connected",
      available: true,
      slackUserId: "U0ADA",
      slackName: "Ada",
      conversations: ["public", "direct"],
      connectedAt: "2026-12-01T00:00:00Z",
    });
    // Kept after Helix stopped offering it: shown, to be removed.
    expect(slackSearchView({ connected: true })).toEqual({
      kind: "connected",
      available: false,
      slackUserId: "",
      slackName: "",
      conversations: [],
      connectedAt: "",
    });
    expect(Object.keys(CONVERSATION_WORDS)).toEqual([
      "public",
      "private",
      "group",
      "direct",
    ]);
  });

  it("reads GET .../user-search under the Slack's key, and a refused route as unavailable", async () => {
    const q = slackSearchQuery("ws_1");
    expect(q.queryKey.slice(0, 2)).toEqual(slackKey("ws_1"));
    call.mockResolvedValueOnce({ search: { available: true } });
    expect(await q.queryFn()).toEqual({ kind: "available" });
    expect(call).toHaveBeenCalledWith(PATH);
    for (const e of [
      refusal("FOUNDRY_SLACK_DISABLED"),
      new ApiError("not found", 404, 5),
      new ApiError("unimplemented", 501, 12),
    ]) {
      call.mockRejectedValueOnce(e);
      expect(await q.queryFn()).toEqual({ kind: "unavailable" });
    }
    // A session that ended, or the network, isn't the route's refusal.
    call.mockRejectedValueOnce(new ApiError("signed out", 401, 16));
    await expect(q.queryFn()).rejects.toThrow("signed out");
    call.mockRejectedValueOnce(new TypeError("Failed to fetch"));
    await expect(q.queryFn()).rejects.toThrow("Failed to fetch");
  });
});

describe("where Start keeps the workspace", () => {
  it("is read back while fresh, and forgotten", () => {
    const storage = new Memory();
    storage.setItem(
      "foundry.slack.connect.v1",
      JSON.stringify({ workspaceId: "ws_1", at: NOW }),
    );
    expect(slackConnectWorkspace(storage, NOW + 1000)).toBe("ws_1");
    expect(
      slackConnectWorkspace(storage, NOW + SLACK_RETURN_TTL_MS + 1),
    ).toBeNull();
    // From the future: a clock that moved, or something forged.
    expect(slackConnectWorkspace(storage, NOW - 1)).toBeNull();
    clearSlackConnect(storage);
    expect(slackConnectWorkspace(storage, NOW)).toBeNull();
  });

  it.each([
    "not json",
    "null",
    "[]",
    JSON.stringify({ workspaceId: "ws/../x", at: NOW }),
    JSON.stringify({ workspaceId: "", at: NOW }),
    JSON.stringify({ workspaceId: 7, at: NOW }),
    JSON.stringify({ workspaceId: "ws_1", at: String(NOW) }),
  ])("reads nothing from %s", (raw) => {
    const storage = new Memory();
    storage.setItem("foundry.slack.connect.v1", raw);
    expect(slackConnectWorkspace(storage, NOW)).toBeNull();
  });

  it("reads nothing without the tab's storage", () => {
    expect(slackConnectWorkspace(null, NOW)).toBeNull();
    expect(slackConnectWorkspace(blocked, NOW)).toBeNull();
    expect(() => clearSlackConnect(blocked)).not.toThrow();
  });
});

describe("signing in", () => {
  it("starts at Slack's page, keeping the workspace and reporting before the page leaves", async () => {
    const storage = new Memory();
    call.mockResolvedValueOnce({
      authorizeUrl: "https://slack.com/oauth/v2/authorize?user_scope=x",
    });
    expect(await startSlackSearch("ws_1", storage, NOW)).toBe(
      "https://slack.com/oauth/v2/authorize?user_scope=x",
    );
    expect(call).toHaveBeenCalledWith(PATH + ":start", {});
    expect(slackConnectWorkspace(storage, NOW)).toBe("ws_1");
    expect(beacon).toHaveBeenCalledWith("slack_search_connect_started");
  });

  it.each(["", "javascript:alert(1)", "not a url", undefined])(
    "never sends the browser to %j",
    async (authorizeUrl) => {
      const storage = new Memory();
      call.mockResolvedValueOnce({ authorizeUrl });
      await expect(startSlackSearch("ws_1", storage, NOW)).rejects.toThrow(
        "Slack’s page didn’t come back",
      );
      expect(slackConnectWorkspace(storage, NOW)).toBeNull();
      expect(beacon).not.toHaveBeenCalled();
    },
  );

  it("doesn't start where the tab can keep nothing: it couldn't finish", async () => {
    for (const storage of [null, blocked]) {
      call.mockResolvedValueOnce({ authorizeUrl: "https://slack.com/x" });
      await expect(startSlackSearch("ws_1", storage, NOW)).rejects.toThrow(
        "blocks what the sign-in keeps",
      );
    }
    expect(beacon).not.toHaveBeenCalled();
  });

  it("finishes with what Slack returned, reporting how much it may search", async () => {
    call.mockResolvedValueOnce({
      search: {
        available: true,
        connected: true,
        conversationTypes: [
          "FOUNDRY_SLACK_CONVERSATION_TYPE_PUBLIC_CHANNEL",
          "FOUNDRY_SLACK_CONVERSATION_TYPE_PRIVATE_CHANNEL",
          "FOUNDRY_SLACK_CONVERSATION_TYPE_GROUP_DM",
          "FOUNDRY_SLACK_CONVERSATION_TYPE_DIRECT_MESSAGE",
        ],
      },
    });
    expect(
      (await finishSlackSearch("ws_1", { code: "c1", state: "s1" })).kind,
    ).toBe("connected");
    expect(call).toHaveBeenCalledWith(PATH + ":finish", {
      code: "c1",
      state: "s1",
    });
    expect(tracked).toHaveBeenCalledWith("slack_search_connected", {
      conversations: "all",
    });
    call.mockResolvedValueOnce({
      search: {
        connected: true,
        conversationTypes: ["FOUNDRY_SLACK_CONVERSATION_TYPE_PUBLIC_CHANNEL"],
      },
    });
    await finishSlackSearch("ws_1", { code: "c2", state: "s2" });
    expect(tracked).toHaveBeenLastCalledWith("slack_search_connected", {
      conversations: "some",
    });
  });

  it("reports why a finish was refused, and a cancel as the person's", async () => {
    call.mockRejectedValueOnce(refusal("FOUNDRY_SLACK_USER_TAKEN"));
    await expect(
      finishSlackSearch("ws_1", { code: "c", state: "s" }),
    ).rejects.toThrow("refused");
    expect(tracked).toHaveBeenLastCalledWith("slack_search_connect_failed", {
      reason: "user_taken",
    });
    for (const [error, reason] of [
      ["access_denied", "cancelled"],
      ["invalid_scope", "refused"],
    ]) {
      call.mockRejectedValueOnce(refusal("FOUNDRY_SLACK_CANCELLED"));
      await expect(
        finishSlackSearch("ws_1", { error: error!, state: "s" }),
      ).rejects.toThrow();
      expect(call).toHaveBeenLastCalledWith(PATH + ":finish", {
        error,
        state: "s",
      });
      expect(tracked).toHaveBeenLastCalledWith("slack_search_connect_failed", {
        reason,
      });
    }
  });

  it("says Slack's return in fixed words, never echoing its error", () => {
    expect(slackConnectCopy("access_denied").title).toBe(
      "Your Slack wasn’t connected",
    );
    const other = slackConnectCopy("<script>alert(1)</script>");
    expect(other.title).toBe("Slack didn’t connect your account");
    expect(JSON.stringify(other)).not.toContain("script");
  });

  it("disconnects, reporting it once accepted", async () => {
    call.mockResolvedValueOnce({ search: { available: true } });
    expect(await disconnectSlackSearch("ws_1")).toEqual({ kind: "available" });
    expect(call).toHaveBeenCalledWith(PATH, undefined, "DELETE");
    expect(tracked).toHaveBeenCalledWith("slack_search_disconnected");
    call.mockRejectedValueOnce(new ApiError("not found", 404, 5));
    await expect(disconnectSlackSearch("ws_1")).rejects.toThrow("not found");
    expect(tracked).toHaveBeenCalledTimes(1);
  });
});

describe("refusals", () => {
  it.each([
    ["FOUNDRY_SLACK_CANCELLED", "cancelled"],
    ["FOUNDRY_SLACK_CONNECT_EXPIRED", "expired"],
    ["FOUNDRY_SLACK_REFUSED", "refused"],
    ["FOUNDRY_SLACK_CONNECT_TEAM", "team"],
    ["FOUNDRY_SLACK_CONNECT_NOT_A_MEMBER", "not_a_member"],
    ["FOUNDRY_SLACK_SCOPES", "scopes"],
    ["FOUNDRY_SLACK_USER_TAKEN", "user_taken"],
    ["FOUNDRY_SLACK_LINKED_ELSEWHERE", "linked_elsewhere"],
    ["FOUNDRY_SLACK_APP_NOT_INSTALLED", "not_installed"],
    ["FOUNDRY_AGENT_DISABLED", "agent_disabled"],
    ["FOUNDRY_SLACK_USER_SEARCH_DISABLED", "unavailable"],
    ["FOUNDRY_SLACK_DISABLED", "unavailable"],
    ["FOUNDRY_SLACK_TEAM_TAKEN", "error"],
    ["SOMETHING_ELSE", "error"],
  ])("name %s as %s", (reason, word) => {
    expect(connectFailure(refusal(reason))).toBe(word);
  });

  it("are the page's own words for no ErrorInfo", () => {
    expect(connectFailure(new TypeError("Failed to fetch"))).toBe("error");
    expect(slackReason(refusal("FOUNDRY_SLACK_LINKED_ELSEWHERE"))).toBe(
      "FOUNDRY_SLACK_LINKED_ELSEWHERE",
    );
  });
});
