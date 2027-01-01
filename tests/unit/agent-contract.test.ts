import { readFileSync } from "node:fs";
import { afterEach, describe, expect, it, vi } from "vitest";
import {
  AGENT_CONTRACT_VERSION,
  contractErrors,
} from "../../mock/agent-contract";
import agentBundle from "../../mock/fixtures/agent-bundle.json";
import {
  ENGINE_QUESTIONS,
  ZONE_QUESTIONS,
} from "../../mock/fixtures/generation-questions";
import acme from "../../backend/onboarding/sample/acme.json";
import contracts from "../../mock/fixtures/agent-bundle-contracts.json";
import {
  ACME_REFUSED,
  ACME_SPLIT,
  CONTRACTS_SPLIT,
} from "../../mock/fixtures/subgraphs";
import {
  draftFromTables,
  proposePlan,
  proposeSplit,
} from "../../mock/routes/ontology-agent";
import {
  reviseDefinition,
  splitDefinition,
} from "../../mock/routes/ontology-revise";
import type * as wfe from "@/shared/wfe";
import { readAgentBundle } from "@/web/areas/ontology/model";
import * as splitModel from "@/web/areas/ontology/split-model";

// The ontology agent's Read and Ask JSON, held to the schemas vendored in
// contract/ontology_agent, and its Probe result, whose
// model failures and probe details Settings › AI models words. Here: the vendored version,
// and the reads the SPA sends. The mock's answers are checked where they
// are made (mock-rules, foundry-mock and questions-mock tests), and the
// fixtures the parsers' tests read where they are read (foundry-read and
// ask-model tests).

afterEach(() => vi.unstubAllGlobals());

describe("the vendored agent contract", () => {
  it("is 4.52.0, the engine that takes declared unique keys, says a provider's refusals, caps a question's reads, writes in a workspace's answer style, names the cap that stopped a question, groups by hour of day, day of week and time zone, declares subgraphs, routes a question through them, drafts and plans them one at a time, moves a load to a version in place , takes mappings, types and links out and says what a question and an Extract have spent as they go", () => {
    expect(AGENT_CONTRACT_VERSION).toBe("4.52.0 sha256:43d5487bba93ad5a");
  });

  it("takes a question's scope as route, only or all, and refuses any other", () => {
    const scope = (s: unknown) =>
      contractErrors("ask_request#/$defs/AskScope", s);
    expect(scope({ route: { start: ["billing", "bilings"] } })).toEqual([]);
    expect(scope({ route: {} })).toEqual([]);
    expect(scope({ route: { start: Array(16).fill("é".repeat(64)) } })).toEqual(
      [],
    );
    expect(scope({ only: ["core", "billing"] })).toEqual([]);
    expect(scope({ all: {} })).toEqual([]);
    for (const bad of [
      { route: { start: Array(17).fill("core") } },
      { route: { start: ["x".repeat(65)] } },
      { route: { start: [], x: 1 } },
      { only: [] },
      { only: ["core", "core"] },
      { only: ["Core"] },
      { only: ["all"] },
      { only: ["foundry_usage"] },
      { all: { x: 1 } },
      { route: {}, all: {} },
      { pick: ["core"] },
      "all",
    ])
      expect(scope(bad), JSON.stringify(bad)).not.toEqual([]);
  });

  it("records where a split question read, each mode with its own reasons, and a gap of what it didn't open", () => {
    const record = (s: unknown) =>
      contractErrors("ask_result#/$defs/ScopeRecord", s);
    expect(
      record({
        mode: "route",
        opened: [
          { subgraph: "core", by: "base" },
          { subgraph: "billing", by: "start" },
          { subgraph: "accounts", by: "focus" },
          { subgraph: "orders", by: "question" },
          { subgraph: "usage", by: "route" },
          { subgraph: "support", by: "widen" },
        ],
        unopened: ["hr"],
        ignored: ["bilings"],
      }),
    ).toEqual([]);
    expect(
      record({
        mode: "only",
        opened: [
          { subgraph: "core", by: "base" },
          { subgraph: "billing", by: "pinned" },
        ],
        unopened: ["usage"],
      }),
    ).toEqual([]);
    expect(
      record({ mode: "all", opened: [{ subgraph: "core", by: "all" }] }),
    ).toEqual([]);
    for (const bad of [
      {
        mode: "only",
        opened: [{ subgraph: "core", by: "widen" }],
        unopened: [],
      },
      { mode: "all", opened: [{ subgraph: "core", by: "pinned" }] },
      // Only a routed question's words open a subgraph.
      {
        mode: "only",
        opened: [{ subgraph: "core", by: "question" }],
        unopened: [],
      },
      { mode: "all", opened: [{ subgraph: "core", by: "question" }] },
      { mode: "all", opened: [], unopened: [] },
      { mode: "route", opened: [], unopened: [] },
      { mode: "pick", opened: [] },
      {
        mode: "only",
        opened: [{ subgraph: "Core", by: "base" }],
        unopened: [],
      },
    ])
      expect(record(bad), JSON.stringify(bad)).not.toEqual([]);
    const gap = (kind: string) =>
      contractErrors("ask_result", {
        status: "cannot_answer",
        reason: "r",
        gap: "g",
        kind,
        queries: [],
        usage: { input: 0, cache_read: 0, cache_write: 0, output: 0, usd: 0 },
      });
    expect(gap("not_opened")).toEqual([]);
    expect(gap("out_of_scope")).not.toEqual([]);
  });

  it("takes an answer style, every field optional, and refuses one out of its bounds", () => {
    const style = (s: unknown) =>
      contractErrors("ask_request#/$defs/AskStyle", s);
    expect(style({})).toEqual([]);
    expect(
      style({
        language: "pt-BR",
        length: "short",
        instruction: "Use British spelling.",
      }),
    ).toEqual([]);
    expect(style({ language: null, instruction: null })).toEqual([]);
    expect(style({ length: "brief" })).not.toEqual([]);
    expect(style({ language: "french language" })).not.toEqual([]);
    expect(style({ instruction: "x".repeat(301) })).not.toEqual([]);
    expect(style({ instruction: "two\nlines" })).not.toEqual([]);
    expect(style({ instruction: "   " })).not.toEqual([]);
    expect(style({ tone: "warm" })).not.toEqual([]);
  });

  it("takes asked_at for as_of, and refuses as_of", () => {
    const result = {
      asked_at: "2026-11-18",
      results: [],
      stats: { instances: 0, wall_ms: 1 },
    };
    expect(contractErrors("read_result", result)).toEqual([]);
    expect(
      contractErrors("read_result", { ...result, valid_at: "2026-03-01" }),
    ).toEqual([]);
    const { asked_at, ...rest } = result;
    expect(
      contractErrors("read_result", { ...rest, as_of: asked_at }),
    ).not.toEqual([]);
  });

  it("checks a value against a schema or one of its definitions", () => {
    expect(
      contractErrors("read_request#/$defs/ReadItem", {
        entity: { type: "Customer", id: "cus_1" },
      }),
    ).toEqual([]);
    expect(
      contractErrors("read_request#/$defs/ReadItem", {
        entity: { type: "Customer", id: "cus_1", name: "x" },
      }),
    ).not.toEqual([]);
    expect(() => contractErrors("ask_event#/$defs/Nope", {})).toThrow(
      /no schema/,
    );
  });
});

describe("the reads the SPA sends", () => {
  it("fit read_request.json's ReadItem", async () => {
    const sent: unknown[] = [];
    vi.stubGlobal(
      "fetch",
      vi.fn(async (url: string, init?: RequestInit) => {
        if (url === "/papi/csrf")
          return Response.json({ token: "t", expiresInSeconds: 600 });
        sent.push(...JSON.parse(JSON.parse(String(init?.body)).readsJson));
        return Response.json({
          resultJson: JSON.stringify({
            asked_at: "2026-10-19",
            results: [{ error: { code: "unknown_entity", message: "none" } }],
            stats: { instances: 0, wall_ms: 1 },
          }),
        });
      }),
    );
    const { graphReadQueries } = await import("@/web/areas/explore/graph-read");
    const globex = { type: "Customer", key: "cus_GLOBEX01" };
    await graphReadQueries.entity("ws", "o", "load_1", globex).queryFn({});
    await graphReadQueries
      .entity("ws", "o", "load_1", { type: "Contract", name: "msa" })
      .queryFn({});
    await graphReadQueries
      .explain(
        "ws",
        "o",
        "load_1",
        { kind: "violation", name: "invoice_under_contract" },
        [{ type: "Invoice", id: "in_1" }],
      )
      .queryFn({});
    expect(sent).toHaveLength(3);
    for (const read of sent)
      expect(contractErrors("read_request#/$defs/ReadItem", read)).toEqual([]);
  });
});

describe("the questions the mock's ontology agent asks", () => {
  it("fit turn_result.json's Question: before a draft, in drafts, in the fixture", () => {
    const drafted = draftFromTables(
      [
        {
          connector: { id: "con_1", name: "Shop" },
          table: {
            name: "orders",
            columns: [
              { name: "number", type: "text" },
              { name: "status", type: "text" },
              { name: "customer_id", type: "text" },
            ],
            foreignKeys: [
              {
                column: "customer_id",
                referencedTable: "customers",
                referencedColumn: "id",
              },
            ],
          },
        },
        {
          connector: { id: "con_1", name: "Shop" },
          table: { name: "notes", columns: [{ name: "body", type: "text" }] },
        },
      ],
      "Orders",
    );
    const questions = [
      ...ENGINE_QUESTIONS,
      ...ZONE_QUESTIONS,
      ...(drafted.questions || []),
      ...agentBundle.questions,
    ];
    // A keyless table with columns to choose from, a key into a table the
    // draft didn't read, and a keyless table of one column (asked in words).
    expect(drafted.questions?.map((q) => q.options?.length)).toEqual([3, 2, 0]);
    expect(questions.length).toBeGreaterThan(ENGINE_QUESTIONS.length + 3);
    for (const q of questions)
      expect(contractErrors("turn_result#/$defs/Question", q)).toEqual([]);
  });
});

describe("the mock's Revise results", () => {
  // What a revision's `resultJson` holds is the engine's result without its
  // definition, which revise_result.json requires of a revised one: so a
  // refused result is held to the schema whole, and a revised one by part.
  const fits = (
    r: wfe.OntologyReviseResult & { definition?: Record<string, unknown> },
  ) => {
    const { definition: _, ...stored } = r;
    if (stored.status === "refused")
      expect(contractErrors("revise_result", stored)).toEqual([]);
    else
      expect(
        contractErrors("revise_result#/$defs/RuleCounts", stored.rules),
      ).toEqual([]);
    for (const finding of stored.findings)
      expect(contractErrors("revise_result#/$defs/Finding", finding)).toEqual(
        [],
      );
    for (const card of stored.cards)
      expect(contractErrors("revise_result#/$defs/Card", card)).toEqual([]);
    return stored;
  };
  const draft = { ...contracts, rules: { count: 5, evaluated: 5 } };
  const constraint: wfe.OntologyEdit = {
    put: {
      itemId: "constraint.large",
      toml: '[constraints.large]\ndescription = "Large invoices need approval."\nseverity = "warn"\ndatalog = \'violation(i) :- Invoice(i), i.amount_due > 1000000.\'',
    },
  };
  const split = () => {
    const r = splitDefinition(draft, CONTRACTS_SPLIT);
    if (r.status !== "revised") throw new Error("refused");
    return r.definition!;
  };

  it("fit revise_result.json for a partition, refused and revised", () => {
    expect(fits(splitDefinition(acme, ACME_SPLIT)).status).toBe("revised");
    expect(fits(splitDefinition(draft, CONTRACTS_SPLIT)).status).toBe(
      "revised",
    );
    // With the draft's open lint.
    expect(
      fits(splitDefinition(draft, CONTRACTS_SPLIT, true)).findings.map(
        (f) => f.code,
      ),
    ).toEqual(["Lint"]);
    // A draft with an unevaluated rule.
    expect(
      fits(
        splitDefinition(
          { ...contracts, rules: { count: 6, evaluated: 5 } },
          CONTRACTS_SPLIT,
        ),
      ).status,
    ).toBe("revised");
    // Every boundary finding of the refused cut carries its `boundary`.
    const refused = fits(splitDefinition(acme, ACME_REFUSED));
    expect(refused.findings).toHaveLength(6);
    expect(refused.findings.every((f) => !!f.boundary)).toBe(true);
    // Pass 1, a plan-only code, and no subgraph at all.
    const refusals: wfe.OntologyPartition[] = [
      { ...CONTRACTS_SPLIT, homes: { types: { Contract: "core" } } },
      {
        ...CONTRACTS_SPLIT,
        homes: { types: { ...CONTRACTS_SPLIT.homes.types, Acount: "core" } },
      },
      { subgraphs: {}, homes: { types: {} } },
    ];
    for (const partition of refusals)
      expect(fits(splitDefinition(draft, partition)).status).toBe("refused");
  });

  it("fit revise_result.json for edits, on a whole and on a split version", () => {
    for (const definition of [draft, split()]) {
      // Measured with a card, on no load and on a comparable one.
      expect(
        fits(reviseDefinition(definition, [constraint], "none", true)).cards,
      ).toHaveLength(definition === draft ? 1 : 0);
      fits(reviseDefinition(definition, [constraint], "comparable"));
      // Refused for its budget, for an edit outside the allowlist, and for
      // a subgraph, which only a partition changes.
      expect(
        fits(reviseDefinition(definition, [constraint], "over_budget")).status,
      ).toBe("refused");
      expect(
        fits(
          reviseDefinition(
            definition,
            [
              {
                put: {
                  itemId: "link.billed_to",
                  toml: '[links.billed_to]\nfrom = "Invoice"\nto = "Contract"',
                },
              },
              { remove: { itemId: "subgraph.core" } },
            ],
            "none",
          ),
        ).findings.map((f) => f.code),
      ).toEqual(["EditNotAllowed", "EditNotAllowed"]);
    }
    // A boundary refusal of an edit: a rule put that drops its `subgraph`.
    const dropped = fits(
      reviseDefinition(
        split(),
        [
          {
            put: {
              itemId: "rule.invoiced",
              toml: '[rules.invoiced]\ndescription = "A customer is invoiced once an invoice bills it."\ndatalog = "invoiced(c) :- billed_to(i, c)."\n',
            },
          },
        ],
        "none",
      ),
    );
    expect(dropped.findings).toMatchObject([
      { code: "Validation", boundary: "no_subgraph" },
    ]);
  });

  it("are held to the vendored Revise schemas, the request's too", () => {
    expect(
      contractErrors("revise_result#/$defs/Finding", { code: "Nope" }),
    ).not.toEqual([]);
    expect(
      contractErrors("revise_request#/$defs/Edit", {
        put: { item_id: "rule.r", toml: "" },
      }),
    ).toEqual([]);
  });
});

describe("the partitions the site and the mock send", () => {
  it("fit revise_request.json's Plan: the fixtures, and what the editor builds from each start", () => {
    for (const plan of [ACME_SPLIT, ACME_REFUSED, CONTRACTS_SPLIT])
      expect(contractErrors("revise_request#/$defs/Plan", plan)).toEqual([]);
    const cut = splitDefinition(contracts, CONTRACTS_SPLIT);
    if (cut.status !== "revised") throw new Error("refused");
    for (const definition of [acme, contracts, cut.definition!]) {
      const draft = splitModel.named(
        splitModel.startDraft(readAgentBundle(definition)),
      );
      if (!draft) throw new Error("a start draft with a name problem");
      expect(
        contractErrors(
          "revise_request#/$defs/Plan",
          splitModel.toPartition(draft),
        ),
      ).toEqual([]);
    }
    expect(
      contractErrors("revise_request#/$defs/Plan", {
        ...CONTRACTS_SPLIT,
        bridges: [],
      }),
    ).not.toEqual([]);
  });
});

describe("the synced WFE contract", () => {
  const swagger = JSON.parse(
    readFileSync("contract/foundry.swagger.json", "utf8"),
  ) as {
    definitions: Record<
      string,
      { properties?: Record<string, unknown>; enum?: string[] }
    >;
  };
  it.each([
    ["v1OntologyVersion", "subgraphs"],
    ["v1OntologyVersion", "splitAvailable"],
    ["v1FoundryOntology", "subgraphs"],
    ["v1FoundryOntologyCurrentLoad", "versionId"],
    ["FoundryServiceReviseOntologyVersionBody", "partition"],
    ["v1OntologyVersionResponse", "loadMove"],
    ["v1OntologyRevision", "split"],
    ["v1FoundryLoadMove", "moved"],
    ["v1FoundryLoadMove", "kept"],
  ])("has %s.%s, which wfe.ts names", (definition, field) => {
    expect(swagger.definitions[definition]?.properties).toHaveProperty(field);
  });

  it("keeps a load for the reasons wfe.ts names", () => {
    const reasons: NonNullable<
      NonNullable<wfe.FoundryLoadMove["kept"]>["reason"]
    >[] = [
      "FOUNDRY_LOAD_KEPT_REASON_NEEDS_LOAD",
      "FOUNDRY_LOAD_KEPT_REASON_BUSY",
    ];
    expect(swagger.definitions.v1FoundryLoadKeptReason?.enum).toEqual([
      "FOUNDRY_LOAD_KEPT_REASON_UNSPECIFIED",
      ...reasons,
    ]);
  });
});

describe("the Plan results a planning generation's proposal holds", () => {
  // What wfe.ts types as AgentPlanResult, held to plan_result.json: each
  // literal type-checks as the site reads it and fits what the engine
  // writes, and so does every answer of the mock's agent.
  const usage = {
    input: 1200,
    cache_read: 0,
    cache_write: 0,
    output: 300,
    usd: 0.04,
  };
  const draft: wfe.AgentPlanResult = {
    status: "done",
    usage,
    draft: {
      suggest: "plan",
      reason: "Sales and support share only customers.",
      subgraphs: [
        {
          name: "core",
          description: "Customers.",
          uses: [],
          sources: ["src_1a2b3c4d5e6f7a8b"],
        },
        {
          name: "sales",
          description: "Orders and their lines.",
          uses: ["core"],
          sources: ["src_9f8e7d6c5b4a3f2e", "src_1a2b3c4d5e6f7a8b"],
        },
        {
          name: "support",
          description: "Tickets.",
          uses: ["core"],
          sources: ["set_tickets"],
        },
      ],
      left_out: [
        {
          source: "src_0000000000000000",
          reason: "audit log, not about the goal",
        },
        { source: "doc_renewals", reason: "not placed" },
      ],
    },
    findings: [
      { kind: "merged_cycle", subgraphs: ["sales", "billing"], into: "sales" },
      {
        kind: "over_cap_split",
        subgraph: "sales",
        into: ["sales", "sales_2"],
        units: 24,
      },
      { kind: "unplaced_source", sources: ["doc_renewals"] },
      { kind: "unknown_source", count: 2 },
      { kind: "too_many_subgraphs", subgraph: "misc", into: "core" },
      { kind: "core_formed", subgraphs: ["people", "accounts"] },
    ],
  };
  const split: wfe.AgentPlanResult = {
    status: "done",
    usage,
    partition: {
      subgraphs: {
        core: {
          description: "Customers and contracts.",
          uses: [],
          exports: ["Customer"],
        },
        billing: { description: "Invoices.", uses: ["core"], exports: [] },
      },
      homes: {
        types: { Contract: "core", Customer: "core", Invoice: "billing" },
        relations: {},
        rules: { invoiced: "billing" },
        constraints: {},
      },
    },
    findings: [
      { kind: "homeless_item", items: ["rule.renewal_due"], into: "core" },
      { kind: "unknown_type", count: 1 },
      {
        kind: "merged_crossing",
        subgraphs: ["core", "billing"],
        into: "core",
        item: "mapping.invoices",
      },
      {
        kind: "merged_crossing",
        subgraphs: ["core", "billing"],
        into: "core",
        item: null,
      },
    ],
  };
  const failed: wfe.AgentPlanResult[] = [
    {
      status: "failed",
      usage,
      error: "The model refused the request.",
      failure: "refused",
    },
    {
      status: "failed",
      usage,
      error: "The plan would cost more than $0.50.",
      failure: null,
    },
    { status: "failed", usage, error: "The model's answer wasn't a plan." },
  ];

  it("fit plan_result.json: a draft plan, a split and each failure", () => {
    for (const result of [draft, split, ...failed])
      expect(contractErrors("plan_result", result)).toEqual([]);
  });

  it("fit plan_result.json as the mock's agent answers them", () => {
    const table = (id: string, group: string, references: string[] = []) => ({
      id,
      kind: "table" as const,
      name: id,
      group,
      references,
    });
    const answers: wfe.AgentPlanResult[] = [
      // A plan with a core, one draft, a group split over the cap, and
      // past 16 subgraphs.
      proposePlan(
        [
          table("src_customers", "billing"),
          table("src_invoices", "billing", ["src_customers"]),
          table("src_tickets", "support", ["src_customers"]),
        ],
        30,
      ),
      proposePlan([table("src_a", "shop")], 30),
      proposePlan(
        Array.from({ length: 5 }, (_, i) => table(`src_${i}`, "shop")),
        2,
      ),
      proposePlan(
        Array.from({ length: 20 }, (_, i) => table(`src_${i}`, `group${i}`)),
        30,
      ),
      // The contracts draft cut by where its types come from, and a
      // version with no types, which fails.
      proposeSplit(readAgentBundle(contracts), (id) =>
        id.startsWith("src_") ? "billing" : undefined,
      ),
      proposeSplit(
        readAgentBundle({ ontology_toml: "", mappings_toml: "" }),
        () => undefined,
      ),
    ];
    expect(answers.map((a) => a.status)).toEqual([
      "done",
      "done",
      "done",
      "done",
      "done",
      "failed",
    ]);
    for (const answer of answers)
      expect(contractErrors("plan_result", answer)).toEqual([]);
  });

  it("are refused by plan_result.json when they aren't the engine's", () => {
    const bad: unknown[] = [
      // A draft and a partition at once.
      { ...draft, partition: (split as { partition: unknown }).partition },
      // Done without its findings; failed without its usage.
      { status: "done", usage, draft: (draft as { draft: unknown }).draft },
      { status: "failed", error: "x" },
      // Failed without why, or with a failure the contract doesn't name.
      { status: "failed", usage },
      { status: "failed", usage, error: "x", failure: "busy" },
      // A suggestion, a name and a finding it doesn't know.
      {
        ...draft,
        draft: { ...(draft as { draft: object }).draft, suggest: "maybe" },
      },
      {
        ...draft,
        draft: {
          ...(draft as { draft: object }).draft,
          subgraphs: [
            { name: "all", description: "x", uses: [], sources: ["src_1"] },
          ],
        },
      },
      { ...draft, findings: [{ kind: "merged_everything" }] },
      // A partition without every home's map.
      { ...split, partition: { subgraphs: {}, homes: { types: {} } } },
    ];
    for (const result of bad)
      expect(
        contractErrors("plan_result", result),
        JSON.stringify(result),
      ).not.toEqual([]);
  });

  it("are asked for by plan_request.json's Inventory: tables, files and sets", () => {
    const inventory = {
      goal: "Customers, their orders and their tickets.",
      unit_cap: 16,
      sources: [
        {
          kind: "table",
          id: "src_9f8e7d6c5b4a3f2e",
          name: "public.orders",
          columns: ["id", "customer_id"],
          rows: 1200,
          foreign_keys: [
            { to: "src_1a2b3c4d5e6f7a8b", columns: [["customer_id", "id"]] },
          ],
        },
        { kind: "table", id: "src_1a2b3c4d5e6f7a8b", name: "public.customers" },
        { kind: "file", id: "doc_renewals", name: "General / renewals.csv" },
        { kind: "set", id: "set_tickets", name: "Tickets", documents: 40 },
      ],
    };
    expect(contractErrors("plan_request#/$defs/Inventory", inventory)).toEqual(
      [],
    );
    for (const bad of [
      { sources: inventory.sources },
      { ...inventory, sources: [{ kind: "row", id: "x", name: "y" }] },
      {
        ...inventory,
        sources: [
          {
            kind: "table",
            id: "src_1",
            name: "t",
            foreign_keys: [{ to: "src_2", columns: [["a"]] }],
          },
        ],
      },
    ])
      expect(contractErrors("plan_request#/$defs/Inventory", bad)).not.toEqual(
        [],
      );
  });
});

describe("the subgraph plan types wfe.ts writes from the swagger", () => {
  const swagger = JSON.parse(
    readFileSync("contract/foundry.swagger.json", "utf8"),
  ) as {
    definitions: Record<
      string,
      { properties?: Record<string, unknown>; enum?: string[] }
    >;
  };
  // Every field of a definition, named once by the type written from it:
  // `Record<keyof T, true>` fails to compile with a field missing or extra,
  // and the swagger's properties are compared with it here.
  const keys = <T>(fields: Record<keyof T, true>) => Object.keys(fields).sort();
  const of = (definition: string) =>
    Object.keys(swagger.definitions[definition]?.properties || {}).sort();

  it.each([
    [
      "v1OntologyPlan",
      keys<wfe.OntologyPlan>({
        id: true,
        ontologyId: true,
        state: true,
        revision: true,
        plan: true,
        baseVersionId: true,
        proposedByGenerationId: true,
        reviewAfterFirst: true,
        pauseRequested: true,
        maxUsdMicros: true,
        loadWhenDone: true,
        holdReason: true,
        holdEntry: true,
        holdDetail: true,
        estimate: true,
        driverUserId: true,
        createdByUserId: true,
        confirmedAt: true,
        expiresAt: true,
        createdAt: true,
        updatedAt: true,
        steps: true,
        spentUsdMicros: true,
        headVersionId: true,
        unitCap: true,
        maxTables: true,
        wanted: true,
      }),
    ],
    [
      "v1OntologyPlanDraft",
      keys<wfe.DraftPlan>({
        goal: true,
        entries: true,
        leftOut: true,
        includeDependents: true,
      }),
    ],
    [
      "v1OntologyPlanEntry",
      keys<wfe.PlanEntry>({
        name: true,
        description: true,
        uses: true,
        sources: true,
        mode: true,
      }),
    ],
    [
      "v1OntologyPlanSource",
      keys<wfe.PlanSourceRef>({
        table: true,
        file: true,
        set: true,
        eventSource: true,
      }),
    ],
    [
      "v1OntologyPlanLeftOut",
      keys<wfe.PlanLeftOut>({ source: true, reason: true }),
    ],
    [
      "v1OntologyPlanEstimate",
      keys<wfe.PlanEstimate>({
        entries: true,
        usdMicros: true,
        secs: true,
        ceilingUsdMicros: true,
        usdMicrosPerUnit: true,
        secsPerUnit: true,
        samples: true,
        measured: true,
      }),
    ],
    [
      "v1OntologyPlanEntryEstimate",
      keys<wfe.PlanEntryEstimate>({ units: true, usdMicros: true, secs: true }),
    ],
    [
      "v1OntologyPlanStep",
      keys<wfe.PlanStep>({
        generationId: true,
        entry: true,
        mode: true,
        status: true,
        progress: true,
        spentUsdMicros: true,
        resultVersionId: true,
        error: true,
        createdAt: true,
        finishedAt: true,
        answersDueAt: true,
        finished: true,
      }),
    ],
    [
      "v1OntologyPlanWanted",
      keys<wfe.PlanWanted>({ exports: true, uses: true }),
    ],
    [
      "v1OntologyPlanWantedExport",
      keys<NonNullable<wfe.PlanWanted["exports"]>[number]>({
        subgraph: true,
        type: true,
      }),
    ],
    [
      "v1FoundryOntologyLivePlan",
      keys<wfe.FoundryOntologyLivePlan>({
        id: true,
        state: true,
        holdReason: true,
        entryName: true,
      }),
    ],
    [
      "v1OntologyGenerationPlanStep",
      keys<wfe.OntologyGenerationPlanStep>({
        planId: true,
        entry: true,
        mode: true,
        subgraph: true,
      }),
    ],
    [
      "v1OntologyGenerationPropose",
      keys<wfe.OntologyGenerationPropose>({
        kind: true,
        proposedPlanId: true,
        versionId: true,
      }),
    ],
    [
      "v1OntologyVersionSubgraph",
      keys<wfe.OntologyVersionSubgraph>({
        name: true,
        description: true,
        types: true,
        digest: true,
        sources: true,
        review: true,
      }),
    ],
    [
      "v1OntologySubgraphReview",
      keys<wfe.OntologySubgraphReview>({ state: true, byName: true, at: true }),
    ],
    ["v1OntologyPlanResponse", keys<wfe.OntologyPlanResponse>({ plan: true })],
    [
      "v1OntologyVersionSubgraphResponse",
      keys<wfe.OntologyVersionSubgraphResponse>({ subgraph: true }),
    ],
    [
      "v1AdviseOntologyPlanResponse",
      keys<wfe.PlanAdvice>({ suggest: true, reason: true }),
    ],
    [
      "FoundryServiceProposeOntologyPlanBody",
      keys<wfe.ProposeOntologyPlanRequest>({
        goal: true,
        connectorIds: true,
        documentSetIds: true,
        noConnectors: true,
        eventSources: true,
        loadWhenDone: true,
      }),
    ],
    ["FoundryServiceProposeOntologySubgraphsBody", []],
    [
      "FoundryServiceCreateOntologyPlanBody",
      keys<wfe.CreateOntologyPlanRequest>({ plan: true }),
    ],
    [
      "FoundryServiceUpdateOntologyPlanBody",
      keys<wfe.UpdateOntologyPlanRequest>({ revision: true, plan: true }),
    ],
    [
      "FoundryServiceRunOntologyPlanBody",
      keys<wfe.RunOntologyPlanRequest>({
        revision: true,
        confirm: true,
        continue: true,
        pause: true,
        cancel: true,
      }),
    ],
    [
      "v1OntologyPlanConfirm",
      keys<wfe.PlanConfirm>({
        reviewAfterFirst: true,
        maxUsdMicros: true,
        loadWhenDone: true,
      }),
    ],
    [
      "v1OntologyPlanContinue",
      keys<wfe.PlanContinue>({ exports: true, maxUsdMicros: true }),
    ],
    [
      "FoundryServiceVerifyOntologySubgraphBody",
      keys<wfe.VerifyOntologySubgraphRequest>({ digest: true }),
    ],
    [
      "FoundryServiceAdviseOntologyPlanBody",
      keys<wfe.AdviseOntologyPlanRequest>({
        goal: true,
        connectorIds: true,
        documentSetIds: true,
        eventSources: true,
      }),
    ],
  ])("%s has exactly the fields wfe.ts names", (definition, fields) => {
    expect(of(definition)).toEqual(fields);
  });

  it.each([
    ["v1OntologyGeneration", "planStep"],
    ["v1OntologyGeneration", "propose"],
    ["v1OntologyGeneration", "proposal"],
    ["v1FoundryOntology", "livePlan"],
    ["v1ListFoundryOntologiesResponse", "subgraphPlans"],
  ])("has %s.%s, which wfe.ts names", (definition, field) => {
    expect(swagger.definitions[definition]?.properties).toHaveProperty(field);
  });

  it("names the enums' values as the swagger does", () => {
    const advice: NonNullable<wfe.PlanAdvice["suggest"]>[] = [
      "ONTOLOGY_PLAN_SUGGESTION_UNSPECIFIED",
      "ONTOLOGY_PLAN_SUGGESTION_PLAN",
      "ONTOLOGY_PLAN_SUGGESTION_ONE_DRAFT",
    ];
    expect(swagger.definitions.v1OntologyPlanSuggestion?.enum).toEqual(advice);
    const exports: NonNullable<wfe.PlanContinue["exports"]>[] = [
      "ONTOLOGY_PLAN_EXPORTS_APPLY",
      "ONTOLOGY_PLAN_EXPORTS_SKIP",
    ];
    expect(swagger.definitions.v1OntologyPlanExports?.enum).toEqual([
      "ONTOLOGY_PLAN_EXPORTS_UNSPECIFIED",
      ...exports,
    ]);
    const reviews: wfe.OntologySubgraphReviewState[] = [
      "ONTOLOGY_SUBGRAPH_REVIEW_STATE_UNSPECIFIED",
      "ONTOLOGY_SUBGRAPH_REVIEW_STATE_VERIFIED",
      "ONTOLOGY_SUBGRAPH_REVIEW_STATE_CHANGED",
    ];
    expect(swagger.definitions.v1OntologySubgraphReviewState?.enum).toEqual(
      reviews,
    );
  });

  // The lower-case words the swagger lists in its descriptions, which the
  // union types name one by one.
  it.each([
    [
      "v1OntologyPlan",
      "state",
      [
        "proposed",
        "running",
        "holding",
        "done",
        "cancelled",
        "expired",
      ] satisfies wfe.PlanState[],
    ],
    [
      "v1OntologyPlan",
      "holdReason",
      [
        "review",
        "failed",
        "capped",
        "exports_wanted",
        "ceiling",
        "driver_gone",
        "refused",
        "too_large",
        "paused",
      ] satisfies wfe.HoldReason[],
    ],
    [
      "v1OntologyPlanStep",
      "mode",
      ["draft", "redraft", "exports", "continue"] satisfies wfe.PlanStepMode[],
    ],
    [
      "v1OntologyPlanEntry",
      "mode",
      ["draft", "redraft"] satisfies wfe.PlanEntryMode[],
    ],
    [
      "v1OntologyGenerationPropose",
      "kind",
      ["draft", "split"] satisfies NonNullable<
        wfe.OntologyGenerationPropose["kind"]
      >[],
    ],
  ])("says each of %s.%s's words", (definition, field, words) => {
    const said = String(
      (
        swagger.definitions[definition]?.properties?.[field] as {
          description?: string;
        }
      )?.description,
    );
    for (const word of words) expect(said).toMatch(new RegExp(`\\b${word}\\b`));
  });
});
