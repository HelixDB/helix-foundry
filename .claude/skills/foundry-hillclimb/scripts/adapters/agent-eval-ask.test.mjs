import assert from "node:assert/strict";
import { test } from "node:test";
import {
  byId,
  errorsAreNotGraded,
  rerun,
  reportsCleanly,
  run,
  testdata,
} from "./testdata/support.mjs";

const ask = (...f) => testdata("ask", ...f);

test("one row a question, harness failures as errors, cq grades only where measured", (t) => {
  const r = run(t, "agent-eval-ask.mjs", [ask("results.json")]);
  assert.equal(r.code, 0, r.stderr);
  assert.deepEqual(
    r.rows.map((row) => row.prompt_id),
    [
      "CQ1",
      "CQ2",
      "vague.overview",
      "out.weather",
      "out.stocks",
      "out.refusal",
    ],
  );
  assert.match(r.stderr, /skipped: .*question 6 isn't a scored question/);

  const [cq1] = byId(r.rows, "CQ1");
  assert.deepEqual(Object.keys(cq1.grade)[0], "outcome_ok");
  assert.equal(cq1.grade.outcome_ok, 1);
  assert.equal(cq1.grade.answered, 1);
  assert.equal(cq1.grade.cq_recall, 0.5);
  assert.equal(cq1.grade.cq_precision, 1);
  assert.equal(cq1.grade.refused_endings, 1);
  assert.deepEqual(cq1.tags, ["cq", "orders", "cq-contaminated"]);
  assert.equal(cq1.model, "claude-sonnet-5-5-20261101");
  assert.deepEqual(cq1.usage, {
    input_tokens: 900,
    output_tokens: 120,
    cache_read_input_tokens: 400,
    cache_creation_input_tokens: 100,
  });
  assert.equal(cq1.latency_s, 4.5);
  assert.equal(cq1.tool_calls, 2);
  assert.equal(cq1.meta.harness_usd, 0.012);
  assert.equal(cq1.status, undefined);

  const failed = errorsAreNotGraded(r);
  assert.deepEqual(
    failed.map((row) => [
      row.prompt_id,
      r.errors.find((e) => e.prompt_id === row.prompt_id).failure_class,
    ]),
    [
      ["CQ2", "not_recorded"],
      ["out.weather", "model_timeout"],
    ],
  );

  const [vague] = byId(r.rows, "vague.overview");
  assert.equal(vague.grade.outcome_ok, 0);
  assert.equal(vague.grade.cannot_answer, 1);
  assert.equal("cq_recall" in vague.grade, false);

  assert.equal(byId(r.rows, "out.stocks")[0].status, "truncated");
  const [refusal] = byId(r.rows, "out.refusal");
  assert.equal(refusal.grade.failed, 1);
  assert.equal(refusal.grade.outcome_ok, 0);

  assert.deepEqual(r.traces, [
    "CQ1_rep0.json",
    "out.refusal_rep0.json",
    "out.stocks_rep0.json",
    "vague.overview_rep0.json",
  ]);
  assert.match(r.summary.suspicious, /cq-contaminated/);
  assert.match(r.summary.suspicious, /memory/);
  assert.equal(r.summary.model, "claude-sonnet-5-5");
  reportsCleanly(r.flow);
});

test("--reps-from adds reps, and a precision over nothing cited is left out", (t) => {
  const r = run(t, "agent-eval-ask.mjs", [
    ask("results.json"),
    "--reps-from",
    ask("again.json"),
  ]);
  assert.equal(r.code, 0, r.stderr);
  const reps = byId(r.rows, "CQ1");
  assert.deepEqual(
    reps.map((row) => row.rep),
    [0, 1],
  );
  assert.equal(reps[1].grade.budget_exhausted, 1);
  assert.equal("cq_precision" in reps[1].grade, false);
  assert.equal(reps[1].grade.cq_recall, 0);
  reportsCleanly(r.flow);
});

test("refuses to replace rows without --force, and a file that isn't a report", (t) => {
  const r = run(t, "agent-eval-ask.mjs", [ask("results.json")]);
  assert.equal(
    rerun("agent-eval-ask.mjs", [ask("results.json")], r.dir).status,
    1,
  );
  assert.equal(
    rerun("agent-eval-ask.mjs", [ask("results.json"), "--force"], r.dir).status,
    0,
  );
  const bad = run(t, "agent-eval-ask.mjs", [ask("again.json"), "--bogus"]);
  assert.equal(bad.code, 2);
  const notReport = run(t, "agent-eval-ask.mjs", [
    testdata("voice", "voice.jsonl"),
  ]);
  assert.equal(notReport.code, 1);
  assert.equal(notReport.rows.length, 0);
});
