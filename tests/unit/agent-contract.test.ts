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
import { draftFromTables } from "../../mock/routes/ontology-agent";

// The ontology agent's Read and Ask JSON, held to the schemas vendored in
// contract/ontology_agent, and its Probe result, whose
// model failures and probe details Settings › AI models words. Here: the vendored version,
// and the reads the SPA sends. The mock's answers are checked where they
// are made (mock-rules, foundry-mock and questions-mock tests), and the
// fixtures the parsers' tests read where they are read (foundry-read and
// ask-model tests).

afterEach(() => vi.unstubAllGlobals());

describe("the vendored agent contract", () => {
  it("is 4.36.0, the engine whose Read plans measures and judges what a reader may see", () => {
    expect(AGENT_CONTRACT_VERSION).toBe("4.36.0 sha256:99b6bfb4881593e2");
  });

  it("takes asked_at for as_of, and refuses as_of", () => {
    const result = {
      asked_at: "2026-11-18",
      results: [],
      stats: { instances: 0, wall_ms: 1, helix_requests: 0, requests: [] },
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
            stats: {
              instances: 0,
              wall_ms: 1,
              helix_requests: 0,
              requests: [0],
            },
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

// What the findings goldens hold of the engine: the plan's queries, the reads
// the hunt and decision need, the mock graph's answers to them and every
// evidence a finding's proof rests on, each held to the schemas.
describe("the findings goldens", () => {
  const golden = <T>(name: string) =>
    JSON.parse(
      readFileSync(
        new URL(
          `../../backend/findings/testdata/mock/${name}`,
          import.meta.url,
        ),
        "utf8",
      ),
    ) as T;
  type Item = Record<string, unknown>;
  const itemErrors = (read: unknown) =>
    contractErrors("read_request#/$defs/ReadItem", read);

  it("plans measures whose every read is one the engine takes, and answers it as it does", () => {
    const plans = golden<{
      days: Record<string, { measures: { query: unknown; more: unknown[] }[] }>;
    }>("measures.json");
    expect(Object.keys(plans.days)).toHaveLength(2);
    for (const [day, plan] of Object.entries(plans.days)) {
      expect(
        contractErrors("read_result#/$defs/Answer", {
          kind: "measures",
          ...plan,
        }),
        day,
      ).toEqual([]);
      expect(plan.measures.length).toBeGreaterThan(30);
      for (const m of plan.measures)
        for (const q of [m.query, ...m.more])
          expect(itemErrors({ query: q }), JSON.stringify(q)).toEqual([]);
    }
  });

  it("holds every read the hunt and decision need to the schema", () => {
    const { reads } = golden<{ reads: { id: string; read: Item }[] }>(
      "reads.json",
    );
    expect(reads.length).toBeGreaterThan(40);
    for (const r of reads) expect(itemErrors(r.read), r.id).toEqual([]);
    expect(reads.at(-1)!.read).toHaveProperty("impact");
  });

  it("answers every read as the schema says, on both loads", () => {
    const { states } = golden<{
      states: Record<string, { reads: { read: Item; outcome: unknown }[] }>;
    }>("answers.json");
    for (const [name, state] of Object.entries(states)) {
      expect(state.reads.length).toBeGreaterThan(90);
      for (const { read, outcome } of state.reads) {
        expect(itemErrors(read), name).toEqual([]);
        expect(
          contractErrors("read_result#/$defs/ReadOutcome", outcome),
          JSON.stringify(read),
        ).toEqual([]);
        expect(outcome).toHaveProperty("ok");
      }
    }
  });

  it("rests each finding on evidence the engine would take and answer so", () => {
    const g = golden<{
      findings: { fingerprint: string; proof?: { json: string } }[];
      goals: {
        metric?: { queryJson: string };
        hunt?: { criteriaJson: string };
      }[];
    }>("findings.json");
    expect(g.findings.length).toBeGreaterThan(40);
    let checked = 0;
    for (const f of g.findings) {
      const proof = JSON.parse(f.proof!.json) as {
        evidence: {
          id: string;
          read: Item;
          at: { k: string };
          answer: unknown;
        }[];
      };
      for (const e of proof.evidence) {
        // A stored series' points are the notebook's, not a read of the load.
        if (e.at.k === "history") continue;
        expect(itemErrors(e.read), `${f.fingerprint} ${e.id}`).toEqual([]);
        expect(
          contractErrors("read_result#/$defs/Answer", e.answer),
          `${f.fingerprint} ${e.id}`,
        ).toEqual([]);
        checked++;
      }
    }
    expect(checked).toBeGreaterThan(150);
    // The goals' queries are typed queries the engine takes.
    for (const goal of g.goals) {
      if (goal.metric)
        expect(
          contractErrors(
            "read_request#/$defs/Query",
            JSON.parse(goal.metric.queryJson),
          ),
        ).toEqual([]);
      if (goal.hunt) {
        const c = JSON.parse(goal.hunt.criteriaJson) as {
          match: { any: unknown[] }[];
          alternatives: Record<string, any>[];
        };
        const queries = [
          ...c.match.flatMap((m) => m.any),
          ...c.alternatives.flatMap((a) => [
            ...Object.values<any>(a.anchor).flatMap((x) => x.any),
            ...(a.absent ?? []).flatMap((x: any) => x.any),
            ...(a.success?.any ?? []),
          ]),
        ];
        expect(queries.length).toBeGreaterThanOrEqual(5);
        for (const q of queries)
          expect(contractErrors("read_request#/$defs/Query", q)).toEqual([]);
      }
    }
  });
});
