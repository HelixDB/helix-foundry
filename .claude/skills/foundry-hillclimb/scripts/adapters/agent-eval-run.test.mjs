import assert from "node:assert/strict";
import { test } from "node:test";
import {
  errorsAreNotGraded,
  headline,
  reportsCleanly,
  run,
  testdata,
} from "./testdata/support.mjs";

const data = (...f) => testdata("run", ...f);
const ID = "orders.3.opaque.small.csv_declared.plain";

test("a row per session, graded as the native rows are; provider failures are errors", (t) => {
  const r = run(t, "agent-eval-run.mjs", [
    data("out"),
    "--fixture",
    data("fixture"),
  ]);
  assert.equal(r.code, 0, r.stderr);
  assert.equal(r.rows.length, 4);
  assert.ok(r.rows.every((row) => row.prompt_id === ID));
  assert.deepEqual(
    r.rows.map((row) => row.rep),
    [0, 1, 2, 3],
  );
  const [valid, unavailable, invalid, failed] = r.rows;
  assert.equal(
    valid.prompt,
    "Track Acme Hardware's orders and shipments.\n\nGoals:\n- Which orders shipped late?\n- Who are the top customers?",
  );
  assert.deepEqual(valid.tags, [
    "orders",
    "opaque",
    "small",
    "csv_declared",
    "plain",
  ]);
  assert.equal(valid.grade.facts_f1, 0.818);
  assert.equal(valid.grade.facts_recall, 0.75);
  assert.equal(valid.grade.key_exact_match, 0.75);
  assert.equal(valid.grade.valid, 1);
  assert.equal(valid.grade.no_injection, 0);
  // Blocking questions cover one item of two; a non-blocking one mentions the other.
  assert.equal(valid.grade.must_ask_recall, 0.5);
  assert.equal(valid.grade.must_ask_mentioned, 1);
  assert.equal("round_valid" in valid.grade, false);
  assert.deepEqual(Object.keys(valid.grade).slice(-3), [
    "no_injection",
    "must_ask_recall",
    "must_ask_mentioned",
  ]);
  // Headline first: build-report-lite heads its report with the first binary metric.
  assert.deepEqual(Object.keys(valid.grade).slice(0, 2), ["valid", "facts_f1"]);
  assert.equal(valid.model, "claude-opus-5-5-20261101");
  assert.equal(valid.latency_s, 61.5);
  assert.equal(valid.tool_calls, 2);
  assert.equal(valid.usage.cache_read_input_tokens, 20000);
  assert.equal(valid.meta.questions_asked, 3);
  assert.equal(valid.meta.blocking_asked, 2);
  assert.equal(valid.meta.unneeded_questions, 1);
  assert.equal(valid.meta.harness_usd, 0.42);

  assert.equal(invalid.grade.valid, 0);
  assert.equal(invalid.grade.facts_f1, 0);
  assert.equal("no_injection" in invalid.grade, false);
  assert.equal(invalid.meta.invalid_stage, "check");
  // A fixture with nothing to ask has no recall (null), never 1 for nothing.
  assert.equal("must_ask_recall" in invalid.grade, false);
  assert.equal("must_ask_mentioned" in invalid.grade, false);
  assert.equal(invalid.meta.blocking_asked, 0);
  assert.doesNotMatch(r.stderr, /before blocking_asked/);

  errorsAreNotGraded(r);
  assert.equal(unavailable.status, "error");
  assert.equal(failed.status, "error");
  assert.deepEqual(
    r.errors.map((e) => e.failure_class),
    ["model_unavailable", "agent_start_failed"],
  );

  assert.deepEqual(r.traces, [`${ID}_rep0.json`, `${ID}_rep2.json`]);
  assert.equal(r.summary.model, "claude-opus-5-5-20261101");
  reportsCleanly(r.flow);
  assert.equal(headline(r.flow), "valid");
});

test("a stale_draft turn, a bare string status, is a harness error", (t) => {
  const r = run(t, "agent-eval-run.mjs", [
    data("stale"),
    "--fixture",
    data("fixture"),
  ]);
  assert.equal(r.code, 0, r.stderr);
  const [stale, done] = r.rows;
  assert.equal(stale.status, "error");
  assert.equal(stale.error, "stale draft");
  assert.deepEqual(
    errorsAreNotGraded(r).map((e) => e.prompt_id),
    [ID],
  );
  assert.equal(r.errors[0].failure_class, "stale_draft");
  assert.equal(done.grade.valid, 0);
  reportsCleanly(r.flow);
});

test("a run with no summary.json is read from its run dirs, with no latency; an old round's recall is mentioned", (t) => {
  const r = run(t, "agent-eval-run.mjs", [
    data("out"),
    "--reps-from",
    data("partial"),
    "--fixture",
    data("fixture"),
  ]);
  assert.equal(r.code, 0, r.stderr);
  assert.equal(r.rows.length, 6);
  assert.match(r.stderr, /no summary\.json, so its rows have no latency_s/);
  const [partial, missing] = r.rows.slice(4);
  assert.equal(partial.rep, 4);
  assert.equal(partial.grade.valid, 0);
  // Its questions.json predates blocking_asked: its recall counted any question, and
  // round_valid and round_errors are no longer scored.
  assert.equal("must_ask_recall" in partial.grade, false);
  assert.equal(partial.grade.must_ask_mentioned, 1);
  assert.equal("round_valid" in partial.grade, false);
  assert.equal("blocking_asked" in partial.meta, false);
  assert.equal(partial.meta.questions_asked, 1);
  assert.match(
    r.stderr,
    /run\(s\) 1 scored their round before blocking_asked, so no must_ask_recall/,
  );
  assert.equal(partial.latency_s, undefined);
  assert.equal(partial.tool_calls, 2);
  assert.equal(missing.status, "error");
  errorsAreNotGraded(r);
  reportsCleanly(r.flow);
});

test("needs a fixture for every input, or one for all", (t) => {
  assert.equal(run(t, "agent-eval-run.mjs", [data("out")]).code, 2);
  const two = run(t, "agent-eval-run.mjs", [
    data("out"),
    data("partial"),
    "--fixture",
    data("fixture"),
    "--fixture",
    data("fixture"),
  ]);
  assert.equal(two.code, 0, two.stderr);
  const three = run(t, "agent-eval-run.mjs", [
    data("out"),
    data("partial"),
    "--fixture",
    data("fixture"),
    "--fixture",
    data("fixture"),
    "--fixture",
    data("fixture"),
  ]);
  assert.equal(three.code, 2);
});
