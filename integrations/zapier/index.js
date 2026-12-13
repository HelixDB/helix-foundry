"use strict";

const zapier = require("zapier-platform-core");
const authentication = require("./src/authentication");
const { includeBearer, handleErrors } = require("./src/api");
const ontologies = require("./src/triggers/ontologies");
const sources = require("./src/triggers/sources");
const entityTypes = require("./src/triggers/entity_types");
const newAnsweredQuestion = require("./src/triggers/new_answered_question");
const newDocument = require("./src/triggers/new_document");
const newReadyLoad = require("./src/triggers/new_ready_load");
const askQuestion = require("./src/creates/ask_question");
const sendData = require("./src/creates/send_data");
const findEntity = require("./src/searches/find_entity");

const keyed = (...definitions) =>
  Object.fromEntries(definitions.map((d) => [d.key, d]));

module.exports = {
  version: require("./package.json").version,
  platformVersion: zapier.version,
  authentication,
  beforeRequest: [includeBearer],
  afterResponse: [handleErrors],
  triggers: keyed(
    ontologies,
    sources,
    entityTypes,
    newAnsweredQuestion,
    newDocument,
    newReadyLoad,
  ),
  creates: keyed(askQuestion, sendData),
  searches: keyed(findEntity),
};
