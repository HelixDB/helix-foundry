import { createElement } from "react";
import { renderToStaticMarkup } from "react-dom/server";
import { describe, expect, it } from "vitest";
import {
  DataFeed,
  feedRows,
  type FeedItem,
} from "@/web/areas/ontology/ontology-scene";

// A job's feed lists a group whole up to 20 rows, and names how many more a
// larger one holds: a load of an install's may read thousands of documents.

const document = (i: number, status: FeedItem["status"]): FeedItem => ({
  id: `d${i}`,
  name: `d${i}.md`,
  source: "documents",
  group: "Documents",
  status,
});
const documents = (n: number, status: FeedItem["status"] = "ready") =>
  Array.from({ length: n }, (_, i) => document(i, status));

describe("feedRows", () => {
  it("shows a group of up to 20 whole, in its order", () => {
    const items = [...documents(19), document(19, "loading")];
    expect(feedRows(items)).toEqual({ shown: items, more: 0 });
    expect(feedRows([])).toEqual({ shown: [], more: 0 });
  });

  it("shows a larger one's 20 that say most: being read, not read, waiting", () => {
    const items = [
      ...documents(30),
      document(30, "ended"),
      document(31, "pending"),
      document(32, "unread"),
      document(33, "loading"),
    ];
    const { shown, more } = feedRows(items);
    expect(more).toBe(14);
    expect(shown.map((d) => d.id).slice(0, 5)).toEqual([
      "d33",
      "d32",
      "d31",
      "d0",
      "d1",
    ]);
    expect(shown).toHaveLength(20);
  });
});

describe("DataFeed", () => {
  const html = renderToStaticMarkup(
    createElement(DataFeed, {
      items: documents(1520, "pending"),
      steps: [],
      unit: { one: "document", many: "documents" },
    }),
  );

  it("counts every document and lists 20", () => {
    expect(html.match(/class="feed-item-name" title/g)).toHaveLength(20);
    expect(html).toContain("0 of 1520 documents");
    expect(html).toContain("and 1,500 more");
  });
});
