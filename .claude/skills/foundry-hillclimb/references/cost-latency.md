# Cost and latency climbs

Read this when the round's goal is fewer dollars or fewer seconds at the same quality. The loop itself is `loop.md`; per-target levers and what they stale are `levers.md`; the evals are `../../foundry-eval/references/targets/<target>.md`.

## Ground rules

- No change is a win until the target's eval shows quality held **and** a measurement shows the cost or wait fell. Caching and caps included. Without an eval, a change is a proposal and its timing is "quality not checked".
- Compare inside one run: baseline and candidate on the same cases, same box, same hour. Never against an old number.
- "Can't tell" and "no change recommended" are results. Report them.
- Spending needs the user's yes: one budget for the plan, a `--max-usd` on every runner, and before the first billed run one line saying what runs, how many calls, roughly how long, and which key variable and base URL it uses. Paper arithmetic and replays are free; do them first.
- Prices come from `contract/ontology_agent/catalog.json` (nano-USD per token, each row with `as_of` and `source_url`). Before quoting dollars to anyone, re-read the provider's pricing page in this session; a fetched page wins over the catalog.
- Report quality, dollars and seconds together, in every table.

## What is already measured

All rows are from the engine's `bench/RESULTS.md`, on m6id.2xlarge in us-west-1.

| Flow                     | Measured                                                                                  | Section                                                                        | Basis                                                       |
| ------------------------ | ----------------------------------------------------------------------------------------- | ------------------------------------------------------------------------------ | ----------------------------------------------------------- |
| Ask, E3 story            | 702 asks, $14.54, $0.021 an ask, 10 min 21 s at `--concurrency 8`                         | P1.14                                                                          | sonnet-5-5, run ledger                                      |
| Ask, E3 other recordings | $0.018 to $0.020 an ask                                                                   | P0.12, P1.18, temporal-p1rec                                                   | same                                                        |
| Ask latency on Helix     | live p50 5.6 s, p95 8.2 s; replay p50 27 ms, p95 33 ms. P1.14: live p50 6.0 s, p95 10.5 s | P0.12 (`agent-eval ask-bench --store helix --questions 30 --repeats 5`), P1.14 | 30 questions x 5 passes                                     |
| Extraction bench         | about $0.01 a document; verifier 62% of spend                                             | Summary, "What we tried"                                                       | Haiku 5.5 high + GPT-6.1 Sol verifier (not the hosted pair) |
| Extractor model          | Opus 5.5 high +0.05 F1 at about 12x ($17.32 vs $1.43 per 150 pilot docs)                  | Model choice                                                                   | pilot, original prompts                                     |
| Smaller verifier         | Haiku as verifier: F1 0.160                                                               | "What we tried"                                                                | a cost cut that failed quality                              |
| Stack run                | draft $1.08 in 3.5 min; 4 questions $0.17                                                 | "The full stack, end to end (P1.18)"                                           | one run, one draft                                          |

- Latency: nearly all of an Ask is the model (5.6 s live vs 27 ms replayed). Store tuning won't move it.
- Everything else (Founder turns, titles, research, suggestions, review advice, Assess) has **no measured cost**. Label any figure for them an estimate.
- E3 tapes are stale on dev-3 (RESULTS.md: "story 702 of 702 stale"). A real Ask baseline needs a re-record, about $14.5.

## Levers that exist

| Lever                    | Where                                                                                                       | Default                                                                                                                     | Kind                |
| ------------------------ | ----------------------------------------------------------------------------------------------------------- | --------------------------------------------------------------------------------------------------------------------------- | ------------------- |
| Model per role           | `backend/ai/catalog.go` `Suggested()`; engine `crates/agent-server/src/cli.rs` `HOSTED`                     | draft opus-5-5, ask sonnet-5-5, extract haiku-5-5, verify sonnet-5-5 (hosted's chart config may override; not checked here) | tradeoff            |
| Ask effort               | `crates/ask/src/run.rs` `EFFORT` (doctest asserts it)                                                       | Medium, engine-wide                                                                                                         | tradeoff            |
| Drafting effort          | `crates/agent/src/harness.rs` `EFFORT` (doctest)                                                            | High                                                                                                                        | tradeoff            |
| Assess effort            | `crates/agent-server/src/assess.rs` (`at_effort(Effort::Medium)`, a literal)                                | Medium                                                                                                                      | tradeoff            |
| Extraction effort        | JSON calls default in `crates/llm/src/provider/mod.rs`; model ids carry it (`@high`)                        | high                                                                                                                        | tradeoff            |
| Founder model and effort | per message: `backend/agent/llm/pick.go` (`Effort`, `MaxOutput`)                                            | no pick: ask model, no thinking on Claude                                                                                   | tradeoff            |
| Ask output room          | `run.rs` `MAX_TOKENS` 16,000, `REISSUE_MAX_TOKENS` 32,000, `MIN_STEP_TOKENS` 1,024                          | as stated                                                                                                                   | output hygiene      |
| Founder output room      | `pick.go` `MaxOutput`: 8,192 / 16,384 / 32,768 / 65,536 (no pick, Low, Medium, High)                        | 8,192                                                                                                                       | output hygiene      |
| Caching, engine          | `llm::wire::caches` (`crates/llm/src/wire/mod.rs`) decides whether; Ask's `request()` in `run.rs` sets TTLs | 1 h breakpoint on system (tools render before it), 5 min top-level                                                          | free                |
| Caching, Go              | `backend/agent/llm/anthropic.go` `params()`                                                                 | ephemeral on system and top-level                                                                                           | free                |
| Ask read budget          | `foundry.ask.max_reads` (config 12); `agent-eval ask --limit-reads`                                         | 12 hosted and local, none in the eval                                                                                       | loop hygiene        |
| Ask tool results         | `crates/ask/src/tools.rs` `MAX_RESULT_BYTES` 6,144                                                          | as stated                                                                                                                   | input hygiene       |
| Founder history          | `foundry.agent.context_tokens` (oldest turns past it dropped, first message kept)                           | 100,000                                                                                                                     | input hygiene       |
| Review advice batch      | `foundry.reviews.advise.cards_per_call` (1 to 10), `max_per_load`                                           | 5, 200                                                                                                                      | loop hygiene        |
| Per-job caps             | below                                                                                                       |                                                                                                                             | bound, not a saving |

Caps (`backend/config/config.go` `Defaults()`, which dev mostly keeps; `backend/cmd/foundry/foundry.yaml` for local). Hosted prod overrides some in helix-hyperscale `backend/deploy/chart/helixsvc/config/prod.yaml`: draft $5, 150, 1,200 s (dev $10, 200, 1,200 s); graph $10 a job, $50 a month; ask `monthly_usd` $15 (dev $30, and dev ask `max_usd` $1.00).

| Keys                                                                              | Config default        | Local                                     |
| --------------------------------------------------------------------------------- | --------------------- | ----------------------------------------- |
| `foundry.ask.{max_usd,max_steps,max_wall_secs}`                                   | $0.50, 20, 240 s      | $0.50, 20, 299 s                          |
| `foundry.ask.{read_wall_ms,read_scan_entities,helix_timeout_secs}`                | 5,000, 20,000, 30     | 150,000, 1,000,000, 150                   |
| `foundry.ask.{monthly_usd,per_hour}`                                              | $30, 30               | $30, 30                                   |
| `foundry.agent.{max_usd,max_steps,max_wall_secs,monthly_usd}` (Founder)           | $0.50, 20, 240 s, $30 | same                                      |
| `foundry.ontology.agent.limits.{max_usd,max_steps,max_wall_secs}` (draft attempt) | $10, 200, 600 s       | $10, 200, 2,400 s                         |
| `foundry.graph.{max_job_usd,monthly_usd}`                                         | $20, $100             | same                                      |
| `foundry.reviews.advise.monthly_usd`                                              | $10                   | $10 (`FOUNDRY_REVIEW_ADVICE_MONTHLY_USD`) |

- These keys are **shared with hosted Helix** (AGENTS.md, Backend). Change them on purpose, never as a side effect, and say which stamp's values you mean: hosted overrides them in its own chart config.
- A lower cap cuts the tail by ending work. Gate it on `budget_exhausted` share, not only the score. Size it first by counting, on runs already recorded, how many cases it would have ended.

### Not levers, or not free

- **Verifier thresholds** (`crates/extraction/src/support.rs` `ACCEPT` 0.9, `REVIEW` 0.6). They decide what is held vs written, not what is spent; E4 (`crates/eval/src/calibration.rs`) measures them per verifier model. A new verify model needs its verdicts recorded and checked again before any comparison.
- **Ask wall time at or past 300 s.** `run.rs` refuses `max_wall_secs` above `MAX_WALL_SECS` (299) because the user turn's cache lives 5 minutes.
- **A model swap on E3.** `ask_quality::ASK_MODEL` is pinned to `HOSTED.ask`; tapes refuse a turn another model served. Use `agent-eval ask --model M` on the hard sets instead (`../../foundry-eval/references/targets/ask.md`).
- **Effort inside one measured session.** It changes the rendered request, so the cache and every tape key move with it.

## Search order

Free wins first: they change nothing the model can do, and each one changes every later timing. Then the tradeoffs. One lever per round, the other arm frozen.

0. **Noise bar.** Repeat runs of the unchanged config before round 1 give the delta to believe, the floor, and the round-0 diagnostic: output-token share and turns per case.
1. **Cache health.** Before anything, and again after every model or effort decision.
   - Read `cache_read_input_tokens` and `cache_creation_input_tokens` from the rows. Reads must be above zero from the second call of a shared prefix.
   - Engine: the Ask system prompt is the same for every question of a version; day, style and profile ride in the user message (`crates/ask/src/context.rs` `user()`). Anything per-question that leaks into `system()` kills the cache.
   - Price the 1 h write: in `catalog.json` it bills 2x input, a read 0.05x (opus-5-5) to 0.1x (sonnet-5-5, haiku-5-5). A prefix read once an hour loses money.
   - Go: check Founder threads past `context_tokens`, where the oldest turns drop out and the prefix shifts.
   - `wire::caches` is false for Bedrock models the catalog gives no cache points (Nova, Mistral): every step prices uncached. Don't compare one to an Anthropic model on cost.
2. **Audit the request.** One pass over each target's prompt and request settings for dead text, duplicated instructions and stale parameters, before any measurement you keep (`loop.md`).
3. **Input hygiene.** Tool result size, profile size, ontology card size, Founder history. Census first: count in traces how often the model uses a section (subtract the prompt's own mentions) before cutting it. Inert cached text is nearly free; a standing instruction must pay for its own cached mass.
4. **Loop hygiene.** Cost follows extra calls, not prompt length. Look at steps per question, repeated reads, reads after the answer was known, review advice calls per load. Hunt action-triggering wording ("verify", "be thorough") before trimming words. Levers: `max_reads`, `NEAR_READS` (2), the wrap-up wording, `cards_per_call`.
5. **Output hygiene.** Output room, answer length (answer settings' Short), plain-text answers. A step cut at `max_tokens` is re-issued with more room, so a too-small cap costs a second call. A brevity cap is a reply-quality tradeoff: report the median reply length beside the saving.
6. **Model x effort.** The staircase below.
7. **Prompt climb on the frozen model** (`loop.md`). Prompt wins don't carry across models; freeze the model first. Register a falsifier: "if the cleaned prompt doesn't come in under $X, the prompt lever is exhausted".
8. **Re-probe one cell down-left** after the prompt climb: one effort lower, or one tier down at the passing effort. One cell, not a new search.
9. **Joint confirm** of (model, prompt, effort), n >= 3, on held-out cases, against the registered gates. This is the headline number.

Skip multi-model topologies (a cheap helper beside a strong lead). Foundry already splits by role; adding helpers adds tokens.

## Model x effort staircase

- Rows: model tiers of the role (haiku, sonnet, opus). Columns: the efforts that role accepts (Ask: one engine constant; Founder: Low, Medium, High per message; review advice: reasoning off).
- Screen first: a tier leaves the grid only if no projection within the error band (projections have run 2x optimistic and 2.8x pessimistic) brings its low cell under the next tier's medium. When in doubt it stays. Record the verdict and basis in the plan.
- Enter at the highest cost-plausible tier at its lowest effort. Pass: it becomes the incumbent at cost c*; drop the rest of its row; step one tier down. Fail: step right, at most two notches, only into cells projected under c*.
- Project a cell's cost from token profiles **at the same effort**. A profile from another effort misprices it by about the effort ratio. A pruned cell is deferred, not deleted: re-admit it if projections recalibrate.
- Promotion near the floor needs a second run. A lucky pass prunes the true winner; a false fail only costs one step right. A fail inside the noise bar is re-run before stepping right on it.
- Check the dial is alive: if a step right doesn't change realized output tokens, the row is exhausted.
- Walk readings are cache-cold unless each cell is warmed. Say which, and state each cell's billing basis.
- If the top row fails the floor, the flow is at the model's limit: report a quality problem, not a cost one.
- The walk never fires the expensive corner. If the ceiling is wanted, run one declared quality-reference cell (top tier, high effort) outside the walk, marked as such.
- The walk stops itself: no unprobed cell projects under c\*. Don't probe "to be sure".
- Ask, drafting and Assess efforts are engine code: a change ships to every workspace, through the agent image and the hosted pin (`levers.md`).

## Adoption gates: register before round 1

Write these into the plan sign-off before any paid run. A candidate is adopted only if all pass:

1. **Quality.** Held-out score within the noise floor of the incumbent. The floor is registered before round 1 (for example the baseline's best repeat, with the reason), never the baseline mean read after the fact. Also no rise in `error`, `budget_exhausted` or refusal rates.
2. **Cost margin.** Cheaper beyond a stated margin, on a stated pricing basis (catalog row and date, cache-adjusted or flat).
3. **Mechanism.** The predicted cause shows in the rows: "fewer reads" must show as fewer tool calls, not just a smaller bill. A right-mechanism tie and a wrong-mechanism win both get rejected.
4. **Latency (latency climbs).** The percentile chosen up front; ratio to baseline there, with a 95% bootstrap interval that excludes 1, same direction in every run. Ties go to higher quality, then lower cost, then fewer changes.

Each round, the optimizer states a point estimate and an 80% interval for score and cost per cell, plus a falsifier ("if X, the lever is dead"). Compare after the round and widen after misses.

Before handing over a latency result with several kept changes, remove each once in the same pass: its share is how the result moves without it. A change whose removal moves nothing comes out.

## Measurement discipline

- **Usage from rows, measured.** Sum `usage` per row (`../../foundry-eval/references/runner-contract.md`); price it from `catalog.json`. Never estimate tokens from text length.
- **Cache rates per config:** read share = cache reads / (input + reads + writes). Report it beside every cost.
- **Production rows:** `foundry_questions` holds `usd_micros`, `input_tokens`, `output_tokens`; cache reads and writes are in `result`'s `usage` (`cache_read`, `cache_write`, per `contract/ontology_agent/ask_result.json`). Prod reads are read-only and owner-approved.
- **Served model.** Engine hillclimb rows (`crates/eval/src/hillclimb.rs`) carry the requested model (`meta.model_source: "request"`, [runner-contract.md](../../foundry-eval/references/runner-contract.md)). `foundry-evals` rows carry the binding's (`meta.model_source: "binding"`: Go's `llm` stream has no served id), so confirm the served model another way on a smoke case.
- **Replays cost $0 and time nothing.** A replayed row's `latency_s` measures the harness. Time only live runs.
- **Fixed concurrency for timed runs,** low enough to stay clear of rate limits. Defaults: `agent-eval ask` 4; `ask-bench` one ask at a time, no flag; `ask-quality --record` 1 (the RESULTS.md recordings used `--concurrency 8`). Pin it and keep it fixed for the whole search.
- **Interleave configs** (A, B, A, B) inside one run, so service drift lands on both.
- **Warm each config's cache** and drop its first request, or report cold starts apart.
- **Retries out of the comparison.** Compare final attempts; report `retries` and their waits separately. (`foundry-evals`' `latency_s` already sums only each call's last attempt.)
- **Three passes for the kept config,** reported as the mean with its range, never the best pass.
- **Percentiles need cases:** about 100 for p90, 1,000 for p99; repeats of one case don't count. On a 40-case eval, report p50 and call p90 indicative. p50 moves with calls, output and effort; a tail moves with long work, sampling variance or stalls: check which before picking a lever.
- **Selection set is not a holdout.** The split that picks winners is a selection set; the confirm runs on held-out cases, and expect shrinkage.
- **Audit the grader** before grinding at a case that fails every round.
- **Tapes go stale on any request byte.** A changed prompt, effort, cap wording (the model is told its steps, reads and seconds) or `max_tokens` means a live re-record into new tapes.

## Where latency is measured

| What                                                                     | Gives                                                                                | Notes                                                                                                                                                                                   |
| ------------------------------------------------------------------------ | ------------------------------------------------------------------------------------ | --------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| `agent-eval ask-bench` (`crates/eval/src/ask_bench.rs`)                  | Ask live wall, replay wall, each store call, by percentile with bootstrap intervals  | live passes into new `--tapes`, then replays; `--max-usd` required                                                                                                                      |
| `agent-eval ask` (`crates/eval/src/ask/score.rs`)                        | wall p50 and p95 per run                                                             | nearest-rank percentiles                                                                                                                                                                |
| `foundry-evals <eval> --out DIR`                                         | `latency_s` per row                                                                  | time live runs only: a tape answer's seconds are replay time. `titles`, `founder-routing`, `review-advice`, `company-research`, `suggestions`; flags in `../SKILL.md`, Runners per flow |
| Engine hillclimb rows (`agent-eval assess`, `titles`, `run --hillclimb`) | `latency_s` per row                                                                  | wall seconds (`crates/eval/src/hillclimb.rs`); `assess`/`titles` have no tapes yet, so a live run is the first measure                                                                  |
| `foundry_questions`                                                      | `created_at` to `started_at` is queue wait; `started_at` to `finished_at` is the run | `started_at` is the first claim's start (`COALESCE`), so retries count in the run                                                                                                       |

- Production waits include queueing (`foundry.ask.max_running`, 2 per workspace) that no eval sees. Size those from rows, not from an eval.
- The bench numbers above came from us-west-1 on m6id.2xlarge; the dev box is c8g.2xlarge in us-east-2 (`../../foundry-eval/references/ec2.md`). Re-baseline there; don't compare seconds across hosts.

## Stopping

- Prompt rounds: stop after two variants in a row fail to beat the incumbent beyond noise; cap 3 to 4 rounds per model.
- Effort cuts: failures move between runs, so decide on aggregate non-inferiority over runs, never per case.
- Overall: when the joint confirm passes, ship. When it fails, report the best gated config; never re-search on the confirm data.

## Gotchas

- Changing `EFFORT`, `MAX_TOKENS` or `DEFAULT_LIMITS` fails their doctests until updated. That is intended.
- A cost climb that changes an engine request field may need a contract bump in `contract/ontology_agent` and `backend/ontologyagent` (both at 4.40.0). Name the base ref.
- Founder's questions spend the Ask question budget, not Founder's. Attribute them to Ask.
- Workspaces may bring their own models (Settings > AI models). A hosted-default win says nothing about an OpenAI, Bedrock or Ollama workspace.
- Free-priced models (Ollama, compatible servers) report $0. Climb those on seconds only.
