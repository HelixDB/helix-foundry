import assert from "node:assert/strict";
import { test } from "node:test";
import {
  byId,
  errorsAreNotGraded,
  reportsCleanly,
  run,
  testdata,
} from "./testdata/support.mjs";

const voice = (...f) => testdata("voice", ...f);

test("a row per reply: good, each check, the judge's why; errors aren't graded", (t) => {
  const r = run(t, "voice-eval.mjs", [voice("voice.jsonl")]);
  assert.equal(r.code, 0, r.stderr);
  assert.equal(r.rows.length, 5);
  assert.match(r.stderr, /voice\.jsonl:6: no scenario and run/);
  assert.match(r.stderr, /1 line\(s\) not JSON objects/);
  assert.match(r.stderr, /checks wobble aren't the eval's/);

  const [clean, chirpy] = byId(r.rows, "greeting");
  assert.equal(Object.keys(clean.grade)[0], "good");
  assert.equal(clean.grade.good, 1);
  assert.equal(Object.keys(clean.grade).length, 13);
  assert.ok(Object.values(clean.grade).every((v) => v === 1));
  assert.equal(clean.explanation, undefined);
  assert.equal(chirpy.grade.good, 0);
  assert.equal(chirpy.grade["ok.filler"], 0);
  assert.equal(chirpy.grade["ok.tone"], 0);
  assert.equal(chirpy.grade["ok.dash"], 1);
  assert.deepEqual(chirpy.explanation, {
    "ok.tone": "Chirpy support-bot opener.",
  });
  assert.equal(chirpy.model, "claude-sonnet-5-5");
  assert.equal(chirpy.judge_model, "claude-haiku-5-5");

  const [empty] = byId(r.rows, "load_not_ready");
  assert.equal(empty.grade["ok.empty"], 0);
  assert.equal(empty.grade.good, 0);

  errorsAreNotGraded(r);
  assert.deepEqual(
    r.errors.map((e) => [e.prompt_id, e.rep, e.failure_class]),
    [
      ["load_not_ready", 1, "judge"],
      ["ideas", 0, "model"],
    ],
  );
  assert.deepEqual(r.traces, [
    "greeting_rep0.json",
    "greeting_rep1.json",
    "load_not_ready_rep0.json",
  ]);
  reportsCleanly(r.flow);
});

test("--model names the model the run used", (t) => {
  const r = run(t, "voice-eval.mjs", [
    voice("voice.jsonl"),
    "--model",
    "claude-opus-5-5",
  ]);
  assert.equal(r.code, 0, r.stderr);
  assert.equal(r.summary.model, "claude-opus-5-5");
  assert.equal(r.rows[0].meta.model_source, "--model");
});
