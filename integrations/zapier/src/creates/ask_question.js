"use strict";

const { randomUUID } = require("crypto");
const { apiUrl } = require("../api");
const clock = require("../clock");
const { ontologyField } = require("../fields");
const {
  questionOut,
  questionSample,
  questionOutputFields,
} = require("../questions");

// A Zapier action has 30 seconds. The API waits up to 25 seconds on each call
// for the answer, so a question still running after the ask is read again only
// while a whole wait still fits; otherwise the step returns it pending, and the
// New Answered Question trigger picks up its answer.
const ACTION_BUDGET_MS = 28000;
const SERVER_WAIT_MS = 25000;

const perform = async (z, bundle) => {
  const started = clock.now();
  const ontology = encodeURIComponent(bundle.inputData.ontology_id);
  let response = await z.request({
    url: apiUrl(`/v1/ontologies/${ontology}/ask`),
    method: "POST",
    // A new key for each run: asking the same words again in a later run is
    // a new question, with a new answer. A 503 here is not replayed
    // (api.js), so an ask taken before its answer was lost isn't asked twice.
    headers: {
      "Idempotency-Key": randomUUID(),
      "Content-Type": "application/json",
    },
    body: {
      question: bundle.inputData.question,
      ...(bundle.inputData.valid_at
        ? { valid_at: bundle.inputData.valid_at }
        : {}),
    },
  });
  let location = response.headers.get("location");
  const pause = () => 1000 * (Number(response.headers.get("retry-after")) || 1);
  // Another read only while its pause and a whole wait still fit.
  while (
    response.status === 202 &&
    location &&
    clock.now() - started + pause() + SERVER_WAIT_MS <= ACTION_BUDGET_MS
  ) {
    await clock.sleep(pause());
    response = await z.request({ url: apiUrl(location) });
    location = response.headers.get("location") || location;
  }
  return questionOut(response.data, bundle.inputData.ontology_id);
};

module.exports = {
  key: "ask_question",
  noun: "Question",
  display: {
    label: "Ask a Question",
    description:
      "Asks an ontology a question in plain English and returns its answer, or the question still running when the answer takes longer than the step may wait.",
  },
  operation: {
    inputFields: [
      ontologyField,
      {
        key: "question",
        label: "Question",
        required: true,
        type: "text",
        helpText:
          "Up to 4,000 characters, answered from the ontology's current load.",
      },
      {
        key: "valid_at",
        label: "Answer As Of",
        type: "string",
        helpText:
          "Optional. A day, YYYY-MM-DD, not after today: the answer reads the data as it was then.",
      },
    ],
    perform,
    sample: questionSample,
    outputFields: questionOutputFields,
  },
};
