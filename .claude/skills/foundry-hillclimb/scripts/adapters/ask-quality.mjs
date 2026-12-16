#!/usr/bin/env node
// agent-eval ask-quality's report (E3) -> hillclimb rows, one per question and sample.
//
// Reads what the engine prints (ontology repo, crates/eval):
//   src/bin/agent-eval.rs:3351  the Report, pretty JSON on stdout (save it: `> report.json`)
//   src/ask_quality.rs:2097     Report {answers: {<id>: [Scored; SAMPLES]}, usd, observations,
//                               judged?, recording?}
//   src/ask_quality.rs:182      SAMPLES = 3; a sample is its index in the array, from 0
//   src/ask_quality.rs:810      Scored {fared, cited: {supporting, checked, held}}
//   src/ask_quality.rs:778      Fared: "correct" | "abstain" | {"wrong": {"from_now"}} | "build"
//                               | "error" | {"stale": {"changed"}}
//   src/ask_quality.rs:2115     Judged {verdicts: {"<id>#<sample>": "correct"|"declines"|"wrong"|null}, ...}
//   src/ask_quality.rs:2141     Recording {spent, unrecorded: ["<id>#<sample>"]}
//   fixtures/temporal/<set>/gold/questions.json  {as_of, questions: [{id, text, class, mode, tag, split, ...}]}
//
// A sample is one rep of its question. A stale answer (a request the tapes don't hold) and one
// a recording left unrecorded are harness errors, not grades. "error" (Ask's budget_exhausted
// or failed, ModelFailed included: the report doesn't tell them apart) is graded, as `error`.
// The report holds no answer text, usage or time per answer, so rows have none of them and no
// trace. Without --questions, rows take their prompt from the id and their tags from its first
// two dot-separated parts (class, mode); with it, from the gold question.

import process from "node:process";
import { parseArgs, readJson, readText, writeVariant } from "./lib.mjs";

const USAGE = `usage: node ask-quality.mjs <report.json> --out <variant dir> [--questions <questions.json>] [--reps-from <report.json>,...] [--force]

  <report.json>   what \`agent-eval ask-quality\` printed on stdout
  --questions     the set's gold/questions.json, for each question's text, class, mode and split
  --reps-from     more reports of the same set: their samples add reps
  --force         replace the variant's rows`;

/** A report from stdout that may carry lines before its JSON. */
function readReport(path) {
  const text = readText(path);
  const start = text.search(/^\{/m);
  try {
    return JSON.parse(start > 0 ? text.slice(start) : text);
  } catch (e) {
    process.stderr.write(`${path} holds no ask-quality report: ${e.message}\n`);
    process.exit(1);
  }
}

/** The fared answer as one name and its detail. */
function faredOf(f) {
  if (typeof f === "string") return { name: f };
  if (f && typeof f === "object") {
    const [name] = Object.keys(f);
    return { name, detail: f[name] };
  }
  return { name: undefined };
}

const FARED = ["correct", "abstain", "wrong", "build", "error"];

const { inputs, out, force, values } = parseArgs(process.argv.slice(2), {
  usage: USAGE,
  flags: { questions: "string" },
});
const gold = values.questions
  ? new Map((readJson(values.questions).questions ?? []).map((q) => [q.id, q]))
  : undefined;
const items = [];
const skipped = [];
let usd = 0;
for (const path of inputs) {
  const report = readReport(path);
  if (!report?.answers || typeof report.answers !== "object") {
    process.stderr.write(`${path} has no answers: not an ask-quality report\n`);
    process.exit(1);
  }
  usd += Number.isFinite(report.usd) ? report.usd : 0;
  const unrecorded = new Set(report.recording?.unrecorded ?? []);
  const verdicts = report.judged?.verdicts ?? {};
  for (const [id, samples] of Object.entries(report.answers)) {
    const q = gold?.get(id);
    if (gold && !q)
      skipped.push(
        `${path}: ${id} isn't in --questions; its rows keep the id as prompt`,
      );
    const [klass = id, mode] = id.split(".");
    const tags = q
      ? [q.class, q.mode, q.tag, q.split].filter((t) => typeof t === "string")
      : [klass, ...(mode ? [mode] : [])];
    (Array.isArray(samples) ? samples : []).forEach((s, sample) => {
      const key = `${id}#${sample}`;
      const base = { id, prompt: q?.text ?? id, tags, meta: { sample } };
      const { name, detail } = faredOf(s?.fared);
      if (unrecorded.has(key)) {
        items.push({
          ...base,
          error: "the recording left it out, to record again",
          failure_class: "unrecorded",
        });
        return;
      }
      if (name === "stale") {
        items.push({
          ...base,
          error: `the tapes hold no response: the ${detail?.changed ?? "request"} changed`,
          failure_class: "stale",
        });
        return;
      }
      if (!FARED.includes(name)) {
        skipped.push(
          `${path}: ${key} fared ${JSON.stringify(s?.fared)}, which isn't a Fared`,
        );
        return;
      }
      const grade = Object.fromEntries(
        FARED.map((f) => [f, name === f ? 1 : 0]),
      );
      grade.from_now = name === "wrong" && detail?.from_now === true ? 1 : 0;
      const cited = s.cited ?? {};
      // Over no checkable citation there is nothing to measure, as the report's own rate says.
      if (cited.checked > 0)
        grade.citation_precision = cited.supporting / cited.checked;
      grade.held_cited = cited.held > 0 ? 1 : 0;
      const verdict = verdicts[key];
      if (typeof verdict === "string")
        grade.judged_correct = verdict === "correct" ? 1 : 0;
      items.push({
        ...base,
        grade,
        meta: { sample, cited, ...(verdict ? { verdict } : {}) },
      });
    });
  }
}
writeVariant({
  out,
  force,
  adapter: "ask-quality",
  sources: inputs,
  items,
  skipped,
  gaps: [
    "usage, latency_s and model per answer (the report has none; Ask's model is claude-sonnet-5-5 by src/ask_quality.rs:220)",
    "traces (the report keeps no answer text)",
    "`error` mixes Ask's budget_exhausted with failed, ModelFailed included",
  ],
  summary: {
    description: `agent-eval ask-quality, ${inputs.length} report(s), recorded spend $${usd.toFixed(4)}`,
  },
});
