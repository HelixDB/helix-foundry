The revise-*.json files are the engine's own wire JSON, contract 3.7.0, as
`agent_server::revise` serializes them (the engine's
crates/agent-server/tests/revise.rs fixtures; one JSON value per file, as
written):

- revise-request.json: a Request with `eval` (the fixture load, its
  `ontology_toml` and its read-only proxy) and two put edits; its
  `mappings_toml`, required from 3.12.0, is the engine's fixture target's
  (a version with no People enrichment item);
- revise-measured.json: that request revised on the comparable fixture load:
  a rule card and a constraint card capped at warn by the violations it adds;
- revise-no-load.json: a constraint edit with no `eval`: the
  no_comparable_load finding and an `unmeasured: "load"` card;
- revise-entities.json: the same edit measured with no reads left: an
  `unmeasured: "entities"` card;
- revise-budget.json: the measured request with a spent rules work budget:
  a refusal with one `budget` finding and no cards;
- revise-refused.json: an edit of an item Revise may not edit:
  EditNotAllowed.

revise-refused-split.json is contract 4.47.0's refused partition (the L2
contract's section 3.4): six `Validation` findings, each with its `boundary`.

subgraph_cases.json is the engine's case table of subgraphs
(crates/agent/tests/fixtures/subgraph_cases.json), copied as it is: each
`files` entry's `layout` (null for a whole version) or `findings`.
ReadSubgraphMembers is held to every file of it (subgraphs_test.go), as the
site's port is (tests/unit/subgraphs.test.ts). `ONTOLOGY_REPO=<engine checkout>
scripts/sync-contract.sh` copies it again, and the site's copy from it.
