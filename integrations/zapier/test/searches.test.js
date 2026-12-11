"use strict";

const { API, App, appTester, bundle, nock } = require("./setup");
const { test, afterEach } = require("node:test");
const assert = require("node:assert/strict");

afterEach(() => nock.cleanAll());

const find = (inputData) =>
  appTester(App.searches.find_entity.operation.perform, bundle(inputData));
const input = { ontology_id: "ont_1", type: "Customer", text: "Acme" };
const READ = {
  reads: [
    {
      query: {
        start: { type: "Customer", text: "Acme" },
        return: { rows: { columns: [{ at: 0 }], limit: 10 } },
      },
    },
  ],
};
const answer = (outcome) => ({
  content_trust: "untrusted_data",
  ontology_id: "ont_1",
  load_id: "l1",
  result: { asked_at: "2026-12-01", stats: {}, results: [outcome] },
});

test("find_entity searches a type's names and returns the best matches", async () => {
  nock(API)
    .post("/v1/ontologies/ont_1/reads", READ)
    .reply(
      200,
      answer({
        ok: {
          kind: "query",
          result: {
            kind: "rows",
            total: 2,
            rows: [
              {
                cells: [{ type: "Customer", id: "sacme", name: "Acme" }],
                edges: [],
              },
              {
                cells: [{ type: "Customer", id: "sacme-eu", name: "Acme EU" }],
                edges: [],
              },
            ],
          },
        },
      }),
    );
  assert.deepEqual(await find(input), [
    {
      id: "sacme",
      type: "Customer",
      name: "Acme",
      ontology_id: "ont_1",
      load_id: "l1",
    },
    {
      id: "sacme-eu",
      type: "Customer",
      name: "Acme EU",
      ontology_id: "ont_1",
      load_id: "l1",
    },
  ]);
});

test("find_entity finding nothing returns nothing", async () => {
  nock(API)
    .post("/v1/ontologies/ont_1/reads")
    .reply(
      200,
      answer({
        ok: { kind: "query", result: { kind: "rows", total: 0, rows: [] } },
      }),
    );
  assert.deepEqual(await find(input), []);
  nock(API)
    .post("/v1/ontologies/ont_1/reads")
    .reply(200, answer({ ok: { kind: "query" } }));
  assert.deepEqual(await find(input), []);
});

test("find_entity says why a read failed", async () => {
  nock(API)
    .post("/v1/ontologies/ont_1/reads")
    .reply(
      200,
      answer({ error: { code: "unknown_type", message: "no type Customer" } }),
    );
  await assert.rejects(find(input), (err) => {
    assert.deepEqual(JSON.parse(err.message), {
      message: "no type Customer",
      code: "unknown_type",
      status: 400,
    });
    return true;
  });
});
