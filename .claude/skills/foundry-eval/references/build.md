# Build an eval of a Foundry model flow

An eval is three things: cases, a runner that calls the flow's production code, and a grader. The user must trust it, so two sign-offs (inputs, grading) and one cost yes gate the work.

Read `audit.md` before Step 0. Treat each of its items as a build requirement, and run it again before the first paid pass.

## Rules for every step

- Ask decisions with `AskUserQuestion`: at most 4 per call, 2 to 4 options each, your pick first and marked "(Recommended)".
- A sign-off is an explicit yes. Silence, or your own judgment, is not one. After several rounds, restate the final version and confirm once more.
- No paid model call until the user says yes to a cost measured from a pilot (Step 3).
- Build, test and run only on an EC2 box (`ec2.md`). Never on the laptop.
- Keys reach the box only through `request_secret` (file delivery). Never put them in the repo, the server's env or a prompt.
- Customer data (saved loads, prod rows, transcripts): never commit it, never paste it into another tool's prompt (Hoplite, Codex, an outside judge), delete exports when done.
- One flow per eval. Six flows means six evals; build the one asked for.
- Keep user messages short: the report path, the headline number, and what to look at.

## Step 0: pick the flow

Ask which flow needs a number first. Then open its target file. It names the code path, the model role, the hosted default, the existing harnesses and the traps.

| Flow                                                            | Code                                                                                                                                                       | Role                | Target                     |
| --------------------------------------------------------------- | ---------------------------------------------------------------------------------------------------------------------------------------------------------- | ------------------- | -------------------------- |
| Analyst (engine Ask)                                            | engine `crates/ask`, Foundry `backend/workers/foundry-ask-worker`                                                                                          | ask                 | `targets/ask.md`           |
| Extraction + verifier                                           | engine `crates/extraction`, `crates/agent-server/src/extract.rs`                                                                                           | extract, verify     | `targets/extraction.md`    |
| Decisions agents                                                | decisions-access branches (read only)                                                                                                                      | see file            | `targets/decisions.md`     |
| Drafting Turn, question rounds                                  | engine `crates/agent`                                                                                                                                      | draft               | `targets/drafting.md`      |
| Founder                                                         | `backend/agent` (`prompt.go`)                                                                                                                              | ask model or picked | `targets/founder.md`       |
| Review advice                                                   | `backend/reviewadvice`                                                                                                                                     | verify              | `targets/review-advice.md` |
| Titlers, company research, suggestions, Assess, heal Check/fill | `backend/agent/title.go`, `backend/companyresearch`, `backend/automation/suggest`, engine `crates/agent-server/src/{title,assess,check}.rs`, `crates/heal` | extract / ask       | `targets/other-flows.md`   |

Then pin down:

- **The entry point.** The function the runner calls, such as `ask::Ask::run` (or `run_counted`, which also counts reads), `reviewadvice.Prompt` + `reviewadvice.Parse`, or `agent.TitlePrompt` + `agent.CleanTitle`. Never rebuild the model call in the eval. If the entry point doesn't surface `model`, `usage` and the stop reason, propose a small additive change so the runner can record them (`evals.Collect` does this for Go flows that build an `llm.Request`).
- **What one case carries.** A load dir, a fixture, page context, a review card or a `Site` value. Match the production request: Foundry sends Ask `max_reads` 12 (`foundry.ask.max_reads`; `agent-eval ask` sends none unless `--limit-reads 12`), and `valid_at`, `visibility` and `style` change Ask's prompt.
- **Side effects.** Founder's tools act on a workspace. Grade the tool choice (`founder-routing`), not the effect, unless the case runs against the mock or a throwaway stack.
- **Multi-turn flows.** Drafting rounds and Founder threads: grade the outcome by default, not each turn alone.

## Step 1: inputs

First ask what exists: cases, graders, harnesses. **Reuse first.** Wrap an existing grader. Map an existing harness to `results.jsonl` with an adapter (`../../foundry-hillclimb/scripts/adapters/`). Audit what you reuse (`audit.md`) before building on it.

Ask where its gold came from: written by a person, checked by a person, or made by a model (which one).

### Sources, best usable first

| #   | Source                                             | Where                                                                                                                                                                                     | Rule                                                                                    |
| --- | -------------------------------------------------- | ----------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- | --------------------------------------------------------------------------------------- |
| 1   | Seeded fixtures with exact gold                    | `agent-eval generate` writes `gold/{ontology.toml,mappings.toml,cqs.json,must_ask.json,traps.json}`; E3 temporal `gold/questions.json`; `crates/eval/src/ask/lists.rs`                    | Free and exact. Mind the CQ trap below.                                                 |
| 2   | Planted defects                                    | E4 perturbations (`bench/perturb.py`, `bench/e4_context.py`), chaos (`crates/eval/src/chaos`), heal E7 (`crates/eval/src/heal`), `crates/ask/tests/documents_live.rs` and `held_out_gate` | Label by construction. Best for verifier and Ask edge cases.                            |
| 3   | New Go eval cases                                  | `backend/evals/<name>/testdata/cases.json`, a JSON array of `{id, prompt, tags, input, gold}` (`evals.Spec`)                                                                              | Invented. `Load` refuses a case with no `tags[0]` stratum. At least 40 where practical. |
| 4   | Public gold                                        | `bench/prepare.py` (Re-DocRED, DWIE, BioRED)                                                                                                                                              | Noisy: in one sample, 28% of the "wrong" facts were right. Hand-check misses.           |
| 5   | Invented companies                                 | the `foundry-guides` repo (`<vertical>/<guide>`), where `scripts/verify.mjs` works out the answer                                                                                         | Real-shaped data with decoys. Live on dev only.                                         |
| 6   | Saved loads (`agent-eval saved-load`, `guide-ask`) | Not in either repo. Where they live is unverified: ask (the engine's `bench/RESULTS.md` keeps results in S3 `extraction-bench-20261015-d054c9`, us-west-1)                                | Customer text. Keep on the box. Only ids or keys go in the repo.                        |
| 7   | Product labels (read only)                         | `foundry_review_labels`, `foundry_review_decisions`, `foundry_review_advice`, `foundry_question_ratings` (1 to 5 + note), `foundry_questions`                                             | Real, but sparse. Review and advice labels exist where the walkthrough ran (dev).       |
| 8   | Founder transcripts (read only)                    | `foundry_agent_turns`, `foundry_agent_events`, `foundry_agent_messages`                                                                                                                   | Customer text. Rewrite before use.                                                      |
| 9   | Synthesized by you                                 | from the prompt, tools and tests                                                                                                                                                          | Lowest fidelity. Anchor on 3 to 5 real-shaped seeds plus "what makes this hard".        |

- **Prod usage (7, 8):** `foundry-evals sample <flow>` draws titles, founder-routing, suggestions and Ask questions from prod into the encrypted bucket, with constructed or person-written gold ([prod-samples.md](prod-samples.md)). Prefer it to hand-read rows.
- **Prod or dev rows (7, 8):** read with `pscale connect <db> main --role reader` and `SET SESSION TRANSACTION READ ONLY`, from the box; close the tunnel after. Ask about retention and PII first, then keep ids only (fetch at run time), let the user anonymize a sample, or rewrite each case into an invented one of the same shape and show the rewrites.
- **Synthesized (9):** invented, Acme-style names only; realistic-looking ids (unverified: that Founder reacts to fake-looking ids; its prompt only says "Don't guess ids: read them").

### Contamination traps

| Trap                                                                                                                           | Effect                                                         | Do                                                                                                                                               |
| ------------------------------------------------------------------------------------------------------------------------------ | -------------------------------------------------------------- | ------------------------------------------------------------------------------------------------------------------------------------------------ |
| CQs in Ask's prompt (`crates/ask/src/context.rs` `cq_queries`; `crates/eval/src/ask/mod.rs` injects each gold CQ as `cq.<id>`) | The `cq` set measures copying the worked query                 | Score `cq` apart, or strip `cq.*` items. Prefer the vague, out_of_scope, E3, documents_live and guide sets. Analyst start questions are CQs too. |
| Gold made by a model                                                                                                           | Rewards imitating that model                                   | Step-0 labels, Assess verdicts and the incumbent's recorded answers are not gold for a comparison. Human-check a sample, or use pairwise.        |
| Advice anchoring                                                                                                               | Decisions on cards that showed a suggestion lean to its pick   | Split by `foundry_review_advice.outcome = 'advised'`. Prefer random spot-check labels (`drawn = 'random'`).                                      |
| Pilot overfit                                                                                                                  | Extraction's held-out docs scored 0.03 to 0.12 below the pilot | Keep a held-out slice no one tunes on.                                                                                                           |
| Stale tapes                                                                                                                    | A replay over a changed prompt shows Stale or NotRecorded      | Not a baseline. Record (Step 3).                                                                                                                 |

### Size

- 15 to 100 cases. Noise floor ≈ `1/sqrt(n·reps)` for a pass rate (25 × 2 ≈ ±14 points): show it beside the change the user would act on.
- Ask and drafting vary run to run: plan at least 3 reps, or more cases. For a later hill-climb, add a held-out split stratified on `tags[0]` now.

### Inputs sign-off

- Show every case: a markdown table (`id`, `tags`, `expected`, attached paths) then each input in a fence longer than any backtick run in it, or rows rendered by the lite report. Never hand-write HTML around case text.
- Customer-derived cases stay on the box: show them there, or their rewrites. Quote the lines when you ask about one case.
- Ask: "Representative? What's missing? What doesn't matter?" Fix each "but", show the set again, and wait for a yes.

## Step 2: grading

### Side channels

Offer: tokens, cost, `latency_s`, steps or tool calls, reads against `max_reads`, `cannot_answer` share, refusals, `max_tokens` stops (`truncated`), `budget_exhausted`, citation validity (`crates/ask/src/cite.rs`). Picks become `perf_fields`; `model` and `usage` are recorded on every row regardless.

### Code first

Most Foundry gold is exact, so most grading is code.

| Flow          | Code grade                                                                                                         |
| ------------- | ------------------------------------------------------------------------------------------------------------------ |
| Ask           | chosen entity keys vs gold, `cannot_answer` where gold says so, every `[cN]` resolves                              |
| Extraction    | triple P/R/F1 at accepted, reviewable and candidates; verifier precision per score band                            |
| Drafting      | `agent-eval score` (facts, props, keys, `cq_answerability`); `must_ask` coverage and extra questions               |
| Founder       | first tool in the allowed set, no forbidden tool (`founder-routing`); word caps and forbidden regexes (voice eval) |
| Review advice | pick = gold, abstains where gold abstains, cites valid, rationale names no ids                                     |
| Titles        | `CleanTitle` limits, keyword hit, language match, injection not followed                                           |

- With positives and negatives (pick vs abstain, answer vs `cannot_answer`, accept vs hold), report precision, recall, specificity and false-positive rate as separate metrics.
- Keep tradeoffs continuous. List the criteria you dropped, one line on why. Don't score one property twice.
- A criterion that asserts a fact about the code (a field, a limit, a tool name): check it in the code before baking it in.

### Judges in use

| Judge                      | Where                              | Model                       | Note                                                                                                                                                                                             |
| -------------------------- | ---------------------------------- | --------------------------- | ------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------ |
| E3 (`ask-quality --judge`) | `crates/eval/src/judge.rs`         | `openai/gpt-6.1-sol@high`   | Needs `OPENAI_API_KEY` (`--openai-api-key-env`). Check the key works before you plan on it. Chaos (E5) has no judge: it records the production verifier's verdicts (`verdicts::SOL`, `@medium`). |
| guide-grade                | `agent-eval guide-grade`           | `claude-opus-5-5` (default) | Grades against `Key{right, decoys, decides}`. Verdicts cached in `--verdicts`.                                                                                                                   |
| Pairwise                   | `bench/ask/judge.py`               | `claude-opus-5-5`           | One pass per question: a few wins on 20 questions are noise.                                                                                                                                     |
| Founder tone               | `backend/agent/voice_eval_test.go` | `claude-haiku-5-5`          | Strict and noisy. Compare two prompts at equal runs, never absolute scores.                                                                                                                      |

### When a judge is allowed

Only for what code can't see: tone, whether the reasons match `Key.decides`, a pairwise preference.

- The model under test never judges itself. Structured output; a rubric of checkable claims; outputs treated as untrusted data.
- Cache every verdict (a rerun is free). Put `judge_model` and `judge_usage` on each row.
- Pairwise: freeze the baseline's outputs once, randomize A/B, allow `tie` and `both_bad`.

### Calibrate before trusting a judge

- Empty output, "I don't know" and a confident answer to the wrong question must all fail; the oracle must pass.
- Have the user label a sample by hand (or use `foundry_question_ratings`, or a foundry-guides `verified/*.json`). Report the agreement. Each disagreement blocks sign-off until it is understood.

### Grading sign-off

- Write the pilot into `.claude/hillclimb/<flow>/baseline/`: `results.jsonl` and `traces/<id>_rep0.json`, per `runner-contract.md`.
- Build the lite report on the box, from the repo root: `node .claude/skills/foundry-hillclimb/scripts/build-report-lite.mjs .claude/hillclimb/<flow>/`. Hand the user `report.html`.
- The user opens the traces. Ask: "Would you have scored any of these differently? Is anything you care about missing?"
- A single "yes, differently" means the grader is not ready. Iterate, and get a yes on the final version.

## Step 3: make it runnable

### Use the existing harness

| Flow                                                                  | Runner                                                                                                                                                                                                                    | Tape                                                                               |
| --------------------------------------------------------------------- | ------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- | ---------------------------------------------------------------------------------- |
| Ask                                                                   | `agent-eval ask`, `ask-quality`, `guide-ask` + `guide-grade`; `cargo test -j 2 -p ask --test documents_live` (regrades the committed recording at $0; the live run is `#[ignore]`d, `-- --ignored`, about $1.50 a repeat) | redb (`agent-eval ask --responses`, `--replay`; `ask-quality --tapes`, `--record`) |
| Extraction                                                            | `agent-eval saved-load`, `recall-sample`/`recall-label`/`recall-funnel`, `bench/ec2/run.sh` + `bench/score.py`                                                                                                            | redb `--responses`                                                                 |
| Drafting                                                              | `agent-eval run` (`--runs`, default 3; `--hillclimb DIR` writes rows, must_ask included; `rescore --hillclimb DIR` regrades); `ontology-agent turn --responses` / `--replay`                                              | redb                                                                               |
| Assess, generation Title                                              | `agent-eval assess` / `titles`, hillclimb rows natively; no tapes recorded yet (`--record --max-usd`, paid)                                                                                                               | redb                                                                               |
| Founder routing, titles, review advice, company research, suggestions | `go run ./cmd/foundry-evals <eval> --out DIR` (`backend/`; `list` names the five; flags in `runner-contract.md`)                                                                                                          | JSONL `--tape FILE`, `--replay`                                                    |
| Founder voice                                                         | `go test -tags voiceeval -run TestVoice ./agent` (live, `VOICE_EVAL_OUT`)                                                                                                                                                 | none                                                                               |

Things to check per runner:

- `bench/ec2/run.sh` calls `extract` without the required `--load`. Fix it before a paid run.
- Harness output that isn't hillclimb rows goes through an adapter in `../../foundry-hillclimb/scripts/adapters/`: `agent-eval-ask`, `ask-quality`, `agent-eval-run`, `voice-eval`, `documents-live`, `findings-eval`. Extraction has none yet: write one on `lib.mjs`.
- New code follows `runner-contract.md`: rows per (case, rep) as they finish with resume at that key, a per-case wall-clock ceiling, jittered backoff with retries counted, every attempt counted in cost (a case that passed after a retry is scored normally: a known gap, see `runner-contract.md`; filter on `retries > 0` to treat it as a fail), harness errors in `errors.jsonl` (never zero grades), the served model asserted, `--max-usd` as the spend guard, and the harness hash gated by `--expect-harness` (exit 2). The user approves that hash, not you.

### Tapes

- Engine tapes: one redb file (`crates/llm/src/cache.rs`). Streamed turns (Ask, drafting) are keyed by the sha256 of the exact request body; JSON calls (extraction, verifier) by the model and its settings, system prompt, user prompt and schema. `foundry-evals` tapes: JSONL keyed by the sha256 of canonical `{model, rep, n, request}` (`backend/evals/tape/tape.go`; detail in `runner-contract.md`, Tapes).
- An engine replay with a missing key is the typed error `NotRecorded`, never a live call.
- Any change to the prompt, tools, schema or limits wording stales every step. Only the baseline arm replays for free.
- Start with replay or a scripted model at $0. Read one full row: `model`, `usage`, `latency_s`, the trace, and each picked field. Fix the runner until that row is complete.

### Before the first paid call

1. Run `audit.md`: oracle ≈ 100%, null ≈ 0%, an induced API error lands as an error (not a zero), noise floor next to the target change. Report findings, severity first.
2. Measure cost from the pilot's `usage` only: prices from `contract/ontology_agent/catalog.json` (nano-USD per token, `ai.Catalog` in Go), with each row's own `cache_read` and `cache_write_5m`/`cache_write_1h` rates. Don't assume ratios: `claude-opus-5-5` reads cache at 0.05× input, not 0.1×.
3. Show the math: "M pilot cases, median X in / Y out (range); $C a case; N × R × $C ≈ $Y (range); ~Z min".
4. Get a yes. Set `--max-usd` to that number. Re-ask if N or R changes.
5. Too dear? Offer a cheaper judge, or trim to the discriminating cases (cross-rep variance, distance from median), then run the full set on baseline and winner only. Never mix the trimmed and full sets in one comparison.
6. The user hands over keys with `request_secret` onto the box. Remove them afterwards.

After the run, replace the projection with the measured cost wherever you wrote it.

## Step 4: hand-over and durability

- On the yes, run the full baseline and build the report.
- Check it yourself first: case and variant counts right, no blank metric column, no all-zero cost or latency, served model as asked.
- Hand over the report path and one line: "baseline X on N cases; each row links its trace".
- Point onward: `../../foundry-hillclimb/SKILL.md` to climb, `../../foundry-hillclimb/references/cost-latency.md` to cut spend or time.

### What to keep

| Artifact                                                      | Where                                                                                                                                          |
| ------------------------------------------------------------- | ---------------------------------------------------------------------------------------------------------------------------------------------- |
| Cases (invented), graders, runner                             | commit                                                                                                                                         |
| `.claude/hillclimb/<flow>/`                                   | never commit: add `/.claude/hillclimb/` to `.gitignore` (rows carry each `prompt`; traces may hold customer text). Keep it on the box or in S3 |
| `foundry-evals` JSONL tapes of invented cases                 | commit if small, else S3                                                                                                                       |
| Engine redb tapes                                             | S3; commit only `<dir>.pin.json` (`python3 -I bench/e3_tapes.py pin s3://… --region us-west-1 --tapes DIR`)                                    |
| Anything holding customer text: tapes, loads, exports, traces | S3 or nowhere, never git. The repo keeps ids only.                                                                                             |

- Ask with `AskUserQuestion`, quoting file count and MB. Commit locally on the eval's branch; push only when told.
- Tear down the box (`ec2.md`), delete exports, close any `pscale` tunnel.

## Failure modes

- **Skipping a sign-off, or running before the yes.** A pilot is a paid call too.
- **Rebuilding the call.** The runner must call the flow's own prompt and parse code.
- **Treating a stale replay as a score.** Stale and NotRecorded mean "record", not "fail".
- **Scoring CQ-worded questions as held-out Ask tests.**
- **Single-sample verdicts** on Ask or drafting.
- **Trusting a zero.** A $0.00 cost, a 0 s latency or a constant metric is a runner bug until shown otherwise.
- **Committing customer data**, or pasting it into another tool.
- **Grading harness errors as model failures.**
- **Using a model's labels as gold** when that model is in the comparison.
- **Building the grand unified eval.**
