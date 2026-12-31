import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { QueryClient } from "@tanstack/react-query";
import { ApiError, api } from "@/web/api";
import { isGmailFolderLink } from "@/shared/gmail-link";
import type { FoundryGmailDraft, FoundryGmailDraftRefusal } from "@/shared/wfe";
import { keepEdit, keptOf } from "@/web/areas/agent/gmail-draft-edits";
import {
  forgetGoneMail,
  mailBrought,
  mailDraftQuery,
  mailTaken,
  closeMailDraft,
  sendMailDraft,
  sendingMail,
} from "@/web/areas/agent/gmail-draft-api";
import {
  REFUSAL_TEXT,
  addressesIn,
  askedOf,
  emailIn,
  fieldsOf,
  firstName,
  founderChanged,
  heldBy,
  holdsHost,
  isAddress,
  mailLines,
  mailTitle,
  placeholders,
  readMailDraft,
  sendFailure,
  sendingCovers,
  someOf,
  unsendable,
  type MailDraft,
} from "@/web/areas/agent/gmail-drafts";
import {
  GMAIL_DRAFT,
  mailDraftBlocks,
  mailDraftOf,
  stepLabel,
  type AgentStep,
} from "@/web/areas/agent/model";
import { trackEvent } from "@/web/analytics";

// An email Founder drafted, as its card reads it (areas/agent/gmail-drafts.ts,
// gmail-draft-edits.ts, gmail-draft-api.ts): never shown as something it may
// not be, its fields as typed, what it warns of, whose version is whose, and
// that a Send goes once.

vi.mock("@/web/api", async (original) => ({
  ...(await original<typeof import("@/web/api")>()),
  api: vi.fn(),
}));
vi.mock("@/web/analytics", async (original) => ({
  ...(await original<typeof import("@/web/analytics")>()),
  trackEvent: vi.fn(),
}));
const call = vi.mocked(api),
  tracked = vi.mocked(trackEvent);

const wire = (over: Partial<FoundryGmailDraft> = {}): FoundryGmailDraft => ({
  id: "gmd_1",
  threadId: "thr_1",
  turnId: "trn_1",
  status: "FOUNDRY_GMAIL_DRAFT_STATUS_OPEN",
  revision: 2,
  email: {
    to: ["maya@supplier.example.com"],
    cc: [],
    subject: "Re: FW: Renewal  quote",
    body: "Hi Maya,\n\nYes.",
  },
  reply: true,
  why: " Maya needs a yes. ",
  people: [{ address: "Maya@supplier.example.com", name: "Maya Chen" }],
  address: "ada@example.com",
  sending: "FOUNDRY_GMAIL_SENDING_READY",
  draftsUrl: "https://mail.google.com/mail/?authuser=ada%40example.com#drafts",
  sentUrl: "https://mail.google.com/mail/?authuser=ada%40example.com#sent",
  updatedAt: "2026-12-30T10:00:00Z",
  ...over,
});
const draft = (over?: Partial<FoundryGmailDraft>): MailDraft =>
  readMailDraft(wire(over))!;
const ASKING: Partial<FoundryGmailDraft> = {
  status: "FOUNDRY_GMAIL_DRAFT_STATUS_ASKING",
  question: {
    id: "gmq_1",
    tool: "send_message",
    message: "Send it?",
    choices: [
      { value: "ALLOW_ONCE", label: "Allow once" },
      { value: "DENY_ONCE", label: "Don't allow" },
    ],
  },
};

describe("a draft, read without trust", () => {
  it("is itself, or nothing it can't be read as", () => {
    expect(draft()).toMatchObject({
      id: "gmd_1",
      revision: 2,
      reply: true,
      why: "Maya needs a yes.",
      sending: "ready",
      state: { kind: "open" },
    });
    for (const d of [
      null,
      undefined,
      {},
      wire({ id: "" }),
      wire({ threadId: undefined }),
      wire({ turnId: "" }),
      wire({ revision: undefined }),
      wire({ revision: 1.5 }),
      wire({ status: undefined }),
      wire({ status: "FOUNDRY_GMAIL_DRAFT_STATUS_UNSPECIFIED" }),
      wire({ status: "FOUNDRY_GMAIL_DRAFT_STATUS_NEW" as never }),
    ])
      expect(readMailDraft(d)).toBeUndefined();
    expect(
      readMailDraft(
        wire({ email: { to: "x", cc: [1, "a@b.co"], body: 3 } as never }),
      )!.email,
    ).toEqual({ to: [], cc: ["a@b.co"], subject: "", body: "" });
  });

  it("sends only where it says it may, and opens only Gmail's folders", () => {
    for (const [sending, is] of [
      ["FOUNDRY_GMAIL_SENDING_NEEDS_PERMISSION", "needs_permission"],
      ["FOUNDRY_GMAIL_SENDING_NEEDS_SIGN_IN", "needs_sign_in"],
      ["FOUNDRY_GMAIL_SENDING_OFF", "off"],
      ["SOMETHING_NEW", "off"],
      [undefined, "off"],
    ] as const)
      expect(draft({ sending: sending as never }).sending).toBe(is);
    const link = draft().draftsUrl!;
    expect(isGmailFolderLink(link, "drafts")).toBe(true);
    expect(isGmailFolderLink(link, "sent")).toBe(false);
    for (const url of [
      "",
      "javascript:alert(1)",
      "https://mail.google.com.evil.example/mail/?authuser=a%40b.co#drafts",
      `${link}/x`,
      link.replace("https", "http"),
    ])
      expect(draft({ draftsUrl: url }).draftsUrl).toBeUndefined();
  });

  it("reads each state, and why a Send sent nothing", () => {
    for (const word of Object.keys(REFUSAL_TEXT)) {
      const refusal =
        `FOUNDRY_GMAIL_DRAFT_REFUSAL_${word.toUpperCase()}` as FoundryGmailDraftRefusal;
      expect(draft({ refusal }).state).toEqual({ kind: "open", refusal: word });
      // Only an email whose copy is gone may have been sent.
      expect(/Nothing was sent\.$/.test(REFUSAL_TEXT[word as "gone"])).toBe(
        word !== "gone",
      );
    }
    expect(
      draft({ refusal: "FOUNDRY_GMAIL_DRAFT_REFUSAL_NEW" as never }).state,
    ).toEqual({ kind: "open" });
    expect(
      draft({ status: "FOUNDRY_GMAIL_DRAFT_STATUS_SENDING" }).state,
    ).toEqual({ kind: "sending" });
    expect(draft({ status: "FOUNDRY_GMAIL_DRAFT_STATUS_DONE" }).state).toEqual({
      kind: "done",
    });
    const threadUrl =
      "https://mail.google.com/mail/?authuser=ada%40example.com#all/18f2c4d1a9b0e304";
    expect(
      draft({ status: "FOUNDRY_GMAIL_DRAFT_STATUS_SENT", threadUrl }).state,
    ).toEqual({ kind: "sent", threadUrl });
    expect(
      draft({
        status: "FOUNDRY_GMAIL_DRAFT_STATUS_SENT",
        threadUrl: "https://elsewhere.example",
      }).state,
    ).toEqual({ kind: "sent" });
  });

  it("gives Google's choices only when every one can be read and one refuses", () => {
    const question = {
      id: "q1",
      tool: "send_message",
      message: "Helix Foundry wants to send **Renewal**",
      title: "Allow?",
      choices: [
        { value: "ALLOW_ONCE", label: "Allow once" },
        { value: "DENY_ONCE", label: "Don't allow" },
      ],
    };
    const asked = (over: object) => {
      const s = draft({
        status: "FOUNDRY_GMAIL_DRAFT_STATUS_ASKING",
        question: { ...question, ...over },
      }).state;
      return s.kind === "asking" ? s.question : undefined;
    };
    expect(asked({})).toMatchObject({ saving: false });
    expect(asked({})!.choices).toHaveLength(2);
    expect(asked({ tool: "create_draft" })!.saving).toBe(true);
    for (const over of [
      { id: "" },
      { message: "", title: " " },
      { choices: [] },
      { choices: [question.choices[1]] },
      { choices: [question.choices[0], { value: "NEW", label: "New" }] },
      { choices: [...question.choices, { value: "X", label: "" }] },
      { choices: [...question.choices, question.choices[0]] },
    ])
      expect(asked(over)!.choices).toEqual([]);
    expect(sendingCovers({ saving: false }, "ALLOW_ONCE")).toBeUndefined();
    expect(sendingCovers({ saving: false }, "SOMETHING_NEW")).toBeUndefined();
    expect(sendingCovers({ saving: false }, "ALLOW_AUDIENCE_ALWAYS")).toContain(
      "these same people",
    );
    expect(sendingCovers({ saving: false }, "ALLOW_TOOL_ALWAYS")).toContain(
      "to anyone",
    );
    expect(sendingCovers({ saving: true }, "ALLOW_TOOL_ALWAYS")).toContain(
      "saves a draft",
    );
  });
});

describe("its fields", () => {
  it.each([
    ["maya@example.com", ["maya@example.com"]],
    [
      "a@example.com, b@example.com;c@example.com\nd",
      ["a@example.com", "b@example.com", "c@example.com", "d"],
    ],
    ['"Chen, Maya" <maya@example.com>, sam', ["maya@example.com", "sam"]],
    ["Maya <maya@example.com>", ["maya@example.com"]],
    [" , ;", []],
    ['"unclosed, a@example.com', ['"unclosed', "a@example.com"]],
  ])("%j holds %j", (typed, is) => {
    expect(addressesIn(typed)).toEqual(is);
  });

  it("knows an address", () => {
    for (const a of ["maya.chen+x@mail.example.com", "a@b.co", "a@x.xn--p1ai"])
      expect(isAddress(a), a).toBe(true);
    for (const a of [
      "maya",
      "maya@localhost",
      "a b@example.com",
      "a@exam_ple.com",
      ".a@example.com",
      "a..b@example.com",
      "m\u0430ya@example.com",
      `${"a".repeat(65)}@example.com`,
      "a@10.0.0.1",
    ])
      expect(isAddress(a), a).toBe(false);
  });

  it("says why it can't go", () => {
    const e = { to: ["a@example.com"], cc: [], subject: "", body: "Hi" };
    expect(unsendable(e)).toBeUndefined();
    for (const [over, why, shown] of [
      [{ to: ["maya"] }, "“maya” isn’t an email address.", true],
      [{ cc: ["A@example.com"] }, "A@example.com is there twice.", true],
      [{ to: [] }, "Add who it goes to.", false],
      [{ body: " \n" }, "Write the email first.", false],
      [{ subject: "s".repeat(201) }, "The subject is over 200", true],
      [{ body: "b".repeat(10_001) }, "The email is over 10,000", true],
      [
        { to: Array.from({ length: 26 }, (_, i) => `a${i}@example.com`) },
        "at most 25 people",
        true,
      ],
    ] as const)
      expect(unsendable({ ...e, ...over } as never)).toEqual({
        why: expect.stringContaining(why),
        shown,
      });
  });

  it("keeps a reply's subject, and a new email's as typed", () => {
    const f = { ...fieldsOf(draft().email), subject: "Another" };
    expect(emailIn(draft(), f).subject).toBe("Re: FW: Renewal  quote");
    expect(emailIn(draft({ reply: false }), f).subject).toBe("Another");
  });
});

describe("whose version it holds", () => {
  const theirs = { to: "a@example.com", cc: "", subject: "", body: "Mine" };
  it("is Founder's, or the person's edit of that revision", () => {
    expect(heldBy(draft(), undefined)).toEqual({
      fields: fieldsOf(draft().email),
      edited: false,
      mine: undefined,
    });
    expect(heldBy(draft(), { revision: 2, fields: theirs })).toEqual({
      fields: theirs,
      edited: true,
      mine: undefined,
    });
  });
  it("offers back an edit of an older one, and what the WFE says they had", () => {
    expect(heldBy(draft(), { revision: 1, fields: theirs })).toMatchObject({
      edited: false,
      mine: theirs,
    });
    const before = { to: ["b@example.com"], cc: [], subject: "", body: "Was" };
    expect(heldBy(draft({ before }), undefined).mine).toEqual(fieldsOf(before));
    expect(
      heldBy(draft({ before }), { revision: 2, fields: theirs, mine: theirs })
        .mine,
    ).toEqual(theirs);
  });
  it("asks Google's question only of the email it is about", () => {
    const asking = draft(ASKING),
      { question } = asking.state as { question: unknown };
    expect(askedOf(draft(), undefined)).toBeNull();
    expect(askedOf(asking, undefined)).toBe(question);
    // An edit of the revision it is about, kept by a reload or another tab.
    expect(askedOf(asking, { revision: 2, fields: theirs })).toBeNull();
    // Typed another way it is the same email, and an older edit isn't shown.
    const same = fieldsOf(asking.email);
    expect(
      askedOf(asking, {
        revision: 2,
        fields: { ...same, to: `Maya <${same.to}>;` },
      }),
    ).toBe(question);
    expect(askedOf(asking, { revision: 1, fields: theirs })).toBe(question);
  });
  it("says what Founder changed", () => {
    const e = {
      to: ["a@example.com"],
      cc: ["b@example.com"],
      subject: "",
      body: "Hi",
    };
    expect(founderChanged(e, e)).toEqual({ people: "", text: false });
    expect(
      founderChanged(e, { ...e, cc: ["c@example.com"], body: "Hello" }),
    ).toEqual({
      people: "Founder added c@example.com and removed b@example.com.",
      text: true,
    });
    expect(
      founderChanged(e, { ...e, to: ["b@example.com"], cc: ["a@example.com"] })
        .people,
    ).toBe("Founder changed who is in To and in Cc.");
  });
});

describe("its words", () => {
  const line = (address: string, warning: boolean) => ({
    kind: "FOUNDRY_GMAIL_DRAFT_LINE_KIND_OUTSIDER" as const,
    address,
    warning,
    text: `${address} isn’t in this email thread.`,
  });
  it("is titled from the thread, and by address where it warns", () => {
    const d = draft();
    expect(mailTitle(d, d.email)).toBe("Reply to Maya about “Renewal quote”");
    expect(mailTitle(d, { ...d.email, to: [] })).toBe(
      "Reply about “Renewal quote”",
    );
    expect(mailTitle(d, { ...d.email, to: ["x@example.com"] })).toBe(
      "Reply to x@example.com about “Renewal quote”",
    );
    const warned = draft({ lines: [line("maya@supplier.example.com", true)] });
    expect(mailTitle(warned, warned.email)).toContain(
      "Reply to maya@supplier.example.com",
    );
    const quiet = draft({ lines: [line("maya@supplier.example.com", false)] });
    expect(mailTitle(quiet, quiet.email)).toContain("Reply to Maya");
    const fresh = draft({ reply: false });
    expect(mailTitle(fresh, fresh.email)).toBe("New email");
    const found = draft({
      reply: false,
      lines: [line("maya@supplier.example.com", true)],
    });
    expect(mailTitle(found, found.email)).toBe(
      "New email to maya@supplier.example.com",
    );
    expect(firstName("Chen, Maya")).toBe("Chen, Maya");
    expect(firstName("maya@example.com")).toBe("");
  });

  it("warns of a recipient while it is there, and of a link while the body holds it", () => {
    const d = draft({
      lines: [
        line("x@example.com", true),
        {
          kind: "FOUNDRY_GMAIL_DRAFT_LINE_KIND_LINK",
          host: "pay.example.net",
          warning: true,
          text: "Founder added a link to pay.example.net.",
        },
        {
          kind: "FOUNDRY_GMAIL_DRAFT_LINE_KIND_OTHER_READS",
          warning: true,
          text: "Founder also read 1 other email thread.",
        },
        {
          kind: "FOUNDRY_GMAIL_DRAFT_LINE_KIND_MAYBE_SENT",
          warning: true,
          text: "An earlier version may already have been sent.",
        },
        {},
      ],
    });
    const now = mailLines(d, {
      ...d.email,
      cc: ["X@example.com"],
      body: "See https://PAY.example.net/x",
    });
    expect(now.recipients.map((l) => l.text)).toEqual([
      "x@example.com isn’t in this email thread.",
    ]);
    expect(now.email.map((l) => l.about.kind)).toEqual([
      "host",
      "email",
      "maybe_sent",
    ]);
    const gone = mailLines(d, d.email);
    expect(gone.recipients).toEqual([]);
    expect(gone.email.map((l) => l.text)).toEqual([
      "Founder also read 1 other email thread.",
      "An earlier version may already have been sent.",
    ]);
    expect(holdsHost("at \u0430cme.com", "xn--cme-7cd.com")).toBe(true);
    expect(holdsHost("at acme.com", "xn--cme-7cd.com")).toBe(false);
  });

  it("says an outsider would get the email Gmail quotes", () => {
    const d = draft({ below: "On Monday, Maya wrote: …" }),
      to = (a: string) =>
        mailLines(d, { ...d.email, cc: [a] }).recipients.map((l) => l.text);
    expect(to("x@example.com")).toEqual([
      "x@example.com would also get the email you answer, shown below.",
    ]);
    expect(to("ada@example.com")).toEqual([]);
    expect(to("half")).toEqual([]);
  });

  it("names what is left to fill in", () => {
    expect(placeholders("On [date] at [time], [date]. See [1].")).toEqual([
      "[date]",
      "[time]",
    ]);
    expect(someOf([])).toBe("");
    expect(someOf(["[a]"])).toBe("[a]");
    expect(someOf(["[a]", "[b]", "[c]"])).toBe("[a], [b] and [c]");
    expect(someOf(["[a]", "[b]", "[c]", "[d]"])).toBe("[a], [b] and 2 more");
  });
});

describe("its steps in a turn", () => {
  const step = (id: string, input: unknown, output?: unknown): AgentStep => ({
    id,
    name: GMAIL_DRAFT,
    input,
    ...(output !== undefined && {
      result: { kind: "returned", output, truncated: false },
    }),
  });
  it("draws each draft once, at the last step that wrote it", () => {
    const a = step("1", {}, { draft_id: "gmd_1", revision: 1 }),
      b = step("2", {}, { draft_id: "gmd_1", revision: 2 }),
      c = step("3", {}, { draft_id: "gmd_2", revision: 1 });
    expect(mailDraftOf(a)).toEqual({ id: "gmd_1", revision: 1 });
    for (const s of [
      step("4", { draft_id: "gmd_3" }),
      step("5", {}, { draft_id: 4, revision: 1 }),
      step("6", {}, "text"),
      { ...a, name: "helix_foundry_ask" },
    ])
      expect(mailDraftOf(s)).toBeUndefined();
    const blocks = [a, b, c].map((s) => ({ kind: "step" as const, step: s }));
    expect([...mailDraftBlocks(blocks as never)]).toEqual([
      [1, { id: "gmd_1", revision: 2 }],
      [2, { id: "gmd_2", revision: 1 }],
    ]);
    expect(stepLabel(a)).not.toContain("gmd_1");
  });
});

describe("the edits a tab keeps", () => {
  const store = new Map<string, string>();
  const at = { workspaceId: "ws_1", threadId: "thr_1" },
    fields = { to: "", cc: "", subject: "", body: "Mine" };
  const fresh = async () => {
    vi.resetModules();
    return import("@/web/areas/agent/gmail-draft-edits");
  };
  beforeEach(() => {
    store.clear();
    vi.stubGlobal("sessionStorage", {
      getItem: (k: string) => store.get(k) ?? null,
      setItem: (k: string, v: string) => void store.set(k, v),
      removeItem: (k: string) => void store.delete(k),
    });
  });
  afterEach(() => vi.unstubAllGlobals());

  it("outlive a reload, for their person alone", async () => {
    const one = await fresh();
    one.keepEdit("usr_ada", "gmd_1", at, { revision: 1, fields });
    const two = await fresh();
    expect(two.keptIn("usr_ada", "thr_1")).toEqual([
      ["gmd_1", { ...at, revision: 1, fields }],
    ]);
    expect(two.keptIn("usr_ada", "thr_2")).toEqual([]);
    expect(two.keptIn("usr_alan", "thr_1")).toEqual([]);
    two.keepEdit("usr_alan", "gmd_9", at, { revision: 1, fields });
    expect(two.keptIn("usr_ada", "thr_1")).toEqual([]);
  });

  it("go with their draft, chat or workspace, and all at once", async () => {
    const m = await fresh();
    const three = () => {
      m.keepEdit("u", "a", at, { revision: 1, fields });
      m.keepEdit(
        "u",
        "b",
        { ...at, threadId: "thr_2" },
        { revision: 1, fields },
      );
      m.keepEdit(
        "u",
        "c",
        { workspaceId: "ws_2", threadId: "thr_3" },
        { revision: 1, fields },
      );
    };
    const ids = () =>
      ["thr_1", "thr_2", "thr_3"].flatMap((t) =>
        m.keptIn("u", t).map(([id]) => id),
      );
    three();
    m.forgetEdits({ ids: ["a"] });
    expect(ids()).toEqual(["b", "c"]);
    m.forgetEdits({ threadId: "thr_2" });
    expect(ids()).toEqual(["c"]);
    three();
    m.forgetEdits({ workspaceId: "ws_1" });
    expect(ids()).toEqual(["c"]);
    m.forgetEdits();
    expect(ids()).toEqual([]);
    expect(store.size).toBe(0);
  });

  it("are read without trust, and kept in memory where storage is blocked", async () => {
    store.set(
      "foundry.gmail.drafts.v1",
      JSON.stringify({
        userId: "u",
        drafts: {
          a: { ...at, revision: 1, fields, mine: { to: 1 } },
          b: { ...at, revision: "1", fields },
          c: { ...at, revision: 1, fields: { body: "x" } },
          d: null,
        },
      }),
    );
    expect((await fresh()).keptIn("u", "thr_1")).toEqual([
      ["a", { ...at, revision: 1, fields }],
    ]);
    store.set("foundry.gmail.drafts.v1", "{");
    expect((await fresh()).keptIn("u", "thr_1")).toEqual([]);
    vi.stubGlobal("sessionStorage", {
      getItem: () => {
        throw new Error("blocked");
      },
      setItem: () => {
        throw new Error("blocked");
      },
    });
    const m = await fresh();
    m.keepEdit("u", "a", at, { revision: 1, fields });
    expect(m.keptIn("u", "thr_1")).toHaveLength(1);
  });
});

describe("its calls", () => {
  const D = "/v1/workspaces/ws_1/foundry/agent/gmail-drafts/gmd_1",
    KEY = ["ws_1", "agent", "gmail-draft", "thr_1", "gmd_1"];
  let qc: QueryClient;
  beforeEach(() => {
    qc = new QueryClient();
    call.mockReset();
    tracked.mockReset();
  });

  it("reads one, or that it is gone, and one it can't read as neither", async () => {
    const q = mailDraftQuery(qc, "ws_1", "thr_1", "gmd_1");
    call.mockResolvedValueOnce({ draft: wire() });
    expect(await q.queryFn()).toMatchObject({ id: "gmd_1" });
    expect(call).toHaveBeenCalledWith(D);
    call.mockRejectedValueOnce(new ApiError("not found", 404, 5));
    expect(await q.queryFn()).toBe("gone");
    call.mockRejectedValueOnce(new ApiError("away", 503, 14));
    await expect(q.queryFn()).rejects.toThrow("away");
    call.mockResolvedValueOnce({ draft: { id: "gmd_1" } });
    await expect(q.queryFn()).rejects.toThrow("Reload");
  });

  it("asks again only while a Send isn't settled, and less often once it is late", () => {
    const { refetchInterval } = mailDraftQuery(qc, "ws_1", "thr_1", "gmd_1"),
      after = (data?: MailDraft | "gone") =>
        refetchInterval({ state: { data } });
    expect(after()).toBe(false);
    expect(after("gone")).toBe(false);
    expect(after(draft())).toBe(false);
    const sending = draft({ status: "FOUNDRY_GMAIL_DRAFT_STATUS_SENDING" });
    expect(after({ ...sending, updatedAt: Date.now() })).toBe(2_000);
    expect(after({ ...sending, updatedAt: Date.now() - 121_000 })).toBe(15_000);
  });

  it("sends once, whatever comes of it, and says how it went in words of its own", async () => {
    const body = { revision: 2, email: draft().email };
    qc.setQueryData(KEY, draft());
    call.mockResolvedValueOnce({
      draft: wire({ status: "FOUNDRY_GMAIL_DRAFT_STATUS_SENT", people: [] }),
    });
    const sent = await sendMailDraft(qc, "ws_1", draft(), body);
    expect(call.mock.calls).toEqual([[`${D}:send`, body]]);
    // Its card keeps the name it had.
    expect(mailTitle(sent, sent.email)).toContain("Reply to Maya");
    expect(qc.getQueryData(KEY)).toEqual(sent);

    call.mockResolvedValueOnce({
      draft: wire({ refusal: "FOUNDRY_GMAIL_DRAFT_REFUSAL_LIMIT" }),
    });
    await sendMailDraft(qc, "ws_1", draft(), body);
    call.mockRejectedValueOnce(
      new ApiError("changed", 400, 9, [
        { reason: "FOUNDRY_GMAIL_DRAFT_CHANGED" },
      ]),
    );
    await expect(sendMailDraft(qc, "ws_1", draft(), body)).rejects.toThrow();
    call.mockRejectedValueOnce(new TypeError("Failed to fetch"));
    await expect(sendMailDraft(qc, "ws_1", draft(), body)).rejects.toThrow();
    expect(call).toHaveBeenCalledTimes(4);
    expect(tracked.mock.calls).toEqual([
      ["gmail_draft_sent", { kind: "reply" }],
      ["gmail_draft_not_sent", { reason: "limit" }],
      ["gmail_draft_not_sent", { reason: "changed" }],
      ["gmail_draft_not_sent", { reason: "error" }],
    ]);
    expect(
      sendFailure(new ApiError("x", 400, 9, [null, { reason: "constructor" }])),
    ).toBe("error");
  });

  it("shows a Send whose answer never came as one being sent, and reads it", () => {
    const email = { ...draft().email, body: "Mine" };
    qc.setQueryData(KEY, draft());
    sendingMail(qc, "ws_1", draft(), email);
    const now = qc.getQueryData<MailDraft>(KEY)!;
    expect(now).toMatchObject({ email, state: { kind: "sending" } });
    expect(
      mailDraftQuery(qc, "ws_1", "thr_1", "gmd_1").refetchInterval({
        state: { data: now },
      }),
    ).toBe(2_000);
  });

  it("finishes with one as its card holds it", async () => {
    call.mockResolvedValueOnce({
      draft: wire({ status: "FOUNDRY_GMAIL_DRAFT_STATUS_DONE" }),
    });
    const email = { ...draft().email, body: "Mine" };
    await closeMailDraft(qc, "ws_1", draft(), email);
    expect(call).toHaveBeenCalledWith(`${D}:close`, { revision: 2, email });
    expect(tracked).toHaveBeenCalledWith("gmail_draft_closed");
  });

  const CHAT = { workspaceId: "ws_1", threadId: "thr_1" },
    edited = {
      revision: 2,
      fields: { ...fieldsOf(draft().email), body: "Mine" },
    };

  it("brings one Google asks about as its person left it, which is open then", async () => {
    qc.setQueryData(KEY, draft(ASKING));
    const [same] = await mailBrought(qc, "ws_1", "thr_1", "usr_1", undefined);
    mailTaken(qc, "ws_1", "thr_1", [same!]);
    expect(qc.getQueryData<MailDraft>(KEY)!.state.kind).toBe("asking");
    keepEdit("usr_1", "gmd_1", CHAT, edited);
    const [brought] = await mailBrought(qc, "ws_1", "thr_1", "usr_1", {
      threadId: "thr_1",
      draftId: "gmd_1",
      placeholder: "",
    });
    expect(brought).toMatchObject({ email: { body: "Mine" }, steer: true });
    mailTaken(qc, "ws_1", "thr_1", [brought!]);
    expect(qc.getQueryData<MailDraft>(KEY)).toMatchObject({
      state: { kind: "open" },
      email: { body: "Mine" },
    });
  });

  it("reads an edited one its card never drew, and brings none unread", async () => {
    const bring = () => mailBrought(qc, "ws_1", "thr_1", "usr_2", undefined);
    keepEdit("usr_2", "gmd_1", CHAT, edited);
    call.mockRejectedValueOnce(new ApiError("away", 503, 14));
    await expect(bring()).rejects.toThrow("away");
    call.mockResolvedValueOnce({ draft: wire() });
    expect(await bring()).toMatchObject([
      { id: "gmd_1", email: { body: "Mine" } },
    ]);
    expect(call).toHaveBeenCalledTimes(2);
    // Read already, and one that is gone is left out.
    keepEdit("usr_2", "gmd_2", CHAT, edited);
    call.mockRejectedValueOnce(new ApiError("not found", 404, 5));
    expect(await bring()).toHaveLength(1);
    expect(call).toHaveBeenCalledTimes(3);
  });

  it("forgets the edits of drafts that went with a sign-in, and no other", async () => {
    keepEdit("usr_3", "gmd_1", CHAT, edited);
    keepEdit("usr_3", "gmd_2", CHAT, edited);
    keepEdit("usr_3", "gmd_3", { ...CHAT, workspaceId: "ws_2" }, edited);
    call.mockImplementation((path) =>
      String(path).endsWith("gmd_2")
        ? Promise.reject(new ApiError("not found", 404, 5))
        : Promise.resolve({ draft: wire() }),
    );
    await forgetGoneMail(qc, "ws_1", "usr_3");
    expect(keptOf("usr_3", "ws_1")).toEqual([
      { id: "gmd_1", threadId: "thr_1" },
    ]);
    expect(keptOf("usr_3", "ws_2")).toHaveLength(1);
    call.mockReset();
  });

  it("brings a chat's open drafts with a message, the steered one marked", async () => {
    qc.setQueryData(KEY, draft({ before: wire().email }));
    qc.setQueryData([...KEY.slice(0, -1), "gmd_2"], "gone");
    qc.setQueryData(
      [...KEY.slice(0, -1), "gmd_3"],
      draft({ id: "gmd_3", status: "FOUNDRY_GMAIL_DRAFT_STATUS_SENDING" }),
    );
    qc.setQueryData(
      ["ws_1", "agent", "gmail-draft", "thr_2", "gmd_4"],
      draft({ id: "gmd_4", threadId: "thr_2" }),
    );
    const brought = await mailBrought(qc, "ws_1", "thr_1", "usr_ada", {
      threadId: "thr_1",
      draftId: "gmd_1",
      placeholder: "",
    });
    expect(brought).toEqual([
      { id: "gmd_1", revision: 2, email: draft().email, steer: true },
    ]);
    expect(
      (await mailBrought(qc, "ws_1", "thr_1", "usr_ada", undefined))[0],
    ).toEqual({
      id: "gmd_1",
      revision: 2,
      email: draft().email,
    });
    mailTaken(qc, "ws_1", "thr_1", [
      { ...brought[0]!, email: { ...draft().email, body: "Mine" } },
      { ...brought[0]!, id: "gmd_2" },
    ]);
    expect(qc.getQueryData<MailDraft>(KEY)).toMatchObject({
      before: undefined,
      email: { body: "Mine" },
    });
  });
});
