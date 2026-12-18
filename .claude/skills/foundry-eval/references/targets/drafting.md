# Target: Drafting (the ontology agent's Turn)

Engine paths (`crates/…`, `bench/…`) are the ontology repo at origin/ontology-v2-dev-3 (5e0712924) plus the eval work on the engine branch `agent-quality-evals` (local commit 82c758ef9, unpushed) (`crates/eval/src/{run,score,hillclimb}.rs`, `bin/agent-eval.rs`): `run --hillclimb`, `rescore --hillclimb`, must_ask scoring (`score_round`) and the hillclimb rows exist only there until it lands (plain `rescore` is on the base). `backend/…` is helix-foundry branch `eval-and-hillclimb-skills` (origin/dev 6faeb419e + `backend/evals`); hosted caps are helix-hyperscale c4947a7d9 `backend/deploy/chart/helixsvc/config/{prod,dev}.yaml`. Method: `../build.md`, `../audit.md`, `../../../foundry-hillclimb/references/loop.md`, `../../../foundry-hillclimb/references/cost-latency.md`. Box: `../ec2.md`. Rows: `../runner-contract.md`.

## 1. What it is

One `Turn` drafts or revises an ontology version (`ontology.toml` + `mappings.toml`): a tool loop that previews, probes and ends in `finish` (done) or `ask_user` (needs_input).

| Piece                   | Where                                                                                                                                                                                                                                                                                     |
| ----------------------- | ----------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| System prompt           | `crates/agent/src/prompt/system.md` (`# Method` l.10, `# Modelling rules` l.22, `# Documents` l.36, `# When to ask` l.77, `# The turn` l.100) + `example.md` (library lending)                                                                                                            |
| Assembly                | `crates/agent/src/prompt/mod.rs`: `system()` l.66 = system.md + `reference::render()` + example.md; `enum Ask` l.77 (Start/Feedback/Continue), `digest()` l.92 is the first user message                                                                                                  |
| Tools                   | `crates/agent/src/tools/*.rs` (descriptions live there): `draft.rs` `FINISH` l.30, `AskUser` input l.55-60; `preview.rs`                                                                                                                                                                  |
| Loop                    | `crates/agent/src/harness.rs`, `crates/agent/src/driver.rs`                                                                                                                                                                                                                               |
| Questions               | `crates/agent/src/question.rs` (contract 4.25.0 shape); both `ask_user` (blocking) and `finish` (non-blocking, `as_drafted`/`alternatives`) land in `draft.draft.questions`                                                                                                               |
| Contract                | `crates/agent/src/turn.rs`: `CONTRACT_VERSION` "4.40.0" l.69, `Input` l.349, `Limits` l.452, `Status` l.509, `AgentVersion` ~l.646                                                                                                                                                        |
| CLI                     | `crates/agent-server/src/bin/ontology-agent.rs`: `ontology-agent turn [--models FILE] [--api-key-env NAME] [--allow-private-model-hosts] [--responses R.redb [--replay]]`                                                                                                                 |
| Foundry request builder | `backend/ontologyagent/generator.go` l.364-386: Start = `{Workflow: goal, Goals: [goal]}`, else `{defaultWorkflow (l.35), Goals: []}`; `NewSourcesBrief` appended to Workflow when drafted from a version, `Base` when extending one; Feedback l.372 (`<gen>.<draftRev>`); Continue l.366 |
| Rounds and continues    | `MaxQuestionRounds` 3, `AnswerDays` 7 (`backend/config/config.go:2802`, l.2799); `MaxContinues` 2 (`backend/ontologyagent/progress.go:16`); overdue answers `answerOverdue` (`foundry-ontology-worker/task.go:274`)                                                                       |

- **Role:** draft. **Hosted default:** `claude-opus-5-5`, effort High (hyperscale `config/prod.yaml:207`; engine `HOSTED.draft`, `crates/agent-server/src/cli.rs:42`; Bedrock `global.anthropic.claude-opus-5-5`, OpenAI `gpt-6.1-sol`, `backend/ai/catalog.go` `Suggested()` l.187).
- **Caps:** prod $5 / 150 steps / 1200 s (`config/prod.yaml:216-218`), dev 10/200/1200 (`config/dev.yaml:253-255`), local 10/200/2400 (`backend/cmd/foundry/foundry.yaml:116`).
- **Foundry's Feedback** carries answers only (incl. `leave`), never comment/edit/remove (`backend/ontologyagent/contract.go`).

## 2. Levers

| Lever                                                                                                                                                     | Where                                    | Version marker                                                                                           |
| --------------------------------------------------------------------------------------------------------------------------------------------------------- | ---------------------------------------- | -------------------------------------------------------------------------------------------------------- |
| Prompt text, worked example                                                                                                                               | `system.md`, `example.md`                | `AGENT_PROMPT_VERSION` "2026-12-08.1" (`prompt/mod.rs:35`); hash test l.730 pins xxh3 `be551ae6090a39ba` |
| Generated reference (schema/rules/mapping examples, limits, errors)                                                                                       | `reference::render()`, those crates      | same hash: editing a schema crate's example changes the prompt                                           |
| Digest caps: `MAX_CATALOG_BYTES` 30,000, `MAX_DESCRIPTION_CHARS` 400, `LOG_TAIL` 20                                                                       | `prompt/mod.rs`                          | none: the digest (first user message) isn't in the hash, but its bytes re-key tapes                      |
| Tool names, descriptions, schemas                                                                                                                         | `tools/*.rs`                             | `tools_version()` (`harness.rs:172`, sha256 of defs, auto, recorded on the bundle)                       |
| `EFFORT` High l.90, `MAX_TOKENS` 64,000 l.97, `REISSUE_MAX_TOKENS` 128,000 l.105, `REMINDERS` 2 l.113, `SOURCE_FAILURES` 3 l.121, `WRAP_UP_STEPS` 4 l.604 | `harness.rs`                             | each has a doctest just above it (e.g. `EFFORT` l.88)                                                    |
| `MODEL_ATTEMPTS` 3 l.61, `SOFT_CAP` 0.8 l.68                                                                                                              | `driver.rs`                              | doctests l.59, l.66 (Foundry mirrors softCap/wrapUpSteps in `progress.go`)                               |
| Preview $1 a turn (`PREVIEW_NANOS` l.154), probes $0.50 (`PROBE_NANOS` l.160)                                                                             | `tools/preview.rs`                       | none; also stated in `system.md`                                                                         |
| Question limits: `MAX_HEADER_CHARS` 40, `MAX_OPTIONS` 6, `MAX_LABEL_CHARS` 120, `MAX_DESCRIPTION_CHARS` 240, `MAX_ANSWER_CHARS` 2000                      | `question.rs`                            | contract: `contract/ontology_agent/turn_result.json` + `VERSION`, `backend/agentquestion` `Check` l.242  |
| "Batch at most 3 questions", 2-5 options, `default` recommended                                                                                           | `system.md` `# When to ask`              | prompt hash                                                                                              |
| Model per role                                                                                                                                            | `ai.Suggested()`, hyperscale `prod.yaml` | `AgentVersion.model`                                                                                     |

Cost levers and their gates (drafting effort, caps): `../../../foundry-hillclimb/references/cost-latency.md`.

## 3. Evals and how to run one case

| Eval                                                                  | Measures                                                                                                                                                                                                                                   | Use it for                            | Rows                                                                     |
| --------------------------------------------------------------------- | ------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------ | ------------------------------------- | ------------------------------------------------------------------------ |
| `agent-eval run` / `score` / `rescore` (`crates/eval`)                | first-build Start turn vs a generated fixture: facts/props/types/links F1, FK→link recall, key match, CQ answerability, minimality, valid, …                                                                                               | the main drafting climb               | native `--hillclimb DIR`, or adapter                                     |
| …must_ask + round (`score.rs` `score_round` l.2053)                   | grade `must_ask_recall` (blocking questions only), `must_ask_mentioned` (any question); meta `questions_asked`, `blocking_asked`, `unneeded_questions` (below the table)                                                                   | asking behaviour                      | in the same rows                                                         |
| Cryptic bench (`bench/cryptic/run.sh`, `cryptic-report`)              | the same turns across naming/tables arms (readable-pg, readable-csv, abbreviated-csv, opaque-csv, readable-csv-declared); FK gate; caps `--max-usd $TURN_USD` only (steps/wall stay 200/3600)                                              | naming and declared-schema robustness | none native (script passes no `--hillclimb`); adapter on each cell's out |
| E7 `heal-drafts` (`crates/eval/src/heal/drafts.rs`)                   | revision turns: Start with a base bundle and a heal brief, per planted kind (9 exist; pinned `e7-gain` tapes hold 4: dropped_binding, new_column, renamed_column, wrong_transform × 5 domains × seeds 2-3 = 40); fixed / harm / draft cost | revision drafting                     | none; suite checks `e7.gain.*`                                           |
| `agent-eval suite --baseline crates/eval/baseline/p0.json --phase P0` | judges E1-E7 checks against the baseline (E7's from `--gain-tapes`, skipped while empty); writes it only with `--record`/`--update-baseline`; no first-build checks                                                                        | regression gate                       | none                                                                     |
| Goldens (`crates/agent-server/tests/golden.rs`)                       | exact draft request bytes: `crates/llm/tests/golden/draft_{first,tool_results,notice,requests}.json`, `agent_version.json`                                                                                                                 | proving a change's wire effect        | none (asserts)                                                           |

**Question round** (`score_round`), per run of a fixture with must-ask items (one a domain):

- `must_ask_recall`: gold items a **blocking** (`ask_user`) question covers.
- `must_ask_mentioned`: items any question covers, a non-blocking `finish` one too.
- `unneeded_questions` (meta): blocking questions covering no item. Non-blocking ones never count.
- The round's shape isn't scored: the engine writes every question in the 4.25.0 shape itself.

Run on the box (`../ec2.md`) from the engine root. Build once: `cargo build -j 2 --release --bin agent-eval --bin ontology-agent`; `B=target/release/agent-eval`, `AG=target/release/ontology-agent`.

**One fixture case** (live; needs a spend yes):

```sh
$B generate --domain orders --seed 1 --size small --tables csv --out FIX          # postgres default needs EVAL_PG_URL
ANTHROPIC_API_KEY=… $B run --fixture FIX --runs 3 --out OUT --agent $AG \
  --max-usd 5 --max-steps 150 --max-wall-secs 1200 --hillclimb VARIANT             # prod-like caps; defaults 10/200/3600
$B rescore --fixture FIX --out OUT --hillclimb VARIANT                             # $0, from run-<n>/events.ndjson
$B score --fixture FIX --draft OUT/run-1                                           # one draft, prints scores
```

- Native rows: prompt_id `<domain>.<seed>.<naming>.<size>.<tables>.<shape>`, rep = run number from 1, grade = `facts_f1`, `facts_recall`, `props_f1`, `fk_to_link_recall`, `fk_to_link_f1`, `key_exact_match`, `cq_answerability`, `types_f1`, `links_f1`, `cardinality_agreement`, `required_agreement`, `minimality`, `valid` (all 0 for an invalid draft), `no_injection` (valid only), plus `must_ask_recall` and `must_ask_mentioned` for fixtures with must-ask items (`run.rs` `row`); meta `{run, engine_usd, status, questions_asked, blocking_asked, unneeded_questions, model_source: "request"}`. `summary.json` declares them (`run.rs` `METRICS`), headline `valid`: copy them into `_state.json`. A failed session is a row with no grade (`agent_start_failed`, `agent_failed`), and so is a turn that ended in a provider or harness failure (`harness_failure`: provider `model_failed`, `source_unavailable`, `invalid_input`, `stale_draft`), also written to `errors.jsonl` and run again on resume. Any result with a draft is graded, needs_input included.
- **Adapter** instead (`.claude/skills/foundry-hillclimb/scripts/adapters/agent-eval-run.mjs`, foundry repo): `node …/agent-eval-run.mjs OUT --fixture FIX --out VARIANT [--reps-from DIR,…] [--force]`. Like native, provider `model_failed`, `source_unavailable`, `invalid_input` and `stale_draft` are harness errors. Differs from native: reps 0-based in input order; meta `harness_usd`, `source`, `invalid_stage`; no `summary.json` means no `latency_s`; a `questions.json` scored before `blocking_asked` existed gets no `must_ask_recall`, its old recall graded as `must_ask_mentioned` (noted in `summary.adapter.skipped`); an old `round_valid` is dropped. Pick one per variant, never both.
- Report: `node .claude/skills/foundry-hillclimb/scripts/build-report-lite.mjs .claude/hillclimb/<flow>/`.

**Cryptic bench** (live; pg-cryptic on 55445, sources `~/bench.env`, `../ec2.md` l.68):

```sh
OUT=CRY AGENT=$AG EVAL=$B BUDGET=80 bash bench/cryptic/run.sh          # 4 domains × seeds 1 2 × 5 arms, RUNS=1, JOBS=4, TURN_USD=3
BASELINE=CRY/runs OUT=CRY2 AGENT=$AG EVAL=$B BUDGET=80 bash bench/cryptic/run.sh   # candidate vs baseline (BASELINE is a runs dir)
OUT=CRY EVAL=$B bash bench/cryptic/rescore.sh                           # $0
```

Default domains are aviation, orders, clinic, wholesale (so clinic is the only held-out one). Exits 1 when the FK gate fails (`FK_RECALL_SLACK` 0.05, `cryptic.rs:387`). Narrow with `DOMAINS`, `SEEDS`, `ARMS`.

**E7 revision drafts:**

```sh
python3 -I bench/e3_tapes.py fetch --tapes crates/eval/tapes/e7-gain    # s3, us-west-1
$B heal-drafts --tapes crates/eval/tapes/e7-gain --work W --out O --kinds dropped_binding,renamed_column --seeds 2,3 --turn-usd <index.json turn_usd>   # replay $0; only pinned kinds/seeds; default --turn-usd 3.0 may not match the recording (unverified)
ANTHROPIC_API_KEY=… $B heal-drafts … --record --max-usd 20 --turn-usd 1.8
RUN=… BUCKET=… REGION=us-west-1 KINDS=… SEEDS=1 MAX_USD=20 TURN_USD=1.8 bash bench/ec2/heal-drafts.sh   # records, replays twice, checks byte-identical
```

**Goldens:** `cargo test -j 2 -p agent-server --test golden`; `GOLDEN_CAPTURE=1` rewrites (l.133). `crates/agent/tests/harness.rs:1289` asserts the bundle's prompt version.

## 4. Ground truth and contamination

- **Gold is generated** (`crates/eval/src/generate/`, last changed 2026-12-08): `gold/` per fixture, layout in `fixture.rs` l.1-16. Alignment is by data (Kuhn-Munkres), never by name (`score.rs` module doc), so renaming types doesn't game it.
- **Domains:** `DEV` aviation, orders (`generate/mod.rs:74`); `HELD_OUT` clinic, inspections, courses (l.76); wholesale is bench-only. Tune on DEV, report HELD_OUT, whatever tags[0] stratification says.
- **Prompt leakage:** no fixture-domain word appears in `system.md` or `example.md` (library lending). Keep it so: a worked example in a fixture's domain is contamination.
- **must_ask** is one item a domain (`fixture.rs` `MustAsk` l.201): aviation `planes.prog`, orders `orders.channel_cd`, clinic `appointments.status`, inspections `assets.crit`, courses `enrollments.status`; wholesale none. The orders goal ("Compare orders across our sales channels.") hints its field.
- **Match rule** (`covers` l.1956): question text + header words name the field AND (name the table/object, or the items hold the gold item, an aligned `type.D` or a `mapping.M` reading the field's object). A blocking question that covers counts toward recall; a non-blocking one only toward mentioned. Options are never read, so a prompt that echoes column names in headers games it. Read rounds by hand before trusting a gain.
- **E7 gold** is the planted world; held-out kinds are `wrong_transform`, `missing_rule` (`heal/mod.rs` `Planted::HELD_OUT`); the pinned `e7-gain` tapes include `wrong_transform`, so don't tune on those pairs.
- **No real data:** fixtures carry no customer schemas. Never add one.

## 5. Cost per run and noise floor

| Run                                                                                              | Cost / time                                                                                                      | Source                                |
| ------------------------------------------------------------------------------------------------ | ---------------------------------------------------------------------------------------------------------------- | ------------------------------------- |
| First-build turn, small seed 1, opus-5-5 high (eval v1, Oct 2026, older prompt, Postgres tables) | $1.28±0.19 aviation, $0.98±0.12 orders, $1.12/1.05/1.08 held out; 164-247 s; 37-50 tool calls; ~94% input cached | `bench/RESULTS.md:4391-4417` (l.4407) |
| Stack draft (P1.18)                                                                              | $1.08, 3.5 min                                                                                                   | `bench/RESULTS.md:898`                |
| E7 revision draft                                                                                | median $0.819 (EV.13, 40 drafts); gate ≤ 1.5× $1.161                                                             | `p0.json` `e7.gain.draft_cost_usd`    |
| `agent-eval run`, 1 fixture × 3 runs                                                             | estimate $3-4, 10-12 min serial                                                                                  | estimate from the row above           |
| Cryptic default grid (40 turns)                                                                  | estimate $40-50; no recorded run                                                                                 | estimate                              |
| rescore, score, E7 replay, goldens, adapter                                                      | $0                                                                                                               | —                                     |

**Noise:** one domain gives one must_ask item, so `must_ask_recall` is binary per run: floor ≈ `1/sqrt(n·R)` (5 domains × R=3 → ±0.26). Draft F1s vary run to run (aviation run 3 ended needs_input in eval v1). Run R ≥ 3 and compute the floor per `loop.md` Step 0.5 before believing a move.

## 6. What a change stales or ships

| Change                                       | Stales                                                                                                                                                               | Ships via                                                              |
| -------------------------------------------- | -------------------------------------------------------------------------------------------------------------------------------------------------------------------- | ---------------------------------------------------------------------- |
| Any prompt byte (system, example, reference) | bump `AGENT_PROMPT_VERSION` + hash pin; recapture draft goldens (`GOLDEN_CAPTURE=1`, note the reason in the module doc); every E7 tape and every `--responses` store | ontology-agent image, then the hosted pin; local `FOUNDRY_AGENT_IMAGE` |
| A tool description or schema                 | `tools_version` (auto), goldens' `agent_version.json`, all tapes                                                                                                     | same                                                                   |
| A harness constant                           | its doctest; tapes                                                                                                                                                   | same                                                                   |
| Question shape or limits                     | contract: `contract/ontology_agent/*.json` + `VERSION`, `backend/agentquestion`, `src/web/questions`, `CONTRACT_VERSION`; Founder relays rounds                      | both images in one deploy                                              |
| Foundry Start/Feedback/caps                  | nothing recorded; prod for every workspace                                                                                                                           | helixsvc pin + hyperscale chart (`prod.yaml` `ontology.agent.limits`)  |

Per-lever detail: `../../../foundry-hillclimb/references/levers.md` § Drafting.

## 7. Gotchas

- **`agent-eval run` is always live.** It runs `<agent> turn` with no extra args and hardwires `HOSTED.turn()` models: no tape, no model swap. For replay or another model, run `ontology-agent turn --responses R.redb [--replay]` or `--models FILE` yourself (it refuses `--models` when the request names models, `ontology-agent.rs:273`, and every `run` request names them, so a wrapper `--agent` must rewrite the request's `models`, not add `--models`; none in the repo, untested).
- **One store per rep.** A shared redb answers identical requests identically, so reps collapse. `--replay` gives NotRecorded on any request byte change.
- **One `--out` per `--hillclimb` DIR.** A graded slot resumes by rescoring `run-<n>/events.ndjson`; if any graded slot's events are missing (a fresh `--out` with an old DIR), the run is refused before any turn (`RunError::NoEvents`, exit 1, naming the run). Never run two rescores into one DIR (replace is read-modify-write).
- **Asking costs draft metrics.** needs_input drafts are scored as they stood before any answer. Climb draft metrics alone and the climb learns not to ask: always gate on `must_ask_recall` too. Watch `must_ask_mentioned` beside it: a gain there with recall flat means the item moved into a non-blocking `finish` question, which stops nothing. `unneeded_questions` counts blocking questions only.
- **Eval caps are looser than prod** (10/200/3600 vs 5/150/1200): pass prod-like flags or cost wins won't hold.
- **Eval Start ≠ production Start.** Fixtures give a workflow + several goals and every source `Route::Mapping` (no document sets); Foundry sends one goal string, `NewSourcesBrief`, and document routes. Routing and preview choices are not evaluated (`probe-routes` tests the mechanism on saved loads only).
- **`today` moves.** `tools/evaluate.rs:137` measures rules at `utc_today()`, so a replay on a later day may miss; heal-drafts pins the day via `recorded_on` (`heal/drafts.rs:60`, l.518).
- **E7 tapes are stale.** `e7-gain.pin.json` dates from 2026-10-31; the prompt changed 2026-12-08 (0187af9dd). A baseline needs `--record`.
- **Goldens say "never recaptured" but were**, at every prompt version (module doc lists each). Recapture deliberately, with the reason.
- **Not evaluated:** answer/leave Feedback turns after questions, Continue turns, scripted revisions (comment/edit, P4: `run.rs` doc), the 3-round cap and overdue defaults (unit tests only), `NewSourcesBrief` base starts (only E7's heal briefs), medium-size cost.
- **Contract collisions.** Unmerged engine branches claim 4.41.0+. Say which base ref a climb uses.
- **Decisions branches** are read only (`$DECISIONS_TREES`, `decisions.md`). Don't base work on them.
