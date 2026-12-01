# Extend the current version

[Issue #408](https://github.com/HelixDB/helix-foundry/issues/408): a new ontology version could drop definitions the current version had.

Branch: `matt/extend-current-version`. Implemented, not merged. The engine has not yet been checked against a real base (see Remaining).

## The problem

Generate on an ontology that already had a current version always drafted from scratch. The worker sent the ontology agent (the engine) a fresh `start` every time, so the model rebuilt the whole ontology from the sources and the goal, and anything it didn't rebuild was lost. The reporter asked for one addition. In one attempt they lost ETA events, inventory history and a rule; in the next, a type and its document extraction.

The API promised otherwise: `OntologyGenerationInput.BaseVersionID` and the proto's `base_version_id` said "the draft extends it". The base version was only used to name new sources in the brief. Edit (`:revise`) is no way round it, because it refuses new types, links and table mappings (`EditNotAllowed`).

## What the engine supports

These facts were read at engine commit `355fcc74a`, contract 4.35.0, the version Foundry pins. No engine change or contract bump was needed.

- A turn's `start` takes an optional `base`, an `ApprovedBundle`: `{version, parent, sha256, ontology_toml, mappings_toml, review_json, impact, agent_version}` (`turn_request.json` `$defs/ApprovedBundle`; every field but `parent` is required).
- `bundle::seed` parses `review_json` as `{items: [ItemView], left_out}`. It makes each item approved and unlocked, keeping `toml`, `rationale`, `serves` and `basis`; every rule and constraint is measured again.
- It renders the items at `bundle.version`. The result must equal `ontology_toml` and `mappings_toml` byte for byte, or the turn ends `invalid_input` before any model call.
- It checks neither `sha256` nor `agent_version`.
- The seeded prompt is: "The draft above is approved version {base}. Revise it for the workflow and goals above: measure what changed or is new, and change only the items that need it."

## Decisions

1. **Extend is the default.** A generation on an ontology builds on a base version unless the caller sends `from_scratch: true`. This changes what hosted callers get without changing what they send, on purpose.
2. **Any finished draft can be the base.** The base is the current version unless the caller names another finished agent draft of the same ontology (`base_version_id`). This covers the issue's real case: v2 dropped things, and the person wants to build on v1 again. With no `base_version_id` and a current version that can't be built on (Definition v1, `budget_exhausted`, none), the generation starts over without an error, and `extends_base` is false.
3. **Foundry builds the base** in Go from the stored definition.
4. **The mode and the base are fixed when the generation is requested**, stored on its input. A generation queued before the deploy keeps drafting from scratch, and a retry never changes mode.
5. **A base that can't be used fails the generation**, with a message for the person. It never falls back to a fresh draft silently.
6. **`Definition.parent_version_id` is not reused.** It marks Revise-made versions, and cards are withheld by it.
7. **Extending is not a guarantee**, because seeded items are unlocked. The guard is a diff, and a confirmation before Make current. The confirmation informs and never traps: it lists what the new version lacks and offers both ways on. When nothing is removed, Make current stays one click.

## What was implemented

### Backend

**Base (`ontologyagent/base.go`)**

- `BaseOf(def)` builds the `ApprovedBundle`:
  - items from `draft.draft.items`, sorted by id, each written as an `ItemView` `{id, toml, status, rationale, serves, evidence_ids: [], basis, pending: null, lint: []}`, without verdict, card or clues;
  - `left_out` as stored;
  - `review_json` as `{version, items, left_out, questions: []}`;
  - `version` from the stored `ontology_toml` (normally `draft`);
  - the engine's SHA-256 over length-prefixed files;
  - `parent: null`, `impact: []` and an empty `agent_version`.
- `FinishedDraft` and `Extendable` say whether a version can be built on, and why not. Revise shares them.
- `Changes` and `VersionChanges` compare two drafts by item id: added, changed, removed.
- `DescribeItem` words an item id.
- `Start.Base` is `omitempty`, so a fresh start's bytes are unchanged.
- `Status.Invalid` keeps the engine's `invalid_input` errors.

**Proto**

- `GenerateOntologyRequest` gains `from_scratch = 10` and `base_version_id = 11`.
- `OntologyGeneration` gains `extends_base = 27`.
- `base_version_id` now means the version the generation was requested against: its base when it extends, else the version that was current.

**Store**

- `OntologyGenerationInput.Extend` (`extend,omitempty`), in a JSON column, so no migration.

**API (`api/ontology_generations.go` `generationBase`)**

| Request                                           | Result                                                                  |
| ------------------------------------------------- | ----------------------------------------------------------------------- |
| `base_version_id` of another ontology, or missing | NOT_FOUND                                                               |
| `base_version_id` not a finished agent draft      | FAILED_PRECONDITION, with why and that `from_scratch` starts over       |
| `from_scratch` together with `base_version_id`    | INVALID_ARGUMENT                                                        |
| a sample with `base_version_id`                   | INVALID_ARGUMENT                                                        |
| neither field                                     | builds on the current version when it is `Extendable`, else starts over |
| current version can't be read                     | INTERNAL (never a silent fresh draft)                                   |

**Worker (`ontologyagent.Generator.Run`)**

- Reads the base version once, for the brief's new sources and for the base, and sets `start.base` when the generation extends.
- These fail for good, with no engine call: a base version that is gone, isn't a finished draft, or doesn't build. The message is "Foundry could not build on version N: …. Generate again and choose Start over from the sources."
- A base the engine refuses (`invalid_input`) gets the same kind of message, with the engine's errors kept for the logs.
- An unreadable base retries.

**MCP (`integration/`)**

- `generate_ontology` takes `base_version_id` and `from_scratch`. Its doc says it builds on the current version by default.
- `helix_foundry_get_generation` returns `base_version_id` and `extends_base`.
- `helix_foundry_get_version` returns `changes` against the current version. It is left out for the current version itself, a hand-written or projected definition, a caller who may not read the ontology, and a grantee.
- Preparing `set_current_version` adds a `note` naming what the version lacks.

**Founder (`agent/`)**

- The generate display gains `base`, `from_scratch` and `current`. The make-current display gains `removes` (`[{id, kind, name}]`).
- Prompt `assistant-21`:
  - add to an ontology with a generation;
  - use `base_version_id` to recover what a later draft dropped;
  - send `from_scratch` only when the person asks, and never both;
  - read `changes` and say what a version removes before preparing Make current.

**Slack (`slack/cards.go`)**

- The generate card has a "Builds on" fact.
- The make-current card has a caution listing what the version lacks.

### Site

**Generate page** (`generate.tsx`; `baseChoices`, `startingMode`, `modeRequest`, `modeText`, `droppedSources` in `model.ts`)

- How to draft offers Build on a version or Start over from the sources.
- With Build on, a select lists the finished agent drafts, newest first, with the current one tagged.
- When nothing can be built on, Build on is disabled and says why.
- `?base=` and `?from_scratch=1` prefill the choice.
- The page sends only what differs from the WFE's default.
- Unticking a source the base reads shows a warning.

**Other pages**

- **Version page:** Generate from this version, for owners and admins on a finished draft that isn't current.
- **Try again:** repeats the generation's own mode and base (`generationMode`).
- **Generation page:** Details say Built on vN, or Started over from the sources. A `ChangesLine` gives the counts.
- **Changes from vN** (`version-changes.tsx` `VersionChanges`, `bundleChanges`): a generated version's items against the version it built on, the version that was current when it started over, or a revision's parent. Items are grouped by kind; a link's settings are folded into it; a rename shows as one removed and one added.
- **Make current** (`MakeCurrent` in `parts.tsx`, and the Edit tab's Make current and load) compares the version with the current one, whichever way it was drafted:
  - When the version lacks items the current one has, `RemovedDialog` lists them and offers Keep vN current (focused) and Make current without them.
  - It also offers Generate again on vN when the current version can be built on.
  - When nothing is removed, or nothing can be compared, the confirmation is the same as before.
  - The sample tour and a first version never ask.
- **Founder cards:** the generate card says what it builds on and adds a caution when starting over. The make-current card lists what the version lacks.
- **Analytics:** `generation_started` takes `mode` (`extend` or `scratch`).
- **Onboarding prompts** (`onboarding-prompt.ts`, `local-onboarding-prompt.ts`): generating again after a review builds on the reviewed draft (`base_version_id`), and `from_scratch` is sent only when the user asks to start over.

### Mock

- `:generate` follows `generationBase`'s rules and messages, and stores `baseVersionId` and `extendsBase`.
- An extending draft is the base's items as they were, plus what `draftFromTables` drafts for tables the base doesn't map (`extendDraft`).
- `{"ontologyDropOnExtend": [ids]}` makes an extending draft drop those items.
- The Sales graph's v2 is seeded as built on v1.
- The scripted Founder understands "start over" / "from scratch" and "build on vN", and its make-current card lists `removes`.

### Tests

| Area    | Tests                                                                                                                                                                                                                                    |
| ------- | ---------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| Backend | `ontologyagent/base_test.go`, `contract_test.go`, `generator_test.go`; `api/ontology_generations_test.go` (`TestGenerateOntologyBase`); `integration/foundry_extend_test.go`; `agent/display_test.go`; `slack/cards_test.go` and goldens |
| Unit    | `generate-mode.test.ts`, `agent-generate-base.test.ts`, `mock-generate-base.test.ts`, `version-changes.test.ts`                                                                                                                          |
| E2E     | `tests/e2e/generate-extend.spec.ts`, plus `ontology.spec.ts`'s generate tests                                                                                                                                                            |

### Docs

- AGENTS.md: the Ontologies, Founder, prompts, mock and Backend paragraphs.
- `backend/README.md`: "What a generation builds on".
- `contract/foundry.swagger.json`: refreshed by `pnpm contract:sync`.

### Founder's cards pin their base

A card left to the default used to work out its base twice: when drawn, and again when run. A version made current in its five minutes made the draft build on another version than the card showed.

- `agent.Cards.Pin` (through `integration.Pinner`, before the action is checked and hashed) writes the current version into the payload as `base_version_id` when it can be built on, and `from_scratch` when the current version can't be (a first draft is left to the default). Person cards and bot proposals alike; outside MCP clients are untouched. Refresh keeps the pinned base, and so does a replayed attempt of the turn (`Cards.pinnedBefore`, which reuses the payload the turn pinned for the same draft, so the replay finds its card instead of storing a second).
- `GenerateDisplay.newest`: the newest version a draft could build on when the card was drawn, when newer than the base.
- Site: the card says when its base isn't the newest (and "No longer the newest version: vN appeared after Founder prepared this" when it appeared since), links Generate on the newer version with the card's goal and sources, and Run asks first (`OlderBaseDialog`).
- Slack: the card says so and Run asks first; a newer version that appeared after the card was drawn sends the clicker to Foundry and redraws the card with its link. A proposal reviewed before a newer version appeared is refused "changed" on Run.

## Remaining

- **Real-engine check, before merging.** Nothing yet shows the engine accepts the base Foundry builds, and it insists on a byte-exact render. Run `FOUNDRY_STACK_MODELS=1 pnpm e2e:stack`, or by hand: generate twice on the sample, and check that the second start is accepted and its version keeps the first's items. Watch cost and `rules.evaluated`: seeding measures every rule again, and a rule that can't be measured may leave the draft unloadable.
- **Full `go test ./store/...`.** It never finished locally because the suite is slow; only the targeted generation tests ran. CI runs it.
- **Hosted pin bump.** The PR should say that hosted callers of `GenerateOntology` now build on the current version by default. There is no new method and no migration.

## Follow-ups, not in this change

- **Engine:** lock the base's items on a seeded start, or have `finish` give a reason for each base item it removed. Either makes "keep what I have" a guarantee instead of a diff and a confirmation.
- **Engine:** a readable base version name in the seeded prompt. Today it says "approved version draft", because the stored files' version is `draft`.
- **HelixDB/skills:** the `helix-foundry-actions-mcp` and `helix-foundry-onboarding` skills should cover `base_version_id`, `from_scratch`, `extends_base`, `get_version`'s `changes` and the `set_current_version` note.
- **docs.helix-db.com:** the Generate page should cover building on a version versus starting over, Changes from vN, and Make current's confirmation.
- **Issue #408:** reply once this merges, saying how to build on an older version (Generate from this version, or `base_version_id`).
