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
      removal.goesWith(SHOP, ["refunds"]).map((t) => [t.itemId, t.needs]),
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
    const taken = removal.goesWith(SHOP, ["orders"]),
      why = Object.fromEntries(taken.map((t) => [t.itemId, t.why]));
    expect(why["mapping.lines"]).toBe("Its rows are inside orders’s.");
    expect(why["mapping.refunds"]).toBe("It looks up orders’s rows.");
    expect(why["type.Line"]).toBe("Only lines fills it.");
    // The document route still reads orders and couriers.
    expect(why).not.toHaveProperty(["type.Order"]);
    expect(why).not.toHaveProperty(["mapping.couriers"]);
    expect(why).not.toHaveProperty(["extraction.notes"]);
  });
  it("keeps what another mapping or a document route also fills", () => {
    expect(removal.goesWith(SHOP, ["couriers"])).toEqual([]);
  });
  it.each([
    ["type", `[extractions.notes.types.Site]\nprops = []`, "type.Site"],
    ["link", `[extractions.notes]\nlinks = ["near"]`, "link.near"],
  ])("keeps a %s a document route alone also fills", (_, route, kept) => {
    const sites = files(
      `[types.Site]\n[links.near]\nfrom = "Site"\nto = "Site"`,
      `[mappings.shops]
links = [{ link = "near", from = "site", to = "site" }]
[mappings.shops.bind.site]
type = "Site"
missing = "create"
${route}`,
    );
    expect(
      removal.goesWith(sites, ["shops"]).map((t) => t.itemId),
    ).not.toContain(kept);
  });
  it("leaves alone what nothing filled before", () => {
    // Region has no source, and is no worse off.
    for (const m of ["orders", "lines", "refunds", "couriers"])
      expect(removal.goesWith(SHOP, [m]).map((t) => t.itemId)).not.toContain(
        "type.Region",
      );
  });
  it("takes a type several mappings fill once all of them go, in any order", () => {
    const sites = files(
      `[types.Site]`,
      `[mappings.shops.bind.site]\ntype = "Site"\n[mappings.depots.bind.site]\ntype = "Site"`,
    );
    expect(removal.goesWith(sites, ["shops"])).toEqual([]);
    for (const both of [
      ["shops", "depots"],
      ["depots", "shops"],
    ])
      expect(removal.goesWith(sites, both)).toEqual([
        {
          itemId: "type.Site",
          why: "Nothing left fills it.",
          needs: "mapping.depots",
        },
      ]);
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
    expect(removal.goesWith(people, ["people"]).map((t) => t.itemId)).toEqual([
      "enrichment.people",
      "type.Person",
      "link.worked_at",
    ]);
    // Work history still names the employers.
    expect(removal.goesWith(people, ["companies"])).toEqual([]);
    // A mapping that only looks people up makes none of them.
    const badges = {
      ...people,
      mappings: {
        ...people.mappings,
        mappings: {
          ...(people.mappings.mappings as object),
          badges: { bind: { person: { type: "Person", missing: "report" } } },
        },
      },
    };
    expect(removal.goesWith(badges, ["people"]).map((t) => t.itemId)).toContain(
      "enrichment.people",
    );
  });
});

describe("what refers to an item", () => {
  const refer = (f: removal.Files, id: string) =>
    removal
      .referring(removal.without(f, id)!, new Map([[id, id]]))
      .map((t) => [t.itemId, t.why]);
  it.each([
    ["link.line_of", "mapping.lines", "It states line_of."],
    ["type.Courier", "extraction.notes", "It reads documents for Courier."],
    [
      "link.carried_by",
      "extraction.notes",
      "It reads documents for carried_by.",
    ],
    [
      "link.refunded_by",
      "link.refund_of.inverse_of",
      "It reverses refunded_by.",
    ],
  ])("%s: %s", (id, itemId, why) =>
    expect(refer(SHOP, id)).toContainEqual([itemId, why]),
  );
  it("names the People enrichment item of a type, and a subgraph's exports", () => {
    const people = files(
      `[types.Person]\n[subgraphs.staff]\nexports = ["Person"]`,
      `[enrichments.people]\ntype = "Person"`,
    );
    expect(refer(people, "type.Person")).toEqual([
      ["enrichment.people", "It enriches Person."],
      ["subgraph.staff", "It stops exporting Person."],
    ]);
  });
  it("leaves what reads a predicate another rule still derives", () => {
    const rules = files(
      `[types.Order]
[rules.late]
datalog = "urgent(o) :- Order(o), late(o, true)."
[rules.large]
datalog = "urgent(o) :- Order(o), large(o, true)."
[constraints.watched]
datalog = "violation(o) :- urgent(o)."`,
      "",
    );
    expect(removal.leftBehind(rules, ["rule.late"])).toEqual([]);
    expect(
      removal
        .leftBehind(rules, ["rule.late", "rule.large"])
        .map((t) => t.itemId),
    ).toEqual(["constraint.watched"]);
  });
  it("takes a rule only what goes reads, unless it derives a flag or a link", () => {
    const rules = files(
      `[types.Order]
[links.near]
from = "Order"
to = "Order"
[links.beside]
from = "Order"
to = "Order"
[rules.paired]
datalog = "pair(a, b) :- near(a, b)."
[rules.paired_twice]
datalog = "twice(a, b) :- pair(a, c), pair(c, b)."
[rules.flagged]
datalog = "flagged(a) :- near(a, b)."
[rules.reached]
datalog = """
reach(a, b) :- near(a, b).
reach(a, c) :- reach(a, b), near(b, c).
"""
[rules.beside]
datalog = "beside(a, b) :- near(a, b)."
[constraints.watched]
datalog = "violation(a) :- twice(a, b), flagged(a), reach(a, b), beside(a, b)."`,
      "",
    );
    // The engine refuses a rule of two things or more that nothing reads.
    expect(removal.leftBehind(rules, ["constraint.watched"])).toEqual([
      {
        itemId: "rule.paired_twice",
        why: "Nothing left reads twice.",
        needs: "constraint.watched",
      },
      {
        itemId: "rule.paired",
        why: "Nothing left reads pair.",
        needs: "rule.paired_twice",
      },
    ]);
    expect(removal.leftBehind(rules, ["rule.flagged"])).toEqual([
      {
        itemId: "constraint.watched",
        why: "It reads flagged.",
        needs: "rule.flagged",
      },
      {
        itemId: "rule.paired_twice",
        why: "Nothing left reads twice.",
        needs: "constraint.watched",
      },
      {
        itemId: "rule.paired",
        why: "Nothing left reads pair.",
        needs: "rule.paired_twice",
      },
    ]);
  });
  it("takes a rule that derives a link that goes", () => {
    const rules = files(
      `[links.near]
[links.beside]
[rules.beside]
datalog = "beside(a, b) :- near(a, b)."`,
      "",
    );
    expect(removal.leftBehind(rules, ["link.beside"])).toEqual([
      {
        itemId: "rule.beside",
        why: "It derives beside.",
        needs: "link.beside",
      },
    ]);
  });
});

describe("the files without an item", () => {
  it.each([
    "type.Missing",
    "cq.CQ9",
    "cq.CQ1.path",
    "gap.G1",
    "link.refund_of.implies.touched",
    "link.carried_by.implies.line_of",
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
  it("brings back both mappings for an item each one's removal takes", () => {
    const bundle = readAgentBundle({
        ...contracts,
        ontology_toml: `[types.Order]\n[types.Site]\n[rules.shipped]\ndatalog = "shipped(o, s) :- Order(o), Site(s)."`,
        mappings_toml: `[mappings.orders.bind.order]\ntype = "Order"\n[mappings.sites.bind.site]\ntype = "Site"`,
      }),
      both = ["orders", "sites"].reduce(
        (e, m) => edit.removeMapping(bundle, e, m)!.edits,
        [] as wfe.OntologyEdit[],
      );
    expect(removes(both)).toContain("rule.shipped");
    expect(edit.undoEdit(bundle, both, "rule.shipped")).toEqual([]);
  });
  it("undoes one of many removals from a large draft at once", () => {
    const names = Array.from({ length: 200 }, (_, i) => i),
      bundle = readAgentBundle({
        ...contracts,
        ontology_toml: names
          .map(
            (i) =>
              `[types.T${i}]\nkey = ["id"]\nprops = { id = "string" }\n[rules.r${i}]\ndatalog = "r${i}(x) :- T${i}(x)."\n`,
          )
          .join(""),
        mappings_toml: names
          .map(
            (i) =>
              `[mappings.m${i}]\nsource = "src_${i}"\nrow_key = ["id"]\n[mappings.m${i}.bind.t]\ntype = "T${i}"\nkey = { id = "id" }\nmissing = "create"\n`,
          )
          .join(""),
      }),
      edits = names
        .slice(0, 50)
        .reduce(
          (e, i) => edit.removeMapping(bundle, e, `m${i}`)!.edits,
          [] as wfe.OntologyEdit[],
        ),
      started = performance.now(),
      left = edit.undoEdit(bundle, edits, "type.T7");
    // Far over what it takes (tens of ms), and far under working each
    // removal out again for each of the others (minutes).
    expect(performance.now() - started).toBeLessThan(2000);
    expect(edits).toHaveLength(150);
    expect(new Set(edits.map(edit.editItem))).toEqual(
      new Set([...left.map(edit.editItem), "mapping.m7", "type.T7", "rule.r7"]),
    );
    expect(left).toHaveLength(147);
  });
  it("brings back a mapping that went with another by bringing back both", () => {
    const bundle = readAgentBundle({
        ...contracts,
        ontology_toml: "[types.Order]\n[types.Line]\n[types.Site]",
        mappings_toml: `[mappings.orders.bind.order]\ntype = "Order"\n[mappings.lines]\nparent = "orders"\n[mappings.lines.bind.line]\ntype = "Line"\n[mappings.sites.bind.site]\ntype = "Site"`,
      }),
      // The lines on their own first, then the orders they are in.
      edits = ["lines", "sites", "orders"].reduce(
        (e, m) => edit.removeMapping(bundle, e, m)!.edits,
        [] as wfe.OntologyEdit[],
      ),
      sites = ["mapping.sites", "type.Site"];
    for (const id of ["mapping.lines", "type.Line", "mapping.orders"])
      expect(
        new Set(edit.undoEdit(bundle, edits, id).map(edit.editItem)),
      ).toEqual(new Set(sites));
    expect(
      new Set(edit.undoEdit(bundle, edits, "type.Site").map(edit.editItem)),
    ).toEqual(
      new Set(["mapping.orders", "mapping.lines", "type.Order", "type.Line"]),
    );
  });
  it("says of a second removal only what it adds, a subgraph's exports too", () => {
    const bundle = readAgentBundle({
        ...contracts,
        ontology_toml: `[subgraphs.core]\nexports = ["A", "B", "C"]\n${["A", "B", "C"].map((t) => `[types.${t}]\nsubgraph = "core"`).join("\n")}`,
        mappings_toml: ["A", "B", "C"]
          .map((t) => `[mappings.m${t}.bind.x]\ntype = "${t}"`)
          .join("\n"),
      }),
      first = edit.removeMapping(bundle, [], "mA")!,
      second = edit.removeMapping(bundle, first.edits, "mB")!;
    expect(second.taken).toEqual([
      { itemId: "type.B", why: "Only mB fills it.", needs: "mapping.mB" },
      {
        itemId: "subgraph.core",
        why: "It stops exporting B.",
        needs: "type.B",
      },
    ]);
    const exported = (batch: wfe.OntologyEdit[]) =>
      (
        toml.parse(
          batch.find((e) => edit.editItem(e) === "subgraph.core")!.put!.toml,
        ).subgraphs as any
      ).core.exports;
    expect(exported(second.edits)).toEqual(["C"]);
    // The table put follows what comes back.
    expect(exported(edit.undoEdit(bundle, second.edits, "type.A"))).toEqual([
      "A",
      "C",
    ]);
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
