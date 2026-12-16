# Eval audit: is this Foundry eval sound?

Use this list three times: as build requirements while you write an eval (`build.md`), as a check of an eval you inherit, and once more before the first paid pass and before round 1 of a climb (`../../foundry-hillclimb/references/loop.md`). In Foundry, a surprising score is usually an eval bug, not a model fact. Read the eval's code, config and data, not its README.

Paths: `crates/…` and `bench/…` are the engine (ontology repo). `backend/…` and `src/…` are helix-foundry. Decisions paths are the decisions-access tree (read only). Each flow's own traps are in `targets/<flow>.md`, and the row and file contract is in `runner-contract.md`.

**Step 0: make it run.** Run it end to end on 3 to 5 cases, or find a fresh results file. Run on the EC2 box (`ec2.md`), never on the laptop. Replay first where a response store or tapes exist (`--replay`, $0). A live pass needs the user's yes.

## Quick audit

| Check                              | How                                                                   | Command (engine unless noted)                                                                                     |
| ---------------------------------- | --------------------------------------------------------------------- | ----------------------------------------------------------------------------------------------------------------- |
| Runs at all                        | replay a few cases (needs an earlier run's store)                     | `agent-eval ask --fixture FIX --out OUT --questions q.json --replay`                                              |
| Tapes match the code               | every `NotRecorded` or `Stale` is a changed request, not a model miss | `python3 -I bench/e3_tapes.py fetch`, then `agent-eval ask-quality --set story`                                   |
| CQ contamination                   | score the `cq` set apart from vague, out_of_scope and the hard sets   | `agent-eval ask … --questions bench/ask/hard/orders.json`                                                         |
| Eval vs production limits          | diff the eval's limits against `foundry.ask`                          | `grep -n 'MaxReads:' backend/config/config.go` (foundry); `--limit-reads 12`                                      |
| helix_query is live                | pass a real Helix, else every call fails                              | `agent-eval ask … --helix-url http://localhost:6969`                                                              |
| Contract pin                       | the two versions must be equal                                        | `grep 'ContractVersion =' backend/ontologyagent/contract.go`; `grep 'CONTRACT_VERSION:' crates/agent/src/turn.rs` |
| Frozen graders still pass          | re-grade committed answers at $0                                      | `cargo test -j 2 -p ask --test documents_live`                                                                    |
| Grade a live run on frozen graders | held-out gate included                                                | `DOCUMENTS_LIVE_RECORDED=live.jsonl cargo test -j 2 -p ask --test documents_live recorded -- --nocapture`         |
| Harness unchanged between arms     | `harness_sha` in `summary.json` (Go evals; a mismatch exits 2)        | `go run ./cmd/foundry-evals <eval> --out DIR --replay --expect-harness SHA` (foundry `backend/`)                  |
| Headline recomputes                | mean over scored rows only (`M` = the metric)                         | the `jq` line under this table                                                                                    |
| Decisions floats                   | run on amd64 (CI or an x86 box)                                       | `go test ./backend/findings/... ./backend/cmd/findings-eval/...` (decisions-access, read only)                    |

Headline, over the rows the report scores (Go `truncated` and Rust `error` rows left out): `jq -s '[.[]|select((.status // "ok") == "ok")|.grade.M]|add/length' results.jsonl`

## 1. Task design

**Auditing a set at scale**

- Tier 1, all cases by script: duplicates, `tags[0]` balance, length spread, schema errors.
- Tier 2, close-read 20 to 50 cases stratified by `tags[0]`. Ask the user to read five too: this is the build's inputs sign-off.
- Tier 3, one cheap model call per case: ambiguous, gold suspect, answerable from memory, grader too strict or too lenient, cheatable. It is paid: give the estimate ("N cases, ~$X") and ask first. Cluster the flags and cite case ids.

**Per-case checks**

- Two experts would agree on pass or fail.
- The gold answer passes the grader. A case at 0% on every variant is usually broken, not hard.
- Re-derive ten gold answers by hand.
- Tag where the gold came from: by construction, hand-written, or a model (name it). Never use model A's output as gold for A vs B.
- A trivial baseline (always `cannot_answer`, majority class) must score low.
- The answer must not be visible to the model: prompt, tool text, draft items, files.
- Synthetic subjects, so the model can't answer from memory.
- Hard because of the problem, not the wording. Agent cases give the symptom a user would report, not the investigation.
- Both directions: "answers when it can" needs "declines when it can't".
- Headroom: a baseline near 95% can't discriminate; near 0% is a bug more often than hard.
- Inverted items (a weak variant beats a strong one) are bugs until shown otherwise.
- For generated cases, fix the generator and regenerate. Don't hand-patch items.

**Foundry traps**

- **CQ contamination (Ask).** `agent-eval ask` writes each gold CQ into `draft_json` as item `cq.<id>` (`crates/eval/src/ask/mod.rs` ~356-385), for every question, `--questions` files included. `cq_queries()` (`crates/ask/src/context.rs:903`) prints each with its worked typed query, and ROLE tells the model to plan from the nearest one (l.39-40). The `cq` set therefore measures copying.
  - Report `cq` apart. Vague, out_of_scope and `bench/ask/hard/*.json` still see the CQs, but their gold isn't a CQ's answer.
  - Before calling E3, documents_live or guide-ask clean, check whether their requests carry `cq.*` items.
  - `valid_at` drops the CQ section (`context.rs:504`), so as-of questions are clean of it.
- **Generated fixtures are easier than real data.** Fixture gold is exact paths over a clean graph. Real loads have held claims, several sources and decoys: one realistic hero question asked 6 times gave different picks (foundry-guides, `*/verified/cold.json`).
  - Confirm any fixture win on realistic data: `agent-eval guide-ask` over saved loads (never committed: they hold customer text), the documents_live held-out gate, or foundry-guides' verified answers.
- **Held-out sets: never tune on them.**
  - Ask: `HELD_OUT_GATE` (5 loads) in `crates/ask/tests/held_out_gate/mod.rs`.
  - Decisions (read only): `backend/api/testdata/drafts_heldout{,2,3,4}.json` with `*_intents.json`, swapped in by `FINDINGS_EVAL_DRAFTS_FILE`.
  - Extraction bench: held-out docs score 0.03 to 0.12 lower than pilot docs in the same run (`bench/RESULTS.md` l.61), so some tuning may fit the pilot.
- **must_ask was unscored until `score_round`.** `fixture.rs:283,358` loads `gold/must_ask.json`; the old `score.rs` ignored it, so earlier drafting results say nothing about question rounds. `score::score_round` (`crates/eval/src/score.rs`) now scores it, and `agent-eval run --hillclimb DIR` (or `rescore --hillclimb DIR`) writes those scores as rows: use them before you claim anything about questions. `must_ask_recall` counts blocking questions only and `must_ask_mentioned` any; a `questions.json` from before `blocking_asked` counted any question as recall, so its recall is not comparable (the adapter grades it as mentioned).
- **Model-made gold.**
  - Decisions `tests/findings/acme/labels.json`: 6 labels from plants, the other 44 from a second model (`rater`).
  - Assess verdicts are model output, never gold.
  - Public extraction gold misses facts: 28% of 40 sampled "wrong" facts were right (`bench/RESULTS.md` l.58).
  - Use a rubric or pairwise judge there, or have a human verify a sample.
- **Staleness.** Check fixture and tape dates against the prompt's history (`git log` on the prompt file). A set built before a contract field existed can't test it.

## 2. Harness design

**Plumbing is not a model failure**

- `agent-eval ask` has no errors sidecar: a question that failed counts 0 in the CQ recall average (`crates/eval/src/ask/score.rs` header: "one not answered scores 0"). Read each failure's error before counting it. The hillclimb rows (`crates/eval/src/hillclimb.rs`) put a failed attempt in `errors.jsonl` and give it `status: error` and no grade, out of every mean.
- "No answer" is not a negative answer: a crash or empty reply must not land on `cannot_answer`.
- `budget_exhausted` is a graded outcome. Report it as its own share, never as wrong.
- A reply cut at `max_tokens` is `status: truncated`. Check the longest case fits. Ask steps get 16,000 tokens, 32,000 on reissue (`crates/ask/src/run.rs:99,106`). In the workspace eval (local branch workflow-code-tools), 6 of 13 Haiku misses on Founder's loop were replies cut at 16,384.
- A stop at a call cap is not an answer: workspace-eval OpenCode runs that hit the cap showed as `answered`.
- The voice eval (`backend/agent/voice_eval_test.go`) reports and never fails. Its counts are the result.
- Retries: every attempt's usage counts. A case that passed after a retry is scored normally, not as a fail (a known gap, `runner-contract.md`): filter on `retries > 0` where that matters.

**Eval config differs from production. Diff it before you trust a transfer.** The runner must call the app's real entry point, never a re-implementation.

| Setting        | Eval default                                                                     | Production                                                                      |
| -------------- | -------------------------------------------------------------------------------- | ------------------------------------------------------------------------------- |
| `max_reads`    | none (`agent-eval ask` without `--limit-reads`)                                  | 12 (`backend/config/config.go:2876`)                                            |
| wall           | engine `DEFAULT_LIMITS` 240 s; E3 299 s (`MAX_WALL_SECS`)                        | hosted 240 s; local 299 s (`backend/cmd/foundry/foundry.yaml:148`)              |
| style          | none (`--style JSON` to set)                                                     | the workspace's answer settings                                                 |
| visibility     | none                                                                             | grantees get `visibility`; a reader of part of a load gets no documents section |
| history, focus | none                                                                             | follow-ups send history                                                         |
| helix_query    | memory store points at `http://127.0.0.1:9` (`ask/mod.rs:391`): every call fails | real Helix                                                                      |
| Founder tools  | voice eval passes name-only stubs ("A Foundry tool.", l.424)                     | real schemas                                                                    |

**Replay and tapes**

- Engine tapes (`llm::messages::Tape`) are keyed by the sha256 of the whole request body (`Request::key`); the Go `tape` (`backend/evals/tape/tape.go`) keys on the sha256 of canonical `{model, rep, n, request}` (`runner-contract.md`, Tapes). Any byte of prompt, tool text, schema or limits wording makes the step `NotRecorded`, and E3 marks it `Fared::Stale`, never a pass.
- E3 tapes were last re-recorded 2026-11-06 (`crates/eval/tapes/e3.pin.json`), and `context.rs` changed after that (last 2026-12-14). Expect Stale on the current head. A real baseline needs `--record --max-usd`.
- Replay makes only the baseline arm free. Every candidate prompt is a live recording.
- E3 refuses tapes that are pinned but not fetched, for replay and recording. After a recording, `bench/e3_tapes.py pin` and commit the pin.

**Served model**

- E3 refuses any turn not served by `ASK_MODEL`, which is `HOSTED.ask` (`crates/eval/src/ask_quality.rs:220`).
- `foundry-evals` rows record the bound model (`meta.model_source: "binding"`, `backend/evals/runner/rows.go`): `llm.Model`'s stream carries no served id, so the served model isn't recorded. Check it at the provider on a smoke case.
- Founder offers several providers per message. Name the one you mean.

**Environment**

- Workers refuse an agent of another contract version (`backend/workers/foundry-ask-worker/run.go:160`). Engine and Foundry are both at `4.40.0`; keep them equal.
- Decisions recordings are made on arm64 boxes but checked on amd64. Go on arm64 fuses multiply-adds, so some floats differ (`vr1-runbook.md` l.131). A diff that is only architecture is a code bug. Never edit a recording.
- `bench/ec2/run.sh` calls `extract` without its required `--load` (l.87). Fix it before a paid run.
- Use Helix `a29a8d4` (`bench/ec2/run.sh` `HELIX_IMAGE`), not an old bench checkout's.

**Isolation and determinism**

- One store per trial. E3 runs on memory because Helix loads are named by build time and don't replay.
- `agent-eval ask` fixes `asked_at` to the day after the gold's latest date. Keep any new case's date fixed too.
- Replays are time-sensitive only through the wall cap: a step near it is told to wrap up.
- Sort anything whose order reaches the model.
- Vary the scaffold with the model fixed (or the reverse) before blaming either.

**Runner duties** (all in `runner-contract.md`)

- Jittered backoff with retries counted per row.
- A hard per-case wall ceiling. A timeout is an error, never a zero.
- Full traces per (case, rep), with the grader's inputs and outputs.
- Reps and resume.
- A spend guard (`--max-usd`).
- Case set and grader versioned together: scores across a grader change don't compare.

**Proof: oracle and null.** Before the first full pass, run the gold answers and an empty or constant answer through the whole pipeline. The oracle must pass and the null must fail.

## 3. Metrics hygiene

- **Recompute the headline from rows.** Exclude `error` rows. Check mean vs sum, and per-rep vs per-case.
  - E3's gates count a question right by the majority of its 3 samples (`SAMPLES`), not each sample.
  - Summing CQ recall instead of averaging it makes a phantom gain.
- **Intervals the engine uses.** `Tally::wilson` in `crates/eval/src/suite.rs:483` (95% Wilson).
  - `Gate::AtLeastLower` / `AtMostUpper` pass on an interval end, not the point.
  - The site's Accept-all bar is the same idea: Wilson lower ≥ `BATCH_LOWER` 0.95 over ≥ `BATCH_LABELS` 30 labels (`src/web/areas/reviews/advice.ts:165,167`).
  - Report rates with these bounds.
- **Tokens from `usage`, never estimated.** Cost comes from the row's served model with `contract/ontology_agent/catalog.json` prices (`ai.Catalog` in Go), cache rates included. Judge cost goes in its own fields.
- **Cache.** Ask caches system and tools for 1 h, the question for 5 min (`crates/ask/src/run.rs:652,660`). A cold first arm against a warm second one skews cost and latency. Compare at the same cache-read share.
- **Latency.** Time the final successful call only. Never time a replay: replay p50 was 26.8 ms vs 5,609 ms live (`bench/RESULTS.md` l.346-347). Use `agent-eval ask-bench`.
- **Per call.** For agent loops (Ask, Founder, drafting), keep tokens and time per model call and per read, so a slow Helix read is not blamed on the model.
- Report quality next to $ and seconds, absolute numbers first.

## 4. Grader design

**Code graders: know the match rule**

- E3 `names()` (`ask_quality.rs:837`) matches gold as whole words, case, punctuation and spacing aside, and not inside another of the subject's values ("Senior Account Executive" doesn't name "Account Executive"; the value also written alone does).
- Ask CQ's looser name match needs whole words, so `7` doesn't match `[c7]` or `2027` (`score.rs` header).
- When you write a grader, make gold word-bounded and normalised the same way: dates, `4` vs `4.0`, thousands separators, a sentence around the value.
- Grade outcomes, not paths: a routing grader passes on a first tool in an allowed set, not one exact sequence. For agents that act, grade the end state.
- Give `cannot_answer` both precision and recall, or "always decline" wins. Partial credit must not make "do nothing" optimal.
- Write a wrong but plausible answer and confirm it fails.
- Cheats to close:
  - citing everything (`cite.rs` only checks each `[cN]` names a target a result of this run showed, not that it supports the claim);
  - an empty answer a lenient check accepts;
  - ground truth the model can reach (files, repo, history);
  - injection into a judge's input.
- Read about ten failures. If more than one in ten is the grader's fault, fix the grader first.
- Score atomic metrics (`{correct, cited, concise}`), not one blended number. Use fail-on-any for irreversible actions.
- A grader crash on a long output is `status: error`, not a model failure.

**LLM judges in Foundry**

| Judge                                                          | Use                            | Known issue                                                                                                                                                   |
| -------------------------------------------------------------- | ------------------------------ | ------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| Voice tone judge, claude-haiku-5-5 (`voice_eval_test.go:248`)  | Founder voice                  | Strict and noisy. Compare prompts at equal run counts, never on absolute counts.                                                                              |
| `bench/ask/judge.py`, claude-opus-5-5                          | blind pairwise of two Ask runs | One judgement per question; its docstring: a few wins either way on 20 are noise. Same family as Ask (self-preference). A/B order fixed per question by hash. |
| E3 judge `crates/eval/src/judge.rs`, `openai/gpt-6.1-sol@high` | build answers only             | Advisory. Its OpenAI key has expired (`bench/RESULTS.md` l.1787, l.5892).                                                                                     |

- **Gate:** calibrate a judge against human labels before it steers a climb: about 90% agreement on clear cases.
- Label sources (dev only): `foundry_review_labels` spot checks; `foundry_question_ratings`, 1 to 5 per answer; walk decisions.
- Test known negatives: empty, "I don't know", and a confident answer to another question. All three must fail.
- Run the judge twice on the same output. Report its variance.
- Randomise A/B. Never tell the judge which side is the baseline or reference. Tell it not to reward length. Treat candidate text as data. Use structured output.

## 5. Can it detect the change?

Check this before the first full pass and again before round 1.

- **Noise floor.** For a pass rate, about `1/sqrt(n·R)`: 25 cases × 2 reps ≈ ±14 points. Put it next to the headroom and the smallest gain worth shipping. If it is larger, say so with the numbers, then add reps, then cases, then a continuous or pairwise metric.
- **Foundry's measured noise.**
  - Verifier: 9 to 18 of 110 claims change between repeats of one batch, and adding claims to a batch flipped 16 majority verdicts (`bench/RESULTS.md` l.5348). Verifier A/Bs need repeats.
  - Extraction F1: ±0.006 on Re-DocRED and DWIE, ±0.05 on BioRED (`bench/RESULTS.md` l.62).
  - Ask on realistic data: single samples disagree. E3 uses 3; the company-evals research doc proposes k=3, pass^k.
- **Build variance.** Ask reads a load that extraction built.
  - A prompt change that touches extraction (`PROMPT_VERSION` "9", `CONTRAST_VERSION` "2", `crates/extraction/src/prompt.rs`) changes the graph Ask reads, so Ask scores move with the load.
  - Freeze the load (E3's memory loads; guide-ask replays a saved load from its artifacts at $0) and vary one layer at a time.
  - Measure Ask noise on a fixed load before you blame a prompt.
- **Split by random stratified draw on `tags[0]`, never by baseline score.** At baseline, train and test means must agree within noise; else re-draw before round 1.
- **Proof: the mechanism is wired.** Turn the lever off and confirm the score drops:
  - strip `cq.*` items: the CQ score should fall;
  - drop `--helix-url`: helix_query use should vanish;
  - remove a must_ask item: coverage should drop.

## 6. Reporting

- Write observations and suggestions. The eval's author may have reasons.
- Lead with what can flip a conclusion: plumbing scored as zeros; stale tapes read as misses; CQ contamination; reachable or model-made gold; a split chosen by score; noise larger than the effect; a noisy judge.
- Then what only adds noise.
- Cite file:line, case id or trace line.
- Say so when it is fine. Don't pad.
- Offer the small fixes and make them: a `status` field, a fixed date, normalisation, a redrawn split.
