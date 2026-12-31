import { describe, expect, it } from "vitest";
import * as toml from "smol-toml";
import fixture from "../../mock/fixtures/agent-bundle-contracts.json";
import { readAgentBundle } from "@/web/areas/ontology/model";
import * as edit from "@/web/areas/ontology/edit-model";
import * as subgraphs from "@/web/areas/ontology/subgraphs";
import type * as wfe from "@/shared/wfe";
import { CONTRACTS_SPLIT } from "../../mock/fixtures/subgraphs";
const bundle = readAgentBundle(fixture);
const items = edit.editItems(bundle);
const put = (itemId: string, toml: string): wfe.OntologyEdit => ({
  put: { itemId, toml },
});
const rule = put(
  "rule.large",
  "[rules.large]\ndescription = \"Large invoices.\"\ndatalog = 'large(i) :- Invoice(i), i.amount_due > 1000000.'",
);

describe("per-item editing", () => {
  it("reads full nested items from files even when the draft has partial snippets", () => {
    expect(items["extraction.contracts"]).toContain("signed_on");
    expect(items["type.Customer"]).toContain("identifiers");
    expect(items["mapping.customers"]).toBeUndefined();
    expect(
      edit.editItems(
        readAgentBundle({
          format: "agent_bundle",
          ontology_toml: "",
          mappings_toml: "",
        }),
      ),
    ).toEqual({});
  });
  it.each(Object.entries(items))(
    "accepts the unchanged %s item",
    (id, source) => {
      expect(edit.validateEdit(bundle, put(id, source))).toBeUndefined();
    },
  );
  it("accepts value rules and constraints, including date values and null", () => {
    expect(edit.validateEdit(bundle, rule)).toBeUndefined();
    expect(
      edit.validateEdit(
        bundle,
        put(
          "rule.overdue",
          "[rules.overdue]\ndescription = \"Signed over 30 days ago.\"\ndatalog = 'overdue(c) :- Contract(c), c.signed_on < today - 30d.'",
        ),
      ),
    ).toBeUndefined();
    expect(
      edit.validateEdit(
        bundle,
        put(
          "constraint.dated",
          '[constraints.dated]\ndescription = "Signed contracts are dated."\nseverity = "warn"\ndatalog = \'violation(c) :- Contract(c), c.signed_on = null.\'',
        ),
      ),
    ).toBeUndefined();
  });
  it.each([
    "mapping.customers",
    "link.signed_with",
    "relation.place",
    "cq.CQ1",
    "type.Customer.props",
    "extraction.",
    "rule.bad name",
    "rule.a.b",
  ])("refuses disallowed id %s", (id) => {
    expect(edit.validateEdit(bundle, put(id, ""))).toContain("EditNotAllowed");
  });
  it.each([
    ["type.Customer", "[types.Customer]\nprops = {}"],
    ["type.New", "[types.New]\nidentifiers = {}"],
    ["rule.large", '[rules.large]\ndatalog = "x"\n[types.New]'],
    ["rule.large", '[rules.other]\ndatalog = "x"'],
    ["rule.large", '[constraints.large]\nseverity = "warn"'],
    ["rule.large", 'rules = "x"'],
    ["rule.large", 'rules = { large = "x" }'],
  ])("refuses a boundary/schema change for %s", (id, source) =>
    expect(edit.validateEdit(bundle, put(id, source))).toContain(
      "EditNotAllowed",
    ),
  );
  it("reports malformed TOML and malformed original files", () => {
    expect(edit.validateEdit(bundle, put("rule.large", "["))).toContain(
      "Invalid TOML",
    );
    expect(edit.validateEdit({ ...bundle, mappingsToml: "[" }, rule)).toContain(
      "Invalid TOML",
    );
  });
  it("allows removal of any item the version holds, and only of those", () => {
    for (const itemId of [
      "extraction.contracts",
      "type.Customer",
      "link.billed_to",
      "mapping.invoices",
      "relation.co_signed",
    ])
      expect(edit.validateEdit(bundle, { remove: { itemId } })).toBeUndefined();
    for (const itemId of ["rule.missing", "mapping.missing", "subgraph.core"])
      expect(edit.validateEdit(bundle, { remove: { itemId } })).toContain(
        "does not exist",
      );
  });
  it("changes identifiers without losing fields or depending on TOML order", () => {
    const e = edit.identifierEdit(bundle, "Customer", { email: "exact" });
    expect(edit.validateEdit(bundle, e)).toBeUndefined();
    const doc = toml.parse(e.put!.toml);
    expect(doc.types).toMatchObject({
      Customer: {
        key: ["customer_id"],
        names: ["company_name"],
        identifiers: { email: "exact" },
      },
    });
    expect(
      edit.validateEdit(bundle, edit.identifierEdit(bundle, "Customer", {})),
    ).toBeUndefined();
    expect(
      edit.validateEdit(
        bundle,
        edit.identifierEdit(bundle, "Invoice", { amount_due: "number" }),
      ),
    ).toBeUndefined();
  });
  it.each([
    [{ missing: "code" }, "UnknownProp"],
    [{ email: "other" }, "Unknown identifier"],
    [{ email: "number" }, "IdentifierType"],
  ] as const)("rejects invalid identifiers %j", (ids, message) =>
    expect(
      edit.validateEdit(bundle, edit.identifierEdit(bundle, "Customer", ids)),
    ).toContain(message),
  );
  it("rejects identifiers when a type has no property map", () => {
    const empty = readAgentBundle({
      format: "agent_bundle",
      ontology_toml: "[types.Empty]",
      mappings_toml: "",
    });
    expect(
      edit.validateEdit(
        empty,
        edit.identifierEdit(empty, "Empty", { missing: "exact" }),
      ),
    ).toContain("UnknownProp");
  });
  it("rejects a non-map identifiers field", () => {
    const doc = toml.parse(items["type.Customer"]!) as any;
    doc.types.Customer.identifiers = "email";
    expect(
      edit.validateEdit(bundle, put("type.Customer", toml.stringify(doc))),
    ).toContain("map properties");
    delete doc.types.Customer.identifiers;
    expect(
      edit.validateEdit(bundle, put("type.Customer", toml.stringify(doc))),
    ).toBeUndefined();
  });
  it.each([
    ["documents = []\n[extractions.x.types.Customer]", "nonempty"],
    ["documents = [1]\n[extractions.x.types.Customer]", "nonempty"],
    ['documents = [""]\n[extractions.x.types.Customer]', "nonempty"],
    ['documents = "all"', "scoped types"],
    ['documents = "all"\n[extractions.x.types.Missing]', "Unknown type"],
    ['documents = "all"\ntypes = { Customer = "wrong" }', "Unknown type"],
    [
      'documents = "all"\n[extractions.x.types.Customer]\ncreate = "yes"',
      "Create",
    ],
    [
      'documents = "all"\n[extractions.x.types.Customer]\nprops = ["missing"]',
      "UnknownProp",
    ],
    [
      'documents = "all"\n[extractions.x.types.Customer]\nprops = "email"',
      "UnknownProp",
    ],
    [
      'documents = "all"\nlinks = ["signed_with"]\n[extractions.x.types.Customer]',
      "both ends",
    ],
    [
      'documents = "all"\nlinks = ["missing"]\n[extractions.x.types.Customer]',
      "both ends",
    ],
    [
      'documents = "all"\nlinks = "x"\n[extractions.x.types.Customer]',
      "both ends",
    ],
    [
      'documents = "all"\nextra = true\n[extractions.x.types.Customer]',
      "Unknown route",
    ],
    [
      'documents = "all"\n[extractions.x.types.Customer]\nextra = true',
      "Unknown route",
    ],
  ])("rejects invalid route scope %#", (source, message) =>
    expect(
      edit.validateEdit(
        bundle,
        put("extraction.x", `[extractions.x]\n${source}`),
      ),
    ).toContain(message),
  );
  it("accepts a route with all documents, implicit defaults and scoped link ends", () => {
    expect(
      edit.validateEdit(
        bundle,
        put(
          "extraction.x",
          '[extractions.x]\ndocuments = "all"\nlinks = ["signed_with"]\n[extractions.x.types.Customer]\n[extractions.x.types.Contract]\ncreate = true\nprops = ["signed_on"]',
        ),
      ),
    ).toBeUndefined();
    expect(
      edit.validateEdit(
        { ...bundle, ontology: { ok: false, error: "bad" } },
        put(
          "extraction.x",
          '[extractions.x]\ndocuments = "all"\n[extractions.x.types.Customer]',
        ),
      ),
    ).toContain("Unknown type");
  });
  it.each([
    // The engine's RuleShape and ConstraintShape require a description.
    ["rule.x", '[rules.x]\ndatalog = "x"', "description"],
    ["rule.x", '[rules.x]\ndescription = " "\ndatalog = "x"', "description"],
    ["rule.x", '[rules.x]\ndescription = 1\ndatalog = "x"', "description"],
    [
      "constraint.x",
      '[constraints.x]\nseverity = "warn"\ndatalog = "x"',
      "description",
    ],
    ["rule.x", '[rules.x]\ndescription = "d"', "Datalog"],
    ["rule.x", '[rules.x]\ndescription = "d"\ndatalog = " "', "Datalog"],
    ["rule.x", '[rules.x]\ndescription = "d"\ndatalog = 1', "Datalog"],
    [
      "rule.x",
      '[rules.x]\ndescription = "d"\ndatalog = "x"\nseverity = "warn"',
      "Unknown rule",
    ],
    [
      "constraint.x",
      '[constraints.x]\ndescription = "d"\ndatalog = "x"\nseverity = "danger"',
      "severity",
    ],
    [
      "constraint.x",
      '[constraints.x]\ndescription = "d"\ndatalog = "x"',
      "severity",
    ],
  ])("rejects invalid rule fields %#", (id, source, message) =>
    expect(edit.validateEdit(bundle, put(id, source))).toContain(message),
  );
  it.each(["block", "warn", "info"])("accepts %s constraints", (severity) =>
    expect(
      edit.validateEdit(
        bundle,
        put(
          "constraint.x",
          `[constraints.x]\ndescription = "d"\ndatalog = 'violation(i) :- Invoice(i). '\nseverity = "${severity}"`,
        ),
      ),
    ).toBeUndefined(),
  );
  it("stages one operation per item, removes an operation on revert and preserves other edits", () => {
    const changed = edit.identifierEdit(bundle, "Customer", { email: "exact" });
    const edits = edit.stageEdit(bundle, [rule], changed);
    expect(edits).toEqual([rule, changed]);
    expect(
      edit.stageEdit(
        bundle,
        edits,
        put("type.Customer", items["type.Customer"]!),
      ),
    ).toEqual([rule]);
    expect(
      edit.stageEdit(bundle, edits, {
        remove: { itemId: "extraction.contracts" },
      }),
    ).toHaveLength(3);
    expect(
      edit.stageEdit(bundle, [rule], {
        put: { ...rule.put!, toml: rule.put!.toml + "\n" },
      }),
    ).toHaveLength(1);
  });
  it("stages nothing for an untouched type without identifiers, and removes them all by leaving the key out", () => {
    const untouched = edit.identifierEdit(bundle, "Invoice", {});
    expect(untouched.put?.toml).not.toContain("identifiers");
    expect(edit.stageEdit(bundle, [], untouched)).toEqual([]);
    const none = edit.identifierEdit(bundle, "Customer", {});
    expect(toml.parse(none.put!.toml).types).toEqual({
      Customer: expect.not.objectContaining({ identifiers: expect.anything() }),
    });
    expect(edit.validateEdit(bundle, none)).toBeUndefined();
    expect(edit.stageEdit(bundle, [], none)).toEqual([none]);
  });
});

describe("route document sets", () => {
  const sets = new Map([
    ["set_acme_general", "General"],
    ["set_acme_board", "Board papers"],
  ]);
  const route = (documents: string) =>
    put(
      "extraction.contracts",
      `[extractions.contracts]\ndocuments = ${documents}\n[extractions.contracts.types.Contract]\ncreate = true`,
    );
  it("accepts set ids the ontology has, and all documents", () => {
    expect(
      edit.routeSetRefusal(
        route('["set_acme_general", "set_acme_board"]'),
        sets,
      ),
    ).toBeUndefined();
    expect(edit.routeSetRefusal(route('"all"'), sets)).toBeUndefined();
    expect(
      edit.routeSetRefusal(
        put("extraction.contracts", items["extraction.contracts"]!),
        sets,
      ),
    ).toBeUndefined();
  });
  it("refuses a set's name for its id, and an id no set has", () => {
    expect(edit.routeSetRefusal(route('["General"]'), sets)).toBe(
      "General is a set's name. Use its id: set_acme_general.",
    );
    expect(
      edit.routeSetRefusal(
        route('["set_acme_general", "set_acme_genral"]'),
        sets,
      ),
    ).toBe("No document set has the id set_acme_genral.");
    expect(edit.routeSetRefusal(route('["set_acme_general"]'), new Map())).toBe(
      "No document set has the id set_acme_general.",
    );
  });
  it("checks only a route being put", () => {
    expect(edit.routeSetRefusal(rule, new Map())).toBeUndefined();
    expect(
      edit.routeSetRefusal(
        { remove: { itemId: "extraction.contracts" } },
        new Map(),
      ),
    ).toBeUndefined();
  });
});

describe("preview contract", () => {
  const batch = [rule],
    snapshot = JSON.stringify(batch);
  const result = JSON.stringify({
    status: "revised",
    findings: [],
    cards: [],
    rules: { count: 0, evaluated: 0 },
  });
  const g: wfe.OntologyGeneration = {
    id: "g",
    status: "ONTOLOGY_GENERATION_STATUS_SUCCEEDED",
    revision: { parentVersionId: "v", dryRun: true, resultJson: result },
  };
  const revision = (r: { dryRun?: boolean; resultJson?: string }) => ({
    ...g,
    revision: { parentVersionId: "v", dryRun: true, resultJson: result, ...r },
  });
  // Without query access to the ontology's database, the result is withheld.
  const withheld: wfe.OntologyGeneration = {
    ...g,
    revision: { parentVersionId: "v", dryRun: true, resultWithheld: true },
  };
  it("allows only a completed successful dry run of the exact batch", () =>
    expect(edit.canCreateRevision(g, snapshot, batch)).toBe(true));
  it("allows a successful dry run whose result is withheld: Revise fails a refusal", () => {
    expect(edit.canCreateRevision(withheld, snapshot, batch)).toBe(true);
    for (const status of [
      "ONTOLOGY_GENERATION_STATUS_FAILED",
      "ONTOLOGY_GENERATION_STATUS_RUNNING",
    ] as const)
      expect(
        edit.canCreateRevision({ ...withheld, status }, snapshot, batch),
      ).toBe(false);
    expect(edit.canCreateRevision(withheld, "stale", batch)).toBe(false);
  });
  it.each([
    undefined,
    null,
    revision({ dryRun: false }),
    { ...g, revision: null },
    { ...g, resultVersionId: "unexpected" },
    revision({ resultJson: "invalid" }),
    { ...g, status: "ONTOLOGY_GENERATION_STATUS_RUNNING" },
    { ...g, status: "ONTOLOGY_GENERATION_STATUS_FAILED" },
    revision({
      resultJson: JSON.stringify({
        status: "refused",
        findings: [],
        cards: [],
      }),
    }),
    // A list's revision has no result: only a read of the generation does.
    revision({ resultJson: "" }),
  ] satisfies (wfe.OntologyGeneration | null | undefined)[])(
    "refuses an incomplete or refused preview %#",
    (g) => expect(edit.canCreateRevision(g, snapshot, batch)).toBe(false),
  );
  it("invalidates preview on any batch change or empty batch", () => {
    expect(edit.canCreateRevision(g, "stale", batch)).toBe(false);
    expect(edit.canCreateRevision(g, "[]", [])).toBe(false);
  });
});

describe("a rule or constraint edit on a version split into subgraphs", () => {
  const cut = subgraphs.checkPlan(bundle, CONTRACTS_SPLIT);
  if ("problems" in cut) throw new Error("the fixture split is refused");
  const split = readAgentBundle({
    ...fixture,
    ontology_toml: cut.ontologyToml,
  });
  const BODY =
    'description = "Large invoices."\ndatalog = "large(i) :- Invoice(i), i.amount_due > 1000000."\n';
  const large = (subgraph?: string) =>
    put(
      "rule.large",
      `[rules.large]\n${subgraph === undefined ? "" : `subgraph = ${JSON.stringify(subgraph)}\n`}${BODY}`,
    );
  const NO_SUBGRAPH =
    'rule `large` has no `subgraph`: every type, relation, rule and constraint names one once the ontology declares subgraphs; add `subgraph = "<name>"`';

  it("must name its subgraph", () => {
    expect(edit.editBoundaryProblem(split, large())).toEqual({
      code: "Validation",
      boundary: "no_subgraph",
      itemId: "rule.large",
      message: NO_SUBGRAPH,
    });
    expect(edit.validateEdit(split, large())).toBe(NO_SUBGRAPH);
    // A value that is no name is none.
    expect(
      edit.editBoundaryProblem(
        split,
        put("rule.large", `[rules.large]\nsubgraph = 3\n${BODY}`),
      )?.boundary,
    ).toBe("no_subgraph");
  });

  it("must name one the version declares", () => {
    const message =
      "rule `large` names subgraph `biling`, which is not declared: declare `[subgraphs.biling]`, or name one of billing, core";
    expect(edit.editBoundaryProblem(split, large("biling"))).toEqual({
      code: "Validation",
      boundary: "unknown_subgraph",
      itemId: "rule.large",
      message,
    });
    expect(edit.validateEdit(split, large("biling"))).toBe(message);
  });

  it("is taken with a declared subgraph, new or changed", () => {
    expect(edit.editBoundaryProblem(split, large("billing"))).toBeUndefined();
    expect(edit.validateEdit(split, large("billing"))).toBeUndefined();
    // An existing rule as the file has it, and moved to the other subgraph.
    const own = edit.editItems(split)["rule.co_signers"]!;
    expect(own).toContain('subgraph = "core"');
    expect(
      edit.validateEdit(split, put("rule.co_signers", own)),
    ).toBeUndefined();
    const moved = put(
      "rule.co_signers",
      own.replace('subgraph = "core"', 'subgraph = "billing"'),
    );
    expect(edit.validateEdit(split, moved)).toBeUndefined();
    // The move is checked as the batch leaves the files: billing reads
    // signed_with through core, which exports both its ends.
    expect(edit.batchBoundaryProblems(split, [moved])).toEqual([
      {
        code: "Validation",
        boundary: "rule_foreign_head",
        itemId: "rule.co_signers",
        message:
          "rule `co_signers` of subgraph `billing` derives relation `co_signed` of subgraph `core`: a rule derives only its own subgraph's relations; move the rule to `core`",
      },
    ]);
    expect(edit.batchBoundaryProblems(split, [large("billing")])).toEqual([]);
  });

  it("holds for a constraint, with its severity", () => {
    const dated = (subgraph?: string) =>
      put(
        "constraint.dated",
        `[constraints.dated]\n${subgraph ? `subgraph = "${subgraph}"\n` : ""}description = "Signed contracts are dated."\nseverity = "warn"\ndatalog = "violation(c) :- Contract(c), c.signed_on = null."\n`,
      );
    expect(edit.validateEdit(split, dated("core"))).toBeUndefined();
    expect(edit.editBoundaryProblem(split, dated())).toMatchObject({
      boundary: "no_subgraph",
      itemId: "constraint.dated",
      message: expect.stringContaining("constraint `dated` has no `subgraph`"),
    });
    // Its other fields are still checked.
    expect(
      edit.validateEdit(
        split,
        put(
          "constraint.dated",
          '[constraints.dated]\nsubgraph = "core"\ndescription = "d"\ndatalog = "x"\nextra = 1',
        ),
      ),
    ).toBe("Unknown rule field.");
  });

  it("names none on a whole version, which reads as it always did", () => {
    const message =
      "rule `large` names subgraph `billing`, but the ontology declares no subgraphs: remove the `subgraph` key";
    expect(edit.editBoundaryProblem(bundle, large("billing"))).toEqual({
      code: "Validation",
      boundary: "subgraph_without_subgraphs",
      itemId: "rule.large",
      message,
    });
    expect(edit.validateEdit(bundle, large("billing"))).toBe(message);
    expect(edit.editBoundaryProblem(bundle, large())).toBeUndefined();
    expect(edit.validateEdit(bundle, large())).toBeUndefined();
    // Nothing of a whole version crosses a boundary: no file is read.
    expect(edit.batchBoundaryProblems(bundle, [large("billing")])).toEqual([]);
  });

  it("says nothing of other edits, or of a snippet that isn't the item's", () => {
    for (const other of [
      { remove: { itemId: "rule.co_signers" } },
      put("extraction.contracts", "[extractions.contracts]"),
      put("rule.large", "["),
      put("rule.large", "[rules.other]\ndescription = 1"),
      put("rule.large", 'rules = "x"'),
      put("rule.bad name", "[rules.large]"),
    ] satisfies wfe.OntologyEdit[])
      expect(edit.editBoundaryProblem(split, other)).toBeUndefined();
  });

  it("checks a batch over what of it can be read", () => {
    // An edit of a kind the files don't hold, and a snippet that doesn't
    // parse, change nothing of the files the batch leaves.
    expect(
      edit.batchBoundaryProblems(split, [
        put("mapping.customers", "[mappings.customers]"),
        put("rule.large", "["),
        put("rule.large", "rules = 3"),
        large("billing"),
      ]),
    ).toEqual([]);
    // Files that don't parse are no draft the Edit tab edits.
    expect(
      edit.batchBoundaryProblems(
        readAgentBundle({
          ...fixture,
          ontology_toml: cut.ontologyToml,
          mappings_toml: "[",
        }),
        [large("billing")],
      ),
    ).toEqual([]);
  });

  it("starts a new rule or constraint with its subgraph line", () => {
    expect(edit.newItemSnippet(split, "rule", "overdue", null)).toBe(
      '[rules.overdue]\nsubgraph = "billing"\n',
    );
    expect(edit.newItemSnippet(split, "constraint", "", "core")).toBe(
      '[constraints.]\nsubgraph = "core"\n',
    );
    // What it starts as is taken once the rest is written.
    expect(
      edit.validateEdit(
        split,
        put(
          "rule.large",
          edit.newItemSnippet(split, "rule", "large", "billing") + BODY,
        ),
      ),
    ).toBeUndefined();
    // A route has no subgraph line, and a whole version's items start
    // empty, as they always did.
    expect(edit.newItemSnippet(split, "extraction", "forms", "core")).toBe("");
    for (const kind of ["rule", "constraint", "extraction"] as const)
      expect(edit.newItemSnippet(bundle, kind, "x", "core")).toBe("");
  });

  it("lists one subgraph's items while the page is read through it", () => {
    const listed = (of: typeof split, subgraph: string | null) =>
      Object.keys(edit.editItems(of)).filter((id) =>
        edit.itemInSubgraph(of, id, subgraph),
      );
    expect(listed(split, "billing")).toEqual([
      "type.Invoice",
      "rule.contract_invoices",
      "rule.invoiced",
      "rule.under_contract",
      "constraint.invoice_under_contract",
    ]);
    expect(listed(split, "core")).toEqual([
      "extraction.contracts",
      "type.Contract",
      "type.Customer",
      "rule.co_signers",
    ]);
    // Everything for no subgraph, and on a whole version whatever is asked.
    const all = Object.keys(edit.editItems(split));
    expect(listed(split, null)).toEqual(all);
    expect(listed(bundle, "billing")).toEqual(Object.keys(items));
    // A link is no item edited by hand: it has no row to show.
    expect(edit.itemInSubgraph(split, "link.billed_to", "billing")).toBe(false);
  });

  it("refuses a new link neither of whose ends' subgraphs uses the other", () => {
    // Contract alone in agreements, which like billing uses core only.
    const reduced = toml.parse(fixture.ontology_toml) as Record<string, any>;
    delete reduced.rules.contract_invoices;
    delete reduced.rules.under_contract;
    delete reduced.constraints;
    const files = {
      ...fixture,
      ontology_toml: toml.stringify(reduced),
      mappings_toml: fixture.mappings_toml.replace(
        '[extractions.contracts.types.Customer]\nprops = ["currency"]\n',
        "[extractions.contracts.types.Customer]\n",
      ),
    };
    const three = subgraphs.checkPlan(readAgentBundle(files), {
      subgraphs: {
        core: { description: "Customers.", exports: ["Customer"] },
        agreements: { description: "Contracts.", uses: ["core"] },
        billing: { description: "Invoices.", uses: ["core"] },
      },
      homes: {
        types: { Contract: "agreements", Customer: "core", Invoice: "billing" },
      },
    });
    if ("problems" in three) throw new Error(three.problems[0]!.message);
    const version = readAgentBundle({
      ...files,
      ontology_toml: three.ontologyToml,
    });
    const batch = [
      put(
        "link.agreed_invoice",
        '[links.agreed_invoice]\nfrom = "Contract"\nto = "Invoice"\ndescription = "The contract names the invoice."\n',
      ),
      put(
        "extraction.contracts",
        '[extractions.contracts]\ndocuments = ["set_acme_general"]\nlinks = ["signed_with", "agreed_invoice"]\n\n[extractions.contracts.types.Contract]\ncreate = true\nprops = ["signed_on", "term_months"]\n\n[extractions.contracts.types.Customer]\n\n[extractions.contracts.types.Invoice]\n',
      ),
    ];
    // Each edit is allowed on its own terms; together they cross.
    expect(batch.map((e) => edit.validateEdit(version, e, batch))).toEqual([
      undefined,
      undefined,
    ]);
    expect(
      edit
        .batchBoundaryProblems(version, batch)
        .map((p) => [p.boundary, p.itemId, p.message]),
    ).toEqual([
      [
        "link_unbridged",
        "link.agreed_invoice",
        "link `agreed_invoice` joins `Contract` (`agreements`) and `Invoice` (`billing`), and neither subgraph uses the other: add `billing` to `uses` of `agreements`, or move one of the types",
      ],
      [
        "route_resolves_hidden",
        "extraction.contracts",
        "route `contracts` of subgraph `agreements` resolves `Invoice`: `agreements` does not use `billing`: add `billing` to `uses` of `agreements`, or take `Invoice` out of the route",
      ],
    ]);
    // A removal leaves the files as valid as they were.
    expect(
      edit.batchBoundaryProblems(version, [
        { remove: { itemId: "rule.invoiced" } },
      ]),
    ).toEqual([]);
  });
});

describe("stored revision result", () => {
  it.each([
    undefined,
    "",
    "{",
    "null",
    "[]",
    "1",
    '"revised"',
    "{}",
    '{"status":"other","findings":[],"cards":[]}',
    '{"status":"revised","cards":[]}',
    '{"status":"revised","findings":[],"cards":{}}',
    '{"status":"revised","findings":[],"cards":[]}',
    '{"status":"revised","findings":[],"cards":[],"rules":{"count":1,"evaluated":2}}',
  ])("refuses missing or malformed envelopes: %s", (raw) =>
    expect(edit.readRevisionResult(raw)).toBeUndefined(),
  );
  it.each(["revised", "refused"] as const)(
    "preserves the engine's finding and card envelopes for %s",
    (status) => {
      const result = {
        status,
        ...(status === "revised" ? { rules: { count: 1, evaluated: 1 } } : {}),
        findings: [
          {
            code: "Lint",
            item_id: null,
            message: "<script>untrusted</script>",
          },
        ],
        cards: [
          {
            item: "constraint.check",
            verdict: "warn",
            card: { unmeasured: "load", reason: "untrusted" },
          },
        ],
      };
      expect(edit.readRevisionResult(JSON.stringify(result))).toEqual(result);
    },
  );
  it.each(["documents", "load", "entities", null])(
    "reads a card unmeasured on %s",
    (unmeasured) => {
      const result = {
        status: "refused",
        findings: [],
        cards: [
          { item: "constraint.check", verdict: "warn", card: { unmeasured } },
        ],
      };
      expect(edit.readRevisionResult(JSON.stringify(result))).toEqual(result);
    },
  );
  it("reads a refusal for measuring past the budget: one finding, no cards", () => {
    const result = {
      status: "refused",
      findings: [
        {
          code: "budget",
          item_id: null,
          message:
            "Measuring the revision on the load needs more than its budget.",
        },
      ],
      cards: [],
    };
    expect(edit.readRevisionResult(JSON.stringify(result))).toEqual(result);
  });
  it.each([
    { status: "revised", rules: { count: 2, evaluated: 1 } },
    // A budget finding never accompanies an accepted revision.
    {
      status: "revised",
      rules: { count: 0, evaluated: 0 },
      findings: [{ code: "budget", item_id: null, message: "x" }],
    },
    { status: "refused", rules: { count: 0, evaluated: 0 } },
    { status: "refused", rules: null },
    { status: "refused", definition: null },
    { status: "refused", definition: {} },
    ...[
      null,
      {},
      { code: "future", item_id: null, message: "x" },
      { code: "Lint", message: "x" },
      { code: "Lint", item_id: 1, message: "x" },
      { code: "Lint", item_id: null, message: null },
    ].map((f) => ({ status: "refused", findings: [f] })),
    ...[
      null,
      {},
      { item_id: "rule.a", verdict: "rule", card: {} },
      { item: "rule.a", verdict: "future", card: {} },
      { item: "rule.a", verdict: "rule", card: [] },
      { item: "rule.a", verdict: "warn", card: { unmeasured: "future" } },
      { item: "rule.a", verdict: "warn", card: { unmeasured: 1 } },
    ].map((c) => ({ status: "refused", cards: [c] })),
  ])("rejects invalid engine evidence and unions %#", (value) => {
    expect(
      edit.readRevisionResult(
        JSON.stringify({ findings: [], cards: [], ...value }),
      ),
    ).toBeUndefined();
  });

  // A split's counts are its parent's as they are: only its result may be
  // revised with a rule still unevaluated.
  const unevaluated = {
    status: "revised",
    findings: [],
    cards: [],
    rules: { count: 6, evaluated: 5 },
  };
  it("reads a split's revised result whose rules aren't all evaluated", () => {
    const raw = JSON.stringify(unevaluated);
    expect(edit.readRevisionResult(raw)).toBeUndefined();
    expect(edit.readRevisionResult(raw, { split: false })).toBeUndefined();
    expect(edit.readRevisionResult(raw, { split: true })).toEqual(unevaluated);
  });
  it.each([
    { rules: { count: 5, evaluated: 6 } },
    { rules: null },
    { rules: undefined },
    { status: "refused" },
  ])("still refuses a split's malformed counts %#", (value) =>
    expect(
      edit.readRevisionResult(JSON.stringify({ ...unevaluated, ...value }), {
        split: true,
      }),
    ).toBeUndefined(),
  );

  it("keeps a finding's boundary when it is one it knows, and leaves any other out", () => {
    const finding = {
      code: "Validation",
      item_id: "link.billed_to",
      message: "link `billed_to` joins two subgraphs",
    };
    const read = (boundary?: unknown) =>
      edit.readRevisionResult(
        JSON.stringify({
          status: "refused",
          findings: [{ ...finding, boundary }],
          cards: [],
        }),
      )?.findings;
    expect(read("link_unbridged")).toEqual([
      { ...finding, boundary: "link_unbridged" },
    ]);
    // A code from a newer engine, a value that is no code, null and none:
    // the finding is read, without a boundary.
    for (const unknown of ["link_teleports", 7, null, undefined]) {
      expect(read(unknown)).toEqual([finding]);
      expect(read(unknown)![0]).not.toHaveProperty("boundary");
    }
  });
});

describe("refusals as people read them", () => {
  it("leaves the engine's code out and starts with a capital", () => {
    expect(edit.refusalText("EditNotAllowed: a link can't change.")).toBe(
      "A link can't change.",
    );
    expect(
      edit.refusalText(
        "EnrichmentClueKind: email must be an email identifier.",
      ),
    ).toBe("Email must be an email identifier.");
    // A prop or table that starts it keeps its case.
    expect(
      edit.refusalText(
        "EnrichmentSharedOwner: current_title is already filled by contacts.",
      ),
    ).toBe("current_title is already filled by contacts.");
    expect(edit.refusalText("UnknownProp: amount.")).toBe(
      "amount isn’t a property of this type.",
    );
    // Words with no code, or a colon of their own, are as written.
    expect(edit.refusalText("This item does not exist.")).toBe(
      "This item does not exist.",
    );
    expect(edit.refusalText("Unknown identifier kind: phone.")).toBe(
      "Unknown identifier kind: phone.",
    );
    // Either way it ends as a sentence does.
    expect(
      edit.refusalText("TimeInConstraint: today is allowed in rules"),
    ).toBe("Today is allowed in rules.");
    expect(edit.refusalText("the revision failed")).toBe(
      "The revision failed.",
    );
    // What validateEdit returns still has its code, for the tests and agent.
    expect(
      edit.validateEdit(
        bundle,
        put(
          "link.billed_to",
          '[links.billed_to]\nfrom = "Invoice"\nto = "Contract"',
        ),
      ),
    ).toMatch(/^EditNotAllowed: /);
  });

  it("names every finding and verdict in words", () => {
    for (const text of [
      ...Object.values(edit.FINDING_TEXT),
      ...Object.values(edit.VERDICT_TEXT),
    ])
      expect(text).toMatch(/^[A-Z][a-z’ ]+$/);
  });
});
