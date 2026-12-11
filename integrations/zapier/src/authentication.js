"use strict";

const { apiUrl } = require("./api");

// Every scope a Helix partner app may hold: read the ontologies, ask them
// questions, and send data to API sources. The workspace owner or admin who
// connects Zapier approves them, and the sources Zapier reads and writes.
const SCOPES = "foundry.read foundry.ask foundry.write";

/**
 * One call to the token endpoint. Helix's partner apps are confidential
 * clients that authenticate with HTTP Basic (client_secret_basic), each part
 * form-encoded first (RFC 6749 2.3.1).
 */
const tokenRequest = async (z, form, refreshing) => {
  const id = encodeURIComponent(process.env.CLIENT_ID || "");
  const secret = encodeURIComponent(process.env.CLIENT_SECRET || "");
  const response = await z.request({
    url: apiUrl("/apps/oauth/token"),
    method: "POST",
    headers: {
      "Content-Type": "application/x-www-form-urlencoded",
      Authorization: `Basic ${Buffer.from(`${id}:${secret}`).toString("base64")}`,
    },
    body: new URLSearchParams(form).toString(),
    skipThrowForStatus: true,
  });
  const body = response.data || {};
  if (response.status !== 200) {
    const description =
      body.error_description || body.error || `status ${response.status}`;
    // A refresh token that was revoked, expired or already used can't be
    // refreshed again: the user reconnects.
    if (refreshing && body.error === "invalid_grant") {
      throw new z.errors.ExpiredAuthError(
        `Helix Foundry ended this connection (${description}). Reconnect it.`,
      );
    }
    throw new z.errors.Error(
      `Helix Foundry refused the sign-in: ${description}`,
      body.error || "oauth_error",
      response.status,
    );
  }
  // Each refresh rotates the refresh token: Zapier keeps the new one.
  return {
    access_token: body.access_token,
    refresh_token: body.refresh_token,
    scope: body.scope,
    workspace_id: body.workspace_id,
  };
};

const getAccessToken = (z, bundle) =>
  tokenRequest(
    z,
    {
      grant_type: "authorization_code",
      code: bundle.inputData.code,
      redirect_uri: bundle.inputData.redirect_uri,
      code_verifier: bundle.inputData.code_verifier,
    },
    false,
  );

const refreshAccessToken = (z, bundle) =>
  tokenRequest(
    z,
    {
      grant_type: "refresh_token",
      refresh_token: bundle.authData.refresh_token,
    },
    true,
  );

/**
 * The test: the workspace's ontologies this connection may read, or, for a
 * connection approved only to send data, the API sources it may send to.
 */
const test = async (z, bundle) => {
  const scopes = String(bundle.authData.scope || SCOPES).split(" ");
  const reads =
    scopes.includes("foundry.read") || scopes.includes("foundry.ask");
  const response = await z.request({
    url: apiUrl(reads ? "/v1/ontologies" : "/v1/sources"),
  });
  return response.data;
};

const connectionLabel = (_z, bundle) => {
  const ontologies = (bundle.inputData && bundle.inputData.ontologies) || [];
  const workspace =
    bundle.authData.workspace_id ||
    (ontologies[0] && ontologies[0].workspace_id);
  return workspace ? `Workspace ${workspace}` : "Helix Foundry";
};

module.exports = {
  type: "oauth2",
  test,
  connectionLabel,
  oauth2Config: {
    authorizeUrl: {
      url: apiUrl("/apps/oauth/authorize"),
      params: {
        client_id: "{{process.env.CLIENT_ID}}",
        state: "{{bundle.inputData.state}}",
        redirect_uri: "{{bundle.inputData.redirect_uri}}",
        response_type: "code",
      },
    },
    getAccessToken,
    refreshAccessToken,
    scope: SCOPES,
    autoRefresh: true,
    enablePkce: true,
  },
  fields: [],
};
