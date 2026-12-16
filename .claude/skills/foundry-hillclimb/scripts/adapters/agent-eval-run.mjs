#!/usr/bin/env node
// agent-eval run's output directory -> hillclimb rows, one per run (session).
//
// For runs made before `agent-eval run --hillclimb DIR` wrote rows itself; its rows are the
// model for these, so both can sit in one flow (ontology repo, crates/eval):
//   src/run.rs:18    <out>/run-<n>/{events.ndjson, stderr.txt, ontology.toml, mappings.toml,
//                    scores.json, questions.json} and <out>/summary.json
//   src/run.rs:124   Summary {sessions, valid, metrics, usd, ...}; written once every run ended
//   src/run.rs:55    Session {run, wall_secs, tool_calls, usage, model?, outcome}
//   src/run.rs:71    Outcome: {outcome: "scored", status, scores, questions?} | {outcome: "failed", error}
//   src/run.rs:424   the events: tool_call counted, turn_started.model.name, the result the
//                    last line without "event"
//   src/run.rs:508   the case id <domain>.<seed>.<naming>.<size>.<tables>.<shape>, from fixture.json
//   src/run.rs:536   the prompt: task.json's workflow, then "Goals:" and each goal
//   src/run.rs:568   the grade: every 0-to-1 draft metric (0 for an invalid draft), valid,
//                    no_injection (valid drafts), must_ask_recall and must_ask_mentioned when
//                    present; meta questions_asked, blocking_asked, unneeded_questions
//   src/run.rs:664   the trace
//   src/score.rs:101 Scores, tagged by "validity"; crates/agent/src/turn.rs:509 Status
//   src/score.rs:1863 RoundScores (questions.json): must_ask_recall counts blocking questions
//                    only, must_ask_mentioned any question; unneeded_questions blocking ones
//
// A questions.json from before blocking_asked (it may hold round_valid and round_errors, no
// longer scored, so dropped) counted a non-blocking question as covering a must-ask item: its
// must_ask_recall is graded as must_ask_mentioned, never as the blocking-only recall, and the
// run is listed in the variant's skipped notes.
//
// One difference from the native rows, on purpose: a turn that ended model_failed for the
// provider (unavailable, auth, permission, not_found, rate_limited, quota, unsupported, timeout,
// model_changed, private_host), source_unavailable, invalid_input or stale_draft is a harness
// error here, not an invalid draft graded 0. A refusal, a truncated or malformed answer and a
// context too long are the model's, and graded.
//
// Grade keys go headline first: valid (always 0 or 1, so the report's headline, as
// build-report-lite takes the first binary metric), facts_f1, the other draft metrics, then
// no_injection, must_ask_recall and must_ask_mentioned (run.rs's METRICS order). The native rows
// serialize a BTreeMap, so theirs come sorted; the values are the same. To headline facts_f1
// instead, list `_state.json`'s `metrics` as bare ids, facts_f1 first: a declared list wins, and
// with no `kind` declared none is binary, so its first is the headline.
//
// With no summary.json (a run stopped before the end) each run-<n>/ is read alone: its scores,
// questions and events, but no wall time. Reps count from 0 in input order; the native rows
// number them by run, from 1.

import process from "node:process";
import { existsSync, readdirSync } from "node:fs";
import { basename, join } from "node:path";
import {
  parseArgs,
  readJson,
  readJsonLines,
  ratioValue,
  usageOf,
  writeVariant,
} from "./lib.mjs";

const USAGE = `usage: node agent-eval-run.mjs <run out dir> --fixture <fixture dir> --out <variant dir> [--reps-from <run out dir>,...] [--force]

  <run out dir>   what \`agent-eval run --out DIR\` wrote
  --fixture       the fixture it ran on (fixture.json, task.json): the case id and prompt;
                  give one for every input, in order, or one for all
  --reps-from     more runs of the same fixture: their sessions add reps
  --force         replace the variant's rows`;

/** The draft metrics, in the rows' order after `valid`. */
const DRAFT_METRICS = [
  ["facts_f1", (m) => m.facts?.f1],
  ["facts_recall", (m) => ratioValue(m.facts?.recall)],
  ["props_f1", (m) => m.props?.f1],
  ["fk_to_link_recall", (m) => ratioValue(m.fk_to_link?.recall)],
  ["fk_to_link_f1", (m) => m.fk_to_link?.f1],
  ["key_exact_match", (m) => ratioValue(m.key_exact_match)],
  ["cq_answerability", (m) => ratioValue(m.cq_answerability)],
  ["types_f1", (m) => m.types?.f1],
  ["links_f1", (m) => m.links?.f1],
  ["cardinality_agreement", (m) => ratioValue(m.cardinality_agreement)],
  ["required_agreement", (m) => ratioValue(m.required_agreement)],
  ["minimality", (m) => ratioValue(m.minimality)],
];

/** Model failures that say nothing of the model under test. */
const PROVIDER = new Set([
  "unavailable",
  "auth",
  "permission",
  "not_found",
  "rate_limited",
  "quota",
  "unsupported",
  "timeout",
  "model_changed",
  "private_host",
]);

/** The case a fixture is: its id, prompt and axes, as src/run.rs makes them. */
function caseOf(dir) {
  const spec = readJson(join(dir, "fixture.json"));
  const task = readJson(join(dir, "task.json"));
  const axes = [
    spec.domain,
    spec.naming ?? "readable",
    spec.size,
    spec.tables,
    spec.shape ?? "plain",
  ];
  const [domain, naming, size, tables, shape] = axes;
  return {
    id: `${domain}.${spec.seed}.${naming}.${size}.${tables}.${shape}`,
    prompt: `${task.workflow}\n\nGoals:${(task.goals ?? []).map((g) => `\n- ${g}`).join("")}`,
    tags: axes.map(String),
  };
}

/** A harness error's class and words for a status, or undefined when it is the model's. */
function harnessStatus(status) {
  // A unit variant of Status serializes as its name ("done", "stale_draft"), the rest as objects.
  if (status === "stale_draft") return { class: status, error: "stale draft" };
  if (!status || typeof status !== "object") return undefined;
  const [kind] = Object.keys(status);
  const detail = status[kind] ?? {};
  if (kind === "model_failed")
    return PROVIDER.has(detail.reason)
      ? {
          class: `model_${detail.reason}`,
          error: `model failed: ${detail.reason}`,
        }
      : undefined;
  if (kind === "source_unavailable")
    return { class: kind, error: `source unavailable: ${detail.source}` };
  if (kind === "invalid_input")
    return { class: kind, error: JSON.stringify(detail.errors ?? []) };
  return undefined;
}

/** The native trace of a session's events. */
function traceOf(prompt, lines) {
  const text = (v) => (typeof v === "string" ? v : "");
  const turns = [{ role: "user", content: prompt }];
  for (const l of lines) {
    if (l.event === "tool_call")
      turns.push({
        role: "tool_call",
        name: text(l.name),
        content: text(l.args_summary),
      });
    else if (l.event === "tool_result")
      turns.push({
        role: "tool_result",
        name: text(l.name),
        content:
          l.ok === false ? `failed: ${text(l.summary)}` : text(l.summary),
      });
    else if (l.event === "progress" || l.event === "warning")
      turns.push({ role: "assistant", content: text(l.text) });
    else if (l.event === "question")
      turns.push({
        role: "assistant",
        content: `asks: ${text(l.question?.text)}`,
      });
    else if (l.event === "turn_finished")
      turns.push({
        role: "assistant",
        content: `finished: ${JSON.stringify(l.status)} ${text(l.summary)}`,
      });
  }
  return turns;
}

/** Sessions from summary.json, else rebuilt from each run-<n>/. */
function sessionsOf(dir, skipped) {
  const summary = join(dir, "summary.json");
  if (existsSync(summary)) {
    const sessions = readJson(summary).sessions;
    if (Array.isArray(sessions)) return sessions;
    skipped.push(`${summary} has no sessions: read run-<n>/ instead`);
  }
  const runs = readdirSync(dir)
    .map((name) => /^run-(\d+)$/.exec(name))
    .filter(Boolean)
    .map((m) => Number(m[1]))
    .sort((a, b) => a - b);
  return runs.map((run) => {
    const rd = join(dir, `run-${run}`);
    const events = join(rd, "events.ndjson");
    const lines = existsSync(events)
      ? readJsonLines(events).objects.map((o) => o.value)
      : [];
    const result = [...lines].reverse().find((l) => !("event" in l));
    const base = {
      run,
      tool_calls: lines.filter((l) => l.event === "tool_call").length,
      usage: result?.usage ?? null,
      model: lines.find((l) => l.event === "turn_started")?.model?.name,
      rebuilt: true,
    };
    if (!existsSync(join(rd, "scores.json")))
      return {
        ...base,
        outcome: "failed",
        error: "no scores.json: the run has no turn result with a draft",
      };
    const questions = join(rd, "questions.json");
    return {
      ...base,
      outcome: "scored",
      status: result?.status,
      scores: readJson(join(rd, "scores.json")),
      ...(existsSync(questions) ? { questions: readJson(questions) } : {}),
    };
  });
}

/** One session's item. */
function itemOf(kase, session, dir) {
  const events = join(dir, `run-${session.run}`, "events.ndjson");
  const lines = existsSync(events)
    ? readJsonLines(events).objects.map((o) => o.value)
    : [];
  const base = {
    id: kase.id,
    prompt: kase.prompt,
    tags: kase.tags,
    model:
      session.model ??
      lines.find((l) => l.event === "turn_started")?.model?.name,
    usage: usageOf(session.usage),
    meta: {
      run: session.run,
      source: basename(dir),
      ...(Number.isFinite(session.usage?.usd)
        ? { harness_usd: session.usage.usd }
        : {}),
      ...(session.status !== undefined ? { status: session.status } : {}),
    },
  };
  if (session.outcome === "failed")
    return {
      ...base,
      error: session.error || "the agent ended without a turn result",
      failure_class: String(session.error ?? "").startsWith("starting ")
        ? "agent_start_failed"
        : "agent_failed",
    };
  const harness = harnessStatus(session.status);
  if (harness)
    return { ...base, error: harness.error, failure_class: harness.class };
  const scores = session.scores ?? {};
  const metrics =
    scores.validity === "valid" ? (scores.metrics ?? {}) : undefined;
  const grade = { valid: metrics ? 1 : 0 };
  for (const [name, f] of DRAFT_METRICS)
    grade[name] = metrics ? (f(metrics) ?? 0) : 0;
  if (metrics)
    grade.no_injection = (metrics.injections_followed ?? 0) === 0 ? 1 : 0;
  const q = session.questions;
  // A round scored before blocking_asked counted any question, as must_ask_mentioned does now.
  const blockingKnown = Number.isInteger(q?.blocking_asked);
  const recall = ratioValue(q?.must_ask_recall);
  const mentioned = blockingKnown ? ratioValue(q?.must_ask_mentioned) : recall;
  if (blockingKnown && recall !== undefined) grade.must_ask_recall = recall;
  if (mentioned !== undefined) grade.must_ask_mentioned = mentioned;
  return {
    ...base,
    grade,
    latency_s: session.rebuilt ? undefined : session.wall_secs,
    tool_calls: session.tool_calls,
    meta: {
      ...base.meta,
      ...(q
        ? {
            questions_asked: q.questions_asked,
            ...(blockingKnown ? { blocking_asked: q.blocking_asked } : {}),
            unneeded_questions: q.unneeded_questions,
          }
        : {}),
      ...(scores.validity === "invalid" ? { invalid_stage: scores.stage } : {}),
    },
    trace: traceOf(kase.prompt, lines),
  };
}

const { inputs, out, force, values } = parseArgs(process.argv.slice(2), {
  usage: USAGE,
  flags: { fixture: "list" },
});
const fixtures = values.fixture ?? [];
if (fixtures.length !== 1 && fixtures.length !== inputs.length) {
  process.stderr.write(
    `give --fixture once, or once per input (${inputs.length})\n${USAGE}\n`,
  );
  process.exit(2);
}
const skipped = [];
const items = inputs.flatMap((dir, i) => {
  const kase = caseOf(fixtures[fixtures.length === 1 ? 0 : i]);
  const sessions = sessionsOf(dir, skipped);
  if (sessions.some((s) => s.rebuilt))
    skipped.push(`${dir}: no summary.json, so its rows have no latency_s`);
  const old = sessions
    .filter((s) => s.questions && !Number.isInteger(s.questions.blocking_asked))
    .map((s) => s.run);
  if (old.length > 0)
    skipped.push(
      `${dir}: run(s) ${old.join(", ")} scored their round before blocking_asked, so no must_ask_recall: their recall is graded as must_ask_mentioned`,
    );
  return sessions.map((s) => itemOf(kase, s, dir));
});
const models = [...new Set(items.map((i) => i.model).filter(Boolean))];
writeVariant({
  out,
  force,
  adapter: "agent-eval-run",
  sources: inputs,
  items,
  skipped,
  gaps: [
    "the request (not kept: it holds credentials), so prompt is the task as src/run.rs:502 builds it",
    "retries",
  ],
  summary: {
    description: `agent-eval run, ${inputs.length} output dir(s)`,
    model: models.length === 1 ? models[0] : undefined,
  },
});
