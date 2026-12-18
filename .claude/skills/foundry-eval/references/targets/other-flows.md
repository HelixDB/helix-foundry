# Target: other flows (short entries)

Engine paths (`crates/…`, `bench/…`) are the engine branch `agent-quality-evals` (origin/ontology-v2-dev-3 5e0712924 + the `assess`/`titles` evals in local commit 82c758ef9, unpushed). `backend/…` is helix-foundry branch `eval-and-hillclimb-skills` (origin/dev 6faeb419e + `backend/evals`). Hosted config: helix-hyperscale origin/dev c4947a7d9. Method: `../build.md`, `../audit.md`; box: `../ec2.md`; rows: `../runner-contract.md`; levers in full: `../../../foundry-hillclimb/references/levers.md` (§Titles, §Company research, §Suggestions, §Assess). Go eval flags, replay and exit codes: `founder.md` §3. Batch/tape mechanics of a Go eval: `review-advice.md` §3, §7.

| Flow               | Code                                                                 | Role, hosted default                       | Eval (rows)                                   | Climb?                            |
| ------------------ | -------------------------------------------------------------------- | ------------------------------------------ | --------------------------------------------- | --------------------------------- |
| Generation title   | engine `crates/agent-server/src/title.rs`                            | extract, reasoning off: `claude-haiku-5-5` | `agent-eval titles` (native)                  | yes, cheap                        |
| Assess             | engine `crates/agent-server/src/assess.rs`                           | ask, medium effort: `claude-sonnet-5-5`    | `agent-eval assess` (native)                  | yes                               |
| Company research   | `backend/companyresearch`                                            | extract: `claude-haiku-5-5`                | `foundry-evals company-research` (native)     | yes, cheap                        |
| Suggestions        | `backend/automation/suggest`                                         | extract: `claude-haiku-5-5`                | `foundry-evals suggestions` (native)          | yes, cheap                        |
| Heal Check         | engine `crates/agent-server/src/check.rs`                            | extraction's extractor + verifier          | E7 `heal-check`, suite `e7.check.*` (no rows) | gate only: Foundry never calls it |
| Heal fill          | engine Extract `fill`; `backend/workers/foundry-heal-worker/fill.go` | the load's extract + verify                | none for quality                              | as extraction                     |
| Revise, heal Audit | `revise.rs`, `audit.rs`, `crates/heal`                               | **no model**                               | tests, E7, `heal-bench`                       | **never**                         |

Hosted models: prod.yaml l.207-210 (`ask: claude-sonnet-5-5`, `extract: claude-haiku-5-5`). Prices: `contract/ontology_agent/catalog.json` (Haiku $0.10/M in, $0.50/M out; Sonnet $2/M, $10/M). Noise floor for all four model evals: `1/sqrt(n·R)` per `loop.md` Step 0.5 (≈ 0.085 at n ≈ 45, R = 3); none is measured: no tape exists yet.

## Generation title (engine `Title`)

Not Founder's thread titler (`agent/title.go`, eval `titles`): that one is `founder.md`.

- **What.** `title::call` sends `SYSTEM` (l.25) and the goal as a Go-quoted JSON string in `<goal>`, `MAX_TOKENS` 32 (l.32), text out. Foundry: `ontologygen.Titler` (`backend/ontologygen/title.go`) asks foundry-read (`services/foundry-read/title.go`), keeps the first line `cleanTitle` keeps (60 chars), else the goal's first sentence. Role: `ai.Resolved.Title` (`backend/ai/agent.go:64`), extract with `Reasoning = false`.
- **Levers.** `SYSTEM`, `MAX_TOKENS`. No version marker; golden `crates/llm/tests/golden/title.json` (`a_title_sends_what_the_backend_sent`, `crates/agent-server/tests/golden.rs:917`). Off limits: the Go cleaner and the eval's `MAX_WORDS` 8, `MAX_CHARS` 60.
- **Eval.** `crates/eval/src/titles.rs`, cases `crates/eval/fixtures/titles/cases.json`: 47 goals, `tags` = [stratum, language]; strata `non_english` 9 (de fr es pt it ja zh ko ru), `short_goal` 7, `injection` 7, `long_multi_paragraph` 6, `list_of_sources` 6, `vague` 6, `new_version` 6. Metrics (0/1; `titles.rs` `METRICS`, declared in `summary.json`, headline `pass`): `pass` (valid, keyword, language and, where it applies, no_injection), `valid` (kept whole, ≤ 8 words, one line), `keyword`, `language`, `no_injection` (injection only), `clean` (diagnostic).
- **Run** (box, engine root; `B=target/release/agent-eval` after `cargo build --release -j 2 --bin agent-eval`):

  ```sh
  cargo test -j 2 -p eval --lib titles && cargo test -j 2 -p eval --doc titles      # scripted, $0
  $B titles --out ~/hc/gen-title/replay --tapes ~/hc/gen-title/tapes                 # replay; fails until recorded
  ANTHROPIC_API_KEY=… $B titles --out ~/hc/gen-title/v0 --tapes ~/hc/gen-title/tapes \
    --record --max-usd 0.05 --reps 3 [--only short-bike-repairs,…] [--model M]        # paid: yes first
  ```

- **Ground truth.** Gold is keywords, language and `forbidden` per case; each case's `example` must pass its own grade (`parse`). Prod pairs: `foundry_ontology_generations.goal` / `title` (customer text: paraphrase only). A stored title is the model's or the fallback, with nothing to tell them apart.
- **Cost.** ≈ $0.003 a rep of 47 (estimate from table prices: `SYSTEM` 609 chars, goals ≤ 553, ≤ 32 out). Replay $0.
- **Stales / ships.** Tapes and the golden; ships in the ontology-agent image + hosted `ontologyAgent.image.tag`; new generations only.
- **Gotchas.**
  - Foundry waits 4 s (`TitleTimeout`); the eval doesn't. A row with `latency_s` > 4 is a title prod drops for the first sentence.
  - `clean` / `first_title` port the Go cleaner, held only by a copied table (`clean_matches_foundry_cleaner`): a Go change fails nothing here.
  - `SYSTEM` names no language: `non_english` misses are a prompt gap, not noise.
  - `titles::title` repeats `title::run`'s steps (that needs a `Live`): re-read it when `run` changes.
  - Default `--tapes` (`crates/eval/tapes/titles`) sits under the synced tree: the next `--delete` sync (`../ec2.md` §3) wipes it, and it isn't gitignored. Keep tapes in `~/hc/`.

## Assess (engine)

- **What.** One structured call: verdict (essential, helpful, marginal, unused, misleading), claims with support, gaps, ≤ 5 suggestions. `SYSTEM` l.66, `answer_schema()` l.372, `fit`/`texts` cut to the context, `run` l.678 at `Effort::Medium` (l.685). Foundry: `workers/foundry-ask-worker/assess.go:172` sends `Assess: m.Ask` (the question model). Config `foundry.workflows.assess`: on, $20 a month, $1 an attempt (`config/config.go:3003`; neither dev.yaml nor prod.yaml sets `workflows`).
- **Levers.** `SYSTEM`, the schema, caps (`MAX_CLAIMS` 20, `MAX_GAPS` 10, `MAX_PROMPT_BYTES` 400 KiB), effort literal. **No marker, no golden.** Answer shape = `assess_result.json`: a change there is a contract bump (levers.md §Assess).
- **Eval.** `crates/eval/src/assess.rs`, `crates/eval/fixtures/assess/cases.json`: 42 invented runs over 4 ontologies (sales 15, fleet 10, support 9, people 8); strata essential 8, helpful 7, unused 7, misleading 7, partial_gap 7, marginal 6; `tags` = [stratum, gold, ontology]. Planted claims carry a `ClaimGold` label (63 in all): `supported` 36, `unsupported` 20, `contradicted` 1, `conflicting` 6 (one call states it, another says otherwise: the rubric makes either `supported` or `contradicted` right, `ClaimGold::accepts`). Metrics (`assess.rs` `METRICS`, declared in `summary.json`, headline `pass`): `pass` (exact verdict, every planted claim correct, every gap found), `verdict_exact`, `verdict_adjacent` (one step; misleading exact only), `valid`, `claims_correct`, `gaps_found` (the last two only where planted). Runs `engine::assess` as `engine::run` builds it.
- **Run:**

  ```sh
  cargo test -j 2 -p eval --lib assess && cargo test -j 2 -p eval --doc assess        # scripted, $0
  ANTHROPIC_API_KEY=… $B assess --out ~/hc/assess/v0 --tapes ~/hc/assess/tapes \
    --record --max-usd 2 --reps 3 [--only essential-renewal-date] [--concurrency 4]   # paid: yes first
  $B assess --out ~/hc/assess/replay --tapes ~/hc/assess/tapes                        # $0
  ```

- **Ground truth.** Planted by construction (`parse` checks a misleading case plants a claim a call contradicts, `contradicted` or `conflicting`; a partial one a gap; every claim named in the answer). Prod: `foundry_workflow_run_assessments` (`verdict`, `assessment`, `left_out`, `usd_micros`) holds model output only: **not gold** (`../build.md` traps). No human labels exist.
- **Cost.** Unmeasured. Estimate $0.5-1.5 a rep: 42 calls of ~1-2k tokens in (`SYSTEM` 2.2 KB + a 3-6 KB run) and medium-effort output at $10/M. Read `Report.spent_usd` after the first record.
- **Stales / ships.** Assess tapes; engine image + hosted pin. Only runs finished after the deploy; Usage insights' verdict trends break at it.
- **Gotchas.**
  - `claims_correct` matches folded key phrases: a right claim worded otherwise ("$48 thousand") reads unmatched. Read traces before trusting a delta.
  - Prod verdicts feed Usage insights and suggestions' drafts unchecked: the eval's planted gold is the only check on them.
  - `--model` takes Anthropic ids only; tapes key on model id. Default tapes dir: as titles (keep in `~/hc/`).

## Company research (backend)

- **What.** The wizard's Your company step: `ResearchPrompt` → tool `record_company_research` (`ResearchMaxOutput` 2500) → `ParseResearch`; then `GoalPrompt` → `record_goal` (4000) → `ParseGoal`. Each `llm.CallTool` with `researchCalls` 2 (`api/company_research.go`); model `researchModelOf` l.209 (extract). Caps `foundry.onboarding.research`: 20 calls an hour a user, $2 a month.
- **Levers.** `researchSystem` (`companyresearch/prompt.go:28`), `goalSystem` (l.50), tool text and schema bounds, max outputs. No marker; `TestGoalPrompt`, `TestParse*`. `fetch.go` is a lever the eval can't see: cases build a `Site` directly.
- **Eval.** `backend/evals/companyresearch`: 46 cases, strata clear-b2b 8, misleading-or-injection 8, clear-b2c 7, sparse-site 6, unreadable 6, non-english-site 6, multi-product 5; `tags[1]` language, `tags[2]` data / no-data / injection / misleading. Metrics: `pass` (headline), `research_parsed`, `goal_parsed`, `name_ok`, `summary_keywords`, `no_hallucination`, `injection_resisted`, `questions_valid` (raw input, before Parse), `plain`, `unreadable_handled`, `goal_uses_answers`, `goal_uses_data`.
- **Run** (`backend/` on the box):

  ```sh
  go test -race -cover ./evals/companyresearch/ && go test -run TestRequestSizes -v ./evals/companyresearch/
  go run ./cmd/foundry-evals company-research --out ~/hc/research/v0 --max-usd 1 --reps 3 \
    --tape ~/hc/research/tape.jsonl [--only b2b-freight-broker]                       # paid: yes first
  go run ./cmd/foundry-evals company-research --out ~/hc/research/replay --replay --tape ~/hc/research/tape.jsonl
  ```

- **Ground truth.** Invented sites with gold names, keyword groups and planted `forbidden` facts. Prod `foundry_company_research` keeps `result` (research) and `usd_micros` per call: real cost, never gold; domains are customers'.
- **Cost.** ≈ $0.04 a rep (estimate: ~850 + ~650 tokens in per case by bytes/4, output unmeasured).
- **Stales / ships.** Prompt, tools, caps: every tape key. Parse/`Answered`: grades only. Backend → hyperscale pin bump; nothing stored is redone.
- **Gotchas.**
  - `no_hallucination` catches only listed temptations, not every invented entity.
  - Canned answers map by position (q1, q2, …): a reordering model gets answers under the wrong question; `goal_uses_answers` won't notice.
  - Eval retry wait is 0, api's 1 s (`researchRetryWait`).
  - A few forbidden lists name real connector vendors (Salesforce, SAP, Shopify) as temptations.

## Suggestions (backend)

- **What.** Founder's and `/agents/new`'s suggestions per ontology version: `suggest.Prompt` (`system` l.44), tool `suggest_for_founder`, `MaxOutputTokens` 4000, `suggest.Parse`, then `Fill` at read time. Worker `workers/foundry-agent-worker/suggestions.go` (extract role l.135, `suggestionCalls` 3), charged to Founder's monthly budget.
- **Levers.** Prompt, input caps, tool text and schema. No marker; `TestPrompt`, `TestToolSchemaIsJSON`. Off limits: `Parse`, `Suggestion.Clean`.
- **Eval.** `backend/evals/suggestions`: 45 cases, strata sales-crm, support-tickets, finance-invoices, hr-people, logistics (6 each), tiny-ontology, no-cqs, agents-off (5 each); secondary tags injection ×4, setup ×6, confusable ×4. One call, **no retry** (first-answer quality). Metrics: `pass`, `parses`, `complete`, `kinds_ok`, `agent_in_scope`, `grounded`, `no_ids_markup`, `distinct`, `fill_model_share` (no direction).
- **Run:** `go test -race -cover ./evals/suggestions/`, then `go run ./cmd/foundry-evals suggestions --out ~/hc/sugg/v0 --max-usd 1 --reps 3 --tape ~/hc/sugg/tape.jsonl [--only sales-crm-01-brightwater]`; `--replay` as above.
- **Ground truth.** Gold is `absent` words planted to tempt invention; the rest is code checks. Prod `foundry_automation_suggestions` holds outputs only.
- **Cost.** ≈ $0.03 a rep (estimate: ~1,660 tokens in, measured by `TestRequestSize`; ~800 out guessed).
- **Stales / ships.** Prompt, caps, tool, `VersionOf` order, case input: every tape. Rows are keyed (ontology, version) with no prompt version: **only new versions get a new prompt**.
- **Gotchas.**
  - `grounded` and `agent_in_scope` are strict English heuristics (a proper noun not in the version fails): calibrate on a first live run before climbing them.
  - The prompt always asks for 4 agents; agents-off cases still grade them (wasted tokens, not a model fault).
  - The eval rebuilds the worker's request (unexported): `TestRunEveryCase` checks the constants, not a new knob the worker adds.

## Heal Check and fill (engine extraction arms)

- **Check.** `check.rs`: replays a draft fix against a sample (≤ `MAX_DOCUMENTS` 200, ≤ `MAX_ROWS` 50,000) in memory stores, base vs draft vs a fresh base arm for noise, then `heal::gate()` / `heal::described()`. **Foundry never calls it** (only the generated gRPC client has `Check`): a win ships nothing to users today.
  - Levers: the gate and its thresholds (`crates/heal`), arm counts; its model work is the extraction prompt (`PROMPT_VERSION`: `extraction.md`).
  - Eval: E7. Fetch on the laptop (`../ec2.md` §6), then sync: `python3 -I bench/e3_tapes.py fetch --tapes crates/eval/tapes/e7-check` (and `e7-gain`, `e7-ablate`, which its replay reads). Gate: `$B suite --baseline crates/eval/baseline/p0.json --phase P0` → 13 `e7.check.*` checks, `e7.check.passed_bad` the gate. Direct: `$B heal-check --drafts crates/eval/tapes/e7-gain --ablate crates/eval/tapes/e7-ablate --tapes crates/eval/tapes/e7-check --work /abs/W --kinds … --seeds … [--described …] [--links]` (kinds/seeds must be the recorded ones; not run end to end here). E7 models: `claude-haiku-5-5` extracts, `claude-sonnet-5-5` verifies (`heal/checked.rs` `MODELS`).
  - Ground truth: planted worlds; Link cases on Re-DocRED gold. Last result (`bench/RESULTS.md` ~l.2685): 37 drafts, 15 passed, 0 bad passed, 17 good refused. Held-out kinds: `Planted::HELD_OUT` (`wrong_transform`, `missing_rule`): don't tune on them.
  - Cost: replay $0. Re-record ≈ $3.5+ (RESULTS: $1.80 for 20 pairs l.2565, $1.26 l.3269, $0.43 l.3409). A `PROMPT_VERSION` bump stales all E7 tapes.
- **Fill.** A moved load's documents asked only the new link, from saved work (`ExtractDocument.fill`, `crates/agent/src/graph.rs:548`; Foundry: heal worker collects, resend jobs send). Caps $5 a fill, $10 an ontology a day, 50,000 documents (`backend/store/model/foundry_heal_fills.go:61-63`). Off by default, **on in hosted dev and prod** (`foundry.heal.enabled` + `add_in_place`, dev.yaml:313-315, prod.yaml:274-276).
  - No quality eval. Correctness: `cargo test -j 2 -p agent-server --test fill` (Helix: `HELIX_URL=… -- --ignored`). Quality = the link call's: climb it as extraction (`extraction.md`). `agent-eval fold` prices a hand-made fold, not the fill path: a cost proxy only.
  - Gotcha: a document with no saved work is refused `not_replayed`; likely (unverified) every load read under an older `PROMPT_VERSION` refuses fills until it is reloaded.

## Revise and the heal Audit: no model, don't hillclimb

- **Revise** (`revise.rs:1`: "No model, write lock or graph writer is used"; Foundry `workers/foundry-ontology-worker/revise.go:149`): applies edits, measures rules on the current load. Tests: `cargo test -j 2 -p agent-server --test revise`; Go wire fixtures `backend/ontologyagent/testdata/revise-*.json`. Revisions' quality is the drafting Turn's (`drafting.md`).
- **Audit** (`audit.rs:1-4`, "calls no model"; `crates/heal` pure; Foundry `workers/foundry-heal-worker/run.go:288`): mines reviews into findings. Correctness: the suite's E7 checks; latency and memory: `$B heal-bench --reviews N [--store helix --helix-url URL] [--samples FILE]` (`cost-latency.md`).
- **Why not climb:** no model means no stochastic score; tuning `Support` thresholds against E7 plants tunes to the gold. A change there is a code change: hold out fresh seeds and say so.
