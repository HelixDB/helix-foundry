#!/usr/bin/env node
// Founder's voice eval (VOICE_EVAL_OUT) -> hillclimb rows, one per reply.
//
// Reads what the eval writes (helix-foundry backend/agent/voice_eval_test.go, build tag
// voiceeval):
//   :217  voiceResult {scenario, run, reply, words, failed: [check], judge?, error?}, one a line
//   :202  the code checks: empty, markdown, opens_negative, filler, ai_words, dash, emoji,
//         narrates, ids, too_long, forbidden; :354 "tone", the judge's, with its why in `judge`
//   :238  VOICE_EVAL_MODEL, claude-sonnet-5-5 unless set; :248 the judge, claude-haiku-5-5
//   :352  a judge that failed three times leaves `error: "judge: ..."`; a model call that
//         failed leaves `error` and no reply (:313)
//
// A reply is good when it fails no check, as the eval counts it. A row with `error` is a harness
// error (class "judge" or "model"), as voiceReport leaves it out. `ok.tone`'s explanation is the
// judge's why, so the report reads that metric as a judge's. The file keeps no scenario message,
// tool steps, usage or time: the prompt is the scenario's name and the trace is the reply.

import process from "node:process";
import { parseArgs, readJsonLines, writeVariant } from "./lib.mjs";

const USAGE = `usage: node voice-eval.mjs <voice.jsonl> --out <variant dir> [--model <name>] [--reps-from <voice.jsonl>,...] [--force]

  <voice.jsonl>   the file VOICE_EVAL_OUT named
  --model         the VOICE_EVAL_MODEL the run used (default claude-sonnet-5-5, the eval's own)
  --reps-from     more runs of the same scenarios: their replies add reps
  --force         replace the variant's rows`;

const CHECKS = [
  "empty",
  "markdown",
  "opens_negative",
  "filler",
  "ai_words",
  "dash",
  "emoji",
  "narrates",
  "ids",
  "too_long",
  "forbidden",
  "tone",
];

const { inputs, out, force, values } = parseArgs(process.argv.slice(2), {
  usage: USAGE,
  flags: { model: "string" },
});
const model = values.model ?? "claude-sonnet-5-5";
const skipped = [];
const items = [];
for (const path of inputs) {
  const { objects, skipped: bad } = readJsonLines(path);
  if (bad.length)
    skipped.push(`${path}: ${bad.length} line(s) not JSON objects`);
  for (const { line, value: r } of objects) {
    if (typeof r.scenario !== "string" || !Number.isInteger(r.run)) {
      skipped.push(`${path}:${line}: no scenario and run`);
      continue;
    }
    const failed = Array.isArray(r.failed) ? r.failed : [];
    const unknown = failed.filter((c) => !CHECKS.includes(c));
    if (unknown.length)
      skipped.push(
        `${path}:${line}: checks ${unknown.join(", ")} aren't the eval's: counted in good only`,
      );
    const base = {
      id: r.scenario,
      prompt: r.scenario,
      tags: [r.scenario],
      model,
      meta: {
        run: r.run,
        words: r.words,
        model_source: values.model ? "--model" : "the eval's default",
      },
    };
    if (r.error) {
      items.push({
        ...base,
        error: r.error,
        failure_class: r.error.startsWith("judge: ") ? "judge" : "model",
      });
      continue;
    }
    const grade = { good: failed.length === 0 ? 1 : 0 };
    for (const c of CHECKS) grade[`ok.${c}`] = failed.includes(c) ? 0 : 1;
    items.push({
      ...base,
      grade,
      judge_model: "claude-haiku-5-5",
      explanation: r.judge ? { "ok.tone": r.judge } : undefined,
      trace: [
        { role: "user", content: `scenario ${r.scenario}` },
        { role: "assistant", content: String(r.reply ?? "") },
      ],
    });
  }
}
writeVariant({
  out,
  force,
  adapter: "voice-eval",
  sources: inputs,
  items,
  skipped,
  gaps: [
    "usage, latency_s and tool_calls (the file has none)",
    "the scenario's message and steps (they are in voice_eval_test.go's voiceScenarios)",
  ],
  summary: {
    description: `Founder voice eval, ${inputs.length} file(s)`,
    model,
  },
});
