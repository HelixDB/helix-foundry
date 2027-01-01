import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { HttpMethod } from "@/shared/route-template";
import { compileTemplate, matchTemplate } from "@/shared/route-template";
import type { FoundryGmailDraft, FoundryGmailEmail } from "@/shared/wfe";
import { readMailDraft } from "@/web/areas/agent/gmail-drafts";
import type { MockReply } from "../../mock/http";
import { routes } from "../../mock/routes";
import { handleGmailPage } from "../../mock/routes/gmail";
import { googleDrafts, sentMail } from "../../mock/routes/gmail-drafts";
import { config, db, resetState } from "../../mock/state";

// The mock's emails Founder drafts (mock/routes/gmail-drafts.ts, agent.ts),
// as the backend's gmail/gmaildraft and server/api/gmail_drafts.go have them:
// no word of one in the chat's events, a Send that goes once and only as its
// person pressed it, and what Google makes of it.

process.env.MOCK_ORIGIN = "http://127.0.0.1:4999";
const compiled = routes.map((r) => ({ ...r, c: compileTemplate(r.path) }));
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
  A = `${W}/agent`,
  REPLY = "Reply to the supplier about the renewal";
const reason = (r: { body: any }) => r.body.details?.[0]?.reason;
const knobs = config as typeof config & Record<string, unknown>;
const later = (ms: number) => vi.setSystemTime(Date.now() + ms);

/** Signs in to Google, the boxes ticked as `answer` has them. */
async function connect(
  answer: Record<string, string> = { gmail: "1", send: "1" },
  send = true,
) {
  const start = await call("POST", `${G}:start`, { send });
  expect(start.status).toBe(200);
  let location = "";
  handleGmailPage(
    { method: "POST" } as never,
    {
      writeHead: (_: number, h: { Location: string }) =>
        (location = h.Location),
      end: () => undefined,
    } as never,
    new URL("http://mock/mock/google/authorize"),
    new URLSearchParams({
      state: new URL(start.body.authorizeUrl).searchParams.get("state")!,
      choice: "allow",
      ...answer,
    }).toString(),
  );
  const back = new URL(location).searchParams;
  return call("POST", `${G}:finish`, {
    state: back.get("state"),
    code: back.get("code"),
  });
}

let token = 0;
const say = (text: string, over: object = {}) =>
  call("POST", `${A}/turns`, { text, clientToken: `t${++token}`, ...over });
/** Asks Founder, and gives its turn's events and the drafts it wrote. */
async function ask(text: string, over: object = {}) {
  const sent = await say(text, over);
  expect(sent.status, JSON.stringify(sent.body)).toBe(200);
  later(60_000);
  const raw = (
    await call("GET", `${A}/turns/${sent.body.turn.id}/events?afterSeq=0`)
  ).body.events.map((e: { eventJson: string }) => e.eventJson) as string[];
  const events = raw.map((e) => JSON.parse(e));
  return {
    threadId: sent.body.thread.id as string,
    raw: raw.join("\n"),
    events,
    end: events.at(-1),
    drafts: events.flatMap((e) =>
      e.type === "tool_result" && e.output?.draft_id
        ? [e.output.draft_id as string]
        : [],
    ),
  };
}
const at = (id: string) => `${A}/gmail-drafts/${id}`;
const read = async (id: string): Promise<FoundryGmailDraft> =>
  (await call("GET", at(id))).body.draft;
const press = (d: FoundryGmailDraft, over: FoundryGmailEmail = {}) =>
  call("POST", `${at(d.id!)}:send`, {
    revision: d.revision,
    email: { ...d.email, ...over },
  });
const answer = (d: FoundryGmailDraft, value: string) =>
  call("POST", `${at(d.id!)}:send`, {
    revision: d.revision,
    answer: { questionId: d.question!.id, value },
  });

beforeEach(() => {
  vi.useFakeTimers({ toFake: ["Date"] });
  resetState();
  session = "s";
  knobs.gmail = true;
  knobs.gmailSend = true;
});
afterEach(() => {
  resetState();
  vi.useRealTimers();
});

describe("Founder drafting", () => {
  it("writes a reply on a card, and no word of it in the chat", async () => {
    await connect();
    const { events, raw, drafts, end } = await ask(REPLY);
    expect(end).toMatchObject({ status: "done", reason: "drafted" });
    expect(
      events.find(
        (e) => e.type === "tool_call" && e.name === "helix_foundry_gmail_draft",
      ).input,
    ).toEqual({
      draft_id: drafts[0],
      thread_id: "18f2c4d1a9b0e304",
      left_out: "the email: see gmail_drafts",
    });
    const d = await read(drafts[0]!);
    expect(readMailDraft(d)).toBeDefined();
    expect(d).toMatchObject({
      status: "FOUNDRY_GMAIL_DRAFT_STATUS_OPEN",
      revision: 1,
      reply: true,
      email: {
        to: ["accounts@supplier.example.com"],
        subject: "Re: Renewal quote, second draft",
      },
      below: expect.stringMatching(/^Attached is the renewal/),
      lines: [],
      sending: "FOUNDRY_GMAIL_SENDING_READY",
    });
    for (const part of [...d.email!.body!.split("\n\n"), d.below!])
      expect(raw).not.toContain(part);
    expect(raw).not.toContain(d.why);
    expect(sentMail()).toEqual([]);
    expect(googleDrafts()).toEqual([]);
  });

  it("asks for sending again of someone who allowed it, only while it is offered", async () => {
    await connect();
    const scope = async () => {
      const { status, body } = await call("POST", `${G}:start`, {});
      expect(status).toBe(200);
      return new URL(body.authorizeUrl).searchParams.get("scope")!.split(" ");
    };
    expect(await scope()).toHaveLength(4);
    knobs.gmailSend = false;
    expect(await scope()).toHaveLength(3);
  });

  it("drafts only where it is offered", async () => {
    knobs.gmailSend = false;
    expect(reason(await call("POST", `${G}:start`, { send: true }))).toBe(
      "FOUNDRY_GMAIL_SEND_DISABLED",
    );
    await connect({ gmail: "1" }, false);
    expect((await ask(REPLY)).drafts).toEqual([]);
    knobs.gmailSend = true;
    session = "agent";
    const theirs = await say(REPLY, { threadId: undefined });
    expect(theirs.status).toBe(200);
  });

  it("warns of an address it found, and of none its person typed", async () => {
    await connect();
    const lines = async (text: string) =>
      (await read((await ask(text)).drafts[0]!)).lines;
    expect(await lines("Email dana@newco.example about the kickoff")).toEqual(
      [],
    );
    expect(await lines("Email Dana about the kickoff")).toEqual([
      expect.objectContaining({
        kind: "FOUNDRY_GMAIL_DRAFT_LINE_KIND_FOUND",
        warning: true,
        address: "dana@partner.example.com",
      }),
    ]);
    // Pasted mail's addresses aren't its person's.
    expect(
      await lines(
        "From: x\nEmail dana@newco.example about the kickoff\nTo: ada@example.com",
      ),
    ).toHaveLength(1);
    // Neither read any mail.
    expect((await ask("What do I have?")).end.reason).toBe("answered");
  });

  it("changes the open one from what its person left, and holds three", async () => {
    await connect();
    const first = await ask(REPLY),
      id = first.drafts[0]!,
      was = await read(id),
      body = `${was.email!.body} Ada's own words.`;
    const edit = (over: object = {}) => ({
      threadId: first.threadId,
      gmailDrafts: [
        { id, revision: was.revision, email: { ...was.email, body }, ...over },
      ],
    });
    const { drafts } = await ask("Copy their billing team", edit());
    expect(drafts).toEqual([id]);
    const now = await read(id);
    // The edit made it one, Founder's change another.
    expect(now.revision).toBe(3);
    expect(now.before!.body).toBe(body);
    expect(now.email!.cc).toEqual(["billing@supplier.example.com"]);
    expect(now.lines).toEqual([
      expect.objectContaining({
        kind: "FOUNDRY_GMAIL_DRAFT_LINE_KIND_OUTSIDER",
      }),
    ]);
    expect(now.turnId).not.toBe(was.turnId);
    // Another change before they answer keeps what they had.
    await ask("Put a link in", { threadId: first.threadId });
    const linked = await read(id);
    expect(linked.before!.body).toBe(body);
    expect(linked.lines!.map((l) => l.host)).toContain(
      "supplier-portal.example.net",
    );
    // A stale one is refused, and nothing is sent.
    expect(reason(await say("shorter", edit()))).toBe(
      "FOUNDRY_GMAIL_DRAFT_CHANGED",
    );

    const both = await ask("Reply to both about the renewal", {
      threadId: first.threadId,
    });
    expect(both.drafts).toHaveLength(2);
    expect(both.drafts).toContain(id);
    expect((await read(id)).lines!.map((l) => l.text)).toContainEqual(
      expect.stringContaining("also read 1 other email thread"),
    );
    const third = await ask("Email dana@newco.example about the kickoff", {
      threadId: first.threadId,
    });
    expect(third.drafts).toHaveLength(1);
    const fourth = await ask("Email sam@newco.example about the kickoff", {
      threadId: first.threadId,
    });
    expect(fourth.drafts).toEqual([]);
    expect(fourth.end.reason).toBe("answered");
    // Steer names one that isn't the newest.
    const steered = await read(id);
    const { drafts: only } = await ask("shorter", {
      threadId: first.threadId,
      gmailDrafts: [
        {
          id,
          revision: steered.revision,
          email: steered.email,
          steer: true,
        },
      ],
    });
    expect(only).toEqual([id]);
  });

  it("changes one Google asks about, which is open then, and counts it", async () => {
    await connect();
    const { threadId, drafts } = await ask(REPLY),
      id = drafts[0]!;
    knobs.gmailSendOutcome = "asks";
    const asking = (await press(await read(id))).body.draft,
      bring = (email: FoundryGmailEmail) => ({
        threadId,
        gmailDrafts: [{ id, revision: asking.revision, email, steer: true }],
      });
    // Brought as it is, another draft of the chat leaves its question.
    const other = await ask("Email dana@newco.example about the kickoff", {
      threadId,
      gmailDrafts: [{ id, revision: asking.revision, email: asking.email }],
    });
    expect(other.drafts).not.toContain(id);
    expect((await read(id)).question!.id).toBe(asking.question.id);
    // With its person's own words, Founder goes on from those.
    const body = "Hi Maya,\n\nMine.\n\nAda";
    expect(
      (await ask("Copy their billing team", bring({ ...asking.email, body })))
        .drafts,
    ).toEqual([id]);
    const now = await read(id);
    expect(now).toMatchObject({
      status: "FOUNDRY_GMAIL_DRAFT_STATUS_OPEN",
      before: { body },
      email: { cc: ["billing@supplier.example.com"] },
    });
    expect(now.question).toBeUndefined();
    expect(reason(await answer(asking, "ALLOW_ONCE"))).toBe(
      "FOUNDRY_GMAIL_DRAFT_CHANGED",
    );
    // Asking, and being sent, each still takes one of the three places.
    await press(now);
    knobs.gmailSendOutcome = "lost_late";
    await press(await read(other.drafts[0]!));
    const email = (who: string) =>
      ask(`Email ${who}@newco.example about the kickoff`, { threadId });
    expect((await email("sam")).drafts).toHaveLength(1);
    expect((await email("kim")).drafts).toEqual([]);
    expect(sentMail()).toHaveLength(1);
  });

  it("keeps what it wrote its own, wherever the address or link comes back from", async () => {
    await connect();
    const { threadId, drafts } = await ask("Email Dana about the kickoff"),
      id = drafts[0]!,
      FOUND = "dana@partner.example.com",
      first = await read(id),
      bring = async (to: string[]) => {
        const d = await read(id);
        return {
          threadId,
          gmailDrafts: [
            { id, revision: d.revision, email: { ...d.email, to } },
          ],
        };
      };
    // Their person takes it out, and Founder writes twice since.
    await ask("shorter", await bring(["sam@newco.example"]));
    await ask("Put a link in", await bring(["sam@newco.example"]));
    const back = { ...(await read(id)), email: first.email };
    knobs.gmailSendOutcome = "blocked";
    const d = (await press(back)).body.draft as FoundryGmailDraft;
    expect(d.lines!.map((l) => l.address ?? l.host)).toEqual(
      expect.arrayContaining([FOUND, "supplier-portal.example.net"]),
    );
  });

  it("takes drafts only with a message to their own free chat", async () => {
    await connect();
    const { threadId, drafts } = await ask(REPLY),
      d = await read(drafts[0]!),
      gmailDrafts = [{ id: d.id, revision: d.revision, email: d.email }],
      other = await ask("What do I have?");
    const code = async (r: ReturnType<typeof say>) => (await r).body.code;
    expect(await code(say("shorter", { gmailDrafts }))).toBe(3);
    expect(
      await code(
        say("shorter", {
          threadId,
          gmailDrafts: Array(4).fill(gmailDrafts[0]),
        }),
      ),
    ).toBe(3);
    expect(
      await code(say("shorter", { threadId: other.threadId, gmailDrafts })),
    ).toBe(5);
    session = "agent";
    expect(await code(say("shorter", { threadId, gmailDrafts }))).toBe(7);
    session = "s";
    await say("make it longer", { threadId });
    expect(reason(await say("shorter", { threadId, gmailDrafts }))).toBe(
      "FOUNDRY_AGENT_THREAD_BUSY",
    );
  });
});

describe("a Send", () => {
  const drafted = async () => read((await ask(REPLY)).drafts[0]!);

  it("sends what its person has, once, and is in the audit log by the sign-in alone", async () => {
    await connect();
    const d = await drafted(),
      body = "Hi Maya,\n\nYes.";
    const sent = (await press(d, { body })).body.draft;
    expect(sent).toMatchObject({
      status: "FOUNDRY_GMAIL_DRAFT_STATUS_SENT",
      email: { to: ["accounts@supplier.example.com"], body: "" },
      threadUrl: expect.stringContaining("#all/18f2c4d1a9b0e304"),
    });
    expect((await press(d, { body })).body.draft.status).toBe(sent.status);
    expect(sentMail()).toEqual([
      {
        from: "ada@example.com",
        to: ["accounts@supplier.example.com"],
        cc: [],
        subject: "Re: Renewal quote, second draft",
        body,
        // As Gmail quotes what the card showed: no second press.
        below: expect.stringMatching(
          new RegExp(
            `^On .+, Maya Chen <\\naccounts@supplier\\.example\\.com> wrote:\\n\\n> ${d.below}\\n>$`,
          ),
        ),
      },
    ]);
    expect(sent.below).toBeUndefined();
    expect(googleDrafts()).toEqual([]);
    const { events } = (await call("GET", `${W}/audit-events`)).body;
    const pressed = events.filter(
      (e: { action: string }) =>
        e.action === "FOUNDRY_AUDIT_ACTION_GMAIL_SEND_PRESSED",
    );
    expect(pressed).toHaveLength(1);
    expect(JSON.stringify(pressed)).not.toContain("@");
  });

  it("is refused without permission, a live sign-in or the newest words", async () => {
    await connect({ gmail: "1" });
    const d = await drafted();
    expect(d.sending).toBe("FOUNDRY_GMAIL_SENDING_NEEDS_PERMISSION");
    expect(reason(await press(d))).toBe("FOUNDRY_GMAIL_NEEDS_SENDING");
    // Asked for again: the same sign-in, so the same chat and draft.
    expect((await connect()).body.gmail.sends).toBe(true);
    expect((await read(d.id!)).sending).toBe("FOUNDRY_GMAIL_SENDING_READY");
    expect(
      reason(await connect({ gmail: "1", account: "b@example.com" })),
    ).toBe("FOUNDRY_GMAIL_OTHER_ACCOUNT");
    expect(reason(await press({ ...d, revision: 9 }))).toBe(
      "FOUNDRY_GMAIL_DRAFT_CHANGED",
    );
    knobs.gmailRevoked = true;
    await ask("Search my email for the renewal");
    expect((await read(d.id!)).sending).toBe(
      "FOUNDRY_GMAIL_SENDING_NEEDS_SIGN_IN",
    );
    expect(reason(await press(d))).toBe("FOUNDRY_GMAIL_NEEDS_SIGN_IN");
    knobs.gmailSend = false;
    expect(reason(await press(d))).toBe("FOUNDRY_GMAIL_SEND_DISABLED");
    expect(sentMail()).toEqual([]);
    expect(googleDrafts()).toEqual([]);
  });

  it("takes a whole email it can send, and shows one it had to clean", async () => {
    await connect();
    const d = await drafted();
    for (const over of [
      { to: [] },
      { to: ["maya"] },
      { body: " " },
      { subject: "Another" },
      { cc: ["ACCOUNTS@supplier.example.com"] },
      { body: "b".repeat(10_001) },
    ])
      expect((await press(d, over)).body.code, JSON.stringify(over)).toBe(3);
    expect(
      (await call("POST", `${at(d.id!)}:send`, { revision: 1 })).body.code,
    ).toBe(3);
    const cleaned = (await press(d, { body: "Hi\u200b there" })).body.draft;
    expect(cleaned).toMatchObject({
      refusal: "FOUNDRY_GMAIL_DRAFT_REFUSAL_CLEANED",
      email: { body: "Hi there" },
    });
    expect((await read(d.id!)).email!.body).toBe(d.email!.body);
    expect(sentMail()).toEqual([]);
  });

  it("is its person's alone, and gone with its chat, its sign-in or 30 days", async () => {
    await connect();
    const d = await drafted();
    expect((await call("GET", at(d.id!), undefined, "usr_alan")).status).toBe(
      404,
    );
    session = "agent";
    expect((await call("GET", at(d.id!))).status).toBe(403);
    expect((await press(d)).status).toBe(403);
    session = "s";
    knobs.gmailClockDays = 30;
    expect((await call("GET", at(d.id!))).status).toBe(404);
    delete knobs.gmailClockDays;
    await call("DELETE", `${A}/threads/${d.threadId}`);
    expect((await call("GET", at(d.id!))).status).toBe(404);
    const again = await drafted();
    await call("DELETE", G);
    expect((await press(again)).status).toBe(404);
  });

  it("asks Google's question, and sends only on a yes to it", async () => {
    await connect();
    for (const [outcome, tool, held] of [
      ["asks", "send_message", 1],
      ["asks_draft", "create_draft", 0],
    ] as const) {
      knobs.gmailSendOutcome = outcome;
      const before = sentMail().length,
        d = await drafted();
      const asking = (await press(d)).body.draft;
      expect(asking).toMatchObject({
        status: "FOUNDRY_GMAIL_DRAFT_STATUS_ASKING",
        question: { tool },
      });
      expect(googleDrafts()).toHaveLength(held);
      expect((await answer(asking, "ALLOW_EVERYTHING")).body.code).toBe(3);
      const denied = (await answer(asking, "DENY_ONCE")).body.draft;
      expect(denied).toMatchObject({
        status: "FOUNDRY_GMAIL_DRAFT_STATUS_OPEN",
        refusal: "FOUNDRY_GMAIL_DRAFT_REFUSAL_DENIED",
      });
      expect(!!denied.copies).toBe(!!held);
      expect(reason(await answer(asking, "ALLOW_ONCE"))).toBe(
        "FOUNDRY_GMAIL_QUESTION_CLOSED",
      );
      expect(sentMail()).toHaveLength(before);
      const again = (await press(denied)).body.draft;
      expect((await answer(again, "ALLOW_ONCE")).body.draft.status).toBe(
        "FOUNDRY_GMAIL_DRAFT_STATUS_SENT",
      );
      expect(sentMail()).toHaveLength(before + 1);
      expect(googleDrafts()).toEqual([]);
    }
    // Always, for these people, then for anyone.
    knobs.gmailSendOutcome = "asks";
    for (const value of ["ALLOW_AUDIENCE_ALWAYS", "ALLOW_TOOL_ALWAYS"]) {
      const d = await read(
        (await ask(`Email ${value.length}@newco.example about it`)).drafts[0]!,
      );
      await answer((await press(d)).body.draft, value);
      const next = await read(
        (await ask(`Email ${value.length}@newco.example about it`)).drafts[0]!,
      );
      expect((await press(next)).body.draft.status).toBe(
        "FOUNDRY_GMAIL_DRAFT_STATUS_SENT",
      );
    }
  });

  it("says why Google sent nothing, and of a lost one only what it knows", async () => {
    await connect();
    const d = await drafted();
    for (const outcome of ["away", "blocked", "limit"]) {
      knobs.gmailSendOutcome = outcome;
      expect((await press(d)).body.draft.refusal).toBe(
        `FOUNDRY_GMAIL_DRAFT_REFUSAL_${outcome.toUpperCase()}`,
      );
    }
    expect(sentMail()).toEqual([]);
    knobs.gmailSendOutcome = "lost_unsent";
    const SENDING = "FOUNDRY_GMAIL_DRAFT_STATUS_SENDING";
    expect((await press(d)).body.draft.status).toBe(SENDING);
    expect((await press(d)).body.draft.status).toBe(SENDING);
    // Another draft of the chat says so, and Done can't end this one.
    expect((await call("POST", `${at(d.id!)}:close`)).body.draft.status).toBe(
      SENDING,
    );
    later(120_000);
    expect(await read(d.id!)).toMatchObject({
      status: "FOUNDRY_GMAIL_DRAFT_STATUS_OPEN",
      refusal: "FOUNDRY_GMAIL_DRAFT_REFUSAL_AWAY",
    });
    // Its copy is gone by the next read: sent, or deleted, so its words stay.
    knobs.gmailSendOutcome = "lost_late";
    const late = (await press(await read(d.id!))).body.draft;
    expect(late.status).toBe(SENDING);
    later(120_000);
    const gone = await read(d.id!);
    expect(gone).toMatchObject({
      status: "FOUNDRY_GMAIL_DRAFT_STATUS_OPEN",
      refusal: "FOUNDRY_GMAIL_DRAFT_REFUSAL_GONE",
      revision: late.revision + 1,
      email: late.email,
    });
    expect(sentMail()).toHaveLength(1);
    // Gone right after the press, it was sent.
    knobs.gmailSendOutcome = "lost";
    const sent = (await press(gone)).body.draft;
    expect(sent.status).toBe("FOUNDRY_GMAIL_DRAFT_STATUS_SENT");
    expect(sent.threadUrl).toBeUndefined();
    expect(sentMail()).toHaveLength(2);
  });

  it("says a copy that is gone may have been sent, through every change", async () => {
    await connect();
    const d = await drafted();
    knobs.gmailSendOutcome = "gone";
    const gone = (await press(d)).body.draft as FoundryGmailDraft;
    expect(gone.refusal).toBe("FOUNDRY_GMAIL_DRAFT_REFUSAL_GONE");
    const maybe = (x: FoundryGmailDraft) =>
      x.lines!.some(
        (l) => l.kind === "FOUNDRY_GMAIL_DRAFT_LINE_KIND_MAYBE_SENT",
      );
    expect(maybe(gone)).toBe(true);
    // A page that hasn't read that sends nothing.
    expect(reason(await press(d))).toBe("FOUNDRY_GMAIL_DRAFT_CHANGED");
    await ask("shorter", { threadId: d.threadId });
    const shorter = await read(d.id!);
    expect(shorter.refusal).toBeUndefined();
    expect(maybe(shorter)).toBe(true);
    expect(sentMail()).toEqual([]);
  });

  it("is kept 30 days from its last change, which no message or refusal is", async () => {
    await connect();
    const d = await drafted();
    later(1_000);
    await ask("What do I have?", {
      threadId: d.threadId,
      gmailDrafts: [{ id: d.id, revision: d.revision, email: d.email }],
    });
    knobs.gmailSendOutcome = "blocked";
    const blocked = (await press(d)).body.draft;
    expect(blocked.updatedAt).toBe(d.updatedAt);
    expect((await press(d, { body: "Mine" })).body.draft.updatedAt).not.toBe(
      d.updatedAt,
    );
  });

  it("shows what else Gmail adds below before it sends it", async () => {
    await connect();
    knobs.gmailAdds = "Sent with something new";
    const d = await drafted(),
      shown = (await press(d)).body.draft;
    expect(shown).toMatchObject({
      refusal: "FOUNDRY_GMAIL_DRAFT_REFUSAL_BELOW",
      below: expect.stringMatching(
        /^On [^]+ wrote:[^]+Attached is[^]+Sent with something new$/,
      ),
      copies: true,
    });
    expect(sentMail()).toEqual([]);
    // A page that hasn't shown it sends nothing.
    expect(reason(await press(d))).toBe("FOUNDRY_GMAIL_DRAFT_CHANGED");
    await press(shown);
    expect(sentMail()).toEqual([
      expect.objectContaining({ below: shown.below }),
    ]);
  });

  it("keeps the email a reply answers through every change, and adds none to a new one", async () => {
    await connect();
    const d = await drafted();
    await ask("make it shorter", {
      threadId: d.threadId,
      gmailDrafts: [
        {
          id: d.id,
          revision: d.revision,
          email: { ...d.email, body: "Hi Maya,\n\nYes. Go on.\n\nAda" },
        },
      ],
    });
    const now = await read(d.id!);
    expect(now.revision).toBeGreaterThan(d.revision!);
    expect(now.below).toBe(d.below);
    const fresh = await read(
      (await ask("Email dana@newco.example about the kickoff")).drafts[0]!,
    );
    expect(fresh.below).toBeUndefined();
    await press(fresh);
    expect(sentMail()).toEqual([expect.objectContaining({ below: "" })]);
  });

  it("is finished with, unsent, for good, as its person left it", async () => {
    await connect();
    const d = await drafted(),
      email = { ...d.email, body: "Mine" },
      close = (revision: number) =>
        call("POST", `${at(d.id!)}:close`, { revision, email });
    expect(reason(await close(d.revision! + 1))).toBe(
      "FOUNDRY_GMAIL_DRAFT_CHANGED",
    );
    expect((await close(d.revision!)).body.draft).toMatchObject({
      status: "FOUNDRY_GMAIL_DRAFT_STATUS_DONE",
      email: { body: "Mine" },
    });
    expect((await read(d.id!)).below).toBeUndefined();
    expect((await press(d)).body.draft.status).toBe(
      "FOUNDRY_GMAIL_DRAFT_STATUS_DONE",
    );
    expect(sentMail()).toEqual([]);
  });
});
