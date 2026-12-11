"use strict";

// Every test file requires this first: the app reads its environment when it
// loads, and no test reaches the network.
process.env.FOUNDRY_API_URL = "https://foundry.test/";
process.env.CLIENT_ID = "app id";
process.env.CLIENT_SECRET = "s3cret:+";

// nock 15 is an ES module.
const nock = require("nock").default;
const zapier = require("zapier-platform-core");
const App = require("../index");

nock.disableNetConnect();

const API = "https://foundry.test";
const appTester = zapier.createAppTester(App);
const authData = {
  access_token: "hlxpt_access",
  refresh_token: "hlxpr_refresh",
  workspace_id: "ws_1",
};
const bundle = (inputData = {}, extra = {}) => ({
  authData,
  inputData,
  ...extra,
});

module.exports = { API, App, appTester, authData, bundle, nock };
