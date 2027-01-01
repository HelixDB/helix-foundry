#!/bin/sh
# Copies the REST contracts and the ontology agent's JSON Schemas into
# contract/:
# - contract/foundry.swagger.json: Foundry's own API (helix.foundry.v1), every
#   route under /v1/foundry and /v1/workspaces/{workspaceId}/foundry, from
#   backend/;
# - contract/directory.swagger.json: a standalone install's own directory
#   (whoami, workspaces, projects, databases, agents' keys, and a team
#   install's people), from backend/;
# - contract/ontology_agent: the agent's Read and Ask JSON Schemas, which
#   Foundry carries as JSON strings, its Probe result (the model failures and
#   probe details Settings › AI models names), its Assess result (a workflow
#   run's assessment), its Turn result (a draft and the questions it asks),
#   its Revise request and result (an edit or a partition into subgraphs,
#   and the findings that refuse one), its Plan request and result (how a
#   draft is cut into subgraphs: a plan's proposal, or a version's split) and
#   its price table (catalog.json: the models it can price, per kind), from
#   backend/;
# - tests/unit/__fixtures__/subgraph-cases.json: the ontology agent's case
#   table of subgraphs (the engine's crates/agent/tests/fixtures/
#   subgraph_cases.json), which the site's and the backend's ports of its
#   homing both run, from backend/ontology/engine/testdata/subgraph_cases.json;
#   with ONTOLOGY_REPO, a checkout of the engine, that copy is first taken
#   from it;
# - tests/unit/__fixtures__/confined_cases.json: the engine's case table of
#   remaps (crates/heal/tests/fixtures/confined_cases.json: which subgraphs a
#   change between two split versions is homed in, and what refuses a remap
#   in place), which the site's port in reload-model.ts runs; only with
#   ONTOLOGY_REPO, else it stays as it is;
# - contract/audit-actions.json: the audit log's actions, each key with its
#   area (the golden file of backend/workspace/audit, which pins the stored keys), so
#   the site's labels are checked against every action, from backend/;
# - contract/role-uses.json: each role's default level in every area and the
#   area every method uses (Settings › Roles; backend/workspace/access's golden file),
#   which the mock enforces, from backend/;
# - contract/plan-work.json: the methods a workspace whose plan has ended is
#   refused (backend/workspace/access's golden file), which the mock refuses
#   too, from backend/;
# - contract/free-mail.json: consumer mail providers and mail relays, whose
#   addresses say nothing of a person's company
#   (backend/data/enrichment/free_mail.json), from backend/;
# - contract/wfe.swagger.json: the hosted Helix WFE's, trimmed by
#   scripts/trim-wfe-contract.mjs to the Helix routes the hosted site calls
#   besides (whoami, workspaces, members, projects, tenants, billing), from
#   WFE_REPO, a checkout of hosted Helix's backend, which only Helix's
#   maintainers have, at WFE_REF (origin/dev); without WFE_REPO it stays as
#   it is. contract/wfe.swagger.ref records the commit it came from.
set -eu
cp backend/pb/gen/openapiv2/helix/foundry/v1/foundry.swagger.json contract/foundry.swagger.json
cp backend/pb/gen/openapiv2/helix/foundry/directory/v1/directory.swagger.json contract/directory.swagger.json
schemas=backend/pb/proto/ontology_agent/v1/schema
mkdir -p contract/ontology_agent
for f in read_request.json read_result.json ask_request.json ask_event.json ask_result.json probe_result.json audit_result.json check_result.json assess_result.json turn_result.json revise_request.json revise_result.json plan_request.json plan_result.json catalog.json VERSION; do
  cp "$schemas/$f" "contract/ontology_agent/$f"
done
cp backend/workspace/audit/testdata/actions.json contract/audit-actions.json
cp backend/workspace/access/testdata/role-uses.json contract/role-uses.json
cp backend/workspace/access/testdata/plan-work.json contract/plan-work.json
cp backend/data/enrichment/free_mail.json contract/free-mail.json
if [ -n "${ONTOLOGY_REPO:-}" ]; then
  cp "$ONTOLOGY_REPO/crates/agent/tests/fixtures/subgraph_cases.json" backend/ontology/engine/testdata/subgraph_cases.json
  echo "backend/ontology/engine/testdata/subgraph_cases.json copied from $ONTOLOGY_REPO"
  cp "$ONTOLOGY_REPO/crates/heal/tests/fixtures/confined_cases.json" tests/unit/__fixtures__/confined_cases.json
  echo "tests/unit/__fixtures__/confined_cases.json copied from $ONTOLOGY_REPO"
fi
cp backend/ontology/engine/testdata/subgraph_cases.json tests/unit/__fixtures__/subgraph-cases.json
echo "contract/foundry.swagger.json, contract/directory.swagger.json, contract/audit-actions.json, tests/unit/__fixtures__/subgraph-cases.json and contract/ontology_agent ($(cat contract/ontology_agent/VERSION)) copied from backend/"
if [ -z "${WFE_REPO:-}" ]; then
  echo "contract/wfe.swagger.json kept: WFE_REPO is not set"
  exit 0
fi
ref=${WFE_REF:-origin/dev}
git -C "$WFE_REPO" show "$ref:backend/pb/gen/openapiv2/helix/wfe/v1/wfe.swagger.json" >contract/wfe.swagger.json
git -C "$WFE_REPO" rev-parse "$ref" >contract/wfe.swagger.ref
node scripts/trim-wfe-contract.mjs
echo "contract/wfe.swagger.json synced from $ref ($(cat contract/wfe.swagger.ref))"
