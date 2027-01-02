import { describe, expect, it } from "vitest";

import { restDefinition } from "../../mock/routes/data-sources";

const definition = (body: unknown, pagination: object) =>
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
      },
    }),
  );

describe("pagination.offset_body_path in the mock", () => {
  const at = { offset_body_path: "page.offset" };

  it("takes a path through objects, made where missing", () => {
    expect(definition({}, at)).toBeTypeOf("object");
  });

  it("refuses both places and a path that leaves the objects", () => {
    expect(definition({}, { ...at, offset_param: "offset" })).toContain(
      "one of offset_param and offset_body_path",
    );
    for (const page of [null, "x", [], { offset: 0 }])
      expect(definition({ page }, at)).toContain("only objects");
  });
});
