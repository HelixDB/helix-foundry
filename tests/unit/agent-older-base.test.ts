import { describe, expect, it } from "vitest";
import type { OntologyVersion } from "@/shared/wfe";
import {
  generateOnNewest,
  olderBase,
  olderBaseCandidates,
  olderBaseText,
  parseCard,
  type AgentCard,
} from "@/web/areas/agent/model";

// A generate card whose draft builds on a version older than the newest it
// could build on says so, and asks before it runs (cards.tsx): olderBase reads
// the ontology's versions as listed now against the card's base and the
// newest version its display knew of (GenerateDisplay.newest).

const ONT = { id: "ont1", name: "Sales graph" };
const card = (display: object) =>
  parseCard(
    "generate_ontology",
    JSON.stringify({
      ontology: ONT,
      goal: "Add shipments",
      connectors_read: "chosen",
      connectors: [{ id: "c2", name: "Stripe", kind: "stripe" }],
      document_sets: [{ id: "set1", name: "General" }],
      ...display,
    }),
  ) as AgentCard;

const draft = (id: string, version: number, extra: object = {}) =>
  ({
    id,
    version,
    format: "ONTOLOGY_FORMAT_AGENT_BUNDLE",
    definition: { status: "done", draft: { items: {} } },
    ...extra,
  }) as OntologyVersion;
const listed = (v: OntologyVersion): OntologyVersion => ({
  ...v,
  definition: null,
});
const reads = (...vs: OntologyVersion[]) => new Map(vs.map((v) => [v.id, v]));

const V2 = { id: "ver2", number: 2 },
  V3 = { id: "ver3", number: 3 };

describe("olderBase", () => {
  it("is nothing while the draft builds on the newest version", () => {
    const c = card({ base: V3, current: V3 });
    const v3 = draft("ver3", 3, { isCurrent: true });
    expect(olderBase(c, [listed(v3)], reads(v3))).toBeUndefined();
    expect(olderBaseCandidates(c, [listed(v3)])).toEqual([]);
  });

  it("names a newer finished draft that appeared after the card, and whether it is current", () => {
    const c = card({ base: V2, current: V2 });
    const v2 = draft("ver2", 2),
      v3 = draft("ver3", 3, { isCurrent: true });
    const all = [listed(v3), listed(v2)];
    expect(olderBaseCandidates(c, all)).toEqual(["ver3"]);
    expect(olderBase(c, all, reads(v2, v3))).toEqual({
      base: V2,
      newest: { id: "ver3", number: 3, current: true },
      since: true,
    });
    // Until it is read whole, it isn't counted.
    expect(olderBase(c, all, reads(v2))).toBeUndefined();
  });

  it("counts a newer version the card already named as known, and one newer still as since", () => {
    const c = card({
      base: { id: "ver1", number: 1 },
      current: V2,
      newest: V2,
    });
    const v1 = draft("ver1", 1),
      v2 = draft("ver2", 2, { isCurrent: true });
    expect(olderBase(c, [listed(v2), listed(v1)], reads(v1, v2))).toEqual({
      base: { id: "ver1", number: 1 },
      newest: { id: "ver2", number: 2, current: true },
      since: false,
    });
    const v4 = draft("ver4", 4);
    expect(
      olderBase(c, [listed(v4), listed(v2), listed(v1)], reads(v1, v2, v4)),
    ).toEqual({
      base: { id: "ver1", number: 1 },
      newest: { id: "ver4", number: 4, current: false },
      since: true,
    });
  });

  it("skips newer versions that can't be built on", () => {
    const c = card({ base: V2 });
    const hand = draft("ver4", 4, { format: "ONTOLOGY_FORMAT_FOUNDRY_V1" }),
      spent = draft("ver3", 3, {
        definition: { status: "budget_exhausted", draft: {} },
      });
    expect(
      olderBase(c, [listed(hand), listed(spent)], reads(hand, spent)),
    ).toBeUndefined();
  });

  it("keeps the card's own newest while its read is on the way or failed, and reads it whatever the limit", () => {
    const c = card({
      base: { id: "ver1", number: 1 },
      current: V2,
      newest: V2,
    });
    const v1 = draft("ver1", 1),
      v2 = draft("ver2", 2, { isCurrent: false }),
      spent = Array.from({ length: 6 }, (_, i) =>
        draft(`ver${i + 3}`, i + 3, {
          definition: { status: "budget_exhausted", draft: {} },
        }),
      );
    const all = [...spent, v2, v1].map(listed);
    // Six that can't be built on sit above v2: it is read all the same.
    expect(olderBaseCandidates(c, all)).toContain("ver2");
    expect(olderBase(c, all, reads(v1, ...spent))).toEqual({
      base: { id: "ver1", number: 1 },
      newest: { id: "ver2", number: 2, current: false },
      since: false,
    });
    expect(olderBase(c, all, reads(v1, v2, ...spent))).toMatchObject({
      newest: { id: "ver2" },
      since: false,
    });
  });

  it("keeps the card's own newest until the versions are listed", () => {
    const c = card({
      base: { id: "ver1", number: 1 },
      current: V2,
      newest: V2,
    });
    expect(olderBase(c, undefined, new Map())).toEqual({
      base: { id: "ver1", number: 1 },
      newest: { id: "ver2", number: 2, current: true },
      since: false,
    });
  });

  it("is nothing for a draft that builds on no version, the sample's, or another card", () => {
    const v3 = draft("ver3", 3);
    expect(
      olderBase(card({ current: V2 }), [listed(v3)], reads(v3)),
    ).toBeUndefined();
    expect(
      olderBase(card({ sample: "acme", current: V2 }), [listed(v3)], reads(v3)),
    ).toBeUndefined();
    const sync = parseCard(
      "sync_connector",
      '{"connector":{"id":"con_1","name":"Stripe","kind":"stripe"}}',
    ) as AgentCard;
    expect(olderBase(sync, [listed(v3)], reads(v3))).toBeUndefined();
  });
});

describe("the words", () => {
  it("says what building on the older version leaves out", () => {
    expect(olderBaseText(V2, { ...V3, current: true })).toBe(
      "v3, the current version, is newer than v2: this draft starts from v2’s types, links, mappings and rules, without what v3 added.",
    );
    expect(olderBaseText(V2, { ...V3, current: false })).toBe(
      "v3 is newer than v2: this draft starts from v2’s types, links, mappings and rules, without what v3 added.",
    );
  });

  it("opens Generate on the newer version with the card's goal and sources", () => {
    const c = card({ base: V2 });
    if (c.operation !== "generate_ontology") throw new Error("not a draft");
    const url = new URL(generateOnNewest(c.display, V3), "http://x");
    expect(url.pathname).toBe("/ontology/ont1/generate");
    // event_sources named empty: Generate ticks none of the API sources the
    // current version read.
    expect(Object.fromEntries(url.searchParams)).toEqual({
      base: "ver3",
      goal: "Add shipments",
      connectors: "c2",
      event_sources: "",
      sets: "set1",
    });
    // Every connection: the page chooses them as it does by default.
    const every = card({ base: V2, connectors_read: "every" });
    if (every.operation !== "generate_ontology") throw new Error("not a draft");
    expect(
      new URL(generateOnNewest(every.display, V3), "http://x").searchParams.has(
        "connectors",
      ),
    ).toBe(false);
  });
});

describe("the display", () => {
  it("reads newest as a version, only beside a base", () => {
    expect(card({ base: V2, newest: V3 }).display).toMatchObject({
      newest: V3,
    });
    expect(card({ newest: V3 })).toBeUndefined();
    expect(card({ base: V2, newest: "ver3" })).toBeUndefined();
  });
});
