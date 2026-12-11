"use strict";

const { API, App, appTester, authData, bundle, nock } = require("./setup");
const { test, afterEach } = require("node:test");
const assert = require("node:assert/strict");

afterEach(() => nock.cleanAll());

const auth = App.authentication;
// "app id" and "s3cret:+", each form-encoded, then Basic.
const BASIC = `Basic ${Buffer.from("app%20id:s3cret%3A%2B").toString("base64")}`;
const tokens = {
  access_token: "hlxpt_new",
  refresh_token: "hlxpr_new",
  token_type: "Bearer",
  expires_in: 3600,
  scope: "foundry.read foundry.ask foundry.write",
  workspace_id: "ws_1",
};
const kept = {
  access_token: "hlxpt_new",
  refresh_token: "hlxpr_new",
  scope: "foundry.read foundry.ask foundry.write",
  workspace_id: "ws_1",
};

test("the OAuth config is Helix's partner OAuth with PKCE and every scope", () => {
  assert.equal(auth.type, "oauth2");
  assert.equal(
    auth.oauth2Config.authorizeUrl.url,
    `${API}/apps/oauth/authorize`,
  );
  assert.equal(auth.oauth2Config.authorizeUrl.params.response_type, "code");
  assert.equal(
    auth.oauth2Config.scope,
    "foundry.read foundry.ask foundry.write",
  );
  assert.equal(auth.oauth2Config.enablePkce, true);
  assert.equal(auth.oauth2Config.autoRefresh, true);
});

test("the code is exchanged with client_secret_basic and the PKCE verifier", async () => {
  nock(API, {
    reqheaders: {
      authorization: BASIC,
      "content-type": "application/x-www-form-urlencoded",
    },
  })
    .post("/apps/oauth/token", {
      grant_type: "authorization_code",
      code: "c0de",
      redirect_uri: "https://zapier.com/cb",
      code_verifier: "v3rifier",
    })
    .reply(200, tokens);
  const got = await appTester(auth.oauth2Config.getAccessToken, {
    authData: {},
    inputData: {
      code: "c0de",
      redirect_uri: "https://zapier.com/cb",
      code_verifier: "v3rifier",
    },
  });
  assert.deepEqual(got, kept);
});

test("a refused code says why", async () => {
  nock(API).post("/apps/oauth/token").reply(400, {
    error: "invalid_grant",
    error_description: "the grant is invalid",
  });
  await assert.rejects(
    appTester(auth.oauth2Config.getAccessToken, bundle({ code: "x" })),
    (err) => {
      assert.deepEqual(JSON.parse(err.message), {
        message: "Helix Foundry refused the sign-in: the grant is invalid",
        code: "invalid_grant",
        status: 400,
      });
      return true;
    },
  );
});

test("a token endpoint answer without a body says its status", async () => {
  nock(API).post("/apps/oauth/token").reply(500, "");
  await assert.rejects(
    appTester(auth.oauth2Config.getAccessToken, bundle({ code: "x" })),
    (err) => {
      assert.deepEqual(JSON.parse(err.message), {
        message: "Helix Foundry refused the sign-in: status 500",
        code: "oauth_error",
        status: 500,
      });
      return true;
    },
  );
});

test("a refresh rotates the refresh token", async () => {
  nock(API, { reqheaders: { authorization: BASIC } })
    .post("/apps/oauth/token", {
      grant_type: "refresh_token",
      refresh_token: authData.refresh_token,
    })
    .reply(200, tokens);
  assert.deepEqual(
    await appTester(auth.oauth2Config.refreshAccessToken, bundle()),
    kept,
  );
});

test("a refresh token that was revoked or used ends the connection", async () => {
  nock(API).post("/apps/oauth/token").reply(400, { error: "invalid_grant" });
  await assert.rejects(
    appTester(auth.oauth2Config.refreshAccessToken, bundle()),
    (err) => {
      assert.equal(err.name, "ExpiredAuthError");
      assert.match(err.message, /ended this connection \(invalid_grant\)/);
      return true;
    },
  );
});

test("any other refresh failure is an error to retry", async () => {
  nock(API).post("/apps/oauth/token").reply(400, {
    error: "invalid_scope",
    error_description: "scope taken away",
  });
  await assert.rejects(
    appTester(auth.oauth2Config.refreshAccessToken, bundle()),
    (err) => {
      assert.equal(JSON.parse(err.message).code, "invalid_scope");
      return true;
    },
  );
});

test("without a client id or secret the Basic header is empty", async () => {
  const { CLIENT_ID, CLIENT_SECRET } = process.env;
  delete process.env.CLIENT_ID;
  delete process.env.CLIENT_SECRET;
  try {
    nock(API, {
      reqheaders: {
        authorization: `Basic ${Buffer.from(":").toString("base64")}`,
      },
    })
      .post("/apps/oauth/token")
      .reply(401, { error: "invalid_client" });
    // Zapier reads a 401 as a stale token before the app sees it.
    await assert.rejects(
      appTester(auth.oauth2Config.refreshAccessToken, bundle()),
      (err) => err.name === "RefreshAuthError",
    );
  } finally {
    Object.assign(process.env, { CLIENT_ID, CLIENT_SECRET });
  }
});

test("the connection test lists the ontologies", async () => {
  nock(API)
    .get("/v1/ontologies")
    .reply(200, {
      content_trust: "untrusted_data",
      ontologies: [{ id: "o1", workspace_id: "ws_1" }],
    });
  const got = await appTester(auth.test, bundle());
  assert.equal(got.ontologies[0].id, "o1");
});

test("a connection approved only to send tests on its API sources", async () => {
  nock(API)
    .get("/v1/sources")
    .reply(200, { content_trust: "untrusted_data", sources: [] });
  const b = bundle();
  b.authData.scope = "foundry.write";
  const got = await appTester(auth.test, b);
  assert.deepEqual(got.sources, []);
});

test("a connection that may ask tests on its ontologies", async () => {
  nock(API)
    .get("/v1/ontologies")
    .reply(200, { content_trust: "untrusted_data", ontologies: [] });
  const b = bundle();
  b.authData.scope = "foundry.ask foundry.write";
  const got = await appTester(auth.test, b);
  assert.deepEqual(got.ontologies, []);
});

test("the connection is labelled by its workspace", () => {
  const label = (b) => auth.connectionLabel(null, b);
  assert.equal(
    label({ authData: { workspace_id: "ws_a" }, inputData: {} }),
    "Workspace ws_a",
  );
  assert.equal(
    label({
      authData: {},
      inputData: { ontologies: [{ workspace_id: "ws_b" }] },
    }),
    "Workspace ws_b",
  );
  assert.equal(
    label({ authData: {}, inputData: { ontologies: [] } }),
    "Helix Foundry",
  );
  assert.equal(label({ authData: {} }), "Helix Foundry");
});
