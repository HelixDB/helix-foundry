"use strict";

const { apiUrl } = require("../api");
const { ontologyField } = require("../fields");
const {
  questionOut,
  questionSample,
  questionOutputFields,
} = require("../questions");

// Lists come without results, so each finished question is read once more for
// its answer: only the newest few, which is every one that can finish between
// two polls (Ask takes at most 30 questions an hour).
const MAX_QUESTIONS = 10;

const perform = async (z, bundle) => {
  const ontology = encodeURIComponent(bundle.inputData.ontology_id);
  const listed = await z.request({
    url: apiUrl(`/v1/ontologies/${ontology}/questions`),
  });
  // Zapier may hand a boolean field over as text.
  const wanted = /^(true|yes|1)$/i.test(
    String(bundle.inputData.include_unanswered),
  )
    ? (q) => q.done
    : (q) => q.done && q.status === "answered";
  const finished = listed.data.questions.filter(wanted).slice(0, MAX_QUESTIONS);
  const read = await Promise.all(
    finished.map((q) =>
      z.request({
        url: apiUrl(
          `/v1/ontologies/${ontology}/questions/${encodeURIComponent(q.id)}`,
        ),
      }),
    ),
  );
  return read.map((response) =>
    questionOut(response.data, bundle.inputData.ontology_id),
  );
};

module.exports = {
  key: "new_answered_question",
  noun: "Question",
  display: {
    label: "New Answered Question",
    description:
      "Triggers when a question this connection asked of an ontology is answered (use the Ask a Question action to ask one).",
  },
  operation: {
    inputFields: [
      ontologyField,
      {
        key: "include_unanswered",
        label: "Include Questions It Couldn't Answer?",
        type: "boolean",
        default: "false",
        helpText:
          "Also trigger when a question ends without an answer: the data couldn't answer it, it failed, or it was cancelled.",
      },
    ],
    perform,
    sample: questionSample,
    outputFields: questionOutputFields,
  },
};
