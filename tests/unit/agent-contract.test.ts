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
import acme from "../../backend/sample/acme.json";
import contracts from "../../mock/fixtures/agent-bundle-contracts.json";
import {
  ACME_REFUSED,
  ACME_SPLIT,
  CONTRACTS_SPLIT,
} from "../../mock/fixtures/subgraphs";
import { draftFromTables } from "../../mock/routes/ontology-agent";
import {
  reviseDefinition,
  splitDefinition,
} from "../../mock/routes/ontology-revise";
import type * as wfe from "@/shared/wfe";

// The ontology agent's Read and Ask JSON, held to the schemas vendored in
// contract/ontology_agent, and its Probe result, whose
// model failures and probe details Settings › AI models words. Here: the vendored version,
// and the reads the SPA sends. The mock's answers are checked where they
// are made (mock-rules, foundry-mock and questions-mock tests), and the
// fixtures the parsers' tests read where they are read (foundry-read and
// ask-model tests).

afterEach(() => vi.unstubAllGlobals());

describe("the vendored agent contract", () => {
  it("is 4.47.0, the engine that takes declared unique keys, says a provider's refusals, caps a question's reads, writes in a workspace's answer style, names the cap that stopped a question, groups by hour of day, day of week and time zone and declares subgraphs", () => {
    expect(AGENT_CONTRACT_VERSION).toBe("4.47.0 sha256:0c2df24c3d2908eb");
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
              { remove: { itemId: "link.billed_to" } },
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
