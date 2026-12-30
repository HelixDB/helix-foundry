import { describe, expect, it } from "vitest";
import * as toml from "smol-toml";
import acme from "../../backend/onboarding/sample/acme.json";
import { ACME_SPLIT } from "../../mock/fixtures/acme-split";
import contracts from "../../mock/fixtures/agent-bundle-contracts.json";
import { CONTRACTS_SPLIT } from "../../mock/fixtures/subgraphs";
import { splitDefinition } from "../../mock/routes/ontology-revise";
import type * as wfe from "@/shared/wfe";
import * as edit from "@/web/areas/ontology/edit-model";
import { readAgentBundle } from "@/web/areas/ontology/model";
import * as removal from "@/web/areas/ontology/removal";

const contractsBundle = readAgentBundle(contracts);
const removes = (batch: readonly wfe.OntologyEdit[]) =>
  batch.filter((e) => e.remove).map(edit.editItem);
const files = (
  ontology: string,
  mappings: string,
  questions: Record<string, string[]> = {},
): removal.Files => ({
  ontology: toml.parse(ontology),
  mappings: toml.parse(mappings),
  questions: new Map(Object.entries(questions)),
});

// A shop: orders with their lines nested in them, refunds that look orders
// up, and couriers a document route also finds.
const SHOP = files(
  `
[types.Order]
[types.Line]
[types.Refund]
[types.Courier]
[types.Region]
[links.line_of]
from = "Line"
to = "Order"
[links.refund_of]
from = "Refund"
to = "Order"
inverse_of = "refunded_by"
[links.refunded_by]
from = "Order"
to = "Refund"
[links.carried_by]
from = "Order"
to = "Courier"
implies = ["touched", "refunded_by"]
[links.touched]
from = "Order"
to = "Courier"
[relations.near]
chain = [["carried_by", "refund_of"], ["touched", "touched"]]
[rules.money_back]
datalog = "refunded(o) :- refund_of(r, o)."
[rules.unhappy]
datalog = "unhappy(o) :- refunded(o), Order(o)."
[constraints.once]
datalog = "violation(o) :- unhappy(o)."
[rules.big]
datalog = "big(l) :- Line(l)."
`,
  `
[mappings.orders]
source = "src_a"
[mappings.orders.bind.order]
type = "Order"
missing = "create"
[mappings.lines]
parent = "orders"
links = [{ link = "line_of", from = "line", to = "order" }]
[mappings.lines.bind.line]
type = "Line"
missing = "create"
[mappings.lines.bind.order]
type = "Order"
missing = "report"
[mappings.refunds]
source = "src_b"
links = [{ link = "refund_of", from = "refund", to = "order" }]
[mappings.refunds.bind.refund]
type = "Refund"
missing = "create"
[mappings.refunds.bind.order]
type = "Order"
lookup = { mapping = "orders", by = "order_id" }
[mappings.couriers]
source = "src_c"
[mappings.couriers.bind.courier]
type = "Courier"
missing = "create"
[extractions.notes]
links = ["carried_by"]
[extractions.notes.types.Courier]
props = []
[extractions.notes.types.Order]
props = []
`,
  { CQ1: ["Order", "<refund_of>", "Refund"], CQ2: ["Order", "Line"] },
);

describe("what goes with a mapping", () => {
  it("takes what only it fills, and all that refers to it", () => {
    expect(
      removal.goesWith(SHOP, "refunds")!.map((t) => [t.itemId, t.needs]),
    ).toEqual([
      ["type.Refund", "mapping.refunds"],
      ["link.refund_of", "mapping.refunds"],
      ["link.refunded_by", "type.Refund"],
      ["relation.near.chain.carried_by.refund_of", "link.refund_of"],
      ["rule.money_back", "link.refund_of"],
      ["cq.CQ1", "link.refund_of"],
      ["link.carried_by.implies.refunded_by", "link.refunded_by"],
      ["rule.unhappy", "rule.money_back"],
      ["constraint.once", "rule.unhappy"],
    ]);
  });
  it("takes the mappings that read its rows, and what only they fill", () => {
    const taken = removal.goesWith(SHOP, "orders")!,
      why = Object.fromEntries(taken.map((t) => [t.itemId, t.why]));
    expect(why["mapping.lines"]).toBe("Its rows are inside orders’s.");
    expect(why["mapping.refunds"]).toBe("It looks up orders’s rows.");
    expect(why["type.Line"]).toBe("Only these mappings fill it.");
    // The document route still reads orders and couriers.
    expect(why).not.toHaveProperty(["type.Order"]);
    expect(why).not.toHaveProperty(["mapping.couriers"]);
    expect(why).not.toHaveProperty(["extraction.notes"]);
  });
  it("keeps what another mapping or a document route also fills", () => {
    expect(removal.goesWith(SHOP, "couriers")).toEqual([]);
  });
  it("leaves alone what nothing filled before", () => {
    // Region has no source, and is no worse off.
    for (const m of ["orders", "lines", "refunds", "couriers"])
      expect(removal.goesWith(SHOP, m)!.map((t) => t.itemId)).not.toContain(
        "type.Region",
      );
  });
  it("says nothing of a mapping the version doesn't hold", () => {
    expect(removal.goesWith(SHOP, "missing")).toBeUndefined();
    expect(removal.goesWith(SHOP, "constructor")).toBeUndefined();
  });
  it("takes a People enrichment item whose people nothing else makes", () => {
    const people = files(
      `[types.Person]\n[types.Company]\n[links.worked_at]\nfrom = "Person"\nto = "Company"`,
      `[mappings.people]
source = "src_a"
[mappings.people.bind.person]
type = "Person"
missing = "create"
[mappings.companies]
source = "src_b"
[mappings.companies.bind.company]
type = "Company"
missing = "create"
[enrichments.people]
type = "Person"
work_history = { link = "worked_at" }`,
    );
    expect(removal.goesWith(people, "people")!.map((t) => t.itemId)).toEqual([
      "enrichment.people",
      "type.Person",
      "link.worked_at",
    ]);
    // Work history still names the employers.
    expect(removal.goesWith(people, "companies")).toEqual([]);
  });
});

describe("the files without an item", () => {
  it.each([
    "type.Missing",
    "cq.CQ9",
    "cq.CQ1.path",
    "gap.G1",
    "link.refund_of.implies.touched",
    "link.touched.inverse_of",
    "rule.big.datalog",
    "type.constructor",
    "",
  ])("holds no %j", (id) => expect(removal.without(SHOP, id)).toBeUndefined());
  it("drops one declaration, and the list with its last", () => {
    const links = (f?: removal.Files) => f!.ontology.links as any,
      one = removal.without(SHOP, "link.carried_by.implies.touched");
    expect(links(one).carried_by.implies).toEqual(["refunded_by"]);
    expect(
      links(removal.without(one!, "link.carried_by.implies.refunded_by"))
        .carried_by,
    ).toEqual({ from: "Order", to: "Courier" });
    expect(
      links(removal.without(SHOP, "link.refund_of.inverse_of")).refund_of,
    ).toEqual({ from: "Refund", to: "Order" });
    expect(links(SHOP).carried_by.implies).toHaveLength(2);
  });
});

const drafts = {
  contracts: contractsBundle,
  "contracts in subgraphs": readAgentBundle(
    splitDefinition(contracts as any, CONTRACTS_SPLIT).definition,
  ),
  acme: readAgentBundle(acme),
  "acme in subgraphs": readAgentBundle(
    splitDefinition(acme as any, ACME_SPLIT).definition,
  ),
};
const cases = Object.entries(drafts).flatMap(([name, bundle]) =>
  (bundle.mappings.ok ? bundle.mappings.value : []).map(
    (m) => [name, m.name, bundle] as const,
  ),
);

describe("removing a mapping from a draft", () => {
  it.each(cases)("%s: %s leaves nothing behind", (_, mapping, bundle) => {
    const { edits } = edit.removeMapping(bundle, [], mapping)!;
    expect(edit.leftBehind(bundle, edits)).toEqual([]);
    expect(edit.batchBoundaryProblems(bundle, edits)).toEqual([]);
    expect(edit.batchEnrichmentRefusal(bundle, edits)).toBeUndefined();
    for (const e of edits.filter((e) => e.remove))
      expect(edit.validateEdit(bundle, e, edits)).toBeUndefined();
    expect(new Set(edits.map(edit.editItem)).size).toBe(edits.length);
    expect(edit.undoEdit(bundle, edits, `mapping.${mapping}`)).toEqual([]);
  });
  it("takes the contracts draft's invoices", () => {
    expect(
      removes(edit.removeMapping(contractsBundle, [], "invoices")!.edits),
    ).toEqual([
      "mapping.invoices",
      "type.Invoice",
      "link.billed_to",
      "rule.contract_invoices",
      "rule.invoiced",
      "constraint.invoice_under_contract",
      "cq.CQ2",
    ]);
  });
  it("puts a subgraph without the exports that go", () => {
    const bundle = readAgentBundle(
        splitDefinition(contracts as any, {
          ...CONTRACTS_SPLIT,
          subgraphs: {
            ...CONTRACTS_SPLIT.subgraphs,
            billing: {
              ...CONTRACTS_SPLIT.subgraphs!.billing,
              exports: ["Invoice"],
            },
          },
        }).definition,
      ),
      { edits, taken } = edit.removeMapping(bundle, [], "invoices")!,
      puts = edits.filter((e) => e.put);
    expect(taken).toContainEqual({
      itemId: "subgraph.billing",
      why: "It stops exporting Invoice.",
      needs: "type.Invoice",
    });
    expect(puts.map(edit.editItem)).toEqual(["subgraph.billing"]);
    expect(toml.parse(puts[0]!.put!.toml).subgraphs).toEqual({
      billing: {
        description: "The invoices customers are billed.",
        uses: ["core"],
      },
    });
    expect(edit.leftBehind(bundle, edits)).toEqual([]);
    expect(edit.undoEdit(bundle, edits, "type.Invoice")).toEqual([]);
  });
  it("adds to the pending edits, and drops those of what goes", () => {
    const rule: wfe.OntologyEdit = {
        put: {
          itemId: "rule.large",
          toml: "[rules.large]\ndescription = \"Large.\"\ndatalog = 'large(i) :- Invoice(i), i.amount_due > 10.'",
        },
      },
      kept: wfe.OntologyEdit = {
        put: {
          itemId: "rule.dated",
          toml: "[rules.dated]\ndescription = \"Dated.\"\ndatalog = 'dated(c) :- Contract(c), c.signed_on != null.'",
        },
      };
    const { edits, taken } = edit.removeMapping(
      contractsBundle,
      [rule, kept],
      "invoices",
    )!;
    expect(taken.map((t) => t.itemId)).toContain("rule.large");
    expect(edits).toContainEqual(kept);
    // Never in the version, so there is nothing to remove.
    expect(edits.map(edit.editItem)).not.toContain("rule.large");
    expect(
      edit.removeMapping(contractsBundle, edits, "invoices"),
    ).toBeUndefined();
  });
  it("brings back a mapping with all it took, by any of it", () => {
    const { edits } = edit.removeMapping(contractsBundle, [], "invoices")!;
    for (const id of edits.map(edit.editItem))
      expect(edit.undoEdit(contractsBundle, edits, id)).toEqual([]);
  });
  it("keeps removed what another mapping's removal takes too", () => {
    const both = ["customers", "invoices"].reduce(
      (e, m) => edit.removeMapping(contractsBundle, e, m)!.edits,
      [] as wfe.OntologyEdit[],
    );
    expect(
      new Set(
        removes(edit.undoEdit(contractsBundle, both, "mapping.customers")),
      ),
    ).toEqual(
      new Set(
        removes(edit.removeMapping(contractsBundle, [], "invoices")!.edits),
      ),
    );
  });
  it("keeps an item removed by hand when a mapping comes back", () => {
    const hand: wfe.OntologyEdit = {
        remove: { itemId: "rule.under_contract" },
      },
      constraint: wfe.OntologyEdit = {
        remove: { itemId: "constraint.invoice_under_contract" },
      };
    const { edits } = edit.removeMapping(
      contractsBundle,
      [hand, constraint],
      "invoices",
    )!;
    expect(
      edit.undoEdit(contractsBundle, edits, "mapping.invoices"),
    ).toContainEqual(hand);
    expect(
      edit.undoEdit(contractsBundle, edits, "rule.under_contract"),
    ).not.toContainEqual(hand);
    expect(
      edit.undoEdit(contractsBundle, edits, "rule.under_contract"),
    ).toContainEqual({ remove: { itemId: "mapping.invoices" } });
  });
  it("names what a hand-made batch leaves behind", () => {
    expect(
      edit
        .leftBehind(contractsBundle, [{ remove: { itemId: "type.Invoice" } }])
        .map((t) => t.itemId),
    ).toEqual(expect.arrayContaining(["mapping.invoices", "link.billed_to"]));
  });
  it("lists a mapping under its subgraph", () => {
    const bundle = drafts["contracts in subgraphs"];
    expect(edit.itemInSubgraph(bundle, "mapping.invoices", "billing")).toBe(
      true,
    );
    expect(edit.itemInSubgraph(bundle, "mapping.invoices", "core")).toBe(false);
  });
});
