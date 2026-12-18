# The loop in detail

Read this before round 1 and follow it in order. SKILL.md holds the outline; this file holds the checks that keep a climb honest. Flow facts (commands, caps, ground truth) live in `../../foundry-eval/references/targets/<flow>.md`; row shapes in `../../foundry-eval/references/runner-contract.md`; the box in `../../foundry-eval/references/ec2.md`.

Rules that hold through every step:

- No round 1 before the plan sign-off (SKILL.md, Step 2): goal, lever, off-limits, harness paths, stop rule, budget, check-in cadence.
- The headline is the **test-split delta, baseline vs winner, with a CI**. Train gains are process, not result.
- The outer session reads scores only. Transcripts go to the analyzer subagent, train split only.
- No paid call without the user's yes on the spend. Replays (`--replay`, redb tapes, saved artifacts) are free; recording is not.
- Builds, tests and runs happen on the EC2 box, never the laptop.

## Step 0.5: prove the eval can be climbed

Every row below must pass before round 1. A failure is a stop, not a note.

| Proof              | How, in Foundry                                                                                                                                                                                                                                                                                                                                                                                                                                       | Stop if                                                                                                                                         |
| ------------------ | ----------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- | ----------------------------------------------------------------------------------------------------------------------------------------------- |
| Noise floor        | Run baseline at R ≥ 3 reps. Compute the paired-difference 95% CI half-width on the target at n × R. For a pass rate, ≈ `1/sqrt(n·R)`. Show it beside the headroom and the smallest gain the user would ship.                                                                                                                                                                                                                                          | The floor exceeds the headroom or the smallest useful gain. Offer more reps, more cases or a finer metric.                                      |
| Wiring             | Make a trivial edit to the lever (one space in the prompt, one word in a tool description). Re-run a few cases in replay. Go tapes key on sha256 of canonical `{model, rep, n, request}` (`backend/evals/tape`), so each touched case must land in `errors.jsonl` as `not_recorded`. Engine stores key on the whole request body: E3 (`ask-quality`) reports the question Stale, `agent-eval ask --replay` fails with `NotRecorded`. Revert the edit. | Any case still replays: the lever never reaches the request bytes.                                                                              |
| Served model       | One live smoke case, after the user approves the spend. Go rows' `model` is always the binding's (`meta.model_source: "binding"`: `llm.Model`'s stream carries no served id), so check the binding is the plan's and read the served model from the provider's usage. E3 refuses a turn served by any model but `ASK_MODEL` (`TapeError::Served`).                                                                                                    | The model differs from the plan, or retries are not counted (row `retries`) with jittered backoff.                                              |
| Headline recompute | Recompute from rows, not `summary.json`, over the rows the report scores: `jq -s '[.[] \| select((.status // "ok") == "ok") \| .grade.<metric>] \| add / length' baseline/results.jsonl`. Check n equals cases × reps less error and truncated rows (Go: slots in `errors.jsonl`, plus `status: "truncated"` rows; Rust and adapters: rows with `status: "error"`).                                                                                   | The two numbers differ. A too-good number is a bug until hand-checked.                                                                          |
| Grading spot-check | Read the 5 lowest baseline cases: output, grader explanation and gold. Classify every zero as harness error or a real verdict. Take harness errors out of the denominator. Check the grader reads what the flow wrote and nothing outside the fixture can flip it.                                                                                                                                                                                    | The gold or the rubric is wrong. Fix it, re-grade the stored outputs in place, and re-check.                                                    |
| Grader isolation   | The model must not reach gold. Go evals: only `Grade` sees `Gold` (`backend/evals/evals.go`). Ask: the fixture's gold CQs are injected as `cq.<id>` items in `draft_json` (`crates/eval/src/ask/mod.rs`), and `cq_queries` in `crates/ask/src/context.rs` prints the typed queries each one's path makes.                                                                                                                                             | The CQ set is scored as held-out. Report it apart, or strip `cq.*`, and climb on `vague`, `out_of_scope`, E3, `documents_live` or guide cases.  |
| Build variance     | Only where the lever builds an artifact the score reads: an extraction prompt → a load → Ask over it, a drafting turn → a version → a load. Rebuild the baseline artifact 2–3 times with the lever unchanged and calls going live, then score each build the same way. The spread is the floor a one-edit effect must clear.                                                                                                                          | The spread exceeds a plausible one-edit effect. Then build K times per variant and compare pooled means, or move the lever closer to the score. |

Build-variance traps:

- `agent-eval saved-load` without `--max-usd` asks nothing (a document needing a call fails), so a replay of an unchanged prompt has zero spread and proves nothing.
- Force live calls: a fresh `--responses` store for the `extract` binary (`crates/extraction`, default `.extraction/responses.redb`), or `saved-load --max-usd` on a copy of the load whose `manifest.json` lists no `artifacts` for its documents. There is no flag for that.
- The Sonnet verifier pair's verdicts already differ on 9–18 of 110 claims between repeats, and adding one claim to a batch flips others (`bench/RESULTS.md`, E4 note). Expect a build floor well above rescore noise.

Floors already measured (re-measure; don't reuse blindly):

| Flow                                    | Floor                                      | Source                                                        |
| --------------------------------------- | ------------------------------------------ | ------------------------------------------------------------- |
| Extraction F1, Re-DocRED and DWIE pilot | ±0.006                                     | engine `bench/RESULTS.md` l.61-62                             |
| Extraction F1, BioRED pilot             | ±0.05                                      | same                                                          |
| Ask hero question                       | right pick 4 of 6 cold repeats (GTM guide) | foundry-guides `gtm/usage-based-expansion/verified/cold.json` |

Pick the slice with the most signal per dollar: the lever drives it (disable it and the score drops), it is calm at small R, and you can see why it moved (graded tool traces over a judge's bare verdict).

## Step 3: state, split, baseline

### Layout

Keep the original layout; `../scripts/build-report-lite.mjs` reads it exactly:

```
.claude/hillclimb/<flow>/
  _state.json  metrics.md  narrative.md  trajectory/scores.tsv
  baseline/{results.jsonl, summary.json, errors.jsonl, progress.txt, traces/<id>_rep<k>.json}
  v<N>/{change.md, change.patch, <artifact snapshot>, results.jsonl, summary.json, errors.jsonl, traces/}
```

- **Go evals** (`foundry-evals`) write these files natively into `--out`. Point `--out` at `<flow>/v<N>`. The report builder writes `trajectory/scores.tsv`.
- **Engine and other harnesses** write their own shapes. Convert with `../scripts/adapters/<harness>.mjs` (one per harness, listed in SKILL.md). The Rust evals `agent-eval assess`, `agent-eval titles` and `agent-eval run --hillclimb DIR` (must_ask included) write rows natively through `crates/eval/src/hillclimb.rs`.

### Git hygiene

- `.gitignore` has no entry for `.claude/`. Before the baseline, ask the user to add `/.claude/hillclimb/`: nothing under it is committed (`../../foundry-eval/references/build.md`, What to keep).
- Never commit traces that hold customer text (saved loads, exported questions, prod spot-check labels); those stay in S3 (`extraction-bench-20261015-d054c9`, us-west-1). Go evals' invented cases sit in `backend/evals/<name>/testdata/`.

### `_state.json`, Foundry fields

- `goal`: the target, its direction, and the metrics to hold. Add `cost_usd` or `latency_s` to `perf_fields` whenever cost or latency is the goal.
- `harness_paths`: the eval's own files only, never the lever.
  - For `titles`: `backend/evals/titles/` with its `testdata/cases.json`, the shared `backend/evals/` packages (`runner`, `tape`, `models`, `evals.go`) and `backend/cmd/foundry-evals/titles.go`.
  - The lever (`backend/agent/title.go`) is production code the eval calls, so it must stay out of this list.
- `harness_sha`: copy it from the baseline's `summary.json`. Pass it as `--expect-harness <sha>` every round; the CLI exits 2 on a mismatch.
  - The engine CLI has no such gate. Record `git -C $OW diff --stat crates/eval` per round instead.
- `fingerprint`, re-checked before every round. A change means re-baseline:
  - the FW and OW commits;
  - the contract version (`backend/ontologyagent/contract.go`, `crates/agent/src/turn.rs`; 4.40.0 on both today);
  - the lever's version marker;
  - the Helix image (`ghcr.io/helixdb/helixdb:a29a8d4`, the engine bench scripts' default);
  - the model;
  - the tape file's sha256.
- `split_seed`, `train_ids`, `test_ids`: ids exactly as `prompt_id` appears in the rows.

### Split

- Draw at random, stratified by `tags[0]`, with a recorded seed. Never split by baseline score.
- `tags[0]` is the case stratum in Go evals (review-advice: `tied-candidates`, `value-majority`, `value-split-dated`, `few-quotes`, `injection-in-quote`, `wrong-entity-quote`), the question set in `agent-eval ask` (`cq`, `vague`, `out_of_scope`), and whatever the adapter sets for E3.
- ~40 cases → 20 train / 20 test is the floor for a split. Below that, score the whole set and label results **directional**.
- After the baseline, train and test means must agree within noise. If not, re-draw once, then freeze the split.

### Baseline

- Run the full set at the chosen R and record the fingerprint with it.
- When time or environment separates a round from the baseline, run a no-change control beside the candidate and gate against the control. For a build flow, the control rebuilds the artifact too.

## Step 4: one round

**Analyze → de-fluff → apply → gate → run → record → decide.**

### Analyze (fresh subagent each round)

Hand the analyzer only:

- the exact `v<N-1>/traces/<id>_rep<k>.json` paths whose ids are in `train_ids` (list them, or copy them to scratch);
- the train rows of `results.jsonl` and `trajectory/scores.tsv`;
- the current lever file and its version marker;
- the scope and off-limits lists;
- the target, guardrails and noise floor.

Brief, in short:

> Target `<metric>` (`<higher|lower>`), hold `<guardrails>`, floor ±`<X>`. Read train only. Name the **one** behavior that costs the most, how many cases show it, and the most it can gain. Propose one root-cause change as a unified diff against the real repo path. Every hunk serves that behavior. Quote each cited trace line verbatim with its path. Describe the behavior, never paste case nouns. Name the cases a removal may regress. If a full fix lands inside the floor, say so instead of proposing.

Foundry steers to pass along:

- **Prompts with version markers** cost a bump per shipped change. Batch thinking, not edits:
  - extraction's `PROMPT_VERSION` "9" in `crates/extraction/src/prompt.rs`, pinned with a hash of the prompts by its test;
  - Founder's `assistant-25` in `backend/agent/prompt.go`, asserted as a string in the agent package's tests;
  - review advice's `review-advice-2` in `backend/reviewadvice/prompt.go`, stored with each answer (no pin test).
- **Ask has no prompt-version constant.** Any edit to `context.rs`, the tool descriptions or the profile text stales every tape.
- **Constants carry doctests** (Ask's `EFFORT`, `MAX_TOKENS` in `crates/ask/src/run.rs`). A change edits the doctest in the same patch.

### De-fluff, then apply

- Cut platitudes, restated defaults and advice with no operational content.
- Apply to the real file. Save `v<N>/change.patch` against repo paths and snapshot the post-change artifact into `v<N>/`.
- If the patch touches a harness path, stop and show the user the diff.

### Gates before the full pass

| Gate           | Cost   | Check                                                                                                                                             |
| -------------- | ------ | ------------------------------------------------------------------------------------------------------------------------------------------------- |
| Premise probe  | 1 case | A config lever (`--model`, effort, `max_tokens`, a cap) is accepted and shows in the row's `model` and `usage`.                                   |
| Resolved scope | 0      | The runner's printed cases × reps × model × estimated $ matches the plan. A mismatch is a stop.                                                   |
| Canary         | 1 case | Error and latency profile match baseline before an unattended pass.                                                                               |
| Spend          | 0      | `--max-usd` is set (Go CLI; agent-eval where the subcommand has it: `ask` has only the per-question `--limit-usd`) and fits the approved ceiling. |

### Run on EC2, in the background

Keep the session free. Launch one `Bash` call with `run_in_background: true` and `timeout: 7200000`. The call is the runner itself, not a subagent:

```
ssh -o ServerAliveInterval=60 ubuntu@$BOX 'cd /home/ubuntu/work/helix-foundry/backend && \
  go run ./cmd/foundry-evals <eval> --out /home/ubuntu/hc/<flow>/v<N> --reps 3 \
  --concurrency 8 --tape /home/ubuntu/hc/<flow>/tape.jsonl --max-usd <X> \
  --expect-harness <sha> >> /home/ubuntu/hc/<flow>/v<N>/run.log 2>&1'
```

- Engine flows run the matching `agent-eval` command from `/home/ubuntu/work/ontology`, then the adapter.
- Before the first unattended round, show the user this exact command and ask them to allow it for the session. That allowlist entry is the loop's security boundary, so keep it to this one command. Never pass a harness-approval flag in an unattended round.
- "How is it going?" gets one line from `progress.txt`.
- On exit, verify on disk: `results.jsonl` has n × R rows (Go: less the slots still unscored, which `errors.jsonl` lists and a re-launch runs again; its `interrupted` lines only keep spend), and `summary.json` exists. Don't report a score until every case has landed.
- Rows short, or the ssh dropped? Re-launch the same command into the same `--out`. The Go runner resumes at (case, rep) from `results.jsonl`, and refuses (exit 2) an `--out` whose `run.json` names another eval, harness, cases file, role, provider or model; engine stores replay what is already recorded.
- An error profile grossly unlike baseline's voids the round: re-run it, don't compare it.
- Build the report on the box: `node .claude/skills/foundry-hillclimb/scripts/build-report-lite.mjs .claude/hillclimb/<flow>/`. Then rsync the flow dir back.
- Copy `v<N>/` to S3 if the box may go. Terminate the box when the loop ends (ec2.md); never leave it running.

### Record

- Update `_state.json`, `best` and the status table at the top of `narrative.md`. Then rewrite the narrative paragraph wholesale.
- Chat gets one line: `v3 test 0.71 → 0.76 (±0.05), change: <one line>`, then the report path.
- Every metric behind a recommendation must be on the rows, in the status table or in `metrics.md` before you recommend. One computed in a scratch script goes into the grader, then re-grade every variant.
- Cost: Go rows carry `cost_usd` (catalog price, tape answers included) and `billed_usd` (live calls only), priced by `ai.Catalog` (`backend/ai/catalog.go`). Engine rows price `usage` with `contract/ontology_agent/catalog.json`. Cumulative spend = Σ billed over all `results.jsonl` plus failed attempts in `errors.jsonl`.
- Re-apply the Step 0.5 checks to the new row. A `$0.00` `cost_usd`, a `0.0s` latency or a missing `usage` field is a runner or adapter bug (a replay's `billed_usd` is 0 by design).
- Track an engagement column apart from the score (Founder routing: `helix_foundry_ask` share of first calls; Ask: reads per question; review advice: abstain rate). A score that moved while engagement didn't is suspect.
- A judge-graded jump bigger than the change explains gets a `suspicious` line in `summary.json` (added after the run ends) and a hand check. The judges: E3's is GPT-6.1 Sol (`crates/eval/src/judge.rs`); `guide-grade` and the voice eval default to Anthropic models (`claude-opus-5-5`, `claude-haiku-5-5`).

### Decide

- Train up, test flat: overfit. Revert.
- Train down: revert before stacking.
- Train down, test up: noise until a second run repeats it.
- Ties go to the later round.
- Plateau means K ≥ 3 rounds inside noise, or a guardrail regresses. To tighten a CI, append reps to both variants; Go tapes key on the rep, so new reps are live calls.
- The budget is a guide: near it with the score still climbing, offer to extend rather than stop.

## Step 4.5: when it stalls, sort the failures

Two or three rounds inside the noise band → spend one round bucketing every train failure. Use a fresh analyzer with the same isolation.

| Bucket       | Foundry tell                                                                                                                                                                                                                                                                                                   | Do instead                                                                                                                                                                                                  |
| ------------ | -------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- | ----------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| Prompt gap   | The lever lacks a rule or a fact the model needed.                                                                                                                                                                                                                                                             | Keep climbing.                                                                                                                                                                                              |
| Artifact gap | The ontology or load lacks the type, link, property or document fact. Ask searched and found nothing; a draft never mapped the table.                                                                                                                                                                          | Not this lever. Change target to drafting or extraction, or fix the fixture.                                                                                                                                |
| Grader       | The output is right but marked wrong. Check: titles gold that `CleanTitle`'s limits can't produce, a guide Key's ambiguous decoy, Re-DocRED gold (28% of a sample of 40 "wrong" facts were right).                                                                                                             | Fix it, re-grade every variant from stored outputs (Go graders are pure; E3 verdicts cache in `judge.jsonl` beside the tapes, `guide-grade`'s in its `--verdicts` file), and compare rankings before/after. |
| Harness      | Eval defaults differ from prod, or infra zeros. `agent-eval ask` sends no `max_reads` unless `--limit-reads 12` (prod 12, `backend/config/config.go:2876`); `helix_query` fails against `127.0.0.1:9` without `--helix-url`; no style unless `--style`; Stale or `NotRecorded` scored as zero.                 | Fix the harness, take errors out of the denominator, set the scrub rule before comparing.                                                                                                                   |
| Structural   | The engine or loop caps bind. Ask: `MAX_TOKENS` 16,000, `EFFORT` Medium, 20 steps, $0.50, 240 s (`crates/ask/src/run.rs`). Founder: `maxCallsPerReply` 8 and `maxAsksPerTurn` 3 (`backend/agent/loop.go`). Extraction: `ACCEPT` 0.9 / `REVIEW` 0.6 (`crates/extraction/src/support.rs`) and batch composition. | Change the structure or the cap (levers.md says what each stales), or route around it.                                                                                                                      |
| Variance     | Identical-code flips match the round delta.                                                                                                                                                                                                                                                                    | Report best-so-far; offer reps or a new target.                                                                                                                                                             |

- Write the bucket counts to `v<N>/change.md` in place of a diff.
- A tail of many small, independent gaps gets one breadth pass, the only time a round bundles fixes.
- One bucket that resists three rounds of correct-looking content: re-read its rubric first.

## Step 5: report

- Put the repo at the winning round.
- **Headline**: test baseline → winner, each with a 95% CI (bootstrap over cases, reps pooled per case), and a paired delta. Overlapping or non-significant: say so and recommend not merging.
- Regenerate `report.html` with `../scripts/build-report-lite.mjs`. Rewrite `narrative.md` as the final table plus four parts: Recommended change, Versus baseline, Why trust this, What else was tried.
- Text report (PR body or markdown):
  - the per-round table with train and test side by side, only deltas that clear noise highlighted;
  - each applied change tagged `[REQUIRED]` or `[TUNE]` with its one-line why;
  - the failure taxonomy (refusal, harness or serving, timeout, real miss);
  - 2–3 before/after trace pairs;
  - next levers.
- **Second provider**: Foundry flows run on owners' own keys too (`backend/ai/catalog.go` `Suggested`). Re-run the winner once on a second provider where workspaces use one, and report per model.
- Offer to commit the eval and cases. Never commit traces holding customer text.
- If cost or latency still matters, point to `cost-latency.md`.

## Shipping a winner

A test win is not shipped until all of these are done. Exact files per target are in `levers.md`.

1. **Bump the version marker** and the tests that pin it in the same commit. The exception is Ask: it has no marker, and its tapes are the guard.
2. **Update goldens and doctests** the change moves.
3. **Re-record the tapes and calibrations it stales**, with the user's approval of the spend. Re-pin E3's tapes with `bench/e3_tapes.py pin s3://BUCKET/KEY.tar.gz`. Re-record Go tapes by running the CLI with `--tape` and without `--replay`.
4. **Bump the contract in lockstep** if a request field changed: the vendored schemas, the Go mirror and the engine, the same version on both sides.
5. **Release images and bump the hosted pin.**
   - Engine changes ship as a new `ontology-agent` image.
   - Backend changes ship through the hosted pin bump in helix-hyperscale.
   - A local release updates `local/compose.yaml` `x-images`: tag and digest together.
6. **Re-read cost:** an extraction prompt bump re-reads every document on the next load.

## Foundry failure modes

- Climbing on CQ questions Ask was shown the worked queries for.
- Replaying stale tapes and reading Stale or `NotRecorded` as model failures.
- Comparing one build per variant when the lever builds a load.
- Putting the lever file in `harness_paths`, so every round stops at the gate. Or leaving the eval files out, so nothing stops.
- An Ask prompt edit with no plan to re-record: every replay goes stale, and each round costs a live run.
- Leaving the box up, or committing `.claude/hillclimb/` traces.
