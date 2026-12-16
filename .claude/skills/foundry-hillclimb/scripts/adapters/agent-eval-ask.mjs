#!/usr/bin/env node
// agent-eval ask's results.json -> hillclimb rows, one per question.
//
// Reads what the engine writes (ontology repo, crates/eval):
//   src/ask/mod.rs:101    Report {fixture, model, limits, style?, as_of, store, load, summary, questions}
//   src/ask/mod.rs:500    written as <out>/results.json
//   src/ask/score.rs:117  Scored: the Question flattened (id, question, set), expected, ended,
//                         as_expected, steps, reads, usd, wall_secs, refused, model_error,
//                         not_recorded, cq, result, events
//   src/score.rs:115      Ratio, serialized {value, num, den}; den 0 reads as 1
//   crates/ask/src/contract.rs:616,630,695  AskResult: status, reason (Failure), usage
//   crates/ask/src/contract.rs:522          AskEvent: started, tool_call, tool_result, finished
//
// A failure of the provider, the store or the load (Failure's model_failed, model_auth,
// model_permission, model_not_found, model_rate_limited, model_quota, model_unsupported,
// model_timeout, model_changed, model_private_host, load_unknown, load_mismatch, store_failed)
// and a step missing from a replay's tape (not_recorded) are harness errors. A refusal, an
// unreadable answer and no answer (model_refused, model_malformed, no_answer) are the model's
// and graded; model_truncated is graded with status "truncated", which the report keeps out of
// its means and counts.
//
// The memory store (`store: "memory"`) points Helix at http://127.0.0.1:9 (src/ask/mod.rs:391),
// so every helix_query read fails there; and every competency question is given to the agent as
// a draft item `cq.<id>` (src/ask/mod.rs:356), so a cq row is tagged "cq-contaminated".

import process from "node:process";
import {
  parseArgs,
  readJson,
  ratioValue,
  usageOf,
  writeVariant,
} from "./lib.mjs";

const USAGE = `usage: node agent-eval-ask.mjs <results.json> --out <variant dir> [--reps-from <results.json>,...] [--force]

  <results.json>   what \`agent-eval ask --out DIR\` wrote to DIR/results.json
  --reps-from      more runs of the same questions: their rows add reps
  --force          replace the variant's rows`;

/** Failures that say nothing of the model under test. */
const HARNESS = new Set([
  "model_failed",
  "model_auth",
  "model_permission",
  "model_not_found",
  "model_rate_limited",
  "model_quota",
  "model_unsupported",
  "model_timeout",
  "model_changed",
  "model_private_host",
  "load_unknown",
  "load_mismatch",
  "store_failed",
]);

const ENDINGS = ["answered", "cannot_answer", "budget_exhausted", "failed"];

/** The turns of a question's events, as the report links them. */
function traceOf(q) {
  const turns = [{ role: "user", content: q.question }];
  for (const e of q.events ?? []) {
    if (e.event === "tool_call")
      turns.push({
        role: "tool_call",
        name: e.tool,
        content: JSON.stringify(e.input, null, 2),
      });
    else if (e.event === "tool_result")
      turns.push({
        role: "tool_result",
        content: e.error ? `error: ${e.error}` : (e.summary ?? ""),
      });
  }
  const r = q.result ?? {};
  const text =
    r.status === "answered"
      ? (r.answer?.blocks ?? [])
          .map((b) => b.para ?? (b.list ?? []).map((l) => `- ${l}`).join("\n"))
          .join("\n\n")
      : r.status === "cannot_answer"
        ? `cannot_answer: ${r.reason}\ngap: ${r.gap}`
        : `${r.status}${r.reason ? `: ${r.reason}` : ""}`;
  turns.push({ role: "assistant", content: text });
  return turns;
}

/** One question's item: an error for the harness's failures, else its grades. */
function itemOf(q, report) {
  const started = (q.events ?? []).find((e) => e.event === "started");
  const domain =
    typeof report.fixture?.domain === "string" ? [report.fixture.domain] : [];
  const tags = [
    q.set,
    ...domain,
    ...(q.set === "cq" ? ["cq-contaminated"] : []),
  ];
  const base = {
    id: q.id,
    prompt: q.question,
    tags,
    model: started?.model ?? report.model,
    usage: usageOf(q.result?.usage),
    meta: {
      expected: q.expected,
      ended: q.ended,
      steps: q.steps,
      reads: q.reads,
      harness_usd: q.usd,
      ...(q.result?.reason && typeof q.result.reason === "string"
        ? { reason: q.result.reason }
        : {}),
      ...(q.model_error ? { model_error: q.model_error } : {}),
    },
  };
  if (q.not_recorded)
    return {
      ...base,
      error: "a step wasn't on the replay's tape",
      failure_class: "not_recorded",
    };
  const reason = q.ended === "failed" ? q.result?.reason : undefined;
  if (HARNESS.has(reason))
    return { ...base, error: q.model_error || reason, failure_class: reason };
  const grade = { outcome_ok: q.as_expected ? 1 : 0 };
  for (const e of ENDINGS) grade[e] = q.ended === e ? 1 : 0;
  if (q.cq) {
    grade.cq_recall = ratioValue(q.cq.recall);
    grade.cq_named = ratioValue(q.cq.named);
    // A precision over no cited entity is no measure, so it is left out (as the summary does).
    if (q.cq.precision?.den > 0)
      grade.cq_precision = ratioValue(q.cq.precision);
  }
  grade.refused_endings =
    (q.refused?.answer ?? 0) + (q.refused?.cannot_answer ?? 0);
  return {
    ...base,
    grade,
    status: reason === "model_truncated" ? "truncated" : "ok",
    latency_s: q.wall_secs,
    tool_calls: (q.events ?? []).filter((e) => e.event === "tool_call").length,
    trace: traceOf(q),
  };
}

const { inputs, out, force } = parseArgs(process.argv.slice(2), {
  usage: USAGE,
});
const skipped = [];
const items = [];
const reports = inputs.map((path) => {
  const report = readJson(path);
  if (!Array.isArray(report?.questions)) {
    process.stderr.write(
      `${path} has no questions: not an agent-eval ask results.json\n`,
    );
    process.exit(1);
  }
  report.questions.forEach((q, i) => {
    if (
      typeof q?.id !== "string" ||
      typeof q.question !== "string" ||
      !ENDINGS.includes(q.ended)
    ) {
      skipped.push(`${path}: question ${i} isn't a scored question`);
      return;
    }
    items.push(itemOf(q, report));
  });
  return report;
});
const models = [...new Set(reports.map((r) => r.model))];
const warnings = [
  ...(items.some((i) => i.tags.includes("cq-contaminated"))
    ? [
        "the competency questions were draft items the agent could read (cq-contaminated)",
      ]
    : []),
  ...(reports.some((r) => r.store === "memory")
    ? ['store "memory": every helix_query read failed']
    : []),
];
writeVariant({
  out,
  force,
  adapter: "agent-eval-ask",
  sources: inputs,
  items,
  skipped,
  gaps: [
    "retries (Ask's own retries aren't in the report)",
    "the trace's tool outputs (only their summaries)",
  ],
  summary: {
    description: `agent-eval ask on load ${reports.map((r) => r.load).join(", ")}`,
    model: models.length === 1 ? models[0] : undefined,
    suspicious: warnings.length ? warnings.join("; ") : undefined,
  },
});
