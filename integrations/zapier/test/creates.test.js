"use strict";

const { API, App, appTester, bundle, nock } = require("./setup");
const { test, afterEach, beforeEach } = require("node:test");
const assert = require("node:assert/strict");
const { createHash } = require("node:crypto");
const clock = require("../src/clock");

const real = { ...clock };
let now;
let slept;
beforeEach(() => {
  now = 0;
  slept = [];
  clock.now = () => now;
  clock.sleep = async (ms) => {
    slept.push(ms);
  };
});
afterEach(() => {
  Object.assign(clock, real);
  nock.cleanAll();
});

const ask = (inputData) =>
  appTester(App.creates.ask_question.operation.perform, bundle(inputData));
const send = (inputData) =>
  appTester(App.creates.send_data.operation.perform, bundle(inputData));
const UUID =
  /^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$/;

const question = (status, done, extra = {}) => ({
  id: "q1",
  thread_id: "t1",
  load_id: "l1",
  question: "Who renews?",
  status,
  done,
  attempts: 0,
  usd_micros: 0,
  created_at: "c",
  ...extra,
});
const answered = question("answered", true, {
  result: {
    status: "answered",
    answer: { blocks: [{ para: "Globex [c1]." }] },
    citations: [],
  },
});

test("ask returns an answer that came back at once, asked with a fresh Idempotency-Key", async () => {
  nock(API, { reqheaders: { "idempotency-key": (v) => UUID.test(v) } })
    .post("/v1/ontologies/ont_1/ask", { question: "Who renews?" })
    .reply(200, answered);
  const got = await ask({ ontology_id: "ont_1", question: "Who renews?" });
  assert.equal(got.answer, "Globex.");
  assert.equal(got.status, "answered");
  assert.deepEqual(slept, []);
});

test("ask sends valid_at when given", async () => {
  nock(API)
    .post("/v1/ontologies/ont_1/ask", {
      question: "Who renews?",
      valid_at: "2026-11-30",
    })
    .reply(200, answered);
  assert.equal(
    (
      await ask({
        ontology_id: "ont_1",
        question: "Who renews?",
        valid_at: "2026-11-30",
      })
    ).id,
    "q1",
  );
});

test("a pending question is read again while a whole wait fits the step", async () => {
  nock(API)
    .post("/v1/ontologies/ont_1/ask")
    .reply(202, question("queued", false), {
      Location: "/v1/ontologies/ont_1/questions/q1",
      "Retry-After": "1",
    })
    .get("/v1/ontologies/ont_1/questions/q1")
    .reply(202, question("running", false), { "Retry-After": "2" })
    .get("/v1/ontologies/ont_1/questions/q1")
    .reply(200, answered);
  const got = await ask({ ontology_id: "ont_1", question: "Who renews?" });
  assert.equal(got.status, "answered");
  assert.deepEqual(slept, [1000, 2000]);
});

test("a question still pending once no whole wait fits is returned pending", async () => {
  nock(API)
    .post("/v1/ontologies/ont_1/ask")
    .reply(() => {
      now = 25000; // the API waited 25 s
      return [
        202,
        question("running", false),
        { Location: "/v1/ontologies/ont_1/questions/q1" },
      ];
    });
  const got = await ask({ ontology_id: "ont_1", question: "Who renews?" });
  assert.deepEqual(
    [got.status, got.done, got.id, got.answer],
    ["running", false, "q1", ""],
  );
  assert.deepEqual(slept, []);
});

test("no read again when its pause and a whole wait no longer fit", async () => {
  nock(API)
    .post("/v1/ontologies/ont_1/ask")
    .reply(() => {
      now = 2500; // 2.5 s + a 1 s pause + a 25 s wait is past the budget
      return [
        202,
        question("running", false),
        { Location: "/v1/ontologies/ont_1/questions/q1", "Retry-After": "1" },
      ];
    });
  const got = await ask({ ontology_id: "ont_1", question: "Who renews?" });
  assert.equal(got.status, "running");
  assert.deepEqual(slept, []);
});

test("a replayed send uses the same key, so the API answers with the first send", async () => {
  const keys = [];
  nock(API, {
    reqheaders: { "idempotency-key": (key) => keys.push(key) > 0 },
  })
    .post("/v1/sources/src_1/pieces")
    .times(2)
    .reply(200, sent);
  const input = { source_id: "src_1", piece_id: "p1", data: { a: "1" } };
  await send(input);
  await send(input);
  assert.equal(keys.length, 2);
  assert.equal(keys[0], keys[1]);
  assert.match(keys[0], /^[0-9a-f]{64}$/);
});

test("a send Foundry couldn't take is an error, not replayed under a new key", async () => {
  nock(API)
    .post("/v1/sources/src_1/pieces")
    .reply(503, {
      error: { code: "backend_unavailable", message: "busy", request_id: "r" },
    });
  await assert.rejects(
    send({ source_id: "src_1", piece_id: "p1", data: { a: "1" } }),
    (err) => {
      assert.notEqual(err.name, "ThrottledError");
      assert.equal(JSON.parse(err.message).code, "backend_unavailable");
      return true;
    },
  );
});

test("a 202 without a Location is returned as it is", async () => {
  nock(API)
    .post("/v1/ontologies/ont_1/ask")
    .reply(202, question("queued", false));
  assert.equal(
    (await ask({ ontology_id: "ont_1", question: "Q" })).status,
    "queued",
  );
});

test("a Retry-After that isn't a number waits a second", async () => {
  nock(API)
    .post("/v1/ontologies/ont_1/ask")
    .reply(202, question("queued", false), {
      Location: "/v1/ontologies/ont_1/questions/q1",
      "Retry-After": "soon",
    })
    .get("/v1/ontologies/ont_1/questions/q1")
    .reply(200, answered);
  await ask({ ontology_id: "ont_1", question: "Q" });
  assert.deepEqual(slept, [1000]);
});

test("an ask the API refuses says why", async () => {
  nock(API)
    .post("/v1/ontologies/ont_1/ask")
    .reply(412, {
      error: {
        code: "failed_precondition",
        message: "the ontology has no load",
        request_id: "r",
      },
    });
  await assert.rejects(
    ask({ ontology_id: "ont_1", question: "Q" }),
    /the ontology has no load/,
  );
});

const sent = {
  content_trust: "untrusted_data",
  event_source_id: "src_1",
  seq: "42",
  pieces: 1,
  received_at: "2026-12-01T10:00:00Z",
  replayed: false,
  new_fields: [
    { name: "amount", type: "number" },
    { name: "stage", type: "string" },
  ],
  capacity: {
    rows: "1",
    max_rows: "100",
    bytes: "10",
    max_bytes: "1000",
    percent_full: 3,
  },
  warning: "nearly full",
  next: "soon",
};

test("send_data sends one piece from the JSON and the key-value fields", async () => {
  const piece = {
    id: "deal-1",
    occurred_at: "2026-12-01T09:00:00Z",
    data: { amount: 120, nested: { a: [1] }, stage: "won" },
  };
  const key = createHash("sha256")
    .update(`src_1\u0000${JSON.stringify(piece)}`)
    .digest("hex");
  nock(API, { reqheaders: { "idempotency-key": key } })
    .post("/v1/sources/src_1/pieces", {
      pieces: [
        {
          id: "deal-1",
          occurred_at: "2026-12-01T09:00:00Z",
          data: { amount: 120, nested: { a: [1] }, stage: "won" },
        },
      ],
    })
    .reply(200, sent);
  const got = await send({
    source_id: "src_1",
    piece_id: "deal-1",
    occurred_at: "2026-12-01T09:00:00Z",
    data_json: '{"amount": 120, "nested": {"a": [1]}, "stage": "lost"}',
    data: { stage: "won" },
  });
  assert.deepEqual(got, {
    id: "src_1:42",
    piece_id: "deal-1",
    event_source_id: "src_1",
    seq: "42",
    received_at: "2026-12-01T10:00:00Z",
    replayed: false,
    new_fields: "amount, stage",
    percent_full: 3,
    warning: "nearly full",
  });
});

test("send_data takes key-value fields alone, and reads a bare answer", async () => {
  nock(API)
    .post("/v1/sources/src%2F1/pieces", {
      pieces: [{ id: "p", data: { note: "hi" } }],
    })
    .reply(200, {
      event_source_id: "src/1",
      seq: "1",
      pieces: 1,
      received_at: "r",
      replayed: true,
    });
  const got = await send({
    source_id: "src/1",
    piece_id: "p",
    data: { note: "hi" },
  });
  assert.deepEqual(
    [got.new_fields, got.percent_full, got.warning, got.replayed],
    ["", 0, "", true],
  );
});

const refuses = async (inputData, pattern) => {
  await assert.rejects(
    send({ source_id: "src_1", piece_id: "p", ...inputData }),
    (err) => {
      const parsed = JSON.parse(err.message);
      assert.equal(parsed.code, "invalid_data");
      assert.match(parsed.message, pattern);
      return true;
    },
  );
};

test("send_data refuses data that isn't one JSON object", async () => {
  await refuses({ data_json: "{nope" }, /one JSON object/);
  await refuses({ data_json: "[1, 2]" }, /one JSON object/);
  await refuses({ data_json: "null" }, /one JSON object/);
  await refuses({ data_json: '"text"' }, /one JSON object/);
});

test("send_data refuses the fields every piece has already", async () => {
  await refuses(
    { data_json: '{"id": 1, "occurred_at": "x"}' },
    /top-level id, occurred_at/,
  );
  await refuses({ data: { received_at: "x" } }, /top-level received_at/);
});

test("send_data refuses a piece without data", async () => {
  await refuses({}, /at least one field/);
  await refuses({ data_json: "{}", data: {} }, /at least one field/);
});

test("send_data refuses a piece id that isn't printable ASCII without spaces", async () => {
  await refuses({ piece_id: "has space", data: { a: "b" } }, /Piece ID/);
  await refuses({ piece_id: "x".repeat(129), data: { a: "b" } }, /Piece ID/);
  await refuses({ piece_id: "", data: { a: "b" } }, /Piece ID/);
  await refuses({ piece_id: undefined, data: { a: "b" } }, /Piece ID/);
});

test("the real clock tells the time and sleeps", async () => {
  const before = real.now();
  await real.sleep(1);
  assert.ok(real.now() >= before);
});
