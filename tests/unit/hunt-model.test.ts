import { readFileSync } from "node:fs";
import { describe, expect, it } from "vitest";
import { ApiError } from "../../src/web/api";
import {
  parseCriteria,
  type Criteria,
} from "../../src/web/areas/decisions/hunt-criteria";
import {
  CAVEAT_TEXT,
  CANNOT_TEXT,
  confirmable,
  countLine,
  countsByName,
  dataCaveat,
  draftReview,
  errorReason,
  huntSubject,
  lastHuntLines,
  nounOf,
  refineOffered,
  refusal,
  variantCurrent,
  variantTitle,
  variantWhy,
} from "../../src/web/areas/decisions/hunt-model";
import type {
  CriterionCount,
  DismissReason,
} from "../../src/web/areas/decisions/model";

const raw = readFileSync("tests/findings/vc/hunt.json", "utf8");
const vc = (): Criteria => {
  const r = parseCriteria(raw);
  if (!r.ok) throw new Error(r.error);
  return r.value;
};
const count = (
  name: string,
  n: number,
  unfilled = false,
  unread = false,
): CriterionCount => ({ name, count: n, unfilled, unread, samples: [] });
const everyCount = (n = 5) =>
  [
    "thesis_sector",
    "seed_eu",
    "passed_deal",
    "no_investment",
    "later_round",
    "crm_record",
    "no_decision",
    "no_recent_activity",
    "later_round_known",
  ].map((x) => count(x, n));
const err = (status: number, reason?: string, message = "m") =>
  new ApiError(message, status, 0, reason ? [{ reason }] : undefined);

describe("refusals", () => {
  it("reads the reason of an ErrorInfo", () => {
    expect(errorReason(err(400, "FOUNDRY_GOAL_LIMIT"))).toBe(
      "FOUNDRY_GOAL_LIMIT",
    );
    expect(
      errorReason(
        new ApiError("x", 400, 0, [null, 3, { reason: 4 }, { reason: "R" }]),
      ),
    ).toBe("R");
    expect(errorReason(new ApiError("x", 400))).toBeUndefined();
    expect(errorReason(new Error("x"))).toBeUndefined();
  });
  it("says each limit, the budget and the missing AI in words", () => {
    expect(refusal(err(400, "FOUNDRY_GOAL_LIMIT"), "save")).toMatchObject({
      kind: "limit",
    });
    expect(refusal(err(400, "FOUNDRY_FINDINGS_BUDGET"), "draft")).toMatchObject(
      { kind: "budget" },
    );
    expect(refusal(err(400, "FOUNDRY_FINDINGS_OFF"), "draft")).toMatchObject({
      kind: "off",
    });
    for (const r of [
      "FOUNDRY_FINDINGS_AI_OFF",
      "FOUNDRY_FINDINGS_AI_EXCLUDED",
      "FOUNDRY_AI_NOT_CONFIGURED",
      "FOUNDRY_PRO_REQUIRED",
    ])
      expect(refusal(err(400, r), "draft")).toMatchObject({ kind: "ai" });
    expect(
      refusal(err(400, "FOUNDRY_FINDINGS_DRAFT_TOO_LARGE"), "draft"),
    ).toMatchObject({ kind: "check" });
  });
  it("says the draft and Hunt now limits apart, and Check's refusal as it came", () => {
    expect(refusal(err(429), "draft").text).toMatch(/5 an hour.*20 a day/);
    expect(refusal(err(429), "hunt_now").text).toMatch(/last day/);
    expect(refusal(err(409), "save")).toMatchObject({ kind: "moved" });
    expect(
      refusal(
        err(400, undefined, "the criteria don't fit the ontology: x"),
        "save",
      ),
    ).toEqual({
      kind: "check",
      text: "the criteria don't fit the ontology: x",
    });
    expect(refusal(err(400, undefined, ""), "save").kind).toBe("other");
    expect(refusal(new TypeError("offline"), "other").kind).toBe("other");
    expect(refusal("nope", "other").kind).toBe("other");
  });
});

describe("a hunt's subject", () => {
  it("is the type its criteria look for, or a stand-in where they aren't shown or don't read", () => {
    expect(huntSubject(raw)).toBe("Company");
    expect(huntSubject(undefined)).toBe("subject");
    expect(huntSubject("{}")).toBe("subject");
  });
});

describe("counts and the data caveat", () => {
  it("counts in words, and says what has none", () => {
    expect(countLine(undefined, nounOf("Company"))).toBe("");
    expect(countLine(count("a", 1), nounOf("Company"))).toBe("1 company");
    expect(countLine(count("a", 1200), nounOf("Company"))).toBe(
      "1,200 companies",
    );
    expect(countLine(count("a", 0, true), nounOf("Company"))).toBe(
      "No source fills this yet",
    );
    expect(countLine(count("a", 0, false, true), nounOf("Company"))).toBe(
      "Count unknown",
    );
    expect(countsByName([count("a", 1)]).get("a")?.count).toBe(1);
  });
  it("makes nouns of type names", () => {
    expect(nounOf("Company")).toEqual(["company", "companies"]);
    expect(nounOf("Deal")).toEqual(["deal", "deals"]);
    expect(nounOf("FundingRound")).toEqual(["funding round", "funding rounds"]);
    expect(nounOf("Address")).toEqual(["address", "addresses"]);
    expect(nounOf("Key")).toEqual(["key", "keys"]);
  });
  it("names the caveat of a hunt with no later-success data", () => {
    expect(dataCaveat(undefined, [], "no_success_data")).toBe(
      "no_success_data",
    );
    expect(dataCaveat(undefined, [], "no_decision_data")).toBeUndefined();
    expect(dataCaveat(undefined, [])).toBeUndefined();
    expect(dataCaveat(vc(), everyCount())).toBeUndefined();
    expect(
      dataCaveat(
        vc(),
        everyCount().map((c) =>
          c.name === "later_round" ? count(c.name, 0) : c,
        ),
      ),
    ).toBe("success_empty");
    expect(
      dataCaveat(
        vc(),
        everyCount().map((c) =>
          c.name === "later_round_known" ? count(c.name, 3, true) : c,
        ),
      ),
    ).toBe("success_empty");
    expect(
      dataCaveat(
        vc(),
        everyCount().map((c) =>
          c.name === "later_round" ? count(c.name, 0, false, true) : c,
        ),
      ),
    ).toBeUndefined();
    expect(dataCaveat(vc(), [])).toBeUndefined();
    const noSuccess = vc();
    noSuccess.alternatives.forEach((a) => (a.success = null));
    expect(dataCaveat(noSuccess, everyCount())).toBe("not_pursued");
    for (const t of Object.values(CAVEAT_TEXT))
      expect(t).toMatch(/Not pursued|not pursued/);
    expect(CANNOT_TEXT.no_subject_type).toBeTruthy();
  });
});

describe("a draft for review", () => {
  it("is a refusal with the caveat that says why", () => {
    expect(
      draftReview({ kind: "cannot", why: "no_success_data" }),
    ).toMatchObject({
      kind: "cannot",
      caveat: "no_success_data",
      text: CANNOT_TEXT.no_success_data,
    });
    expect(
      draftReview({ kind: "cannot", why: "no_subject_type" }),
    ).toMatchObject({ caveat: undefined });
  });
  it("parses its criteria and reads its counts", () => {
    const d = draftReview({
      kind: "draft",
      criteriaJson: raw,
      words: [],
      counts: everyCount(),
      warnings: ["w"],
      usdMicros: 0,
    });
    expect(d.kind === "draft" && d.criteria.ok && d.warnings).toEqual(["w"]);
    expect(d.kind === "draft" && d.caveat).toBeUndefined();
    const bad = draftReview({
      kind: "draft",
      criteriaJson: "{}",
      words: [],
      counts: [],
      warnings: [],
      usdMicros: 0,
    });
    expect(bad.kind === "draft" && bad.criteria.ok).toBe(false);
  });
  it("is confirmed only when it reads, every criterion counted, every match returning someone", () => {
    const c = parseCriteria(raw);
    const counts = (cs: CriterionCount[]) => countsByName(cs);
    expect(confirmable(c, undefined, counts(everyCount()))).toBe(true);
    expect(
      confirmable(
        c,
        undefined,
        counts(
          everyCount().map((x) =>
            x.name === "later_round" ? count(x.name, 0) : x,
          ),
        ),
      ),
    ).toBe(true);
    expect(
      confirmable(
        c,
        undefined,
        counts(
          everyCount().map((x) =>
            x.name === "seed_eu" ? count(x.name, 0) : x,
          ),
        ),
      ),
    ).toBe(false);
    expect(
      confirmable(
        c,
        undefined,
        counts(
          everyCount().map((x) =>
            x.name === "seed_eu" ? count(x.name, 4, true) : x,
          ),
        ),
      ),
    ).toBe(false);
    expect(
      confirmable(
        c,
        undefined,
        counts(
          everyCount().map((x) =>
            x.name === "seed_eu" ? count(x.name, 0, false, true) : x,
          ),
        ),
      ),
    ).toBe(true);
    expect(confirmable(c, undefined, counts(everyCount().slice(1)))).toBe(
      false,
    );
    expect(
      confirmable(c, { kind: "check", text: "x" }, counts(everyCount())),
    ).toBe(false);
    expect(
      confirmable(c, { kind: "other", text: "x" }, counts(everyCount())),
    ).toBe(true);
    expect(
      confirmable({ ok: false, error: "x" }, undefined, counts(everyCount())),
    ).toBe(false);
  });
});

describe("the last hunt and variants", () => {
  const co = nounOf("Company");
  it("says the outcome, how far it reached and the success coverage", () => {
    expect(lastHuntLines(undefined, co)).toEqual(["Not hunted yet"]);
    expect(
      lastHuntLines(
        { outcome: "ran", reached: 120, of: 400, successCoverage: 0.4 },
        co,
      ),
    ).toEqual([
      "Ran",
      "Reached 120 of 400",
      "Success data covers 40% of the companies that matched and were passed on",
    ]);
    expect(
      lastHuntLines({ outcome: "unchanged", reached: 400, of: 400 }, co),
    ).toEqual([
      "Nothing had changed, so nothing was re-run",
      "Reached all 400",
    ]);
    expect(lastHuntLines({ outcome: "no_ai" }, co)).toEqual([
      "Ran the criteria; the AI hunter was off",
    ]);
    expect(lastHuntLines({ outcome: "budget" }, co)[0]).toMatch(/budget/);
    expect(lastHuntLines({ outcome: "paused", reached: 1 }, co)).toEqual([
      expect.stringMatching(/Paused/),
    ]);
  });
  it("titles a variant and only confirms it on the criteria it was proposed on", () => {
    const co = nounOf("Company");
    expect(variantTitle({ why: "widen", newSubjects: 7 }, co)).toBe(
      "Suggested: +7 companies",
    );
    expect(variantTitle({ why: "synonym", newSubjects: 1 }, co)).toBe(
      "Suggested: +1 company",
    );
    expect(variantTitle({ why: "narrow", newSubjects: 0 }, co)).toBe(
      "Suggested: a narrower search",
    );
    expect(
      ["widen", "narrow", "path", "synonym"].map((why) =>
        variantWhy({ why } as never),
      ),
    ).toEqual(["Widen", "Narrow", "New path", "Another name"]);
    expect(variantCurrent({ baseRev: 3 }, { rev: 3 })).toBe(true);
    expect(variantCurrent({ baseRev: 2 }, { rev: 3 })).toBe(false);
  });
  it("offers Refine criteria after 10 dismissals, half of them not a fit", () => {
    const some = (n: number, fit: number): DismissReason[] => [
      ...Array(fit).fill("not_a_fit"),
      ...Array(n - fit).fill("wrong_match"),
    ];
    expect(refineOffered(some(9, 9))).toBe(false);
    expect(refineOffered(some(10, 4))).toBe(false);
    expect(refineOffered(some(10, 5))).toBe(true);
    expect(refineOffered(some(12, 12))).toBe(true);
  });
});
