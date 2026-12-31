import { createElement } from "react";
import { renderToStaticMarkup } from "react-dom/server";
import { describe, expect, it, vi } from "vitest";
import type { FoundryAgentGmailAsk, FoundryAgentTurn } from "@/shared/wfe";
import GmailApproval from "@/web/areas/agent/gmail-approval";
import {
  DENY,
  approvalCovers,
  askedFirst,
  askedState,
  concealedTurns,
  readGmailAsks,
  sentInstead,
  unapproved,
  type GmailAsk,
} from "@/web/areas/agent/gmail-asks";
import { GMAIL_READ, type AgentStep } from "@/web/areas/agent/model";

// Google's questions before Founder reads mail (areas/agent/gmail-asks.ts,
// gmail-approval.tsx): read whole or not at all, their words shown as text
// alone, nothing chosen for the person, and Founder's own words out of the
// way while one is open.

const ask: Required<FoundryAgentGmailAsk> = {
  id: "tu_1",
  tool: "get_thread",
  message: "Read **Renewal**  \nfrom an external user.",
  title: "Allow this email?",
  choices: [
    { value: "ALLOW_ONCE", label: "Allow once" },
    { value: "ALLOW_RESOURCE_ALWAYS", label: "Always allow for this email" },
    { value: "ALLOW_TOOL_ALWAYS", label: "Always allow this tool" },
    { value: DENY, label: "Don't allow" },
  ],
};

describe("readGmailAsks", () => {
  it("reads every question, and none once closed", () => {
    expect(readGmailAsks([ask, { ...ask, id: "tu_2" }])).toEqual([
      ask,
      { ...ask, id: "tu_2" },
    ]);
    for (const none of [undefined, null, []])
      expect(readGmailAsks(none)).toEqual([]);
    // A choice Google adds later is still its own.
    const added = [...ask.choices, { value: "ALLOW_NEW", label: "New" }];
    expect(readGmailAsks([{ ...ask, choices: added }])?.[0]?.choices).toEqual(
      added,
    );
  });

  it.each<[string, unknown]>([
    ["not a list", { asks: [ask] }],
    ["not a question", [null]],
    ["no id", [{ ...ask, id: "" }]],
    ["a call that reads no mail", [{ ...ask, tool: "send_email" }]],
    ["no words", [{ ...ask, message: " ", title: "" }]],
    ["no choices", [{ ...ask, choices: undefined }]],
    ["nothing to refuse with", [{ ...ask, choices: ask.choices.slice(0, 3) }]],
    ["nothing to allow with", [{ ...ask, choices: ask.choices.slice(3) }]],
    [
      "a choice without a label",
      [{ ...ask, choices: [...ask.choices, { value: "X", label: " " }] }],
    ],
    [
      "a choice given twice",
      [{ ...ask, choices: [...ask.choices, ask.choices[0]] }],
    ],
    ["the same question twice", [ask, ask]],
    ["one of two it can't read", [ask, { ...ask, id: "tu_2", choices: [1] }]],
  ])("shows none with %s", (_, asks) => {
    expect(readGmailAsks(asks)).toBeUndefined();
  });
});

describe("approvalCovers", () => {
  it("says what every always allows, for how long and how to take it back", () => {
    const search = approvalCovers("search_threads", "ALLOW_TOOL_ALWAYS")!,
      read = approvalCovers("get_thread", "ALLOW_TOOL_ALWAYS")!;
    expect(search).toContain("search all your email");
    expect(read).toContain("open any email from outside your company");
    for (const tool of [search, read])
      expect(tool).toContain("even if you disconnect Gmail here");
    for (const value of [
      "ALLOW_TOOL_ALWAYS",
      "ALLOW_RESOURCE_ALWAYS",
      "ALLOW_OWNER_ALWAYS",
      "ALLOW_AUDIENCE_ALWAYS",
    ])
      expect(approvalCovers("get_thread", value)).toMatch(
        /up to 90 days.*Remove it in Google Workspace Studio/s,
      );
    for (const once of ["ALLOW_ONCE", DENY, "ALLOW_NEW"])
      expect(approvalCovers("get_thread", once)).toBeUndefined();
  });
});

type Shown = Partial<FoundryAgentTurn> & { id: string };
const turns = (...t: Shown[]) =>
  t.map((x) => ({ status: "done", ...x })) as FoundryAgentTurn[];
const open = { gmail: { asks: [ask] } },
  closed = { gmail: {} },
  answering = (turnId: string) => ({ answers: { turnId, answers: [] } });

describe("askedState", () => {
  it("is open only on the newest turn, done, with its questions", () => {
    expect(askedState(turns({ id: "a" }), 0)).toBe("no");
    expect(askedState(turns({ id: "a" }), 1)).toBe("no");
    expect(askedState(turns({ id: "a", asked: open }), 0)).toBe("open");
    expect(askedState(turns({ id: "a", asked: closed }), 0)).toBe("passed");
    expect(askedState(turns({ id: "a", asked: open }, { id: "b" }), 0)).toBe(
      "passed",
    );
    expect(
      askedState(
        turns({ id: "a", asked: closed }, { id: "b", ...answering("a") }),
        0,
      ),
    ).toBe("answered");
    // Founder's own questions stand as before.
    expect(askedState(turns({ id: "a", asked: { questions: [] } }), 0)).toBe(
      "open",
    );
    expect(
      askedState(
        turns({ id: "a", status: "running", asked: { questions: [] } }),
        0,
      ),
    ).toBe("passed");
  });
});

describe("concealedTurns", () => {
  const ids = (...t: Shown[]) => [...concealedTurns(turns(...t))];
  it("holds the words of the whole message while Google asks", () => {
    expect(ids()).toEqual([]);
    expect(ids({ id: "a" })).toEqual([]);
    expect(ids({ id: "z" }, { id: "a", asked: open })).toEqual(["a"]);
    // The read of a search the person allowed asks again.
    expect(
      ids(
        { id: "a", asked: closed },
        { id: "b", asked: open, ...answering("a") },
      ),
    ).toEqual(["b", "a"]);
  });
  it("holds them while Founder goes on from an answer, and gives them back", () => {
    const asked = { id: "a", asked: closed };
    expect(
      ids(asked, { id: "b", status: "running", ...answering("a") }),
    ).toEqual(["a"]);
    expect(ids(asked, { id: "b", ...answering("a") })).toEqual([]);
    // Closed: another message ran, or it ran out.
    expect(ids(asked, { id: "b", status: "running" })).toEqual([]);
    expect(ids(asked)).toEqual([]);
  });
  it("ends on a turn that names itself, or one no longer read", () => {
    expect(ids({ id: "a", asked: open, ...answering("a") })).toEqual(["a"]);
    expect(ids({ id: "b", asked: open, ...answering("gone") })).toEqual(["b"]);
  });
  it("leaves Founder's own questions alone", () => {
    expect(ids({ id: "a", asked: { questions: [] } })).toEqual([]);
    expect(
      ids(
        { id: "a", asked: { questions: [] } },
        { id: "b", status: "running", ...answering("a") },
      ),
    ).toEqual([]);
  });
});

describe("a read's step", () => {
  const step = (name: string, result: AgentStep["result"]) =>
    ({ id: "s", name, input: {}, result }) as AgentStep;
  it("tells what Google asked first from what else didn't run", () => {
    expect(
      askedFirst(step(GMAIL_READ, { kind: "not_run", reason: "approval" })),
    ).toBe(true);
    expect(
      askedFirst(step(GMAIL_READ, { kind: "not_run", reason: "mail_calls" })),
    ).toBe(false);
    expect(askedFirst(step(GMAIL_READ, undefined))).toBe(false);
  });
  it("tells a read that had no approval, and from no words of the person's choice", () => {
    expect(
      unapproved(step(GMAIL_READ, { kind: "not_run", reason: "unapproved" })),
    ).toBe(true);
    for (const result of [
      { kind: "not_run", reason: "approval" },
      { kind: "failed", error: "Google is away" },
      undefined,
    ] as AgentStep["result"][])
      expect(unapproved(step(GMAIL_READ, result))).toBe(false);
  });
});

describe("sentInstead", () => {
  const sent = (key: string, value: string, words: string) => ({
    key,
    picked: { c: value },
    words,
  });
  const always = sent("1", "ALLOW_TOOL_ALWAYS", "“Always allow this tool”"),
    deny = sent("2", DENY, "“Don't allow”");
  it("says nothing where what went can only be what the card holds", () => {
    expect(sentInstead([], { c: DENY })).toBeUndefined();
    expect(sentInstead([deny], { c: DENY })).toBeUndefined();
    // Sent again on another model, it is the same answer.
    expect(
      sentInstead([deny, { ...deny, key: "3" }], { c: DENY }),
    ).toBeUndefined();
  });
  it("names the answer that went before the one the card holds", () => {
    expect(sentInstead([always], { c: DENY })).toBe(
      "Your earlier answer, “Always allow this tool”, had already been sent.",
    );
  });
  it("keeps the first of two unsure sends in view after the second", () => {
    expect(sentInstead([always, deny], { c: DENY })).toBe(
      "One of your earlier answers had already been sent, and Foundry can’t tell which: “Always allow this tool”, or “Don't allow”.",
    );
  });
});

describe("the card", () => {
  const html = (
    asks: Partial<FoundryAgentGmailAsk>[],
    picked: Record<string, string> = {},
    more: { pending?: boolean; disabled?: boolean } = {},
  ) =>
    renderToStaticMarkup(
      createElement(GmailApproval, {
        asks: asks.map((a) => ({ ...ask, ...a })) as GmailAsk[],
        picked,
        onPick: vi.fn(),
        onSend: vi.fn(),
        pending: false,
        disabled: false,
        ...more,
      }),
    );
  const sendOf = (h: string) => /<button[^>]*>/.exec(h)![0];

  it("shows Google's words and choices, with nothing chosen or focused", () => {
    const h = html([{}]);
    expect(h).toContain("<strong>Renewal</strong>");
    expect(h).toMatch(/<br\/?>/);
    expect(h).toContain("Allow this email?");
    for (const c of ask.choices)
      expect(h).toContain(c.label!.replace("'", "&#x27;"));
    expect(h.match(/type="radio"/g)).toHaveLength(4);
    expect(h).not.toMatch(/checked|autofocus|<form/i);
    expect(sendOf(h)).toContain("disabled");
    expect(h).toContain("data-replay-block");
    expect(h).not.toContain("1. ");
  });

  it("sends only once every question has a choice", () => {
    const two = [{}, { id: "tu_2", tool: "search_threads" }];
    expect(html(two)).toMatch(
      /1\. Open an email thread.*2\. Search your email/s,
    );
    expect(sendOf(html(two, { tu_1: DENY }))).toContain("disabled");
    const both = { tu_1: DENY, tu_2: "ALLOW_TOOL_ALWAYS" };
    expect(sendOf(html(two, both))).not.toContain("disabled");
    expect(html(two, both)).toContain("search all your email");
    expect(sendOf(html(two, both, { disabled: true }))).toContain("disabled");
    expect(sendOf(html(two, both, { pending: true }))).toContain("disabled");
  });

  const words = (message: string, title = "Allow?") =>
    /<blockquote>(.*)<\/blockquote>/s.exec(html([{ message, title }]))![1]!;
  // What a reader sees, its lines and entities put back.
  const read = (h: string) =>
    h
      .replace(/<br\/?>|<\/p>/g, "\n")
      .replace(/<[^>]*>/g, "")
      .replaceAll("&lt;", "<")
      .replaceAll("&gt;", ">")
      .replaceAll("&quot;", '"')
      .replaceAll("&#x27;", "'")
      .replaceAll("&amp;", "&");

  it("makes nothing of a stranger's Markdown but lines and bold", () => {
    const written = [
      "# Heading",
      "[click me](https://evil.example)",
      "![seen](https://evil.example/pixel.png)",
      "<https://evil.example/auto>",
      "<button>Allow</button>",
      "- item",
      "1. first",
      "> quoted",
      "`code`",
      "---",
      "Underlined\n===",
      "```hidden words\nblock\n```",
      "[ref]: https://evil.example 'hidden title'",
      "<!-- hidden comment -->",
      "    indented",
    ];
    const h = words(written.join("\n\n"), "**bold** <b>title</b>");
    expect(new Set(h.match(/<[a-z0-9]+/g))).toEqual(new Set(["<p"]));
    // Every character of it shows.
    for (const text of [...written, "**bold** <b>title</b>"])
      expect(read(h)).toContain(text.trim());
    expect(read(words("*slanted*"))).toContain("slanted");
  });

  it.each([
    ["a link", "[Invoice](x '", "') "],
    ["an image", "![Invoice](x '", "') "],
    ["a link's address", "[Invoice](<", ">) "],
    ["code", "Invoice `", "` "],
    ["a comment", "Invoice <!--", "--> "],
    ["a tag", '<a title="', '"> '],
  ])("lets no subject hide the ones after it, by %s", (_, opens, closes) => {
    const h = words(
      `Search found **"${opens}"**, **"Board pack"**, **"${closes}"** and 2 more.`,
    );
    for (const text of [opens, "Board pack", closes.trim(), "and 2 more"])
      expect(read(h)).toContain(text);
    expect(h).not.toMatch(/<(?!\/?(p|strong)>)/);
  });
});
