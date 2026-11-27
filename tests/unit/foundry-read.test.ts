import { describe, expect, it } from "vitest";
import {
  outcomeOf,
  parseEntityResult,
  parseEvidenceResult,
  parseExplainResult,
  parseFailure,
  parsePatternResult,
  parsePred,
  parseQueryResult,
  parseReadResult,
  parseStepPred,
  parseUnfilled,
  parseVia,
  parseViolationsResult,
  predString,
  unfilledText,
} from "@/shared/foundry-read";
import { contractErrors } from "../../mock/agent-contract";

// The ontology agent's Read result as the WFE carries it: an envelope of outcomes in the reads' order, each parsed by its
// read's parser, keeping only what is well formed. Every well-formed
// fixture here is the engine's JSON: it fits read_result.json.

const globex = { type: "Customer", id: "cus_GLOBEX01" };
const initech = { type: "Customer", id: "cus_INITECH2" };
const msa = { type: "Contract", id: "master services agreement" };
const fits = (value: unknown, def = "Answer") =>
  expect(contractErrors(`read_result#/$defs/${def}`, value)).toEqual([]);

describe("the read envelope", () => {
  it("keeps each outcome in order, a failure's code and fields checked", () => {
    const body = {
      asked_at: "2026-10-19",
      results: [
        { ok: { kind: "pattern", rows: [] } },
        { error: { code: "budget", message: "too deep", limit: 2000000 } },
        {
          error: {
            code: "too_broad",
            message: "too many",
            limit: 20000,
            count: 31000,
          },
        },
        {
          error: {
            code: "invalid",
            message: "no such prop",
            pointer: "/start/where/0",
          },
        },
      ],
      stats: { instances: 40, wall_ms: 8, helix_requests: 0, requests: [] },
    };
    expect(contractErrors("read_result", body)).toEqual([]);
    expect(
      parseReadResult(
        JSON.stringify({
          ...body,
          results: [...body.results, { error: { code: "made_up" } }, "junk"],
        }),
      ),
    ).toEqual({
      askedAt: "2026-10-19",
      results: [
        { ok: true, value: { kind: "pattern", rows: [] } },
        {
          ok: false,
          error: { code: "budget", message: "too deep", limit: 2000000 },
        },
        {
          ok: false,
          error: {
            code: "too_broad",
            message: "too many",
            limit: 20000,
            count: 31000,
          },
        },
        {
          ok: false,
          error: {
            code: "invalid",
            message: "no such prop",
            pointer: "/start/where/0",
          },
        },
        { ok: false, error: { code: "invalid", message: "The read failed." } },
        { ok: false, error: { code: "invalid", message: "The read failed." } },
      ],
      stats: { instances: 40, wallMs: 8 },
    });
  });

  it("refuses a failure without the fields its code carries", () => {
    const malformed = { code: "invalid", message: "The read failed." };
    expect(parseFailure({ code: "budget", message: "m" })).toEqual(malformed);
    expect(parseFailure({ code: "hub", message: "m", limit: -1 })).toEqual(
      malformed,
    );
    expect(parseFailure({ code: "too_broad", message: "m", limit: 5 })).toEqual(
      malformed,
    );
    expect(parseFailure(null)).toEqual(malformed);
    expect(parseFailure({ code: "unknown_entity" })).toEqual({
      code: "unknown_entity",
      message: "The read failed.",
    });
    expect(
      parseFailure({ code: "invalid", message: "m", pointer: null }),
    ).toEqual({ code: "invalid", message: "m" });
  });

  it("refuses what isn't an envelope", () => {
    expect(parseReadResult("")).toBeUndefined();
    expect(parseReadResult("{")).toBeUndefined();
    expect(parseReadResult("[]")).toBeUndefined();
    expect(parseReadResult('{"results":{}}')).toBeUndefined();
    expect(parseReadResult('{"results":[]}')).toMatchObject({
      askedAt: "",
      results: [],
      stats: { instances: 0, wallMs: 0 },
    });
  });

  it("keeps the day a read was as of, and current_only failures", () => {
    const body = {
      asked_at: "2026-11-18",
      valid_at: "2026-03-01",
      results: [
        {
          ok: {
            kind: "view",
            ontology_toml: "o",
            mappings_toml: "m",
            partial: [],
          },
        },
        {
          error: {
            code: "current_only",
            message:
              "a query reads the load as it is now, so it can't answer as of 2026-03-01 (valid_at)",
          },
        },
      ],
      stats: { instances: 0, wall_ms: 1, helix_requests: 0, requests: [] },
    };
    expect(contractErrors("read_result", body)).toEqual([]);
    const parsed = parseReadResult(JSON.stringify(body));
    expect(parsed).toMatchObject({
      askedAt: "2026-11-18",
      validAt: "2026-03-01",
    });
    expect(parsed?.results[1]).toEqual({
      ok: false,
      error: {
        code: "current_only",
        message:
          "a query reads the load as it is now, so it can't answer as of 2026-03-01 (valid_at)",
      },
    });
    expect(
      parseReadResult(JSON.stringify({ ...body, valid_at: null })),
    ).not.toHaveProperty("validAt");
    expect(parseFailure({ code: "current_only" })).toEqual({
      code: "current_only",
      message: "The read failed.",
    });
  });

  it("parses an ok by its read's parser; a malformed ok is invalid", () => {
    expect(
      outcomeOf(
        { ok: true, value: { kind: "pattern", rows: [] } },
        parsePatternResult,
      ),
    ).toEqual({ ok: true, value: { rows: [], unfilled: [] } });
    // An answer of another kind doesn't parse as this one.
    expect(
      outcomeOf(
        { ok: true, value: { kind: "explain", steps: [], root: null } },
        parsePatternResult,
      ),
    ).toEqual({
      ok: false,
      error: { code: "invalid", message: "The read's result is malformed." },
    });
    const error = {
      ok: false as const,
      error: { code: "hub" as const, message: "m", limit: 10000 },
    };
    expect(outcomeOf(error, parsePatternResult)).toBe(error);
    expect(outcomeOf(undefined, parsePatternResult)).toMatchObject({
      ok: false,
      error: { code: "invalid" },
    });
  });
});

describe("preds and vias", () => {
  it("reads a pred's kind and name", () => {
    expect(parsePred("link:billed_to")).toEqual({
      kind: "link",
      name: "billed_to",
    });
    expect(parsePred("relation:co_signed")).toEqual({
      kind: "relation",
      name: "co_signed",
    });
    expect(parsePred("violation:a.b")).toEqual({
      kind: "violation",
      name: "a.b",
    });
    for (const bad of [
      "derived:",
      ":x",
      "type:Customer",
      "has:x",
      "x",
      3,
      null,
    ])
      expect(parsePred(bad), String(bad)).toBeUndefined();
    // A proof's steps also name types and `has`.
    expect(parseStepPred("type:Customer")).toEqual({
      kind: "type",
      name: "Customer",
    });
    expect(parseStepPred("has:billed_to")).toEqual({
      kind: "has",
      name: "billed_to",
    });
    // And a value rule's tests, as the rule writes them.
    expect(parseStepPred("test:due_on < today - 30d")).toEqual({
      kind: "test",
      name: "due_on < today - 30d",
    });
    expect(parseStepPred("compare:amount > limit")).toEqual({
      kind: "compare",
      name: "amount > limit",
    });
    expect(parseStepPred("kind:x")).toBeUndefined();
    expect(predString({ kind: "derived", name: "covers" })).toBe(
      "derived:covers",
    );
  });

  it("reads how a step holds", () => {
    for (const kind of ["stated", "property", "type", "member", "not"])
      expect(parseVia(kind)).toEqual({ kind });
    expect(parseVia("rule:co_signers")).toEqual({
      kind: "rule",
      name: "co_signers",
    });
    expect(parseVia("constraint:invoice_under_contract")).toEqual({
      kind: "constraint",
      name: "invoice_under_contract",
    });
    expect(parseVia("decl:co_signed.symmetric")).toEqual({
      kind: "decl",
      owner: "co_signed",
      decl: "symmetric",
    });
    expect(parseVia("decl:contains.inverse_of.in")).toEqual({
      kind: "decl",
      owner: "contains",
      decl: "inverse_of.in",
    });
    for (const bad of [
      "rule:",
      "constraint:",
      "decl:x",
      "decl:.y",
      "proved",
      1,
    ])
      expect(parseVia(bad), String(bad)).toBeUndefined();
  });
});

describe("an entity read", () => {
  it("keeps derived facts, flags, live violations and failed parts", () => {
    const ok = {
      kind: "entity",
      entity: globex,
      derived: [
        {
          pred: "relation:co_signed",
          holder: null,
          args: [globex, initech],
          basis: "derived",
          rules: ["decl:co_signed.symmetric", "rule:co_signers"],
        },
        {
          pred: "link:signed_with",
          holder: "link:signed_with",
          args: [msa, globex],
          basis: "both",
          rules: ["rule:signers"],
        },
      ],
      flags: [{ name: "invoiced", rules: ["rule:invoiced"] }],
      violations: [
        {
          constraint: "co_signed.self_loop",
          severity: "warn",
          entities: [globex],
          stored: false,
        },
      ],
      errors: [
        {
          pred: "derived:covers",
          code: "budget",
          message: "too deep",
          limit: 64,
        },
        { pred: "violations", code: "hub", message: "a hub", limit: 10000 },
      ],
    };
    fits(ok);
    const malformed = {
      ...ok,
      derived: [
        ...ok.derived,
        // A holder that isn't a link, one arg, a stated basis, a bad ref.
        { ...ok.derived[0], holder: "relation:co_signed" },
        { ...ok.derived[0], args: [globex] },
        { ...ok.derived[0], basis: "stated" },
        { ...ok.derived[0], args: [msa, { type: "X" }] },
      ],
      flags: [...ok.flags, { name: "" }, { rules: [] }, 3],
      violations: [
        ...ok.violations,
        { constraint: "x", severity: "fatal", entities: [], stored: true },
        { constraint: "x", severity: "warn", entities: [] },
      ],
      errors: [
        ...ok.errors,
        // A code it doesn't know still fails its part.
        { pred: "derived:invoiced", code: "slow", message: "m" },
        { pred: "nope", code: "invalid", message: "m" },
        // Not a code an entity read's part fails by.
        { pred: "derived:x", code: "unknown_entity", message: "m" },
      ],
    };
    expect(parseEntityResult(malformed)).toEqual({
      entity: globex,
      derived: [
        {
          pred: { kind: "relation", name: "co_signed" },
          holder: null,
          args: [globex, initech],
          basis: "derived",
          rules: ["decl:co_signed.symmetric", "rule:co_signers"],
        },
        {
          pred: { kind: "link", name: "signed_with" },
          holder: "signed_with",
          args: [msa, globex],
          basis: "both",
          rules: ["rule:signers"],
        },
      ],
      flags: [{ name: "invoiced", rules: ["rule:invoiced"] }],
      violations: [
        {
          constraint: "co_signed.self_loop",
          severity: "warn",
          entities: [globex],
          stored: false,
        },
      ],
      errors: [
        {
          part: { kind: "derived", name: "covers" },
          failure: { code: "budget", message: "too deep", limit: 64 },
        },
        {
          part: "violations",
          failure: { code: "hub", message: "a hub", limit: 10000 },
        },
        {
          part: { kind: "derived", name: "invoiced" },
          failure: { code: "invalid", message: "The read failed." },
        },
      ],
      unfilled: [],
    });
    expect(parseEntityResult([])).toBeUndefined();
    expect(parseEntityResult({ kind: "entity" })).toBeUndefined();
    expect(parseEntityResult({ kind: "pattern", entity: globex })).toBe(
      undefined,
    );
    expect(parseEntityResult({ kind: "entity", entity: globex })).toEqual({
      entity: globex,
      derived: [],
      flags: [],
      violations: [],
      errors: [],
      unfilled: [],
    });
  });
});

describe("a pattern read", () => {
  it("keeps rows with their holder, basis and rules", () => {
    const ok = {
      kind: "pattern",
      rows: [
        {
          args: [globex, initech],
          holder: null,
          basis: "derived",
          rules: ["rule:co_signers"],
        },
        {
          args: [msa, globex],
          holder: "link:signed_with",
          basis: "stated",
          rules: [],
        },
      ],
    };
    fits(ok);
    expect(
      parsePatternResult({
        ...ok,
        rows: [
          ...ok.rows,
          { args: [msa, globex], holder: null, basis: "guessed" },
          { args: "x", holder: null, basis: "both" },
          { args: [msa, globex], basis: "both" },
        ],
      }),
    ).toEqual({
      rows: [
        {
          args: [globex, initech],
          holder: null,
          basis: "derived",
          rules: ["rule:co_signers"],
        },
        {
          args: [msa, globex],
          holder: "signed_with",
          basis: "stated",
          rules: [],
        },
      ],
      unfilled: [],
    });
  });
});

describe("an explain read", () => {
  const steps = [
    {
      pred: "link:signed_with",
      args: [msa, globex],
      via: "stated",
      premises: [],
    },
    {
      pred: "link:signed_with",
      args: [msa, initech],
      via: "stated",
      premises: [],
    },
    {
      pred: "type:Customer",
      args: [globex],
      via: "type",
      premises: [],
    },
    {
      pred: "derived:blocked",
      args: [globex, null],
      via: "not",
      premises: [],
    },
    {
      pred: "relation:co_signed",
      args: [globex, initech],
      via: "rule:co_signers",
      premises: [0, 1, 2, 3],
    },
  ];

  it("keeps a proof whose premises are steps", () => {
    fits({ kind: "explain", steps, root: 4 });
    const p = parseExplainResult({ kind: "explain", steps, root: 4 });
    expect(p?.root).toBe(4);
    expect(p?.steps[4]).toEqual({
      pred: { kind: "relation", name: "co_signed" },
      args: [globex, initech],
      via: { kind: "rule", name: "co_signers" },
      premises: [0, 1, 2, 3],
    });
    expect(p?.steps[2]).toMatchObject({
      pred: { kind: "type", name: "Customer" },
      via: { kind: "type" },
    });
    // A `not` step's open place is null.
    expect(p?.steps[3]?.args).toEqual([globex, null]);
    // A value rule's property test keeps the test it stands for.
    const tested = {
      kind: "explain",
      steps: [
        {
          test: "amount > 1000",
          pred: "test:amount > 1000",
          args: [msa],
          via: "property",
          premises: [],
        },
        {
          test: "absent signed_on",
          pred: "test:signed_on != null",
          args: [msa],
          via: "not",
          premises: [],
        },
        {
          pred: "derived:large_unsigned",
          args: [msa],
          via: "rule:large_unsigned",
          premises: [0, 1],
        },
      ],
      root: 2,
    };
    fits(tested);
    expect(parseExplainResult(tested)?.steps).toEqual([
      {
        pred: { kind: "test", name: "amount > 1000" },
        args: [msa],
        via: { kind: "property" },
        premises: [],
        test: "amount > 1000",
      },
      {
        pred: { kind: "test", name: "signed_on != null" },
        args: [msa],
        via: { kind: "not" },
        premises: [],
        test: "absent signed_on",
      },
      {
        pred: { kind: "derived", name: "large_unsigned" },
        args: [msa],
        via: { kind: "rule", name: "large_unsigned" },
        premises: [0, 1],
      },
    ]);
    // A fact that doesn't hold has no root.
    const none = { kind: "explain", steps: [], root: null };
    fits(none);
    expect(parseExplainResult(none)).toEqual({
      steps: [],
      root: null,
      unfilled: [],
    });
  });

  it("refuses half a proof: a bad step, a premise or root out of range, a cycle", () => {
    const proof = (s: unknown[], root: unknown) =>
      parseExplainResult({ kind: "explain", steps: s, root });
    expect(proof([...steps, 1], 4)).toBeUndefined();
    expect(proof([{ ...steps[0], via: "magic" }], 0)).toBeUndefined();
    // A null arg only in a `not` step.
    expect(proof([{ ...steps[0], args: [msa, null] }], 0)).toBeUndefined();
    expect(proof([{ ...steps[0], premises: [-1] }], 0)).toBeUndefined();
    expect(proof([{ ...steps[0], premises: [3] }], 0)).toBeUndefined();
    expect(proof(steps, 5)).toBeUndefined();
    expect(proof(steps, "2")).toBeUndefined();
    expect(parseExplainResult({ kind: "explain", root: 0 })).toBeUndefined();
    expect(parseExplainResult({ steps, root: 4 })).toBeUndefined();
    expect(
      proof(
        [
          { ...steps[4], premises: [1] },
          { ...steps[4], premises: [0] },
        ],
        0,
      ),
    ).toBeUndefined();
    // A premise shared by two steps is no cycle.
    expect(
      proof([steps[0], { ...steps[4], premises: [0, 0] }], 1),
    ).toBeDefined();
  });
});

describe("a violations read", () => {
  it("keeps a page of records and the key of the next", () => {
    const record = {
      violation_key: "k1",
      constraint: "invoice_under_contract",
      version: "draft",
      severity: "warn",
      entities: [{ type: "Invoice", id: "in_1004" }],
      opened_by: "sweep",
    };
    const ok = { kind: "violations", records: [record], next: "k1" };
    fits(ok);
    expect(
      parseViolationsResult({
        ...ok,
        records: [...ok.records, { ...record, violation_key: "" }],
      }),
    ).toEqual({
      records: [
        {
          key: "k1",
          constraint: "invoice_under_contract",
          version: "draft",
          severity: "warn",
          entities: [{ type: "Invoice", id: "in_1004" }],
          openedBy: "sweep",
        },
      ],
      next: "k1",
      unfilled: [],
    });
    const last = { kind: "violations", records: [], next: null };
    fits(last);
    expect(parseViolationsResult(last)).toEqual({
      records: [],
      next: null,
      unfilled: [],
    });
    expect(parseViolationsResult(null)).toBeUndefined();
  });
});

describe("an evidence read", () => {
  it("keeps quotes and rows", () => {
    const ok = {
      kind: "evidence",
      items: [
        {
          kind: "quote",
          doc_id: "doc_1",
          section: 1,
          start: 4,
          end: 20,
          quote: "signed with Globex",
          confidence: 0.93,
        },
        {
          kind: "row",
          source: "src_1",
          mapping: "invoices",
          row_key: "in_1001",
          confidence: 1,
        },
      ],
    };
    fits(ok);
    expect(
      parseEvidenceResult({
        ...ok,
        items: [
          ...ok.items,
          { kind: "row", source: "src_1" },
          { kind: "quote", doc_id: "doc_1", section: 1, start: 9, end: 2 },
          { kind: "other" },
        ],
      }),
    ).toEqual({
      items: [
        {
          kind: "quote",
          documentId: "doc_1",
          section: 1,
          start: 4,
          end: 20,
          quote: "signed with Globex",
          confidence: 0.93,
        },
        {
          kind: "row",
          source: "src_1",
          mapping: "invoices",
          rowKey: "in_1001",
          confidence: 1,
        },
      ],
    });
    expect(parseEvidenceResult("x")).toBeUndefined();
  });

  it("keeps the value a property's quote states", () => {
    const quote = {
      kind: "quote",
      doc_id: "doc_1",
      section: 0,
      start: 0,
      end: 12,
      quote: "Net 30 terms",
      confidence: 0.9,
    };
    const ok = {
      kind: "evidence",
      items: [
        { ...quote, value: "net_30" },
        { ...quote, value: 30 },
        { ...quote, value: { nested: true } },
      ],
    };
    fits(ok);
    expect(
      parseEvidenceResult(ok)?.items.map((i) =>
        i.kind === "quote" ? i.value : null,
      ),
    ).toEqual(["net_30", 30, undefined]);
  });

  it("flags a quote of an undated document, read as of a day", () => {
    const quote = {
      kind: "quote",
      doc_id: "doc_1",
      section: 0,
      start: 0,
      end: 12,
      quote: "Net 30 terms",
      confidence: 0.9,
    };
    const ok = {
      kind: "evidence",
      items: [{ ...quote, undated: true }, quote, { ...quote, undated: false }],
    };
    fits(ok);
    expect(
      parseEvidenceResult({
        ...ok,
        items: [...ok.items, { ...quote, undated: "yes" }],
      })?.items.map((i) => i.kind === "quote" && i.undated),
    ).toEqual([true, undefined, undefined, undefined]);
  });
});

describe("a query read", () => {
  const echo = {
    start: { type: "Invoice", where: [], ids: null, text: null },
    steps: [{ via: "billed_to", dir: "out", to: "Customer", where: [] }],
    filters: [],
    return: {
      rows: {
        columns: [
          { at: 0, prop: null },
          { at: 1, prop: null },
        ],
        order_by: null,
        limit: 50,
      },
    },
  };
  const stats = { matched: 2, patterns: 1, terminal: "rust" };

  it("keeps rows, their cells as given and the edges well formed", () => {
    const ok = {
      kind: "query",
      query_echo: echo,
      result: {
        kind: "rows",
        rows: [
          {
            cells: [
              { type: "Invoice", id: "in_1", name: "in_1" },
              { ...globex, name: "Globex" },
            ],
            edges: [
              {
                step: 0,
                fact: {
                  link: "billed_to",
                  subject: { type: "Invoice", id: "in_1" },
                  object: globex,
                },
              },
            ],
          },
          {
            cells: [
              { type: "Invoice", id: "in_2", name: "in_2" },
              { ...initech, name: "Initech" },
            ],
            edges: [
              {
                step: 0,
                derived: {
                  pred: "relation:billed",
                  args: [{ type: "Invoice", id: "in_2" }, initech],
                },
              },
            ],
          },
        ],
        total: 7,
      },
      stats,
    };
    fits(ok);
    expect(parseQueryResult(ok)).toEqual({
      kind: "rows",
      rows: [
        {
          cells: ok.result.rows[0]!.cells,
          edges: [
            {
              step: 0,
              fact: {
                link: "billed_to",
                subject: { type: "Invoice", id: "in_1" },
                object: globex,
              },
            },
          ],
        },
        {
          cells: ok.result.rows[1]!.cells,
          edges: [
            {
              step: 0,
              derived: {
                pred: "relation:billed",
                args: [{ type: "Invoice", id: "in_2" }, initech],
              },
            },
          ],
        },
      ],
      total: 7,
      unfilled: [],
    });
    // An edge or row that isn't well formed is left out.
    expect(
      parseQueryResult({
        kind: "query",
        result: {
          kind: "rows",
          rows: [
            {
              cells: [1],
              edges: [
                { step: -1, fact: {} },
                { step: 0, fact: { link: "x" } },
                { step: 0, derived: { pred: "p", args: [{}] } },
                "e",
              ],
            },
            { edges: [] },
            "row",
          ],
          total: 1,
        },
      }),
    ).toEqual({
      kind: "rows",
      rows: [{ cells: [1], edges: [] }],
      total: 1,
      unfilled: [],
    });
  });

  it("keeps a count, and refuses other answers", () => {
    const ok = {
      kind: "query",
      query_echo: { ...echo, return: { count: { distinct_at: null } } },
      result: { kind: "count", count: 3 },
      stats,
    };
    fits(ok);
    expect(parseQueryResult(ok)).toEqual({
      kind: "count",
      count: 3,
      unfilled: [],
    });
    for (const bad of [
      { kind: "query", result: { kind: "count", count: -1 } },
      { kind: "query", result: { kind: "rows", rows: [] } },
      { kind: "query", result: { kind: "rows", rows: {}, total: 1 } },
      {
        kind: "query",
        result: { kind: "group_count", groups: [], total_groups: 0 },
      },
      { kind: "evidence", items: [] },
      null,
    ])
      expect(parseQueryResult(bad)).toBeUndefined();
  });
});

describe("rules over empty properties (4.29.0)", () => {
  const never = {
    rule: "rule:no_expansion_hold",
    negated: false,
    type: "Account",
    prop: "freeze_date",
    filled: 0,
    of: 157,
    note: "never filled in this load",
  };
  const low = {
    rule: "constraint:untiered",
    negated: false,
    type: "Account",
    prop: "tier",
    filled: 3,
    of: 157,
    note: "filled on 3 of 157 in this load",
  };
  const account = { type: "Account", id: "sacme" };

  it("rides on every rule-derived answer, and fits the contract", () => {
    const entity = {
      kind: "entity",
      entity: account,
      derived: [],
      flags: [{ name: "no_expansion_hold", rules: ["rule:no_expansion_hold"] }],
      violations: [],
      errors: [],
      unfilled: [never, low],
    };
    fits(entity);
    expect(parseEntityResult(entity)?.unfilled).toEqual([never, low]);
    const pattern = {
      kind: "pattern",
      rows: [{ args: [account], holder: null, basis: "derived", rules: [] }],
      unfilled: [never],
    };
    fits(pattern);
    expect(parsePatternResult(pattern)?.unfilled).toEqual([never]);
    const explain = {
      kind: "explain",
      steps: [],
      root: null,
      unfilled: [never],
    };
    fits(explain);
    expect(parseExplainResult(explain)?.unfilled).toEqual([never]);
    const page = {
      kind: "violations",
      records: [],
      next: null,
      unfilled: [low],
    };
    fits(page);
    expect(parseViolationsResult(page)?.unfilled).toEqual([low]);
  });

  it("is empty where an engine says nothing, and keeps only well-formed entries", () => {
    expect(
      parseEntityResult({ kind: "entity", entity: account })?.unfilled,
    ).toEqual([]);
    expect(parseUnfilled(undefined)).toEqual([]);
    expect(
      parseUnfilled({
        unfilled: [
          never,
          { ...never, filled: 200 },
          { ...never, note: undefined },
          { ...never, of: -1 },
          { ...never, negated: "no" },
          "never filled",
          low,
        ],
      }),
    ).toEqual([never, low]);
  });

  it("reads as a sentence naming the rule and the field", () => {
    expect(unfilledText(never)).toBe(
      "“no_expansion_hold” reads Account.freeze_date under “not”, and it is never filled in this load: that “not” checked nothing there.",
    );
    expect(unfilledText(low)).toBe(
      "“untiered” reads Account.tier under “not”, and it is filled on 3 of 157 in this load: that “not” checked nothing there.",
    );
    // A query's `not_holds` negates the rule itself.
    expect(
      unfilledText({ ...never, rule: "rule:on_hold", negated: true }),
    ).toBe(
      "“on_hold” fails where Account.freeze_date is empty, and it is never filled in this load: “not on_hold” checked nothing there.",
    );
  });

  it("rides on a query's answer, its count or its rows", () => {
    const count = {
      kind: "query",
      query_echo: { start: { type: "Account" }, return: { count: {} } },
      result: { kind: "count", count: 157 },
      stats: { matched: 0, patterns: 0, terminal: "store" },
      unfilled: [never],
    };
    expect(parseQueryResult(count)).toEqual({
      kind: "count",
      count: 157,
      unfilled: [never],
    });
    expect(
      parseQueryResult({ ...count, unfilled: undefined })?.unfilled,
    ).toEqual([]);
  });
});
