# Runner contract: what every eval writes

What `foundry-evals` (Go), the engine's hillclimb writers (Rust) and the adapters emit, read from the code. Method lives elsewhere: [build.md](build.md), [audit.md](audit.md), [ec2.md](ec2.md), [loop.md](../../foundry-hillclimb/references/loop.md), [cost-latency.md](../../foundry-hillclimb/references/cost-latency.md). The report side is `../../foundry-hillclimb/scripts/build-report-lite.mjs` and the claude-api hillclimb schema (`SCHEMA.md`, and the `results.jsonl` section of `eval-hillclimb.md`; unverified: neither file is in these repos). `backend/…` is helix-foundry; `crates/…` is the engine.

## Writers at a glance

|                                       | Go `foundry-evals`          | Rust `eval::hillclimb` (`run --hillclimb`, `assess`, `titles`)                    | Adapters (`scripts/adapters/*.mjs`)                     |
| ------------------------------------- | --------------------------- | --------------------------------------------------------------------------------- | ------------------------------------------------------- |
| Failed (case, rep) in `results.jsonl` | no: `errors.jsonl` only     | yes: `status: "error"`, `failure_class`, `error`, no `grade`; also `errors.jsonl` | yes, as Rust                                            |
| `rep` starts at                       | 0                           | 1 (`run`: the run number)                                                         | 0, per id in input order                                |
| `progress.txt`                        | yes                         | no                                                                                | no                                                      |
| Harness hash                          | yes, `--expect-harness`     | no                                                                                | no                                                      |
| Refuses another run's directory       | yes, `run.json` (exit 2)    | `run --hillclimb` only: a graded slot without its events (exit 1)                 | no                                                      |
| `summary.json`                        | rewritten at each run's end | written once, if absent                                                           | written each time                                       |
| Declares `metrics` (headline first)   | yes, the eval's order       | yes: `run` `valid`, `assess`/`titles` `pass`                                      | no                                                      |
| Exit codes                            | 0, 1, 2, 3 (below)          | 0 or 1; clap usage errors 2                                                       | 0; 1 rows exist without `--force` or bad input; 2 usage |

## The `results.jsonl` row

| Field                             | Go (`backend/evals/runner/rows.go:47`)                                                                     | Rust (`crates/eval/src/hillclimb.rs:100`, wire form `RowRepr` :155)                                                          |
| --------------------------------- | ---------------------------------------------------------------------------------------------------------- | ---------------------------------------------------------------------------------------------------------------------------- |
| `prompt_id`                       | case id                                                                                                    | case id (`run`: `<domain>.<seed>.<naming>.<size>.<tables>.<shape>`)                                                          |
| `rep`                             | int from 0                                                                                                 | u32 from 1                                                                                                                   |
| `prompt`, `tags`                  | the case's; `tags[0]` is the stratum                                                                       | input as sent; `run` [domain, naming, size, tables, shape], `assess` [stratum, gold, ontology], `titles` [stratum, language] |
| `grade`                           | `{metric: n}`, held to the declared metrics                                                                | `{metric: n}`, finite; absent on a failed row                                                                                |
| `explanation`                     | per metric, optional                                                                                       | same                                                                                                                         |
| `status`                          | `ok` or `truncated`                                                                                        | absent, or `error`                                                                                                           |
| `model`                           | the binding's model name                                                                                   | `run`: the `turn_started` event's, else `HOSTED.draft`; `assess`/`titles`: the requested spec                                |
| `usage`                           | `input_tokens`, `output_tokens`, `cache_read_input_tokens`, `cache_creation_input_tokens`, every attempt's | same names                                                                                                                   |
| `latency_s`                       | sum of each successful call's last attempt; a call that failed for good adds none                          | wall seconds                                                                                                                 |
| `retries`                         | counted (below)                                                                                            | always 0                                                                                                                     |
| `calls`, `cost_usd`, `billed_usd` | yes                                                                                                        | none: `meta.engine_usd`                                                                                                      |
| `tool_calls`                      | none                                                                                                       | `run`                                                                                                                        |
| `error`, `failure_class`          | `error` always null                                                                                        | failed rows only                                                                                                             |
| `meta`                            | `{eval, model_source: "binding"}`                                                                          | `model_source`, `engine_usd`, `status` (the engine's own state), …                                                           |

Traps when lining these up with the schema:

- Count rows that have a `grade`, not lines: Rust and adapter files hold failures; Go's don't. loop.md's "n × R rows" check (line 149) is graded rows plus open errors.
- Don't mix rep numbering in one variant directory. Variants pair by `prompt_id`.
- Copy `summary.json` `metrics` (Go, and Rust `run --hillclimb`, `assess`, `titles`) into `_state.json` `metrics`. Without them the lite report infers metrics from the rows (`inferMetrics`): first-seen key order (Rust writes them headline-first, `Results::order_grades`), any key with an explanation as judge kind (Go graders and Rust `assess`/`titles` explain code metrics), a float that is all 0 or 1 as binary. The headline is then not reliably `valid` or `pass`.
- Rust `meta.status` is not the report's `status`: `assess` writes `assessed`, `invalid`, `failed`; `titles` `titled`, `no_title`, `invalid`, `failed`; `run` the engine's own state.
- Rust rows have no `cost_usd`: price `usage` from `contract/ontology_agent/catalog.json`, or sum `meta.engine_usd`. Never write $0 for "not measured".

## summary.json, traces, errors.jsonl, progress.txt

- **summary.json.** Go (`Summary`, `rows.go:160`): the `Identity` (eval, harness_sha, cases_sha, role, provider, model), description, target, model_source, reps, metrics, counts{cases, planned, before, ok, truncated, errors, not_run}, spend{billed_usd, cost_usd, max_usd}, stopped (`max_usd` or `interrupted`, absent otherwise), tape, replay, started_at, finished_at. `spend` includes earlier runs of the directory, results' and errors' rows alike; `counts` are this run's (an interrupted case is `not_run`, not `errors`). Rust (`hillclimb.rs:589`): description, target, model, suspicious, metrics. Adapters: description, the adapter's own keys (`model`, `suspicious` where it sets them), adapter{name, sources, skipped, gaps}, generated_at.
- **run.json** (Go only): the `Identity` (`rows.go:150`), written by the first run into an empty directory and checked on every resume (below).
- **traces/`<prompt_id>`\_rep`<k>`.json**, a list of turns. Go (`runner/trace.go`): `{role, content, name, thinking, call}`. The first turn of each call carries `call` (canonical request, chunks, error, attempts, seconds). It ends with `eval_output` (what Run read) or `harness_error`, and is written for failed cases too (not for an interrupted one). Rust: `{role, content, name}`; `assess`/`titles` write system, user, assistant (the outcome JSON).
- **errors.jsonl.** Go `ErrorRow` (`rows.go:102`): prompt_id, rep, failure_class (`timeout`, `model_error`, `not_recorded`, `run_error`, `grade_error`, `panic`, `interrupted`), error, model, usage, latency_s, retries, calls, cost_usd, billed_usd. `interrupted` is written only for a case in flight at SIGINT/SIGTERM that used tokens: it keeps that spend (a resume counts it toward `--max-usd` and `cost_usd`) but is no failure, not in `counts.errors`, and the slot runs again. Filter it out when counting errors. Rust `ErrorLine` (`hillclimb.rs:246`): prompt_id, rep, failure_class (`agent_failed`, `agent_start_failed`, `not_recorded`, `over_budget`, `model_call_failed`), error, retries, model, usage, latency_s. It is history: a resume that later scores the slot doesn't prune it, so the report's error badge can count failures since fixed.
- **progress.txt** (Go only): `[<eval>] k/N done (a ok, b truncated, c failed), Ns elapsed, ~Ns left, $X billed`, on stderr every `--progress` (30 s) and at the end; N is this run's slots. Rust prints a JSON report at the end (`assess`/`titles`: per rep graded, failed, skipped, unstarted; spent_usd; means).

## Resume

- **Go:** run the same command. A slot is done when results.jsonl has a readable row for it (`readPrior`, `rows.go:239`). Error slots and a torn last line run again; the torn line is sealed first. On SIGINT or SIGTERM, cases in flight write no results row and no trace, only an `interrupted` errors row when they spent.
- **Go identity check** (`claim`, `rows.go:273`), before any call: once either file holds a readable row, `run.json` must name the same eval, harness_sha, cases_sha, role, provider and model, else exit 2 naming each field that differs ("use a new --out"). Rows with no `run.json`, or a `run.json` that doesn't parse, are refused the same way.
  - Not in the identity: `--reps`, `--only`, `--concurrency`, `--timeout`, `--max-usd`, `--tape`/`--replay`, and the production prompts and parsers (the lever: harness_sha leaves them out). A prompt change into the same directory resumes and mixes rows: one directory per variant still. A higher `--reps` adds reps to a directory.
- **Rust:** `Results::open` skips and counts unreadable lines. `append` writes one graded row per slot (`AlreadyGraded`); a failed slot runs again. `run --hillclimb` rescores a graded run from `run-<n>/events.ndjson` instead of rerunning the agent, and refuses the whole run first (`RunError::NoEvents`, exit 1, before any turn) when a graded slot's events file is missing (an `--out` other than the rows'). `rescore` replaces one fixture's rows atomically. No identity check: one directory per variant.
- Pass `--expect-harness` on Go resumes too.

## Retries, ceilings, served model

- **Go retries** (`runner/recorder.go`): only a retryable `*llm.Error` (rate limited, unavailable), after `Base·2ⁿ` capped at `Max`, times a jitter in [0.5, 1.5). `DefaultBackoff` is 1 s doubling to 60 s, 5 attempts, never past the case's deadline. `retries` counts them; `usage` and cost include failed attempts, `latency_s` doesn't.
- A case that passed after a retry is scored normally. build.md's "a case that passed only on retry scores as a fail" is not implemented: filter on `retries > 0` if you want it.
- `--timeout` (5 m) bounds each (case, rep), else a `timeout` error. Each call attempt is bounded at 2 min (`models.Config.CallTimeout`'s default; no flag).
- **Settle:** past its ceiling, or on interrupt, a case gets 2 s more (`settle`, `runner.go:359`) to end its calls so their usage counts; after that its row is written without what they still report.
- A call that failed for good fails the case whatever Run returned (`runner.go:421`), so `llm.CallTool` folding a refusal into text can't turn into a zero. Every later call of that case fails at once with `errAfterFailure` (`recorder.go:105`), unsent and unbilled; it wraps no `*llm.Error`, so `CallTool` doesn't retry it. A call stopped at its output bound makes the row `truncated`.
- **Rust:** the writers don't retry (`retries: 0`).
- **Served model, Go:** always the binding's (`ModelSource = "binding"`, `rows.go:42`). `llm.Model` streams carry no served id, so a provider-side alias swap can't be seen. Name the model with `--model` when it matters.
- **Served model, Rust:** always the requested model, `meta.model_source: "request"`. `run` takes `turn_started`'s model, else `HOSTED.draft`, but that event echoes the model the request named, not one that answered: no event names a served model. `assess`/`titles` record the requested spec, with `meta.model_id`, the id the store is keyed by.

## Spend guard

- **Go `--max-usd`** is required unless `--replay`. `next()` (`runner.go:286`) checks it before each case starts, against this directory's billed spend, earlier runs' results and errors (`interrupted` ones too) included. Billed is live calls priced from `ai.VendoredCatalog` (`llm.Pricer`, micro-USD rounded up). Tape hits bill 0 but count in `cost_usd`.
- Cases in flight finish, so a run can pass the cap by up to `--concurrency` cases. It then stops with `stopped: "max_usd"` and exit 3.
- **Rust `assess`/`titles` `--record --max-usd`** (clap: each requires the other): an `llm::Meter`. No case starts once it's spent (counted `unstarted`), and `Metered` checks before each call, so a call can overshoot. A refused call is an `over_budget` row.
- A Rust run that stopped at the cap with cases unstarted exits 0 if no row failed: read `unstarted`.

## Harness hash (Go only)

- `HarnessSHA` (`runner.go:101`) is a sha256 over the sorted `(source/path, sha256)` lines of `evals`, `runner`, `tape` and `models` (`*.go`, tests included), the eval's `Sources` (`//go:embed *.go testdata`) and the cases bytes (`--cases` when given). It is stored as `harness_sha`, with `cases_sha` beside it.
- With `--expect-harness SHA`, a mismatch exits 2 before any call or row.
- **Not covered:** `cmd/foundry-evals`, `agent/eval_hooks.go`, the production prompts and parsers the eval imports (the climb's target, on purpose), catalog prices, `go.mod`/`go.sum` and the toolchain. A grader edit changes the hash; a prompt edit doesn't.
- **Rust has none.** Put the engine commit and `git status --short` in `summary.json` `description` yourself.

## Exit codes

- **Go** (`cmd/foundry-evals/main.go:33`):
  - 0: every slot scored.
  - 1: some not scored (errors.jsonl), interrupted, or a write failed mid-run. Rerun to resume.
  - 2: refused, nothing called (flags, unknown eval, no key, bad cases, unknown `--only` id, hash mismatch, an `--out` whose `run.json` names another run or holds rows without one).
  - 3: stopped at `--max-usd`.
- **Rust `assess`/`titles`:** 1 if any row failed, or the run was refused (no rep store in replay, unknown `--only`); else 0.

## Tapes

|             | Go `--tape FILE` (`backend/evals/tape/tape.go`)                                                                               | Engine redb (`crates/llm/src/cache.rs`)                                                                                                     |
| ----------- | ----------------------------------------------------------------------------------------------------------------------------- | ------------------------------------------------------------------------------------------------------------------------------------------- |
| Format      | JSONL `{v: 1, key, model, rep, n, request, chunks}`, one locked write a line                                                  | redb; `assess`/`titles` keep one store per rep, `tapes/<eval>/rep-<k>.redb`                                                                 |
| Key         | sha256 of canonical `{model, rep, n, request}`: model is `provider/model/role`, n the request's occurrence in the (case, rep) | JSON calls: sha256 of `{"model": id, "call": call}`; streamed turns: sha256 of the request body                                             |
| Record      | answers from the tape first, live on a miss, appends only whole successful calls                                              | `Cached(Metered(model))`                                                                                                                    |
| Replay miss | `*tape.NotRecorded`, a `not_recorded` error, never a live call                                                                | streamed: `messages::Error::NotRecorded`; JSON: a model that answers `LlmError::Cache`, `not_recorded`. A missing rep store refuses the run |

- Go: a case's calls must be sequential for replay to find them. A rep the tape never recorded (`--reps 3` over a 1-rep tape) is `not_recorded`. Any change to the request (prompt, tools, schema, max output, model, role) stales every key. A torn line is skipped and counted in `Tape.Skipped()`, which the CLI doesn't print.
- Engine: a store answers a repeated identical call with its first reply, hence a store per rep.

## Write a new `foundry-evals` eval

1. Add `backend/evals/<name>/<name>.go`: `//go:embed *.go testdata` sources, `//go:embed testdata/cases.json`, and `var Eval = evals.Define(evals.Spec[In, Gold, Out]{Name, Description, Target, Role, Metrics, Cases, Sources, Run, Grade})`. Put the headline metric first. `Define` panics on a bad spec.
2. Add `testdata/cases.json`: a strict array of `{id, prompt, tags, input, gold}`. Ids match `^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$` and are unique whatever their case; `tags[0]` is the stratum. Data is invented; aim for 40 or more.
3. **Run** calls the production prompt builders and parsers through `b.Model` (`evals.Collect`), one call after another. It returns an error only for a harness failure; what production refuses goes in `Out`. **Grade** is pure: only declared metrics, Binary 0 or 1, no NaN, else `grade_error`.
4. Register it in `backend/cmd/foundry-evals/<name>.go`: `func init() { register(<name>.Eval) }`. Edit no other shared file. Unexported production code goes through a hook file like `agent/eval_hooks.go`; that package is shared with hosted, so get the owner's sign-off.
5. Tests, as `titles` has them (`founderrouting` has all but `ExampleGrade`): `TestCases` (loads, strata counts), a grade table on hand-made outputs (adversarial and malformed included), `ExampleGrade`, the request equal to production's, end to end through `evaltest.Run(t, Eval, evaltest.Script(…))` with `evaltest.Tool`/`Text`, a failed call as a harness error, resume and tape replay.
6. On the box: `cd backend && gofmt -l evals cmd/foundry-evals && go vet ./evals/... ./cmd/foundry-evals/... && golangci-lint run ./evals/<name>/... && go test -race -cover ./evals/<name>/ ./cmd/foundry-evals/`. Then check `go run ./cmd/foundry-evals list` shows it.

## Write a new `agent-eval` subcommand (copy `assess`/`titles`)

1. Add `crates/eval/src/<name>.rs` with `pub mod <name>;` in `lib.rs`, `CASES` (`fixtures/<name>/cases.json`) and `TAPES` (`tapes/<name>`).
2. Call the engine's own function (as `engine::assess`), with the model built the way the server builds it.
3. Reuse `eval::assess::{Mode, Source, class, Error, Report, Tally}`, as `titles` does. Replay is the default; `--record` requires `--max-usd`.
4. **Rows:** a `pub const METRICS` (headline first, binary), `hillclimb::Results::open(out)`, `Summary { metrics: Metric::declare(METRICS), .. }.write_if_absent`, skip `is_graded` slots, `append` each row as it ends, then `write_trace`. Test that every grade key is declared and `METRICS[0]` is binary (`every_grade_key_is_declared_and_the_headline_is_binary`). An answer the engine can't read is graded 0; a failed call is `Outcome::Failed` with a class.
5. Add `Command::<Name>` and its dispatch in `bin/agent-eval.rs`, plus a usage line in its module doc. Print the report, and return `Err` if any row failed.
6. Tests: parse refusals, hand-made grades, a scripted model recorded under `Cached`+`Metered` then replayed at $0, `not_recorded`, resume, `--only`, doctests. On the box: `cargo test -j 2 -p eval --lib <name>`, then `--doc`, `cargo clippy -j 2 -p eval --all-targets -- -D warnings` and `cargo fmt --all -- --check`.

## Adapters must

- Write through `lib.mjs` `writeVariant`: results.jsonl, errors.jsonl, summary.json, traces, in the Rust shape.
- Make a harness error a row with `status: "error"`, `error` and `failure_class`, no grade, also in errors.jsonl. Never a 0. Pending and not-run work is the same.
- Cap nothing silently. Print each thing left out to stderr as `skipped: …` and list it in `summary.adapter.skipped`; name missing fields in `summary.adapter.gaps`.
- Use path-safe ids (`[A-Za-z0-9_.-]`), the original in `meta.original_id`, unique (id, rep) pairs and finite grades.
- Refuse to replace rows without `--force`. Only parse: $0.
- Test: `node --test '.claude/skills/foundry-hillclimb/scripts/adapters/*.test.mjs'`. Node 24 needs the glob.
