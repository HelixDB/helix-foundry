import { createHash } from "node:crypto";
import { readFileSync } from "node:fs";
import type { IncomingMessage, ServerResponse } from "node:http";
import { Readable } from "node:stream";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { HttpMethod } from "@/shared/route-template";
import type { AskLimit } from "@/shared/wfe";
import { compileTemplate, matchTemplate } from "@/shared/route-template";
import {
  EMPTY_STREAM,
  answerView,
  notFoundIn,
  parseAskResult,
  queryText,
  reduceEvents,
  scopeTags,
  searchRest,
  stepHeading,
  threadScope,
} from "@/web/areas/ontology/ask-model";
import { layoutOf } from "@/web/areas/ontology/subgraphs";
import type * as wfe from "@/shared/wfe";
import acme from "../../backend/onboarding/sample/acme.json";
import contracts from "../../mock/fixtures/agent-bundle-contracts.json";
import {
  Routing,
  forms,
  resolveScope,
  routeWords,
  anyPick,
  sameScope,
  scopeOut,
  sentScope,
  type EngineScope,
  type SplitLayout,
} from "../../mock/ask-scope";
import { ACME_SPLIT, CONTRACTS_SPLIT } from "../../mock/fixtures/subgraphs";
import { splitDefinition } from "../../mock/routes/ontology-revise";
import { drawable, visualPlan } from "@/web/areas/ontology/ask-visuals";
import type { MockReply } from "../../mock/http";
import { contractErrors } from "../../mock/agent-contract";
import { routes } from "../../mock/routes";
import { handleDocumentUpload } from "../../mock/routes/documents";
import { applyConfig, config, db, resetState } from "../../mock/state";

// The mock WFE's questions behave as the backend's API and ask worker
// do: a ready load only (the current one by default),
// claims oldest first, 4 running at a time, each reserving its cap from the
// workspace's own month, events by afterSeq with the question's status and
// last seq, the result settled, cancel, and refusals past 200 questions an
// hour or the month's budget, in the WFE's words. Its events and results are
// the engine's JSON: each fits ask_event.json or ask_result.json, and the
// Ask panel's parsers read them.

const compiled = routes.map((r) => ({ ...r, c: compileTemplate(r.path) }));
async function call(
  method: HttpMethod,
  path: string,
  body?: unknown,
  userId = "usr_ada",
): Promise<MockReply & { body: any }> {
  const url = new URL(path, "http://mock");
  for (const r of compiled) {
    const params = r.method === method && matchTemplate(r.c, url.pathname);
    if (!params) continue;
    return (await r.handle({
      method,
      path: url.pathname,
      params,
      query: url.searchParams,
      body,
      principal: { user: db.users.get(userId)!, sessionId: "s" },
    })) as MockReply & { body: any };
  }
  throw new Error(`no mock route for ${method} ${path}`);
}

const O = "/v1/workspaces/ws_acme/foundry/ontologies/ont_acme_contracts";
const Q = `${O}/questions`;
const CONTRACT = readFileSync(
  new URL("../../mock/fixtures/contract.md", import.meta.url),
);
const later = (ms: number) => vi.setSystemTime(Date.now() + ms);
const refusal = (r: MockReply & { body: any }) => [r.status, r.body.message];

/** Uploads the seeded contract through its presigned PUT. */
async function uploadContract() {
  const sha = createHash("sha256").update(CONTRACT).digest("hex");
  const { document, upload } = (
    await call("POST", "/v1/workspaces/ws_acme/foundry/documents", {
      name: "contract.md",
      mediaType: "text/markdown",
      sizeBytes: String(CONTRACT.length),
      sha256: sha,
      clientToken: "c",
      setId: "set_acme_general",
    })
  ).body;
  const req = Object.assign(Readable.from([CONTRACT]), {
    method: "PUT",
    headers: Object.fromEntries(
      Object.entries(upload.headers as Record<string, string>).map(([k, v]) => [
        k.toLowerCase(),
        v,
      ]),
    ),
  }) as unknown as IncomingMessage;
  const res = {
    setHeader: () => res,
    writeHead: () => res,
    end: () => undefined,
  } as unknown as ServerResponse;
  await handleDocumentUpload(req, res, new URL(upload.url));
  expect(
    (
      await call(
        "POST",
        `/v1/workspaces/ws_acme/foundry/documents/${document.id}:complete`,
        {},
      )
    ).status,
  ).toBe(200);
  return document.id as string;
}

/** Version 3 loaded with the contract: the load's id. */
async function loaded() {
  Object.assign(config, { loadStepMs: 50 });
  const doc = await uploadContract();
  const load = (
    await call("POST", `${O}/loads`, {
      versionId: "ver_seed_3",
      clientToken: "l",
    })
  ).body.load;
  later(10_000);
  expect((await call("GET", `${O}/loads/${load.id}`)).body.load.status).toBe(
    "ready",
  );
  return { load: load.id as string, doc };
}

/** Every event and the result of a question, held to the engine's schemas. */
async function fitsContract(id: string, base = Q) {
  const events = (await call("GET", `${base}/${id}/events`)).body.events;
  for (const e of events)
    expect(contractErrors("ask_event", JSON.parse(e.eventJson))).toEqual([]);
  // The schema leaves its objects open, so the keys are held to it too: a
  // tool_result carries what it found in a line, never what it read.
  for (const e of events.map((e: any) => JSON.parse(e.eventJson)))
    if (e.event === "tool_result")
      expect(
        Object.keys(e).filter(
          (k) =>
            !["event", "call_id", "summary", "evidence_id", "error"].includes(
              k,
            ),
        ),
      ).toEqual([]);
  expect(JSON.parse(events[0].eventJson).event).toBe("started");
  // The engine reads what the load holds before the model's first call.
  expect(events.slice(1, 3).map((e: any) => JSON.parse(e.eventJson))).toEqual([
    {
      event: "tool_call",
      call_id: "load_profile",
      tool: "load_profile",
      input: {},
    },
    {
      event: "tool_result",
      call_id: "load_profile",
      summary: expect.stringMatching(/^load_profile: \d+ of \d+ reads$/),
      evidence_id: "e1",
    },
  ]);
  expect(JSON.parse(events.at(-1).eventJson).event).toBe("finished");
  const q = (await call("GET", `${base}/${id}`)).body.question;
  expect(contractErrors("ask_result", JSON.parse(q.resultJson))).toEqual([]);
  return q;
}

let n = 0;
const ask = (body: Record<string, unknown>) =>
  call("POST", Q, {
    question: "Who signed it?",
    clientToken: `t${++n}`,
    ...body,
  });

beforeEach(() => {
  vi.useFakeTimers({ toFake: ["Date"] });
  vi.setSystemTime(new Date("2026-10-19T12:00:00Z"));
  resetState();
});
afterEach(() => vi.useRealTimers());

describe("mock questions", () => {
  it("answers from the load: events by afterSeq, a result with citations, spend settled", async () => {
    const { load, doc } = await loaded();
    Object.assign(config, { askStepMs: 100 });
    const asked = await ask({ loadId: load });
    expect(asked.status).toBe(200);
    const q = asked.body.question;
    expect(q).toMatchObject({
      status: "queued",
      threadId: q.id,
      loadId: load,
      versionId: "ver_seed_3",
      question: "Who signed it?",
    });
    // The same client token is the same question, and only that question.
    const again = (question: string) =>
      call("POST", Q, { question, loadId: load, clientToken: `t${n}` });
    expect((await again(" Who signed it? ")).body.question.id).toBe(q.id);
    expect(refusal(await again("x"))).toEqual([
      400,
      "client_token was already used for another question",
    ]);

    later(250);
    const running = (await call("GET", `${Q}/${q.id}`)).body.question;
    expect(running).toMatchObject({
      status: "running",
      reservedMicros: "500000",
    });
    const first = (await call("GET", `${Q}/${q.id}/events`)).body;
    expect(first.events.map((e: any) => e.seq)).toEqual([1, 2]);
    expect([first.status, first.lastSeq]).toEqual(["running", 2]);
    let stream = reduceEvents(EMPTY_STREAM, first);
    expect(stream.model).toBe("claude-sonnet-5-5");
    expect(stream.complete).toBe(false);
    // Mid-thread, the list holds the claim back from the month.
    expect((await call("GET", Q)).body.budget).toMatchObject({
      monthlyUsdMicros: "30000000",
      spentUsdMicros: "0",
      reservedUsdMicros: "500000",
      questionUsdMicros: "500000",
      maxSteps: 20,
      maxWallSecs: 240,
      concurrentLimit: 4,
      hourlyLimit: 200,
    });

    later(3_000);
    const rest = (
      await call("GET", `${Q}/${q.id}/events?afterSeq=${stream.lastSeq}`)
    ).body;
    expect(rest.events[0].seq).toBe(3);
    expect(rest.status).toBe("answered");
    stream = reduceEvents(stream, rest);
    expect(stream.finished).toBe(true);
    expect(stream.complete).toBe(true);
    expect(stream.lastSeq).toBe(rest.lastSeq);
    expect(
      refusal(await call("GET", `${Q}/${q.id}/events?afterSeq=-1`)),
    ).toEqual([400, "after_seq must not be negative"]);
    // The engine reads what the load holds first; a lookup the engine
    // can't run yet fails; each read is recorded as evidence; the first
    // answer is refused, the second ends the question.
    expect(
      stream.steps.map((s) => [
        s.tool,
        s.result?.kind,
        s.result?.kind === "recorded" ? s.result.evidenceId : undefined,
      ]),
    ).toEqual([
      ["load_profile", "recorded", "e1"],
      ["find_entities", "failed", undefined],
      ["find_entities", "recorded", "e2"],
      ["query", "recorded", "e3"],
      ["evidence", "recorded", "e4"],
      ["explain", "recorded", "e5"],
      ["violations", "recorded", "e6"],
      ["find_entities", "recorded", "e7"],
      ["query", "recorded", "e8"],
      ["query", "recorded", "e9"],
      ["helix_query", "recorded", "e10"],
      ["history_of", "recorded", "e11"],
      ["answer", "failed", undefined],
      ["answer", "ended", undefined],
    ]);
    expect(queryText(stream.steps[3]!.query!).path).toBe(
      "Contract → signed_with → Customer",
    );
    // What the load holds, from the load: its types, entities and open
    // rule breaks, in a line.
    const profile = stream.steps[0]!;
    expect(profile.input).toEqual({});
    expect(profile.result).toEqual({
      kind: "recorded",
      summary: "load_profile: 4 of 4 reads",
      evidenceId: "e1",
    });
    // The graph query the model ran itself: its code as it wrote it,
    // recorded as any read.
    const graph = stream.steps[10]!;
    expect(graph.input).toMatchObject({ limit: 50 });
    expect(JSON.stringify(graph.input)).toContain(`"string":"${load}"`);
    expect(graph.result).toEqual({
      kind: "recorded",
      summary: "helix_query: a value",
      evidenceId: "e10",
    });
    // The answer it wrote shows its visuals, as the result does.
    expect(
      (stream.steps.at(-1)!.input as { visuals: unknown }).visuals,
    ).toEqual([
      { evidence_id: "e8", after: 2, title: "Invoices by status" },
      { evidence_id: "e9", after: 3, kind: "bar", title: "Largest invoices" },
    ]);

    const done = await fitsContract(q.id);
    expect(done).toMatchObject({
      status: "answered",
      usdMicros: "73400",
      reservedMicros: "0",
      attempts: 1,
      lastSeq: stream.lastSeq,
      askedByUserId: "usr_ada",
      focusJson: "",
    });
    const result = parseAskResult(done.resultJson)!;
    if (result.status !== "answered") throw new Error(result.status);
    // Only typed queries are query records: never the graph query.
    expect(result.queries.map((r) => queryText(r.query).path)).toEqual([
      "Contract → signed_with → Customer",
      "Invoice",
      "Invoice → billed_to → Customer",
    ]);
    expect(result.queries.map((r) => r.evidence_id)).toEqual([
      "e3",
      "e8",
      "e9",
    ]);
    const view = answerView(result.answer.blocks, result.citations);
    expect(view.sources.map((s) => Object.keys(s.citation.target)[0])).toEqual([
      "entity",
      "entity",
      "fact",
      "quote",
      "row",
      "derived",
      "violation",
      "result",
      "result",
      "result",
      "result",
      "version",
    ]);
    // The answer cites what the graph query counted, as a result.
    expect(view.sources[8]!.citation).toEqual({
      marker: "c11",
      evidence_id: "e10",
      target: { result: { evidence_id: "e10" } },
    });
    // And the signed_on its history read shows, with when it held (4.7.0):
    // the day a document gave it, as that day, from the next midnight UTC.
    const built = (await call("GET", `${O}/loads/${load}`)).body.load;
    const contract = {
      type: "Contract",
      id: "master services agreement",
    };
    expect(view.sources.at(-1)!.citation).toEqual({
      marker: "c12",
      evidence_id: "e11",
      target: {
        version: {
          tx: load,
          at: built.finishedAt,
          of: { prop: { entity: contract, prop: "signed_on" } },
          valid: {
            from: "2026-10-02T00:00:00Z",
            day: "2026-10-01",
          },
        },
      },
    });
    // As the model wrote it, by handle.
    expect(
      (
        stream.steps.at(-1)!.input as {
          citations: { marker: string; target: unknown }[];
        }
      ).citations.find((c) => c.marker === "c12")!.target,
    ).toMatchObject({
      version: { of: { prop: { entity: "n2", prop: "signed_on" } } },
    });
    expect(result.answer.blocks[1]).toMatchObject({
      list: expect.arrayContaining(["The load holds 1 Contract entity [c11]"]),
    });
    // Each query's output is the load's, as the engine records it: the
    // contract's rows, its date a document's; the invoices by status; the
    // ten largest with who they bill.
    const [signed, statuses, largest] = result.queries.map((r) => r.output);
    expect(signed).toEqual({
      kind: "rows",
      rows: [
        {
          cells: [
            {
              type: "Contract",
              id: "master services agreement",
              name: "Master services agreement",
            },
            {
              type: "Customer",
              id: "cus_GLOBEX01",
              name: "Globex Corporation",
            },
            "Globex Corporation",
            { untrusted: "2026-10-01" },
          ],
          edges: [
            {
              step: 0,
              fact: {
                link: "signed_with",
                subject: { type: "Contract", id: "master services agreement" },
                object: { type: "Customer", id: "cus_GLOBEX01" },
              },
            },
          ],
        },
        expect.objectContaining({
          cells: expect.arrayContaining([
            expect.objectContaining({ id: "cus_INITECH2" }),
          ]),
        }),
      ],
      total: 2,
    });
    expect(statuses).toMatchObject({ kind: "group_count", total_groups: 5 });
    if (statuses?.kind !== "group_count") throw new Error("no groups");
    expect(statuses.groups.reduce((n, g) => n + g.count, 0)).toBe(65);
    // As the engine gives them: every group's value as a document's text.
    expect(statuses.groups.map((g) => g.value)).toEqual(
      statuses.groups.map((g) =>
        g.value === null ? null : { untrusted: expect.any(String) },
      ),
    );
    const top = statuses.groups[0]!.value as { untrusted: string };
    expect(largest).toMatchObject({ kind: "rows", total: 65 });
    if (largest?.kind !== "rows") throw new Error("no rows");
    const amounts = largest.rows.map((r) => r.cells[1] as number);
    expect(amounts).toHaveLength(10);
    expect(amounts).toEqual([...amounts].sort((a, b) => b - a));
    // Both visuals draw: the statuses as bars, the largest as bars of
    // invoices that open their pages.
    const plans = drawable(result).map((d) =>
      visualPlan(d.output, d.query, d.visual),
    );
    expect(plans.map((p) => [p.kind, p.title])).toEqual([
      ["chart", "Invoices by status"],
      ["chart", "Largest invoices"],
    ]);
    // The statuses' table doesn't call them a document's.
    if (plans[0]!.kind !== "chart") throw new Error(plans[0]!.kind);
    expect(
      plans[0]!.table.rows.filter((r) => r[0]!.kind === "text"),
    ).toHaveLength(statuses.groups.filter((g) => g.value !== null).length);
    expect(plans[0]!.table.rows.map((r) => r[0])).not.toContainEqual(
      expect.objectContaining({ untrusted: true }),
    );
    if (plans[1]!.kind !== "chart") throw new Error(plans[1]!.kind);
    expect(plans[1]!.chart.points[0]).toMatchObject({
      label: expect.any(String),
      value: amounts[0],
      entity: { type: "Invoice" },
    });
    // The paragraph before each says what it shows.
    expect(result.answer.blocks[2]).toEqual({
      para: `${statuses.groups[0]!.count} of the 65 invoices are ${top.untrusted} [c9].`,
    });
    // Lists leave the outputs out; GET of one question keeps them.
    const inList = (await call("GET", `${Q}?threadId=${q.id}`)).body
      .questions[0];
    const fromList = JSON.parse(inList.resultJson);
    expect(fromList.queries.map((r: object) => "output" in r)).toEqual([
      false,
      false,
      false,
    ]);
    expect(fromList.answer.visuals).toHaveLength(2);
    expect(contractErrors("ask_result", fromList)).toEqual([]);
    // The violation it cites is a record the load keeps.
    const broken = view.sources[6]!.citation.target as {
      violation: { constraint: string; key: string };
    };
    expect(broken.violation.constraint).toBe("invoice_under_contract");
    expect(broken.violation.key).toMatch(/^[0-9a-f]{64}$/);
    const quote = view.sources[3]!.citation.target as {
      quote: { doc_id: string; section: number; start: number; end: number };
    };
    // The span is the quote's, in UTF-8 bytes of its section.
    expect(quote.quote).toMatchObject({ doc_id: doc, section: 0 });
    const section = CONTRACT.toString().split("\n\n")[1]!;
    expect(
      Buffer.from(section)
        .subarray(quote.quote.start, quote.quote.end)
        .toString(),
    ).toContain("Globex Corporation");
    expect((await call("GET", Q)).body.budget.spentUsdMicros).toBe("73400");
  });

  it("threads follow-ups, filters by thread and pages newest first", async () => {
    const { load } = await loaded();
    Object.assign(config, { askStepMs: 10 });
    const first = (await ask({ loadId: load })).body.question;
    later(1_000);
    const next = (await ask({ loadId: load, threadId: first.id })).body
      .question;
    expect(next.threadId).toBe(first.id);
    later(1_000);
    await ask({ loadId: load });
    const thread = (await call("GET", `${Q}?threadId=${first.id}`)).body;
    expect(thread.questions.map((x: any) => x.id)).toEqual([next.id, first.id]);
    expect((await call("GET", Q)).body.questions).toHaveLength(3);
    // A thread is named by its first question only.
    for (const threadId of ["q_none", next.id])
      expect(refusal(await ask({ loadId: load, threadId }))).toEqual([
        404,
        "thread not found",
      ]);
  });

  it("asks the current load by default, about an entity as the WFE keeps it", async () => {
    expect(refusal(await ask({}))).toEqual([
      400,
      "the ontology has no load to ask yet; load a version first",
    ]);
    const { load } = await loaded();
    const q = (
      await ask({ focusJson: '{ "id": "cus_GLOBEX01", "type": "Customer" }' })
    ).body.question;
    expect(q.loadId).toBe(load);
    // Stored as the canonical EntityRef the worker sends the engine.
    expect(q.focusJson).toBe('{"type":"Customer","id":"cus_GLOBEX01"}');
    expect(
      contractErrors(
        "ask_request#/$defs/EntityLookup",
        JSON.parse(q.focusJson),
      ),
    ).toEqual([]);
    // By its key's plain value or a name, the type optional (contract 4.27.0).
    for (const [focusJson, stored] of [
      [
        '{"key": "cus_GLOBEX01", "type": "Customer"}',
        '{"type":"Customer","key":"cus_GLOBEX01"}',
      ],
      ['{"name": "Globex"}', '{"name":"Globex"}'],
    ]) {
      const asked = (await ask({ focusJson, clientToken: focusJson })).body
        .question;
      expect(asked.focusJson).toBe(stored);
    }
  });

  it("asks as of a day: kept, echoed, the same token only the same day", async () => {
    await loaded();
    const q = (await ask({ validAt: "2026-03-01", clientToken: "dated" })).body
      .question;
    expect(q.validAt).toBe("2026-03-01");
    expect((await call("GET", `${Q}/${q.id}`)).body.question.validAt).toBe(
      "2026-03-01",
    );
    expect(
      (await call("GET", Q)).body.questions.find((x: any) => x.id === q.id)
        .validAt,
    ).toBe("2026-03-01");
    expect(
      (await ask({ validAt: "2026-03-01", clientToken: "dated" })).body.question
        .id,
    ).toBe(q.id);
    expect(refusal(await ask({ clientToken: "dated" }))).toEqual([
      400,
      "client_token was already used for another question",
    ]);
    expect((await ask({})).body.question).not.toHaveProperty("validAt");
    // A thread is asked as of one day.
    expect(
      (await ask({ validAt: "2026-03-01", threadId: q.id, clientToken: "f1" }))
        .status,
    ).toBe(200);
    for (const validAt of [undefined, "2026-03-02"])
      expect(
        refusal(
          await ask({ validAt, threadId: q.id, clientToken: `f-${validAt}` }),
        ),
      ).toEqual([
        400,
        "a thread is asked as of one day: give its valid_at (empty for now)",
      ]);
    // Today in UTC is the latest day; a day that isn't one is refused.
    expect((await ask({ validAt: "2026-10-19" })).status).toBe(200);
    expect(refusal(await ask({ validAt: "2026-10-20" }))).toEqual([
      400,
      "valid_at 2026-10-20 is after today (2026-10-19, UTC): no load records the future",
    ]);
    for (const day of ["2026-3-1", "2026-02-30", "soon"])
      expect(refusal(await ask({ validAt: day }))).toEqual([
        400,
        `valid_at "${day}" is not a date, YYYY-MM-DD`,
      ]);
  });

  it("refuses what it can't ask about", async () => {
    const { load } = await loaded();
    const refused = async (body: Record<string, unknown>) =>
      refusal(await call("POST", Q, body));
    expect(await refused({ loadId: load, question: "q" })).toEqual([
      400,
      "client_token is required, at most 64 characters",
    ]);
    expect(
      await refused({
        loadId: load,
        question: "q",
        clientToken: "x".repeat(65),
      }),
    ).toEqual([400, "client_token is required, at most 64 characters"]);
    const TOO_LONG = [400, "question is required, at most 4000 characters"];
    expect(
      await refused({ loadId: load, question: "  ", clientToken: "a" }),
    ).toEqual(TOO_LONG);
    expect(
      await refused({
        loadId: load,
        question: "é".repeat(4001),
        clientToken: "a",
      }),
    ).toEqual(TOO_LONG);
    // 4,000 characters, counted as such rather than as UTF-16 units.
    expect(
      (await ask({ loadId: load, question: "😀".repeat(4000) })).status,
    ).toBe(200);
    const FOCUS = [
      400,
      'focus_json: a focus is {"type", "id"}, {"type"?, "key"} or {"type"?, "name"}: exactly one of id, key and name, an id with its type, a key a string, an integer or an object of them',
    ];
    for (const focusJson of [
      '{"type":"A"}',
      '{"type":"A","id":""}',
      '{"type":"A","id":"b","key":"c"}',
      '{"type":"A","id":1}',
      '{"type":"A","id":"b"} {}',
      "null",
      '{"id":"b"}',
      '{"key":1.5}',
      '{"key":"a","name":"b"}',
      '{"name":"  "}',
      '{"key":{}}',
    ])
      expect(
        await refused({
          loadId: load,
          question: "q",
          clientToken: "b",
          focusJson,
        }),
      ).toEqual(FOCUS);
    expect(
      await refused({
        loadId: load,
        question: "q",
        clientToken: "b",
        focusJson: JSON.stringify({ type: "A", id: "b".repeat(4096) }),
      }),
    ).toEqual([400, "focus_json is at most 4096 bytes"]);
    expect(
      await refused({ loadId: "load_x", question: "q", clientToken: "c" }),
    ).toEqual([404, "load not found"]);
    // A load still being written can't be asked about.
    const writing = (
      await call("POST", `${O}/loads`, {
        versionId: "ver_seed_3",
        clientToken: "w",
      })
    ).body.load;
    expect(
      await refused({ loadId: writing.id, question: "q", clientToken: "d" }),
    ).toEqual([400, "only a ready or partial load can be asked"]);
    // A member who can't read the database can't ask.
    Object.assign(config, { ontologyDatabaseHidden: true });
    expect((await call("GET", Q)).status).toBe(403);
  });

  it("runs 2 at a time, oldest first, and cancels what is queued or running", async () => {
    const { load } = await loaded();
    Object.assign(config, { askStepMs: 60_000 });
    const asked: any[] = [];
    for (let i = 0; i < 5; i++)
      asked.push((await ask({ loadId: load })).body.question);
    const [a, b, , , c] = asked;
    later(60_000);
    const status = async () =>
      (await call("GET", Q)).body.questions.map((x: any) => x.status);
    // Newest first: the fifth waits, queued, for a place.
    expect(await status()).toEqual([
      "queued",
      "running",
      "running",
      "running",
      "running",
    ]);
    const get = async (id: string) =>
      (await call("GET", `${Q}/${id}`)).body.question;
    // It says which limit holds it back, in the backend's words.
    expect(await get(c.id)).toMatchObject({
      attempts: 0,
      reservedMicros: "0",
      error:
        "waiting: 4 of the workspace's questions are running, the most at once",
    });
    // A running question is charged what it reserved, and frees its place.
    const cancelled = (await call("POST", `${Q}/${a.id}:cancel`, {})).body
      .question;
    expect(cancelled).toMatchObject({
      status: "cancelled",
      usdMicros: "500000",
      reservedMicros: "0",
    });
    // Cancelling it again is the same answer.
    expect(
      (await call("POST", `${Q}/${a.id}:cancel`, {})).body.question,
    ).toEqual(cancelled);
    later(1);
    expect((await get(c.id)).status).toBe("running");
    // Its events start once it was claimed, not when it was asked.
    expect((await call("GET", `${Q}/${c.id}/events`)).body.events).toHaveLength(
      1,
    );
    // A queued question is charged nothing.
    const d = (await ask({ loadId: load })).body.question;
    expect(
      (await call("POST", `${Q}/${d.id}:cancel`, {})).body.question,
    ).toMatchObject({ status: "cancelled", usdMicros: "0" });
    // One that ended otherwise can't be.
    Object.assign(config, { askStepMs: 1 });
    later(3_600_000);
    expect((await get(b.id)).status).toBe("answered");
    expect(refusal(await call("POST", `${Q}/${b.id}:cancel`, {}))).toEqual([
      400,
      "the question already ended",
    ]);
  });

  it("rates an answer: one grade a person, replaced, checked as the backend checks it", async () => {
    const { load } = await loaded();
    Object.assign(config, { askStepMs: 60_000 });
    const q = (await ask({ loadId: load })).body.question;
    const rate = (body: unknown, userId?: string, id = q.id) =>
      call("POST", `${Q}/${id}:rate`, body, userId);
    // A question still running has no answer to rate.
    expect(refusal(await rate({ rating: 4 }))).toEqual([
      400,
      "only an answer can be rated: the question hasn't been answered",
    ]);
    Object.assign(config, { askStepMs: 1 });
    later(3_600_000);
    for (const rating of [0, 6, 2.5, undefined])
      expect(refusal(await rate({ rating }))).toEqual([
        400,
        `a rating is 1 to 5, not ${rating ?? 0}`,
      ]);
    expect(refusal(await rate({ rating: 3, note: "x".repeat(2001) }))).toEqual([
      400,
      "note is at most 2000 characters",
    ]);
    expect((await rate({ rating: 3 }, undefined, "q_missing")).status).toBe(
      404,
    );
    // Each person's own, the note trimmed; a new one replaces it.
    const rated = (await rate({ rating: 4, note: "  close  " })).body.question;
    expect(rated.myRating).toEqual({
      rating: 4,
      note: "close",
      ratedAt: expect.any(String),
    });
    expect(
      (await rate({ rating: 2, note: "" })).body.question.myRating,
    ).toMatchObject({ rating: 2, note: "" });
    expect(
      (await call("GET", `${Q}/${q.id}`)).body.question.myRating,
    ).toMatchObject({ rating: 2 });
    expect(
      (await call("GET", Q)).body.questions.find((x: any) => x.id === q.id)
        .myRating,
    ).toMatchObject({ rating: 2 });
    expect(
      (await call("GET", `${Q}/${q.id}`, undefined, "usr_alan")).body.question
        .myRating,
    ).toBeNull();
    // A cannot_answer is an answer too.
    Object.assign(config, { askStepMs: 10, askOutcome: "cannot_answer" });
    const cannot = (await ask({ loadId: load })).body.question;
    later(10_000);
    expect(
      (await rate({ rating: 5 }, "usr_alan", cannot.id)).body.question.myRating,
    ).toMatchObject({ rating: 5 });
  });

  it("refuses past 200 questions an hour", async () => {
    const { load } = await loaded();
    Object.assign(config, { askStepMs: 1 });
    for (let i = 0; i < 200; i++) {
      expect((await ask({ loadId: load })).status).toBe(200);
      later(50);
    }
    expect(refusal(await ask({ loadId: load }))).toEqual([
      429,
      "the workspace has asked 200 questions in the last hour; try again later",
    ]);
    later(3_600_000);
    expect((await ask({ loadId: load })).status).toBe(200);
  });

  it("holds the month's budget: refused, waiting on reservations, failed at its claim", async () => {
    const { load } = await loaded();
    const SPENT = [
      400,
      "the workspace has spent this month's $30.00 of questions",
    ];
    // What the month spent and a question's cap pass the budget.
    Object.assign(config, { askStepMs: 10, askSpentUsdMicros: 29_600_000 });
    expect(refusal(await ask({ loadId: load }))).toEqual(SPENT);
    // Another question's reservation leaves too little: it waits, queued.
    Object.assign(config, { askStepMs: 100, askSpentUsdMicros: 29_200_000 });
    const a = (await ask({ loadId: load })).body.question;
    const b = (await ask({ loadId: load })).body.question;
    later(150);
    const get = async (id: string) =>
      (await call("GET", `${Q}/${id}`)).body.question;
    expect((await get(a.id)).status).toBe("running");
    expect(await get(b.id)).toMatchObject({
      status: "queued",
      error:
        "waiting: this month's question budget can't hold it until running questions settle",
    });
    expect((await call("GET", `${Q}/${b.id}/events`)).body.events).toEqual([]);
    // Once it settles, the month holds the next.
    later(10_000);
    expect((await get(a.id)).status).toBe("answered");
    expect(await get(b.id)).toMatchObject({ status: "answered", attempts: 1 });
    // One the month can no longer fit fails at its claim, in the WFE's words.
    Object.assign(config, { askSpentUsdMicros: 29_000_000 });
    const c = (await ask({ loadId: load })).body.question;
    Object.assign(config, { askSpentUsdMicros: 29_600_000 });
    later(10_000);
    expect(await get(c.id)).toMatchObject({
      status: "failed",
      error: SPENT[1],
      attempts: 0,
    });
  });

  it("counts a question against the day and month of its latest claim, as the backend's charged_at", async () => {
    const { load } = await loaded();
    Object.assign(config, { askStepMs: 100 });
    // Asked in October's last second, claimed in November's first.
    vi.setSystemTime(new Date("2026-10-31T23:59:59.950Z"));
    const q = (await ask({ loadId: load })).body.question;
    // Queued, it counts nowhere.
    expect((await call("GET", Q)).body.budget.spentUsdMicros).toBe("0");
    later(10_000);
    const done = (await call("GET", `${Q}/${q.id}`)).body.question;
    expect(done.status).toBe("answered");
    expect(done.startedAt).toMatch(/^2026-11-01T00:00:00/);
    expect(Number(done.usdMicros)).toBeGreaterThan(0);
    expect((await call("GET", Q)).body.budget.spentUsdMicros).toBe(
      done.usdMicros,
    );
    const usage = (await call("GET", "/v1/workspaces/ws_acme/foundry/usage"))
      .body.usage;
    expect(
      usage.days.filter(
        (d: { task: string }) => d.task === "FOUNDRY_USAGE_TASK_QUESTIONS",
      ),
    ).toEqual([
      {
        day: "2026-11-01T00:00:00Z",
        task: "FOUNDRY_USAGE_TASK_QUESTIONS",
        spentUsdMicros: done.usdMicros,
      },
    ]);
  });

  // A model priced free is charged nothing, as the worker charges it: the
  // budget says unmetered, a running question reserves nothing (so a cancel
  // charges nothing), its result spends $0, and a stop at its limits names
  // no dollars.
  it("charges nothing on a model priced free", async () => {
    const { load } = await loaded();
    Object.assign(config, { aiKinds: ["FOUNDRY_AI_KIND_OPENAI_COMPATIBLE"] });
    const saved = await call("PUT", "/v1/workspaces/ws_acme/foundry/ai", {
      provider: {
        openaiCompatible: {
          baseUrl: "https://llm.example.com/v1",
          api: "FOUNDRY_AI_COMPAT_API_CHAT_COMPLETIONS",
        },
      },
      models: {
        draft: {
          name: "qwen-big",
          rates: { inputUsdPerMtok: "0.27", outputUsdPerMtok: "0.85" },
        },
        ask: { name: "qwen-big", free: {} },
        extract: { name: "qwen-big", free: {} },
        verify: { name: "qwen-big", free: {} },
      },
    });
    expect(saved.status).toBe(200);
    later(5_000);
    expect((await call("GET", Q)).body.budget).toMatchObject({
      unmetered: true,
      maxSteps: 20,
      maxWallSecs: 240,
    });
    Object.assign(config, { askStepMs: 100 });
    const a = (await ask({ loadId: load })).body.question;
    later(250);
    const get = async (id: string) =>
      (await call("GET", `${Q}/${id}`)).body.question;
    expect(await get(a.id)).toMatchObject({
      status: "running",
      reservedMicros: "0",
    });
    expect(
      (await call("POST", `${Q}/${a.id}:cancel`, {})).body.question,
    ).toMatchObject({ status: "cancelled", usdMicros: "0" });
    const b = (await ask({ loadId: load })).body.question;
    later(10_000);
    const answered = await fitsContract(b.id);
    expect(answered).toMatchObject({ status: "answered", usdMicros: "0" });
    expect(parseAskResult(answered.resultJson)?.usage.usd).toBe(0);
    Object.assign(config, { askOutcome: "budget_exhausted", askStepMs: 10 });
    const c = (await ask({ loadId: load })).body.question;
    later(10_000);
    expect(await fitsContract(c.id)).toMatchObject({
      status: "failed",
      usdMicros: "0",
      error:
        "the question reached its limit of 20 steps or 240 seconds, or the model's context window, before an answer; ask something narrower",
    });
    expect((await call("GET", Q)).body.budget).toMatchObject({
      unmetered: true,
      spentUsdMicros: "0",
    });
    // A month spent before still asks and runs: no money cap holds it.
    Object.assign(config, {
      askOutcome: "answered",
      askSpentUsdMicros: 30_000_000,
    });
    const d = await ask({ loadId: load });
    expect(d.status).toBe(200);
    later(10_000);
    expect(await get(d.body.question.id)).toMatchObject({
      status: "answered",
    });
  });

  it("ends as the knobs say: cannot answer, a budget stop, a failure", async () => {
    const { load } = await loaded();
    const end = async (outcome: string) => {
      Object.assign(config, { askStepMs: 10, askOutcome: outcome });
      const q = (await ask({ loadId: load })).body.question;
      later(10_000);
      return (await call("GET", `${Q}/${q.id}`)).body.question;
    };
    const cannot = await end("cannot_answer");
    await fitsContract(cannot.id);
    expect(cannot.status).toBe("cannot_answer");
    // From 4.7.0 every decline says its kind, the model's call as its result.
    expect(parseAskResult(cannot.resultJson)).toMatchObject({
      status: "cannot_answer",
      gap: expect.stringContaining("signed_by"),
      kind: "undeclared_relation",
    });
    const declined = (await call("GET", `${Q}/${cannot.id}/events`)).body.events
      .map((e: { eventJson: string }) => JSON.parse(e.eventJson))
      .find((e: { tool?: string }) => e.tool === "cannot_answer");
    expect(declined.input).toMatchObject({ kind: "undeclared_relation" });
    const stopped = await end("budget_exhausted");
    await fitsContract(stopped.id);
    expect(stopped).toMatchObject({ status: "failed", usdMicros: "500000" });
    // It names the cap that ended it (contract 4.41.0): steps unless set.
    expect(parseAskResult(stopped.resultJson)).toMatchObject({
      status: "budget_exhausted",
      limit: "steps",
    });
    expect(stopped.error).toBe(
      "the question used its 20 steps before an answer; ask something narrower",
    );
    // The worker keeps a failed result, and words the failure itself.
    const failed = await end("failed");
    await fitsContract(failed.id);
    expect(failed.status).toBe("failed");
    expect(failed.error).toBe(
      "the model provider is busy; try again in a minute",
    );
    expect(parseAskResult(failed.resultJson)).toMatchObject({
      status: "failed",
      reason: "model_failed",
    });
  });

  it("names the cap that ended a budget stop as the knob says, in the worker's words", async () => {
    const { load } = await loaded();
    const stop = async (askBudgetLimit: AskLimit | null) => {
      Object.assign(config, {
        askStepMs: 10,
        askOutcome: "budget_exhausted",
        askBudgetLimit,
      });
      const q = (await ask({ loadId: load })).body.question;
      later(10_000);
      return (await call("GET", `${Q}/${q.id}`)).body.question;
    };
    const narrower = " before an answer; ask something narrower";
    for (const [limit, error] of [
      ["spend", `the question reached its spending limit of $0.50${narrower}`],
      ["steps", `the question used its 20 steps${narrower}`],
      [
        "wall_time",
        "the question ran past its 240-second limit before an answer; the model or the database may have been slow, so ask again or ask something narrower",
      ],
      [
        "context",
        `the question grew too long for the model's context window${narrower}`,
      ],
    ] as const) {
      const stopped = await stop(limit);
      await fitsContract(stopped.id);
      expect(JSON.parse(stopped.resultJson)).toMatchObject({
        status: "budget_exhausted",
        limit,
      });
      expect(stopped.error).toBe(error);
    }
    // A result stored before 4.41.0 names none, which the contract now
    // refuses: the worker words every cap.
    const old = await stop(null);
    expect(JSON.parse(old.resultJson)).not.toHaveProperty("limit");
    expect(
      contractErrors("ask_result", JSON.parse(old.resultJson)),
    ).not.toEqual([]);
    expect(parseAskResult(old.resultJson)).toMatchObject({
      status: "budget_exhausted",
    });
    expect(parseAskResult(old.resultJson)).not.toHaveProperty("limit");
    expect(old.error).toBe(
      "the question reached its limit of $0.50, 20 steps or 240 seconds before an answer; ask something narrower",
    );
  });

  it("answers as a 3.10.0 engine did, without outputs or visuals, when asked", async () => {
    const { load } = await loaded();
    Object.assign(config, { askStepMs: 10, askVisuals: false });
    const q = (await ask({ loadId: load })).body.question;
    later(10_000);
    const done = await fitsContract(q.id);
    const result = JSON.parse(done.resultJson);
    expect(result.status).toBe("answered");
    expect(result.answer.visuals).toBe(undefined);
    expect(result.queries.map((r: object) => "output" in r)).toEqual([
      false,
      false,
      false,
    ]);
    // A budget stop keeps the query it ran, and its output when it can.
    Object.assign(config, { askVisuals: true, askOutcome: "budget_exhausted" });
    const stopped = (await ask({ loadId: load })).body.question;
    later(10_000);
    const kept = JSON.parse((await fitsContract(stopped.id)).resultJson);
    expect(kept.queries[0].output).toMatchObject({ kind: "rows", total: 2 });
  });

  it("answers which invoices are billed, unpaid or overdue from the invoices alone", async () => {
    const { load } = await loaded();
    Object.assign(config, { askStepMs: 10 });
    const q = (
      await ask({
        loadId: load,
        question:
          "Which invoices are billed to each account, and which are unpaid or overdue?",
      })
    ).body.question;
    later(10_000);
    const done = await fitsContract(q.id);
    expect(done).toMatchObject({ status: "answered", loadId: load });
    // It reads the load, then two queries, then answers once.
    const stream = reduceEvents(
      EMPTY_STREAM,
      (await call("GET", `${Q}/${q.id}/events`)).body,
    );
    expect(
      stream.steps.map((s) => [
        s.tool,
        s.result?.kind,
        s.result?.kind === "recorded" ? s.result.evidenceId : undefined,
      ]),
    ).toEqual([
      ["load_profile", "recorded", "e1"],
      ["query", "recorded", "e2"],
      ["query", "recorded", "e3"],
      ["answer", "ended", undefined],
    ]);
    const result = parseAskResult(done.resultJson)!;
    if (result.status !== "answered") throw new Error(result.status);
    expect(result.queries.map((r) => r.evidence_id)).toEqual(["e2", "e3"]);
    expect(queryText(result.queries[0]!.query).path).toBe(
      "Invoice → billed_to → Customer",
    );
    // Unpaid or overdue: neither paid, void nor a draft, as three tests (the
    // read contract has no `in`).
    expect(result.queries[1]!.query.start.where).toEqual([
      { prop: "status", op: "!=", value: "paid" },
      { prop: "status", op: "!=", value: "void" },
      { prop: "status", op: "!=", value: "draft" },
    ]);
    // Every invoice with the account it bills, by account; then the unpaid
    // or overdue ones by status, as the engine gives groups.
    const [rows, owing] = result.queries.map((r) => r.output);
    if (rows?.kind !== "rows") throw new Error("no rows");
    expect(rows.total).toBe(65);
    expect(rows.rows[0]!.cells.slice(0, 2)).toEqual([
      expect.objectContaining({ type: "Customer" }),
      expect.objectContaining({ type: "Invoice" }),
    ]);
    const accounts = rows.rows.map(
      (r) => (r.cells[0] as { name: string }).name,
    );
    expect(accounts).toEqual([...accounts].sort());
    expect(owing).toEqual({
      kind: "group_count",
      groups: [
        { value: { untrusted: "open" }, count: 9 },
        { value: { untrusted: "uncollectible" }, count: 7 },
      ],
      total_groups: 2,
    });
    // Each after the paragraph that introduces it: a table, then bars.
    expect(result.answer.visuals).toEqual([
      {
        evidence_id: "e2",
        after: 0,
        kind: "table",
        title: "Invoices by account",
      },
      {
        evidence_id: "e3",
        after: 1,
        kind: "bar",
        title: "Unpaid or overdue invoices",
      },
    ]);
    const plans = drawable(result).map((d) =>
      visualPlan(d.output, d.query, d.visual),
    );
    expect(plans.map((p) => [p.kind, p.title])).toEqual([
      ["table", "Invoices by account"],
      ["chart", "Unpaid or overdue invoices"],
    ]);
    // It says how it reads the words the load has nothing for.
    expect(result.answer.blocks[0]).toEqual({
      para: expect.stringContaining("no subscriptions or due dates"),
    });
    expect(result.answer.blocks[1]).toEqual({
      para: expect.stringMatching(/^16 of them are unpaid or overdue/),
    });
    const view = answerView(result.answer.blocks, result.citations);
    expect(view.sources.map((s) => Object.keys(s.citation.target)[0])).toEqual([
      "result",
      "result",
      "entity",
    ]);
    expect(result.citations[2]!.target).toMatchObject({
      entity: { type: "Customer" },
    });
    // Without visuals, as a 3.10.0 engine: no outputs, no visuals.
    Object.assign(config, { askVisuals: false });
    const plain = (
      await ask({ loadId: load, question: "How many invoices are overdue?" })
    ).body.question;
    later(10_000);
    const old = JSON.parse((await fitsContract(plain.id)).resultJson);
    expect(old.answer.visuals).toBe(undefined);
    expect(old.queries.map((r: object) => "output" in r)).toEqual([
      false,
      false,
    ]);
  });
});

// ------------------------------------------------- a version with subgraphs

/** A draft split by a partition, as the subgraphs its files declare. */
function splitLayout(
  draft: Record<string, unknown>,
  partition: wfe.OntologyPartition,
): SplitLayout {
  const r = splitDefinition(draft, partition);
  if (r.status !== "revised") throw new Error("refused");
  const def = r.definition as { ontology_toml: string; mappings_toml: string };
  const layout = layoutOf(def.ontology_toml, def.mappings_toml);
  if (layout.kind !== "split") throw new Error("not split");
  return layout;
}

describe("a question's scope, as the ask worker resolves it", () => {
  const split = ["billing", "core", "usage"];
  const route = (...start: string[]): EngineScope => ({ route: { start } });
  const resolve = (
    sent: Parameters<typeof resolveScope>[3],
    thread: Parameters<typeof resolveScope>[4] = [],
    may = anyPick,
    names = split,
  ) => resolveScope(names, true, may, sent, thread);
  // A grantee holding part of the load whose subgraph grants give names;
  // none holds it by source grants alone.
  const holds =
    (...names: string[]) =>
    (n: string) =>
      names.includes(n);
  const none = holds();
  const pick = (...subgraphs: [string, ...string[]]) =>
    ({ kind: "pick", subgraphs }) as const;
  const recorded = {
    route: {
      mode: "route",
      opened: [
        { subgraph: "core", by: "base" },
        { subgraph: "billing", by: "start" },
        { subgraph: "usage", by: "widen" },
      ],
      unopened: [],
      ignored: [],
    },
    only: {
      mode: "only",
      opened: [
        { subgraph: "core", by: "base" },
        { subgraph: "usage", by: "pinned" },
      ],
      unopened: ["billing"],
    },
    all: {
      mode: "all",
      opened: [
        { subgraph: "core", by: "base" },
        { subgraph: "billing", by: "all" },
        { subgraph: "usage", by: "all" },
      ],
    },
  };

  it("sends nothing of a version without subgraphs, and all while choosing them is off (rows 1, 2)", () => {
    expect(
      resolveScope([], true, anyPick, pick("billing"), []),
    ).toBeUndefined();
    expect(resolveScope([], false, anyPick, undefined, [])).toBeUndefined();
    expect(resolveScope(split, false, anyPick, pick("billing"), [])).toEqual({
      all: {},
    });
    expect(resolveScope(split, false, none, { kind: "auto" }, [])).toEqual({
      all: {},
    });
  });

  it("sends what it was sent (rows 3 to 5): auto resets, a pick stays one, all", () => {
    // A sent auto starts afresh, whatever the thread opened.
    expect(resolve({ kind: "auto" }, [{ record: recorded.route }])).toEqual(
      route(),
    );
    expect(resolve(pick("billing", "usage"))).toEqual({
      only: ["billing", "usage"],
    });
    // A name the version dropped, or an asker of part of the load, routes
    // from the rest.
    expect(resolve(pick("billing", "hr"))).toEqual(route("billing"));
    expect(resolve(pick("billing"), [], none)).toEqual(route("billing"));
    // A grantee of part of the load picks among the subgraphs its grants
    // give; one whose grant it lost since routes.
    expect(resolve(pick("billing"), [], holds("billing"))).toEqual({
      only: ["billing"],
    });
    expect(resolve(pick("billing", "usage"), [], holds("billing"))).toEqual(
      route("billing", "usage"),
    );
    expect(resolve(pick("hr"))).toEqual(route());
    expect(resolve({ kind: "all" }, [{ scope: pick("billing") }])).toEqual({
      all: {},
    });
  });

  it("takes the thread's newest row that says anything (row 6)", () => {
    // 6a: nothing said.
    expect(resolve(undefined)).toEqual(route());
    expect(resolve(undefined, [{}, { record: "nope" }])).toEqual(route());
    // 6b: a pick, kept while every name holds and the asker may pick.
    expect(resolve(undefined, [{ scope: pick("usage") }])).toEqual({
      only: ["usage"],
    });
    expect(resolve(undefined, [{ scope: pick("usage", "hr") }])).toEqual(
      route("usage"),
    );
    expect(resolve(undefined, [{ scope: pick("usage") }], none)).toEqual(
      route("usage"),
    );
    expect(
      resolve(undefined, [{ scope: pick("usage") }], holds("usage")),
    ).toEqual({ only: ["usage"] });
    expect(resolve(undefined, [{ scope: pick("hr") }])).toEqual(route());
    // 6c: all.
    expect(resolve(undefined, [{ scope: { kind: "all" } }])).toEqual({
      all: {},
    });
    // 6d: auto, or none with a recorded route: from what it opened but the
    // base, that the version has.
    expect(
      resolve(undefined, [{ scope: { kind: "auto" }, record: recorded.route }]),
    ).toEqual(route("billing", "usage"));
    expect(resolve(undefined, [{ scope: { kind: "auto" } }])).toEqual(route());
    expect(resolve(undefined, [{ record: recorded.route }])).toEqual(
      route("billing", "usage"),
    );
    expect(
      resolve(undefined, [{ record: recorded.route }], anyPick, [
        "core",
        "usage",
      ]),
    ).toEqual(route("usage"));
    // A sent auto whose record is another mode still routes from nothing.
    expect(
      resolve(undefined, [{ scope: { kind: "auto" }, record: recorded.all }]),
    ).toEqual(route());
    // 6e: a recorded pick, as 6b with its pinned names.
    expect(resolve(undefined, [{ record: recorded.only }])).toEqual({
      only: ["usage"],
    });
    expect(resolve(undefined, [{ record: recorded.only }], none)).toEqual(
      route("usage"),
    );
    expect(
      resolve(undefined, [{ record: recorded.only }], holds("usage")),
    ).toEqual({ only: ["usage"] });
    expect(
      resolve(undefined, [{ record: recorded.only }], anyPick, [
        "billing",
        "core",
      ]),
    ).toEqual(route());
    // 6f: a recorded all.
    expect(resolve(undefined, [{ record: recorded.all }])).toEqual({ all: {} });
    // A sent scope outranks its own record; the newest row decides.
    expect(
      resolve(undefined, [{ scope: pick("billing"), record: recorded.all }]),
    ).toEqual({ only: ["billing"] });
    expect(
      resolve(undefined, [
        {},
        { record: recorded.all },
        { scope: pick("usage") },
      ]),
    ).toEqual({ all: {} });
    // A record the contract refuses is no record.
    expect(
      resolve(undefined, [
        {
          record: {
            ...recorded.only,
            opened: [{ subgraph: "usage", by: "widen" }],
          },
        },
        { scope: pick("billing") },
      ]),
    ).toEqual({ only: ["billing"] });
  });

  it("reads a sent scope as the API does: sorted, each once, 1 to 16", () => {
    expect(sentScope(undefined)).toBeUndefined();
    expect(sentScope(null)).toBeUndefined();
    expect(sentScope({ auto: {} })).toEqual({ kind: "auto" });
    expect(sentScope({ all: {} })).toEqual({ kind: "all" });
    expect(sentScope({ pick: { subgraphs: ["usage", "billing"] } })).toEqual({
      kind: "pick",
      subgraphs: ["billing", "usage"],
    });
    const NO_MODE = {
      error:
        "scope is one of auto, pick and all; leave it out to keep the thread's",
    };
    for (const bad of [{}, { auto: {}, all: {} }, { some: {} }])
      expect(sentScope(bad as wfe.FoundryQuestionScope)).toEqual(NO_MODE);
    const NAMES = { error: "scope.pick names 1 to 16 subgraphs, each once" };
    for (const subgraphs of [
      [],
      ["a", "a"],
      Array.from({ length: 17 }, (_, i) => `s${i}`),
      [1],
      undefined,
    ])
      expect(
        sentScope({ pick: { subgraphs } } as wfe.FoundryQuestionScope),
      ).toEqual(NAMES);
    // Compared by value, as the replay compares them.
    expect(sameScope(undefined, undefined)).toBe(true);
    expect(sameScope({ kind: "auto" }, undefined)).toBe(false);
    expect(sameScope(pick("a", "b"), pick("a", "b"))).toBe(true);
    expect(sameScope(pick("a"), pick("b"))).toBe(false);
    expect(scopeOut(pick("a"))).toEqual({ pick: { subgraphs: ["a"] } });
    expect(scopeOut({ kind: "auto" })).toEqual({ auto: {} });
    expect(scopeOut({ kind: "all" })).toEqual({ all: {} });
  });
});

describe("the engine's routing of a split question", () => {
  const draft = { ...contracts, rules: { count: 5, evaluated: 5 } };
  const areas = splitLayout(draft, CONTRACTS_SPLIT),
    sample = splitLayout(acme, ACME_SPLIT);

  it("reads the base and what it opens, and records why", () => {
    const r = new Routing(areas, { route: { start: [] } });
    expect(r.base).toBe("core");
    expect(r.start()).toBeUndefined();
    expect(
      ["Contract", "Customer", "Invoice", "Nope"].map((t) => r.readable(t)),
    ).toEqual([true, true, false, true]);
    expect(r.ending("absent")).toBe("not_opened");
    expect(r.ending("uncovered")).toBe("uncovered");
    expect(r.open(["billing"]).summary).toMatch(
      /^Opened billing \(1 type, \d+ links?\)$/,
    );
    expect(r.readable("Invoice")).toBe(true);
    expect(r.open(["billing"]).summary).toBe("Opened nothing");
    expect(r.ending("absent")).toBe("absent");
    expect(r.record()).toEqual({
      mode: "route",
      opened: [
        { subgraph: "core", by: "base" },
        { subgraph: "billing", by: "route" },
      ],
      unopened: [],
      ignored: [],
    });
  });

  it("starts from its hints, then the focus's subgraph, ignoring what names none", () => {
    const r = new Routing(
      sample,
      {
        route: { start: ["usage", "core", "bilings", "usage"] },
      },
      "Invoice",
    );
    expect(r.base).toBe("core");
    const start = r.start()!;
    expect(start.asked).toEqual(["usage", "billing"]);
    expect(start.summary).toMatch(
      /^Opened usage \(1 type, \d+ links?\), billing \(3 types, \d+ links?\)$/,
    );
    expect(r.record()).toEqual({
      mode: "route",
      opened: [
        { subgraph: "core", by: "base" },
        { subgraph: "usage", by: "start" },
        { subgraph: "billing", by: "focus" },
      ],
      unopened: [],
      ignored: ["bilings"],
    });
    // A focus in the base opens nothing.
    expect(
      new Routing(sample, { route: { start: [] } }, "Account").start(),
    ).toBeUndefined();
  });

  it("widens where a search of every type found something", () => {
    const r = new Routing(sample, { route: { start: [] } });
    r.found(["Invoice", "Account", "Nope"]);
    expect(r.widening).toEqual(["billing"]);
    r.open(["billing", "usage"]);
    expect(r.widening).toEqual([]);
    expect(r.record()).toMatchObject({
      opened: [
        { subgraph: "core", by: "base" },
        { subgraph: "billing", by: "widen" },
        { subgraph: "usage", by: "route" },
      ],
      unopened: [],
    });
  });

  it("pinned, reads its subgraphs and the base, and opens nothing more", () => {
    const r = new Routing(sample, { only: ["usage", "core"] });
    expect(r.routed).toBe(false);
    expect(r.start()!.asked).toEqual(["usage"]);
    expect(r.readable("MonthlyUsage")).toBe(true);
    expect(r.readable("Invoice")).toBe(false);
    expect(() => r.open(["billing"])).toThrow();
    expect(r.ending("absent")).toBe("not_opened");
    expect(r.record()).toEqual({
      mode: "only",
      opened: [
        { subgraph: "core", by: "base" },
        { subgraph: "usage", by: "pinned" },
      ],
      unopened: ["billing"],
    });
    // Pinned to the base alone, it opens nothing before its first step.
    expect(new Routing(areas, { only: ["core"] }).start()).toBeUndefined();
  });

  it("of all, preloads every other subgraph and reads everything", () => {
    const r = new Routing(sample, { all: {} });
    expect(r.start()!.asked).toEqual(["billing", "usage"]);
    expect(r.readable("Invoice")).toBe(true);
    expect(r.unopened()).toEqual([]);
    expect(r.ending("absent")).toBe("absent");
    expect(r.record()).toEqual({
      mode: "all",
      opened: [
        { subgraph: "core", by: "base" },
        { subgraph: "billing", by: "all" },
        { subgraph: "usage", by: "all" },
      ],
    });
    for (const scope of [
      { route: { start: [] } },
      { only: ["billing"] },
      { all: {} },
    ] as EngineScope[]) {
      const x = new Routing(sample, scope);
      x.start();
      expect(
        contractErrors("ask_result#/$defs/ScopeRecord", x.record()),
      ).toEqual([]);
    }
  });

  it("routes by the question's own words before its first step, as the engine's router does", () => {
    const tomlOf = (d: Record<string, unknown>, p: wfe.OntologyPartition) =>
      (splitDefinition(d, p).definition as { ontology_toml: string })
        .ontology_toml;
    const areasToml = tomlOf(draft, CONTRACTS_SPLIT),
      sampleToml = tomlOf(acme, ACME_SPLIT);
    const routed = (question: string, scope: EngineScope = route()) =>
      new Routing(areas, scope, undefined, question, areasToml);
    function route(...start: string[]): EngineScope {
      return { route: { start } };
    }
    expect(routeWords("WholesaleOrderLine")).toEqual([
      "wholesale",
      "order",
      "line",
    ]);
    expect(
      ["categories", "boxes", "orders", "status", "diagnoses", "series"].map(
        (w) => forms(w)[0],
      ),
    ).toEqual(["category", "box", "order", "status", "diagnosis", "series"]);
    // A plural meets its singular whichever side writes it, as route::forms.
    for (const [plural, singular] of [
      ["sizes", "size"],
      ["cookies", "cookie"],
      ["caches", "cache"],
      ["purposes", "purpose"],
      ["houses", "house"],
      ["buses", "bus"],
    ])
      expect(forms(plural)).toContain(singular);
    expect(routeWords("Which invoices are overdue?")).toEqual([
      "which",
      "invoices",
      "are",
      "overdue",
    ]);
    // An invoice is billing's: its start opens it, by question.
    const invoices = routed("Which invoices are overdue?");
    expect(invoices.start()!.asked).toEqual(["billing"]);
    expect(invoices.readable("Invoice")).toBe(true);
    const record = invoices.record();
    expect(record).toEqual({
      mode: "route",
      opened: [
        { subgraph: "core", by: "base" },
        { subgraph: "billing", by: "question" },
      ],
      unopened: [],
      ignored: [],
    });
    expect(contractErrors("ask_result#/$defs/ScopeRecord", record)).toEqual([]);
    // Bills are no name of billing's, and customers are the base's: the
    // model routes those, from the index.
    expect(routed("Which bills are overdue?").start()).toBeUndefined();
    expect(routed("Which customers do we have?").start()).toBeUndefined();
    // A hint opens billing already: the words name nothing past it.
    const hinted = routed("Which invoices?", route("billing"));
    hinted.start();
    expect(hinted.record().opened).toEqual([
      { subgraph: "core", by: "base" },
      { subgraph: "billing", by: "start" },
    ]);
    // Words of two open both, best first; of a pinned question or one of
    // all, none.
    const both = new Routing(
      sample,
      route(),
      undefined,
      "Monthly usage and invoices of each account",
      sampleToml,
    );
    expect(both.start()!.asked.sort()).toEqual(["billing", "usage"]);
    expect(both.record().opened.map((o) => o.by)).toEqual([
      "base",
      "question",
      "question",
    ]);
    const pinned = new Routing(
      sample,
      { only: ["usage"] },
      undefined,
      "Which invoices?",
      sampleToml,
    );
    expect(pinned.start()!.asked).toEqual(["usage"]);
    expect(pinned.readable("Invoice")).toBe(false);
  });

  it("has no base where no subgraph is reached by all the others", () => {
    // Two subgraphs that use none: no stored version is cut so, but the
    // engine's record has no base for it.
    const apart: SplitLayout = {
      ...areas,
      subgraphs: [
        { ...areas.subgraphs[0], uses: [] },
        ...areas.subgraphs.slice(1).map((s) => ({ ...s, uses: [] })),
      ],
    };
    expect(apart.subgraphs.map((s) => s.name)).toEqual(["billing", "core"]);
    const r = new Routing(apart, { all: {} });
    expect(r.base).toBeUndefined();
    expect(r.record()).toEqual({
      mode: "all",
      opened: [
        { subgraph: "billing", by: "all" },
        { subgraph: "core", by: "all" },
      ],
    });
    expect(new Routing(apart, { only: ["core"] }).record()).toEqual({
      mode: "only",
      opened: [{ subgraph: "core", by: "pinned" }],
      unopened: ["billing"],
    });
    const lone = splitLayout(draft, {
      subgraphs: { core: { description: "Everything." } },
      homes: { types: { Contract: "core", Customer: "core", Invoice: "core" } },
    });
    expect(new Routing(lone, { route: { start: [] } }).base).toBe("core");
  });
});

describe("questions of Contracts by area, split into core and billing", () => {
  const A = "/v1/workspaces/ws_acme/foundry/ontologies/ont_acme_areas",
    AQ = `${A}/questions`,
    INVOICES = "Which invoices are overdue?",
    // No subgraph's names hold "bill", so the engine's start opens nothing.
    BILLS = "Which bills are overdue?";
  let t = 0;
  const askAreas = (body: Record<string, unknown> = {}) =>
    call("POST", AQ, {
      question: "Which customers do we have?",
      clientToken: `a${++t}`,
      ...body,
    });
  /** Asks, waits it out, and reads it whole. */
  async function asked(body: Record<string, unknown> = {}) {
    const r = await askAreas(body);
    expect(r.status, JSON.stringify(r.body)).toBe(200);
    later(60_000);
    const q = await fitsContract(r.body.question.id, AQ);
    const events = (await call("GET", `${AQ}/${q.id}/events`)).body;
    const result = parseAskResult(q.resultJson)!;
    const record = JSON.parse(q.resultJson).scope;
    const steps = reduceEvents(EMPTY_STREAM, events).steps;
    return {
      q: q as wfe.FoundryQuestion,
      result,
      record,
      steps: steps.map((s) => [
        s.callId,
        stepHeading(s, result.scope),
        s.result?.kind === "recorded" ? s.result.evidenceId : s.result?.kind,
      ]),
    };
  }
  beforeEach(() => {
    Object.assign(config, { subgraphFixture: true, askStepMs: 10 });
    applyConfig();
  });

  it("routes an invoice question by its own words: billing opened at the start, nothing left", async () => {
    const { q, result, record, steps } = await asked({ question: INVOICES });
    expect(q.scope).toBeUndefined();
    expect(q.status).toBe("answered");
    expect(steps).toEqual([
      ["load_profile", "Read what the load holds", "e1"],
      ["open_subgraphs", "Opened billing: the question names it", "e2"],
      ["toolu_01", "Queried", "e3"],
      ["toolu_02", "Queried", "e4"],
      ["toolu_03", "Answered", "ended"],
    ]);
    expect(record).toEqual({
      mode: "route",
      opened: [
        { subgraph: "core", by: "base" },
        { subgraph: "billing", by: "question" },
      ],
      unopened: [],
      ignored: [],
    });
    expect(
      result.status === "answered" &&
        result.citations.map((c) => c.evidence_id),
    ).toEqual(["e3", "e4", "e3"]);
    expect(scopeTags(result.scope).map((x) => x.label)).toEqual([
      "billing",
      "core",
      "Named in the question",
    ]);
    // Asked again in the thread, its own words open billing again: what the
    // first one's words opened was that question's guess, no start.
    const next = await asked({ question: INVOICES, threadId: q.id });
    expect(next.steps.slice(0, 3)).toEqual([
      ["load_profile", "Read what the load holds", "e1"],
      ["open_subgraphs", "Opened billing: the question names it", "e2"],
      ["toolu_01", "Queried", "e3"],
    ]);
    expect(next.record.opened).toEqual([
      { subgraph: "core", by: "base" },
      { subgraph: "billing", by: "question" },
    ]);
  });

  it("routes a question its words name nothing of: billing opened from the index", async () => {
    const { record, steps } = await asked({ question: BILLS });
    expect(steps.slice(0, 3)).toEqual([
      ["load_profile", "Read what the load holds", "e1"],
      ["toolu_s2", "Opened billing", "e2"],
      ["toolu_01", "Queried", "e3"],
    ]);
    expect(record.opened).toEqual([
      { subgraph: "core", by: "base" },
      { subgraph: "billing", by: "route" },
    ]);
  });

  it("widens after a search of every type finds invoices in billing", async () => {
    Object.assign(config, { askScopeWiden: true });
    const { record, steps, result } = await asked({ question: BILLS });
    expect(steps.slice(0, 4)).toEqual([
      ["load_profile", "Read what the load holds", "e1"],
      ["toolu_s1", "Searched every type", "e2"],
      ["toolu_s2", "Widened to billing", "e3"],
      ["toolu_01", "Queried", "e4"],
    ]);
    expect(record.opened).toEqual([
      { subgraph: "core", by: "base" },
      { subgraph: "billing", by: "widen" },
    ]);
    expect(scopeTags(result.scope).map((x) => x.label)).toEqual([
      "billing",
      "core",
      "Widened",
    ]);
  });

  it("answers a customer question from core, leaving billing unopened", async () => {
    const { q, result, record, steps } = await asked();
    expect(steps).toEqual([
      ["load_profile", "Read what the load holds", "e1"],
      ["toolu_01", "Queried", "e2"],
      ["toolu_02", "Answered", "ended"],
    ]);
    expect(result.status).toBe("answered");
    expect(result.queries[0]!.query.start.type).toBe("Customer");
    expect(record).toEqual({
      mode: "route",
      opened: [{ subgraph: "core", by: "base" }],
      unopened: ["billing"],
      ignored: [],
    });
    const loads = (await call("GET", `${A}/loads`)).body.loads;
    const ctx = {
      surface: "analyst" as const,
      subgraphScopes: true,
      canAsk: true,
      loads,
    };
    expect(searchRest({ ...q, resultJson: q.resultJson }, ctx)).toBe(
      "secondary",
    );
  });

  it("pinned to core, an invoice question isn't found in what it read", async () => {
    const { q, result, record, steps } = await asked({
      question: INVOICES,
      scope: { pick: { subgraphs: ["core"] } },
    });
    expect(q.scope).toEqual({ pick: { subgraphs: ["core"] } });
    expect(steps).toEqual([
      ["load_profile", "Read what the load holds", "e1"],
      ["toolu_01", "Couldn’t answer", "ended"],
    ]);
    expect(result).toMatchObject({
      status: "cannot_answer",
      kind: "not_opened",
    });
    expect(record).toEqual({
      mode: "only",
      opened: [{ subgraph: "core", by: "base" }],
      unopened: ["billing"],
    });
    expect(notFoundIn(result.scope)).toBe("Not found in core.");
    const loads = (await call("GET", `${A}/loads`)).body.loads;
    expect(
      searchRest(q, {
        surface: "analyst",
        subgraphScopes: true,
        canAsk: true,
        loads,
      }),
    ).toBe("primary");
    // Follow-ups keep the pick. A pick of the base alone records no pinned
    // name (the base is listed as base), so each reads its base as the
    // pick, as the worker does: Q1 pick, Q2 none, Q3 none all stay on core.
    const kept = await asked({ question: INVOICES, threadId: q.id });
    expect(kept.record).toEqual(record);
    const again = await asked({ question: INVOICES, threadId: q.id });
    expect(again.record).toEqual(record);
    expect(
      threadScope(
        (await call("GET", `${AQ}?threadId=${q.id}`)).body.questions,
        ["billing", "core"],
      ),
    ).toEqual({ kind: "pick", subgraphs: ["core"] });
    // Searching the rest reads every subgraph, and the thread stays there
    // until auto is sent.
    const rest = await asked({
      question: INVOICES,
      threadId: q.id,
      scope: { all: {} },
    });
    expect(rest.result.status).toBe("answered");
    expect(scopeTags(rest.result.scope).map((x) => x.label)).toEqual([
      "All subgraphs",
    ]);
    const all = await asked({ question: INVOICES, threadId: q.id });
    expect(all.record.mode).toBe("all");
    const thread = (await call("GET", `${AQ}?threadId=${q.id}`)).body
      .questions as wfe.FoundryQuestion[];
    // The site's mirror of the worker reads the thread the same way.
    expect(threadScope(thread, ["billing", "core"])).toEqual({ kind: "all" });
    const reset = await asked({
      question: INVOICES,
      threadId: q.id,
      scope: { auto: {} },
    });
    expect(reset.record.opened).toEqual([
      { subgraph: "core", by: "base" },
      { subgraph: "billing", by: "question" },
    ]);
    expect(
      threadScope(
        (await call("GET", `${AQ}?threadId=${q.id}`)).body.questions,
        ["billing", "core"],
      ),
    ).toEqual({ kind: "auto" });
  });

  it("pinned to billing, opens it at the start and answers", async () => {
    const { q, result, record, steps } = await asked({
      question: INVOICES,
      scope: { pick: { subgraphs: ["billing"] } },
    });
    expect(q.scope).toEqual({ pick: { subgraphs: ["billing"] } });
    expect(steps.slice(0, 3)).toEqual([
      ["load_profile", "Read what the load holds", "e1"],
      ["open_subgraphs", "Started in billing", "e2"],
      ["toolu_01", "Queried", "e3"],
    ]);
    expect(result.status).toBe("answered");
    expect(record).toEqual({
      mode: "only",
      opened: [
        { subgraph: "core", by: "base" },
        { subgraph: "billing", by: "pinned" },
      ],
      unopened: [],
    });
    // A pick sticks across follow-ups sent none.
    const second = await asked({ threadId: q.id });
    const third = await asked({ threadId: q.id });
    expect([second.record.mode, third.record.mode]).toEqual(["only", "only"]);
    expect(second.q.scope).toBeUndefined();
  });

  it("asked of all, reads every subgraph", async () => {
    const { q, record, steps, result } = await asked({ scope: { all: {} } });
    expect(q.scope).toEqual({ all: {} });
    expect(steps[1]).toEqual(["open_subgraphs", "Started in billing", "e2"]);
    expect(record).toEqual({
      mode: "all",
      opened: [
        { subgraph: "core", by: "base" },
        { subgraph: "billing", by: "all" },
      ],
    });
    expect(result.status).toBe("answered");
  });

  it("opens the focused entity's subgraph at the start", async () => {
    const { record, steps } = await asked({
      focusJson: '{"type":"Invoice","id":"in_1"}',
    });
    expect(steps[1]).toEqual(["open_subgraphs", "Started in billing", "e2"]);
    expect(record.opened).toEqual([
      { subgraph: "core", by: "base" },
      { subgraph: "billing", by: "focus" },
    ]);
  });

  it("says where it read on every outcome", async () => {
    // With the contract read, a quote answers from core alone: no invoice
    // query joins it while billing is unopened.
    Object.assign(config, { loadStepMs: 50 });
    await uploadContract();
    later(10_000);
    const quoted = await asked({ question: "Who signed it?" });
    expect(quoted.result.status).toBe("answered");
    expect(quoted.record.unopened).toEqual(["billing"]);
    expect(quoted.result.queries.map((r) => r.query.start.type)).not.toContain(
      "Invoice",
    );
    for (const [askOutcome, status, kind] of [
      ["cannot_answer", "cannot_answer", "undeclared_relation"],
      ["budget_exhausted", "budget_exhausted", undefined],
      ["failed", "failed", undefined],
    ] as const) {
      Object.assign(config, { askOutcome });
      const { result, record } = await asked();
      expect([
        result.status,
        "kind" in result ? result.kind : undefined,
      ]).toEqual([status, kind]);
      expect(record.mode).toBe("route");
    }
  });

  it("checks a pick as the WFE does, and the same token only with the same scope", async () => {
    const refusedWith = async (scope: unknown) =>
      refusal(await askAreas({ scope }));
    expect(await refusedWith({})).toEqual([
      400,
      "scope is one of auto, pick and all; leave it out to keep the thread's",
    ]);
    expect(await refusedWith({ pick: { subgraphs: [] } })).toEqual([
      400,
      "scope.pick names 1 to 16 subgraphs, each once",
    ]);
    // In the order sent, the first the version lacks; a name no subgraph may
    // have is one it lacks.
    for (const [names, first] of [
      [["usage", "billing", "hr"], "usage"],
      [["Core"], "Core"],
    ] as const)
      expect(await refusedWith({ pick: { subgraphs: names } })).toEqual([
        400,
        `scope.pick names \`${first}\`; this version's subgraphs are billing, core`,
      ]);
    const q = (
      await askAreas({
        clientToken: "picked",
        scope: { pick: { subgraphs: ["core", "billing"] } },
      })
    ).body.question;
    expect(q.scope).toEqual({ pick: { subgraphs: ["billing", "core"] } });
    // Its names compared as stored, whatever order they come in.
    const replay = (scope?: unknown) =>
      askAreas({ clientToken: "picked", ...(scope ? { scope } : {}) });
    expect(
      (await replay({ pick: { subgraphs: ["billing", "core"] } })).body.question
        .id,
    ).toBe(q.id);
    for (const other of [
      undefined,
      { all: {} },
      { pick: { subgraphs: ["core"] } },
    ])
      expect(refusal(await replay(other))).toEqual([
        400,
        "client_token was already used for another question",
      ]);
    // A version without subgraphs has none to pick, and reads everything
    // whatever else it is sent.
    await loaded();
    expect(
      refusal(await ask({ scope: { pick: { subgraphs: ["core"] } } })),
    ).toEqual([400, "this ontology's version has no subgraphs to pick from"]);
    const whole = (await ask({ scope: { all: {} } })).body.question;
    expect(whole.scope).toEqual({ all: {} });
    later(60_000);
    expect(JSON.parse((await fitsContract(whole.id)).resultJson).scope).toBe(
      undefined,
    );
  });

  it("with choosing subgraphs off, reads all and refuses a pick", async () => {
    expect((await call("GET", A)).body.ontology.subgraphScopes).toBe(true);
    expect(
      (
        await call("GET", "/v1/workspaces/ws_acme/foundry/ontologies")
      ).body.ontologies.every((o: wfe.FoundryOntology) => o.subgraphScopes),
    ).toBe(true);
    Object.assign(config, { subgraphSplit: false });
    expect((await call("GET", A)).body.ontology.subgraphScopes).toBeUndefined();
    expect(
      refusal(
        await askAreas({
          question: INVOICES,
          scope: { pick: { subgraphs: ["core"] } },
        }),
      ),
    ).toEqual([400, "choosing subgraphs isn't on for this workspace"]);
    const { record, result } = await asked({
      question: INVOICES,
      scope: { auto: {} },
    });
    expect(record.mode).toBe("all");
    expect(result.status).toBe("answered");
  });
});
