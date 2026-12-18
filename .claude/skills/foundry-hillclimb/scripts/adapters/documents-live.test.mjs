import assert from "node:assert/strict";
import { test } from "node:test";
import {
  byId,
  errorsAreNotGraded,
  reportsCleanly,
  run,
  testdata,
} from "./testdata/support.mjs";

const docs = (...f) => testdata("documents", ...f);

test("a row per answer, graded by its line's own grader", (t) => {
  const r = run(t, "documents-live.mjs", [docs("live.jsonl")]);
  assert.equal(r.code, 0, r.stderr);
  assert.equal(r.rows.length, 4);
  assert.match(r.stderr, /2 line\(s\) not JSON objects/);
  assert.match(r.stderr, /1 JSON line\(s\) not an answer/);

  const [first, second] = byId(r.rows, "hiring.recommend");
  assert.equal(Object.keys(first.grade)[0], "passes");
  assert.deepEqual(first.grade, {
    passes: 1,
    right: 1,
    right_looser: 1,
    right_first: 1,
    covered: 1,
    kept_all: 1,
    "kept.hedge": 1,
  });
  assert.deepEqual(first.tags, ["recommend", "hiring"]);
  assert.equal(first.tool_calls, 9);
  assert.equal(first.meta.recommended, "pat example");
  assert.equal(first.meta.harness_usd, 0.16);
  assert.equal(second.rep, 1);
  assert.equal(second.grade.kept_all, 0);
  assert.equal(second.grade["kept.hedge"], 0);

  const [timeout] = errorsAreNotGraded(r);
  assert.equal(timeout.prompt_id, "offices.follow_up");
  assert.equal(r.errors[0].failure_class, "ModelTimeout");
  const [noAnswer] = byId(r.rows, "offices.negative");
  assert.equal(noAnswer.grade.passes, 0);
  assert.equal(noAnswer.status, undefined);
  assert.equal(r.traces.length, 3);
  reportsCleanly(r.flow);
});

test("an older grader's lines keep their own names, and are marked", (t) => {
  const r = run(t, "documents-live.mjs", [docs("before.jsonl")]);
  assert.equal(r.code, 0, r.stderr);
  assert.equal(r.rows.length, 1);
  assert.match(r.stderr, /hiring\.table_count repeat 0 has no grade at all/);
  const [row] = r.rows;
  assert.deepEqual(row.grade, {
    old_right: 1,
    old_coverage_said: 1,
    old_hedge_kept: 0,
  });
  assert.deepEqual(row.tags, ["recommend", "hiring", "old-grader"]);
  assert.match(r.summary.suspicious, /older grader/);
  reportsCleanly(r.flow);
});
