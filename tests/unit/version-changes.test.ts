import { describe, expect, it } from "vitest";
import {
  bundleChanges,
  changeCount,
  changeGroups,
  changesText,
  comparedWith,
  itemChange,
  readAgentBundle,
  removedText,
  type ItemChange,
} from "@/web/areas/ontology/model";
import contractsBundle from "../../mock/fixtures/agent-bundle-contracts.json";

// What a version changed from another (src/web/areas/ontology/model.ts):
// its draft's items, by id, against another draft's, in words.

type Items = Record<string, { toml: string; serves?: string[] }>;
const bundle = (items: Items, more: Record<string, unknown> = {}) =>
  readAgentBundle({ status: "done", draft: { draft: { items, ...more } } });
const contracts = readAgentBundle(
  contractsBundle as unknown as Record<string, unknown>,
);
const ids = (items: ItemChange[]) => items.map((i) => i.id);

describe("bundleChanges", () => {
  it("can't compare a draft that doesn't read or holds no items", () => {
    const some = bundle({ "type.A": { toml: "[types.A]" } });
    expect(bundleChanges(readAgentBundle({}), some)).toBeUndefined();
    expect(bundleChanges(some, readAgentBundle(null))).toBeUndefined();
    expect(bundleChanges(bundle({}), some)).toBeUndefined();
    // A definition projected for a restricted reader keeps its files only.
    const projected = readAgentBundle({
      status: "done",
      ontology_toml: contracts.ontologyToml,
      mappings_toml: contracts.mappingsToml,
    });
    expect(bundleChanges(contracts, projected)).toBeUndefined();
    expect(bundleChanges(projected, contracts)).toBeUndefined();
  });

  it("finds nothing between identical drafts", () => {
    const same = bundleChanges(contracts, contracts)!;
    expect(same).toEqual({ added: [], changed: [], removed: [] });
    expect(changeCount(same)).toBe(0);
    expect(changesText(same)).toBe("No changes");
  });

  it("tells added, changed and removed items apart", () => {
    const before = bundle({
      "type.Order": { toml: "[types.Order]" },
      "type.Shipment": { toml: "[types.Shipment]" },
      "rule.late": { toml: "[rules.late]\nwhen = 'a'" },
    });
    const after = bundle({
      // Spaces at either end change nothing.
      "type.Order": { toml: "\n[types.Order]\n" },
      "rule.late": { toml: "[rules.late]\nwhen = 'b'" },
      "type.Return": { toml: "[types.Return]" },
    });
    const c = bundleChanges(before, after)!;
    expect(ids(c.added)).toEqual(["type.Return"]);
    expect(ids(c.changed)).toEqual(["rule.late"]);
    expect(ids(c.removed)).toEqual(["type.Shipment"]);
    expect(changeCount(c)).toBe(3);
    expect(changesText(c)).toBe("1 added, 1 changed, and 1 removed");
  });

  it("words every kind of item", () => {
    const all = bundle(
      {
        "type.Customer": { toml: "x" },
        "link.billed_to": { toml: "x" },
        "relation.co_signed": { toml: "x" },
        "mapping.public_people": { toml: "x" },
        "extraction.contract_terms": { toml: "x" },
        "enrichment.people": { toml: "x" },
        "rule.under_contract": { toml: "x" },
        "constraint.ended_after_started": { toml: "x" },
        "cq.CQ1": {
          toml: '[cq.CQ1]\nquestion = "Which customers renew?"\npath = []',
        },
        "gap.G1": { toml: '[gap.G1]\ndescription = "No refunds table"' },
        "note.x": { toml: "x" },
      },
      {},
    );
    const c = bundleChanges(bundle({ "type.Other": { toml: "x" } }), all)!;
    expect(
      changeGroups(c.added).map((g) => [g.label, g.items.map((i) => i.name)]),
    ).toEqual([
      ["Types", ["Customer"]],
      ["Links", ["billed to"]],
      ["Relations", ["co signed"]],
      ["Table mappings", ["public_people"]],
      ["Document routes", ["contract terms"]],
      ["People enrichment", ["people"]],
      ["Rules", ["under contract"]],
      ["Constraints", ["ended after started"]],
      ["Competency questions", ["Which customers renew?"]],
      ["Gaps", ["No refunds table"]],
      ["Other items", ["note.x"]],
    ]);
    expect(ids(c.removed)).toEqual(["type.Other"]);
  });

  it("names a removed item from the draft that held it", () => {
    const before = bundle({
      "cq.CQ2": { toml: '[cq.CQ2]\nquestion = "Who signed?"\npath = []' },
    });
    const after = bundle({ "type.A": { toml: "x" } });
    expect(bundleChanges(before, after)!.removed).toEqual([
      { id: "cq.CQ2", kind: "question", name: "Who signed?" },
    ]);
  });

  it("folds an item's settings into it, and words them alone", () => {
    const before = bundle({ "type.A": { toml: "x" } });
    const after = bundle({
      "type.A": { toml: "x" },
      "link.ships_to": { toml: "x" },
      "link.ships_to.cardinality": { toml: "x" },
      "link.ships_to.required": { toml: "x" },
      "link.billed_to.cardinality": { toml: "x" },
      "link.billed_to.required": { toml: "x" },
      "link.owns.custom": { toml: "x" },
    });
    expect(
      bundleChanges(before, after)!.added.map((i) => [i.id, i.name]),
    ).toEqual([
      ["link.billed_to.cardinality", "billed to: how many"],
      ["link.billed_to.required", "billed to: required"],
      ["link.owns.custom", "owns (custom)"],
      ["link.ships_to", "ships to"],
    ]);
  });

  it("marks a document route found in sample documents", () => {
    const before = bundle({ "type.A": { toml: "x" } });
    const after = bundle({
      "type.A": { toml: "x" },
      "extraction.probe_set_1": { toml: "x", serves: ["probe"] },
      "extraction.notes": { toml: "x", serves: ["cq.CQ1"] },
    });
    expect(bundleChanges(before, after)!.added).toEqual([
      { id: "extraction.notes", kind: "route", name: "notes" },
      {
        id: "extraction.probe_set_1",
        kind: "route",
        name: "probe set 1",
        probe: true,
      },
    ]);
  });

  it("tells People enrichment added to a draft", () => {
    const c = bundleChanges(
      contracts,
      readAgentBundle({
        ...(contractsBundle as Record<string, unknown>),
        draft: {
          draft: {
            ...(contractsBundle as any).draft.draft,
            items: {
              ...(contractsBundle as any).draft.draft.items,
              "enrichment.people": { toml: "[enrichments.people]" },
            },
          },
        },
      }),
    )!;
    expect(c.added).toEqual([
      { id: "enrichment.people", kind: "enrichment", name: "people" },
    ]);
    expect(c.changed).toEqual([]);
    expect(c.removed).toEqual([]);
  });

  it("lists what a draft dropped of a real version", () => {
    const items = { ...(contractsBundle as any).draft.draft.items };
    delete items["type.Contract"];
    delete items["extraction.contracts"];
    delete items["rule.co_signers"];
    const dropped = readAgentBundle({
      ...(contractsBundle as Record<string, unknown>),
      draft: { draft: { ...(contractsBundle as any).draft.draft, items } },
    });
    const c = bundleChanges(contracts, dropped)!;
    expect(c.removed.map((i) => i.id)).toEqual([
      "type.Contract",
      "extraction.contracts",
      "rule.co_signers",
    ]);
    expect(removedText(c.removed)).toBe(
      "the type Contract, the document route contracts, and the rule co signers",
    );
  });
});

describe("itemChange", () => {
  it("is other for an id of no kind it knows", () => {
    const none = readAgentBundle({});
    expect(itemChange("type.", none)).toEqual({
      id: "type.",
      kind: "other",
      name: "type.",
    });
    expect(itemChange("plain", none).kind).toBe("other");
    expect(itemChange("cq.CQ9", none).name).toBe("CQ9");
  });
});

describe("removedText", () => {
  const item = (n: number): ItemChange => ({
    id: `type.T${n}`,
    kind: "type",
    name: `T${n}`,
  });
  it("names at most a few, then how many more", () => {
    expect(removedText([item(1)])).toBe("the type T1");
    expect(removedText([1, 2, 3, 4, 5, 6, 7].map(item), 3)).toBe(
      "the type T1, the type T2, the type T3, and 4 more",
    );
    expect(
      removedText([
        { id: "cq.CQ1", kind: "question", name: "Who renews?" },
        { id: "enrichment.p", kind: "enrichment", name: "people" },
      ]),
    ).toBe(
      "the competency question “Who renews?” and the People enrichment people",
    );
  });
});

describe("comparedWith", () => {
  it("compares with what a generation built on, started over from or edited", () => {
    expect(comparedWith({ baseVersionId: "v2", extendsBase: true })).toEqual({
      id: "v2",
      how: "built",
    });
    expect(comparedWith({ baseVersionId: "v2" })).toEqual({
      id: "v2",
      how: "scratch",
    });
    expect(comparedWith({ revision: { parentVersionId: "v3" } })).toEqual({
      id: "v3",
      how: "edited",
    });
    expect(comparedWith({ revision: {} })).toBeUndefined();
    expect(comparedWith({})).toBeUndefined();
    expect(comparedWith(undefined)).toBeUndefined();
    expect(comparedWith(null)).toBeUndefined();
  });
});
