import { describe, expect, it } from "vitest";
import type { CitationTarget } from "@/shared/wfe";
import {
  answerCopy,
  answeredIn,
  chipLabel,
  groupCites,
  sourceCard,
  type CitationContext,
} from "@/web/areas/ontology/ask-model";
import { questionsModel } from "@/web/areas/workspace/ai-api";

// An answer as the Founder redesign shows it (ask-model.ts): its sources as
// cards, side-by-side citations as one chip named by its first source, the
// text to copy and how long it took.

const ctx: CitationContext = {
  ontologyId: "o",
  loadId: "l",
  keyed: () => true,
  docName: (id) => (id === "d_notion" ? "Offsite plan" : "notes.md"),
  docSource: (id) =>
    id === "d_notion"
      ? { kind: "notion", app: "Team Notion", url: "https://notion.so/p" }
      : id === "d_http"
        ? { kind: "notion", app: "Team Notion", url: "http://notion.so/p" }
        : id === "d_upload"
          ? { kind: "upload", app: "General" }
          : undefined,
  table: (source) =>
    source === "src_1"
      ? {
          to: "/data/x",
          table: "customers",
          connector: "Stripe",
          kind: "stripe",
        }
      : source === "src_2"
        ? { to: "/data/y", table: "orders.csv", connector: "General" }
        : undefined,
  name: (r) => (r.id === "cus_1" ? "Globex" : r.id),
  result: () => "The query in step 4",
};

const quote = (doc_id: string): CitationTarget => ({
  quote: { doc_id, section: 0, start: 0, end: 4 },
});

describe("sourceCard", () => {
  it("names a quote by its document and the app it came from", () => {
    expect(sourceCard(quote("d_notion"), ctx)).toEqual({
      mark: { logo: "notion" },
      app: "Team Notion",
      title: "Offsite plan",
      url: "https://notion.so/p",
    });
    // Only an https page at the source is linked.
    expect(sourceCard(quote("d_http"), ctx).url).toBeUndefined();
    expect(sourceCard(quote("d_upload"), ctx)).toEqual({
      mark: { logo: "upload" },
      app: "General",
      title: "notes.md",
    });
    // Not read yet (or a context that reads none): an upload's look.
    expect(sourceCard(quote("d_other"), ctx)).toEqual({
      mark: { logo: "upload" },
      app: "Documents",
      title: "notes.md",
    });
    expect(
      sourceCard(quote("d_notion"), { ...ctx, docSource: undefined }).app,
    ).toBe("Documents");
  });
  it("names a row by its connection and table", () => {
    expect(
      sourceCard(
        { row: { source: "src_1", mapping: "m", row_key: "cus_1" } },
        ctx,
      ),
    ).toEqual({
      mark: { logo: "stripe" },
      app: "Stripe",
      title: "customers · cus_1",
    });
    expect(
      sourceCard({ row: { source: "src_2", mapping: "m", row_key: "7" } }, ctx)
        .mark,
    ).toEqual({ logo: "upload" });
    expect(
      sourceCard({ row: { source: "src_9", mapping: "m", row_key: "7" } }, ctx),
    ).toEqual({ mark: { logo: "upload" }, app: "A table", title: "Row 7" });
    expect(
      sourceCard(
        {
          row: {
            source: "foundry_enrichment",
            mapping: "enrichment_people",
            row_key: "",
          },
        },
        ctx,
      ),
    ).toEqual({
      mark: { icon: "entity" },
      app: "People enrichment",
      title: "A profile",
    });
  });
  it("names what the load holds by its type or kind", () => {
    const globex = { type: "Customer", id: "cus_1" };
    expect(sourceCard({ entity: globex }, ctx)).toEqual({
      mark: { icon: "entity" },
      app: "Customer",
      title: "Globex",
    });
    expect(
      sourceCard(
        {
          fact: {
            subject: globex,
            link: "SIGNED",
            object: { type: "Contract", id: "k" },
          },
        },
        ctx,
      ),
    ).toEqual({
      mark: { icon: "fact" },
      app: "Customer",
      title: "Customer Globex SIGNED Contract k",
    });
    expect(
      sourceCard({ derived: { pred: "flag:late", args: [globex] } }, ctx),
    ).toMatchObject({ mark: { icon: "derived" }, app: "Derived" });
    expect(
      sourceCard({ derived: { pred: "violation:must", args: [globex] } }, ctx),
    ).toMatchObject({ mark: { icon: "rule" }, app: "Rule break" });
    expect(
      sourceCard({ violation: { constraint: "must", key: "9f" } }, ctx),
    ).toEqual({ mark: { icon: "rule" }, app: "Rule break", title: "must" });
    expect(
      sourceCard(
        {
          version: {
            tx: "t",
            at: "2026-10-03T09:14:07Z",
            of: { record: { constraint: "must", key: "9f" } },
          },
        },
        ctx,
      ),
    ).toMatchObject({ mark: { icon: "history" }, app: "History" });
    expect(sourceCard({ result: { evidence_id: "e4" } }, ctx)).toEqual({
      mark: { icon: "result" },
      app: "Query result",
      title: "The query in step 4",
    });
  });
});

describe("groupCites", () => {
  it("joins citations side by side into one run, each once", () => {
    expect(
      groupCites([
        { cite: 1 },
        { text: "Globex" },
        { cite: 2 },
        { cite: 3 },
        { cite: 2 },
        { text: "." },
        { cite: 1 },
      ]),
    ).toEqual([
      { cites: [1] },
      { text: "Globex" },
      { cites: [2, 3] },
      { text: "." },
      { cites: [1] },
    ]);
    expect(groupCites([])).toEqual([]);
  });
});

describe("chipLabel", () => {
  it("names a chip by its first source, and counts the rest", () => {
    expect(chipLabel([{ app: "Notion" }])).toBe("Notion");
    expect(chipLabel([{ app: "Notion" }, { app: "Slack" }, { app: "X" }])).toBe(
      "Notion +2",
    );
    expect(chipLabel([])).toBe("Source");
  });
});

describe("answerCopy", () => {
  it("copies paragraphs and lists without their chips", () => {
    expect(
      answerCopy([
        {
          at: 0,
          kind: "para",
          parts: [
            { text: "Globex" },
            { cite: 1 },
            { text: "signed" },
            { text: "." },
          ],
        },
        {
          at: 2,
          kind: "list",
          items: [[{ text: "One" }, { cite: 2 }], [{ text: "Two" }]],
        },
      ]),
    ).toBe("Globex signed.\n\n- One\n- Two");
    expect(answerCopy([])).toBe("");
  });
});

describe("answeredIn", () => {
  const at = (ms: number) =>
    new Date(Date.UTC(2026, 9, 30, 10) + ms).toISOString();
  it("says seconds with one decimal under a minute", () => {
    expect(answeredIn(at(0), at(3_420))).toBe("3.4s");
    expect(answeredIn(at(0), at(0))).toBe("0.1s");
    expect(answeredIn(at(0), at(59_940))).toBe("59.9s");
  });
  it("says a minute or more as workedFor does", () => {
    expect(answeredIn(at(0), at(59_960))).toBe("1m");
    expect(answeredIn(at(0), at(65_000))).toBe("1m 5s");
  });
  it("is empty while a time is unknown, unreadable or out of order", () => {
    expect(answeredIn(at(0), null)).toBe("");
    expect(answeredIn(undefined, at(0))).toBe("");
    expect(answeredIn("not a time", at(0))).toBe("");
    expect(answeredIn(at(5), at(0))).toBe("");
  });
});

describe("questionsModel", () => {
  it("reads the setting's ask model, else the default's", () => {
    expect(
      questionsModel({
        active: { id: "c", models: { ask: { name: "gpt-5" } } },
        default: { models: { ask: { name: "claude" } } },
      }),
    ).toBe("gpt-5");
    expect(
      questionsModel({ default: { models: { ask: { name: "claude" } } } }),
    ).toBe("claude");
    expect(questionsModel({ active: { id: "c" } })).toBeUndefined();
    expect(
      questionsModel({ default: { models: { ask: { name: "" } } } }),
    ).toBeUndefined();
    expect(questionsModel({})).toBeUndefined();
  });
});
