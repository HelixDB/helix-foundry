"use strict";

const { App } = require("./setup");
const { test } = require("node:test");
const assert = require("node:assert/strict");
const contract = require("../../../contract/foundry-integration.openapi.json");

// Every route the app calls, as the contract writes it.
const ROUTES = [
  ["get", "/v1/ontologies"],
  ["get", "/v1/ontologies/{ontologyId}"],
  ["get", "/v1/ontologies/{ontologyId}/schema"],
  ["post", "/v1/ontologies/{ontologyId}/reads"],
  ["get", "/v1/ontologies/{ontologyId}/documents"],
  ["post", "/v1/ontologies/{ontologyId}/ask"],
  ["get", "/v1/ontologies/{ontologyId}/questions"],
  ["get", "/v1/ontologies/{ontologyId}/questions/{questionId}"],
  ["get", "/v1/sources"],
  ["post", "/v1/sources/{sourceId}/pieces"],
];

test("every route the app calls is in the contract", () => {
  for (const [method, path] of ROUTES) {
    assert.ok(
      contract.paths[path] && contract.paths[path][method],
      `${method.toUpperCase()} ${path}`,
    );
  }
});

test("the app's OAuth endpoints and scopes are the contract's", () => {
  const flow =
    contract.components.securitySchemes.partnerOAuth.flows.authorizationCode;
  assert.equal(
    new URL(flow.authorizationUrl).pathname,
    new URL(App.authentication.oauth2Config.authorizeUrl.url).pathname,
  );
  assert.equal(new URL(flow.tokenUrl).pathname, "/apps/oauth/token");
  for (const scope of App.authentication.oauth2Config.scope.split(" ")) {
    assert.ok(Object.hasOwn(flow.scopes, scope), scope);
  }
});
