"use strict";

// The Foundry HTTP API (contract/foundry-integration.openapi.json) and the
// partner OAuth server live on the Helix MCP's host. FOUNDRY_API_URL points the
// app at another stamp (https://mcp.dev.helix-db.com) or a test server.
const DEFAULT_API_URL = "https://mcp.helix-db.com";

// The OAuth endpoints answer in OAuth's own words (RFC 6749 5.2), which the
// authentication module reads itself: no bearer goes to them, and the API's
// error handling leaves their answers alone.
const OAUTH_PATH = "/apps/oauth/";

const apiUrl = (path) =>
  `${(process.env.FOUNDRY_API_URL || DEFAULT_API_URL).replace(/\/+$/, "")}${path}`;

const isOAuth = (url) => new URL(url).pathname.startsWith(OAUTH_PATH);

/** beforeRequest: the connection's bearer on every API call. */
const includeBearer = (request, _z, bundle) => {
  request.headers = request.headers || {};
  request.headers.Accept = "application/json";
  const token = bundle.authData && bundle.authData.access_token;
  if (token && !isOAuth(request.url)) {
    request.headers.Authorization = `Bearer ${token}`;
  }
  return request;
};

/** The API's {error: {code, message, request_id}}, whatever the body holds. */
const errorOf = (response) => {
  let body = response.data;
  if (body === undefined) {
    try {
      body = JSON.parse(response.content);
    } catch {
      body = undefined;
    }
  }
  const error = (body && body.error) || {};
  return {
    code:
      typeof error.code === "string" ? error.code : `http_${response.status}`,
    message:
      typeof error.message === "string" && error.message !== ""
        ? error.message
        : `Helix Foundry answered ${response.status}`,
    requestId: typeof error.request_id === "string" ? error.request_id : "",
  };
};

/**
 * afterResponse: a refusal as a Zapier error. Zapier itself turns a 401 into a
 * token refresh and a 429 into a retry (ThrottledError) before this runs.
 */
const handleErrors = (response, z) => {
  if (response.status < 400 || isOAuth(response.request.url)) {
    return response;
  }
  const { code, message, requestId } = errorOf(response);
  if (response.status === 403 && code === "insufficient_scope") {
    throw new z.errors.Error(
      "This connection wasn't given the permission this step needs. Reconnect Helix Foundry and approve everything it asks for.",
      code,
      403,
    );
  }
  // A read that found Foundry unavailable is retried. A write isn't: its
  // answer may have been lost after it was taken, and Zapier's replay of the
  // step would send it again under a new key.
  if (response.status === 503 && response.request.method === "GET") {
    throw new z.errors.ThrottledError(message, 30);
  }
  const suffix = requestId ? ` (request ${requestId})` : "";
  throw new z.errors.Error(`${message}${suffix}`, code, response.status);
};

module.exports = {
  DEFAULT_API_URL,
  apiUrl,
  includeBearer,
  handleErrors,
  errorOf,
};
