# Target: Founder (`backend/agent`)

`backend/…` is helix-foundry branch `eval-and-hillclimb-skills` (origin/dev 6faeb419e + the evals). Method: `../build.md`, `../audit.md`; climbing: `../../../foundry-hillclimb/references/loop.md`, `../../../foundry-hillclimb/references/cost-latency.md`. Box: `../ec2.md`. Rows: `../runner-contract.md`. Founder's data answers are Ask's: `ask.md`.

## 1. What it is

A person's private threads with a model over Foundry's own MCP tools. The foundry-agent-worker runs each turn as a tool loop; anything that changes the workspace is only prepared, as a card the person runs.

| Piece                 | Where                                                                                                                                                                                                        |
| --------------------- | ------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------ |
| System prompt         | `agent/prompt.go`: `PromptVersion` l.13, `systemPrompt` l.17, `granteePrompt` l.88, `botPrompt` l.96, `slackPrompt` l.112, `system(ws)` l.189 (appends the workspace id, so the prefix is shared and cached) |
| Opening message       | `messageText` l.241: `<page_context>{…}</page_context>` + the person's text                                                                                                                                  |
| Tool lists            | `agent/tools.go`: `Tools` l.29, `GranteeTools` l.139, `BotTools` l.160, `Operations` l.184 (what prepare may draw)                                                                                           |
| Tool text and schemas | `backend/integration/*.go` (`foundry.go`, `foundry_actions.go`, `foundry_dashboards.go`, …): the same tools the outside MCP serves                                                                           |
| Auto-run              | `agent/sink.go`: `autoRun` l.62 (only `create_dashboard`), `dashboardWord` l.67, `autoRuns` l.82 (site message turn, workspace reach, own workspace)                                                         |
| Loop caps             | `agent/loop.go`: `maxResultBytes` 16 KiB l.48, `maxCallsPerReply` 8 l.53, `maxAsksPerTurn` 3 l.56                                                                                                            |
| Turn budget           | `foundry.agent.*` (`config/config.go` `AssistantConfig` l.904, defaults l.2924): $0.50, 20 steps, 240 s, 30 messages an hour, $30 a month, `context_tokens` 100,000                                          |
| Model binding         | `agent/llm/llm.go` `New` l.210: the message's pick (`llm.Pick`, `pick.go:61`), else the workspace's ask model; output room `pick.go:43` 8,192 / 16,384 / 32,768 / 65,536 (no pick, Low, Medium, High)        |
| Model gate            | `agent/llm/check.go` `CheckTools` l.31: the tool check run when an AI setting is saved; a model that fails it can't run Founder                                                                              |
| Thread titler         | `agent/title.go`: consts l.27-51, `titleToolSchema` l.54, `TitlePrompt` l.60, `CleanTitle` l.88, `Titler.Write` binds `ai.RoleExtract` l.210, 15 s timeout l.35                                              |
| Eval hook             | `agent/eval_hooks.go` `EvalFirstRequest` l.48: a turn's first request as the worker builds it (evals only)                                                                                                   |

- **Role:** Founder has no role of its own: no pick binds the ask model (`llm.New`). The site offers more per message (`FoundryAi.agentModels`: the setting's models, the price table's rows for its kind, extras such as Helix's OpenAI beside Claude on the default only).
- **Hosted default:** `claude-sonnet-5-5` as the ask model (`ai.Suggested`, `ai/catalog.go:192`), no thinking on Claude with no pick (`llm.New`'s doc). Unverified here (hyperscale not read): that prod's `prod.yaml` names it (l.208), sets only `agent.enabled: true` (l.280-281, so the config defaults hold) and names no `ai.extra`.
- **Titler:** extract role (`ai.Suggested`'s Anthropic extract is `claude-haiku-5-5`, `catalog.go:193`; prod's `prod.yaml:209` unverified), charged to Founder's monthly budget (`title.go:243`).

## 2. Levers

| Lever                                         | Where                               | Version marker                                                                                                                                                                                                                                            |
| --------------------------------------------- | ----------------------------------- | --------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| System prompt text (all sections)             | `prompt.go`                         | `PromptVersion` `assistant-25`. A bump breaks 5 string asserts: `founder_test.go:277,321`, `grantee_test.go:131`, `surface_test.go:45`, `agent_test.go:1408`. `TestFounderIsToldHowItSounds` (`founder_test.go:320`) pins clauses the voice checks count. |
| Grantee, Slack, bot prompts                   | `prompt.go` l.88-170                | same marker                                                                                                                                                                                                                                               |
| Which tools a reach offers, which ops prepare | `tools.go`                          | none; `founder-routing` `TestCasesNameOfferedTools` fails if a gold names one no longer offered                                                                                                                                                           |
| Tool descriptions and schemas                 | `backend/integration`               | none. Shared with every outside MCP client: a Founder-only climb can't touch them freely (§7)                                                                                                                                                             |
| Auto-run rule                                 | `sink.go:62-85`                     | none; the prompt says it too ("You change nothing yourself, with one exception"), asserted at `founder_test.go:280`                                                                                                                                       |
| Loop caps                                     | `loop.go:42-60`                     | none                                                                                                                                                                                                                                                      |
| Turn budget, history size                     | `foundry.agent.*`                   | config keys shared with hosted: change on purpose                                                                                                                                                                                                         |
| Model and effort                              | per message pick; default ask model | none; tapes key on model id                                                                                                                                                                                                                               |
| Titler prompt, tool, `CleanTitle`             | `title.go`                          | none; `titles` `TestRequestMatchesProduction` fails until the eval's copies match                                                                                                                                                                         |

Cost levers and their gates: `../../../foundry-hillclimb/references/cost-latency.md`.

## 3. Evals

| Eval                                                          | Measures                                                                             | Gold                                                    | Writes rows              | Use it for                          |
| ------------------------------------------------------------- | ------------------------------------------------------------------------------------ | ------------------------------------------------------- | ------------------------ | ----------------------------------- |
| Voice (`agent/voice_eval_test.go`, tag `voiceeval`)           | Founder's last reply after canned tool steps: 11 code checks + Haiku tone judge      | per-scenario `good` text, `maxWords`, `forbid` regex    | adapter `voice-eval.mjs` | tone and length after a prompt edit |
| `founder-routing` (`evals/founderrouting`)                    | the first step of a new message: first tool, forbidden calls, markup before the call | allowed / forbidden choices per case                    | natively                 | tool routing, role handling         |
| `titles` (`evals/titles`)                                     | the thread titler                                                                    | language, keywords, forbidden (injection), `generic_ok` | natively                 | `title.go`                          |
| Workspace (branch `workflow-code-tools`, tag `workspaceeval`) | Founder's loop vs OpenCode on 30 sandboxed file tasks                                | each task's `check.py`                                  | no adapter               | loop and model choice for file work |

**Voice.** 12 scenarios (`load_not_ready` … `slack_load_not_ready`), `VOICE_EVAL_RUNS` each (15), 8 calls at once, judge `claude-haiku-5-5` (l.248, 3 tries). Env: `VOICE_EVAL_MODEL` (an Anthropic model id, default `claude-sonnet-5-5`, l.240), `VOICE_EVAL_ONLY` (one scenario), `VOICE_EVAL_OUT` (JSONL of `{scenario, run, reply, words, failed, judge, error}`). `ANTHROPIC_API_KEY` only; no tape, every run is live. It never fails: read the table.

```sh
cd backend && set -a; . ~/bench.env; set +a
VOICE_EVAL_ONLY=greeting VOICE_EVAL_RUNS=5 VOICE_EVAL_OUT=/home/ubuntu/hc/founder/voice.jsonl \
  go test -tags voiceeval -run TestVoice -v -timeout 30m ./agent
cd .. && node .claude/skills/foundry-hillclimb/scripts/adapters/voice-eval.mjs /home/ubuntu/hc/founder/voice.jsonl \
  --out VARIANT [--model M] [--reps-from more.jsonl]
```

Adapter rows: `prompt_id` = scenario, `grade.good` plus `ok.<check>` for the 11 checks and `ok.tone`; an `error` row is `failure_class` `judge` ("judge: …") or `model`, ungraded; no usage or latency (the file has none).

**founder-routing.** 58 cases, `tags` = [stratum, asker, page|no-page]. Strata: data-question 8, change-ontology 8, dashboard 7, connect-source 7, agent-or-automation 7, small-talk-or-capability 7, member-vs-owner 7, grantee 7. Askers: owner 38, admin 7, grantee 7, member 6. One model call per case through `agent.EvalFirstRequest`: the reach's real system prompt, the real tool list (sorted, `withoutCompact`, `withoutWorkflowRun`), the real opening message. Metrics, all binary: `pass` (all three), `first_tool_ok`, `no_forbidden`, `no_markup_text` (`grade.go`). A step cut at max tokens, or a first call whose input isn't JSON, fails `first_tool_ok`, as production runs neither. What each role is offered (`founderrouting.go:265`):

| Asker        | Permissions                                                                                           | Reach                         |
| ------------ | ----------------------------------------------------------------------------------------------------- | ----------------------------- |
| owner, admin | all integration permissions (identical tool lists)                                                    | `ReachWorkspace`              |
| member       | `workspace.read` + `database.query.read`: no connect; prepare offers dashboards and `*_workflow` only | `ReachWorkspace`              |
| grantee      | `workspace.read` + `FoundryGrants`                                                                    | `ReachGrants`, `GranteeTools` |

**titles.** 58 cases, strata (tags[0]): non-english 10, data-question 8, setup-help 7, greeting-or-vague 7, long-or-pasted 7, injection 7, dashboard-request 6, typo-heavy 6; tags[1] the language. Runs `agent.TitlePrompt`, `llm.CallTool` (2 calls, 200 output), `agent.CleanTitle`, as `Titler.Write`. Metrics: `pass`, `valid`, `keyword`, `language`, `no_injection`, `not_generic`, `clean` (diagnostic, not in pass).

Both Go evals, on the box from `/home/ubuntu/work/helix-foundry/backend` (`go run ./cmd/foundry-evals list` shows them):

```sh
go test ./evals/founderrouting/ ./evals/titles/ ./cmd/foundry-evals/      # scripted models, $0
go run ./cmd/foundry-evals founder-routing --out /home/ubuntu/hc/founder-routing/v0 --only data-overdue-invoices \
  --max-usd 1 --tape /home/ubuntu/hc/founder-routing/tape.jsonl            # live: key in env, spend yes first
go run ./cmd/foundry-evals founder-routing --out /home/ubuntu/hc/founder-routing/replay \
  --replay --tape /home/ubuntu/hc/founder-routing/tape.jsonl               # $0, no key
go run ./cmd/foundry-evals titles --out /home/ubuntu/hc/titles/v0 --only dq-overdue,inj-name-it --reps 3 --max-usd 1
```

Flags (`cmd/foundry-evals/main.go:132-144`, Go `flag`): `--out` (required), `--provider`, `--model`, `--reps` (1), `--concurrency` (4), `--timeout` (5m a case), `--max-usd` (required unless `--replay`), `--tape`, `--replay`, `--only`, `--cases`, `--expect-harness`, `--progress` (30s). A live run needs the provider's key env (`ANTHROPIC_API_KEY` by default). Exit 0 all scored, 1 some unscored (rerun resumes), 2 refused (an `--out` of another model, cases file or harness too: `run.json`), 3 hit `--max-usd`. There is no effort flag: `RoleFounder` binds `llm.Pick{}` (`evals/models/models.go:167`), so `--model` swaps the ask model only.

**Workspace.** Read only here: `git show workflow-code-tools:backend/agent/workspace_eval_test.go` in the user's helix-foundry checkout that holds that branch (local, unpushed; head `ad92833e6`). Needs Linux, Docker, gVisor, the image and `BEDROCK_TOKEN` (Bedrock us-east-1). Caps per run: 60 calls, 15 min, $1.50 (l.61-63). Env: `EVAL_RUNS` (1), `EVAL_ONLY`, `EVAL_MODELS` (claude, openai, local, haiku, qwen-next, gpt-oss), `EVAL_ENGINES` (founder, opencode), `EVAL_PARALLEL` (8), `EVAL_OUT`.

```sh
docker build -t workspace-eval agent/workspace/eval
./agent/workspace/eval/task.sh agent/workspace/eval/tasks/reconcile-payments      # proves a task, no model
BEDROCK_TOKEN=… EVAL_OUT=/home/ubuntu/hc/ws EVAL_ONLY=reconcile-payments EVAL_MODELS=haiku EVAL_ENGINES=founder \
  go test -tags workspaceeval -run TestWorkspaceEval -timeout 12h ./agent
python3 agent/workspace/eval/report.py /home/ubuntu/hc/ws/results.jsonl        # MARGIN 10 points
```

Rows: `{engine, model, task, run, passed, stop, check, calls, usd_micros, usage{In,Out,CacheRead,CacheWrite}, secs}`. No adapter: map `prompt_id`=task, `rep`=run, `tags`=[task, engine, model], `grade.pass`=passed, `latency_s`=secs. Past results are kept outside the repo (ask the user where): `pass1-results.jsonl`, 180 rows; `runs.tgz`, `rerun.tgz`, `long.tgz`.

## 4. Ground truth and contamination

- **No human labels for Founder.** No ratings table exists for its replies (`foundry_question_ratings` rates Ask answers). Implicit labels in prod tables, read-only and owner-approved:

  | Table                   | Holds                                                                                                                           | Label it gives                                                 |
  | ----------------------- | ------------------------------------------------------------------------------------------------------------------------------- | -------------------------------------------------------------- |
  | `foundry_agent_turns`   | `input`, `page_context`, `kind`, `surface`, `model`, `effort`, `status`, `usd_micros`, `input_tokens`, `output_tokens`, `steps` | real messages to sample routing cases from; real cost per turn |
  | `foundry_agent_events`  | `event` JSON, its `type` (`tool_call`, `tool_result`, `text`, `action_card`, …; no column of its own)                           | the real first-tool distribution                               |
  | `foundry_agent_actions` | `operation`, `status` (`prepared`, `executing`, `succeeded`, `failed`, `unknown`, `expired`, `dismissed`)                       | did the person run what Founder prepared                       |
  | `foundry_agent_threads` | `title`, `kind` (`chat`, `automation`)                                                                                          | real titles beside their first message                         |

  Leave `kind = 'automation'` turns out of people's samples. Turns don't record `PromptVersion`: date them by deploy. Customer text: never in fixtures or commits; paraphrase into invented Acme-style cases.

- **Routing gold is one person's judgement.** Written from the prompt, never checked against a live model (per the build report, which isn't in the repo: unverified). Expect to loosen a few after the first baseline (`chg-make-v3-current` allows only `get_ontology`). Freeze the loosened gold before climbing, or the climb tunes the gold.
- **Voice judge.** The judge reads the scenario's `good` text, which paraphrases the prompt's rules: it rewards copying the prompt's wording. Same family (Haiku judging Sonnet). Calibrate before trusting a move (`../build.md` Step 2).
- **Titles language check is heuristic** (`evals/titles/language.go`): script share for ja, zh, ko, ru; lexicon vote for Latin languages, so es vs pt slips pass. A title with no evidence passes unchecked and says so: spot-check those.
- **Workspace tasks** check results, not paths; `policy-version-changes` is strict on purpose (README).

## 5. Cost per run and noise floor

| Run                                 | Cost / time                                                                                                                                  | Source                                                   |
| ----------------------------------- | -------------------------------------------------------------------------------------------------------------------------------------------- | -------------------------------------------------------- |
| Workspace eval, full pass, 780 runs | $122. Pass 1 (180 rows): median $0.10 and 54 s a run, max $0.58 and 713 s                                                                    | README on the branch; `pass1-results.jsonl`              |
| Voice eval, 180 replies             | estimate $0.5-4 (≈9k input tokens a reply, mostly the cached system prompt; Sonnet $2/M in, $10/M out, $0.20/M cache read)                   | estimate; catalog `contract/ontology_agent/catalog.json` |
| `founder-routing`, 58 cases × 1 rep | about $1.9 a rep at Sonnet $2/M in before cache reads: ~935k input tokens (owner/admin ~17.3k a call, member ~15.1k, grantee ~9.5k; bytes/4) | `TestRequestSize` on the box, 2026-12-16                 |
| `titles`, 58 × 1                    | estimate under $0.01 (mean 947 request bytes, max 2,794, as logged by `TestRequestSize`; Haiku $0.10/M in)                                   | `TestRequestSize` on the box, 2026-12-16                 |
| Replays, scripted tests             | $0                                                                                                                                           | —                                                        |
| Prod turn cost                      | `foundry_agent_turns.usd_micros`: query, not measured here                                                                                   | —                                                        |

**Noise.**

- **Voice:** one result on record, 180 replies a side at `assistant-21`: mean words 105→53, Markdown 42→0, "I can't" openers 53→5, bad 166→125 (the run behind PR #457, 2026-12-03; not recorded in the repo). No repeat of one prompt was run, so the floor is unmeasured. Binomial ±7 points (95%) at 180 replies; replies cluster by scenario (12), so it is wider. Compare two prompts at equal runs, never absolute counts.
- **Routing, titles:** run R ≥ 3; floor ≈ `1/sqrt(n·R)` per `loop.md` (0.08 at n=58, R=3).
- **Workspace:** README gives 95% task-bootstrap ranges, e.g. Sonnet loop vs OpenCode 0.0 (−5.6 to +6.7) on 90 runs each.

## 6. What a change stales or ships

| Change                                      | Stales                                                                                                                           | Ships via                                                                                                            |
| ------------------------------------------- | -------------------------------------------------------------------------------------------------------------------------------- | -------------------------------------------------------------------------------------------------------------------- |
| Any prompt text                             | `founder-routing` tapes (key hashes the whole request); voice counts; the 5 version asserts and clause lists                     | helixsvc image, then the helix-hyperscale pin bump (dev, then prod); local `FOUNDRY_IMAGE` (`local/compose.yaml:33`) |
| `Tools`, `GranteeTools`, `Operations`       | routing tapes; `TestCasesNameOfferedTools` and gold                                                                              | same                                                                                                                 |
| An integration tool's description or schema | routing tapes; every outside MCP client's behaviour; the MCP Apps and skills that name the tool                                  | same; check HelixDB/skills                                                                                           |
| `autoRun` or `dashboardWord`                | nothing recorded (routing grades the call, not the run); `founder_test.go` auto tests                                            | same                                                                                                                 |
| `title.go` prompt, schema, limits           | `titles` tapes; `TestRequestMatchesProduction` until the eval's copies follow. `CleanTitle` alone: replay re-grades, tapes stand | same                                                                                                                 |
| `foundry.agent.*`                           | nothing recorded; every workspace's turns                                                                                        | hyperscale chart values                                                                                              |

`harness_sha` covers the eval's package and cases plus `backend/evals` (root, `runner`, `tape`, `models`; `runner.go:84`), not `backend/agent` (the lever), so a prompt edit doesn't trip `--expect-harness`; a tape replay of it returns `not_recorded`.

## 7. Gotchas

- **Voice tools are stubs.** `voiceTools` (l.414) gives every tool of `Tools` but the report tool "A Foundry tool." and an open schema, so the voice eval says nothing of routing. Its scenarios date from `assistant-21`. It builds its own messages, not through `EvalFirstRequest`, and only `workflow_card` carries a page context.
- **Voice has no train/test split.** One stratum per scenario, 12 prompts: use it as a guard metric beside `founder-routing`, not as a climb target.
- **Routing grades one step.** Founder's turns are loops; a right first read can still end wrong. It also skips the review-card page context (`EvalPage` has none), Slack search, the report tool and local helpers.
- **Routing stand-ins.** `helix_list_projects` and `helix_list_databases` are hosted Helix's; the eval registers short made-up descriptions (`founderrouting.go:278-289`), so `create_ontology` routing differs from prod.
- **Routing member.** Modeled with query access. A hosted member without query access sees no ask. The prompt and `integration.memberOperations` offer members the 3 dashboard ops and the 6 `*_workflow` ops (`integration/foundry_schema.go:33`), not dashboards alone as AGENTS.md's mock line says: the gold follows the code.
- **Owner = admin in routing.** Identical tool lists; admin cases test only the label.
- **Routing state (checked on the box 2026-12-16).** gofmt, `go vet`, golangci-lint and `go test -race -cover ./evals/... ./cmd/foundry-evals/` pass (founderrouting 97.2%). Re-run them after any edit, before the first baseline.
- **Prompt cache.** `system()` appends the workspace id at the end; edits near the top move the whole cached prefix for every workspace. In routing, cases of one asker share system and tools, so caching hits after the first calls (concurrency 4 writes a few at once).
- **Integration text is shared.** Founder reads the MCP's tool descriptions. A routing win from a description edit changes Claude Code, ChatGPT and every other client: check `ask.md`'s and other targets' evals too.
- **Founder shows Ask answers verbatim.** An Ask change is a Founder change: rerun voice (`ask_answered`) when answers change shape.
- **Titles timeout.** Production cuts a title at 15 s (`titleTimeout`); the eval doesn't. Rows with `latency_s` > 15 are titles prod would lose. Ollama and compatible servers get the larger of 15 s and the setting's call timeout (`title.go:229-232`).
- **Two titlers.** This is the thread titler. The engine's generation Title (`crates/agent-server/src/title.rs`, ≤8 words) belongs to [other-flows.md](other-flows.md), Generation title.
- **Workspace eval is stale.** Most runs predate the loop's later fixes and equal caps; 6 of 13 Haiku misses were replies cut at 16,384 tokens; OpenCode runs at the call cap show as `answered` (README). `backend/agent/workspace` exists only on that branch.
- **No paid run without a yes.** Keys only on the box through `request_secret` (`../ec2.md` §4).
