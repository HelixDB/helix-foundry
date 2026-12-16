# Target: Ask (the Analyst; Founder's `helix_foundry_ask`)

Engine paths (`crates/…`, `bench/…`) are the ontology repo at origin/ontology-v2-dev-3 (5e0712924). `backend/…` is helix-foundry origin/dev. Method: `../build.md`, `../audit.md` (its Ask rows are not repeated here), `../../../foundry-hillclimb/references/loop.md`, `../../../foundry-hillclimb/references/cost-latency.md`. Box: `../ec2.md`. Rows: `../runner-contract.md` (not written yet; the adapters' headers say what they read).

## 1. What it is

One question over one load: a tool loop on `agent::driver`, ending in `answer` or `cannot_answer`.

| Piece                   | Where                                                                                                                                                           |
| ----------------------- | --------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| Loop, request per step  | `crates/ask/src/run.rs` (`Ask::run`, `request()` at l.642)                                                                                                      |
| System prompt           | `crates/ask/src/context.rs`: `ROLE` l.33, `system()` l.466, `cq_queries()` l.903, `user()` l.1295                                                               |
| Tools                   | `crates/ask/src/tools.rs`: `Tool::ALL` l.169, 12 reads + `answer` + `cannot_answer`                                                                             |
| First read              | `crates/ask/src/profile.rs`: `load_profile`, recorded as evidence e1                                                                                            |
| Citation check          | `crates/ask/src/cite.rs`: every `[cN]` names a target a result showed                                                                                           |
| gRPC                    | `crates/agent-server/src/ask.rs`; sidecar `--max-concurrent-asks`                                                                                               |
| Foundry request builder | `backend/workers/foundry-ask-worker/run.go` `request()` l.333; models `ai.Resolved.Ask()` (`backend/ai/agent.go:52`) at l.186                                   |
| Contract                | `4.40.0`: `crates/agent/src/turn.rs:69`, `backend/ontologyagent/contract.go:24`; the worker refuses a mismatch (`run.go:160`)                                   |
| Founder's use           | MCP tool `helix_foundry_ask` (`backend/integration/foundry.go`, text `askTodayText`/`askDocumentText` l.146-150); prompt `backend/agent/prompt.go` l.34, 59, 66 |

- **Role:** ask. **Hosted default:** `claude-sonnet-5-5` (helix-hyperscale origin/dev (c4947a7d9) `backend/deploy/chart/helixsvc/config/prod.yaml:208`; engine `HOSTED.ask`, `crates/agent-server/src/cli.rs:44`; Bedrock `global.anthropic.claude-sonnet-5-5`, `backend/ai/catalog.go` `Suggested()`). Workspaces may bring their own provider.
- **Founder:** writes its own question text, calls the tool (at most 3 a turn, `maxAsksPerTurn`, `backend/agent/loop.go:56`), and is told to show the answer as it comes (`prompt.go:34`, l.113). The question runs through the same worker and spends the Ask budget. Its rows are `origin = 'founder'` (migration `20261231030000`).

## 2. Levers

No Ask prompt-version constant exists. The guard is the tape: any request byte changes `Request::key`.

| Lever                                                                                                                                                                                                                                                   | Where                                                                                                                                                                                                                                                                                                                 | Version marker                                                                                         |
| ------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- | --------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- | ------------------------------------------------------------------------------------------------------ |
| Prompt text: `ROLE`, `DOCUMENTS` l.315, `HELD` l.417, `FOLLOW_UP` l.458, `VALID_AT` l.535, `THROUGH_ITS_SOURCES` l.551, `PARTIAL` l.559, `STYLE`/`SHORT`/`DETAILED` l.1220-1233                                                                         | `context.rs`                                                                                                                                                                                                                                                                                                          | none; tapes stale                                                                                      |
| CQ section, query reference, graph card                                                                                                                                                                                                                 | `context.rs` `cq_queries`, `query_reference` l.964; `crates/ask/src/graph.rs` `card()`                                                                                                                                                                                                                                | none                                                                                                   |
| Tool names, descriptions, schemas, result shaping (`MAX_RESULT_BYTES` 6,144, l.92)                                                                                                                                                                      | `tools.rs`                                                                                                                                                                                                                                                                                                            | none; llm goldens `crates/llm/tests/golden/ask_*.json`                                                 |
| `EFFORT` Medium l.92, `MAX_TOKENS` 16,000 l.99, `REISSUE_MAX_TOKENS` 32,000 l.106, `MIN_STEP_TOKENS` 1,024 l.114, `REMINDERS` 2 l.121, `MAX_WALL_SECS` 299 l.130, `STALL_DIVISOR` 3 l.145, `DEFAULT_LIMITS` $0.50/20/240 s l.158, `NEAR_READS` 2 l.1109 | `run.rs`                                                                                                                                                                                                                                                                                                              | doctests pin `EFFORT`, `MAX_TOKENS`, `REMINDERS`, `NEAR_READS`, `DEFAULT_LIMITS`; the rest only bounds |
| Profile (`MAX_READS` 40, `MAX_TIME` 8 s, …)                                                                                                                                                                                                             | `profile.rs` l.104-173                                                                                                                                                                                                                                                                                                | none                                                                                                   |
| Per-question caps                                                                                                                                                                                                                                       | `backend/config/config.go` `AskConfig` (struct l.779, defaults l.2863): `max_usd` 0.5, `max_steps` 20, `max_wall_secs` 240, `max_reads` 12, `read_wall_ms` 5000, `read_scan_entities` 20000, `helix_timeout_secs` 30; local `backend/cmd/foundry/foundry.yaml:140` (299 s wall, reads 150 s / 1,000,000, helix 150 s) | config keys shared with hosted: change on purpose                                                      |
| Model per role                                                                                                                                                                                                                                          | `ai.Suggested()`, hyperscale `prod.yaml`                                                                                                                                                                                                                                                                              | E3 refuses other models (§7)                                                                           |
| Founder's ask wording                                                                                                                                                                                                                                   | `backend/agent/prompt.go`                                                                                                                                                                                                                                                                                             | `PromptVersion` `assistant-25` (l.13)                                                                  |

Cost levers and their gates: `../../../foundry-hillclimb/references/cost-latency.md`.

## 3. Evals

| Eval                                                                                            | Measures                                                                                                                                                  | Gold                                                       | Use it for                                                | Adapter              |
| ----------------------------------------------------------------------------------------------- | --------------------------------------------------------------------------------------------------------------------------------------------------------- | ---------------------------------------------------------- | --------------------------------------------------------- | -------------------- |
| `agent-eval ask` (`crates/eval/src/ask/`)                                                       | outcome (answered vs cannot_answer), CQ entity recall/precision/named, steps, reads, $, wall                                                              | `gold/cqs.json`; set expectations                          | quick fixture loop; model swaps (`--model`); `--style`    | `agent-eval-ask.mjs` |
| …with `bench/ask/hard/*.json`                                                                   | 20 questions (4 × 5 domains), all set `vague`                                                                                                             | none beyond answered                                       | realistic open questions; pair with `judge.py`            | same                 |
| E3 `agent-eval ask-quality` (`crates/eval/src/ask_quality.rs`)                                  | temporal story and update chains: correct / abstain / wrong / build / error / stale, citation precision, hallucinated as-of, held_not_cited, Wilson gates | `crates/eval/fixtures/temporal/<set>/gold/questions.json`  | the main code-graded baseline; prompt climbs; no CQ items | `ask-quality.mjs`    |
| `documents_live` + held-out gate (`crates/ask/tests/documents_live.rs`, `held_out_gate/mod.rs`) | documents behaviour: right (3 graders), covered, kept hedges; recommend and contest answers end `Recommendation: <name>`                                  | frozen code graders (475d0bbcd, bef6d0e10)                 | document-reading changes; the 5-load gate is held out     | `documents-live.mjs` |
| `guide-ask` / `guide-grade` (`crates/eval/src/guide.rs`)                                        | real questions on saved real loads, at their own `asked_at`                                                                                               | hand-written `Key` (right + decoys), judge verdicts cached | confirming a fixture win on real data                     | none                 |
| `lists` (`crates/eval/src/ask/lists.rs`)                                                        | count stated, list complete, no unexplained partial (60/121/250/250)                                                                                      | the generated world                                        | list and paging changes                                   | none (asserts)       |
| `ask-bench` (`crates/eval/src/ask_bench.rs`)                                                    | live and replay wall, per store call                                                                                                                      | n/a                                                        | latency only                                              | none                 |
| `bench/ask/judge.py`                                                                            | blind pairwise, usefulness/specificity/honesty 1-5 + winner                                                                                               | none (preference)                                          | a second opinion on hard sets                             | none                 |

Run on the box (`../ec2.md`) from the engine root, `B="cargo run --release -p eval --bin agent-eval --"`.

**One fixture case, live** (needs a spend yes):

```sh
$B generate --domain orders --seed 1 --size small --tables csv --out FIX
echo '[{"id":"hard.never_ordered","question":"Which products have never been ordered?","set":"vague"}]' > q.json
ANTHROPIC_API_KEY=… $B ask --fixture FIX --out OUT --questions q.json --concurrency 1 \
  --limit-reads 12 --helix-url http://localhost:6969      # prod-like; drop --helix-url for memory
$B ask … same flags … --replay   # $0 from OUT/responses.redb; a changed flag changes the request -> NotRecorded
node .claude/skills/foundry-hillclimb/scripts/adapters/agent-eval-ask.mjs OUT/results.json --out VARIANT   # foundry repo
```

- Helix for `helix_query` (as `bench/ec2/run-ask.sh` does): `docker run -d --name helix -p 6969:8080 -e HELIX_HTTP_ADDR=0.0.0.0:8080 -e HELIX_GRPC_ADDR=127.0.0.1:8081 -e DB_PATH=db/ -e HELIX_DATA_DIR=/data -v DIR:/data ghcr.io/helixdb/helixdb:a29a8d4` (DIR owned by 65532).
- Sets in a questions file: `cq` (needs start and answers), `vague`, `out_of_scope` (`crates/eval/src/ask/questions.rs`).
- Domains: aviation and orders are dev; clinic, inspections, courses are held out (`crates/eval/src/generate/mod.rs:55`). Tune on dev, report held out.
- `run-ask.sh` runs 5 domains at `SIZE=medium` by default and assumes `/mnt/nvme` and `~/ask.env`: adapt paths per `../ec2.md`, don't run it verbatim.

**E3** (replay $0 once tapes are fetched; AWS read on the bucket, unverified from the dev box):

```sh
python3 -I bench/e3_tapes.py fetch                                   # story -> crates/eval/tapes/e3/
python3 -I bench/e3_tapes.py fetch --tapes crates/eval/tapes/e3-chains
python3 -I bench/e3_tapes.py fetch --tapes crates/eval/tapes/e3-chains-p3
$B ask-quality --set story > report.json                             # also: chains, chains-p3
ANTHROPIC_API_KEY=… $B ask-quality --set story --record --max-usd 20 --concurrency 8 > report.json
OPENAI_API_KEY=… $B ask-quality --set story --judge --max-usd 1      # build answers only, advisory
node .claude/skills/foundry-hillclimb/scripts/adapters/ask-quality.mjs report.json --out VARIANT --questions crates/eval/fixtures/temporal/story/gold/questions.json
```

`agent-eval suite --baseline crates/eval/baseline/p0.json --phase P0` replays E3 into the baseline checks.

**documents_live:**

```sh
cargo test -p ask --test documents_live                              # re-grade committed answers, $0
ANTHROPIC_API_KEY=… DOCUMENTS_LIVE_LOAD=hotels DOCUMENTS_LIVE_REPEATS=3 \
  cargo test -p ask --test documents_live -- --ignored --nocapture > live.out   # one load; drop LOAD for all 8
DOCUMENTS_LIVE_RECORDED=live.jsonl cargo test -p ask --test documents_live recorded -- --nocapture
```

The live run prints one JSON line per question; keep those lines as `live.jsonl`. Loads: 3 pinned (hiring, tender, haulage) + 5 held out (`held_out_gate`: offices, hotels, charters, generators, hosting). `DOCUMENTS_LIVE_ONLY` takes question ids (`recommend`, `follow_up`, `negative`, `contest`, `table_count`).

**guide-ask** (saved loads hold customer text: never commit, never send outside):

```sh
$B guide-ask LOADS --cases cases.json --out OUT --max-usd X [--repeats 3] [--only ids]
$B guide-grade OUT --keys keys.json --verdicts v.jsonl [--record --max-usd X]   # judge claude-opus-5-5
```

Each load dir holds the saved load plus `ask.json` (the worker's `AskRequest`) and `meta.json`. No Foundry tool exports one today: build it from a stack with the owner's approval.

**Others:** `cargo test -p eval --test lists` ($0 scripted; `-- --ignored` with `OLLAMA_BASE_URL`, `OLLAMA_MODEL`). `$B ask-bench --store helix --helix-url URL --label L --tapes NEWDIR --max-usd X`(defaults`--questions 30 --repeats 5`). `python3 bench/ask/judge.py BASE_RUN NEW_RUN OUT`(expects`run-ask.sh`'s layout: `<run>/<domain>/results.json`, `<run>/fixtures/<domain>/task.json`).

No Foundry-side offline path: the mock (`mock/routes/questions.ts`) scripts answers; `pnpm e2e:stack` with `FOUNDRY_STACK_MODELS=1` asks one live question.

## 4. Ground truth and contamination

- **CQ rule.** `agent-eval ask` writes every gold CQ into `draft_json` as `cq.<id>` (`crates/eval/src/ask/mod.rs:356-387`), and `cq_queries()` prints each with its worked typed query. So the `cq` set measures copying. No flag strips them: for a clean run drop `cq.*` items in the harness (a patch, not a flag), else score `cq` apart. The adapter tags those rows `cq-contaminated`. Details: `../audit.md` §1.
- **Who carries CQ items:** E3 (`ask_quality.rs:1814`), documents_live (l.1770) and lists send `draft_json: "{}"`, so they are clean, but they never exercise the CQ section production has. guide-ask sends the real version's draft: a question worded like one of its CQs is contaminated there too.
- **`valid_at`** drops the CQ section, the query reference and the graph card (`context.rs:504`).
- **New gold for hard questions:** compute it by running the equivalent typed query over the load (`query` tool or Read). No harness does that yet.
- **Labels from people:**
  - `foundry_question_ratings` (`backend/store/migrations/20261231010000_…`): 1-5 per person per answered or cannot_answer question, with a note. It is on origin/dev; check whether hosted has applied it before you rely on it.
  - `foundry_questions.origin` (web, mcp, grantee, founder, automation) lets you sample by caller.
  - Prod reads are read-only and owner-approved. Never put real question text in fixtures.
- **Preference** (`judge.py`): a ranking with no absolute truth. It is same-family (Opus judging Sonnet).

## 5. Cost per run and noise floor

| Run                                                          | Cost / time                                                                         | Source                                     |
| ------------------------------------------------------------ | ----------------------------------------------------------------------------------- | ------------------------------------------ |
| E3 story record, 702 asks (234 × 3)                          | $14.54, $0.021 an ask, 10 min 21 s at `--concurrency 8`                             | `bench/RESULTS.md:601`                     |
| E3 all three sets, 538 questions, 1,614 asks                 | $44.13 incl. re-passes (story $17.29, chains $10.80, chains-p3 $12.96, judge $0.03) | `bench/RESULTS.md:1467-1474`               |
| E3 chains only                                               | $3.01                                                                               | `bench/RESULTS.md:3714`                    |
| E3 replay, adapters, documents_live re-grade, lists scripted | $0                                                                                  | —                                          |
| documents_live live                                          | about $1.50 a repeat (all loads, as far as the text says)                           | `#[ignore]` text, `documents_live.rs:1805` |
| `ask-bench` 30 × 5 live + replay                             | $2.42 to $2.99                                                                      | `bench/RESULTS.md:338`, l.652              |
| `agent-eval ask`, 20 hard questions on medium fixtures       | estimate $0.4-1 (E3's $0.02 an ask, larger fixtures)                                | estimate                                   |
| Ask live latency                                             | p50 5.6 s, p95 8.2 s (replay p50 27 ms)                                             | `bench/RESULTS.md:347-348`                 |

**Noise:**

- E3 asks each question 3 times (`SAMPLES`, `ask_quality.rs:182`) and gates on Wilson bounds.
- A tool-wording change moved one question from 3/3 to 1/3 with identical taped tool outputs (`RESULTS.md:1470`, l.1473). Read single-question moves as noise.
- `agent-eval ask` asks once per run. `judge.py` judges once; its docstring says a few wins either way on 20 are noise.
- Run R ≥ 3 and compute the floor as `loop.md` says (≈ `1/sqrt(n·R)` for a pass rate).

## 6. What a change stales or ships

| Change                                        | Stales                                                                                                                                                                                                | Ships via                                                                                        |
| --------------------------------------------- | ----------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- | ------------------------------------------------------------------------------------------------ |
| Any `crates/ask` prompt, tool or profile byte | every E3 tape (re-record, then `bench/e3_tapes.py pin s3://…tar.gz --region us-west-1` and commit the pin); every `agent-eval ask` store; llm goldens; `documents_live` pinned grades if answers move | ontology-agent image, then the hosted pin; local `FOUNDRY_AGENT_IMAGE` (`local/compose.yaml:34`) |
| A run constant                                | its doctest, same patch                                                                                                                                                                               | same                                                                                             |
| An Ask request field                          | `contract/ontology_agent/*.json` + `VERSION`, `backend/ontologyagent`, engine `CONTRACT_VERSION`: released together                                                                                   | both images in one deploy                                                                        |
| `foundry.ask.*` config                        | nothing recorded; prod behaviour for every workspace                                                                                                                                                  | helixsvc pin + hyperscale chart (prod sets its own `ask:` block, `prod.yaml:260`)                |
| Founder ask wording                           | voice eval reruns; bump `PromptVersion`                                                                                                                                                               | helixsvc pin                                                                                     |

Per-lever detail: `../../../foundry-hillclimb/references/levers.md` (not written yet).

## 7. Gotchas

- **Tapes are stale on dev-3.** All three E3 pins date from 2026-11-06 (`1b10224f4`), and `context.rs` changed since (12-08, 12-09, 12-14). Expect Stale on a replay at head (not run here). A baseline needs `--record`.
- **One request, one answer.** `Tape` replays any identical request (`crates/llm/src/messages/tape.rs`). To get reps from `agent-eval ask`, use a fresh `--responses` file per rep, then merge with the adapter's `--reps-from`. E3 keeps one store per sample.
- **E3 pins the model.** It refuses a turn served by any model but `ASK_MODEL` (`ask_quality.rs:220`), so climb model swaps on `agent-eval ask --model`.
- **E3 runs on memory only.** Helix loads are named by build time.
- **Record on an idle box.** At `--concurrency 8` next to builds, questions ran past their time and left 101 asks unrecorded (`RESULTS.md:1469`). Other agents share the box: check first.
- **Eval vs production requests** (`run.go:333` vs `crates/eval/src/ask/mod.rs:416-437`):

  | Field                    | Production                                                        | `agent-eval ask`                              | E3                            | documents_live           |
  | ------------------------ | ----------------------------------------------------------------- | --------------------------------------------- | ----------------------------- | ------------------------ |
  | `draft_json`             | version draft (real CQs)                                          | gold CQs                                      | `{}`                          | `{}`                     |
  | `questions_json`         | drafter's questions                                               | `[]`                                          | `[]`                          | per load                 |
  | `history`                | last 5 turns (`MaxAskHistory`, `backend/ontologyagent/ask.go:25`) | none                                          | none                          | follow-up questions only |
  | `max_reads`              | 12                                                                | none unless `--limit-reads`                   | none                          | none                     |
  | `max_usd` / wall         | $0.50 / 240 s (local 299)                                         | $0.50 / 240                                   | $0.50 / 299                   | $1.00 / 240              |
  | `read` limits            | 5 s / 20,000 (local 150 s / 1,000,000)                            | none                                          | none                          | none                     |
  | `helix_query`            | live                                                              | fails on memory (`127.0.0.1:9`, `mod.rs:391`) | fails (`127.0.0.1:9`, l.1817) | fails (memory store)     |
  | style, focus, visibility | per workspace, question, grantee                                  | `--style` only                                | none                          | none                     |
  | `goal`                   | generation goal (none for grantees)                               | fixture goals                                 | fixed `GOAL`                  | per load                 |

- **Prompt shape varies by request.** `valid_at`, visibility (`PARTIAL`, `THROUGH_ITS_SOURCES`) and documents (`DOCUMENTS`, `HELD`) pick different sections. A climb on one shape says nothing about the others.
- **Hard sets have no gold.** They are all `vague`: the only code grade is "answered". Quality there comes from `judge.py` or hand reading.
- **Contract collisions.** Unmerged engine branches already claim 4.41.0 (for example origin/ask-budget-limit). Say which base ref a climb uses.
- **Founder sees Ask changes directly.** It doesn't paraphrase, so an Ask answer change is a Founder change. Rerun the voice eval (adapter `voice-eval.mjs`; no `founder.md` target yet) when answers change shape.
- **Decisions branches** rewrite `profile.rs` (`/Users/xav/GitHub/decisions-worktrees/ontology`, read only; `decisions.md`). Don't base work on them.
