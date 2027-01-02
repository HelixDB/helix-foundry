import { describe, expect, it } from "vitest";

import { restDefinition } from "../../mock/routes/data-sources";

const definition = (
  body: unknown,
  pagination: object,
  root: object = {},
  top: object = {},
) =>
  restDefinition(
    JSON.stringify({
      url: "https://analytics.example",
      auth: "bearer",
      root: {
        name: "t",
        path: "/t",
        method: "REPORT_POST",
        key: ["id"],
        total_rows: "total",
        body,
        pagination,
        ...root,
      },
      ...top,
    }),
  );

describe("pagination.offset_body_path in the mock", () => {
  const at = { offset_body_path: "page.offset" };
  const path = (offset_body_path: unknown) =>
    definition({}, { offset_body_path });

  it("takes a path through objects, made where missing", () => {
    for (const ok of [
      "page.offset",
      "constructor.toString",
      "a.".repeat(15) + "a",
    ])
      expect(path(ok)).toBeTypeOf("object");
  });

  it("refuses a path that is not text", () => {
    for (const value of [0, false, 1, true, [], {}])
      expect(path(value)).toContain("offset_body_path must be text");
  });

  it("refuses a path beyond the limits or out of the objects", () => {
    for (const value of [
      "page..offset",
      "a.".repeat(16) + "a",
      "a".repeat(256),
    ])
      expect(path(value)).toContain("only objects");
    for (const page of [null, "x", [], { offset: 0 }])
      expect(definition({ page }, at)).toContain("only objects");
    expect(definition({}, at, { method: "GET" })).toContain("only objects");
  });

  it("refuses both offset settings", () => {
    expect(definition({}, { ...at, offset_param: "offset" })).toContain(
      "one of offset_param and offset_body_path",
    );
  });

  it("needs total_rows and no other pagination mode", () => {
    const incomplete = "one complete REST pagination mode";
    expect(definition({}, at, { total_rows: undefined })).toContain(incomplete);
    expect(definition({}, at, { cursor_param: "c" })).toContain(incomplete);
    for (const other of [
      { page_param: "p" },
      { page_path: "p" },
      { total_pages: "p" },
      { cursor_params: { c: "c" } },
      { has_more: "more" },
      { allow_boundary_overlap: true },
      { next_link: "next" },
    ])
      expect(definition({}, { ...at, ...other })).toContain(incomplete);
  });

  it("refuses a root that asks from {from} alone", () => {
    const window = { days: 30, column: "id", backfill_from: "2024-01-01" };
    expect(definition({ since: "{from}" }, at, {}, { window })).toContain(
      "needs cursor or next_link pagination",
    );
  });
});
