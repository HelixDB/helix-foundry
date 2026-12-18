# Target: Decisions agents (swarm lenses, refuters, hunter, hunt drafts)

> **Local and unpushed.** This flow lives only on the `decisions-access` branches:
> helix-foundry `11d113e1f` (2026-12-16) and ontology `2562b693c` (2026-12-15), engine contract 4.41.0, under
> `$DECISIONS_TREES/{helix-foundry,ontology}` (the user's local checkouts; ask where; the runbook is
> `$DECISIONS_TREES/vr1-runbook.md`). **Hold this file back** (and `findings-eval.mjs`)
> if the branch hasn't shipped. That tree is **read only**: `cat`, `git -C <dir> show decisions-access:<path>`,
> `git archive`. Never checkout, build, commit or run tests in it. A recording job may be live there.

Paths: helix-foundry `decisions-access` unless marked engine. Method: `../build.md`, `../audit.md`, `../../../foundry-hillclimb/references/{loop,cost-latency}.md`.

## 1. What it is

A background program over an ontology's current load. Detectors, the H1 criteria pass (leads) and the verify gate
are pure code. The engine's Read items (measures, impact, sections) have no prompts. Five steps call a model (personal
research reuses the lenses); none can publish, drop or reorder a detector finding or a lead.

| Step                                                       | Entry (decisions-access)                                                                    | Role    | Hosted default by role | What it may do                                                    |
| ---------------------------------------------------------- | ------------------------------------------------------------------------------------------- | ------- | ---------------------- | ----------------------------------------------------------------- |
| Swarm lenses `risk`, `anomaly`, `opportunity`, `goal:<id>` | `backend/findings/swarm/agent.go:80` `RunSwarm`; system prompt `agentSystem` in `prompt.go` | ask     | claude-sonnet-5-5      | propose candidates; each passes the gate                          |
| Personal research                                          | `swarm/request.go:30` `RequestLenses` (risk, anomaly, opportunity on a person's request)    | ask     | same                   | same; $1 a run (`InvestigationRunCap`, `request.go:17`)           |
| Candidate refuter                                          | `swarm/refute.go:168` `RefuteCandidate`                                                     | verify  | claude-sonnet-5-5      | only reject: a code-verified refutation drops the candidate       |
| Lead refuter                                               | `swarm/refute.go:276` `RefuteLeads`                                                         | verify  | claude-sonnet-5-5      | only mark a lead challenged (×0.5)                                |
| Hunter (per hunt goal)                                     | `swarm/hunt.go:791` `RunHunter`                                                             | ask     | claude-sonnet-5-5      | propose ≤3 criteria variants a person confirms; publishes nothing |
| Hunt drafts (goal text → criteria)                         | `backend/api/hunt_draft.go:181` `draftPrompt`; binding `api/hunt.go:274`                    | extract | claude-haiku-5-5       | one tool call; a person confirms the hunt                         |

- Hosted defaults: helix-hyperscale origin/dev `backend/deploy/chart/helixsvc/config/prod.yaml:207-210`. Decisions is
  not hosted yet; the stack uses the same (`tests/stack/run.sh:99-105`, `FOUNDRY_STACK_MODELS=1`; draft claude-opus-5-5).
- **The gate** (`backend/findings/gate.go:58`, steps listed at l.46-57): Shape, Admissible, Replay, Quality, Claims,
  Text, Aimed, Refute, Assemble, Score. Models cite read handles and JSON pointers; code writes every number and sentence.
- Router (`swarm/router.go:18-20`): ≤6 agents, ≤3 goal lenses, ≤3 signals each. Worker binds ask and verify: `backend/workers/foundry-findings-worker/swarm_model.go:40,44`.

Limits (`swarm/loop.go:30-33`) and caps (`swarm/spend.go:15-25`, micro-USD):

| Part                          | Calls | Reads     | Wall   | MaxOut | Cap                             |
| ----------------------------- | ----- | --------- | ------ | ------ | ------------------------------- |
| Lens agent                    | 8     | 12        | 120 s  | 2048   | 300,000                         |
| Candidate refuter             | 6     | 8         | 90 s   | 1024   | 150,000                         |
| Hunter                        | 14    | 24        | 15 min | 2048   | 1,000,000                       |
| Lead refuter                  | 8     | 8         | 3 min  | 1024   | 250,000                         |
| Swarm run / hunt goal / draft |       | 150 a run |        |        | 2,000,000 / 1,250,000 / 100,000 |

Hunts may reserve 60% of the month (`HuntSharePercent`). Hunter opening context ≤72 KiB, about 24k tokens (`hunt.go:38`).

## 2. Levers

| Lever                                                                                    | Where                                                   | Version marker                                                            | Pinned by                                                                                                     |
| ---------------------------------------------------------------------------------------- | ------------------------------------------------------- | ------------------------------------------------------------------------- | ------------------------------------------------------------------------------------------------------------- |
| Lens prompt: `guide`, `goalMethod`, `requestMethod`, examples, `thresholdNames`, `focus` | `swarm/prompt.go`                                       | `PromptVersion = "swarm.v6"` (`prompt.go:16`), stamped on every candidate | `promptDigest` in `swarm/version_test.go`                                                                     |
| Read and search tool descriptions and schemas                                            | `swarm/tools.go:122,136`; `lensTools` `agent.go:282`    | swarm.v6                                                                  | same digest (every lens and request lens)                                                                     |
| Refuter guides `refuterGuide`, `leadRefuterGuide`                                        | `swarm/refute.go`                                       | swarm.v6                                                                  | same digest                                                                                                   |
| Hunter guide and `variant` schema                                                        | `swarm/hunt.go:156`, `:210`                             | `HunterPromptVersion = "hunter.v8"` (`hunt.go:154`)                       | `hunterPromptDigest` (`hunterSystem()` = hunter guide + the lens `guide`, so a `guide` edit needs both bumps) |
| Hunter's tools (`notebook`, `hypothesize`, `done`; it also gets read and search tools)   | `huntTools`, `hunt.go:198`                              | hunter.v8 by its comment                                                  | **not in the hunter digest**: bump by hand (read/search edits still fail the swarm digest)                    |
| Draft prompt (grammar, types, value samples, quoted goal)                                | `api/hunt_draft.go:181`                                 | none                                                                      | the recording is keyed by sha256 of each `llm.Request`                                                        |
| Limits, caps, router, `MaxGoalsShown` 2, `MaxDoNotPropose` 50                            | `loop.go`, `spend.go`, `router.go`, `prompt.go:183,186` | none                                                                      | spend gates (`TestSoakStaysWithinTheCaps` …)                                                                  |
| Model per role                                                                           | env (`backend/cmd/findings-eval/provider/provider.go`)  | none                                                                      |                                                                                                               |

Prompt bump: change the constant, pin the new digest in `pinnedPrompts`. `TestThePromptVersionNamesTheseBytes`
fails until you do; `TestEveryPromptVersionHasItsOwnDigest` fails if two versions name the same bytes.

## 3. Evals and how to run one case

Model steps only reject or propose: a better model raises recall of agent findings and variants, never a deterministic row.

**CLI** `backend/cmd/findings-eval` (`main.go`): `gates|swarm|hunter|drafts|precision|record|replay|labels`.
Exit 0 all PASS or REPORTED, 1 a FAIL (or an error), 2 only PENDING (recording missing), 64 a bad command line.
`record`, `replay` and `labels` return their own codes.

| Command                                                                                           | Measures                                                                                                                                | Model                      | Cases                              |
| ------------------------------------------------------------------------------------------------- | --------------------------------------------------------------------------------------------------------------------------------------- | -------------------------- | ---------------------------------- |
| `gates [--no-go]`                                                                                 | every plan §14 gate over the recordings; `--no-go` skips the Go-test rows                                                               | none (drafts row replays)  | Acme P1-P16, VC V/X/T, 5k, goGates |
| `swarm [--fixture acme\|vc] [--recording f] --out f.json --trace t.jsonl [--validate --engine …]` | lens ends, verified findings, refuters, gate drops, cost per run ≤$2, injected text 0                                                   | ask + verify, live         | 1 recording                        |
| `swarm --scripted`                                                                                | harness self-test (no recording used)                                                                                                   | scripted                   | fixed scenarios                    |
| `hunter --fixture vc [--runs 3] [--scripted]`                                                     | V6 founder path, V7 synonym, X13 narrowing proposed; ≥50% of new subjects in intent; no-op baseline 0; ≤3 variants a run; ≤$1.25 × runs | ask, live                  | 3 planted variants                 |
| `drafts [--scripted\|--live]`                                                                     | recall ≥0.8, precision ≥0.9 (`drafts.go:31`)                                                                                            | extract; replay by default | 5 texts                            |
| `precision --findings f.json`                                                                     | precision@5 of verified findings by an LLM judge, judge agreement with 50 labels (`minLabels`, `precision.go:24`)                       | verify, live               | 5 findings + 50 labels             |
| `replay --recording f [--only text]`                                                              | each signal's gate verdict                                                                                                              | none                       | 1 recording                        |

Run it on an EC2 box (`../ec2.md`: the template has no Go, install 1.26.3 there), never the laptop or the decisions tree.
Copy, read only, into a directory of its own (`../ec2.md` §9). Never over the synced `~/work/helix-foundry`: the
untar mixes the two trees, and the next `--delete` sync wipes it.

```
git -C "$DECISIONS_TREES/helix-foundry" archive decisions-access \
  | ssh <box> 'mkdir -p ~/work/helix-foundry-decisions && tar -x -C ~/work/helix-foundry-decisions'
```

Then, from `~/work/helix-foundry-decisions/backend`:

```
# free
go run ./cmd/findings-eval swarm --scripted
go run ./cmd/findings-eval hunter --fixture vc --scripted
go run ./cmd/findings-eval drafts                      # replay; FAILs today as stale (section 6)
go run ./cmd/findings-eval gates --no-go           # without --no-go the Go-test rows need MySQL: HELIX_TEST_DSN, HELIX_TEST_ROOT_DSN (tests/stack/slots/score.sh:13-14)
go test ./findings/swarm -run 'TestThePromptVersionNamesTheseBytes|TestEveryPromptVersionHasItsOwnDigest'
# paid: only after the user's yes (../build.md Step 3); key file from request_secret
export FOUNDRY_AI_PROVIDER=anthropic FOUNDRY_AI_ASK_MODEL=claude-sonnet-5-5 FOUNDRY_AI_VERIFY_MODEL=claude-sonnet-5-5 \
       FOUNDRY_AI_EXTRACT_MODEL=claude-haiku-5-5 FOUNDRY_AI_API_KEY="$(cat <keyfile>)"
go run ./cmd/findings-eval swarm --recording findings/testdata/acme-model/anchor.json --out /tmp/f.json --trace /tmp/t.jsonl
go run ./cmd/findings-eval precision --findings /tmp/f.json
go run ./cmd/findings-eval hunter --fixture vc --runs 3
FINDINGS_EVAL_DRAFTS=live FINDINGS_EVAL_DRAFTS_FILE=testdata/drafts_heldout2.json go test ./api -run TestDraftScoring -v -count=1
```

- `HELIX_FOUNDRY__AI__DEFAULT__*` wins over `FOUNDRY_AI_*`; a role left out takes `FOUNDRY_AI_MODEL`, ask, verify (`provider.go`).
- `drafts --live` on `drafts.json` **rewrites** `findings/testdata/drafts/vc.json` in the box copy. A live run on a
  `FINDINGS_EVAL_DRAFTS_FILE` set writes nothing. A held-out set can't replay: the recording has no answers for it.
- `swarm --out` writes verified findings' words (for labels), `--trace` one JSON line per model call. End to end:
  `vr1-runbook.md` §§1-5 (recordings take hours to days; `final score` alone about 3 min, about $0.30).

**Adapter:** `../../../foundry-hillclimb/scripts/adapters/findings-eval.mjs` maps findings-eval's outputs into
hillclimb `results.jsonl` (its header says which inputs). Shared flags (`lib.mjs`): `--out DIR`, `--reps-from`,
`--force`. PENDING rows are not scored: the adapter treats them as harness errors, never a zero
([runner-contract.md](../runner-contract.md), Adapters must).

What a climb can move, by sub-target:

| Sub-target                | Best eval                                       | Metric                                                                                             |
| ------------------------- | ----------------------------------------------- | -------------------------------------------------------------------------------------------------- |
| Hunt drafts               | `TestDraftScoring` on held-out sets             | mean recall, precision, and `DRAFT-AVERAGE-MEANT` (texts that mean something)                      |
| Hunter                    | `hunter --runs N`                               | V6, V7, X13 proposed; % in intent; variants a run; $                                               |
| Swarm lenses and refuters | stack recording + `final score` (runbook §§3-5) | P8 decision with a verified flip; verified findings a run; drops by reason; $ per verified finding |
| Judge                     | `precision`                                     | judge vs labels; never climb on precision@5 itself (section 4)                                     |

## 4. Ground truth and contamination

| Source                                                                                                    | Where                                                                                                                        | Made by                                                                                                                                           |
| --------------------------------------------------------------------------------------------------------- | ---------------------------------------------------------------------------------------------------------------------------- | ------------------------------------------------------------------------------------------------------------------------------------------------- |
| Acme plants P1-P14, P16 with expected numbers (P15 is a history golden, `testdata/history/acme-p15.json`) | `local/acme/eval/{planted.json,anchor.sql,anchor+7d.sql,eval-v1.json,eval-v2.json,crm_accounts.csv}`                         | `scripts/sample-company.mjs --plant`                                                                                                              |
| VC fund: leads V*, non-leads X*, series T\*                                                               | `tests/findings/vc/planted.json`, `hunt.json`                                                                                | `scripts/vc-fund.mjs`                                                                                                                             |
| 5k fund                                                                                                   | `tests/findings/vc/5k/` (gitignored, pinned by `5k.sha256`)                                                                  | `node scripts/vc-fund.mjs --scale 5k`                                                                                                             |
| Draft intents and answer sets                                                                             | `tests/findings/vc/drafts.json` (5, the gate)                                                                                | hand                                                                                                                                              |
| Held-out drafts                                                                                           | `backend/api/testdata/drafts_heldout{,2,3,4}.json` + `*_intents.json` (4+10+10+10 = 34 texts)                                | "not used by any gate"; per their notes the drafter was changed for set 1-2 misses and set 3 was partly read; only set 4 is "never read per text" |
| Precision labels                                                                                          | `tests/findings/acme/labels.json` (50)                                                                                       | 6 from plants, the rest `rater` "second AI model"                                                                                                 |
| Engine gold (no model)                                                                                    | engine `crates/eval/fixtures/findings/{series,access}`, `cargo test -j 2 -p eval --test findings` / `--test findings_access` | computed from rows                                                                                                                                |

Traps:

- **Labels are mostly model-made.** The judge agrees 33/50 (66%) sentence, 28/50 (56%) card, and 1/10, 0/10 on
  leads. Precision@5 is not gold. Adding human labels: `labels --worklist <dir>`, then `labels --apply <csv>`.
- **Split for a draft climb** (recommended): tune on `drafts.json` + `drafts_heldout{,2}` (19, already seen by the
  drafter), hold `drafts_heldout{3,4}` (20) out; set 4 is the clean one. Split by file (no stratum tag). Never paste held-out texts into the prompt.
- **Hunter's dry run knows only the planted variants** (`cmd/findings-eval/hunter.go:55-57`): any other real
  variant gets no new subjects, so it scores 0. Real dry runs exist only in a stack.
- The recorded hunter row reads `vc.*.model.json` (`V6: not_proposed` today): a model's choice, reported as measured.
- The engine's `crates/eval` tapes (E2, E3 …) are extraction and Ask tapes, not Decisions'.

## 5. Cost per run and noise floor

| Run                                                                                              | Cost                                                                   | Time                              | Source                                                           |
| ------------------------------------------------------------------------------------------------ | ---------------------------------------------------------------------- | --------------------------------- | ---------------------------------------------------------------- |
| Offline swarm, no-AI Acme anchor (score.sh passes no `--recording`), Sonnet ask+verify, 4 lenses | $0.2556 ($0.0602-0.0685 a lens), 23 reads, 23 not recorded, 0 verified | minutes                           | `$DECISIONS_TREES/st-results/score-acme-model/swarm.txt` (12-16) |
| Drafts live, 5 texts, Haiku                                                                      | $0.0169, recall 0.93, precision 0.97                                   | minutes                           | `$DECISIONS_TREES/st-results/rec-drafts.log` (12-16)             |
| 34 held-out drafts, one rep                                                                      | about $0.11                                                            |                                   | estimate, scaled from the row above                              |
| `final score` (gates + swarm + precision)                                                        | about $0.30                                                            | about 3 min                       | `vr1-runbook.md` §5                                              |
| `acme-model` recording                                                                           | $0.317 over 14 runs, 8,373 Helix requests                              | 2.5 h                             | `$DECISIONS_TREES/st-results/day-d.txt`                          |
| Fund model snapshot                                                                              | $0.4-0.8 each (estimate)                                               | up to about 6 h (measured on x86) | `vr1-runbook.md` key points, §3                                  |
| Latest `gates` (12-16, arm64)                                                                    | 45 pass, 5 fail, 4 pending, 2 reported                                 |                                   | `$DECISIONS_TREES/st-results/score-acme-model/gates.txt`         |
| Hunter live, `--runs 3`                                                                          | not measured here; gate allows $1.25 × runs                            |                                   | `swarm.go` `hunterCommand`                                       |

Noise: no eval here has ever been run with reps. Before a climb, run the baseline at ≥3 reps (`loop.md` Step 0.5).

- Drafts: 5 gate texts, so one text moves the mean by up to 0.2. Score on the 20 held out (section 4).
- Hunter: 3 binary outcomes over `--runs` (default 3; stops early once V6, V7, X13 are all proposed, `hunter.go:188`), and a no-op baseline run each time; one run can't tell a better prompt from luck. Use reps.
- Swarm offline: 0 verified findings, so no metric to move (section 7). Stack recordings are one run each.

## 6. What a change stales or ships

| Change                                    | Stales                                                                                                 | Re-make                                                                                |
| ----------------------------------------- | ------------------------------------------------------------------------------------------------------ | -------------------------------------------------------------------------------------- |
| Lens, refuter or read-tool prompt         | swarm.vN digest; the 4 model recordings (`acme-model/`, `vc/{vc,vc+7d,vc+14d}.model.json`)             | bump, pin; `final acme-model`, `vc-model-{base,7d,14d}`                                |
| Hunter guide or `variant` schema          | hunter.vN digest; the VC model recordings (they run and confirm hunter variants)                       | as above                                                                               |
| Draft prompt, value lists, fixture        | `findings/testdata/drafts/vc.json` (`TestTheDraftRecordingIsOfTheCurrentPrompt` always runs and fails) | `final drafts <slot> <wt>` (minutes)                                                   |
| Gate, detectors, words, what a run stores | possibly all 9 stack recordings                                                                        | `vr1-runbook.md` §5 step 3: only those it touches                                      |
| Finding text, names                       | `findings/testdata/mock/*.json`                                                                        | `go test ./findings -run TestMockGolden -update` (`$DECISIONS_TREES/build-spec.md` §6) |

- **Recordings:** 9 stack recordings (`acme-noai`, `acme-model`, `vc-noai-{base,7d,14d}`, `vc-model-{base,7d,14d}`,
  `vc-5k`) plus drafts, from `tests/stack/slots/final <task> <slot> <wt>`, then `final pull`, then `final score`.
  Re-recording all takes about 3 days: the 5k fund needs 26k-34k Helix requests against **20,000 background requests a
  workspace a UTC day** (`backend/README.md:288`), so it waits for day rollover (`day-room` lines). Start after 00:00 UTC.
- A recording can't be resumed: a failed one is made again from scratch.
- Today: `drafts/vc.json` is from 12-01 and the draft inputs moved on 12-09, so the committed recording is stale; the
  12-16 live re-record ($0.0169) is in `$DECISIONS_TREES/st-results/keep-drafts/`, not committed.
- Shipping: each step needs its own approval (`$DECISIONS_TREES/build-spec.md` §6, end). Contract 4.41.0 here collides with other
  4.41.0 engine branches; helix-foundry origin/dev is at 4.40.0.

## 7. Gotchas

- **Never edit a threshold, seed, expectation, label or recording to pass.** Fix the code, re-record what it touches
  (`vr1-runbook.md` l.243).
- **amd64.** Go on arm64 fuses multiply-adds: `TestMockGolden` and three findings-worker tests fail on arm64, pass on
  amd64 (`vr1-runbook.md` l.131). CI is amd64 (`ubuntu-latest`). Check recordings with `go test ./findings/...
./cmd/findings-eval/...` on amd64. The dev-box template is arm64; an amd64 box was used once
  (`$DECISIONS_TREES/rf-results/box/setup.sh`); how it was launched isn't recorded: ask before making one. An arch-only diff is a code bug, never a recording edit.
- **Offline swarm is weak for climbing.** `worldOf` (`cmd/findings-eval/swarm.go:23`) answers only the recording's
  measure reads; anything the model writes itself answers `not_recorded` (`harness.go:86,119`). Last run: 23 of 23 reads
  not recorded, 0 verified, precision@5 FAIL "no verified findings". `--validate` checks reads against the engine's
  parser and answers none. Real lens quality needs a stack run.
- `swarm --recording` defaults to the no-AI `testdata/acme/anchor.json`; pass the `acme-model` one to match the model path.
- Prompts reach the model with untrusted strings wrapped `{"untrusted": …}`; the injected-text rows (X9, X14) must stay 0.
- Recording boxes hold the key in `/etc/decision-discovery/ai.env`: create it before `create`, never `ps aux` in a
  slot (`docker run` carries it in argv), terminate the box when done (runbook §7).
- Never set `FINDINGS_RECORD_DAY_BOUND` or `--runs` for a real recording (runbook §4).
