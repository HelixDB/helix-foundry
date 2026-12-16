import assert from "node:assert/strict";
import { test } from "node:test";
import {
  byId,
  errorsAreNotGraded,
  reportsCleanly,
  run,
  testdata,
} from "./testdata/support.mjs";
import { safeId } from "./lib.mjs";

const fe = (...f) => testdata("findings", ...f);
const row = (r, gate) => byId(r.rows, safeId(gate))[0];

test("the gates table: gates pass or fail, reports carry numbers, pending is an error", (t) => {
  const r = run(t, "findings-eval.mjs", [fe("gates.txt")]);
  assert.equal(r.code, 0, r.stderr);
  // 9 table rows, and one for each of the two lenses.
  assert.equal(r.rows.length, 11);

  const recall = row(r, "Recall of planted decisions");
  assert.deepEqual(recall.grade, { pass: 0, share: 0.9 });
  assert.deepEqual(recall.meta.detail, ["P3 not found", "P9 found late"]);
  assert.equal(recall.meta.live, "8/9");
  assert.equal(recall.meta.original_id, "Recall of planted decisions");
  assert.deepEqual(recall.tags, ["Recall of planted decisions"]);

  const lenses = row(r, "Swarm on acme.json, live: lenses");
  assert.equal(lenses.status, "reported");
  assert.deepEqual(lenses.tags, ["Swarm on acme.json"]);
  const pricing = row(r, "Swarm on acme.json, live: lenses.pricing");
  assert.deepEqual(pricing.grade, {
    invalid_read_share: 0.1,
    refused_proposals: 1,
    usd: 0.41,
  });
  assert.equal(pricing.tool_calls, 12);
  const churn = row(r, "Swarm on acme.json, live: lenses.churn");
  assert.equal("invalid_read_share" in churn.grade, false);

  assert.deepEqual(row(r, "Swarm on acme.json, live: decisions proven").grade, {
    share: 0.5,
  });
  assert.deepEqual(row(r, "Swarm on acme.json, live: cost per run").grade, {
    pass: 1,
    usd: 1.31,
  });
  assert.deepEqual(row(r, "Churn across re-loads").grade, {
    pass: 1,
    share: 0.03,
  });

  const recorded = row(r, "Hunter, recorded model run: V6, V7, X13 proposed");
  assert.equal(recorded.grade.pass, 0);
  assert.equal(recorded.grade["proposed.V6"], 1);
  assert.equal(recorded.grade["in_intent.V7"], 0.4);
  assert.equal(recorded.grade["proposed.X13"], 0);
  assert.deepEqual(recorded.tags, ["Hunter"]);
  const scripted = row(r, "Hunter, scripted model");
  assert.equal(scripted.grade["proposed.X13"], 1);
  assert.equal(scripted.grade["baseline_proposed.V6"], 0);

  const flip = row(r, "Decision flip read");
  assert.equal(flip.status, "reported");
  assert.deepEqual(flip.meta.detail, ["no flip in the recording"]);

  const [pending] = errorsAreNotGraded(r);
  assert.equal(pending.prompt_id, safeId("Hunt coverage"));
  assert.equal(r.errors[0].failure_class, "pending");
  reportsCleanly(r.flow);
});

test("DRAFT-SCORE lines: a row a text, provider failures as errors, a cut draft truncated", (t) => {
  const r = run(t, "findings-eval.mjs", [fe("drafts.txt")]);
  assert.equal(r.code, 0, r.stderr);
  assert.deepEqual(
    r.rows.map((x) => x.prompt_id),
    ["late-renewals", "quiet-churn", "long-hunt", "vague-ask"],
  );
  const [drafted, , cut, cannot] = r.rows;
  assert.deepEqual(drafted.grade, { recall: 0.6667, precision: 1 });
  assert.equal(drafted.model, "anthropic claude-sonnet-5-5");
  assert.equal(drafted.meta.harness_usd, 0.041);
  assert.equal(cut.status, "truncated");
  assert.equal(cannot.grade.recall, 0);
  assert.equal(cannot.meta.status, "cannot: too_vague");
  const [provider] = errorsAreNotGraded(r);
  assert.equal(provider.prompt_id, "quiet-churn");
  reportsCleanly(r.flow);
});

test("replay: a row a signal, with its text and why it was rejected", (t) => {
  const r = run(t, "findings-eval.mjs", [fe("replay.txt")]);
  assert.equal(r.code, 0, r.stderr);
  assert.equal(r.rows.length, 2);
  const [kept, rejected] = r.rows;
  assert.equal(kept.grade.verified, 1);
  assert.equal(kept.prompt, "Prices rose 8% after the March review.");
  assert.deepEqual(kept.tags, ["metric_shift", "decision"]);
  assert.equal(rejected.grade.verified, 0);
  assert.equal(
    rejected.meta.rejected,
    "{Reason:no_evidence Detail:the rows don't say}",
  );
  reportsCleanly(r.flow);
});

test("a swarm findings file and an output with nothing to read are skipped, saying so", (t) => {
  const r = run(t, "findings-eval.mjs", [
    fe("gates.txt"),
    fe("swarm.json"),
    fe("nothing.txt"),
  ]);
  assert.equal(r.code, 0, r.stderr);
  assert.match(
    r.stderr,
    /swarm\.json: a `findings-eval swarm --out` findings file holds no grades/,
  );
  assert.match(
    r.stderr,
    /nothing\.txt: no gates table, DRAFT-SCORE line or replay found/,
  );
  assert.equal(r.rows.length, 11);
  assert.equal(r.summary.adapter.skipped.length, 2);
});

test("--reps-from adds reps of the same gates", (t) => {
  const r = run(t, "findings-eval.mjs", [
    fe("gates.txt"),
    "--reps-from",
    fe("gates.txt"),
  ]);
  assert.equal(r.code, 0, r.stderr);
  assert.deepEqual(
    byId(r.rows, safeId("Churn across re-loads")).map((x) => x.rep),
    [0, 1],
  );
  reportsCleanly(r.flow);
});
