import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { HttpMethod } from "@/shared/route-template";
import { compileTemplate, matchTemplate } from "@/shared/route-template";
import { isSlackPermalink } from "@/shared/slack-permalink";
import type { MockReply } from "../../mock/http";
import { routes } from "../../mock/routes";
import { queueAutomationTurn } from "../../mock/routes/agent";
import {
  handleSlackPage,
  searchSlackAs,
  slackLinkToken,
  slackSearchConnected,
} from "../../mock/routes/slack";
import { config, db, resetState } from "../../mock/state";

// The mock WFE's member Slack sign-in for Founder's search
// (mock/routes/slack.ts), as the backend's server/api/slack_user_search.go
// answers: off until the flag, each member's own sign-in through the mock
// Slack's code, the state's owner, workspace and purpose, who it links,
// what removes it, and the mock's Real-time Search over its fixtures.

process.env.MOCK_ORIGIN = "http://127.0.0.1:4999";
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
const W = "/v1/workspaces/ws_acme/foundry/slack",
  S = `${W}/user-search`;
const reason = (r: { body: any }) => r.body.details?.[0]?.reason;
const knobs = config as typeof config & Record<string, unknown>;

/** The mock Slack page's answer to a state: where it sends the browser. */
function choose(state: string, choice: "allow" | "cancel") {
  let location = "";
  const res = {
    writeHead: (_: number, h: { Location: string }) => (location = h.Location),
    end: () => {},
  };
  handleSlackPage(
    { method: "POST" } as never,
    res as never,
    new URL("http://mock/mock/slack/authorize"),
    new URLSearchParams({ state, choice }).toString(),
  );
  return new URL(location);
}

/** Adds the app to Acme as Ada, through the mock Slack's code. */
async function installAcme() {
  const start = await call("POST", `${W}:start-install`, {});
  const back = choose(
    new URL(start.body.authorizeUrl).searchParams.get("state")!,
    "allow",
  );
  const r = await call("POST", "/v1/foundry/slack:finish-install", {
    code: back.searchParams.get("code"),
    state: back.searchParams.get("state"),
  });
  expect(r.status).toBe(200);
}

/** Starts a sign-in as `userId` and has the mock Slack answer it: what it returns to the site. */
async function signIn(
  userId = "usr_ada",
  choice: "allow" | "cancel" = "allow",
) {
  const start = await call("POST", `${S}:start`, {}, userId);
  expect(start.status).toBe(200);
  const url = new URL(start.body.authorizeUrl);
  expect(url.searchParams.get("user_scope")).toBe(
    knobs.slackSearchApi === "assistant.search.context"
      ? "search:read.public,search:read.private,search:read.im,search:read.mpim,users:read"
      : "search:read",
  );
  expect(url.searchParams.has("scope")).toBe(false);
  expect(url.searchParams.get("redirect_uri")).toMatch(/\/slack\/connected$/);
  const back = choose(url.searchParams.get("state")!, choice);
  expect(back.pathname).toBe("/slack/connected");
  return {
    state: back.searchParams.get("state")!,
    ...(choice === "allow"
      ? { code: back.searchParams.get("code")! }
      : { error: back.searchParams.get("error")! }),
  };
}

beforeEach(() => resetState());

describe("a member's Slack sign-in", () => {
  it("is off, as on every stamp, until the flag, and needs an install", async () => {
    expect((await call("GET", S)).body.search).toEqual({ available: false });
    expect(reason(await call("POST", `${S}:start`, {}))).toBe(
      "FOUNDRY_SLACK_USER_SEARCH_DISABLED",
    );
    knobs.slackUserSearch = true;
    expect((await call("GET", S)).body.search).toEqual({ available: false });
    expect(reason(await call("POST", `${S}:start`, {}))).toBe(
      "FOUNDRY_SLACK_APP_NOT_INSTALLED",
    );
    await installAcme();
    expect((await call("GET", S)).body.search).toEqual({ available: true });
    knobs.agentEnabled = false;
    expect((await call("GET", S)).body.search).toEqual({ available: false });
    expect(reason(await call("POST", `${S}:start`, {}))).toBe(
      "FOUNDRY_AGENT_DISABLED",
    );
  });

  it("signs in each member for themselves, linking them, and searches as them", async () => {
    knobs.slackUserSearch = true;
    await installAcme();
    const r = await call(
      "POST",
      `${S}:finish`,
      await signIn("usr_alan"),
      "usr_alan",
    );
    expect(r.status).toBe(200);
    expect(r.body.search).toMatchObject({
      available: true,
      connected: true,
      slackUserId: "U0ALAN",
      slackName: "Alan Turing",
      conversationTypes: [
        "FOUNDRY_SLACK_CONVERSATION_TYPE_PUBLIC_CHANNEL",
        "FOUNDRY_SLACK_CONVERSATION_TYPE_PRIVATE_CHANNEL",
        "FOUNDRY_SLACK_CONVERSATION_TYPE_GROUP_DM",
        "FOUNDRY_SLACK_CONVERSATION_TYPE_DIRECT_MESSAGE",
      ],
    });
    // The sign-in linked Alan, and is his alone.
    expect(
      (await call("GET", W, undefined, "usr_alan")).body.slack.myLink,
    ).toMatchObject({ slackUserId: "U0ALAN", userId: "usr_alan" });
    expect((await call("GET", S)).body.search).toEqual({ available: true });
    expect(slackSearchConnected("ws_acme", "usr_alan")).toBe(true);
    expect(slackSearchConnected("ws_acme", "usr_ada")).toBe(false);
  });

  it("spends a state once, only for its own member, workspace and purpose", async () => {
    knobs.slackUserSearch = true;
    await installAcme();
    const back = await signIn();
    expect(reason(await call("POST", `${S}:finish`, back, "usr_alan"))).toBe(
      "FOUNDRY_SLACK_CONNECT_EXPIRED",
    );
    // An install's finish takes no sign-in's state.
    expect(
      reason(await call("POST", "/v1/foundry/slack:finish-install", back)),
    ).toBe("FOUNDRY_SLACK_INSTALL_EXPIRED");
    expect((await call("POST", `${S}:finish`, back)).status).toBe(200);
    expect(reason(await call("POST", `${S}:finish`, back))).toBe(
      "FOUNDRY_SLACK_CONNECT_EXPIRED",
    );
    // A sign-in's finish takes no install's state.
    knobs.slackScopesOld = true;
    const start = await call("POST", `${W}:start-install`, {});
    const installBack = choose(
      new URL(start.body.authorizeUrl).searchParams.get("state")!,
      "allow",
    );
    expect(installBack.pathname).toBe("/slack/installed");
    expect(
      reason(
        await call("POST", `${S}:finish`, {
          code: installBack.searchParams.get("code"),
          state: installBack.searchParams.get("state"),
        }),
      ),
    ).toBe("FOUNDRY_SLACK_CONNECT_EXPIRED");
  });

  it("refuses a cancel, a code Slack didn't give and a malformed answer", async () => {
    knobs.slackUserSearch = true;
    await installAcme();
    const cancelled = await signIn("usr_ada", "cancel");
    expect(cancelled).toMatchObject({ error: "access_denied" });
    expect(reason(await call("POST", `${S}:finish`, cancelled))).toBe(
      "FOUNDRY_SLACK_CANCELLED",
    );
    const back = await signIn();
    expect(
      reason(await call("POST", `${S}:finish`, { ...back, code: "forged" })),
    ).toBe("FOUNDRY_SLACK_REFUSED");
    for (const body of [
      {},
      { state: "s" },
      { code: "c" },
      { error: "<x>", state: "s" },
    ])
      expect((await call("POST", `${S}:finish`, body)).body.code).toBe(3);
  });

  it("with search.messages, asks for its one scope, which searches every kind", async () => {
    knobs.slackUserSearch = true;
    await installAcme();
    knobs.slackSearchScopes = ["users:read"];
    expect(reason(await call("POST", `${S}:finish`, await signIn()))).toBe(
      "FOUNDRY_SLACK_SCOPES",
    );
    knobs.slackSearchScopes = ["search:read.public", "search:read.im"];
    expect(reason(await call("POST", `${S}:finish`, await signIn()))).toBe(
      "FOUNDRY_SLACK_SCOPES",
    );
    delete knobs.slackSearchScopes;
    const r = await call("POST", `${S}:finish`, await signIn());
    expect(r.body.search.scopes).toEqual(["search:read"]);
    expect(r.body.search.conversationTypes).toHaveLength(4);
  });

  it("keeps a sign-in to the other method's scopes, which searches nothing", async () => {
    knobs.slackUserSearch = true;
    knobs.slackSearchApi = "assistant.search.context";
    await installAcme();
    await call("POST", `${S}:finish`, await signIn());
    delete knobs.slackSearchApi;
    const r = await call("GET", S);
    expect(r.body.search).toMatchObject({
      connected: true,
      conversationTypes: [],
    });
    expect(searchSlackAs("ws_acme", "usr_ada", "Globex")).toEqual({
      refusal: expect.stringContaining("connect their Slack account again"),
    });
  });

  it("names no kinds for a sign-in kept while search is off", async () => {
    knobs.slackUserSearch = true;
    await installAcme();
    await call("POST", `${S}:finish`, await signIn());
    knobs.slackUserSearch = false;
    expect((await call("GET", S)).body.search).toMatchObject({
      available: false,
      connected: true,
      conversationTypes: [],
    });
  });

  it("with Real-time Search, refuses when Slack grants none of its scopes", async () => {
    knobs.slackUserSearch = true;
    knobs.slackSearchApi = "assistant.search.context";
    knobs.slackSearchScopes = ["users:read"];
    await installAcme();
    expect(reason(await call("POST", `${S}:finish`, await signIn()))).toBe(
      "FOUNDRY_SLACK_SCOPES",
    );
    knobs.slackSearchScopes = ["search:read.public", "users:read"];
    const r = await call("POST", `${S}:finish`, await signIn());
    expect(r.body.search.conversationTypes).toEqual([
      "FOUNDRY_SLACK_CONVERSATION_TYPE_PUBLIC_CHANNEL",
    ]);
    // The mock's search reads only the public channel.
    const found = searchSlackAs("ws_acme", "usr_ada", "Globex renewal");
    expect(
      "messages" in found && found.messages.map((m) => m.channelName),
    ).toEqual(["sales", "sales"]);
  });

  it("refuses a Slack user linked to someone else, and a member linked to another Slack user", async () => {
    knobs.slackUserSearch = true;
    await installAcme();
    // Alan is linked; Ada signs in as his Slack user.
    expect(
      (await call("POST", `${S}:finish`, await signIn("usr_alan"), "usr_alan"))
        .status,
    ).toBe(200);
    knobs.slackConnectUser = "U0ALAN";
    expect(reason(await call("POST", `${S}:finish`, await signIn()))).toBe(
      "FOUNDRY_SLACK_USER_TAKEN",
    );
    // Ada linked to U0ADA by the bot's link; then signs in as U0OTHER.
    delete knobs.slackConnectUser;
    const link = slackLinkToken({ email: "ada@example.com" }).body as {
      token: string;
    };
    expect(
      (await call("POST", `${W}/links`, { token: link.token })).status,
    ).toBe(200);
    knobs.slackConnectUser = "U0OTHER";
    expect(reason(await call("POST", `${S}:finish`, await signIn()))).toBe(
      "FOUNDRY_SLACK_LINKED_ELSEWHERE",
    );
    // As her linked Slack user, the link stays and the sign-in is kept.
    knobs.slackConnectUser = "U0ADA";
    expect((await call("POST", `${S}:finish`, await signIn())).status).toBe(
      200,
    );
  });

  it("is removed by Disconnect (keeping the link), by unlinking and with the app", async () => {
    knobs.slackUserSearch = true;
    await installAcme();
    await call("POST", `${S}:finish`, await signIn());
    const gone = await call("DELETE", S);
    expect(gone.body.search).toEqual({ available: true });
    expect((await call("GET", W)).body.slack.myLink.slackUserId).toBe("U0ADA");
    expect((await call("DELETE", S)).body.code).toBe(5);

    await call("POST", `${S}:finish`, await signIn());
    await call("DELETE", `${W}/links/U0ADA`);
    expect((await call("GET", S)).body.search.connected).toBeUndefined();

    await call("POST", `${S}:finish`, await signIn());
    await call("POST", `${W}:disconnect`, {});
    expect((await call("GET", S)).body.search).toEqual({ available: false });
    expect(slackSearchConnected("ws_acme", "usr_ada")).toBe(false);
  });

  it("shows a kept sign-in while the flag is off, which can still be removed", async () => {
    knobs.slackUserSearch = true;
    await installAcme();
    await call("POST", `${S}:finish`, await signIn());
    knobs.slackUserSearch = false;
    expect((await call("GET", S)).body.search).toMatchObject({
      available: false,
      connected: true,
    });
    expect(slackSearchConnected("ws_acme", "usr_ada")).toBe(false);
    expect((await call("DELETE", S)).status).toBe(200);
  });
});

describe("the mock's Slack search", () => {
  afterEach(() => void vi.useRealTimers());

  it("is Founder's in a chat, and not in an agent's run's thread, its owner's own message there neither", async () => {
    vi.useFakeTimers();
    const later = () => vi.setSystemTime(Date.now() + 60_000);
    const A = "/v1/workspaces/ws_acme/foundry/agent";
    const ask = async (threadId?: string) => {
      const sent = await call("POST", `${A}/turns`, {
        text: "Search my Slack for the Globex renewal",
        clientToken: `t-${threadId || "chat"}`,
        ...(threadId && { threadId }),
      });
      expect(sent.status).toBe(200);
      later();
      const { events } = (
        await call("GET", `${A}/turns/${sent.body.turn.id}/events?afterSeq=0`)
      ).body;
      return (events as { eventJson: string }[]).some(
        (e) => JSON.parse(e.eventJson).name === "helix_foundry_slack_search",
      );
    };
    expect(await ask()).toBe(true);
    const { threadId } = queueAutomationTurn({
      workspaceId: "ws_acme",
      userId: "usr_ada",
      threadId: "",
      title: "Nightly summary",
      instruction: "Say how many ontologies there are",
      allow: [],
      use: () => undefined,
    });
    later();
    expect(await ask(threadId)).toBe(false);
  });

  beforeEach(async () => {
    knobs.slackUserSearch = true;
    await installAcme();
    await call("POST", `${S}:finish`, await signIn());
  });

  it("finds the messages whose words the query names, newest first, with their permalinks", () => {
    const found = searchSlackAs("ws_acme", "usr_ada", "Globex renewal");
    expect("messages" in found).toBe(true);
    if (!("messages" in found)) return;
    expect(found.messages.map((m) => m.channelId)).toEqual([
      "D0ADA0001",
      "G0DEALS01",
      "C0SALES01",
      "C0SALES01",
    ]);
    expect(found.messages.every((m) => isSlackPermalink(m.permalink))).toBe(
      true,
    );
    expect(searchSlackAs("ws_acme", "usr_ada", "Globex", 1)).toMatchObject({
      messages: [{ channelId: "D0ADA0001" }],
    });
    expect(searchSlackAs("ws_acme", "usr_ada", "nothing like it")).toEqual({
      messages: [],
    });
  });

  it("refuses someone with no sign-in, and deletes a revoked one", () => {
    expect(searchSlackAs("ws_acme", "usr_alan", "Globex")).toHaveProperty(
      "refusal",
    );
    knobs.slackSearchRevoked = true;
    expect(searchSlackAs("ws_acme", "usr_ada", "Globex")).toHaveProperty(
      "refusal",
    );
    delete knobs.slackSearchRevoked;
    expect(slackSearchConnected("ws_acme", "usr_ada")).toBe(false);
  });
});
