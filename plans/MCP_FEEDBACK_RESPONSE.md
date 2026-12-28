# Answering the MCP feedback of November 2026

What agents told us through `helix_feedback`, what each report comes down to in the code, and the work that answers it: what this branch (`matt/mcp-feedback-response`) changes, and what belongs in another repository.

## The feedback

25 submissions, filed in Linear as FND-8 to FND-32, all from one user's agents on the dev stamp on 16 and 23 November 2026, across 8 workspaces (guide runs, eight started in the same minute each day). The MCP's analytics count 28 `helix_feedback` calls since 4 November: the other three (one on prod on 6 November, two on dev on 10 November) predate Linear filing and are only in `mcp_feedback` and Slack. None is about the Foundry site.

| #   | Problem                                                                                                                  | Reports | Issues                                                     |
| --- | ------------------------------------------------------------------------------------------------------------------------ | ------- | ---------------------------------------------------------- |
| 1   | A stamp drafts one generation at a time, so drafts queue for up to 2 h 08 min                                            | 13      | FND-8, 9, 13, 14, 18, 28, 29, 30, 32 (also 15, 16, 19, 25) |
| 2   | A generation reads `succeeded` while its draft ended `budget_exhausted` and can't be loaded                              | 2       | FND-19, 25                                                 |
| 3   | Attempts end without a recorded outcome; the draft then fails "after 3 attempts" with no reason while `attempts` reads 4 | 3       | FND-15, 16, 17                                             |
| 4   | A queued generation gives no sign whether it waits its turn or is stuck                                                  | 13      | as 1                                                       |
| 5   | A resolve links its name in every document of the load, with no warning at prepare and no way to undo it through the MCP | 1       | FND-21                                                     |
| 6   | A retried job keeps showing its last attempt's error while it runs                                                       | 2       | FND-23, 31 (and FND-11)                                    |
| 7   | `helix_foundry_list_reviews` returns table-row reviews blank                                                             | 1       | FND-22                                                     |
| 8   | A second approval at one place replaces the first when the statements share a claim key                                  | 1       | FND-20                                                     |
| 9   | A question whose worker stopped is charged its cap, and `attempts` doesn't count the retry                               | 1       | FND-11                                                     |
| 10  | The Analyst takes "today" from the server's clock even when the question states a date                                   | 2       | FND-10, 27                                                 |
| 11  | `helix_foundry_get_generation` has no `started_at` and no spend                                                          | 4       | FND-16, 23, 25, 32                                         |
| 12  | Every `wait: true` poll repeats the goal and the file list                                                               | 5       | FND-12 (also 8, 9, 16, 28)                                 |
| 13  | Ask's document search can miss a document added a minute ago                                                             | 1       | FND-26                                                     |
| 14  | `values_written` can't be reconciled with the graph, and its description is wrong for conflicts                          | 1       | FND-24                                                     |

## How the work is cut

By where the fault lives, so each cut can be built, reviewed and rolled back on its own:

1. **What the MCP says** (`backend/integration`): output fields, descriptions and one operation. Additive for agents, no SQL.
2. **What the API reads** (`backend/server/api`, the proto): three additive proto fields (`OntologyGeneration.queue_ahead`, `FoundryReview.row` with its `FoundryReviewRow` message, `FoundryReview.not_approvable`). No new RPC, so hosted's authz registry, `workspace/access/rules.go` and `local/methods.go` are untouched.
3. **What the workers and the store record** (`backend/server/workers`, `backend/store`): shared SQL changes on purpose. Five statements change (`claimLease`'s claim, the question's claim, a generation's retry, its failure and its cancel) and two are new (the lapsed claim's message, the count of generations ahead). No migration. `ReadStore` gains `CountOntologyGenerationsAhead`, which a host's own store type must have unless it embeds `Unimplemented`.
4. **What agents are told** (the site's prompts, tool descriptions).
5. **Other repositories**: capacity (helix-hyperscale), the skills (HelixDB/skills), the Analyst's dates, search order and per-statement approvals (the engine).

Every change here is additive for hosted Helix and for existing agents: no field renamed or removed, no enum value changed, no migration, no config key.

## Workstreams in this branch

Built in this order, one at a time in one tree, each implemented, reviewed adversarially and fixed before the next starts.

### C. A claimed job has no error (problem 6)

A job's `error` is written when an attempt ends and was never cleared when the job was claimed again, so a running retry showed the last attempt's failure. The claim now clears it for a row it takes from `queued`: one term in `claimLease`'s statement (`error=IF(status='queued', NULL, error)`), which load jobs, generations, syncs and workflow runs go through, and the same in `ClaimFoundryQuestion`. A load job's `phase` and `error` get descriptions an agent can read (what each phase is; that `provisioning` is Foundry preparing an attempt). The mock clears as the backend does.

### B. A generation's attempt always leaves a word (problem 3)

- A worker that stops mid-attempt records the attempt on a context that outlives the cancel: an uncounted retry, "Helix restarted during the attempt; Helix will retry", with the house backoff, as the graph worker gives a stopped load back.
- A draft that lands while the worker stops is stored (and its first load queued) on that same context.
- A store finish that fails for a passing reason is tried again before the turn is thrown away; one the store refuses for good fails the generation instead of costing three turns.
- A claim that takes back a lapsed lease writes "the last attempt stopped without finishing; Helix is retrying" on the row, in the generation's own claim callback.
- The claim past `max_attempts` fails with that claim given back, so `attempts` reads the attempts that ran and agrees with the message.
- Cancelling clears the error.

### F. A question's attempts and what they cost (problem 9)

An attempt that began (the agent sent an event) is charged its cap and now counted, even when its worker was stopping; only one that never began is given back. `max_attempts` then bounds how often a cap is charged, and `attempts` reads 2 after such a retry. The question's output gains `earlier_attempts_usd_micros` (what attempts before the one that answered were charged: `usd_micros` less the result's own usage), derived in the MCP, and its descriptions say an attempt that stops before its result is charged its cap. Whether Helix should charge a customer the cap for its own worker's stop at all is a billing decision this branch leaves as it is (open decisions, below).

### A. What `helix_foundry_get_generation` says (problems 2, 4, 11, 12)

- `started_at` and `model`, which the API already returned and the MCP dropped.
- `draft` once it succeeded: the stored draft's own `status` (`done` or `budget_exhausted`), its `load_refusal` and what its last turn spent, read from the result version by the MCP.
- `queue_ahead` while queued: how many generations the worker takes before this one, those running and those queued to start earlier, of every workspace, a number only (`OntologyGeneration.queue_ahead = 27`, set by `GetOntologyGeneration` alone, one covered count over the claim's index). Task-capable clients read it in the task's message ("Generation queued, 3 ahead").
- `compact` (input, off by default): leaves out the goal and the inputs every poll repeats. Founder isn't offered it, and no prompt sends it until hosted serves it, since an older backend refuses an input it doesn't know.

A generation's total spend across attempts is not added: it needs a column, and the engine's usage on an answered turn has to be checked for per-turn or cumulative first (follow-ups).

### D. What `helix_foundry_list_reviews` returns (problems 7, 8)

- A table row's review comes back readable: that it is a row's, its kind, source, row key, why (a missing referenced entity, a conflict), and what it waits for, parsed without trust from the engine's `item`; `settle` stays `none`, and settling one says no decision settles a row's review. A People enrichment row gives no profile id.
- A held claim that shares its claim key and place with another statement is no longer offered as a release: the list reads the page's claim keys once and marks such a review not approvable, saying why, since the engine refuses it and a reject there rejects every statement at the place.

### G. What `values_written` counts (problem 14)

The three descriptions say what the engine counts: evidence, also when documents disagree, so a property they disagree on holds no value (or keeps its table's) until its review is settled. A document's extraction gains the counts the API already carried (`values_held_back`, `value_conflicts`, `values_left_out`, `entities_created`), and a held-back value's review returns its value.

### E. A resolve's reach, and removing a decision (problem 5)

- `remove_review_decision {decision_id}`: a new operation through prepare and execute, for owners and admins, over the existing `DeleteFoundryReviewDecision`. Its result says what the current load does with the removal (an approval taken back, a value withdrawn, a reject listed again, a resolve the load already wrote kept, and still applied to documents that load reads later, until a new load). Not offered to Founder: the site removes a decision in one click.
- Prepare answers a `note` for a resolve that chooses an entity: it links the name in every document of the load that asks about it, and `not_in_data` settles this document alone. The count of those documents is a follow-up: it needs a read at prepare, which hosted's tests assert never happens.

### H. What agents are told (problems 4, 10, 13)

The site's setup prompts and the tool descriptions say what a long queue is (`queue_ahead`, `attempts` 0), where the 30 minutes count from, what a draft that can't be loaded needs, that a question's "today" is the day it is asked (so dates go in full, in every follow-up), and how to ask about a document added just now (quote its heading or a phrase, name its set).

## Elsewhere

| Where            | What                                                                                                                                                                                                                                                                                                                                                                                                                                                                                       | Answers  |
| ---------------- | ------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------ | -------- |
| helix-hyperscale | A second `foundry-ontology-worker` replica (`roleOverrides`, as `foundry-graph-worker` has on dev); dev's amd64 node group is at its maximum, so it needs room first. A pod grace of more than 89 s, which is how long the worker's `Stop` may wait for an attempt to be recorded. The worker's and sidecar's memory limits. Read the three failed generations' logs for "finish ontology generation failed" against a restart.                                                            | 1, 3     |
| helix-hyperscale | At the pin bump: `mcpinsights`' test backend and operation lists learn `remove_review_decision`; the comment on the ask worker's `Recreate` strategy says a stopped attempt is counted.                                                                                                                                                                                                                                                                                                    | 5, 9     |
| HelixDB/skills   | `helix-foundry-onboarding` (the 10 to 20 minutes, the 30-minute rule, `load_refusal`), `helix-foundry-mcp` (statuses, `attempts`), `helix-foundry-actions-mcp` (the new operation), then hyperscale's sync. `compact` only once prod serves it.                                                                                                                                                                                                                                            | 4, 5, 12 |
| Engine           | A date the question states is "now" for its thread, or a caller's own `asked_at`.                                                                                                                                                                                                                                                                                                                                                                                                          | 10       |
| Engine           | Document search newest first by default, or reading on past ten hits for a lookup.                                                                                                                                                                                                                                                                                                                                                                                                         | 13       |
| Engine           | A release per statement at one place (the contract's release identity).                                                                                                                                                                                                                                                                                                                                                                                                                    | 8        |
| This repo, later | A generation's spend over its attempts (a column, once the engine's usage is known to be per turn). The count of documents a resolve reaches, at prepare. A document-only resolve. `kind` and document filters on the reviews list. `attempts` on a load job. Founder's turns given back as questions now are. A question claimed past `max_attempts` giving that claim back, as a generation now does. A bound on how long a stopped generation is given back uncounted (open decisions). | 5, 7, 11 |

## Open decisions

- **A stopped question's cap.** Today, and after this branch, an attempt that began and was stopped by Helix's own worker is charged the question's cap. Not charging it is fairer to the customer and costs Helix the model spend it can't measure.
- **A stopped generation.** Given back uncounted, as a load is, so deploys never fail a draft but each one reruns the turn. Counting a stop that already spent would bound that, and fail a draft after three deploys.
- **`queue_ahead` is a count across workspaces.** It names nothing, but it is other customers' load as a number.

## Checks

In `backend/`: `go build ./...`, `go vet ./...`, `gofmt -l .`, `golangci-lint run ./...`, `go test -timeout 80m ./...` with the test databases up, and `buf generate` leaving `pb/gen` as committed. At the root: `pnpm contract:sync`, `pnpm typecheck`, `pnpm lint`, `pnpm test`, `pnpm e2e`.
