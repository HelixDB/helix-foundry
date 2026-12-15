"use strict";

// A question as Zaps use it: flat fields, the answer as plain text. The
// result is the ontology agent's AskResult (contract/ontology_agent/
// ask_result.json); everything in it came from the workspace's data.

/** The answer's blocks as text: paragraphs, and lists an item a line, without the [cN] citation markers. */
const answerText = (answer) =>
  ((answer && answer.blocks) || [])
    .map((block) =>
      Array.isArray(block.list)
        ? block.list.map((item) => `- ${item}`).join("\n")
        : String(block.para || ""),
    )
    .map((text) => text.replace(/ ?\[c\d+\]/g, ""))
    .join("\n\n");

const questionOut = (question, ontologyId) => {
  const result = question.result || {};
  return {
    id: question.id,
    ontology_id: ontologyId,
    question: question.question,
    status: question.status,
    done: question.done,
    answer: answerText(result.answer),
    cannot_answer_reason:
      result.status === "cannot_answer" ? result.reason || "" : "",
    gap: result.status === "cannot_answer" ? result.gap || "" : "",
    error: question.error || "",
    thread_id: question.thread_id,
    load_id: question.load_id,
    valid_at: question.valid_at || "",
    created_at: question.created_at,
    finished_at: question.finished_at || "",
    cost_usd: Number(question.usd_micros || 0) / 1e6,
  };
};

const questionSample = {
  id: "q_01JZ8M2K",
  ontology_id: "ont_01JZ7Q",
  question: "Which customers renew next month?",
  status: "answered",
  done: true,
  answer: "Globex and Initech renew in January.",
  cannot_answer_reason: "",
  gap: "",
  error: "",
  thread_id: "th_01JZ8M2K",
  load_id: "job_01JZ7R",
  valid_at: "",
  created_at: "2026-12-01T10:00:00Z",
  finished_at: "2026-12-01T10:00:20Z",
  cost_usd: 0.04,
};

const questionOutputFields = [
  { key: "id", label: "Question ID" },
  { key: "ontology_id", label: "Ontology ID" },
  { key: "question", label: "Question" },
  { key: "status", label: "Status" },
  { key: "done", label: "Done", type: "boolean" },
  { key: "answer", label: "Answer" },
  { key: "cannot_answer_reason", label: "Why It Couldn't Be Answered" },
  { key: "gap", label: "What the Data Would Need" },
  { key: "error", label: "Error" },
  { key: "thread_id", label: "Thread ID" },
  { key: "load_id", label: "Load ID" },
  { key: "created_at", label: "Asked At", type: "datetime" },
  { key: "finished_at", label: "Finished At", type: "datetime" },
  { key: "cost_usd", label: "Cost (USD)", type: "number" },
];

module.exports = {
  answerText,
  questionOut,
  questionSample,
  questionOutputFields,
};
