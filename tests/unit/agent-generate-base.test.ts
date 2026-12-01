import { describe, expect, it } from "vitest";
import {
  cardView,
  itemsText,
  parseCard,
  type AgentCard,
} from "@/web/areas/agent/model";

// Founder's generate and make-current cards say what a draft builds on and
// what a version lacks, as the backend's display.go writes them
// (GenerateDisplay's base, from_scratch and current; SetCurrentVersionDisplay's
// removes), read without trust.

const ONT = { id: "ont1", name: "Sales graph" };
const GENERATE = {
  ontology: ONT,
  connectors_read: "every",
  connectors: [{ id: "c2", name: "Stripe", kind: "stripe" }],
  document_sets: [],
};
const view = (op: string, display: unknown) =>
  cardView(parseCard(op, JSON.stringify(display)) as AgentCard);
const facts = (op: string, display: unknown) =>
  view(op, display).facts.map((f) =>
    "value" in f ? [f.label, f.value] : [f.label],
  );

describe("the generate card", () => {
  it("says it builds on the current version, keeping it", () => {
    const d = {
      ...GENERATE,
      base: { id: "ver2", number: 2 },
      current: { id: "ver2", number: 2 },
    };
    expect(parseCard("generate_ontology", JSON.stringify(d))?.display).toEqual(
      d,
    );
    expect(facts("generate_ontology", d)).toContainEqual([
      "Builds on",
      "v2: keeps its types, links, mappings and rules",
    ]);
    const v = view("generate_ontology", d);
    expect(v.does).toBe(
      "The ontology agent drafts a new version on v2, starting from everything it has and changing what the goal and these sources ask for. Nothing changes until you make the draft current.",
    );
    expect(v.caution).toBeUndefined();
  });

  it("says another base leaves the current version current", () => {
    expect(
      view("generate_ontology", {
        ...GENERATE,
        base: { id: "ver1", number: 1 },
        current: { id: "ver3", number: 3 },
      }).does,
    ).toBe(
      "The ontology agent drafts a new version on v1, starting from everything it has and changing what the goal and these sources ask for. v3 stays current until you make the draft current.",
    );
  });

  it("says starting over keeps nothing, and to check what the draft lacks when asked for", () => {
    const d = {
      ...GENERATE,
      from_scratch: true,
      current: { id: "ver3", number: 3 },
    };
    expect(facts("generate_ontology", d)).toContainEqual([
      "Builds on",
      "Nothing: starts over from the sources",
    ]);
    const v = view("generate_ontology", d);
    expect(v.does).toBe(
      "The ontology agent drafts every type, link and mapping again from these sources, keeping nothing of v3. v3 stays current until you make the draft current.",
    );
    expect(v.caution).toBe(
      "Starting over may leave out types, links or rules v3 has: check what the draft lacks before you make it current.",
    );
    // A current version that can't be built on: starting over, unasked.
    expect(
      view("generate_ontology", { ...GENERATE, current: { id: "ver3" } })
        .caution,
    ).toBeUndefined();
  });

  it("names nothing for a first draft or the sample's", () => {
    expect(
      facts("generate_ontology", GENERATE).map(([label]) => label),
    ).not.toContain("Builds on");
    expect(
      facts("generate_ontology", {
        ...GENERATE,
        sample: "acme",
        current: { id: "ver3", number: 3 },
      }).map(([label]) => label),
    ).not.toContain("Builds on");
  });

  it.each<[string, unknown]>([
    ["a base that isn't a version", { ...GENERATE, base: { id: "../x" } }],
    ["a current that isn't a version", { ...GENERATE, current: "ver3" }],
    ["from_scratch that isn't a boolean", { ...GENERATE, from_scratch: "yes" }],
    [
      "starting over on a base",
      { ...GENERATE, from_scratch: true, base: { id: "ver2" } },
    ],
  ])("refuses %s", (_, d) => {
    expect(parseCard("generate_ontology", JSON.stringify(d))).toBeUndefined();
  });
});

describe("the make-current card", () => {
  const SET = {
    ontology: ONT,
    version: { id: "ver3", number: 3 },
    current: { id: "ver2", number: 2 },
  };
  it("lists what the version lacks under what to check", () => {
    const d = {
      ...SET,
      removes: [
        { id: "type.Shipment", kind: "type", name: "Shipment" },
        { id: "link.eta_of", kind: "link", name: "eta_of" },
        { id: "rule.late", kind: "rule", name: "late" },
      ],
    };
    expect(
      parseCard("set_current_version", JSON.stringify(d))?.display,
    ).toEqual(d);
    expect(view("set_current_version", d).caution).toBe(
      "v3 lacks the type Shipment, the link eta_of, and the rule late that v2 has: new loads stop writing them once it is current.",
    );
    expect(view("set_current_version", SET).caution).toBeUndefined();
    // An empty list is none.
    expect(
      parseCard("set_current_version", JSON.stringify({ ...SET, removes: [] }))
        ?.display,
    ).toEqual(SET);
  });

  it("refuses an item that isn't one", () => {
    expect(
      parseCard(
        "set_current_version",
        JSON.stringify({ ...SET, removes: [{ id: "type.X" }] }),
      ),
    ).toBeUndefined();
  });

  it("says at most ten items, then how many more", () => {
    const items = Array.from({ length: 12 }, (_, i) => ({
      id: `type.T${i}`,
      kind: "type",
      name: `T${i}`,
    }));
    expect(itemsText(items)).toBe(
      "the type T0, the type T1, the type T2, the type T3, the type T4, the type T5, the type T6, the type T7, the type T8, the type T9, and 2 more",
    );
    expect(itemsText(items.slice(0, 1))).toBe("the type T0");
  });
});
