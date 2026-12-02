import { readFileSync } from "node:fs";
import { join } from "node:path";
import { describe, expect, it } from "vitest";
import {
  attemptsOf,
  nextPlanted,
  proposedIn,
  queryCount,
  unconfirmedReasons,
} from "../stack/findings-variants";

// The recorder's choice of the planted variant to confirm from a hunt's pending list.

const crit = (...values: string[]) =>
  JSON.stringify({ match: [{ sector: values }] });
const v7 = (fp: string, ...values: string[]) => ({
  variant: fp,
  baseRev: 1,
  criteriaJson: crit("devtools", ...values),
});
const v6 = (fp: string) => ({
  variant: fp,
  baseRev: 1,
  criteriaJson: JSON.stringify({ alts: [{ via: "founded" }] }),
});

describe("nextPlanted", () => {
  // the VC model recording that died: the hunter kept two synonym suggestions, one wider than the other, over two passes
  it("names one suggestion for a planted change, not each that carries it", () => {
    const pending = [
      v7("a", "Developer Tools"),
      v7("b", "developer tools", "Developer Tools"),
    ];
    expect(nextPlanted(pending, crit("devtools"), [])).toEqual({
      id: "V7",
      variant: pending[0],
    });
  });
  it("takes the variants in the order the hunter proposed them", () => {
    const pending = [v6("p"), v7("a", "Developer Tools")];
    expect(nextPlanted(pending, crit("devtools"), [])).toEqual({
      id: "V6",
      variant: pending[0],
    });
    expect(nextPlanted(pending, crit("devtools"), ["V6"])).toEqual({
      id: "V7",
      variant: pending[1],
    });
  });
  it("takes the others once their change is not in the criteria and the first is confirmed", () => {
    const pending = [v7("a", "Developer Tools"), v6("p")];
    expect(nextPlanted(pending, crit("devtools"), ["V7"])?.id).toBe("V6");
  });
  it("does not take a change the criteria hold: the suggestions of a confirmed revision carry it", () => {
    const now = crit("devtools", "Developer Tools");
    const pending = [v7("a", "Developer Tools"), v6("p")];
    expect(nextPlanted(pending, now, [])).toEqual({
      id: "V6",
      variant: pending[1],
    });
    expect(nextPlanted([v7("a", "Developer Tools")], now, [])).toBeUndefined();
  });
  it("answers nothing for no suggestion or for suggestions of no planted change", () => {
    expect(nextPlanted([], crit("devtools"), [])).toBeUndefined();
    expect(
      nextPlanted(
        [{ variant: "x", baseRev: 1, criteriaJson: crit("devtools", "ai") }],
        crit("devtools"),
        [],
      ),
    ).toBeUndefined();
  });
});

describe("nextPlanted with a variant to confirm first", () => {
  it("takes the named variant before the one the hunter proposed first", () => {
    const pending = [v7("a", "Developer Tools"), v6("p")];
    expect(nextPlanted(pending, crit("devtools"), [], "V6")?.id).toBe("V6");
    expect(nextPlanted(pending, crit("devtools"), [], "V7")?.id).toBe("V7");
    expect(nextPlanted(pending, crit("devtools"), [])?.id).toBe("V7");
  });
  it("tries the others in proposal order once one is decided", () => {
    const pending = [v7("a", "Developer Tools"), v6("p")];
    expect(nextPlanted(pending, crit("devtools"), ["V6"], "V6")?.id).toBe("V7");
  });
  it("falls back to proposal order when the named one is not pending", () => {
    const pending = [v7("a", "Developer Tools")];
    expect(nextPlanted(pending, crit("devtools"), [], "V6")?.id).toBe("V7");
  });
});

describe("the criteria's query count", () => {
  const hunt = readFileSync(
    join(__dirname, "..", "findings", "vc", "hunt.json"),
    "utf8",
  );
  it("is the 13 queries the fund's confirmed hunt holds", () => {
    expect(queryCount(hunt)).toBe(13);
  });
});

describe("proposedIn", () => {
  it("names the planted changes a list carries that its criteria lack", () => {
    const pending = [v7("a", "Developer Tools"), v6("p")];
    expect(proposedIn(pending, crit("devtools"))).toEqual(["V7", "V6"]);
    expect(proposedIn(pending, crit("devtools", "Developer Tools"))).toEqual([
      "V6",
    ]);
  });
});

describe("attemptsOf", () => {
  const rows = [
    JSON.stringify({ id: "x", last_hunt: { hunter: { attempts: [] } } }),
    JSON.stringify({
      id: "g",
      last_hunt: {
        hunter: {
          attempts: [
            { kind: "add_alternative", outcome: "bad_delta" },
            { kind: "add_values", outcome: "kept", new: 2 },
          ],
        },
      },
    }),
  ].join("\n");
  it("reads the kind and the closed outcome of the goal's stored attempts, nothing else", () => {
    expect(attemptsOf(rows, "g")).toEqual([
      { kind: "add_alternative", outcome: "bad_delta" },
      { kind: "add_values", outcome: "kept" },
    ]);
  });
  it("is empty for a goal with no hunter row or an unknown goal", () => {
    expect(attemptsOf('{"id":"g","last_hunt":null}', "g")).toEqual([]);
    expect(attemptsOf(rows, "nope")).toEqual([]);
  });
});

// The VC fund's criteria hold 13 queries: V7 adds 1 (14), V6 3 (16), both 17 over the plan's 16.
describe("unconfirmedReasons", () => {
  const base = JSON.stringify({
    match: [{ any: Array.from({ length: 14 }, () => ({})) }],
  });
  const seen = (over: Partial<Parameters<typeof unconfirmedReasons>[1]>) => ({
    everProposed: [],
    pending: [],
    criteriaJson: base,
    attempts: [],
    refusedConfirm: {},
    ...over,
  });
  it("says a change nothing carried was not proposed", () => {
    expect(
      unconfirmedReasons(["V7"], seen({ criteriaJson: crit("devtools") })),
    ).toEqual({ V6: "not_proposed" });
  });
  it("says a change the criteria had no room for was refused for room: the hunter's attempt or the confirm call", () => {
    for (const outcome of ["bad_delta", "check"])
      expect(
        unconfirmedReasons(
          ["V7"],
          seen({ attempts: [{ kind: "add_alternative", outcome }] }),
        ),
      ).toEqual({ V6: "refused_for_room" });
    expect(
      unconfirmedReasons(
        ["V7"],
        seen({ refusedConfirm: { V6: { status: 400, queries: 14 } } }),
      ),
    ).toEqual({ V6: "refused_for_room" });
  });
  // the hunter's `no_room` is its three places for variants, not the criteria's 16 queries
  it("does not call the hunter's full variant places the criteria's room", () => {
    for (const criteriaJson of [base, crit("devtools")])
      expect(
        unconfirmedReasons(
          ["V7"],
          seen({
            criteriaJson,
            attempts: [{ kind: "add_alternative", outcome: "no_room" }],
          }),
        ),
      ).toEqual({ V6: "refused" });
  });
  it("says a confirm refused while the criteria had room was refused, whatever room is left at the end", () => {
    expect(
      unconfirmedReasons(
        ["V7"],
        seen({ refusedConfirm: { V6: { status: 400, queries: 13 } } }),
      ),
    ).toEqual({ V6: "refused" });
  });
  it("says a change proposed earlier that the criteria have no room for was refused for room", () => {
    expect(unconfirmedReasons(["V7"], seen({ everProposed: ["V6"] }))).toEqual({
      V6: "refused_for_room",
    });
  });
  it("does not blame the room when there is room", () => {
    expect(
      unconfirmedReasons(
        ["V7"],
        seen({
          criteriaJson: crit("devtools"),
          attempts: [
            { kind: "add_alternative", outcome: "bad_delta" },
            { kind: "add_alternative", outcome: "check" },
          ],
        }),
      ),
    ).toEqual({ V6: "refused" });
  });
  it("says a variant still pending, or whose confirm failed otherwise, is pending", () => {
    expect(
      unconfirmedReasons(
        [],
        seen({
          criteriaJson: crit("devtools"),
          pending: [v7("a", "Developer Tools"), v6("p")],
        }),
      ),
    ).toEqual({ V7: "pending", V6: "pending" });
    expect(
      unconfirmedReasons(
        ["V7"],
        seen({
          criteriaJson: crit("devtools"),
          refusedConfirm: { V6: { status: 409, queries: 14 } },
        }),
      ),
    ).toEqual({ V6: "pending" });
  });
  it("names nothing when both are confirmed", () => {
    expect(unconfirmedReasons(["V7", "V6"], seen({}))).toEqual({});
  });
});
