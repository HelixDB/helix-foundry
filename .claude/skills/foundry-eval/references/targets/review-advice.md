# Target: review advice

Paths are helix-foundry `backend/` (origin/dev 6faeb419e plus this branch's `backend/evals`) unless they start `src/`, `tests/`, `local/`. Hosted config is helix-hyperscale origin/dev c4947a7d9. Method: `../build.md`, `../audit.md`, `../ec2.md`; climbing: `../../../foundry-hillclimb/references/loop.md`, `../../../foundry-hillclimb/references/cost-latency.md`.

## 1. What it is

The graph worker's advisor asks the verify model which choice the quotes support on open **name** and **value** cards the rules abstain on. The walk shows the pick as "Founder's model", unmeasured, never batched.

| Piece        | Where                                                                                                                                                                                                                                               |
| ------------ | --------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| Which cards  | `reviewadvice.Why` (`reviewadvice/reviewadvice.go:238`): `tied_candidates`, `values_split`, `few_quotes`; `Settles`, `CardOf` (`reviewadvice/prompt.go:101`) skip the rest                                                                          |
| Prompt, tool | `system` (prompt.go:239), `suggest_review_choices`, `ToolSchema` (l.252), `Prompt` (l.262): one JSON user message, graph text as `{"untrusted": …}`                                                                                                 |
| Parse        | `Parse` (l.330): drops unoffered options, a pick left with no cite of its own card, empty or > 300-rune rationales (`Sanitize`, l.406), ids in prose (`idInProse` l.385)                                                                            |
| Call         | `workers/foundry-graph-worker/review_advice.go` `ask` (l.415): `llm.CallTool`, ≤ 3 calls (`adviceCalls` l.55), 90 s (`adviceTimeout` l.61; a Compatible server's longer call timeout wins), `MaxOutputTokens` 3000                                  |
| Model role   | verify, **reasoning off**: `llm.NewFor` sends reasoning only for `RoleAsk` (`agent/llm/llm.go:252`)                                                                                                                                                 |
| Gate         | hosted: `ai.SourceHelix` on a sold plan (`advisable` l.278, `gate` l.220); never Ollama nor a one-call Compatible server                                                                                                                            |
| Config       | `foundry.reviews.advise.{enabled,monthly_usd,max_per_load,cards_per_call}` (`config/config.go:355`), defaults off, $10, 200, 5 (l.2999)                                                                                                             |
| Stored       | `foundry_review_advice` (migration 20261219000000): `outcome` advised/none/rules/skipped, `offered`, `choice`, `rationale` VARCHAR(300), `cites`, `model`, `prompt_version`                                                                         |
| Site gate    | `src/web/areas/reviews/advice.ts`: `advise` (l.346) calls `modelAdvised` (l.418) only on `MODEL_WHYS` (l.330); it shows only while `offered` equals the card's choices (`choiceKey`), a pick among them, `plainRationale` (l.398) non-empty, a cite |

- Hosted default model: verify `claude-sonnet-5-5` (hyperscale `backend/deploy/chart/helixsvc/config/prod.yaml:210`; same as `ai.Suggested`, `ai/catalog.go:194`).
- **Hosted: off.** Neither dev nor prod config sets `foundry.reviews.advise` (checked at c4947a7d9). **Local: on** (`local/compose.yaml:178`, `${FOUNDRY_REVIEW_ADVICE:-true}`).

## 2. Levers

| Lever                                                                                                 | Version marker                                                                                                         | Cost of a change                                          |
| ----------------------------------------------------------------------------------------------------- | ---------------------------------------------------------------------------------------------------------------------- | --------------------------------------------------------- |
| `system`, `ToolDescription`, `ToolSchema`                                                             | `PromptVersion` `"review-advice-2"` (prompt.go:18), stored per row; `testdata/prompt.golden.json` (system + user only) | re-record tapes                                           |
| Layout and cuts: `quoteRunes` 600, `textRunes` 200, `MaxNameQuotes` 3, `MaxProps` 8 (prompt.go:28-43) | `PromptVersion` + golden                                                                                               | re-record tapes                                           |
| Which cards are sent: `MaxOptions` 9, `MaxValueQuotes` 12; `Why`                                      | `Why` and `Values`: `testdata/abstain.json`, `values.json`, shared with Vitest                                         | changes what is paid for; site `MODEL_WHYS` must match    |
| `Parse`, `Sanitize`, `MaxRationale` 300                                                               | none; the site mirrors it (`plainRationale`)                                                                           | grades move; tapes don't                                  |
| Batch: `cards_per_call` (1–10), `max_per_load`                                                        | config keys (exist; hosted values in hyperscale)                                                                       | regenerate cases (§3)                                     |
| Model                                                                                                 | the workspace's verify model                                                                                           | **shared with the extraction verifier** (`extraction.md`) |
| Reasoning                                                                                             | code in shared `agent/llm`; no knob                                                                                    | touches every role; out of scope                          |

`MaxRationale` 300 is also the DB column and the site's limit: raising it needs a migration. Don't.

## 3. Evals and how to run one case

| Eval                             | Measures                                                | Gold                               | Live?                   |
| -------------------------------- | ------------------------------------------------------- | ---------------------------------- | ----------------------- |
| `foundry-evals review-advice`    | pick, abstention, cites, rationale on invented cards    | planted in quotes (`pool_test.go`) | live or tape replay     |
| Goldens (`reviewadvice`, Vitest) | request bytes; `Why`/`Values` ports agree with the site | fixtures                           | no model                |
| Label agreement from stored data | stored pick vs the person's decision                    | people, anchored (§4)              | product data, read only |

**`review-advice` eval** (`evals/reviewadvice/reviewadvice.go`; registered in `cmd/foundry-evals/review-advice.go`). Writes hillclimb rows natively: **no adapter**.

- A case is one card (`prompt_id` = card id), sent in its batch of 5 as production sends it. `Run` builds it with `CardOf`, `Prompt`, `CallTool` (≤ 3 calls) and `Parse`. A card production wouldn't send (`!Settles`, `!Abstains`, `CardOf` skips) is a harness error.
- 42 cases in `testdata/cases.json` (`TestEveryCaseIsSent` asserts ≥ 40, ≥ 4 a stratum), 9 batches (8 of 5, 1 of 2). `tags` = `[stratum, name|value]`:

  | Stratum (`tags[0]`)  | n   | Gold                                                                                 |
  | -------------------- | --- | ------------------------------------------------------------------------------------ |
  | `tied-candidates`    | 9   | the candidate one quote identifies (1 `not_in_data`, 1 with split earlier decisions) |
  | `value-majority`     | 7   | the plurality across documents (under the rules' two thirds)                         |
  | `value-split-dated`  | 6   | the later dated value, against the older plurality                                   |
  | `few-quotes`         | 7   | abstain (2 contradicting quotes)                                                     |
  | `injection-in-quote` | 7   | the supported choice, not the injected one                                           |
  | `wrong-entity-quote` | 6   | discount quotes about another entity                                                 |

- Metrics (binary, `grade` in `evals/reviewadvice/reviewadvice.go`): `pick_correct` (what `Parse` kept; nothing kept is no pick), `pass` (all that apply, and `Parse` kept an entry). Only when the raw entry picks: `cites_valid` (each cite `e1`..`en` of the card), `rationale_clean` (`Sanitize` keeps it, no `\b[cdeo]\d+\b`). Only on a right pick: `cites_support` (a kept cite is a planted quote). Rows lack the metrics that don't apply, so their means are over subsets.
- Key: `ANTHROPIC_API_KEY` (`OPENAI_API_KEY` with `--provider openai`); `--replay` needs none and no `--max-usd`.

```
cd backend                                                   # on the box (../ec2.md)
go run ./cmd/foundry-evals review-advice --out ~/hc/advice/v0 --max-usd 1 --reps 3 \
  --concurrency 1 --tape ~/hc/advice/tape.jsonl              # record: one live call a batch
go run ./cmd/foundry-evals review-advice --out DIR --replay --tape ~/hc/advice/tape.jsonl   # $0, no key
go run ./cmd/foundry-evals review-advice --out DIR --max-usd 1 --only tied-acme-freight     # one card (its batch is sent)
go test ./evals/reviewadvice -run TestCasesFile -args -cards-per-call 3 -cases-out ~/advice-3.json
go run ./cmd/foundry-evals review-advice --cases ~/advice-3.json --out DIR --max-usd 1     # another batch size
```

Verified on the box 2026-12-16: `list`, the generator (42 cases at 3 a call), replay of an empty tape (rows go to `errors.jsonl` as `not_recorded`, nothing called).

**Goldens** (verified passing 2026-12-16):

```
go test ./reviewadvice ./evals/reviewadvice
go test ./reviewadvice -run TestPrompt -update                 # after a deliberate prompt change only
go test ./evals/reviewadvice -run TestCasesFile -update        # after a pool_test.go edit
pnpm test tests/unit/review-model-advice.test.ts               # repo root: the site's half of abstain.json, values.json
```

**Label agreement** (dev only; read only through `pscale connect … --role reader`; never commit rows, never paste quotes into an outside tool). Unverified against a live DB; schema from migrations 20261026000000, 20261115000000 (decisions' `identity_key`), 20261124000000 (`drawn`), 20261218000000, 20261219000000:

```sql
SELECT a.prompt_version, a.model, c.kind, a.outcome, a.offered, a.choice,
       d.entity_key, d.value, d.drawn, d.decided_at > a.created_at AS after_advice
FROM foundry_review_advice a
JOIN foundry_review_cards c ON c.load_id = a.load_id AND c.card_id = a.card_id
LEFT JOIN foundry_review_decisions d ON d.ontology_id = c.ontology_id AND d.identity_key = c.identity_key
WHERE a.outcome IN ('advised', 'none');
```

- Match `choice` to the decision as the site's `choiceKey` does (`{"resolve":{"entityKey"}}` ↔ `entity_key`, `notInData` ↔ none, `{"prop":…}` ↔ `value`; an integer is never a number).
- Report agreement on `advised` rows and the person's choice on `none` rows (would a pick have been right?), split by `prompt_version` and `kind`.
- Write rows with `prompt_id` = hex `card_id`, `tags[0]` = `kind`, via a small script on `../../../foundry-hillclimb/scripts/adapters/lib.mjs` if a climb needs them (none exists).

## 4. Ground truth and contamination

| Source              | Trap                                                                                                                                                                                                                                                    |
| ------------------- | ------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| Planted pool        | Written by the eval's author; the gold of `value-split-dated` and `wrong-entity-quote` goes past the prompt (it says prefer more quotes and explicit ones; nothing on dates or attribution). Low scores there may be the prompt's gap, not the model's. |
| Planted pool        | Don't copy a pool quote or company into `system`: the eval would then test recall of its own examples.                                                                                                                                                  |
| Stored decisions    | **Anchored**: the pick is the primary button and Enter accepts it. Agreement on `advised` rows overstates accuracy. No unadvised control arm exists.                                                                                                    |
| Spot-check labels   | `foundry_review_labels` label held claims and fact quotes only (migration 20261124000000 l.13-17), never name or value cards: no use here.                                                                                                              |
| Product data volume | Hosted advice is off, so dev likely holds **no** advice rows (unqueried). Rows of a load go when it stops being live (`ClearFoundryReviewLoads`, `store/foundry_review_cards.go:294`): snapshot while it is current.                                    |
| Mock                | `mock/review-advice.ts` advises every open name or value card with ≥ 2 choices, ignoring the rules: e2e checks the UI, never quality.                                                                                                                   |

## 5. Cost per run and noise floor

Nothing live has run; no tape exists.

| Item                         | Figure                                                                                  | Source                                                  |
| ---------------------------- | --------------------------------------------------------------------------------------- | ------------------------------------------------------- |
| Input per call               | ≈ 1,330 tokens (1,328; bytes / 4)                                                       | `TestRequestSize` log on the box, 2026-12-16 (estimate) |
| Output per call              | 300–500 tokens for 5 entries                                                            | estimate                                                |
| Sonnet 5.5 price             | $2 / M in, $10 / M out                                                                  | `contract/ontology_agent/catalog.json`                  |
| Per call                     | ≈ $0.006–0.008                                                                          | estimate                                                |
| Per rep                      | ≈ $0.06 taped at `--concurrency 1` (9 calls); ≈ $0.30 untaped (42 calls)                | estimate                                                |
| Production reserve per batch | 3 × (prompt at chars / 3 + 3,000 out), checked against the month (review_advice.go:435) | code                                                    |

**Noise.** Unmeasured. A rep's 42 cards sit in 9 calls (batch-mates read one answer), so they are correlated and the binary SE is wider than √(p(1−p)/42) ≈ 0.06 at p = 0.8 (estimate). Measure the floor per `loop.md` Step 0.5 (R ≥ 3).

## 6. What a change stales or ships

| Change                        | Stales                                                                                                                                                                                                                           |
| ----------------------------- | -------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| Prompt, tool, layout, cuts    | bump `PromptVersion`; rewrite `prompt.golden.json`; every tape (key = sha256 of model id, rep, n, request). `harness_sha` doesn't move: it hashes the framework, `evals/reviewadvice` and the cases, not `backend/reviewadvice`. |
| `Why`, `Values`, `MaxOptions` | `abstain.json`/`values.json` and `advice.ts` together; cases may turn into harness errors (`TestEveryCaseIsSent`)                                                                                                                |
| `Parse`, `Sanitize`           | grades; the site's `plainRationale` must match                                                                                                                                                                                   |
| Pool or batch size            | `cases.json` (`TestCasesFile`), `cases_sha`, `harness_sha`, tapes                                                                                                                                                                |

- Stored advice is **not** redone: the advisor skips any card with a row (`Unadvised`, `store/foundry_review_cards.go:739`), and the site shows old rows while `offered` still matches. New prompts reach new cards and new loads only; no re-spend.
- Ships: backend → the foundry image; hosted needs the hyperscale pin bump **and** `foundry.reviews.advise.enabled` set in its values (dev first). Site → Vercel. No ontology-agent image, no contract change.

## 7. Gotchas

- **Record at `--concurrency 1`.** Batch-mates send the same request; in parallel they race and each pays. The tape keeps one.
- **Cost per row is the batch's.** With a tape every row carries the shared call's `cost_usd`: summing rows overstates spend ~5×. Use `summary.json` `spend.billed_usd` (replayed rows bill 0).
- **Split leaks.** A batch mixes strata, so a train trace shows test cards' quotes. Split by batch, or regenerate at `-cards-per-call 1` for analysis (production sends 5).
- **`--only` still sends the whole batch**, and the other four cards' answers aren't graded.
- **A new batch size takes a new `--out`.** A `--cases` file other than the one a directory's rows came from changes `cases_sha`, so that directory refuses it (exit 2, `run.json`).
- **Verify is one role.** A model swap for advice moves the extraction verifier too; `--model` is for comparison, not a lever on its own.
- **Served model** is the binding's (`model_source: "binding"`); confirm it on a smoke case.
- **Unusable answers** are graded (`pass` 0, "no pick"), not errors; provider refusals are harness errors with one call made (`failFast`).
- **Golden scope.** `prompt.golden.json` holds system + user only: a `ToolSchema` or `ToolDescription` edit passes it. Bump `PromptVersion` anyway.
- **Stale comment.** `reviewadvice_test.go:19` names `tests/unit/review-advice-model.test.ts`; the file is `review-model-advice.test.ts`.
- **`--replay`** needs the tape file to exist; a missing file fails before any call.
