"use strict";

const { apiUrl } = require("../api");
const clock = require("../clock");
const { ontologyField } = require("../fields");
const {
  questionOut,
  questionSample,
  questionOutputFields,
} = require("../questions");

// Lists come without results, so each finished question of the list's first
// page, its newest 50, is read once more for its answer. Zapier drops those
// it was given before, and a workspace that asks as fast as Foundry lets it
// can't finish more than a page between two polls. Foundry refuses a
// connection's requests past 10 a second, so they go READS_A_SECOND at a time.
const READS_A_SECOND = 8;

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
  const finished = listed.data.questions.filter(wanted);
  const read = [];
  for (let i = 0; i < finished.length; i += READS_A_SECOND) {
    if (i > 0) await clock.sleep(1000);
    read.push(
      ...(await Promise.all(
        finished.slice(i, i + READS_A_SECOND).map((q) =>
          z.request({
            url: apiUrl(
              `/v1/ontologies/${ontology}/questions/${encodeURIComponent(q.id)}`,
            ),
          }),
        ),
      )),
    );
  }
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
