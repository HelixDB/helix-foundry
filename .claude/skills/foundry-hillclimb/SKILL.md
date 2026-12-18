---
name: foundry-hillclimb
description: Iteratively improve a Helix Foundry model flow (Ask/the Analyst, extraction and the verifier, the drafting Turn and its question rounds, Founder, review advice, titles, company research, suggestions, Assess, the Decisions agents) by changing its prompt, tools, model, effort or code against an eval, one change a round, judged on a held-out test split; also cost and latency climbs (model, effort, caching, max_tokens, caps) that hold quality. Use when asked to hillclimb, hill-climb, tune, optimize or improve a Foundry prompt, tool description or flow against an eval, to compare models or efforts on one, or to make one cheaper or faster.
---

# Hillclimb a Foundry model flow

Run the eval, read the train failures, make one root-cause change, run again, repeat until it plateaus or the budget runs out. The result is the **test-split delta, baseline vs winner, with a CI**. Train gains are process.

| Read                                                                | For                                                          |
| ------------------------------------------------------------------- | ------------------------------------------------------------ |
| [references/loop.md](references/loop.md)                            | every step in detail: proofs, analyzer brief, gates, report  |
| [references/levers.md](references/levers.md)                        | per target: what may change, marker, what it stales, ships   |
| [references/cost-latency.md](references/cost-latency.md)            | cost or latency goals: measured costs, search order, gates   |
| `../foundry-eval/references/targets/<flow>.md`                      | the flow: code path, evals, commands, ground truth, gotchas  |
| [runner-contract.md](../foundry-eval/references/runner-contract.md) | row shape, summary, errors, resume, exit codes               |
| [ec2.md](../foundry-eval/references/ec2.md)                         | the box: launch, keys, containers, background runs, teardown |

Rules that hold throughout:

- **No paid call without the user's yes on the spend.** Replays and rescoring are free; recording is not.
- **Build, test and run on EC2 only** (`ec2-dev-box` skill, then ec2.md). Never on the laptop. Cargo test builds on a c8g.2xlarge need `-j 2`: the linker OOMs otherwise.
- **The outer session reads scores only.** Transcripts go to a fresh analyzer subagent, train split only.
- **User-facing messages stay short:** what ran, the score, the next change, the report path.

## Step 0: a runnable eval exists

- Find the flow's runner in the table below. None, or it doesn't measure the outcome you want to move: **stop** and run the `foundry-eval` skill first (`../foundry-eval/SKILL.md`), then come back with a baseline.
- Know how it retries: score strict per attempt, and make sure retried attempts count in cost (`foundry-evals` rows carry `retries`; usage includes failed attempts).

## Step 0.5: prove it can be climbed

Every proof must pass before round 1; a failure is a stop. Detail and Foundry traps: [loop.md, Step 0.5](references/loop.md#step-05-prove-the-eval-can-be-climbed).

| Proof              | Short form                                                                                                                                 |
| ------------------ | ------------------------------------------------------------------------------------------------------------------------------------------ |
| Noise floor        | Baseline at R ≥ 3. Paired 95% CI half-width at n × R next to the headroom and the smallest gain the user would ship.                       |
| Wiring             | A trivial lever edit must turn replays into `not_recorded` (Go) / `NotRecorded` or Stale (engine). Still replaying: the lever isn't wired. |
| Served model       | One approved live smoke case. Go rows' `model` is the binding's (`meta.model_source: "binding"`): check the served model at the provider.  |
| Headline recompute | Recompute from `results.jsonl` with `jq`, not from `summary.json`. n = cases × reps less error and truncated rows.                         |
| Grading spot-check | Read the 5 lowest cases: output, explanation, gold. Fix wrong gold, re-grade stored outputs.                                               |
| Grader isolation   | The model never sees gold. Ask's CQ set is contaminated (`cq.*` items): report it apart.                                                   |
| Build variance     | Lever builds what is scored (extraction → load → Ask, draft → version → load): rebuild 2–3 times live; the spread is the floor.            |

## Step 1: goal, levers, off-limits

Ask, with a recommended default each:

1. **Goal:** raise `<metric>` / cut cost / cut latency / move to `<model>` and recover `<metric>`. Every other recorded metric becomes a guardrail. Cost or latency: put `cost_usd` / `latency_s` in `perf_fields`.
2. **Levers:** prompt, tool descriptions, model per role, effort, `max_tokens`, caps, loop code. Each has a version marker and stales something: [levers.md](references/levers.md).
3. **Off-limits** (hard constraints, always):
   - graders, cases, gold and the eval's own files;
   - parsers and checks the grader calls (`agent.CleanTitle`, `reviewadvice.Parse` / `Sanitize` / `Settles`, `suggest.Parse`, `companyresearch.ParseResearch` / `ParseGoal`): loosening one raises the score with the model unchanged;
   - each target's own list in levers.md (Ask's E3 `ASK_MODEL`, extraction's `ACCEPT` / `REVIEW`, Founder's `autoRun`, …).
4. **Harness paths:** the eval's files only, never the lever. They go in `_state.json.harness_paths`.

## Step 2: budget, stopping, plan approval

**Cost from measured numbers, not guesses:**

1. One pass = Σ `usage` over a results file, priced from `contract/ontology_agent/catalog.json` (engine) or `ai.Catalog` (`backend/ai/catalog.go`, Go rows' `cost_usd`). Measured figures: [cost-latency.md, What is already measured](references/cost-latency.md#what-is-already-measured).
2. The Go evals and `agent-eval assess` / `titles` have **no tapes and no measured cost yet**. Get one from a 3-case live smoke (approved), or label the figure an estimate.
3. Time a real pass on the box; don't estimate seconds.
4. Present `(rounds + 1) × R × $per-pass`, plus rounds' analysis. Get a ceiling. Every runner gets `--max-usd` (Go always; `agent-eval` where the subcommand has it).

**Stopping** (also the check-in cadence):

- **Until plateau** (recommended): stop after K ≥ 3 rounds inside noise, or a guardrail regresses. Delta must exceed the noise floor.
- **One round at a time**, or **N rounds**.
- Cost or latency goals use cost-latency.md's search order, adoption gates and stopping rules instead. Register the gates in the plan.

**Plan sign-off** before touching files: one message with

- a scope table, "will change" vs "won't touch";
- who applies changes (`approve_each_round`: default you apply, the user reviews; recommend per-round approval for customer-facing copy);
- the budget, stop rule, harness paths and runner command;
- a short approach paragraph.

No round 1 without a clear yes.

## Step 3: state, split, baseline

State lives in `.claude/hillclimb/<flow>/`. Ask the user to add `/.claude/hillclimb/` to `.gitignore` first: it has no entry, rows carry each case's `prompt` and traces may hold customer text. Nothing under it is committed.

```
.claude/hillclimb/<flow>/
  _state.json  metrics.md  narrative.md  trajectory/scores.tsv
  baseline/{results.jsonl, summary.json, errors.jsonl, progress.txt, traces/<id>_rep<k>.json}
  v<N>/{change.md, change.patch, <artifact snapshot>, results.jsonl, summary.json, errors.jsonl, traces/}
```

`_state.json` fields:

| Field                                 | Holds                                                                                                                               |
| ------------------------------------- | ----------------------------------------------------------------------------------------------------------------------------------- |
| `goal`                                | `{target, direction, hold[]}` from Step 1                                                                                           |
| `current_round`, `reps`, `best`       | `best = {round, test_score}`; round 0 is the baseline                                                                               |
| `approve_each_round`                  | Step 2's choice                                                                                                                     |
| `split_seed`, `train_ids`, `test_ids` | ids exactly as `prompt_id` appears in the rows                                                                                      |
| `harness_paths`, `harness_sha`        | eval files only; `harness_sha` copied from the baseline's `summary.json` (Go). Engine: record `git -C $OW diff --stat crates/eval`. |
| `fingerprint`                         | FW and OW commits, contract version, lever marker, Helix image, model, tape sha256. Any change: re-baseline.                        |
| `metrics`, `perf_fields`, `prices`    | optional report overrides; first `binary` metric is the headline                                                                    |

**Split:** random, stratified by `tags[0]`, seed recorded, never by score. ~40 cases → 20 train / 20 test is the floor; below it, score everything and call results **directional**. Train and test baseline means must agree within noise, else re-draw once, then freeze.

**Baseline:** the full set at the chosen R, fingerprint recorded. Separated in time or environment from a round: run a no-change control beside it.

## Step 4: one round

1. **Analyze** (fresh subagent): hand it only the train traces' paths, train rows, `scores.tsv`, the lever file and marker, scope, off-limits, target, guardrails, floor. It names the **one** costliest behavior and proposes **one root-cause change** as a diff against the real path. Brief: [loop.md, Analyze](references/loop.md#analyze-fresh-subagent-each-round).
2. **De-fluff and apply.** Cut platitudes. Apply to the real file; save `v<N>/change.patch` and `change.md`. A patch touching a harness path: stop, show the user.
3. **Gates:** premise probe (1 case), resolved scope, canary, `--max-usd` set. [loop.md, Gates](references/loop.md#gates-before-the-full-pass).
4. **Run on the box in the background:** one `Bash` call, `run_in_background: true`, `timeout: 7200000`, the runner itself over ssh (not a subagent). Exact command: [loop.md, Run on EC2](references/loop.md#run-on-ec2-in-the-background). Before the first unattended round, have the user allow that one command. "How is it going?" gets one line of `progress.txt`. Rows short or ssh dropped: re-launch the same command; it resumes.
5. **Record:** verify n × R rows on disk, then update `_state.json`, `best` and `narrative.md`. Track an engagement column beside the score. Chat gets one line: `v3 test 0.71 → 0.76 (±0.05), change: <one line>`.
6. **Report** on the box, then rsync the flow dir back:
   `node .claude/skills/foundry-hillclimb/scripts/build-report-lite.mjs .claude/hillclimb/<flow>/` (writes `report.html` and `trajectory/scores.tsv`).
7. **Decide:** train up, test flat → overfit, revert. Train down → revert before stacking. Ties go to the later round.

## Step 4.5: when it stalls

Two or three rounds inside noise → one round sorting every train failure into a bucket: prompt gap, artifact gap, grader, harness, structural cap, variance. Each bucket's Foundry tell and what to do: [loop.md, Step 4.5](references/loop.md#step-45-when-it-stalls-sort-the-failures). Write counts to `v<N>/change.md` in place of a diff.

## Step 5: report and ship

- Repo at the winning round.
- **Headline:** test baseline → winner, each with a 95% CI (bootstrap over cases, reps pooled per case), plus the paired delta. Not significant: say so and recommend not merging.
- Regenerate `report.html`; rewrite `narrative.md` as the final table plus Recommended change, Versus baseline, Why trust this, What else was tried.
- Re-run the winner once on a second provider where workspaces use one (`backend/ai/catalog.go` `Suggested`).
- **What shipping takes** (list it in the report, exact files per target in levers.md): bump the version marker and its pin test; update goldens and doctests; re-record stale tapes (paid, approved); bump the contract in lockstep if a request field changed; release the `ontology-agent` image and/or bump the hosted pin; note re-read cost (an extraction prompt bump re-reads every document). [loop.md, Shipping a winner](references/loop.md#shipping-a-winner).
- Offer to commit the eval and cases. Never commit traces with customer text.

## Runners per flow

Commands run on the box. Go from `backend/`; `agent-eval` from the ontology repo (`cargo run -j 2 -p eval --bin agent-eval --`, or the release binary). Full commands and flags: each target file.

**Native** (write hillclimb rows into `--out` / `--hillclimb` themselves):

| Flow                      | Runner                                                                                                                                                 | Notes                                                              |
| ------------------------- | ------------------------------------------------------------------------------------------------------------------------------------------------------ | ------------------------------------------------------------------ |
| Founder thread titles     | `go run ./cmd/foundry-evals titles --out V --max-usd X [--reps N] [--tape F] [--replay]`                                                               | extract role; 58 cases                                             |
| Founder first tool        | `go run ./cmd/foundry-evals founder-routing …`                                                                                                         | founder role; 58 cases                                             |
| Review advice             | `go run ./cmd/foundry-evals review-advice …`                                                                                                           | verify role; 42 cases                                              |
| Company research          | `go run ./cmd/foundry-evals company-research …`                                                                                                        | extract role; 46 cases                                             |
| Agent suggestions         | `go run ./cmd/foundry-evals suggestions …`                                                                                                             | extract role; 45 cases                                             |
| Drafting (incl. must_ask) | `agent-eval run --fixture FIX --runs N --out OUT --agent BIN --hillclimb V`; scorer change: `agent-eval rescore --fixture FIX --out OUT --hillclimb V` | one `--out` per `--hillclimb` V (drafting.md Gotchas)              |
| Assess                    | `agent-eval assess --out V [--reps N] [--only IDS] [--model M]`; record: `--record --max-usd X`                                                        | replays `crates/eval/tapes/assess/rep-<k>.redb`; none recorded yet |
| Generation titles         | `agent-eval titles --out V …`, same flags as assess                                                                                                    | tapes `crates/eval/tapes/titles/`; none recorded yet               |

`foundry-evals` flags: `--model`, `--provider`, `--concurrency`, `--timeout`, `--only`, `--cases`, `--expect-harness SHA` (exit 2 on mismatch), `--progress`. `go run ./cmd/foundry-evals --help` lists them; `list` names the evals. Exit 1 means some slots unscored: re-run to resume. Exit 2 also refuses an `--out` holding another run's rows (`run.json`): each variant takes its own.

**Adapters** (`scripts/adapters/*.mjs`, Node only, no deps). All take `--out V [--reps-from IN2,…] [--force]`; harness errors become `status: "error"` rows and `errors.jsonl`, never zeros.

| Flow                                      | Harness output                                                                                                  | Adapter                                                                     |
| ----------------------------------------- | --------------------------------------------------------------------------------------------------------------- | --------------------------------------------------------------------------- |
| Ask, fixture questions                    | `agent-eval ask --fixture FIX --out DIR` → `DIR/results.json`                                                   | `agent-eval-ask.mjs DIR/results.json --out V` (tags `cq` rows contaminated) |
| Ask, E3 temporal                          | `agent-eval ask-quality --set story > report.json`                                                              | `ask-quality.mjs report.json --out V [--questions …/gold/questions.json]`   |
| Ask, documents                            | `cargo test -j 2 -p ask --test documents_live -- --ignored --nocapture` output, or `crates/ask/tests/recorded/` | `documents-live.mjs LINES --out V`                                          |
| Drafting, runs without `--hillclimb`      | `agent-eval run --out OUT`                                                                                      | `agent-eval-run.mjs OUT --fixture FIX --out V`                              |
| Founder voice                             | `VOICE_EVAL_OUT=F go test -tags voiceeval -run TestVoice -v ./agent`                                            | `voice-eval.mjs F --out V [--model M]`                                      |
| Decisions (`decisions-access`, read only) | `go run ./cmd/findings-eval gates\|swarm\|hunter\|drafts\|precision\|replay` output                             | `findings-eval.mjs OUT.txt --out V`                                         |

- Run adapters as `node .claude/skills/foundry-hillclimb/scripts/adapters/<name>.mjs …` from the repo root. Tests: `node --test '.claude/skills/foundry-hillclimb/scripts/adapters/*.test.mjs'` (the glob is required on Node 24).
- **Extraction** has no row writer or adapter yet: `score.py` writes run-level metrics only. Write one on `adapters/lib.mjs` (runner-contract.md, Adapters must), or treat each full run as one sample and repeat runs (extraction.md §3).
- Each adapter's header says which harness fields it reads and what it counts as a harness error.
