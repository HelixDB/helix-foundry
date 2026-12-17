---
name: foundry-eval
description: Build, audit, run or price an eval of a Helix Foundry model flow (the Analyst/engine Ask, extraction and the verifier, the Decisions agents, the drafting Turn and its question rounds, Founder, review advice, company research, suggestions, Assess, titles, heal) with invented cases, code graders, tapes and hillclimb results.jsonl rows, before any prompt, tool, model or effort change. Use for ANY request to write, check, trust, rerun or price a Foundry eval or benchmark, e.g. "how good is the Analyst", "is the verifier calibrated", "did this prompt make Founder worse", "score must_ask", "is this eval sound", "baseline before a model swap", even without the word eval.
---

# Foundry evals

An eval is cases, a runner that calls the flow's **own production code**, and a
grader. Three gates make it trustworthy: an inputs sign-off, a grading sign-off,
and a yes on a measured cost before any paid call. To improve a flow once its
eval is trusted, hand off to [foundry-hillclimb](../foundry-hillclimb/SKILL.md).

Paths: `backend/…`, `src/…` are helix-foundry; `crates/…`, `bench/…` are the
ontology engine; Decisions paths are the `decisions-access` trees (read only).

## The method (detail: [build.md](references/build.md))

1. **Flow.** One flow per eval. Open its target file below: code path, model
   role, hosted default, existing harnesses, traps. Pin the entry point the
   runner calls (never rebuild the model call) and what one case carries.
2. **Inputs + sign-off.** Reuse first (existing cases, graders, adapters).
   Invented Acme-style cases, `tags[0]` = stratum, 15 to 100 (≥ 40 for a later
   train/test split). Show every case; wait for an explicit yes.
3. **Grading + sign-off.** Code first (most Foundry gold is exact). A judge only
   for what code can't see, never the model under test, calibrated on hand
   labels. Pilot into `.claude/hillclimb/<flow>/baseline/`, build the lite
   report, the user reads the traces; one "I'd score that differently" = not ready.
4. **Runnable + measured cost + yes.** Replay or a scripted model at $0 first;
   read one full row. Run [audit.md](references/audit.md) (oracle ≈ 100%, null ≈
   0%, an induced API error lands as an error, noise floor ≈ `1/sqrt(n·reps)`).
   Price the pilot's own `usage` (`contract/ontology_agent/catalog.json`, `ai.Catalog`),
   show "N × R × $C ≈ $Y, ~Z min", get a yes, set `--max-usd` to it.

## When to read what

| You are                                                                       | Read                                                            |
| ----------------------------------------------------------------------------- | --------------------------------------------------------------- |
| Building an eval: steps, sources of cases, sign-offs, judges, cost math       | [build.md](references/build.md)                                 |
| Checking an inherited eval, or before the first paid pass or round 1          | [audit.md](references/audit.md)                                 |
| Writing a runner or adapter: rows, `summary.json`, errors, resume, exits      | [runner-contract.md](references/runner-contract.md)             |
| Running anything: box, sync, keys, Helix/Postgres containers, S3, teardown    | [ec2.md](references/ec2.md)                                     |
| Cases from prod usage: `foundry-evals sample`, bucket, labelling              | [prod-samples.md](references/prod-samples.md)                   |
| Analyst / engine Ask: E3, `documents_live`, fixture sets, guide loads         | [targets/ask.md](references/targets/ask.md)                     |
| Extraction + verifier: bench F1, saved loads, recall funnel, E4 calibration   | [targets/extraction.md](references/targets/extraction.md)       |
| Decisions agents: `findings-eval`, recordings, gates (hold back if unshipped) | [targets/decisions.md](references/targets/decisions.md)         |
| Drafting Turn: `agent-eval run`/`rescore`, must_ask, cryptic bench, E7        | [targets/drafting.md](references/targets/drafting.md)           |
| Founder: voice, `founder-routing`, `titles`, workspace eval                   | [targets/founder.md](references/targets/founder.md)             |
| Review advice: `review-advice` eval, goldens, label agreement                 | [targets/review-advice.md](references/targets/review-advice.md) |
| Titlers, company research, suggestions, Assess, heal Check/fill, Revise       | [targets/other-flows.md](references/targets/other-flows.md)     |

Every target file has the same 7 sections: what it is, levers, evals and one
case, ground truth and contamination, cost and noise floor, what a change
stales or ships, gotchas. Line numbers drift: grep the name.

## Pick the eval

All on the box. `B="cargo run -j 2 --release -p eval --bin agent-eval --"` from the
engine root; Go evals from `backend/`. **$0** = replay or scripted; **paid** =
needs the user's yes first.

| Flow                       | Eval                                         | Start with                                                                                            | Cost |
| -------------------------- | -------------------------------------------- | ----------------------------------------------------------------------------------------------------- | ---- |
| Analyst (main baseline)    | E3 `ask-quality` (temporal, no CQ items)     | `python3 -I bench/e3_tapes.py fetch` then `$B ask-quality --set story > report.json`                  | ‡    |
| Analyst, documents         | `documents_live` + held-out gate             | `cargo test -j 2 -p ask --test documents_live`                                                        | $0   |
| Analyst, fixture loop      | `agent-eval ask`                             | `$B ask --fixture FIX --out OUT --questions q.json --limit-reads 12 --replay`                         | $0\* |
| Extraction, pipeline       | `agent-eval saved-load`                      | `$B saved-load <load-dir> --out <out>`                                                                | $0   |
| Verifier                   | E4 `calibration`                             | `python3 -I bench/e3_tapes.py fetch --tapes crates/eval/tapes/e4` then `$B calibration`               | $0   |
| Decisions                  | `findings-eval` (box copy via `git archive`) | `go run ./cmd/findings-eval swarm --scripted`                                                         | $0   |
| Drafting + question rounds | `agent-eval run --hillclimb` (must_ask)      | `$B run --fixture FIX --runs 3 --out OUT --agent $AG --max-usd 5 --hillclimb VARIANT`; then `rescore` | paid |
| Founder tone               | voice eval (tag `voiceeval`)                 | `VOICE_EVAL_ONLY=greeting go test -tags voiceeval -run TestVoice ./agent`                             | paid |
| Founder routing            | `foundry-evals founder-routing`              | `go test ./evals/founderrouting/`                                                                     | $0   |
| Founder thread titles      | `foundry-evals titles`                       | `go test ./evals/titles/`                                                                             | $0   |
| Review advice              | `foundry-evals review-advice`                | `go test ./evals/reviewadvice/`                                                                       | $0   |
| Company research           | `foundry-evals company-research`             | `go test ./evals/companyresearch/`                                                                    | $0   |
| Suggestions                | `foundry-evals suggestions`                  | `go test ./evals/suggestions/`                                                                        | $0   |
| Assess (use-case runs)     | `agent-eval assess`                          | `$B assess --out DIR` (replays `crates/eval/tapes/assess/rep-<k>.redb`)                               | $0†  |
| Generation titles          | `agent-eval titles`                          | `$B titles --out DIR`                                                                                 | $0†  |
| Heal Check/fill, Revise    | `heal-check`, `heal-drafts` (E7)             | [other-flows.md](references/targets/other-flows.md)                                                   | —    |

- \* `--replay` needs an earlier run's `OUT/responses.redb`; a changed flag is `NotRecorded`.
- ‡ The E3 tapes are stale on head (`bench/RESULTS.md`: "story 702 of 702 stale"): a replay
  scores nothing. A baseline first needs a paid re-record, about $14.5 (`--record --max-usd`;
  [ask.md](references/targets/ask.md)). Replay is $0 only once the tapes match the code.
- † No tapes recorded yet: it exits non-zero ("no tapes … record them with
  `--record --max-usd USD`"). Recording is paid.
- Go evals: `go run ./cmd/foundry-evals list` names them. Live:
  `go run ./cmd/foundry-evals <eval> --out DIR --max-usd X --tape FILE`; then
  `--replay --tape FILE` is $0 and keyless. No tapes are committed, so a replay
  of an empty tape writes every row to `errors.jsonl` as `not_recorded`.
- Harness output that isn't hillclimb rows goes through an adapter in
  `../foundry-hillclimb/scripts/adapters/` (`agent-eval-ask`, `ask-quality`,
  `agent-eval-run`, `documents-live`, `voice-eval`, `findings-eval`). Go evals,
  `run --hillclimb`, `assess` and `titles` write rows natively: pick one per
  variant, never both.

## Hard rules

- **No paid call without a yes** on a cost measured from a pilot. A pilot is a
  paid call too. Re-ask when cases or reps change.
- **EC2 only** ([ec2.md](references/ec2.md), user's `ec2-dev-box` skill). Never
  build, test or run on the laptop. Rust test builds take `-j 2` on a
  `c8g.2xlarge` (the linker is OOM-killed otherwise). Terminate the box when done.
- **Keys via `request_secret`** (`delivery: "file"`, one key a card), onto the
  box only. Never in the repo, the server's env, a prompt or a commit. Remove after.
- **No customer data in git.** Saved loads, prod rows, transcripts, tapes or
  traces holding customer text stay on the box or in S3; the repo keeps ids.
  Never paste it into another tool (Hoplite, Codex, an outside judge). Read prod
  or dev rows only through `pscale … --role reader`, read-only session.
- **Never edit to pass**: a threshold, seed, expectation, gold, label file or
  recording (see `../foundry-hillclimb/references/levers.md`). A surprising
  score is an eval bug until shown otherwise; fix the eval, then re-grade.
- **CQ contamination (Ask).** `agent-eval ask` writes each gold CQ into
  `draft_json` as `cq.<id>` (`crates/eval/src/ask/mod.rs`), and `cq_queries`
  (`crates/ask/src/context.rs`) prints its worked query. The `cq` set measures
  copying: score it apart; climb on vague, out_of_scope, E3, `documents_live`.
- **Model output is never gold** for a comparison that includes that model
  (Assess verdicts, the incumbent's answers, model-made labels).
- **Harness errors are not zeros.** They go to `errors.jsonl` (and a Rust or
  adapter row's `status: "error"`), out of the denominator.
- **Stale tapes are not misses.** `Stale` / `NotRecorded` / `not_recorded` mean
  "record", never "the model failed".
- **Decisions is read only** in `$DECISIONS_TREES` (the user's local
  `decisions-access` checkouts; ask where): `git archive` a copy into its own box
  directory; never checkout, build or run there.

## Hand-off to foundry-hillclimb

When the baseline is trusted (both sign-offs, audit clean, full baseline run,
report checked: right counts, no blank metric, no zero cost or latency, served
model as asked):

1. Give the user the report path and one line: "baseline X on N cases (±floor)".
2. Point to [foundry-hillclimb](../foundry-hillclimb/SKILL.md) to climb quality,
   or its [cost-latency.md](../foundry-hillclimb/references/cost-latency.md) to
   cut dollars or seconds at equal quality. Its Step 0.5
   ([loop.md](../foundry-hillclimb/references/loop.md)) re-proves the eval first.
3. Hand over: the variant dir (`.claude/hillclimb/<flow>/baseline/`), the
   harness hash (Go: `summary.json`, gated with `--expect-harness`), the tape
   paths, the stratified split, and the levers and their version markers
   ([levers.md](../foundry-hillclimb/references/levers.md)).
