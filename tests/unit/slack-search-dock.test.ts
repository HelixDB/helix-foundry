import { describe, expect, it } from "vitest";
import { isSlackPermalink } from "@/shared/slack-permalink";
import {
  SLACK_SEARCH,
  slackSearchFound,
  slackSearchSummary,
  stepLabel,
  textParts,
} from "@/web/areas/agent/model";

// Founder's Slack search in the dock (src/web/areas/agent/model.ts,
// src/shared/slack-permalink.ts): a Slack message's permalink, exactly as
// the backend writes one, is the only link off the site the model's text
// makes, and a search's step shows only what the backend keeps of it (how
// many, where, the permalinks), read without trust.

const ORIGIN = "https://foundry.example";
const LINK = "https://acme.slack.com/archives/C0SALES01/p1765000000000100";

describe("a Slack permalink", () => {
  it.each([
    LINK,
    "https://acme.enterprise.slack.com/archives/D0ADA0001/p1",
    "https://a.slack.com/archives/G0DEALS01/p12345678901234567890",
    "https://acme-co.slack.com/archives/C1/p1",
  ])("is %s", (raw) => expect(isSlackPermalink(raw)).toBe(true));

  it.each([
    ["http", "http://acme.slack.com/archives/C0SALES01/p1"],
    ["another host", "https://evil.example/archives/C0SALES01/p1"],
    [
      "Slack's host under another",
      "https://acme.slack.com.evil.example/archives/C0SALES01/p1",
    ],
    ["a look-alike", "https://acme.slack.co/archives/C0SALES01/p1"],
    ["slack.com itself", "https://slack.com/archives/C0SALES01/p1"],
    ["two labels", "https://a.b.slack.com/archives/C0SALES01/p1"],
    [
      "credentials",
      "https://evil.example@acme.slack.com/archives/C0SALES01/p1",
    ],
    ["a port", "https://acme.slack.com:443/archives/C0SALES01/p1"],
    ["upper case in the host", "https://ACME.slack.com/archives/C0SALES01/p1"],
    ["a query", `${LINK}?thread_ts=1765000000.000100&cid=C0SALES01`],
    ["a fragment", `${LINK}#x`],
    ["a trailing slash", `${LINK}/`],
    ["a climb", "https://acme.slack.com/archives/C0SALES01/p1/../../x"],
    ["an escaped slash", "https://acme.slack.com/archives/C0SALES01%2Fp1"],
    ["a backslash", "https://acme.slack.com\\archives/C0SALES01/p1"],
    ["a user's id", "https://acme.slack.com/archives/U0ADA0001/p1"],
    ["a lower-case channel", "https://acme.slack.com/archives/c0sales01/p1"],
    ["no message", "https://acme.slack.com/archives/C0SALES01"],
    ["a file", "https://acme.slack.com/files/U0ADA0001/F1/x.pdf"],
    [
      "javascript",
      "javascript:alert(1)//https://acme.slack.com/archives/C1/p1",
    ],
    ["space around it", ` ${LINK}`],
    ["a newline after it", `${LINK}\n`],
    [
      "a host label too long",
      `https://${"a".repeat(64)}.slack.com/archives/C1/p1`,
    ],
    ["empty", ""],
  ])("is not %s", (_, raw) => expect(isSlackPermalink(raw)).toBe(false));
});

describe("the model's text", () => {
  it("links a permalink to Slack, keeping the punctuation after it", () => {
    expect(textParts(`It was settled here: ${LINK}.`, ORIGIN)).toEqual([
      { kind: "text", text: "It was settled here: " },
      { kind: "slack", text: LINK, href: LINK },
      { kind: "text", text: "." },
    ]);
  });

  it("links permalinks beside in-app paths", () => {
    expect(
      textParts(`${LINK} and /data/slack`, ORIGIN).map((p) => p.kind),
    ).toEqual(["slack", "text", "link"]);
  });

  it.each([
    `See ${LINK}?thread_ts=1 now`,
    "See https://acme.slack.com.evil.example/archives/C0SALES01/p1",
    "See http://acme.slack.com/archives/C0SALES01/p1",
    "See https://evil.example@acme.slack.com/archives/C0SALES01/p1",
    `[click](${LINK}x)`,
  ])("leaves %s as text", (text) => {
    const parts = textParts(text, ORIGIN);
    expect(parts.every((p) => p.kind === "text")).toBe(true);
    expect(parts.map((p) => p.text).join("")).toBe(text);
  });
});

describe("a Slack search's step", () => {
  it("reads what the backend keeps, without trust", () => {
    expect(
      slackSearchSummary({
        found: 3,
        channels: ["sales", " deals ", "", 4, "sales"],
        permalinks: [LINK, "https://evil.example/x", LINK, null],
        text: "never shown",
      }),
    ).toEqual({ found: 3, channels: ["sales", "deals"], permalinks: [LINK] });
    expect(slackSearchSummary({ found: 0 })).toEqual({
      found: 0,
      channels: [],
      permalinks: [],
    });
    expect(slackSearchSummary({ found: -2 })?.found).toBe(0);
  });

  it.each([
    undefined,
    null,
    "found 3",
    [],
    {},
    { found: "3" },
    { found: 1.5 },
    { found: Number.MAX_VALUE },
  ])("isn't %j", (output) =>
    expect(slackSearchSummary(output)).toBeUndefined(),
  );

  it("says how many and where, three channels at most by name", () => {
    expect(slackSearchFound({ found: 0, channels: [], permalinks: [] })).toBe(
      "no messages",
    );
    expect(slackSearchFound({ found: 1, channels: [], permalinks: [] })).toBe(
      "1 message",
    );
    expect(
      slackSearchFound({
        found: 5,
        channels: ["sales", "#deals", "eng", "ops", "x"],
        permalinks: [],
      }),
    ).toBe("5 messages in #sales, #deals, #eng and 2 more");
  });

  it("is labelled by its query while it runs, and by what it found once it did", () => {
    const step = {
      id: "tu_1",
      name: SLACK_SEARCH,
      input: { query: "Globex renewal" },
    };
    expect(stepLabel(step)).toBe("Searching Slack: “Globex renewal”");
    expect(
      stepLabel({
        ...step,
        result: {
          kind: "returned",
          output: { found: 2, channels: ["sales"], permalinks: [LINK] },
          truncated: false,
        },
      }),
    ).toBe("Searched Slack: 2 messages in #sales");
    // An output that isn't the summary: its query, as any step's input.
    expect(
      stepLabel({
        ...step,
        result: {
          kind: "returned",
          output: { messages: [] },
          truncated: false,
        },
      }),
    ).toBe("Searched Slack: “Globex renewal”");
    expect(
      stepLabel({ ...step, input: {}, result: { kind: "failed", error: "x" } }),
    ).toBe("Searched Slack");
  });
});
