import assert from "node:assert/strict";
import { test } from "node:test";
import {
  byId,
  errorsAreNotGraded,
  reportsCleanly,
  run,
  testdata,
} from "./testdata/support.mjs";

const aq = (...f) => testdata("ask-quality", ...f);

test("a row per question and sample; stale and unrecorded samples are errors", (t) => {
  const r = run(t, "ask-quality.mjs", [
    aq("report.txt"),
    "--questions",
    aq("questions.json"),
  ]);
  assert.equal(r.code, 0, r.stderr);
  // 9 samples, one not a Fared.
  assert.equal(r.rows.length, 8);
  assert.match(r.stderr, /asof\.refresh\.city\.2#1 fared "nonsense"/);
  assert.match(r.stderr, /asof\.refresh\.city\.2 isn't in --questions/);

  const title = byId(r.rows, "current.refresh.title.0");
  assert.deepEqual(
    title.map((row) => row.rep),
    [0, 1, 2],
  );
  assert.equal(Object.keys(title[0].grade)[0], "correct");
  assert.equal(title[0].grade.correct, 1);
  assert.equal(title[0].grade.citation_precision, 1);
  assert.equal(title[0].prompt, "What is Pat Example's job title?");
  assert.deepEqual(title[0].tags, ["current", "refresh", "KU", "dev"]);
  assert.equal(title[1].grade.wrong, 1);
  assert.equal(title[1].grade.from_now, 1);
  assert.equal(title[1].grade.citation_precision, 0);
  assert.equal(title[1].grade.held_cited, 1);

  const manager = byId(r.rows, "asof.history.manager.1");
  assert.equal("citation_precision" in manager[0].grade, false);
  assert.equal(manager[1].grade.build, 1);
  assert.equal(manager[1].grade.judged_correct, 1);
  assert.equal(manager[2].grade.error, 1);
  assert.equal("judged_correct" in manager[2].grade, false);

  const city = byId(r.rows, "asof.refresh.city.2");
  assert.equal(city[0].prompt, "asof.refresh.city.2");
  assert.deepEqual(city[0].tags, ["asof", "refresh"]);

  const failed = errorsAreNotGraded(r);
  assert.deepEqual(
    failed.map((row) => [row.prompt_id, row.meta.sample]),
    [
      ["current.refresh.title.0", 2],
      ["asof.refresh.city.2", 2],
    ],
  );
  assert.deepEqual(
    r.errors.map((e) => e.failure_class),
    ["stale", "unrecorded"],
  );
  assert.deepEqual(r.traces, []);
  assert.ok(r.summary.adapter.gaps.some((g) => g.startsWith("usage")));
  reportsCleanly(r.flow);
});

test("without --questions, tags come from the id", (t) => {
  const r = run(t, "ask-quality.mjs", [aq("report.txt")]);
  assert.equal(r.code, 0, r.stderr);
  assert.deepEqual(byId(r.rows, "current.refresh.title.0")[0].tags, [
    "current",
    "refresh",
  ]);
  reportsCleanly(r.flow);
});

test("a file that isn't a report is refused", (t) => {
  const r = run(t, "ask-quality.mjs", [aq("questions.json")]);
  assert.equal(r.code, 1);
});
