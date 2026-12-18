#!/usr/bin/env node
// Ask's documents_live lines -> hillclimb rows, one per answer.
//
// Reads what the live test prints, one JSON line per answer, and the committed records of it
// (ontology repo, crates/ask/tests):
//   documents_live.rs:1929  {load, question, repeat, ended, graded, steps, document_calls, calls,
//                           most_searches_in_a_step, several_texts, read_whole, usd, searches, answer}
//   documents_live.rs:1784  graded: {right_first, right_looser, right, recommended, covered,
//                           kept: {<what>: "kept" | "lost" | "unsaid"}, passes}
//   documents_live.rs:1777  the model, claude-sonnet-5-5 as the request names it
//   recorded/documents/{before,merged}.jsonl  an older grader's lines: right, coverage_said,
//                           hedge_kept and recommended at the top, no `graded`
//   recorded/documents/after.jsonl, recorded/gate/*.jsonl  lines with `graded`
//
// A line with `graded` is graded by it. An older line keeps its own grader's words under
// old_* names, tagged "old-grader", since they don't measure what `graded` does; to grade it
// as a new one, run the tally test (documents_live.rs:2019), which prints totals only.
// Lines that aren't an answer (cargo's own output, a tally line) are skipped and counted.
//
// An answer that `failed` carries its Failure's name (Debug) as its answer: a refusal, an
// unreadable answer or none (ModelRefused, ModelMalformed, NoAnswer) is graded, ModelTruncated
// graded as "truncated", anything else a harness error. The line keeps no question text, token
// counts, time or transcript, so the prompt is "<load>/<question>" and the trace is the answer.

import process from "node:process";
import { parseArgs, readJsonLines, writeVariant } from "./lib.mjs";

const USAGE = `usage: node documents-live.mjs <lines.jsonl> --out <variant dir> [--reps-from <lines.jsonl>,...] [--force]

  <lines.jsonl>   what the live test printed (\`... documents_live -- --ignored --nocapture\`), or a
                  committed record under crates/ask/tests/recorded/
  --reps-from     more lines of the same loads and questions: their answers add reps
  --force         replace the variant's rows`;

const MODEL_FAILURES = new Set([
  "ModelRefused",
  "ModelMalformed",
  "NoAnswer",
  "ModelTruncated",
]);
const ENDINGS = new Set([
  "answered",
  "cannot_answer",
  "budget_exhausted",
  "failed",
]);
const bit = (b) => (b ? 1 : 0);

/** A new grader's grades, passes first: it is the test's own verdict. */
function gradeOf(g) {
  const kept = Object.entries(g.kept ?? {});
  const grade = {
    passes: bit(g.passes),
    right: bit(g.right),
    right_looser: bit(g.right_looser),
    right_first: bit(g.right_first),
    covered: bit(g.covered),
    kept_all: bit(kept.every(([, how]) => how !== "lost")),
  };
  for (const [what, how] of kept)
    if (how !== "unsaid") grade[`kept.${what}`] = bit(how === "kept");
  return grade;
}

function itemOf(line, path) {
  const id = `${line.load}.${line.question}`;
  const base = {
    id,
    prompt: `${line.load}/${line.question}`,
    tags: [line.question, line.load],
    meta: {
      source: path,
      repeat: line.repeat,
      ended: line.ended,
      steps: line.steps,
      document_calls: line.document_calls,
      most_searches_in_a_step: line.most_searches_in_a_step,
      several_texts: line.several_texts,
      ...(Number.isFinite(line.usd) ? { harness_usd: line.usd } : {}),
      ...((line.graded?.recommended ?? line.recommended)
        ? { recommended: line.graded?.recommended ?? line.recommended }
        : {}),
    },
  };
  const failure =
    line.ended === "failed" ? String(line.answer ?? "") : undefined;
  if (failure !== undefined && !MODEL_FAILURES.has(failure))
    return {
      ...base,
      error: `failed: ${failure}`,
      failure_class: failure || "failed",
    };
  const old = !line.graded;
  const grade = old
    ? {
        old_right: bit(line.right),
        old_coverage_said: bit(line.coverage_said),
        old_hedge_kept: bit(line.hedge_kept),
      }
    : gradeOf(line.graded);
  return {
    ...base,
    tags: old ? [...base.tags, "old-grader"] : base.tags,
    grade,
    status: failure === "ModelTruncated" ? "truncated" : "ok",
    model: "claude-sonnet-5-5",
    tool_calls: Object.values(line.calls ?? {}).reduce(
      (a, n) => a + (Number.isFinite(n) ? n : 0),
      0,
    ),
    trace: [
      { role: "user", content: base.prompt },
      { role: "assistant", content: String(line.answer ?? "") },
    ],
  };
}

const { inputs, out, force } = parseArgs(process.argv.slice(2), {
  usage: USAGE,
});
const skipped = [];
const items = [];
for (const path of inputs) {
  const { objects, skipped: bad } = readJsonLines(path);
  let other = 0;
  for (const { value: line } of objects) {
    const answer =
      typeof line.load === "string" &&
      typeof line.question === "string" &&
      ENDINGS.has(line.ended);
    if (!answer) {
      other++;
      continue;
    }
    if (!line.graded && typeof line.right !== "boolean") {
      skipped.push(
        `${path}: ${line.load}.${line.question} repeat ${line.repeat} has no grade at all`,
      );
      continue;
    }
    items.push(itemOf(line, path));
  }
  if (bad.length)
    skipped.push(`${path}: ${bad.length} line(s) not JSON objects`);
  if (other)
    skipped.push(
      `${path}: ${other} JSON line(s) not an answer (tallies, other output)`,
    );
}
writeVariant({
  out,
  force,
  adapter: "documents-live",
  sources: inputs,
  items,
  skipped,
  gaps: [
    "usage and latency_s (a line has usd and steps only)",
    "the question's text (it is the test's: crates/ask/tests/documents_live.rs and held_out_gate.rs)",
    "the transcript beyond the answer (searches are in the line, not the trace)",
  ],
  summary: {
    description: `Ask documents_live, ${inputs.length} file(s)`,
    model: "claude-sonnet-5-5",
    suspicious: items.some((i) => i.tags?.includes("old-grader"))
      ? "some lines are an older grader's (old_* metrics)"
      : undefined,
  },
});
