"use strict";

const { App } = require("./setup");
const { test } = require("node:test");
const assert = require("node:assert/strict");
// What `zapier validate` checks without Zapier's servers: the compiled app against the schema.
const schemaTools = require("zapier-platform-core/src/tools/schema");

test("the app is a valid Zapier app definition", () => {
  assert.deepEqual(schemaTools.validateApp(schemaTools.compileApp(App)), []);
});

test("every trigger, action and search is keyed by its own key", () => {
  for (const group of [App.triggers, App.creates, App.searches]) {
    for (const [key, definition] of Object.entries(group)) {
      assert.equal(definition.key, key);
    }
  }
  assert.deepEqual(Object.keys(App.creates), ["ask_question", "send_data"]);
});
