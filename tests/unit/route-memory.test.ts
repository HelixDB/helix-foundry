import { describe, expect, it } from "vitest";
import {
  arrival,
  keepSpot,
  readSpots,
  type Spot,
} from "@/web/shell/route-memory";

// What a URL change does to scroll and focus: a new page starts at the top,
// Back returns to where the page was left, the query alone moves nothing.

const to = (pathname: string, hash = "", key = "k2") => ({
  pathname,
  hash,
  key,
});

describe("arrival", () => {
  it("starts a page a link opened at the top, or at its hash", () => {
    expect(arrival({ pathname: "/data" }, to("/data/c1"), "PUSH", {})).toEqual({
      kind: "new",
      hash: "",
    });
    expect(
      arrival({ pathname: "/data" }, to("/settings", "#people"), "PUSH", {}),
    ).toEqual({ kind: "new", hash: "people" });
  });

  it("treats a redirect to another page as a new page", () => {
    expect(
      arrival({ pathname: "/ontology" }, to("/ontology/o1"), "REPLACE", {}),
    ).toEqual({ kind: "new", hash: "" });
  });

  it("leaves scroll and focus alone when only the query or hash changes", () => {
    for (const type of ["PUSH", "REPLACE", "POP"])
      expect(arrival({ pathname: "/review" }, to("/review"), type, {})).toEqual(
        { kind: "same" },
      );
  });

  it("goes back to where the entry was left, or nowhere known", () => {
    const spot: Spot = { y: 840, followed: { by: "key", value: "c1" } };
    expect(
      arrival({ pathname: "/data/c1" }, to("/data"), "POP", { k2: spot }),
    ).toEqual({ kind: "back", spot });
    expect(arrival({ pathname: "/data/c1" }, to("/data"), "POP", {})).toEqual({
      kind: "back",
      spot: null,
    });
  });
});

describe("readSpots", () => {
  it("reads what was saved", () => {
    const spots = {
      a: { y: 10 },
      b: { y: 0, followed: { by: "href", value: "/data/c1" } },
    };
    expect(readSpots(JSON.stringify(spots))).toEqual(spots);
  });

  it("drops what doesn't read as a place", () => {
    expect(readSpots(null)).toEqual({});
    expect(readSpots("not json")).toEqual({});
    expect(readSpots("[1]")).toEqual({});
    expect(
      readSpots(
        JSON.stringify({
          a: { y: -1 },
          b: { y: "10" },
          c: null,
          d: { y: 5, followed: { by: "selector", value: "#x" } },
          e: { y: 6, followed: { by: "id", value: "" } },
        }),
      ),
    ).toEqual({ d: { y: 5 }, e: { y: 6 } });
  });
});

describe("keepSpot", () => {
  it("sets an entry, newest last", () => {
    expect(keepSpot({ a: { y: 1 }, b: { y: 2 } }, "a", { y: 3 })).toEqual({
      b: { y: 2 },
      a: { y: 3 },
    });
  });

  it("keeps the newest 100 entries", () => {
    let spots: Record<string, Spot> = {};
    for (let i = 0; i < 130; i++) spots = keepSpot(spots, `k${i}`, { y: i });
    const keys = Object.keys(spots);
    expect(keys).toHaveLength(100);
    expect(keys[0]).toBe("k30");
    expect(keys.at(-1)).toBe("k129");
  });
});
