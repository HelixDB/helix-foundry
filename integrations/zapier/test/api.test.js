"use strict";

const { API, App, appTester, bundle, nock } = require("./setup");
const { test, afterEach } = require("node:test");
const assert = require("node:assert/strict");
const api = require("../src/api");

afterEach(() => nock.cleanAll());

const ontologies = App.triggers.ontologies.operation.perform;

test("apiUrl trims the configured URL's trailing slashes and defaults to production", () => {
  assert.equal(api.apiUrl("/v1/x"), "https://foundry.test/v1/x");
  const saved = process.env.FOUNDRY_API_URL;
  delete process.env.FOUNDRY_API_URL;
  try {
    assert.equal(api.apiUrl("/v1/x"), `${api.DEFAULT_API_URL}/v1/x`);
  } finally {
    process.env.FOUNDRY_API_URL = saved;
  }
});

test("includeBearer sends the connection's token, and none without one", async () => {
  nock(API, {
    reqheaders: {
      authorization: "Bearer hlxpt_access",
      accept: "application/json",
    },
  })
    .get("/v1/ontologies")
    .reply(200, { ontologies: [] });
  assert.deepEqual(await appTester(ontologies, bundle()), []);

  nock(API, { badheaders: ["authorization"] })
    .get("/v1/ontologies")
    .reply(200, { ontologies: [] });
  assert.deepEqual(
    await appTester(ontologies, { authData: {}, inputData: {} }),
    [],
  );
});

test("includeBearer makes headers when a request has none, and never sends the bearer to OAuth", () => {
  const request = api.includeBearer({ url: `${API}/apps/oauth/token` }, null, {
    authData: { access_token: "t" },
  });
  assert.deepEqual(request.headers, { Accept: "application/json" });
});

test("a refused scope asks the user to reconnect", async () => {
  nock(API)
    .get("/v1/ontologies")
    .reply(403, {
      error: {
        code: "insufficient_scope",
        message: "needs foundry.read",
        request_id: "r1",
      },
    });
  await assert.rejects(appTester(ontologies, bundle()), (err) => {
    const parsed = JSON.parse(err.message);
    assert.equal(parsed.code, "insufficient_scope");
    assert.equal(parsed.status, 403);
    assert.match(parsed.message, /Reconnect Helix Foundry/);
    return true;
  });
});

test("a 403 that isn't about scopes keeps the API's message", async () => {
  nock(API)
    .get("/v1/ontologies")
    .reply(403, {
      error: { code: "forbidden", message: "host refused", request_id: "r2" },
    });
  await assert.rejects(
    appTester(ontologies, bundle()),
    /host refused \(request r2\)/,
  );
});

test("an unavailable backend is retried later", async () => {
  nock(API)
    .get("/v1/ontologies")
    .reply(503, {
      error: {
        code: "backend_unavailable",
        message: "try again",
        request_id: "r",
      },
    });
  await assert.rejects(appTester(ontologies, bundle()), (err) => {
    assert.equal(err.name, "ThrottledError");
    assert.deepEqual(JSON.parse(err.message), {
      message: "try again",
      delay: 30,
    });
    return true;
  });
});

test("a refusal says the API's message, code and request id", async () => {
  nock(API)
    .get("/v1/ontologies")
    .reply(404, {
      error: {
        code: "not_found",
        message: "no such ontology",
        request_id: "req_9",
      },
    });
  await assert.rejects(appTester(ontologies, bundle()), (err) => {
    const parsed = JSON.parse(err.message);
    assert.deepEqual(parsed, {
      message: "no such ontology (request req_9)",
      code: "not_found",
      status: 404,
    });
    return true;
  });
});

test("a refusal without the API's error body still says its status", async () => {
  nock(API).get("/v1/ontologies").reply(500, "upstream broke");
  await assert.rejects(appTester(ontologies, bundle()), (err) => {
    assert.deepEqual(JSON.parse(err.message), {
      message: "Helix Foundry answered 500",
      code: "http_500",
      status: 500,
    });
    return true;
  });
});

test("Zapier refreshes the token on a 401", async () => {
  nock(API)
    .get("/v1/ontologies")
    .reply(401, {
      error: { code: "invalid_token", message: "expired", request_id: "r" },
    });
  await assert.rejects(
    appTester(ontologies, bundle()),
    (err) => err.name === "RefreshAuthError",
  );
});

test("Zapier retries a 429 after its Retry-After", async () => {
  nock(API)
    .get("/v1/ontologies")
    .reply(
      429,
      { error: { code: "rate_limited", message: "slow", request_id: "r" } },
      { "Retry-After": "7" },
    );
  await assert.rejects(appTester(ontologies, bundle()), (err) => {
    assert.equal(err.name, "ThrottledError");
    assert.equal(JSON.parse(err.message).delay, 7);
    return true;
  });
});

test("errorOf reads the body as text when it wasn't parsed, and ignores fields of the wrong type", () => {
  assert.deepEqual(
    api.errorOf({
      status: 400,
      content: JSON.stringify({
        error: { code: "bad", message: "no", request_id: "r" },
      }),
    }),
    { code: "bad", message: "no", requestId: "r" },
  );
  assert.deepEqual(api.errorOf({ status: 400, content: "not json" }), {
    code: "http_400",
    message: "Helix Foundry answered 400",
    requestId: "",
  });
  assert.deepEqual(
    api.errorOf({
      status: 418,
      data: { error: { code: 1, message: "", request_id: 2 } },
    }),
    {
      code: "http_418",
      message: "Helix Foundry answered 418",
      requestId: "",
    },
  );
  assert.deepEqual(api.errorOf({ status: 400, data: null }), {
    code: "http_400",
    message: "Helix Foundry answered 400",
    requestId: "",
  });
});
