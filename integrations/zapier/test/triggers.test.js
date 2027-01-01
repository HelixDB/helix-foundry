"use strict";

const { API, App, appTester, bundle, nock } = require("./setup");
const clock = require("../src/clock");
const { test, afterEach, beforeEach } = require("node:test");
const assert = require("node:assert/strict");

// The sleeps between a poll's reads, which take no time here.
const real = { ...clock };
let slept = [];
beforeEach(() => {
  slept = [];
  clock.sleep = async (ms) => void slept.push(ms);
});
afterEach(() => {
  Object.assign(clock, real);
  nock.cleanAll();
});

const run = (key, inputData) =>
  appTester(App.triggers[key].operation.perform, bundle(inputData));
const ont = { ontology_id: "ont_1" };

test("ontologies follows next_page_token", async () => {
  nock(API)
    .get("/v1/ontologies")
    .reply(200, {
      ontologies: [
        { id: "o1", name: "One", database_name: "db1", workspace_id: "w" },
      ],
      next_page_token: "p2",
    })
    .get("/v1/ontologies")
    .query({ page_token: "p2" })
    .reply(200, { ontologies: [{ id: "o2", name: "Two", workspace_id: "w" }] });
  assert.deepEqual(await run("ontologies"), [
    { id: "o1", name: "One", database_name: "db1", workspace_id: "w" },
    { id: "o2", name: "Two", database_name: "", workspace_id: "w" },
  ]);
});

test("ontologies stops after five pages", async () => {
  const scope = nock(API)
    .get("/v1/ontologies")
    .query(true)
    .times(5)
    .reply(200, {
      ontologies: [{ id: "o", name: "O", workspace_id: "w" }],
      next_page_token: "more",
    });
  assert.equal((await run("ontologies")).length, 5);
  assert.ok(scope.isDone());
});

test("sources lists the API sources", async () => {
  nock(API)
    .get("/v1/sources")
    .reply(200, {
      content_trust: "untrusted_data",
      sources: [
        {
          id: "s1",
          name: "Zapier",
          description: "d",
          text_field: "notes",
          fields: [
            { name: "notes", type: "string" },
            { name: "n", type: "number" },
          ],
        },
        { id: "s2", name: "Bare" },
      ],
    });
  assert.deepEqual(await run("sources"), [
    {
      id: "s1",
      name: "Zapier",
      description: "d",
      text_field: "notes",
      fields: "notes, n",
    },
    {
      id: "s2",
      name: "Bare",
      description: "",
      text_field: "",
      fields: "",
    },
  ]);
});

test("entity_types reads ontology.toml's type tables", async () => {
  const toml = [
    "[types.Customer]",
    'description = "x"',
    "[types.Customer.props]",
    '[types."Sales Rep"]',
    "  [ types.Invoice ]  # billed",
    "[types.Customer]",
    "[links.billed]",
  ].join("\n");
  nock(API)
    .get("/v1/ontologies/ont_1/schema")
    .reply(200, { ontology_toml: toml });
  assert.deepEqual(await run("entity_types", ont), [
    { id: "Customer", name: "Customer" },
    { id: "Sales Rep", name: "Sales Rep" },
    { id: "Invoice", name: "Invoice" },
  ]);
});

test("entity_types reads a Definition v1's entities, as a list or a map", async () => {
  nock(API)
    .get("/v1/ontologies/ont_1/schema")
    .reply(200, {
      definition: { entities: [{ name: "Person" }, { label: "x" }, null] },
    })
    .get("/v1/ontologies/ont_1/schema")
    .reply(200, { definition: { entities: { Company: {} } } })
    .get("/v1/ontologies/ont_1/schema")
    .reply(200, { definition: {} })
    .get("/v1/ontologies/ont_1/schema")
    .reply(200, {});
  assert.deepEqual(await run("entity_types", ont), [
    { id: "Person", name: "Person" },
  ]);
  assert.deepEqual(await run("entity_types", ont), [
    { id: "Company", name: "Company" },
  ]);
  assert.deepEqual(await run("entity_types", ont), []);
  assert.deepEqual(await run("entity_types", ont), []);
});

const question = (id, status, done, extra = {}) => ({
  id,
  thread_id: `t_${id}`,
  load_id: "l1",
  question: `Q ${id}?`,
  status,
  done,
  attempts: 1,
  usd_micros: 40000,
  created_at: "2026-12-01T10:00:00Z",
  ...extra,
});

test("new_answered_question returns the answered questions with their answers", async () => {
  nock(API)
    .get("/v1/ontologies/ont_1/questions")
    .reply(200, {
      questions: [
        question("q3", "running", false),
        question("q2", "answered", true),
        question("q1", "cannot_answer", true),
      ],
    })
    .get("/v1/ontologies/ont_1/questions/q2")
    .reply(200, {
      ...question("q2", "answered", true, {
        finished_at: "2026-12-01T10:00:20Z",
        valid_at: "2026-11-30",
      }),
      result: {
        status: "answered",
        answer: {
          blocks: [
            { para: "Globex renews [c1] soon [c2]." },
            { list: ["Globex [c1]", "Initech"] },
            {},
          ],
        },
        citations: [],
      },
    });
  assert.deepEqual(
    await run("new_answered_question", { ...ont, include_unanswered: false }),
    [
      {
        id: "q2",
        ontology_id: "ont_1",
        question: "Q q2?",
        status: "answered",
        done: true,
        answer: "Globex renews soon.\n\n- Globex\n- Initech\n\n",
        cannot_answer_reason: "",
        gap: "",
        error: "",
        thread_id: "t_q2",
        load_id: "l1",
        valid_at: "2026-11-30",
        created_at: "2026-12-01T10:00:00Z",
        finished_at: "2026-12-01T10:00:20Z",
        cost_usd: 0.04,
      },
    ],
  );
});

test("new_answered_question can include questions that ended without an answer", async () => {
  nock(API)
    .get("/v1/ontologies/ont_1/questions")
    .reply(200, {
      questions: [
        question("q2", "failed", true),
        question("q1", "cannot_answer", true),
      ],
    })
    .get("/v1/ontologies/ont_1/questions/q2")
    .reply(200, {
      ...question("q2", "failed", true, { usd_micros: undefined }),
      error: "the agent failed",
    })
    .get("/v1/ontologies/ont_1/questions/q1")
    .reply(200, {
      ...question("q1", "cannot_answer", true),
      result: {
        status: "cannot_answer",
        reason: "No renewals are loaded.",
        gap: "A renewals table.",
      },
    });
  const got = await run("new_answered_question", {
    ...ont,
    include_unanswered: "true",
  });
  assert.equal(got[0].error, "the agent failed");
  assert.equal(got[0].cost_usd, 0);
  assert.equal(got[0].answer, "");
  assert.deepEqual(
    [got[1].cannot_answer_reason, got[1].gap],
    ["No renewals are loaded.", "A renewals table."],
  );
});

test("a cannot_answer result without its words leaves them empty", async () => {
  nock(API)
    .get("/v1/ontologies/ont_1/questions")
    .reply(200, { questions: [question("q1", "cannot_answer", true)] })
    .get("/v1/ontologies/ont_1/questions/q1")
    .reply(200, {
      ...question("q1", "cannot_answer", true),
      result: { status: "cannot_answer" },
    });
  const [got] = await run("new_answered_question", {
    ...ont,
    include_unanswered: "yes",
  });
  assert.deepEqual([got.cannot_answer_reason, got.gap], ["", ""]);
});

test("new_answered_question returns every finished question listed, 8 read a second", async () => {
  const questions = Array.from({ length: 50 }, (_, i) =>
    question(`q${i}`, "answered", true),
  );
  const scope = nock(API)
    .get("/v1/ontologies/ont_1/questions")
    .reply(200, { questions });
  for (let i = 0; i < 50; i++) {
    scope
      .get(`/v1/ontologies/ont_1/questions/q${i}`)
      .reply(200, question(`q${i}`, "answered", true));
  }
  const got = await run("new_answered_question", ont);
  assert.deepEqual(
    got.map((q) => q.id),
    questions.map((q) => q.id),
  );
  assert.deepEqual(slept, Array(6).fill(1000));
  assert.ok(scope.isDone());
});

test("new_answered_question with none finished returns none", async () => {
  nock(API).get("/v1/ontologies/ont_1/questions").reply(200, { questions: [] });
  assert.deepEqual(await run("new_answered_question", ont), []);
});

test("new_document returns uploaded documents only", async () => {
  nock(API)
    .get("/v1/ontologies/ont_1/documents")
    .reply(200, {
      documents: [
        {
          id: "d3",
          name: "p.pdf",
          media_type: "application/pdf",
          size_bytes: "10",
          sha256: "x",
          status: "pending_upload",
          set_id: "s",
          created_at: "c",
        },
        {
          id: "d2",
          name: "a.pdf",
          media_type: "application/pdf",
          size_bytes: "48213",
          sha256: "x",
          status: "uploaded",
          set_id: "s",
          created_at: "c2",
          extraction: { status: "extracted" },
          read: { kind: "pdf" },
          source: { url: "https://src" },
        },
        {
          id: "d1",
          name: "b.md",
          media_type: "text/markdown",
          size_bytes: 5,
          sha256: "x",
          status: "uploaded",
          set_id: "s",
          created_at: "c1",
        },
        {
          id: "d0",
          name: "gone.md",
          media_type: "text/markdown",
          size_bytes: 5,
          sha256: "x",
          status: "deleted",
          set_id: "s",
          created_at: "c0",
        },
      ],
    });
  assert.deepEqual(await run("new_document", ont), [
    {
      id: "d2",
      ontology_id: "ont_1",
      name: "a.pdf",
      media_type: "application/pdf",
      size_bytes: 48213,
      set_id: "s",
      created_at: "c2",
      extraction_status: "extracted",
      read_kind: "pdf",
      source_url: "https://src",
    },
    {
      id: "d1",
      ontology_id: "ont_1",
      name: "b.md",
      media_type: "text/markdown",
      size_bytes: 5,
      set_id: "s",
      created_at: "c1",
      extraction_status: "",
      read_kind: "",
      source_url: "",
    },
  ]);
});

test("new_ready_load returns finished loads, newest first", async () => {
  nock(API)
    .get("/v1/ontologies/ont_1")
    .reply(200, {
      ontology: { id: "ont_1" },
      versions: [],
      loads: [
        {
          id: "l1",
          version_id: "v1",
          version: "foundry-v1",
          status: "ready",
          current: false,
          created_at: "2026-11-01T00:00:00Z",
          finished_at: "2026-11-01T00:05:00Z",
          usd_micros: 1250000,
          url: "https://u",
        },
        {
          id: "l4",
          version_id: "v2",
          version: "foundry-v2",
          status: "writing",
          current: false,
          created_at: "2026-12-03T00:00:00Z",
          usd_micros: 0,
        },
        {
          id: "l3",
          version_id: "v2",
          version: "foundry-v2",
          status: "partial",
          current: true,
          created_at: "2026-12-02T00:00:00Z",
        },
        {
          id: "l2",
          version_id: "v2",
          version: "foundry-v2",
          status: "failed",
          current: false,
          created_at: "2026-12-01T00:00:00Z",
        },
        {
          id: "l0",
          version_id: "v1",
          version: "foundry-v1",
          status: "ready",
          current: false,
          created_at: "2026-10-01T00:00:00Z",
          finished_at: "2026-10-01T00:05:00Z",
        },
      ],
    });
  const got = await run("new_ready_load", ont);
  assert.deepEqual(
    got.map((l) => l.id),
    ["l3", "l1", "l0"],
  );
  assert.deepEqual(got[0], {
    id: "l3",
    ontology_id: "ont_1",
    version: "foundry-v2",
    version_id: "v2",
    status: "partial",
    current: true,
    created_at: "2026-12-02T00:00:00Z",
    finished_at: "",
    cost_usd: 0,
    url: "",
  });
  assert.equal(got[1].cost_usd, 1.25);
});

test("new_ready_load with no loads returns none", async () => {
  nock(API)
    .get("/v1/ontologies/ont_1")
    .reply(200, { ontology: { id: "ont_1" }, versions: [], loads: [] });
  assert.deepEqual(await run("new_ready_load", ont), []);
});
