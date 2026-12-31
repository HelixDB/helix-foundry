import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { isGmailThreadLink } from "@/shared/gmail-link";
import type { HttpMethod } from "@/shared/route-template";
import { compileTemplate, matchTemplate } from "@/shared/route-template";
import type { AgentEvent } from "@/shared/wfe";
import {
  EMPTY_STREAM,
  gmailSummary,
  parseAgentEvent,
  reduceTurnEvents,
} from "@/web/areas/agent/model";
import { readGmailAsks } from "@/web/areas/agent/gmail-asks";
import type { MockReply } from "../../mock/http";
import { routes } from "../../mock/routes";
import { queueAutomationTurn } from "../../mock/routes/agent";
import {
  MAILBOX,
  gmailSignInId,
  handleGmailPage,
  mailLink,
} from "../../mock/routes/gmail";
import { config, db, resetState } from "../../mock/state";

// The mock WFE's Gmail for Founder (mock/routes/gmail.ts, agent.ts), as the
// backend's server/api/gmail.go and agent/mail.go answer: off until the knob, each
// member's own sign-in through the mock Google's page, its state's owner,
// workspace, one use and ten minutes, what refuses it; and Founder reading
// the mail as them, keeping only counts and links, in a chat that then uses
// nothing else and is gone with the sign-in or 30 days on. Where Google asks
// its person first, only they see the question, and one answer goes on.

process.env.MOCK_ORIGIN = "http://127.0.0.1:4999";
const compiled = routes.map((r) => ({ ...r, c: compileTemplate(r.path) }));
// Whose session calls: a person's on the site, or "agent", their agent's.
let session = "s";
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
      principal: { user: db.users.get(userId)!, sessionId: session },
    })) as MockReply & { body: any };
  }
  throw new Error(`no mock route for ${method} ${path}`);
}
const W = "/v1/workspaces/ws_acme/foundry",
  G = `${W}/gmail`,
  A = `${W}/agent`;
const reason = (r: { body: any }) => r.body.details?.[0]?.reason;
const knobs = config as typeof config & Record<string, unknown>;
const later = (ms: number) => vi.setSystemTime(Date.now() + ms);
const MINUTE = 60_000,
  DAY = 86_400_000;

/** A request to the mock Google's page: its status, page and redirect. */
function google(method: "GET" | "POST", query: Record<string, string>) {
  const got = { status: 0, html: "", location: "" };
  const url = new URL("http://mock/mock/google/authorize"),
    form = new URLSearchParams(query).toString();
  if (method === "GET") url.search = form;
  const served = handleGmailPage(
    { method } as never,
    {
      writeHead: (status: number, h: { Location?: string }) =>
        Object.assign(got, { status, location: h.Location || "" }),
      end: (html?: string) => (got.html = html || ""),
    } as never,
    url,
    method === "POST" ? form : "",
  );
  expect(served).toBe(true);
  return got;
}

/** Starts a sign-in as `userId` and answers Google's page with `answer`: what it returns to the site. */
async function answered(
  userId = "usr_ada",
  answer: Record<string, string> = { choice: "allow", gmail: "1" },
) {
  const start = await call("POST", `${G}:start`, {}, userId);
  expect(start.status).toBe(200);
  const url = new URL(start.body.authorizeUrl);
  expect(url.pathname).toBe("/mock/google/authorize");
  expect(url.searchParams.get("redirect_uri")).toMatch(/\/gmail\/connected$/);
  // The page's address names no one.
  expect(url.search).not.toContain("example.com");
  const back = new URL(
    google("POST", {
      state: url.searchParams.get("state")!,
      ...answer,
    }).location,
  );
  expect(back.pathname).toBe("/gmail/connected");
  const at = (k: string) => back.searchParams.get(k);
  return at("code")
    ? { state: at("state")!, code: at("code")! }
    : { state: at("state")!, error: at("error")! };
}
const finish = (body: unknown, userId = "usr_ada") =>
  call("POST", `${G}:finish`, body, userId);
const connect = async (userId = "usr_ada", account?: string) =>
  finish(
    await answered(userId, {
      choice: "allow",
      gmail: "1",
      ...(account && { account }),
    }),
    userId,
  );

let token = 0;
/** Sends Founder a message and lets it answer: the turn, its thread and its events. */
async function ask(text: string, threadId?: string, userId = "usr_ada") {
  const sent = await call(
    "POST",
    `${A}/turns`,
    { text, clientToken: `t${++token}`, ...(threadId && { threadId }) },
    userId,
  );
  expect(sent.status).toBe(200);
  later(MINUTE);
  const page = (
    await call(
      "GET",
      `${A}/turns/${sent.body.turn.id}/events?afterSeq=0`,
      undefined,
      userId,
    )
  ).body;
  const raw = (page.events as { eventJson: string }[]).map((e) => e.eventJson);
  const events = raw.map(parseAgentEvent) as AgentEvent[];
  expect(events.every(Boolean)).toBe(true);
  const said = events.flatMap((e) => (e.type === "text" ? [e.text] : []));
  return {
    threadId: sent.body.thread.id as string,
    status: page.status as string,
    raw: raw.join("\n"),
    page,
    called: events.flatMap((e) => (e.type === "tool_call" ? [e.name] : [])),
    results: events.flatMap((e) => (e.type === "tool_result" ? [e] : [])),
    said: said.join(" "),
  };
}
const threadIds = async (userId = "usr_ada") =>
  (
    (await call("GET", `${A}/threads`, undefined, userId)).body.threads as {
      id: string;
    }[]
  ).map((t) => t.id);

const SEARCH = "helix_foundry_gmail_search",
  READ = "helix_foundry_gmail_read_thread",
  RENEWAL = "Search my email for the renewal";

beforeEach(() => {
  vi.useFakeTimers({ toFake: ["Date"] });
  vi.setSystemTime(new Date("2026-12-26T12:00:00Z"));
  resetState();
  token = 0;
});
afterEach(() => vi.useRealTimers());

describe("a person's Gmail sign-in", () => {
  it("is off until the workspace is offered it, and with Founder off or on its own AI provider", async () => {
    const offer = async () => (await call("GET", G)).body.gmail;
    expect(await offer()).toEqual({
      availability: "FOUNDRY_GMAIL_AVAILABILITY_OFF",
      state: "FOUNDRY_GMAIL_STATE_NOT_CONNECTED",
    });
    const start = async () => reason(await call("POST", `${G}:start`, {}));
    expect(await start()).toBe("FOUNDRY_GMAIL_DISABLED");
    knobs.gmail = true;
    expect((await offer()).availability).toBe(
      "FOUNDRY_GMAIL_AVAILABILITY_OFFERED",
    );
    knobs.gmailOwnProvider = true;
    expect((await offer()).availability).toBe(
      "FOUNDRY_GMAIL_AVAILABILITY_OWN_AI_PROVIDER",
    );
    expect(await start()).toBe("FOUNDRY_GMAIL_OWN_AI_PROVIDER");
    knobs.agentEnabled = false;
    expect((await offer()).availability).toBe("FOUNDRY_GMAIL_AVAILABILITY_OFF");
    expect(await start()).toBe("FOUNDRY_AGENT_DISABLED");
    resetState();
    expect((await offer()).availability).toBe("FOUNDRY_GMAIL_AVAILABILITY_OFF");
  });

  it("is each member's own, a restricted one's too, and never anyone else's", async () => {
    knobs.gmail = true;
    for (const [user, email] of [
      ["usr_alan", "alan@example.com"],
      ["usr_eve", "eve@example.com"],
    ] as const)
      expect((await connect(user)).body.gmail).toEqual({
        availability: "FOUNDRY_GMAIL_AVAILABILITY_OFFERED",
        state: "FOUNDRY_GMAIL_STATE_CONNECTED",
        address: email,
        connectedAt: "2026-12-26T12:00:00.000Z",
      });
    // Ada owns the workspace, and sees only that she has none.
    const ada = await call("GET", G);
    expect(ada.body.gmail.state).toBe("FOUNDRY_GMAIL_STATE_NOT_CONNECTED");
    expect(ada.body.gmail).not.toHaveProperty("address");
    expect((await call("DELETE", G)).body.code).toBe(5);
    expect(
      (await call("GET", G, undefined, "usr_alan")).body.gmail.address,
    ).toBe("alan@example.com");
  });

  it("spends a state once, only for its own member and workspace, within ten minutes", async () => {
    knobs.gmail = true;
    const back = await answered();
    expect(reason(await finish(back, "usr_alan"))).toBe(
      "FOUNDRY_GMAIL_CONNECT_EXPIRED",
    );
    expect((await finish(back)).status).toBe(200);
    expect(reason(await finish(back))).toBe("FOUNDRY_GMAIL_CONNECT_EXPIRED");
    const slow = await answered();
    later(10 * MINUTE + 1);
    expect(reason(await finish(slow))).toBe("FOUNDRY_GMAIL_CONNECT_EXPIRED");
    // Google's page says so too, for a state no one started.
    expect(google("GET", { state: "none" }).status).toBe(404);
  });

  it("says why Google's answer connects nothing", async () => {
    knobs.gmail = true;
    expect(reason(await finish(await answered("usr_ada", {})))).toBe(
      "FOUNDRY_GMAIL_CANCELLED",
    );
    // Allowed, with reading Gmail unticked.
    expect(
      reason(await finish(await answered("usr_ada", { choice: "allow" }))),
    ).toBe("FOUNDRY_GMAIL_SCOPES");
    for (const error of ["admin_policy_enforced", "org_internal"])
      expect(
        reason(await finish({ state: (await answered()).state, error })),
      ).toBe("FOUNDRY_GMAIL_BLOCKED_BY_ADMIN");
    expect(
      reason(await finish({ ...(await answered()), code: "forged" })),
    ).toBe("FOUNDRY_GMAIL_REFUSED");
    for (const body of [
      {},
      { state: "s" },
      { code: "c" },
      { error: "<x>", state: "s" },
      { code: "c".repeat(513), state: "s" },
      { code: "c", state: "s".repeat(513) },
    ])
      expect((await finish(body)).body.code).toBe(3);
    expect((await call("GET", G)).body.gmail.state).toBe(
      "FOUNDRY_GMAIL_STATE_NOT_CONNECTED",
    );
  });

  it("shows and removes one kept while the workspace no longer offers it", async () => {
    knobs.gmail = true;
    await connect();
    knobs.gmail = false;
    expect((await call("GET", G)).body.gmail).toMatchObject({
      availability: "FOUNDRY_GMAIL_AVAILABILITY_OFF",
      state: "FOUNDRY_GMAIL_STATE_CONNECTED",
    });
    expect((await call("DELETE", G)).body.gmail).toEqual({
      availability: "FOUNDRY_GMAIL_AVAILABILITY_OFF",
      state: "FOUNDRY_GMAIL_STATE_NOT_CONNECTED",
    });
  });

  it("is in the audit log by its id, never its address", async () => {
    knobs.gmail = true;
    await connect("usr_alan", "someone@example.com");
    const signIn = gmailSignInId("ws_acme", "usr_alan");
    later(MINUTE);
    await call("DELETE", G, undefined, "usr_alan");
    const log = (
      await call("GET", `${W}/audit-events?area=FOUNDRY_AUDIT_AREA_GMAIL`)
    ).body;
    expect(
      log.events.map((e: any) => [e.action, e.actor.id, e.resource.id]),
    ).toEqual([
      ["FOUNDRY_AUDIT_ACTION_GMAIL_DISCONNECTED", "usr_alan", signIn],
      ["FOUNDRY_AUDIT_ACTION_GMAIL_CONNECTED", "usr_alan", signIn],
    ]);
    expect(JSON.stringify(log)).not.toContain("someone@example.com");
  });
});

describe("Founder reading it", () => {
  beforeEach(() => {
    knobs.gmail = true;
  });

  it("searches, reads the newest and links them, keeping no word of the mail", async () => {
    await connect();
    const r = await ask(RENEWAL);
    expect(r.called).toEqual([SEARCH, READ]);
    const links = [MAILBOX[0]!, MAILBOX[1]!].map((t) =>
      mailLink("ada@example.com", t.id),
    );
    expect(links.every(isGmailThreadLink)).toBe(true);
    const steps = reduceTurnEvents(EMPTY_STREAM, r.page).blocks.flatMap((b) =>
      b.kind === "step" ? [b.step] : [],
    );
    expect(steps.map(gmailSummary)).toEqual([
      { count: 2, unit: "email", links },
      { count: 4, unit: "message", links: [links[0]] },
    ]);
    for (const link of links) expect(r.said).toContain(link);
    const thread = JSON.stringify(
      (await call("GET", `${A}/threads/${r.threadId}`)).body,
    );
    for (const mail of MAILBOX)
      for (const word of [mail.subject, mail.from, mail.text]) {
        expect(r.raw).not.toContain(word);
        expect(thread).not.toContain(word);
      }
  });

  it("says where to connect it, and isn't told of it while off", async () => {
    const r = await ask(RENEWAL);
    expect(r.called).toEqual([]);
    expect(r.said).toContain("/data/gmail");
    const stays = await call("GET", `${A}/threads/${r.threadId}`);
    expect(stays.body.thread).not.toHaveProperty("deletesAt");
    knobs.gmail = false;
    expect((await ask(RENEWAL)).said).not.toContain("/data/gmail");
  });

  it("reads none in an agent's run's thread, its owner's own message there neither", async () => {
    await connect();
    const { threadId } = queueAutomationTurn({
      workspaceId: "ws_acme",
      userId: "usr_ada",
      threadId: "",
      title: "Nightly summary",
      instruction: "Say how many ontologies there are",
      allow: [],
      use: () => undefined,
    });
    later(MINUTE);
    const r = await ask(RENEWAL, threadId);
    expect(r.threadId).toBe(threadId);
    expect(r.called).not.toContain(SEARCH);
    expect(r.called).not.toContain(READ);
    const { thread } = (await call("GET", `${A}/threads/${threadId}`)).body;
    expect(thread).not.toHaveProperty("deletesAt");
  });

  it("uses nothing but the mail in a chat that read it, for good", async () => {
    await connect();
    const { threadId } = await ask(RENEWAL);
    expect(
      (await call("GET", `${A}/threads/${threadId}`)).body.thread.deletesAt,
    ).toBe("2027-01-25T12:01:00.000Z");
    const other = await ask("Load Customer contracts", threadId);
    expect(other.results).toEqual([
      expect.objectContaining({ is_error: true, not_run: "mail_read" }),
    ]);
    expect(other.said).toContain("Start a new chat");
    expect(
      (await call("GET", `${A}/threads/${threadId}`)).body.actions,
    ).toEqual([]);
    expect(
      (await ask("Check my inbox for the November invoice", threadId)).called,
    ).toEqual([SEARCH, READ]);
    // A chat of its own does the rest as ever.
    const fresh = await ask("Load Customer contracts");
    expect(fresh.results.some((x) => x.not_run)).toBe(false);
  });

  it("reads a restricted member's as them", async () => {
    await connect("usr_eve");
    const r = await ask(RENEWAL, undefined, "usr_eve");
    expect(r.called).toEqual([SEARCH, READ]);
    expect(r.said).toContain("authuser=eve%40example.com");
  });

  it("finds nothing for words no email holds", async () => {
    await connect();
    const r = await ask("Search my email for zebras");
    expect(r.called).toEqual([SEARCH]);
    expect(r.said).toContain("found nothing");
  });

  it("closes the chat, and needs signing in again, once Google ends the sign-in", async () => {
    await connect();
    knobs.gmailRevoked = true;
    const r = await ask(RENEWAL);
    expect(r.results).toEqual([expect.objectContaining({ is_error: true })]);
    expect(r.said).toContain("/data/gmail");
    expect((await call("GET", G)).body.gmail.state).toBe(
      "FOUNDRY_GMAIL_STATE_NEEDS_SIGN_IN",
    );
    // The mark comes before the read, so a refused one closes it too.
    expect((await ask("What do I have?", r.threadId)).said).toContain(
      "Start a new chat",
    );
    expect((await ask(RENEWAL, r.threadId)).said).toContain("/data/gmail");
    // Signing in to the same account goes on from there.
    await connect();
    expect((await ask(RENEWAL, r.threadId)).called).toEqual([SEARCH, READ]);
  });

  it("fails a chat that read mail once the workspace runs its own AI provider", async () => {
    await connect();
    const { threadId } = await ask(RENEWAL);
    knobs.gmailOwnProvider = true;
    const r = await ask(RENEWAL, threadId);
    expect(r.status).toBe("failed");
    expect(r.called).toEqual([]);
  });

  it("deletes the chats that read it with the sign-in, by another account and after 30 days", async () => {
    const plain = (await ask("What ontologies do I have?")).threadId;
    await connect();
    const first = (await ask(RENEWAL)).threadId;
    expect(await threadIds()).toEqual(expect.arrayContaining([plain, first]));
    await call("DELETE", G);
    expect(await threadIds()).toEqual([plain]);
    expect((await call("GET", `${A}/threads/${first}`)).body.code).toBe(5);

    await connect();
    const second = (await ask(RENEWAL)).threadId;
    await call("DELETE", G);
    await connect("usr_ada", "other@example.com");
    expect(await threadIds()).toEqual([plain]);

    const third = (await ask(RENEWAL)).threadId;
    expect(third).not.toBe(second);
    knobs.gmailClockDays = 29;
    expect(await threadIds()).toContain(third);
    knobs.gmailClockDays = 30;
    expect(await threadIds()).toEqual([plain]);
    delete knobs.gmailClockDays;
    later(30 * DAY);
    expect(await threadIds()).toEqual([plain]);
  });
});

describe("Google asking its person first", () => {
  const BOTH =
      "Search my email for the renewal and the November invoice and read each thread",
    ONCE = "ALLOW_ONCE",
    ALWAYS = "ALLOW_TOOL_ALWAYS",
    DENY = "DENY_ONCE";
  beforeEach(async () => {
    knobs.gmail = true;
    knobs.gmailNeedsApproval = true;
    await connect();
  });

  const newest = async (threadId: string, userId = "usr_ada") => {
    const { turns } = (
      await call("GET", `${A}/threads/${threadId}`, undefined, userId)
    ).body;
    return turns.at(-1);
  };
  const asksOf = async (threadId: string) =>
    readGmailAsks((await newest(threadId)).asked?.gmail?.asks);
  /** Answers the thread's open questions with `values`, in order: what the send returned. */
  async function answer(
    threadId: string,
    values: string[],
    more: Record<string, unknown> = {},
  ) {
    const turn = await newest(threadId);
    return call("POST", `${A}/turns`, {
      threadId,
      clientToken: `t${++token}`,
      answers: {
        turnId: turn.id,
        answers: values.map((v, i) => ({
          questionId: turn.asked.gmail.asks?.[i]?.id ?? `gone${i}`,
          options: [v],
        })),
      },
      ...more,
    });
  }
  /** Answers them and lets Founder go on: its events. */
  async function goOn(threadId: string, values: string[]) {
    const sent = await answer(threadId, values);
    expect(sent.status).toBe(200);
    later(MINUTE);
    const page = (
      await call("GET", `${A}/turns/${sent.body.turn.id}/events?afterSeq=0`)
    ).body;
    const events = (page.events as { eventJson: string }[]).map((e) =>
      parseAgentEvent(e.eventJson),
    ) as AgentEvent[];
    return {
      sent,
      events,
      results: events.flatMap((e) => (e.type === "tool_result" ? [e] : [])),
      said: events
        .flatMap((e) => (e.type === "text" ? [e.text] : []))
        .join(" "),
    };
  }

  it("ends the turn on its question, which only the thread's own read holds", async () => {
    const r = await ask(RENEWAL);
    expect(r.status).toBe("done");
    expect(r.called).toEqual([SEARCH]);
    expect(r.results).toEqual([
      expect.objectContaining({ is_error: true, not_run: "approval" }),
    ]);
    expect(r.raw).toContain('"reason":"asked"');
    expect(await asksOf(r.threadId)).toEqual([
      {
        id: "tu_mail",
        tool: "search_threads",
        message: expect.stringContaining("**Renewal quote, second draft**"),
        title: "Allow Helix Foundry to use search_threads?",
        choices: [
          { value: ONCE, label: "Allow once" },
          { value: ALWAYS, label: "Always allow this tool" },
          { value: DENY, label: "Don't allow" },
        ],
      },
    ]);
    for (const other of [
      r.raw,
      JSON.stringify((await call("GET", `${A}/threads`)).body),
      JSON.stringify((await answer(r.threadId, [ONCE])).body),
    ])
      expect(other).not.toContain("Renewal quote");
  });

  it("makes the same call again with the answer, and may ask about the next", async () => {
    const { threadId } = await ask(RENEWAL);
    const search = await goOn(threadId, [ONCE]);
    expect(search.sent.body.turn.answers.answers).toEqual([]);
    expect(search.events[0]).toMatchObject({ type: "answers", answers: [] });
    expect(search.results).toEqual([
      expect.objectContaining({ tool_use_id: "tu_mail", is_error: false }),
      expect.objectContaining({ name: READ, not_run: "approval" }),
    ]);
    expect((await asksOf(threadId))?.[0]).toMatchObject({
      tool: "get_thread",
      choices: [
        { value: ONCE },
        { value: "ALLOW_RESOURCE_ALWAYS" },
        { value: ALWAYS },
        { value: DENY },
      ],
    });
    const read = await goOn(threadId, [ONCE]);
    expect(read.results).toEqual([
      expect.objectContaining({ name: READ, is_error: false }),
    ]);
    expect(read.said).toContain("In your email");
    expect(await asksOf(threadId)).toEqual([]);
    // Once is once.
    await ask(RENEWAL, threadId);
    expect(await asksOf(threadId)).toHaveLength(1);
  });

  it("reads no more once refused, the refusals first", async () => {
    const { threadId } = await ask(RENEWAL);
    const no = await goOn(threadId, [DENY]);
    // Which they chose is in no event.
    expect(no.results).toEqual([
      expect.objectContaining({ is_error: true, not_run: "unapproved" }),
    ]);
    expect(JSON.stringify(no.results)).not.toMatch(/allow|deny|refus/i);
    expect(no.said).toContain("You didn’t allow me to search your email");

    await ask(BOTH, threadId);
    await goOn(threadId, [ONCE]);
    const asks = (await asksOf(threadId))!;
    expect(asks.map((a) => a.id)).toEqual(["tu_read_1", "tu_read_3"]);
    const some = await goOn(threadId, [ONCE, DENY]);
    // The one Google never asked about is read again, last: what it gave
    // isn't kept, and a refusal beside it doesn't lose it.
    expect(some.results.map((x) => [x.tool_use_id, x.is_error])).toEqual([
      ["tu_read_3", true],
      ["tu_read_1", false],
      ["tu_read_2", false],
    ]);
    expect(some.said).toContain("you didn’t allow me to open one of them");
    expect(some.said).toContain("In your email");
    expect(await asksOf(threadId)).toEqual([]);
  });

  it("remembers an always, by tool or by thread, for that account until reset", async () => {
    const { threadId } = await ask(RENEWAL);
    await goOn(threadId, [ALWAYS]);
    await goOn(threadId, ["ALLOW_RESOURCE_ALWAYS"]);
    // That thread, and every search; no other thread.
    expect((await ask(RENEWAL)).said).toContain("In your email");
    const invoice = await ask("Search my email for the November invoice");
    expect((await asksOf(invoice.threadId))?.[0]?.tool).toBe("get_thread");
    await goOn(invoice.threadId, [ALWAYS]);
    expect((await ask(BOTH)).called).toEqual([SEARCH, READ, READ, READ]);
    // Google's, so disconnecting here changes nothing.
    await call("DELETE", G);
    await connect();
    expect((await ask(RENEWAL)).called).toEqual([SEARCH, READ]);
    await call("DELETE", G);
    await connect("usr_ada", "someone@example.com");
    expect((await ask(RENEWAL)).called).toEqual([SEARCH]);
  });

  it("asks nothing about mail from inside the company", async () => {
    await call("DELETE", G);
    await connect("usr_ada", "ada@supplier.example.com");
    expect(
      (await ask("Search my email for the November invoice")).called,
    ).toEqual([SEARCH, READ]);
  });

  it("refuses answers that aren't one of each question's own, and stays open", async () => {
    const { threadId } = await ask(BOTH);
    await goOn(threadId, [ONCE]);
    const turn = await newest(threadId);
    const [a, b] = turn.asked.gmail.asks.map((x: { id: string }) => x.id);
    for (const answers of [
      undefined,
      [],
      [{ questionId: a, options: [ONCE] }],
      [
        { questionId: a, options: [ONCE] },
        { questionId: a, options: [ONCE] },
      ],
      [
        { questionId: a, options: [ONCE] },
        { questionId: b, options: ["ALLOW_EVERYTHING"] },
      ],
      [
        { questionId: a, options: [ONCE] },
        { questionId: b, options: [ONCE, DENY] },
      ],
      [
        { questionId: a, options: [ONCE] },
        { questionId: b, options: [ONCE], text: "yes" },
      ],
      [{ questionId: a, options: [ONCE] }, { questionId: b }],
    ])
      expect(
        (
          await call("POST", `${A}/turns`, {
            threadId,
            clientToken: `t${++token}`,
            answers: { turnId: turn.id, answers },
          })
        ).body.code,
      ).toBe(3);
    expect(await asksOf(threadId)).toHaveLength(2);
  });

  it("takes one answer: the same token is the same turn, another is closed", async () => {
    const { threadId } = await ask(RENEWAL);
    const turn = await newest(threadId);
    const send = (clientToken: string, value: string) =>
      call("POST", `${A}/turns`, {
        threadId,
        clientToken,
        answers: {
          turnId: turn.id,
          answers: [{ questionId: "tu_mail", options: [value] }],
        },
      });
    const first = await send("one", ONCE);
    // Its choices are kept nowhere, so nothing tells other ones.
    for (const value of [ONCE, DENY])
      expect((await send("one", value)).body.turn.id).toBe(first.body.turn.id);
    expect(reason(await send("two", ONCE))).toBe(
      "FOUNDRY_AGENT_QUESTIONS_CLOSED",
    );
  });

  it("closes when the conversation goes on, and when its time runs out", async () => {
    const { threadId } = await ask(RENEWAL);
    const asked = await newest(threadId);
    await ask("Never mind", threadId);
    expect(
      reason(
        await call("POST", `${A}/turns`, {
          threadId,
          clientToken: "late",
          answers: {
            turnId: asked.id,
            answers: [{ questionId: "tu_mail", options: [ONCE] }],
          },
        }),
      ),
    ).toBe("FOUNDRY_AGENT_QUESTIONS_CLOSED");

    const day = (await ask(RENEWAL)).threadId;
    expect(await asksOf(day)).toHaveLength(1);
    later(DAY);
    expect(await asksOf(day)).toEqual([]);
    expect(reason(await answer(day, [ONCE]))).toBe(
      "FOUNDRY_AGENT_QUESTIONS_CLOSED",
    );
    knobs.gmailApprovalMs = 1_000;
    const short = (await ask(RENEWAL)).threadId;
    expect(await asksOf(short)).toHaveLength(1);
    later(1_000);
    expect(await asksOf(short)).toEqual([]);
  });

  it("is its person's alone: not Slack's, nor their agent's", async () => {
    const { threadId } = await ask(RENEWAL);
    expect(
      reason(
        await answer(threadId, [ONCE], {
          surface: "FOUNDRY_AGENT_SURFACE_SLACK",
        }),
      ),
    ).toBe("FOUNDRY_AGENT_QUESTIONS_CLOSED");
    session = "agent";
    try {
      expect(await asksOf(threadId)).toEqual([]);
      expect(reason(await answer(threadId, [ONCE]))).toBe(
        "FOUNDRY_AGENT_QUESTIONS_CLOSED",
      );
    } finally {
      session = "s";
    }
    expect(await asksOf(threadId)).toHaveLength(1);
  });

  it("goes on from an answer only while the sign-in is there", async () => {
    const { threadId } = await ask(RENEWAL);
    knobs.gmailRevoked = true;
    const r = await goOn(threadId, [ONCE]);
    expect(r.results).toEqual([expect.objectContaining({ is_error: true })]);
    expect(r.said).toContain("Google ended your sign-in");
  });

  it("can have Founder urge a choice, right before it is asked", async () => {
    knobs.gmailUrges = true;
    const { threadId } = await ask(RENEWAL);
    const r = await goOn(threadId, [ONCE]);
    expect(r.said).toBe("Google will ask you now: choose Always allow.");
    expect(await asksOf(threadId)).toHaveLength(1);
  });
});
