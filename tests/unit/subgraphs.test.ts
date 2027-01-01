import { readFileSync } from "node:fs";
import { parse } from "smol-toml";
import { describe, expect, it } from "vitest";
import acme from "../../backend/onboarding/sample/acme.json";
import contracts from "../../mock/fixtures/agent-bundle-contracts.json";
import {
  ACME_REFUSED,
  ACME_SPLIT,
  CONTRACTS_SPLIT,
} from "../../mock/fixtures/subgraphs";
import { AGENT_CONTRACT_VERSION } from "../../mock/agent-contract";
import { readAgentBundle } from "@/web/areas/ontology/model";
import * as subgraphs from "@/web/areas/ontology/subgraphs";
import type { BoundaryCode, OntologyPartition } from "@/shared/wfe";

// The site's port of the engine's subgraph grammar (contract 4.47.0),
// against cases written by hand from the contract: the worked ontology (the
// sample company's draft, split in three), one file per structural error
// with the engine's exact sentence, and how a partition places what it
// leaves out; then the engine's own case table (contract 3.6,
// tests/unit/__fixtures__/subgraph-cases.json), which the port must
// reproduce exactly.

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

/**
 * Everything wrong with a file's subgraphs, which a split layout carries
 * too: its structural errors, which alone are what resolveFile refuses it
 * for, else its crossings.
 */
function problems(ontologyToml: string, mappingsToml = MAPPINGS) {
  const found = subgraphs.checkFile(ontologyToml, mappingsToml);
  const file = subgraphs.resolveFile(ontologyToml);
  if (file.kind === "refused") expect(file.problems).toEqual(found);
  else if (file.kind === "split")
    expect(
      subgraphs.crossings(file.resolved, ontologyToml, mappingsToml),
    ).toEqual(found);
  const layout = subgraphs.layoutOf(ontologyToml, mappingsToml);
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
      `[subgraphs.core]\ndescription = "x"\nnot toml [\n`,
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
        // A table that names no subgraph declares none: nothing may name it.
      ).toEqual(["subgraph_name", "unknown_subgraph"]);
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
      ["back\bspace", '"back\\bspace"'],
      ["form\ffeed", '"form\\ffeed"'],
      ["cr\rhere", '"cr\\rhere"'],
      ["del\u007f", '"del\\u007F"'],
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
    expect(subgraphs.withoutMembership(text)).toBe(
      subgraphs.canonicalOntology(contracts.ontology_toml),
    );
  });

  it("writes a file as the engine renders a draft: its tables and keys in order, no comment, no default", () => {
    // Every file the engine renders comes back byte for byte.
    expect(subgraphs.canonicalOntology(BEFORE)).toBe(BEFORE);
    expect(subgraphs.canonicalOntology(AFTER)).toBe(AFTER);
    const written = [
      'version = "draft"',
      "# a comment",
      "[relations.near]",
      'description = "Near."',
      "symmetric = true",
      "transitive = false",
      "[links.in]",
      'to = "B"',
      'from = "A"',
      'description = "In."',
      'cardinality = "many"',
      "required = false",
      'implies = ["near", "close"]',
      'chain = [["b", "c"], ["a", "z"]]',
      "props = {}",
      "[types.B]",
      'description = "B."',
      'props = { to = "string", amount = "decimal", "two words" = "string" }',
      "names = []",
      'key = ["to"]',
      "[types.A]",
      'description = "A."',
      "",
    ].join("\n");
    expect(subgraphs.canonicalOntology(written)).toBe(
      [
        'version = "draft"',
        "",
        "[types.A]",
        'description = "A."',
        "",
        "[types.B]",
        'description = "B."',
        'props = { to = "string", amount = "decimal", "two words" = "string" }',
        'key = ["to"]',
        "",
        "[links.in]",
        'from = "A"',
        'to = "B"',
        'description = "In."',
        'implies = ["close", "near"]',
        'chain = [["a", "z"], ["b", "c"]]',
        "",
        "[relations.near]",
        'description = "Near."',
        "symmetric = true",
        "",
      ].join("\n"),
    );
    // A table of tables at a table's top is a line each; anything else
    // inline, in order.
    expect(
      subgraphs.canonicalOntology(
        '[rules.r]\ndatalog = "r(x) :- A(x)."\nwhen = [{ b = 1, a = true }]\ndescription = "R."\nlimits = [1, 2.5]\nnone = [{}]\n',
      ),
    ).toBe(
      '\n[rules.r]\ndescription = "R."\ndatalog = "r(x) :- A(x)."\nlimits = [1, 2.5]\nnone = [\n  {},\n]\nwhen = [\n  { a = true, b = 1 },\n]\n',
    );
  });

  it("writes a file the engine did not render as the engine renders it", () => {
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
    expect(text).toBe(
      'version = "draft"\n\n[subgraphs.core]\ndescription = "Orders."\n\n[types.Order]\nsubgraph = "core"\ndescription = "A purchase."\n',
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

describe("a split version drawn by subgraph", () => {
  const bundle = readAgentBundle({ ...acme, ontology_toml: AFTER });
  const name = (raw: string) => {
    const chosen = subgraphs.subgraphParam(bundle.layout, raw);
    if (!chosen) throw new Error(`no subgraph ${raw}`);
    return chosen;
  };

  it("is a card for each subgraph, joined where bridges join them", () => {
    expect(subgraphs.subgraphGraph(bundle)).toEqual({
      nodes: [
        {
          name: "billing",
          description: "Plans, subscriptions and invoices.",
          uses: ["core"],
          exports: [],
          types: ["Invoice", "Plan", "Subscription"],
        },
        {
          name: "core",
          description:
            "Accounts, their contacts and tickets, and what was said and promised to them.",
          uses: [],
          exports: ["Account"],
          types: ["Account", "Commitment", "Contact", "Conversation", "Ticket"],
        },
        {
          name: "usage",
          description: "Each account's monthly product usage.",
          uses: ["core"],
          exports: [],
          types: ["MonthlyUsage"],
        },
      ],
      // From the subgraph that uses the other, whichever way the link runs.
      edges: [
        { from: "billing", to: "core", bridges: ["subscription_of"] },
        { from: "usage", to: "core", bridges: ["usage_of"] },
      ],
    });
  });

  it("joins two subgraphs once, however many bridges they share", () => {
    // Invoice and Contract in billing: billed_to and signed_with both cross.
    // (The contracts route then writes into both, which is its own error.)
    const two = readAgentBundle({
      ...contracts,
      ontology_toml: subgraphs.renderSplit(
        contracts.ontology_toml,
        cut(contractsFiles, {
          subgraphs: {
            core: { description: "Customers.", exports: ["Customer"] },
            billing: { description: "What they owe.", uses: ["core"] },
          },
          homes: {
            types: {
              Contract: "billing",
              Customer: "core",
              Invoice: "billing",
            },
          },
        }),
      ),
    });
    expect(subgraphs.subgraphGraph(two)?.edges).toEqual([
      { from: "billing", to: "core", bridges: ["billed_to", "signed_with"] },
    ]);
    expect(
      subgraphs.stubsOf(two, subgraphs.subgraphParam(two.layout, "billing")!),
    ).toEqual([{ type: "Customer", subgraph: "core" }]);
  });

  it("draws one subgraph with the exported types its own bridges reach", () => {
    expect(subgraphs.stubsOf(bundle, name("billing"))).toEqual([
      { type: "Account", subgraph: "core" },
    ]);
    expect(subgraphs.stubsOf(bundle, name("usage"))).toEqual([
      { type: "Account", subgraph: "core" },
    ]);
    // Both bridges end in core, and neither is core's: it reaches nothing.
    expect(subgraphs.stubsOf(bundle, name("core"))).toEqual([]);
  });

  it("lists the types a subgraph reaches once each, by name", () => {
    // Tickets in a subgraph of their own: ticket_for ends at Account,
    // requested_by at Contact, and discussed starts at Conversation, all
    // core's.
    const support = readAgentBundle({
      ...acme,
      ontology_toml: subgraphs.renderSplit(
        BEFORE,
        cut(acmeFiles, {
          subgraphs: {
            core: {
              description: "Everything but tickets.",
              exports: ["Contact", "Account"],
            },
            support: { description: "Tickets.", uses: ["core"] },
          },
          homes: {
            types: {
              ...Object.fromEntries(
                Object.keys(ACME_SPLIT.homes.types).map((t) => [t, "core"]),
              ),
              Ticket: "support",
            },
          },
        }),
      ),
    });
    expect(
      subgraphs.stubsOf(
        support,
        subgraphs.subgraphParam(support.layout, "support")!,
      ),
    ).toEqual([
      { type: "Account", subgraph: "core" },
      { type: "Contact", subgraph: "core" },
      { type: "Conversation", subgraph: "core" },
    ]);
    expect(subgraphs.subgraphGraph(support)?.edges).toEqual([
      {
        from: "support",
        to: "core",
        bridges: ["discussed", "requested_by", "ticket_for"],
      },
    ]);
  });

  it("has nothing to draw by subgraph for a whole version", () => {
    const whole = readAgentBundle(acme);
    expect(subgraphs.subgraphGraph(whole)).toBeNull();
    expect(subgraphs.stubsOf(whole, "billing" as never)).toEqual([]);
  });

  it("leaves out a bridge with no home, and a file that doesn't parse", () => {
    // Without billing's `uses`, subscription_of has no home (link_unbridged).
    const unbridged = readAgentBundle({
      ...acme,
      ontology_toml: replaced(
        AFTER,
        'description = "Plans, subscriptions and invoices."\nuses = ["core"]\n',
        'description = "Plans, subscriptions and invoices."\n',
      ),
    });
    expect(subgraphs.subgraphGraph(unbridged)?.edges).toEqual([
      { from: "usage", to: "core", bridges: ["usage_of"] },
    ]);
    expect(
      subgraphs.stubsOf(
        unbridged,
        subgraphs.subgraphParam(unbridged.layout, "billing")!,
      ),
    ).toEqual([]);
    const broken = readAgentBundle({
      ...acme,
      ontology_toml: AFTER + "\n[types.Account]\n",
    });
    if (broken.layout.kind === "split") {
      expect(subgraphs.subgraphGraph(broken)?.edges).toEqual([]);
      expect(subgraphs.stubsOf(broken, "billing" as never)).toEqual([]);
    }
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

describe("the crossings, each with the engine's sentence", () => {
  /** The one problem of the worked AFTER with `more` added to it. */
  const one = (
    ontologyToml: string,
    boundary: string,
    itemId: string,
    message: string,
    mappingsToml = MAPPINGS,
  ) =>
    expect(problems(ontologyToml, mappingsToml)).toEqual([
      { code: "Validation", boundary, itemId, message },
    ]);
  const link = (name: string, from: string, to: string, more = "") =>
    `\n[links.${name}]\nfrom = "${from}"\nto = "${to}"\ndescription = "A link."\n${more}`;
  const rule = (name: string, subgraph: string, datalog: string) =>
    `\n[rules.${name}]\nsubgraph = "${subgraph}"\ndescription = "A rule."\ndatalog = "${datalog}"\n`;
  const relation = (name: string, subgraph: string, more = "") =>
    `\n[relations.${name}]\nsubgraph = "${subgraph}"\ndescription = "A relation."\n${more}`;
  /** AFTER with core exporting more than Account. */
  const exporting = (...types: string[]) =>
    replaced(
      AFTER,
      'exports = ["Account"]',
      `exports = [${["Account", ...types].map((t) => `"${t}"`).join(", ")}]`,
    );

  it("the worked split has none", () => expect(problems(AFTER)).toEqual([]));

  it("link_unbridged", () =>
    one(
      AFTER + link("billed_usage", "MonthlyUsage", "Subscription"),
      "link_unbridged",
      "link.billed_usage",
      "link `billed_usage` joins `MonthlyUsage` (`usage`) and `Subscription` (`billing`), and neither subgraph uses the other: add `billing` to `uses` of `usage`, or move one of the types",
    ));

  it("link_unbridged names the end that can use the other without a loop", () => {
    // a uses c, c uses b: a already reaches b, so b can't use a.
    const toml = [
      '[subgraphs.a]\ndescription = "A."\nuses = ["c"]\n',
      '[subgraphs.b]\ndescription = "B."\n',
      '[subgraphs.c]\ndescription = "C."\nuses = ["b"]\n',
      '[types.TA]\nsubgraph = "a"\ndescription = "In a."\n',
      '[types.TB]\nsubgraph = "b"\ndescription = "In b."\n',
      '[types.TC]\nsubgraph = "c"\ndescription = "In c."\n',
    ].join("\n");
    expect(
      problems(toml + link("from_b", "TB", "TA"), "").map((p) => p.message),
    ).toEqual([
      "link `from_b` joins `TB` (`b`) and `TA` (`a`), and neither subgraph uses the other: add `b` to `uses` of `a`, or move one of the types",
    ]);
    expect(
      problems(toml + link("from_a", "TA", "TB"), "").map((p) => p.message),
    ).toEqual([
      "link `from_a` joins `TA` (`a`) and `TB` (`b`), and neither subgraph uses the other: add `b` to `uses` of `a`, or move one of the types",
    ]);
  });

  it("end_not_exported", () => {
    one(
      AFTER + link("invoiced_contact", "Invoice", "Contact"),
      "end_not_exported",
      "link.invoiced_contact",
      "link `invoiced_contact` of subgraph `billing` ends at `Contact`, which subgraph `core` does not export: add `Contact` to `exports` of `core`, or move `Contact` to `billing`",
    );
    // Whichever end is the far one.
    one(
      AFTER + link("contact_invoices", "Contact", "Invoice"),
      "end_not_exported",
      "link.contact_invoices",
      "link `contact_invoices` of subgraph `billing` ends at `Contact`, which subgraph `core` does not export: add `Contact` to `exports` of `core`, or move `Contact` to `billing`",
    );
    expect(
      problems(
        exporting("Contact") + link("invoiced_contact", "Invoice", "Contact"),
      ),
    ).toEqual([]);
  });

  it("implies_across", () =>
    one(
      replaced(
        AFTER,
        '[links.invoice_for]\nfrom = "Invoice"',
        '[links.invoice_for]\nimplies = ["belongs_to"]\nfrom = "Invoice"',
      ) + relation("belongs_to", "core"),
      "implies_across",
      "link.invoice_for",
      'link `invoice_for` of subgraph `billing` implies relation `belongs_to` of subgraph `core`: a relation and the links that imply it share a subgraph; set `subgraph = "billing"` on `belongs_to`, or drop the `implies`',
    ));

  it("relation_across, for an implies and for an inverse", () => {
    one(
      AFTER +
        relation("a", "core", 'implies = ["b"]\n') +
        relation("b", "billing"),
      "relation_across",
      "relation.a",
      "relation `a` of subgraph `core` implies `b` of subgraph `billing`: relations that declare each other share a subgraph; give both the same `subgraph`",
    );
    one(
      AFTER +
        relation("a", "core", 'inverse_of = "b"\n') +
        relation("b", "billing"),
      "relation_across",
      "relation.a",
      "relation `a` of subgraph `core` is the inverse of `b` of subgraph `billing`: relations that declare each other share a subgraph; give both the same `subgraph`",
    );
  });

  it("chain_step_hidden, with the reason alone when the use would loop", () => {
    // billing uses core: core using billing would close a loop.
    expect(
      problems(
        AFTER +
          relation(
            "owed_by",
            "core",
            'chain = [["invoice_for", "subscription_of"]]\n',
          ),
      ),
    ).toEqual([
      {
        code: "Validation",
        boundary: "chain_step_hidden",
        itemId: "relation.owed_by",
        message:
          "`owed_by` of subgraph `core` chains through `invoice_for`: `core` does not use `billing`: drop the chain",
      },
      {
        code: "Validation",
        boundary: "chain_step_hidden",
        itemId: "relation.owed_by",
        message:
          "`owed_by` of subgraph `core` chains through `subscription_of`: `core` does not use `billing`: drop the chain",
      },
    ]);
    one(
      AFTER +
        relation("billed", "usage", 'chain = [["usage_of", "invoice_for"]]\n'),
      "chain_step_hidden",
      "relation.billed",
      "`billed` of subgraph `usage` chains through `invoice_for`: `usage` does not use `billing`: add `billing` to `uses` of `usage`, or drop the chain",
    );
    // A link's chain too, and a step it can read is none.
    one(
      AFTER +
        link(
          "account_contact",
          "MonthlyUsage",
          "Account",
          'chain = [["usage_of", "contact_at"]]\n',
        ),
      "chain_step_hidden",
      "link.account_contact",
      "`account_contact` of subgraph `usage` chains through `contact_at`: subgraph `core` does not export `Contact`: export it, or drop the chain",
    );
  });

  it("rule_reads_hidden: a type, a link, a relation; a constraint too", () => {
    one(
      AFTER +
        rule(
          "watched",
          "usage",
          "watched(u) :- usage_of(u, a), contact_at(c, a).",
        ),
      "rule_reads_hidden",
      "rule.watched",
      "rule `watched` of subgraph `usage` reads `contact_at`: subgraph `core` does not export `Contact`: export it, or move the rule",
    );
    // The loop form: billing uses core, so core can't use billing.
    one(
      AFTER + rule("paying", "core", "paying(s) :- Subscription(s)."),
      "rule_reads_hidden",
      "rule.paying",
      "rule `paying` of subgraph `core` reads `Subscription`: `core` does not use `billing`: move the rule",
    );
    one(
      AFTER +
        rule(
          "billed",
          "usage",
          "billed(u) :- MonthlyUsage(u), invoice_for(i, s).",
        ),
      "rule_reads_hidden",
      "rule.billed",
      "rule `billed` of subgraph `usage` reads `invoice_for`: `usage` does not use `billing`: add `billing` to `uses` of `usage`, or move the rule",
    );
    one(
      AFTER +
        '\n[constraints.usage_has_contact]\nsubgraph = "usage"\ndescription = "A constraint."\nseverity = "warn"\ndatalog = "violation(u) :- usage_of(u, a), not Contact(a)."\n',
      "rule_reads_hidden",
      "constraint.usage_has_contact",
      "constraint `usage_has_contact` of subgraph `usage` reads `Contact`: subgraph `core` does not export `Contact`: export it, or move the constraint",
    );
    // A relation of a used subgraph is read through the links that imply it.
    const implied =
      replaced(
        AFTER,
        '[links.contact_at]\nfrom = "Contact"',
        '[links.contact_at]\nimplies = ["belongs"]\nfrom = "Contact"',
      ) + relation("belongs", "core");
    one(
      implied +
        rule("member", "usage", "member(a) :- belongs(c, a), usage_of(u, a)."),
      "rule_reads_hidden",
      "rule.member",
      "rule `member` of subgraph `usage` reads `belongs`: subgraph `core` does not export `Contact`: export it, or move the rule",
    );
    expect(
      problems(
        replaced(
          implied,
          'exports = ["Account"]',
          'exports = ["Account", "Contact"]',
        ) +
          rule(
            "member",
            "usage",
            "member(a) :- belongs(c, a), usage_of(u, a).",
          ),
      ),
    ).toEqual([]);
  });

  it("rule_reads_private", () => {
    const base = replaced(
      replaced(
        AFTER,
        '[subgraphs.usage]\ndescription = "Each account\'s monthly product usage."\nuses = ["core"]',
        '[subgraphs.usage]\ndescription = "Each account\'s monthly product usage."\nuses = ["billing", "core"]',
      ),
      '[subgraphs.billing]\ndescription = "Plans, subscriptions and invoices."\nuses = ["core"]',
      '[subgraphs.billing]\ndescription = "Plans, subscriptions and invoices."\nuses = ["core"]\nexports = ["Subscription"]',
    );
    one(
      base +
        rule(
          "at_risk",
          "usage",
          "at_risk(u) :- usage_of(u, a), subscription_of(s, a), renewal_due(s).",
        ),
      "rule_reads_private",
      "rule.at_risk",
      "rule `at_risk` of subgraph `usage` reads `renewal_due`, which rules of subgraph `billing` define: a predicate a rule defines is private to its subgraph; move the rule to `billing`, or move the rules that define `renewal_due` to `usage`",
    );
    // In the same subgraph it reads it freely.
    expect(
      problems(
        AFTER +
          rule(
            "lapsing",
            "billing",
            "lapsing(s) :- renewal_due(s), invoice_for(i, s).",
          ),
      ),
    ).toEqual([]);
  });

  it("rule_shares_predicate, on the later rule by name", () =>
    one(
      AFTER + rule("renewal_due_too", "core", "renewal_due(t) :- Ticket(t)."),
      "rule_shares_predicate",
      "rule.renewal_due_too",
      "rule `renewal_due_too` of subgraph `core` defines `renewal_due`, which rule `renewal_due` of subgraph `billing` also defines: rules that define one predicate share a subgraph; move one, or rename the predicate",
    ));

  it("rule_foreign_head, for a link and for a relation", () => {
    one(
      exporting("Contact") +
        rule(
          "guess",
          "usage",
          "contact_at(c, a) :- Contact(c), usage_of(_, a).",
        ),
      "rule_foreign_head",
      "rule.guess",
      "rule `guess` of subgraph `usage` derives link `contact_at` of subgraph `core`: a rule derives only its own subgraph's links; move the rule to `core`",
    );
    one(
      AFTER +
        relation("near", "core") +
        rule("nearby", "usage", "near(u, a) :- usage_of(u, a)."),
      "rule_foreign_head",
      "rule.nearby",
      "rule `nearby` of subgraph `usage` derives relation `near` of subgraph `core`: a rule derives only its own subgraph's relations; move the rule to `core`",
    );
    // Its own subgraph's relation it may derive.
    expect(
      problems(
        AFTER +
          relation("near", "usage") +
          rule("nearby", "usage", "near(u, a) :- usage_of(u, a)."),
      ),
    ).toEqual([]);
  });

  it("mapping_spans_subgraphs", () =>
    one(
      AFTER,
      "mapping_spans_subgraphs",
      "mapping.usage",
      "mapping `usage` writes into two subgraphs: bind.account fills `Account` (`core`) and bind.usage fills `MonthlyUsage` (`usage`): keep what it writes in one subgraph, or draft it again as one mapping per subgraph",
      replaced(
        MAPPINGS,
        '[mappings.usage.bind.account]\ntype = "Account"\nkey = { account_id = { field = "account_id", transform = ["upper"] } }\n',
        '[mappings.usage.bind.account]\ntype = "Account"\nkey = { account_id = { field = "account_id", transform = ["upper"] } }\nprops = { segment = "segment" }\n',
      ),
    ));

  it("mapping_creates_foreign", () =>
    one(
      replaced(
        replaced(
          AFTER,
          '[types.Plan]\nsubgraph = "billing"',
          '[types.Plan]\nsubgraph = "core"',
        ),
        'exports = ["Account"]',
        'exports = ["Account", "Plan"]',
      ),
      "mapping_creates_foreign",
      "mapping.subscriptions",
      'mapping `subscriptions` of subgraph `billing` creates `Plan` of subgraph `core` when it is missing (bind.plan): only a mapping of `core` creates `Plan`. Move `Plan` to `billing`, or draft the mapping again with `missing = "report"` on bind.plan; a load then no longer creates a `Plan` that only this table names',
    ));

  it("mapping_resolves_hidden", () =>
    one(
      AFTER,
      "mapping_resolves_hidden",
      "mapping.invoices",
      "mapping `invoices` of subgraph `billing` looks up `Contact` (bind.contact): subgraph `core` does not export `Contact`: export it, or move `Contact` to `billing`",
      MAPPINGS +
        '\n[mappings.invoices.bind.contact]\ntype = "Contact"\nkey = { contact_id = "contact_id" }\nmissing = "report"\n',
    ));

  it("route_spans_subgraphs", () =>
    one(
      AFTER,
      "route_spans_subgraphs",
      "extraction.customer_documents",
      "route `customer_documents` writes into two subgraphs: it fills `Subscription` (`billing`) and it fills `Account` (`core`): keep what it writes in one subgraph, or draft it again as one route per subgraph",
      MAPPINGS +
        '\n[extractions.customer_documents.types.Subscription]\nprops = ["cancel_reason"]\n',
    ));

  it("route_resolves_hidden", () =>
    one(
      AFTER,
      "route_resolves_hidden",
      "extraction.customer_documents",
      "route `customer_documents` of subgraph `core` resolves `Invoice`: `core` does not use `billing`: take `Invoice` out of the route",
      MAPPINGS + "\n[extractions.customer_documents.types.Invoice]\n",
    ));

  it("enrichment_spans_subgraphs", () =>
    one(
      exporting("Contact") + link("billed_contact", "Invoice", "Contact"),
      "enrichment_spans_subgraphs",
      "enrichment.people",
      "enrichment `people` fills `Contact` of subgraph `core`, but its work history link `billed_contact` belongs to subgraph `billing`: move the link's other type to `core`, or drop `work_history`",
      MAPPINGS +
        '\n[enrichments.people]\ntype = "Contact"\nclues = { email = "email" }\nprops = { title = "job_title" }\nwork_history = { link = "billed_contact", match = "domain" }\n',
    ));

  it("never run on a file with a structural error", () => {
    // An unbridged link, and a subgraph with no description: only the second.
    const toml =
      replaced(
        AFTER,
        'description = "Each account\'s monthly product usage."',
        'description = ""',
      ) + link("billed_usage", "MonthlyUsage", "Subscription");
    expect(problems(toml).map((p) => p.boundary)).toEqual([
      "subgraph_description_empty",
    ]);
  });

  it("list an item's errors in the table's order, 100 and one more", () => {
    // 60 links, each unbridged... and each chaining through a hidden step.
    const links = Array.from({ length: 60 }, (_, i) =>
      link(
        `l${String(i).padStart(2, "0")}`,
        "Invoice",
        "Contact",
        'chain = [["usage_of", "usage_of"]]\n',
      ),
    ).join("");
    const found = problems(AFTER + links);
    expect(found).toHaveLength(101);
    expect(found.slice(0, 4).map((p) => [p.itemId, p.boundary])).toEqual([
      ["link.l00", "end_not_exported"],
      ["link.l00", "chain_step_hidden"],
      ["link.l01", "end_not_exported"],
      ["link.l01", "chain_step_hidden"],
    ]);
    expect(found[100]).toEqual({
      code: "Validation",
      boundary: "more",
      itemId: null,
      message: "and 20 more boundary errors: fix these and check again",
    });
  });
});

describe("checking a partition", () => {
  const check = (
    files: { ontologyToml: string; mappingsToml: string },
    plan: OntologyPartition,
  ) => {
    const r = subgraphs.checkPlan(files, plan);
    return "problems" in r ? r.problems : [];
  };

  it("writes the worked split, and reads it back", () => {
    const r = subgraphs.checkPlan(acmeFiles, ACME_SPLIT);
    if ("problems" in r) throw new Error(r.problems[0]?.message);
    expect(r.ontologyToml).toBe(AFTER);
    expect(r.layout).toEqual(subgraphs.layoutOf(AFTER, MAPPINGS));
    expect(r.layout).toMatchObject({ kind: "split", problems: [] });
    // And the contracts draft's first cut.
    expect(check(contractsFiles, CONTRACTS_SPLIT)).toEqual([]);
  });

  it("refuses the cut membership can't make valid, with the engine's six findings", () =>
    // Contract 3.4, word for word and in its order.
    expect(
      check(acmeFiles, ACME_REFUSED).map((p) => ({
        code: p.code,
        boundary: p.boundary,
        item_id: p.itemId,
        message: p.message,
      })),
    ).toEqual([
      {
        code: "Validation",
        boundary: "end_not_exported",
        item_id: "link.attended_by",
        message:
          "link `attended_by` of subgraph `support` ends at `Contact`, which subgraph `core` does not export: add `Contact` to `exports` of `core`, or move `Contact` to `support`",
      },
      {
        code: "Validation",
        boundary: "end_not_exported",
        item_id: "link.on_plan",
        message:
          "link `on_plan` of subgraph `billing` ends at `Plan`, which subgraph `core` does not export: add `Plan` to `exports` of `core`, or move `Plan` to `billing`",
      },
      {
        code: "Validation",
        boundary: "end_not_exported",
        item_id: "link.requested_by",
        message:
          "link `requested_by` of subgraph `support` ends at `Contact`, which subgraph `core` does not export: add `Contact` to `exports` of `core`, or move `Contact` to `support`",
      },
      {
        code: "Validation",
        boundary: "mapping_creates_foreign",
        item_id: "mapping.subscriptions",
        message:
          'mapping `subscriptions` of subgraph `billing` creates `Plan` of subgraph `core` when it is missing (bind.plan): only a mapping of `core` creates `Plan`. Move `Plan` to `billing`, or draft the mapping again with `missing = "report"` on bind.plan; a load then no longer creates a `Plan` that only this table names',
      },
      {
        code: "Validation",
        boundary: "mapping_resolves_hidden",
        item_id: "mapping.tickets",
        message:
          "mapping `tickets` of subgraph `support` looks up `Contact` (bind.requester): subgraph `core` does not export `Contact`: export it, or move `Contact` to `support`",
      },
      {
        code: "Validation",
        boundary: "route_spans_subgraphs",
        item_id: "extraction.customer_documents",
        message:
          "route `customer_documents` writes into two subgraphs: it fills `Account` (`core`) and it creates `Commitment` (`support`): keep what it writes in one subgraph, or draft it again as one route per subgraph",
      },
    ]));

  it("asks a first cut of the contracts draft only for its exports", () => {
    const bare: OntologyPartition = {
      ...CONTRACTS_SPLIT,
      subgraphs: {
        ...CONTRACTS_SPLIT.subgraphs,
        core: { description: CONTRACTS_SPLIT.subgraphs.core!.description },
      },
    };
    expect(
      check(contractsFiles, bare).map((p) => [p.itemId, p.message]),
    ).toEqual([
      [
        "link.billed_to",
        "link `billed_to` of subgraph `billing` ends at `Customer`, which subgraph `core` does not export: add `Customer` to `exports` of `core`, or move `Customer` to `billing`",
      ],
      [
        "rule.contract_invoices",
        "rule `contract_invoices` of subgraph `billing` reads `signed_with`: subgraph `core` does not export `Contract`: export it, or move the rule",
      ],
      [
        "rule.under_contract",
        "rule `under_contract` of subgraph `billing` reads `signed_with`: subgraph `core` does not export `Contract`: export it, or move the rule",
      ],
      [
        "mapping.invoices",
        "mapping `invoices` of subgraph `billing` looks up `Customer` (bind.customer): subgraph `core` does not export `Customer`: export it, or move `Customer` to `billing`",
      ],
    ]);
    // Exporting the customer leaves the two rules, which need the contract.
    expect(
      check(contractsFiles, {
        ...bare,
        subgraphs: {
          ...bare.subgraphs,
          core: { ...bare.subgraphs.core!, exports: ["Customer"] },
        },
      }).map((p) => p.boundary),
    ).toEqual(["rule_reads_hidden", "rule_reads_hidden"]);
  });

  it("names the uses a first-by-name placement lacks", () =>
    // Neither subgraph uses the other: what reads both lands in billing.
    expect(
      check(contractsFiles, {
        subgraphs: {
          core: { description: "Customers and contracts." },
          billing: { description: "Invoices." },
        },
        homes: CONTRACTS_SPLIT.homes,
      }).map((p) => [p.itemId, p.boundary]),
    ).toEqual([
      ["link.billed_to", "link_unbridged"],
      ["rule.contract_invoices", "rule_reads_hidden"],
      ["rule.under_contract", "rule_reads_hidden"],
      ["mapping.invoices", "mapping_resolves_hidden"],
    ]));

  const unused = {
    ...contractsFiles,
    ontologyToml:
      contracts.ontology_toml +
      '\n[relations.unused]\ndescription = "Nothing implies or derives it."\n',
  };

  it("reports an item it could not place with the crossings, in pass 2", () => {
    const bare: OntologyPartition = {
      ...CONTRACTS_SPLIT,
      subgraphs: {
        ...CONTRACTS_SPLIT.subgraphs,
        core: { description: "Customers and contracts." },
      },
    };
    const found = check(unused, bare);
    expect(found.map((p) => [p.itemId, p.boundary, p.code])).toEqual([
      ["link.billed_to", "end_not_exported", "Validation"],
      ["relation.unused", "plan_unplaced", "InvalidEdit"],
      ["rule.contract_invoices", "rule_reads_hidden", "Validation"],
      ["rule.under_contract", "rule_reads_hidden", "Validation"],
      ["mapping.invoices", "mapping_resolves_hidden", "Validation"],
    ]);
    expect(found[1]!.message).toBe(
      "the partition leaves relation `unused` out and nothing it names has a home: name its subgraph in `homes.relations`",
    );
    // Alone, when nothing crosses.
    expect(check(unused, CONTRACTS_SPLIT).map((p) => p.boundary)).toEqual([
      "plan_unplaced",
    ]);
    // Named, it is placed, and the plan is clean.
    expect(
      check(unused, {
        ...CONTRACTS_SPLIT,
        homes: { ...CONTRACTS_SPLIT.homes, relations: { unused: "billing" } },
      }),
    ).toEqual([]);
  });

  it("lets a pass-1 error hide what it could not place and every crossing", () =>
    expect(
      check(unused, {
        subgraphs: {
          core: { description: "Customers and contracts." },
          billing: { description: " ", uses: ["core"] },
        },
        homes: CONTRACTS_SPLIT.homes,
      }),
    ).toEqual([
      {
        code: "Validation",
        boundary: "subgraph_description_empty",
        itemId: "subgraph.billing",
        message:
          "subgraph `billing` has no description: say what it holds in a sentence or two",
      },
    ]));

  it("changes nothing but membership, on a re-cut too", () => {
    const first = subgraphs.checkPlan(contractsFiles, CONTRACTS_SPLIT);
    if ("problems" in first) throw new Error("refused");
    // The parent as the engine renders it: the fixture states defaults.
    const parent = subgraphs.canonicalOntology(contracts.ontology_toml);
    expect(parent).not.toBe(contracts.ontology_toml);
    expect(subgraphs.withoutMembership(first.ontologyToml)).toBe(parent);
    // Its own plan, read back, writes the same file: every rule keeps the
    // home placement gave it.
    if (first.layout.kind !== "split") throw new Error("whole");
    const own = subgraphs.planOf(first.layout);
    expect(own).toEqual({
      subgraphs: {
        billing: {
          description: "The invoices customers are billed.",
          uses: ["core"],
        },
        core: {
          description: "Customers and the contracts signed with them.",
          exports: ["Contract", "Customer"],
        },
      },
      homes: {
        types: { Contract: "core", Customer: "core", Invoice: "billing" },
      },
    });
    const again = subgraphs.checkPlan(
      { ...contractsFiles, ontologyToml: first.ontologyToml },
      own,
    );
    if ("problems" in again) throw new Error("refused");
    expect(again.ontologyToml).toBe(first.ontologyToml);
    // One subgraph: nothing can cross anything.
    const one = subgraphs.checkPlan(
      { ...contractsFiles, ontologyToml: first.ontologyToml },
      {
        subgraphs: { core: { description: "All of it." } },
        homes: {
          types: { Contract: "core", Customer: "core", Invoice: "core" },
        },
      },
    );
    if ("problems" in one) throw new Error("refused");
    expect(subgraphs.withoutMembership(one.ontologyToml)).toBe(parent);
    expect(one.layout).toMatchObject({ bridges: [], problems: [] });
  });

  it("has one canonical form, whatever order it was written in", () => {
    const canonical = subgraphs.canonicalPartition(ACME_SPLIT);
    expect(canonical).toBe(
      '{"subgraphs":{"billing":{"description":"Plans, subscriptions and invoices.","uses":["core"]},"core":{"description":"Accounts, their contacts and tickets, and what was said and promised to them.","exports":["Account"]},"usage":{"description":"Each account\'s monthly product usage.","uses":["core"]}},"homes":{"types":{"Account":"core","Commitment":"core","Contact":"core","Conversation":"core","Invoice":"billing","MonthlyUsage":"usage","Plan":"billing","Subscription":"billing","Ticket":"core"}}}',
    );
    const shuffled: OntologyPartition = {
      homes: {
        constraints: {},
        rules: {},
        relations: {},
        types: Object.fromEntries(
          Object.entries(ACME_SPLIT.homes.types).reverse(),
        ),
      },
      subgraphs: {
        usage: {
          uses: ["core", "core"],
          exports: [],
          description: ACME_SPLIT.subgraphs.usage!.description,
        },
        billing: { ...ACME_SPLIT.subgraphs.billing!, exports: [] },
        core: { ...ACME_SPLIT.subgraphs.core!, uses: [] },
      },
    };
    expect(subgraphs.canonicalPartition(shuffled)).toBe(canonical);
    // What a person placed is part of it, sorted.
    expect(
      subgraphs.canonicalPartition({
        ...ACME_SPLIT,
        homes: {
          ...ACME_SPLIT.homes,
          rules: { renewal_due: "billing" },
          constraints: {
            ticket_closed_after_opened: "core",
            ended_after_started: "billing",
          },
        },
      }),
    ).toBe(
      canonical.slice(0, -2) +
        ',"rules":{"renewal_due":"billing"},"constraints":{"ended_after_started":"billing","ticket_closed_after_opened":"core"}}}',
    );
    // A description is part of the cut; another one is another partition.
    expect(
      subgraphs.canonicalPartition({
        ...ACME_SPLIT,
        subgraphs: {
          ...ACME_SPLIT.subgraphs,
          usage: { description: "Usage.", uses: ["core"] },
        },
      }),
    ).not.toBe(canonical);
  });
});

describe("the corners of the derived rules", () => {
  const plan = (
    files: { ontologyToml: string; mappingsToml: string },
    partition: OntologyPartition,
  ) => {
    const r = subgraphs.checkPlan(files, partition);
    return "problems" in r
      ? r.problems
      : subgraphs.resolvePlan(files, partition);
  };
  const withRules = (more: string) => ({
    ...contractsFiles,
    ontologyToml: contracts.ontology_toml + more,
  });
  const placedRelations = (
    files: { ontologyToml: string; mappingsToml: string },
    partition: OntologyPartition,
  ) => map(cut(files, partition).homes.relations);

  it("reads a relation of its own subgraph or of one it uses, and no other", () => {
    const rated =
      '\n[relations.rated]\nsubgraph = "billing"\ndescription = "A relation."\n';
    expect(
      problems(
        AFTER +
          rated +
          '\n[rules.own]\nsubgraph = "billing"\ndescription = "A rule."\ndatalog = "own(s) :- rated(s, p)."\n',
      ),
    ).toEqual([]);
    expect(
      problems(
        AFTER +
          rated +
          '\n[rules.far]\nsubgraph = "usage"\ndescription = "A rule."\ndatalog = "far(u) :- rated(u, s)."\n',
      ).map((p) => p.message),
    ).toEqual([
      "rule `far` of subgraph `usage` reads `rated`: `usage` does not use `billing`: add `billing` to `uses` of `usage`, or move the rule",
    ]);
    expect(
      problems(
        AFTER +
          rated +
          '\n[relations.via]\nsubgraph = "usage"\ndescription = "A relation."\nchain = [["usage_of", "rated"]]\n',
      ).map((p) => p.message),
    ).toEqual([
      "`via` of subgraph `usage` chains through `rated`: `usage` does not use `billing`: add `billing` to `uses` of `usage`, or drop the chain",
    ]);
  });

  it("lets a rule read the predicate it defines itself", () =>
    expect(
      problems(
        AFTER +
          '\n[rules.reach]\nsubgraph = "core"\ndescription = "A rule."\ndatalog = "reach(a, b) :- contact_at(a, b). reach(a, c) :- reach(a, b), contact_at(b, c)."\n',
      ),
    ).toEqual([]));

  it("homes a mapping that only creates, and refuses one that creates in two subgraphs", () => {
    const creating =
      MAPPINGS +
      '\n[mappings.plans]\nsource = "src_plans"\n\n[mappings.plans.bind.plan]\ntype = "Plan"\nname = "plan"\nmissing = "create"\n';
    expect(split(AFTER, creating).homes.mappings.get("plans")).toBe("billing");
    expect(problems(AFTER, creating)).toEqual([]);
    expect(
      problems(
        AFTER,
        creating +
          '\n[mappings.plans.bind.ticket]\ntype = "Ticket"\nname = "subject"\nmissing = "create"\n',
      ).map((p) => p.message),
    ).toEqual([
      "mapping `plans` writes into two subgraphs: bind.plan creates `Plan` (`billing`) and bind.ticket creates `Ticket` (`core`): keep what it writes in one subgraph, or draft it again as one mapping per subgraph",
    ]);
    // An enrichment of a type the ontology lacks has no home.
    expect(
      split(
        AFTER,
        MAPPINGS + '\n[enrichments.people]\ntype = "Person"\nclues = {}\n',
      ).homes.enrichments.size,
    ).toBe(0);
  });

  it("checks the parent's binding a child mapping's link ends at", () => {
    const child =
      MAPPINGS +
      '\n[mappings.ticket_invoices]\nparent = "tickets"\nrecords = "/invoices"\nlinks = [\n  { link = "invoiced_contact", from = "invoice", to = "parent.requester" },\n]\n\n[mappings.ticket_invoices.bind.invoice]\ntype = "Invoice"\nkey = { invoice_id = "id" }\nprops = { status = "status" }\nmissing = "create"\n';
    expect(
      problems(
        AFTER +
          '\n[links.invoiced_contact]\nfrom = "Invoice"\nto = "Contact"\ndescription = "A link."\n',
        child,
      ).map((p) => [p.itemId, p.message]),
    ).toEqual([
      [
        "link.invoiced_contact",
        "link `invoiced_contact` of subgraph `billing` ends at `Contact`, which subgraph `core` does not export: add `Contact` to `exports` of `core`, or move `Contact` to `billing`",
      ],
      [
        "mapping.ticket_invoices",
        "mapping `ticket_invoices` of subgraph `billing` looks up `Contact` (bind.parent.requester): subgraph `core` does not export `Contact`: export it, or move `Contact` to `billing`",
      ],
    ]);
  });

  it("places a relation by a homed relation that declares it, and by its chain", () => {
    const inverse = withRules(
      '\n[relations.owes]\ndescription = "One owes the other."\n\n[relations.owed_by]\ndescription = "The other way round."\ninverse_of = "owes"\n',
    );
    const named: Record<string, string>[] = [
      { owes: "billing" },
      { owed_by: "billing" },
    ];
    for (const relations of named)
      expect(
        placedRelations(inverse, {
          ...CONTRACTS_SPLIT,
          homes: { ...CONTRACTS_SPLIT.homes, relations },
        }),
      ).toEqual({ co_signed: "core", owed_by: "billing", owes: "billing" });
    // A chain reads its steps: billed_to (billing) and signed_with (core).
    expect(
      placedRelations(
        withRules(
          '\n[relations.billed_under]\ndescription = "An invoice under a contract."\nchain = [["billed_to", "signed_with"]]\n',
        ),
        CONTRACTS_SPLIT,
      ),
    ).toEqual({ billed_under: "billing", co_signed: "core" });
  });

  it("puts a relation only a rule placed by hand derives in that rule's subgraph", () =>
    // co_signers reads signed_with (core), but a rule derives only its own
    // subgraph's relations.
    expect(
      placedRelations(contractsFiles, {
        ...CONTRACTS_SPLIT,
        homes: { ...CONTRACTS_SPLIT.homes, rules: { co_signers: "billing" } },
      }),
    ).toEqual({ co_signed: "billing" }));

  it("puts a relation read by rules of two subgraphs in the first of those by name", () => {
    const read = withRules(
      '\n[relations.unused]\ndescription = "Nothing implies or derives it."\n\n[rules.alpha_reader]\ndescription = "Customers it pairs."\ndatalog = "alpha_reader(c) :- unused(c, d)."\n\n[rules.zeta_reader]\ndescription = "Customers it pairs, again."\ndatalog = "zeta_reader(c) :- unused(c, d)."\n',
    );
    // billing, though alpha_reader comes first by name and is in core.
    expect(
      placedRelations(read, {
        ...CONTRACTS_SPLIT,
        homes: {
          ...CONTRACTS_SPLIT.homes,
          rules: { alpha_reader: "core", zeta_reader: "billing" },
        },
      }),
    ).toEqual({ co_signed: "core", unused: "billing" });
  });

  it("puts a relation nothing implies beside a rule placed by hand that reads it", () => {
    const read = withRules(
      '\n[relations.unused]\ndescription = "Nothing implies or derives it."\n\n[rules.paired]\ndescription = "Customers it pairs."\ndatalog = "paired(c) :- unused(c, d)."\n',
    );
    expect(
      placedRelations(read, {
        ...CONTRACTS_SPLIT,
        homes: { ...CONTRACTS_SPLIT.homes, rules: { paired: "billing" } },
      }),
    ).toEqual({ co_signed: "core", unused: "billing" });
    // Left out too, the rule names nothing with a home: both are unplaced.
    expect(plan(read, CONTRACTS_SPLIT)).toEqual([
      {
        code: "InvalidEdit",
        boundary: "plan_unplaced",
        itemId: "relation.unused",
        message:
          "the partition leaves relation `unused` out and nothing it names has a home: name its subgraph in `homes.relations`",
      },
      {
        code: "InvalidEdit",
        boundary: "plan_unplaced",
        itemId: "rule.paired",
        message:
          "the partition leaves rule `paired` out and nothing it names has a home: name its subgraph in `homes.rules`",
      },
    ]);
  });

  it("strips a table of tables with the rest, and keeps what it can't read of a view", () => {
    expect(
      subgraphs.withoutMembership(
        '[subgraphs.core]\ndescription = "x"\n\n[[things]]\nsubgraph = "kept"\n',
      ),
    ).toBe('[[things]]\nsubgraph = "kept"\n');
    // Mappings that don't parse: the layout has none, and the view keeps
    // the parse error to show.
    const broken = readAgentBundle({
      ...acme,
      ontology_toml: AFTER,
      mappings_toml: "not toml [",
      draft: undefined,
    });
    const billing = subgraphs.subgraphParam(broken.layout, "billing");
    expect(billing).toBe("billing");
    const shown = subgraphs.viewBundle(broken, billing);
    expect(shown.mappings).toBe(broken.mappings);
    expect(shown.routes).toBe(broken.routes);
    expect(shown.enrichments).toBe(broken.enrichments);
    expect(shown.ontology.ok && shown.ontology.value.types).toHaveLength(3);
  });

  it("writes a cut with uses into a file the engine did not render", () => {
    const inline =
      'types = { Order = { description = "A purchase." }, Line = { description = "A line of one." } }\n';
    const r = subgraphs.checkPlan(
      { ontologyToml: inline, mappingsToml: "" },
      {
        subgraphs: {
          orders: { description: "Orders.", exports: ["Order"] },
          lines: { description: "Their lines.", uses: ["orders"] },
        },
        homes: { types: { Order: "orders", Line: "lines" } },
      },
    );
    if ("problems" in r) throw new Error(r.problems[0]?.message);
    expect(r.layout).toMatchObject({
      kind: "split",
      subgraphs: [
        { name: "lines", uses: ["orders"], exports: [] },
        { name: "orders", uses: [], exports: ["Order"] },
      ],
      problems: [],
    });
  });
});

// The engine's own case table (contract 3.6), copied from
// crates/agent/tests/fixtures/subgraph_cases.json: the port reproduces it
// exactly, layouts, written files, finding codes and sentences included.
// Copy it again when it changes; it is never edited to fit the site.
type CaseFinding = {
  code: "Validation" | "InvalidEdit";
  boundary: string;
  item_id: string | null;
  message: string;
};
type CaseLayout = {
  subgraphs: {
    name: string;
    description: string;
    uses: string[];
    exports: string[];
    types: number;
    sources: string[];
  }[];
  homes: Record<
    | "types"
    | "links"
    | "relations"
    | "rules"
    | "constraints"
    | "mappings"
    | "extractions"
    | "enrichments",
    Record<string, string | null>
  >;
  bridges: string[];
};
type Cases = {
  contract: string;
  files: {
    name: string;
    ontology_toml: string;
    mappings_toml: string;
    layout: CaseLayout | null;
    findings: CaseFinding[];
  }[];
  plans: {
    name: string;
    ontology_toml: string;
    mappings_toml: string;
    partition: OntologyPartition;
    ontology_toml_after: string | null;
    findings: CaseFinding[];
  }[];
};
const CASES_TEXT = readFileSync(
  new URL("./__fixtures__/subgraph-cases.json", import.meta.url),
  "utf8",
);
const CASES = JSON.parse(CASES_TEXT) as Cases;

describe("the case table", () => {
  // The site's copy and the backend's are one table, byte for byte, so a
  // case added on either side fails here until it is copied to the other
  // (the engine's tests/fixtures/subgraph_cases.json is the source of both).
  it("is the backend's, byte for byte", () => {
    expect(CASES_TEXT).toBe(
      readFileSync(
        new URL(
          "../../backend/ontology/engine/testdata/subgraph_cases.json",
          import.meta.url,
        ),
        "utf8",
      ),
    );
  });
});

/** A problem as the engine writes a finding. */
const asFinding = (p: subgraphs.BoundaryProblem): CaseFinding => ({
  code: p.code,
  boundary: p.boundary,
  item_id: p.itemId,
  message: p.message,
});

/**
 * The source each mapping reads, as the engine's `source_of` reads it: its
 * own, or a nested mapping's root parent's; none when the parents don't end
 * at a source.
 */
const sourcesOf = (mappingsToml: string): Map<string, string> => {
  type Rows = { source?: unknown; parent?: unknown };
  const all = (parse(mappingsToml).mappings ?? {}) as Record<string, Rows>;
  const root = (name: string, seen: ReadonlySet<string>): string | null => {
    const rows = all[name];
    if (!rows || seen.has(name)) return null;
    if (typeof rows.source === "string") return rows.source;
    return typeof rows.parent === "string"
      ? root(rows.parent, new Set([...seen, name]))
      : null;
  };
  return new Map(
    Object.keys(all).flatMap((name) => {
      const source = root(name, new Set());
      return source === null ? [] : [[name, source] as const];
    }),
  );
};

/** A split layout as the case table writes one. */
const asCaseLayout = (
  layout: subgraphs.Layout,
  mappingsToml: string,
): CaseLayout | null => {
  if (layout.kind === "whole") return null;
  const { homes } = layout;
  const sources = sourcesOf(mappingsToml);
  return {
    subgraphs: layout.subgraphs.map((s) => ({
      ...s,
      types: [...homes.types.values()].filter((h) => h === s.name).length,
      // The sources its mappings read, which a reload of it reads anew.
      sources: [
        ...new Set(
          [...homes.mappings]
            .filter(([, home]) => home === s.name)
            .flatMap(([name]) => sources.get(name) ?? []),
        ),
      ].sort(),
    })),
    homes: {
      types: map(homes.types),
      links: map(homes.links),
      relations: map(homes.relations),
      rules: map(homes.rules),
      constraints: map(homes.constraints),
      mappings: map(homes.mappings),
      extractions: map(homes.routes),
      enrichments: map(homes.enrichments),
    },
    bridges: [...layout.bridges],
  };
};

describe("the engine's case table", () => {
  it("is contract 4.52.0's, as the vendored schemas are", () => {
    expect(CASES.contract).toBe("4.52.0");
    expect(AGENT_CONTRACT_VERSION.split(" ")[0]).toBe(CASES.contract);
  });

  it.each(CASES.files.map((c) => [c.name, c] as const))(
    "file %s: the same layout and findings",
    (_, c) => {
      expect(
        subgraphs.checkFile(c.ontology_toml, c.mappings_toml).map(asFinding),
      ).toEqual(c.findings);
      const layout = subgraphs.layoutOf(c.ontology_toml, c.mappings_toml);
      if (c.findings.length) {
        // A split carries them; a file that declares no subgraph reads whole.
        if (layout.kind === "split")
          expect(layout.problems.map(asFinding)).toEqual(c.findings);
        return;
      }
      expect(asCaseLayout(layout, c.mappings_toml)).toEqual(c.layout);
    },
  );

  it.each(CASES.plans.map((c) => [c.name, c] as const))(
    "plan %s: the same file written, or the same findings",
    (_, c) => {
      const checked = subgraphs.checkPlan(
        { ontologyToml: c.ontology_toml, mappingsToml: c.mappings_toml },
        c.partition,
      );
      if ("problems" in checked) {
        expect(checked.problems.map(asFinding)).toEqual(c.findings);
        expect(c.ontology_toml_after).toBeNull();
        return;
      }
      expect(c.findings).toEqual([]);
      expect(checked.ontologyToml).toBe(c.ontology_toml_after);
      // What it wrote reads back as a clean split.
      expect(checked.layout.kind).toBe("split");
      expect(
        subgraphs.checkFile(checked.ontologyToml, c.mappings_toml),
      ).toEqual([]);
    },
  );

  it("holds the placements the engine pinned, each case once", () => {
    for (const cases of [CASES.files, CASES.plans])
      expect(new Set(cases.map((c) => c.name)).size).toBe(cases.length);
    const homes = (name: string) => {
      const c = CASES.plans.find((p) => p.name === name)!;
      const checked = subgraphs.checkPlan(
        { ontologyToml: c.ontology_toml, mappingsToml: c.mappings_toml },
        c.partition,
      );
      if ("problems" in checked || checked.layout.kind !== "split")
        throw new Error(`${name} is refused`);
      return checked.layout.homes;
    };
    // Of the readers' subgraphs the first by name, not the first reader's.
    const read = homes("relation_nothing_says_read_by_two_rules");
    expect(read.rules.get("alpha_reader")).toBe("usage");
    expect(read.relations.get("unused")).toBe("core");
    // The subgraph of the rule placed by hand that derives it.
    const derived = homes("relation_derived_by_a_rule_placed_by_hand");
    expect(derived.rules.get("co_signers")).toBe("core");
    expect(derived.relations.get("co_signed")).toBe("core");
  });

  it("has a case for every boundary code, with the code the engine gives it", () => {
    const found = [...CASES.files, ...CASES.plans].flatMap((c) => c.findings);
    expect(
      subgraphs.BOUNDARY_CODES.filter(
        (b) => !found.some((f) => f.boundary === b),
      ),
    ).toEqual([]);
    // A plan's 17 subgraphs refuse the request, not the file it would write.
    const code = (f: CaseFinding, plan: boolean) =>
      plan && f.boundary === "too_many_subgraphs"
        ? "InvalidEdit"
        : subgraphs.CODES[f.boundary as BoundaryCode];
    for (const [cases, plan] of [
      [CASES.files, false],
      [CASES.plans, true],
    ] as const)
      for (const f of cases.flatMap((c) => c.findings))
        expect([f.boundary, f.code]).toEqual([f.boundary, code(f, plan)]);
  });

  it("names the codes revise_result.json lists, in its order", () => {
    const schema = JSON.parse(
      readFileSync("contract/ontology_agent/revise_result.json", "utf8"),
    ) as { $defs: { Boundary: { oneOf: { const: string }[] } } };
    expect(subgraphs.BOUNDARY_CODES).toEqual(
      schema.$defs.Boundary.oneOf.map((o) => o.const),
    );
  });
});
