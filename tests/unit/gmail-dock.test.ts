import { readFileSync } from "node:fs";
import { describe, expect, it } from "vitest";
import { GMAIL_LINK_TEXT, isGmailThreadLink } from "@/shared/gmail-link";
import {
  GMAIL_READ,
  GMAIL_SEARCH,
  NOT_RUN_TEXT,
  gmailChatEnds,
  gmailNamed,
  gmailSummary,
  reduceTurnEvents,
  EMPTY_STREAM,
  stepLabel,
  streamWords,
  textParts,
  type AgentStep,
} from "@/web/areas/agent/model";

// How Founder's chat shows the person's own mail: which addresses open
// Gmail (the table the backend's pattern reads too), what a step says, and
// that the person's address, which every link holds, is never on the page.

const ORIGIN = "https://foundry.example",
  ADDRESS = "ada%40example.com",
  LINK = `https://mail.google.com/mail/?authuser=${ADDRESS}#all/18c2f0a1b2c3d4e5`,
  OTHER = `https://mail.google.com/mail/?authuser=${ADDRESS}#all/18c2`;

const step = (name: string, output?: unknown): AgentStep => ({
  id: "t",
  name,
  input: { query: "from:grace renewal", thread_id: "18c2" },
  ...(output !== undefined && {
    result: { kind: "returned", output, truncated: false },
  }),
});

describe("the link into Gmail", () => {
  const table = JSON.parse(
    readFileSync("backend/gmail/testdata/links.json", "utf8"),
  ) as { link: string; opens: boolean; why?: string }[];

  it.each(table)("$link opens: $opens", ({ link, opens }) => {
    expect(isGmailThreadLink(link)).toBe(opens);
  });

  it("is one of the text's links only when the table opens it, whole", () => {
    // Its fixed words, never the address.
    expect(textParts(`It was settled here: ${LINK}.`, ORIGIN)).toEqual([
      { kind: "text", text: "It was settled here: " },
      { kind: "gmail", text: GMAIL_LINK_TEXT, href: LINK },
      { kind: "text", text: "." },
    ]);
    for (const { link } of table)
      expect(
        textParts(`See ${link} now`, ORIGIN).some((p) => p.kind === "gmail"),
        link,
        // In text a scheme before an address and a line break after it are
        // words beside it, which open nothing themselves.
      ).toBe(isGmailThreadLink(link.replace(/^javascript:/, "").trim()));
  });

  it("opens beside a page of the app", () => {
    expect(
      textParts(`${LINK} and /data/gmail`, ORIGIN).map((p) =>
        p.kind === "link" ? p.to : p.kind,
      ),
    ).toEqual(["gmail", "text", "/data/gmail"]);
  });
});

describe("text still being written", () => {
  it("never shows the address on the way to a whole link", () => {
    const text = `Grace agreed (${LINK}), as did Alan: ${OTHER}`;
    let shown: string[] = [];
    for (let n = 0; n <= text.length; n++) {
      const words = streamWords(gmailNamed(text.slice(0, n), false), false);
      expect(words.join("")).not.toMatch(/mail\.google|authuser|example\.com/);
      // Words that showed stay as they were.
      expect(words.slice(0, shown.length)).toEqual(shown);
      shown = words;
    }
    expect(streamWords(gmailNamed(text, true), true).join("")).toBe(
      `Grace agreed (${GMAIL_LINK_TEXT}), as did Alan: ${GMAIL_LINK_TEXT}`,
    );
  });

  it("leaves every other address as written", () => {
    const text = "See https://example.com/a and /ask/ont_1 ";
    expect(gmailNamed(text, false)).toBe(text);
  });
});

describe("what a Gmail step kept", () => {
  it("reads a search's and a thread's summary, their links once each", () => {
    expect(
      gmailSummary(
        step(GMAIL_SEARCH, { found: 3, links: [LINK, OTHER, LINK] }),
      ),
    ).toEqual({ count: 3, unit: "email", links: [LINK, OTHER] });
    expect(
      gmailSummary(step(GMAIL_READ, { messages: 4, links: [LINK] })),
    ).toEqual({ count: 4, unit: "message", links: [LINK] });
    // An address the pattern can't match gives a count and no link.
    expect(gmailSummary(step(GMAIL_SEARCH, { found: 1 }))).toEqual({
      count: 1,
      unit: "email",
      links: [],
    });
  });

  it("drops links that open anything but a thread", () => {
    expect(
      gmailSummary(
        step(GMAIL_SEARCH, {
          found: 2,
          links: [
            "https://evil.example/x",
            "https://mail.google.com/mail/?view=cm&to=eve%40example.com",
            7,
            null,
            LINK,
          ],
        }),
      )?.links,
    ).toEqual([LINK]);
  });

  it.each([
    ["no output", step(GMAIL_SEARCH)],
    ["a step of another tool", step("helix_foundry_ask", { found: 1 })],
    ["another tool's output", step(GMAIL_READ, { found: 1 })],
    ["mail text", step(GMAIL_SEARCH, "Subject: renewal")],
    ["a count that is no whole number", step(GMAIL_SEARCH, { found: 1.5 })],
    ["null", step(GMAIL_SEARCH, null)],
  ])("reads nothing from %s", (_, s) =>
    expect(gmailSummary(s)).toBeUndefined(),
  );

  it("counts no fewer than none", () => {
    expect(gmailSummary(step(GMAIL_SEARCH, { found: -2 }))?.count).toBe(0);
  });
});

describe("what a Gmail step says", () => {
  it("says how much it found, never what was searched for", () => {
    expect(stepLabel(step(GMAIL_SEARCH))).toBe("Searching your Gmail");
    expect(stepLabel(step(GMAIL_SEARCH, { found: 3 }))).toBe(
      "Searched your Gmail: 3 emails",
    );
    expect(stepLabel(step(GMAIL_SEARCH, { found: 1 }))).toBe(
      "Searched your Gmail: 1 email",
    );
    expect(stepLabel(step(GMAIL_SEARCH, { found: 0 }))).toBe(
      "Searched your Gmail: no emails",
    );
    expect(stepLabel(step(GMAIL_READ))).toBe("Reading an email");
    expect(stepLabel(step(GMAIL_READ, { messages: 4 }))).toBe(
      "Read an email thread: 4 messages",
    );
    // A failed one, or one that never ran, gives no count.
    expect(
      stepLabel({
        ...step(GMAIL_SEARCH),
        result: { kind: "failed", error: "Sign in again." },
      }),
    ).toBe("Searched your Gmail");
  });

  it.each(["mail_read", "mail_calls"] as const)(
    "says why a call never ran: %s",
    (reason) => {
      const stream = reduceTurnEvents(EMPTY_STREAM, {
        events: [
          { type: "tool_call", tool_use_id: "t", name: "helix_foundry_ask" },
          {
            type: "tool_result",
            tool_use_id: "t",
            name: "helix_foundry_ask",
            is_error: true,
            not_run: reason,
          },
        ].map((e, i) => ({ seq: i + 1, eventJson: JSON.stringify(e) })),
      });
      expect(stream.blocks).toMatchObject([
        { kind: "step", step: { result: { kind: "not_run", reason } } },
      ]);
      expect(NOT_RUN_TEXT[reason]).toMatch(/mail|Gmail/);
    },
  );
});

describe("a chat that read Gmail", () => {
  it("names the day it is deleted, and only for such a chat", () => {
    expect(gmailChatEnds("2027-01-25T12:00:00Z")).toBe("25 January");
    for (const none of [undefined, null, "", "soon"])
      expect(gmailChatEnds(none)).toBeUndefined();
  });
});
