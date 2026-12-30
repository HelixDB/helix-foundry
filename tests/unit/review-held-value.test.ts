import { createHash } from "node:crypto";
import { describe, expect, it } from "vitest";
import type { FoundryReviewDecision } from "@/shared/wfe";
import { parseLoadReviews, type EntityRow } from "@/web/areas/explore/model";
import { advise, effectOf } from "@/web/areas/reviews/advice";
import { choicesOf, layoutChoices } from "@/web/areas/reviews/choices";
import {
  heldValueHash,
  matchesReview,
  rejectionOf,
  savedChoice,
  settleable,
  toSettle,
  typedValue,
  unrejected,
} from "@/web/areas/reviews/model";
import { NO_ADVICE } from "@/web/areas/reviews/suggestion";
import { ctxOf, heldValueCard, valueCard } from "./__fixtures__/review-cards";

// A property value the checker wasn't sure of (attribute_low_confidence): a
// person approves the value read or enters another, both a prop decision of
// its entity's property.

const KEY = "ab".repeat(32);
const review = {
  review_key: "r1",
  reason: "attribute_low_confidence",
  type: "Contract",
  entity_key: "msa",
  prop: "term_months",
  value: 36,
  claim_key: KEY,
  claim: JSON.stringify({ about: ["msa"], prop: "term_months", value: 36 }),
  doc_id: "doc_a",
  section: 1,
  start: 4,
  end: 40,
  quote: "The Agreement runs for about 36 months.",
  confidence: 0.55,
};
const contract = (props: Record<string, unknown> = {}): EntityRow =>
  ({
    dbId: 1,
    id: "e1",
    type: "Contract",
    name: "MSA",
    identity: { type: "Contract", name: "msa" },
    props,
  }) as EntityRow;

describe("a held value's settle", () => {
  it("is a prop decision of the value read, at its place", () => {
    expect(settleable(review, [contract()]).settle).toEqual({
      kind: "prop",
      reviewId: "r1",
      type: "Contract",
      entityKey: "msa",
      prop: "term_months",
      held: {
        entity: contract(),
        claimKey: KEY,
        hash: heldValueHash("Contract", "msa", "term_months", KEY),
      },
      values: [
        {
          value: { integer: "36" },
          documentId: "doc_a",
          quote: review.quote,
          section: 1,
          start: 4,
          end: 40,
        },
      ],
    });
  });
  it("says the value the property holds already", () => {
    expect(
      settleable(review, [contract({ term_months: 24 })]).settle,
    ).toMatchObject({ kind: "prop", held: {}, table: 24 });
  });
  it("reads each kind of value, an integer past 2^53 to the digit", () => {
    const of = (value: unknown, claim = JSON.stringify({ value })) => {
      const s = settleable({ ...review, value, claim }, [contract()]).settle;
      return s?.kind === "prop" ? s.values[0]!.value : s;
    };
    expect(of("GBP")).toEqual({ text: "GBP" });
    expect(of(false)).toEqual({ boolean: false });
    expect(of(1.5)).toEqual({ number: 1.5 });
    expect(of(9007199254740992, '{"value":9007199254740993}')).toEqual({
      integer: "9007199254740993",
    });
    // Rounded, and nothing says its digits: never approved as another number.
    expect(of(9007199254740992, "not json")).toEqual({ kind: "stale" });
    // The claim's value only says the digits of the value held.
    expect(of(36, '{"value":37}')).toEqual({ integer: "36" });
  });
  it("is stale when the review doesn't say whose value it is", () => {
    for (const broken of [
      { type: "" },
      { entity_key: undefined },
      { prop: "" },
      { claim_key: null },
      { doc_id: "" },
      { value: null },
      { value: ["36"] },
      { start: undefined },
      { start: 40 },
      { review_key: "" },
    ])
      expect(
        settleable({ ...review, ...broken }, [contract()]).settle,
        JSON.stringify(broken),
      ).toEqual({ kind: "stale" });
    expect(settleable(review, []).settle).toEqual({ kind: "stale" });
  });
  it("is read with the reviews of a load", () => {
    const [r] = parseLoadReviews({
      reviews: [{ $id: 2, ...review, entity_key: "ck1" }],
      review_concerns: [{ $from: 2, $to: 21 }],
      concerned: [{ $id: 21, $label: "Contract", entity_key: "ck1" }],
    });
    expect(r!.settle).toMatchObject({
      kind: "prop",
      held: { entity: { id: expect.any(String) as string } },
    });
  });
});

describe("a held value's card", () => {
  it("offers to approve the value read, or reject it", () => {
    const { review } = heldValueCard({ text: "GBP" });
    const choices = choicesOf(review, (c) => c.key);
    expect(layoutChoices(choices).rest.map((r) => r.key)).toEqual(["1", "X"]);
    expect(choices).toEqual([
      {
        id: "approve",
        label: "Approve",
        done: "Approved",
        decision: { prop: { text: "GBP" } },
        kind: "approve",
      },
      {
        id: "reject",
        label: "Reject",
        done: "Rejected",
        decision: {
          reject: {
            statementHash: heldValueHash("Customer", "c1", "currency", KEY),
          },
        },
        kind: "reject",
      },
    ]);
  });
  it("gets no suggestion, and says why", () => {
    const advice = advise(heldValueCard({ text: "GBP" }), ctxOf({}));
    expect(advice).toEqual({ kind: "none", why: "held_value" });
    expect(NO_ADVICE.held_value).toMatch(/^Needs you: /);
    expect(
      advise(heldValueCard({ text: "GBP" }, { table: "USD" }), ctxOf({})),
    ).toEqual({ kind: "none", why: "fyi" });
  });
  it("sends a value to the load at once", () => {
    expect(
      effectOf(
        heldValueCard({ text: "GBP" }),
        { prop: { text: "EUR" } },
        0,
        () => false,
      ),
    ).toEqual({ kind: "value_now" });
  });
});

describe("a held value's rejection", () => {
  const held = heldValueCard({ text: "GBP" }).review;
  const rejection = (over: object = {}) =>
    ({
      id: "d2",
      kind: "reject",
      type: "",
      docId: "doc-1",
      claimKey: KEY,
      claimSection: 2,
      claimStart: 0,
      claimEnd: 5,
      statementHash: heldValueHash("Customer", "c1", "currency", KEY),
      decidedByUserId: "u",
      ...over,
    }) as FoundryReviewDecision;
  it("hashes whose value it is, and its claim", () => {
    // The backend's (reviewcards.HeldValueHash) and the mock's.
    expect(heldValueHash("Customer", "c1", "currency", KEY)).toBe(
      createHash("sha256")
        .update(["Customer", "c1", "currency", KEY].join("\u001f"))
        .digest("hex"),
    );
  });
  it("leaves the value out of what needs review", () => {
    const other = heldValueCard({ text: "36" }, { prop: "term" }).review,
      conflict = valueCard([{ text: "GBP" }, { text: "USD" }]).review;
    expect(unrejected([held, other, conflict], [rejection()])).toEqual([
      other,
      conflict,
    ]);
    expect(rejectionOf([rejection()], held.settle!)?.id).toBe("d2");
  });
  it("is of what it read, where it read it", () => {
    for (const over of [
      { docId: "doc-2" },
      { claimSection: 1 },
      { claimStart: 1 },
      { claimEnd: 6 },
      { statementHash: "0".repeat(64) },
      { kind: "release" },
    ])
      expect(
        unrejected([held], [rejection(over)]),
        JSON.stringify(over),
      ).toEqual([held]);
  });
  it("is found when its answer never came back", () => {
    const choice = choicesOf(held, (c) => c.key)[1]!.decision;
    expect(savedChoice([rejection()], held.settle!, choice, "u")?.id).toBe(
      "d2",
    );
    expect(savedChoice([rejection()], held.settle!, choice, "v")).toBe(
      undefined,
    );
    expect(
      savedChoice([rejection()], held.settle!, { prop: { text: "GBP" } }, "u"),
    ).toBe(undefined);
  });
  it("only saves the person's word", () => {
    expect(
      effectOf(
        heldValueCard({ text: "GBP" }),
        { reject: { statementHash: "0".repeat(64) } },
        0,
        () => false,
      ),
    ).toEqual({ kind: "saved_only" });
  });
});

describe("toSettle", () => {
  const decided = {
    id: "d1",
    kind: "prop",
    type: "Customer",
    entityKey: "c1",
    prop: "currency",
    value: { text: "EUR" },
    decidedByUserId: "u",
  } as FoundryReviewDecision;
  it("leaves out the held values of a property a decision sets", () => {
    const held = heldValueCard({ text: "GBP" }).review,
      other = heldValueCard({ text: "36" }, { prop: "term" }).review,
      conflict = valueCard([{ text: "GBP" }, { text: "USD" }]).review;
    expect(toSettle([held, other, conflict], [])).toBe(3);
    // A conflict's card stays counted, as it always was.
    expect(toSettle([held, other, conflict], [decided])).toBe(2);
    expect(matchesReview(decided, held.settle!)).toBe(true);
  });
});

describe("typedValue", () => {
  it("reads what a person types as the property's type takes it", () => {
    const cases: [string, string, unknown][] = [
      ["string", "  Net 30 ", { text: "Net 30" }],
      ["string", "   ", undefined],
      ["integer", " 036 ", { integer: "36" }],
      ["integer", "-9223372036854775808", { integer: "-9223372036854775808" }],
      ["integer", "9223372036854775808", undefined],
      ["integer", "3.5", undefined],
      ["integer", "", undefined],
      ["float", "3.5", { number: 3.5 }],
      ["float", "1e3", { number: 1000 }],
      ["float", "", undefined],
      ["float", "0x10", undefined],
      ["float", "Infinity", undefined],
      ["float", "1e999", undefined],
      ["boolean", "true", { boolean: true }],
      ["boolean", "false", { boolean: false }],
      ["boolean", "maybe", undefined],
      ["date", "2026", { text: "2026" }],
      ["date", "2026-03", { text: "2026-03" }],
      ["date", "2026-03-14", { text: "2026-03-14" }],
      ["date", "2026-02-30", undefined],
      ["date", "2026-13", undefined],
      ["date", "14 March 2026", undefined],
      ["datetime", "2026-03-14T08:30:00Z", { text: "2026-03-14T08:30:00Z" }],
      ["datetime", "2026-03-14", undefined],
      ["geometry", "x", undefined],
    ];
    for (const [type, raw, want] of cases)
      expect(typedValue(type, raw), `${type} ${raw}`).toEqual(want);
  });
});
