import { parse } from "smol-toml";
import { describe, expect, it } from "vitest";
import acme from "../../backend/sample/acme.json";
import contracts from "../../mock/fixtures/agent-bundle-contracts.json";
import { ACME_SPLIT, CONTRACTS_SPLIT } from "../../mock/fixtures/subgraphs";
import { readAgentBundle } from "@/web/areas/ontology/model";
import * as subgraphs from "@/web/areas/ontology/subgraphs";
import type { OntologyPartition } from "@/shared/wfe";

// The site's port of the engine's subgraph grammar (contract 4.40.0),
// against cases written by hand from the contract: the worked ontology (the
// sample company's draft, split in three), one file per structural error
// with the engine's exact sentence, and how a partition places what it
// leaves out. The engine's own case table replaces these when it is copied
// in (tests/unit/__fixtures__/subgraph-cases.json).

const BEFORE = acme.ontology_toml,
  MAPPINGS = acme.mappings_toml;

/** The cut a plan makes of a version; it must have no pass-1 error. */
function cut(
  bundle: { ontologyToml: string; mappingsToml: string },
  plan: OntologyPartition,
) {
  const r = subgraphs.resolvePlan(bundle, plan);
  if (r.kind !== "placed")
    throw new Error(r.problems.map((p) => p.message).join("\n"));
  return r.resolved;
}
const acmeFiles = { ontologyToml: BEFORE, mappingsToml: MAPPINGS };
/** The worked AFTER: the sample's draft with the worked split written in. */
const AFTER = subgraphs.renderSplit(BEFORE, cut(acmeFiles, ACME_SPLIT));
const contractsFiles = {
  ontologyToml: contracts.ontology_toml,
  mappingsToml: contracts.mappings_toml,
};

/** A file's structural errors, which a split layout carries too. */
function problems(ontologyToml: string) {
  const file = subgraphs.resolveFile(ontologyToml);
  const found = file.kind === "refused" ? file.problems : [];
  const layout = subgraphs.layoutOf(ontologyToml, MAPPINGS);
  if (layout.kind === "split") expect(layout.problems).toEqual(found);
  return found;
}
/** `text` with one exact piece replaced; the piece must be there once. */
function replaced(text: string, piece: string, by: string) {
  expect(text.split(piece)).toHaveLength(2);
  return text.replace(piece, by);
}
const split = (ontologyToml: string, mappingsToml = MAPPINGS) => {
  const layout = subgraphs.layoutOf(ontologyToml, mappingsToml);
  if (layout.kind !== "split") throw new Error("a whole layout");
  return layout;
};
const map = (m: ReadonlyMap<string, string | null>) => Object.fromEntries(m);

describe("a subgraph name", () => {
  it("is a lower-case identifier of at most 64 bytes, no reserved word", () => {
    for (const ok of ["core", "billing_2", "a", "a".repeat(64)])
      expect(subgraphs.subgraphName(ok)).toBe(ok);
    for (const bad of [
      "",
      "Core",
      "2nd",
      "_core",
      "core-ops",
      "a".repeat(65),
      "all",
      "auto",
      "bridges",
      "default",
      "foundry",
      "none",
      "foundry_core",
      "__proto__",
      "constructor ",
      "é",
    ])
      expect(subgraphs.subgraphName(bad)).toBeNull();
  });
});

describe("a version without subgraphs", () => {
  it("is whole, whatever else its files hold", () => {
    expect(subgraphs.layoutOf(BEFORE, MAPPINGS)).toEqual({ kind: "whole" });
    expect(subgraphs.layoutOf(contracts.ontology_toml, "")).toEqual({
      kind: "whole",
    });
    expect(subgraphs.layoutOf("", "")).toEqual({ kind: "whole" });
    expect(subgraphs.layoutOf("not toml [", "nor this [")).toEqual({
      kind: "whole",
    });
    expect(subgraphs.resolveFile(BEFORE)).toEqual({ kind: "whole" });
    expect(subgraphs.subgraphsOf({ kind: "whole" })).toEqual([]);
  });

  it("is whole with a `subgraphs` that is no table, or an empty one", () => {
    for (const head of [
      "subgraphs = 3\n",
      'subgraphs = "core"\n',
      "subgraphs = []\n",
      "[subgraphs]\n",
      "subgraphs = {}\n",
    ])
      expect(
        subgraphs.layoutOf(
          `${head}\n[types.Order]\ndescription = "A purchase."\n`,
          "",
        ),
      ).toEqual({ kind: "whole" });
  });

  it("refuses a `subgraph` key, on any item", () => {
    const stray = replaced(
      BEFORE,
      "[types.Plan]\n",
      '[types.Plan]\nsubgraph = "billing"\n',
    );
    expect(subgraphs.layoutOf(stray, MAPPINGS)).toEqual({ kind: "whole" });
    expect(problems(stray)).toEqual([
      {
        code: "Validation",
        boundary: "subgraph_without_subgraphs",
        itemId: "type.Plan",
        message:
          "type `Plan` names subgraph `billing`, but the ontology declares no subgraphs: remove the `subgraph` key",
      },
    ]);
    expect(
      problems(
        replaced(
          BEFORE,
          "[rules.renewal_due]\n",
          '[rules.renewal_due]\nsubgraph = "billing"\n',
        ),
      ).map((p) => [p.itemId, p.message]),
    ).toEqual([
      [
        "rule.renewal_due",
        "rule `renewal_due` names subgraph `billing`, but the ontology declares no subgraphs: remove the `subgraph` key",
      ],
    ]);
  });
});

describe("hostile files", () => {
  it("never throw: they are whole, or a split with problems", () => {
    const type = '[types.Order]\ndescription = "A purchase."\n';
    for (const file of [
      `[subgraphs.__proto__]\ndescription = "x"\n\n${type}subgraph = "__proto__"\n`,
      `[subgraphs.constructor]\ndescription = "x"\n\n${type}subgraph = "constructor"\n`,
      `[subgraphs.core]\ndescription = 3\nuses = "core"\nexports = [1, [2]]\n\n${type}subgraph = []\n`,
      `[subgraphs.core]\n\n[types.Order]\nsubgraph = { a = 1 }\n`,
      `subgraphs.core = 3\n${type}`,
      `[subgraphs.core]\ndescription = "x"\n\n[types]\nOrder = 3\n\n[links.l]\nfrom = 1\n`,
    ]) {
      const layout = subgraphs.layoutOf(file, "[mappings.m]\nbind = 3\n");
      expect(["whole", "split"]).toContain(layout.kind);
      subgraphs.resolveFile(file);
      subgraphs.subgraphsOf(layout);
    }
    const untyped = split(
      `[subgraphs.core]\ndescription = "Orders."\n\n${type}subgraph = []\n`,
    );
    expect(untyped.problems.map((p) => [p.boundary, p.itemId])).toEqual([
      ["no_subgraph", "type.Order"],
    ]);
    expect(untyped.homes.types.size).toBe(0);
  });

  it("lists 500 subgraphs as too many, and at most 100 errors and one more", () => {
    const many = Array.from(
      { length: 500 },
      (_, i) => `[subgraphs.s${i}]\n`,
    ).join("\n");
    const layout = split(many + '\n[types.Order]\ndescription = "x"\n');
    expect(layout.subgraphs).toHaveLength(500);
    expect(layout.problems).toHaveLength(101);
    expect(layout.problems[0]).toEqual({
      code: "Validation",
      boundary: "too_many_subgraphs",
      itemId: null,
      message: "500 subgraphs: an ontology has at most 16; merge some",
    });
    // 1 too many, 500 without a description, 1 type without a subgraph.
    expect(layout.problems[100]).toEqual({
      code: "Validation",
      boundary: "more",
      itemId: null,
      message: "and 402 more boundary errors: fix these and check again",
    });
  });
});

describe("the worked split of the sample's draft", () => {
  it("writes only the subgraphs' tables and one line an item", () => {
    expect(
      AFTER.startsWith(
        [
          'version = "draft"',
          "",
          "[subgraphs.billing]",
          'description = "Plans, subscriptions and invoices."',
          'uses = ["core"]',
          "",
          "[subgraphs.core]",
          'description = "Accounts, their contacts and tickets, and what was said and promised to them."',
          'exports = ["Account"]',
          "",
          "[subgraphs.usage]",
          'description = "Each account\'s monthly product usage."',
          'uses = ["core"]',
          "",
          "[types.Account]",
          'subgraph = "core"',
          'description = "A customer organisation',
        ].join("\n"),
      ),
    ).toBe(true);
    // Every line the split added, in order: every line of the file before
    // is still there, in its place.
    const before = BEFORE.split("\n");
    let at = 0;
    const added = AFTER.split("\n").filter((line) => {
      if (line !== before[at]) return true;
      at++;
      return false;
    });
    expect(at).toBe(before.length);
    expect(added.filter((l) => !l.startsWith("subgraph = "))).toEqual([
      "[subgraphs.billing]",
      'description = "Plans, subscriptions and invoices."',
      'uses = ["core"]',
      "",
      "[subgraphs.core]",
      'description = "Accounts, their contacts and tickets, and what was said and promised to them."',
      'exports = ["Account"]',
      "",
      "[subgraphs.usage]",
      'description = "Each account\'s monthly product usage."',
      'uses = ["core"]',
      "",
    ]);
    expect(added.filter((l) => l.startsWith("subgraph = "))).toEqual([
      // The nine types, the rule and the two constraints, in file order.
      'subgraph = "core"',
      'subgraph = "core"',
      'subgraph = "core"',
      'subgraph = "core"',
      'subgraph = "billing"',
      'subgraph = "usage"',
      'subgraph = "billing"',
      'subgraph = "billing"',
      'subgraph = "core"',
      'subgraph = "billing"',
      'subgraph = "billing"',
      'subgraph = "core"',
    ]);
    expect(AFTER.match(/^subgraph = /gm)).toHaveLength(12);
    expect(AFTER).not.toMatch(/\[links\.[a-z_]+\]\nsubgraph/);
    // It parses, and to the same ontology but for membership.
    const doc = parse(AFTER) as Record<string, any>,
      was = parse(BEFORE) as Record<string, any>;
    expect(Object.keys(doc.subgraphs)).toEqual(["billing", "core", "usage"]);
    delete doc.subgraphs;
    for (const kind of ["types", "rules", "constraints"])
      for (const item of Object.values<Record<string, unknown>>(doc[kind]))
        delete item.subgraph;
    expect(doc).toEqual(was);
  });

  it("gives the unsplit file back, byte for byte, without its membership", () => {
    expect(subgraphs.withoutMembership(AFTER)).toBe(BEFORE);
    expect(subgraphs.withoutMembership(BEFORE)).toBe(BEFORE);
    // A split of the split (a re-cut) writes the same file.
    expect(subgraphs.renderSplit(AFTER, cut(acmeFiles, ACME_SPLIT))).toBe(
      AFTER,
    );
  });

  it("places the rule and the constraints the plan leaves out by what they read", () => {
    const placed = cut(acmeFiles, ACME_SPLIT);
    expect(map(placed.homes.rules)).toEqual({ renewal_due: "billing" });
    expect(map(placed.homes.constraints)).toEqual({
      ended_after_started: "billing",
      ticket_closed_after_opened: "core",
    });
    expect(placed.unplaced).toEqual([]);
  });

  it("derives every other home, and its bridges", () => {
    const layout = split(AFTER);
    expect(layout.problems).toEqual([]);
    expect(layout.subgraphs).toEqual([
      {
        name: "billing",
        description: "Plans, subscriptions and invoices.",
        uses: ["core"],
        exports: [],
      },
      {
        name: "core",
        description:
          "Accounts, their contacts and tickets, and what was said and promised to them.",
        uses: [],
        exports: ["Account"],
      },
      {
        name: "usage",
        description: "Each account's monthly product usage.",
        uses: ["core"],
        exports: [],
      },
    ]);
    expect(map(layout.homes.types)).toEqual({
      Account: "core",
      Commitment: "core",
      Contact: "core",
      Conversation: "core",
      Invoice: "billing",
      MonthlyUsage: "usage",
      Plan: "billing",
      Subscription: "billing",
      Ticket: "core",
    });
    expect(map(layout.homes.links)).toEqual({
      attended_by: "core",
      contact_at: "core",
      conversation_with: "core",
      discussed: "core",
      invoice_for: "billing",
      on_plan: "billing",
      promised_to: "core",
      requested_by: "core",
      subscription_of: "billing",
      ticket_for: "core",
      usage_of: "usage",
    });
    expect(layout.bridges).toEqual(["subscription_of", "usage_of"]);
    expect(map(layout.homes.mappings)).toEqual({
      accounts: "core",
      contacts: "core",
      invoices: "billing",
      subscriptions: "billing",
      tickets: "core",
      usage: "usage",
    });
    expect(map(layout.homes.routes)).toEqual({ customer_documents: "core" });
    expect(map(layout.homes.relations)).toEqual({});
    expect(map(layout.homes.rules)).toEqual({ renewal_due: "billing" });
    expect(map(layout.homes.constraints)).toEqual({
      ended_after_started: "billing",
      ticket_closed_after_opened: "core",
    });
    expect(map(layout.homes.enrichments)).toEqual({});
    expect(subgraphs.resolveFile(AFTER).kind).toBe("split");
  });

  it("lists its subgraphs as the WFE does on a version", () => {
    expect(subgraphs.subgraphsOf(split(AFTER))).toEqual([
      {
        name: "billing",
        description: "Plans, subscriptions and invoices.",
        types: 3,
      },
      {
        name: "core",
        description:
          "Accounts, their contacts and tickets, and what was said and promised to them.",
        types: 5,
      },
      {
        name: "usage",
        description: "Each account's monthly product usage.",
        types: 1,
      },
    ]);
  });

  it("gives a mapping or route that writes into two subgraphs, or none, no home", () => {
    // usage's mapping also fills Account (core): it spans.
    const spanning = replaced(
      MAPPINGS,
      '[mappings.usage.bind.account]\ntype = "Account"\nkey = { account_id = { field = "account_id", transform = ["upper"] } }\n',
      '[mappings.usage.bind.account]\ntype = "Account"\nkey = { account_id = { field = "account_id", transform = ["upper"] } }\nprops = { segment = "segment" }\n',
    );
    expect(split(AFTER, spanning).homes.mappings.get("usage")).toBeNull();
    // A route that only resolves types writes nothing.
    const resolving =
      MAPPINGS +
      '\n[extractions.mentions]\ndocuments = "all"\n\n[extractions.mentions.types.Contact]\n';
    expect(split(AFTER, resolving).homes.routes.get("mentions")).toBeNull();
    // An enrichment lives with its type.
    const enriched =
      MAPPINGS +
      '\n[enrichments.people]\ntype = "Contact"\nclues = { email = "email" }\nprops = { title = "job_title" }\n';
    expect(map(split(AFTER, enriched).homes.enrichments)).toEqual({
      people: "core",
    });
  });
});

describe("the structural errors, each with the engine's sentence", () => {
  const one = (
    toml: string,
    boundary: string,
    itemId: string | null,
    message: string,
  ) =>
    expect(problems(toml)).toContainEqual({
      code: "Validation",
      boundary,
      itemId,
      message,
    });
  const boundaries = (toml: string) => problems(toml).map((p) => p.boundary);

  it("subgraph_name", () => {
    const toml = replaced(AFTER, "[subgraphs.usage]", "[subgraphs.Usage]");
    one(
      toml,
      "subgraph_name",
      "subgraph.Usage",
      "subgraph `Usage` is not a valid name: a lower-case letter, then lower-case letters, digits or `_`, at most 64 bytes, and not `all`, `auto`, `bridges`, `default`, `foundry`, `none` or `foundry_…`",
    );
    // The type that named `usage` now names nothing declared.
    expect(problems(toml).map((p) => [p.boundary, p.itemId])).toEqual([
      ["subgraph_name", "subgraph.Usage"],
      ["unknown_subgraph", "type.MonthlyUsage"],
    ]);
    for (const reserved of ["all", "bridges", "foundry_x"])
      expect(
        boundaries(
          `[subgraphs.${reserved}]\ndescription = "x"\n\n[types.A]\nsubgraph = "${reserved}"\n`,
        ),
      ).toEqual(["subgraph_name"]);
  });

  it("too_many_subgraphs", () => {
    const more = Array.from(
      { length: 14 },
      (_, i) => `[subgraphs.extra_${i}]\ndescription = "More."\n`,
    ).join("\n");
    expect(
      problems(
        replaced(AFTER, "[subgraphs.billing]", `${more}\n[subgraphs.billing]`),
      ),
    ).toEqual([
      {
        code: "Validation",
        boundary: "too_many_subgraphs",
        itemId: null,
        message: "17 subgraphs: an ontology has at most 16; merge some",
      },
    ]);
    // Sixteen are allowed.
    const sixteen = Array.from(
      { length: 13 },
      (_, i) => `[subgraphs.extra_${i}]\ndescription = "More."\n`,
    ).join("\n");
    expect(
      problems(
        replaced(
          AFTER,
          "[subgraphs.billing]",
          `${sixteen}\n[subgraphs.billing]`,
        ),
      ),
    ).toEqual([]);
  });

  it("subgraph_description_empty", () => {
    for (const description of ['" "', '""', '"\\t"'])
      expect(
        problems(
          replaced(
            AFTER,
            'description = "Each account\'s monthly product usage."',
            `description = ${description}`,
          ),
        ),
      ).toEqual([
        {
          code: "Validation",
          boundary: "subgraph_description_empty",
          itemId: "subgraph.usage",
          message:
            "subgraph `usage` has no description: say what it holds in a sentence or two",
        },
      ]);
  });

  it("subgraph_description_too_long, counted in bytes after trimming", () => {
    const described = (d: string) =>
      problems(
        replaced(
          AFTER,
          'description = "Each account\'s monthly product usage."',
          `description = "${d}"`,
        ),
      );
    expect(described("a".repeat(241))).toEqual([
      {
        code: "Validation",
        boundary: "subgraph_description_too_long",
        itemId: "subgraph.usage",
        message: "subgraph `usage`'s description is 241 bytes: keep it to 240",
      },
    ]);
    expect(described(`  ${"a".repeat(240)}  `)).toEqual([]);
    expect(described("é".repeat(120))).toEqual([]);
    expect(described("é".repeat(121)).map((p) => p.message)).toEqual([
      "subgraph `usage`'s description is 242 bytes: keep it to 240",
    ]);
  });

  it("unknown_use", () =>
    expect(
      problems(
        replaced(
          AFTER,
          '[subgraphs.billing]\ndescription = "Plans, subscriptions and invoices."\nuses = ["core"]',
          '[subgraphs.billing]\ndescription = "Plans, subscriptions and invoices."\nuses = ["cor"]',
        ),
      ),
    ).toEqual([
      {
        code: "Validation",
        boundary: "unknown_use",
        itemId: "subgraph.billing",
        message:
          "subgraph `billing` uses `cor`, which is not declared: declare `[subgraphs.cor]`, or take it out of `uses`",
      },
    ]));

  it("uses_itself, which is no loop", () =>
    expect(
      problems(
        replaced(
          AFTER,
          '[subgraphs.billing]\ndescription = "Plans, subscriptions and invoices."\nuses = ["core"]',
          '[subgraphs.billing]\ndescription = "Plans, subscriptions and invoices."\nuses = ["billing", "core", "billing"]',
        ),
      ),
    ).toEqual([
      {
        code: "Validation",
        boundary: "uses_itself",
        itemId: "subgraph.billing",
        message:
          "subgraph `billing` uses itself: take `billing` out of its `uses`",
      },
    ]));

  it("uses_cycle: one finding, the first loop in name order", () => {
    expect(
      problems(
        replaced(
          AFTER,
          'exports = ["Account"]',
          'uses = ["billing"]\nexports = ["Account"]',
        ),
      ),
    ).toEqual([
      {
        code: "Validation",
        boundary: "uses_cycle",
        itemId: "subgraph.billing",
        message:
          "subgraphs use each other in a loop: billing -> core -> billing: drop one `uses`, or move what both need into a subgraph that uses neither",
      },
    ]);
    // A longer loop, and a second one that is not reported.
    const looped = [
      ["a", '"c"'],
      ["b", '"a"'],
      ["c", '"b"'],
      ["x", '"y"'],
      ["y", '"x"'],
    ]
      .map(
        ([s, uses]) =>
          `[subgraphs.${s}]\ndescription = "x"\nuses = [${uses}]\n`,
      )
      .join("\n");
    expect(problems(looped).map((p) => [p.itemId, p.message])).toEqual([
      [
        "subgraph.a",
        "subgraphs use each other in a loop: a -> c -> b -> a: drop one `uses`, or move what both need into a subgraph that uses neither",
      ],
    ]);
  });

  it("export_not_type", () =>
    expect(
      problems(
        replaced(AFTER, 'exports = ["Account"]', 'exports = ["Acount"]'),
      ),
    ).toEqual([
      {
        code: "Validation",
        boundary: "export_not_type",
        itemId: "subgraph.core",
        message:
          "subgraph `core` exports `Acount`, which is not a type: export only types",
      },
    ]));

  it("export_elsewhere", () =>
    expect(
      problems(
        replaced(
          AFTER,
          '[subgraphs.billing]\ndescription = "Plans, subscriptions and invoices."\nuses = ["core"]',
          '[subgraphs.billing]\ndescription = "Plans, subscriptions and invoices."\nuses = ["core"]\nexports = ["Account"]',
        ),
      ),
    ).toEqual([
      {
        code: "Validation",
        boundary: "export_elsewhere",
        itemId: "subgraph.billing",
        message:
          "subgraph `billing` exports `Account`, which belongs to subgraph `core`: export it from `core`, or move `Account` to `billing`",
      },
    ]));

  it("unknown_subgraph", () => {
    expect(
      problems(
        replaced(
          AFTER,
          '[types.Plan]\nsubgraph = "billing"',
          '[types.Plan]\nsubgraph = "biling"',
        ),
      ),
    ).toEqual([
      {
        code: "Validation",
        boundary: "unknown_subgraph",
        itemId: "type.Plan",
        message:
          "type `Plan` names subgraph `biling`, which is not declared: declare `[subgraphs.biling]`, or name one of billing, core, usage",
      },
    ]);
    expect(
      problems(
        replaced(
          AFTER,
          '[constraints.ended_after_started]\nsubgraph = "billing"',
          '[constraints.ended_after_started]\nsubgraph = "Billing"',
        ),
      ).map((p) => [p.itemId, p.message]),
    ).toEqual([
      [
        "constraint.ended_after_started",
        "constraint `ended_after_started` names subgraph `Billing`, which is not declared: declare `[subgraphs.Billing]`, or name one of billing, core, usage",
      ],
    ]);
  });

  it("no_subgraph", () => {
    expect(
      problems(
        replaced(
          AFTER,
          '[types.Plan]\nsubgraph = "billing"\n',
          "[types.Plan]\n",
        ),
      ),
    ).toEqual([
      {
        code: "Validation",
        boundary: "no_subgraph",
        itemId: "type.Plan",
        message:
          'type `Plan` has no `subgraph`: every type, relation, rule and constraint names one once the ontology declares subgraphs; add `subgraph = "<name>"`',
      },
    ]);
    // A relation, a rule and a constraint must each name one too; a link
    // never does.
    const bare =
      '[subgraphs.core]\ndescription = "x"\n\n[relations.near]\ndescription = "x"\n\n[rules.r]\ndescription = "x"\ndatalog = "p(a) :- q(a)."\n\n[constraints.c]\ndescription = "x"\nseverity = "warn"\ndatalog = "violation(a) :- q(a)."\n\n[links.l]\nfrom = "A"\nto = "A"\n';
    expect(problems(bare).map((p) => [p.boundary, p.itemId])).toEqual([
      ["no_subgraph", "relation.near"],
      ["no_subgraph", "rule.r"],
      ["no_subgraph", "constraint.c"],
    ]);
  });

  it("lists errors with no item first, then by item, then in the table's order", () => {
    const many = Array.from(
      { length: 15 },
      (_, i) => `[subgraphs.extra_${i}]\ndescription = "More."\n`,
    ).join("\n");
    const toml = replaced(
      replaced(
        replaced(AFTER, "[subgraphs.billing]", `${many}\n[subgraphs.billing]`),
        'exports = ["Account"]',
        'uses = ["core", "nowhere"]\nexports = ["Account", "Nothing"]',
      ),
      '[types.Plan]\nsubgraph = "billing"\n',
      "[types.Plan]\n",
    );
    expect(problems(toml).map((p) => [p.itemId, p.boundary])).toEqual([
      [null, "too_many_subgraphs"],
      ["subgraph.core", "unknown_use"],
      ["subgraph.core", "uses_itself"],
      ["subgraph.core", "export_not_type"],
      ["type.Plan", "no_subgraph"],
    ]);
  });
});

describe("a partition of the contracts draft", () => {
  const one: OntologyPartition = {
    subgraphs: { core: { description: "All of it." } },
    homes: { types: { Contract: "core", Customer: "core", Invoice: "core" } },
  };
  const homes = (plan: OntologyPartition, files = contractsFiles) => {
    const r = cut(files, plan);
    return {
      relations: map(r.homes.relations),
      rules: map(r.homes.rules),
      constraints: map(r.homes.constraints),
      unplaced: r.unplaced,
    };
  };

  it("of one subgraph places everything there, a relation only a rule derives too", () =>
    expect(homes(one)).toEqual({
      relations: { co_signed: "core" },
      rules: {
        co_signers: "core",
        contract_invoices: "core",
        invoiced: "core",
        under_contract: "core",
      },
      constraints: { invoice_under_contract: "core" },
      unplaced: [],
    }));

  it("places what a first cut leaves out with what must share its home", () =>
    // co_signers derives co_signed and reads signed_with (core);
    // under_contract goes with the constraint that reads its predicate and
    // billed_to (billing, which uses core).
    expect(homes(CONTRACTS_SPLIT)).toEqual({
      relations: { co_signed: "core" },
      rules: {
        co_signers: "core",
        contract_invoices: "billing",
        invoiced: "billing",
        under_contract: "billing",
      },
      constraints: { invoice_under_contract: "billing" },
      unplaced: [],
    }));

  it("lets a constraint placed by hand force the rule whose predicate it reads", () =>
    expect(
      homes({
        ...CONTRACTS_SPLIT,
        homes: {
          ...CONTRACTS_SPLIT.homes,
          constraints: { invoice_under_contract: "core" },
        },
      }),
    ).toMatchObject({
      rules: { under_contract: "core", contract_invoices: "billing" },
      constraints: { invoice_under_contract: "core" },
    }));

  it("lets a rule placed by hand force the constraint that reads its predicate", () =>
    expect(
      homes({
        ...CONTRACTS_SPLIT,
        homes: {
          ...CONTRACTS_SPLIT.homes,
          rules: { under_contract: "core" },
        },
      }),
    ).toMatchObject({
      rules: { under_contract: "core" },
      constraints: { invoice_under_contract: "core" },
    }));

  it("puts a rule that reads two subgraphs, neither using the other, in the first by name", () =>
    expect(
      homes({
        subgraphs: {
          core: { description: "Customers and contracts." },
          billing: { description: "Invoices." },
        },
        homes: CONTRACTS_SPLIT.homes,
      }),
    ).toMatchObject({
      rules: {
        co_signers: "core",
        contract_invoices: "billing",
        invoiced: "billing",
        under_contract: "billing",
      },
      constraints: { invoice_under_contract: "billing" },
      unplaced: [],
    }));

  it("leaves a relation nothing names unplaced, and puts one a rule reads beside that rule", () => {
    const unused = {
      ...contractsFiles,
      ontologyToml:
        contracts.ontology_toml +
        '\n[relations.unused]\ndescription = "Nothing implies or derives it."\n',
    };
    expect(homes(CONTRACTS_SPLIT, unused).unplaced).toEqual([
      { kind: "relations", name: "unused" },
    ]);
    expect(homes(CONTRACTS_SPLIT, unused).relations).toEqual({
      co_signed: "core",
    });
    // With one subgraph even that one is placed.
    expect(homes(one, unused).relations).toEqual({
      co_signed: "core",
      unused: "core",
    });
    const read = {
      ...unused,
      ontologyToml:
        unused.ontologyToml +
        '\n[rules.paired]\ndescription = "Customers the unused relation pairs."\ndatalog = "paired(c) :- unused(c, d), Customer(c)."\n',
    };
    expect(homes(CONTRACTS_SPLIT, read)).toMatchObject({
      relations: { co_signed: "core", unused: "core" },
      rules: { paired: "core" },
      unplaced: [],
    });
  });

  it("puts a relation with the links that imply it, and with the relations that declare it", () => {
    const implied = {
      ...contractsFiles,
      ontologyToml:
        contracts.ontology_toml.replace(
          '[links.billed_to]\nfrom = "Invoice"',
          '[links.billed_to]\nimplies = ["owes"]\nfrom = "Invoice"',
        ) +
        '\n[relations.owes]\ndescription = "One owes the other."\n\n[relations.owed_by]\ndescription = "The other way round."\ninverse_of = "owes"\n',
    };
    expect(homes(CONTRACTS_SPLIT, implied).relations).toEqual({
      co_signed: "core",
      owed_by: "billing",
      owes: "billing",
    });
  });

  it("keeps the home a split parent gave a rule the re-cut leaves out", () => {
    // The parent: under_contract and its constraint placed in core by hand.
    const parent = {
      ...contractsFiles,
      ontologyToml: subgraphs.renderSplit(
        contracts.ontology_toml,
        cut(contractsFiles, {
          ...CONTRACTS_SPLIT,
          homes: {
            ...CONTRACTS_SPLIT.homes,
            rules: { under_contract: "core" },
          },
        }),
      ),
    };
    expect(homes(CONTRACTS_SPLIT, parent)).toMatchObject({
      rules: { under_contract: "core", invoiced: "billing" },
      constraints: { invoice_under_contract: "core" },
    });
    // A re-cut that drops the subgraph an item lived in places it afresh.
    expect(homes(one, parent).rules).toMatchObject({ under_contract: "core" });
    expect(
      homes(
        {
          subgraphs: {
            all_of_it: { description: "Everything." },
            later: { description: "Nothing yet." },
          },
          homes: {
            types: {
              Contract: "all_of_it",
              Customer: "all_of_it",
              Invoice: "all_of_it",
            },
          },
        },
        parent,
      ).rules,
    ).toEqual({
      co_signers: "all_of_it",
      contract_invoices: "all_of_it",
      invoiced: "all_of_it",
      under_contract: "all_of_it",
    });
  });

  it("refuses names the version lacks, a type left out and 17 subgraphs, before it places anything", () => {
    const refused = (plan: OntologyPartition) => {
      const r = subgraphs.resolvePlan(contractsFiles, plan);
      return r.kind === "refused" ? r.problems : [];
    };
    expect(
      refused({
        ...CONTRACTS_SPLIT,
        homes: {
          types: { ...CONTRACTS_SPLIT.homes.types, Acount: "core" },
          rules: { no_such_rule: "core" },
          relations: { no_such_relation: "billing" },
          constraints: { no_such_constraint: "billing" },
        },
      }),
    ).toEqual([
      {
        code: "InvalidEdit",
        boundary: "plan_unknown_item",
        itemId: "type.Acount",
        message:
          "the partition names type `Acount`, which this version does not have: take it out of `homes.types`",
      },
      {
        code: "InvalidEdit",
        boundary: "plan_unknown_item",
        itemId: "relation.no_such_relation",
        message:
          "the partition names relation `no_such_relation`, which this version does not have: take it out of `homes.relations`",
      },
      {
        code: "InvalidEdit",
        boundary: "plan_unknown_item",
        itemId: "rule.no_such_rule",
        message:
          "the partition names rule `no_such_rule`, which this version does not have: take it out of `homes.rules`",
      },
      {
        code: "InvalidEdit",
        boundary: "plan_unknown_item",
        itemId: "constraint.no_such_constraint",
        message:
          "the partition names constraint `no_such_constraint`, which this version does not have: take it out of `homes.constraints`",
      },
    ]);
    expect(
      refused({
        ...CONTRACTS_SPLIT,
        homes: { types: { Contract: "core", Customer: "nowhere" } },
      }).map((p) => [p.code, p.boundary, p.itemId]),
    ).toEqual([
      // core exports Customer, whose own home is the error.
      ["Validation", "unknown_subgraph", "type.Customer"],
      ["Validation", "no_subgraph", "type.Invoice"],
    ]);
    const seventeen = Object.fromEntries(
      Array.from({ length: 17 }, (_, i) => [
        `s${i}`,
        { description: "One of too many." },
      ]),
    );
    expect(
      refused({
        subgraphs: seventeen,
        homes: { types: { Contract: "s0", Customer: "s0", Invoice: "s0" } },
      }),
    ).toEqual([
      {
        code: "InvalidEdit",
        boundary: "too_many_subgraphs",
        itemId: null,
        message: "17 subgraphs: an ontology has at most 16; merge some",
      },
    ]);
    // A plan from somewhere that checks no shape never throws.
    for (const hostile of [
      {},
      { subgraphs: 3, homes: [] },
      { subgraphs: { core: 3 }, homes: { types: { Contract: 3 } } },
      JSON.parse(
        '{"subgraphs":{"__proto__":{"description":"x"}},"homes":null}',
      ),
    ])
      expect(
        subgraphs.resolvePlan(
          contractsFiles,
          hostile as unknown as OntologyPartition,
        ).kind,
      ).toBe("refused");
  });
});

describe("rendering", () => {
  it("writes strings as the engine's renderer does", () => {
    const cases: [string, string][] = [
      ["Plans and invoices.", '"Plans and invoices."'],
      ["Each account's usage.", '"Each account\'s usage."'],
      ['The "core" accounts.', "'The \"core\" accounts.'"],
      ["C:\\accounts", "'C:\\accounts'"],
      ["Café, naïve, 日本", '"Café, naïve, 日本"'],
      ["tab\there", '"tab\\there"'],
      ['it\'s "core"', '"""it\'s "core""""'],
      ["it's C:\\core", "'''it's C:\\core'''"],
      ['it\'s "C:\\core"', "'''it's \"C:\\core\"'''"],
      ["'''\\", "\"'''\\\\\""],
      ["two\nlines", '"""\ntwo\nlines"""'],
      ["bell\u0007", '"bell\\u0007"'],
      ['a """" b \'', "'''a \"\"\"\" b ''''"],
      // Neither multi-line form takes it: every quote is escaped.
      ['a """" b \'\'\'', '"a \\"\\"\\"\\" b \'\'\'"'],
      // Over two lines, a third quote in a row is.
      ['a """" b \'\'\'\nc', '"""\na ""\\"" b \'\'\'\nc"""'],
      ["", '""'],
    ];
    for (const [value, written] of cases) {
      expect(subgraphs.tomlString(value)).toBe(written);
      // And TOML reads it back.
      expect(parse(`v = ${written}\n`).v).toBe(value);
    }
  });

  it("renders descriptions with quotes, a backslash and other alphabets so they read back", () => {
    const plan: OntologyPartition = {
      subgraphs: {
        a_quotes: { description: 'The "contract" side.' },
        b_both: { description: 'It\'s the "billing" side.' },
        c_slash: { description: "Paths like C:\\billing." },
        d_accent: { description: "Clients et contrats signés." },
      },
      homes: {
        types: {
          Contract: "a_quotes",
          Customer: "a_quotes",
          Invoice: "a_quotes",
        },
      },
    };
    const text = subgraphs.renderSplit(
      contracts.ontology_toml,
      cut(contractsFiles, plan),
    );
    expect(text).toContain("description = 'The \"contract\" side.'");
    expect(text).toContain('description = """It\'s the "billing" side."""');
    expect(text).toContain("description = 'Paths like C:\\billing.'");
    expect(text).toContain('description = "Clients et contrats signés."');
    expect(
      split(text, contracts.mappings_toml).subgraphs.map((s) => s.description),
    ).toEqual(Object.values(plan.subgraphs).map((s) => s.description));
    expect(subgraphs.withoutMembership(text)).toBe(contracts.ontology_toml);
  });

  it("writes a file the engine did not render from its parsed form: valid, not canonical", () => {
    // Inline tables: no `[types.Order]` header to put the line under.
    const inline =
      'version = "draft"\ntypes = { Order = { description = "A purchase." } }\n';
    const text = subgraphs.renderSplit(
      inline,
      cut(
        { ontologyToml: inline, mappingsToml: "" },
        {
          subgraphs: { core: { description: "Orders." } },
          homes: { types: { Order: "core" } },
        },
      ),
    );
    const layout = split(text, "");
    expect(layout.problems).toEqual([]);
    expect(map(layout.homes.types)).toEqual({ Order: "core" });
  });

  it("leaves a property named `subgraph` alone", () => {
    const toml =
      '[subgraphs.core]\ndescription = "Orders."\n\n[types.Order]\nsubgraph = "core"\ndescription = "A purchase."\n\n[types.Order.props]\nsubgraph = "string"\n';
    expect(subgraphs.withoutMembership(toml)).toBe(
      '[types.Order]\ndescription = "A purchase."\n\n[types.Order.props]\nsubgraph = "string"\n',
    );
  });
});

describe("a rule's names", () => {
  it("are the predicates it derives and reads, never a string, a comment or a property", () => {
    expect(
      subgraphs.datalogNames(
        "covers(k, i) :- signed_with(k, c), billed_to(i, c).",
      ),
    ).toEqual({ heads: ["covers"], reads: ["signed_with", "billed_to"] });
    expect(
      subgraphs.datalogNames(
        'renewal_due(s) :- Subscription(s), s.status != "canceled(x)", s.current_term_end != null, s.current_term_end <= today + 90d.',
      ),
    ).toEqual({ heads: ["renewal_due"], reads: ["Subscription"] });
    expect(
      subgraphs.datalogNames(
        'late(i) :- Invoice (i), i.due_on < date("2027-01-01"), not paid(i). % was(i) :- old(i).\nlate(i) :- Invoice(i), i.note = "a \\" quote. b(", overdue(i).',
      ),
    ).toEqual({ heads: ["late"], reads: ["Invoice", "paid", "overdue"] });
    expect(subgraphs.datalogNames("")).toEqual({ heads: [], reads: [] });
    expect(subgraphs.datalogNames("no rule here")).toEqual({
      heads: [],
      reads: [],
    });
  });
});

describe("a version read through one subgraph", () => {
  const bundle = readAgentBundle({
    ...acme,
    ontology_toml: AFTER,
    draft: {
      ...acme.draft,
      ontology_toml: AFTER,
    },
  });
  const names = (list: { name: string }[]) => list.map((x) => x.name);
  const view = (name: string) => {
    const chosen = subgraphs.subgraphParam(bundle.layout, name);
    if (!chosen) throw new Error(`no subgraph ${name}`);
    const shown = subgraphs.viewBundle(bundle, chosen);
    if (!shown.ontology.ok || !shown.mappings.ok || !shown.routes.ok)
      throw new Error("unparsed");
    return {
      shown,
      ontology: shown.ontology.value,
      mappings: names(shown.mappings.value),
      routes: names(shown.routes.value),
    };
  };

  it("is the bundle itself for all of it, and for a whole version", () => {
    expect(subgraphs.viewBundle(bundle, null)).toBe(bundle);
    const whole = readAgentBundle(acme);
    expect(whole.layout).toEqual({ kind: "whole" });
    expect(subgraphs.viewBundle(whole, subgraphs.subgraphName("billing"))).toBe(
      whole,
    );
  });

  it("holds what is homed there, and the bridges that end there", () => {
    const billing = view("billing");
    expect(names(billing.ontology.types)).toEqual([
      "Invoice",
      "Plan",
      "Subscription",
    ]);
    expect(names(billing.ontology.links)).toEqual([
      "invoice_for",
      "on_plan",
      "subscription_of",
    ]);
    expect(names(billing.ontology.rules)).toEqual(["renewal_due"]);
    expect(names(billing.ontology.constraints)).toEqual([
      "ended_after_started",
    ]);
    expect(billing.mappings).toEqual(["invoices", "subscriptions"]);
    expect(billing.routes).toEqual([]);

    const core = view("core");
    expect(names(core.ontology.types)).toHaveLength(5);
    // Its seven links and both bridges, which end at Account.
    expect(names(core.ontology.links)).toEqual([
      "attended_by",
      "contact_at",
      "conversation_with",
      "discussed",
      "promised_to",
      "requested_by",
      "subscription_of",
      "ticket_for",
      "usage_of",
    ]);
    expect(names(core.ontology.rules)).toEqual([]);
    expect(names(core.ontology.constraints)).toEqual([
      "ticket_closed_after_opened",
    ]);
    expect(core.mappings).toEqual(["accounts", "contacts", "tickets"]);
    expect(core.routes).toEqual(["customer_documents"]);

    const usage = view("usage");
    expect(names(usage.ontology.types)).toEqual(["MonthlyUsage"]);
    expect(names(usage.ontology.links)).toEqual(["usage_of"]);
    expect(usage.mappings).toEqual(["usage"]);

    // At All a bridge shows once, and nothing is left out.
    if (!bundle.ontology.ok) throw new Error("unparsed");
    expect(
      names(bundle.ontology.value.links).filter((l) => l === "subscription_of"),
    ).toHaveLength(1);
    expect(bundle.ontology.value.types).toHaveLength(9);
  });

  it("keeps the files, the layout, the gaps and what was left out whole", () => {
    const { shown } = view("usage");
    expect(shown.ontologyToml).toBe(AFTER);
    expect(shown.layout).toBe(bundle.layout);
    expect(shown.gaps).toBe(bundle.gaps);
    expect(shown.leftOut).toBe(bundle.leftOut);
    expect(shown.items).toBe(bundle.items);
    // Its questions are the ones whose path names something it shows.
    expect(bundle.competency.length).toBeGreaterThan(shown.competency.length);
    expect(shown.competency.length).toBeGreaterThan(0);
    for (const q of shown.competency)
      expect(
        q.path.some((step) =>
          ["MonthlyUsage", "usage_of"].includes(step.replace(/^<|>$/g, "")),
        ),
      ).toBe(true);
  });

  it("reads `?subgraph=` as a subgraph the layout declares, or as none", () => {
    expect(subgraphs.subgraphParam(bundle.layout, "billing")).toBe("billing");
    expect(subgraphs.subgraphParam(bundle.layout, "support")).toBeNull();
    expect(subgraphs.subgraphParam(bundle.layout, "")).toBeNull();
    expect(subgraphs.subgraphParam(bundle.layout, null)).toBeNull();
    expect(subgraphs.subgraphParam(bundle.layout, "__proto__")).toBeNull();
    expect(subgraphs.subgraphParam({ kind: "whole" }, "billing")).toBeNull();
  });
});

describe("the boundary codes", () => {
  it("are the contract's 30, each with a sentence and a finding code", () => {
    expect(subgraphs.BOUNDARY_CODES).toHaveLength(30);
    expect(new Set(subgraphs.BOUNDARY_CODES).size).toBe(30);
    expect(Object.keys(subgraphs.MESSAGES)).toEqual(subgraphs.BOUNDARY_CODES);
    expect(
      subgraphs.BOUNDARY_CODES.filter(
        (c) => subgraphs.CODES[c] === "InvalidEdit",
      ),
    ).toEqual(["plan_unknown_item", "plan_unplaced"]);
  });
});
