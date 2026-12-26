#!/bin/sh
# Runs tests/stack against a fresh local stack on this machine: wipes the
# stack's volumes (its secrets too), starts it as a fresh clone does, with
# nothing set up, plus the sample database, waits for the site, then runs
# the suite in Playwright's image on the host network, its results in
# test-results/stack. It stops the stack when it ends, and keeps that run's
# volumes to look into until the next run wipes them. It runs the site and
# foundry built from source,
# helix-foundry/{site,foundry}:local (it builds foundry's from backend/
# first; Compose builds the site's when it is missing), and the release's
# ontology agent, whose source is not here. FOUNDRY_SITE_IMAGE, FOUNDRY_IMAGE
# and FOUNDRY_AGENT_IMAGE run others as they are. Without models it bills
# nothing, and finds none on this machine (FOUNDRY_AI_PROVIDER=none):
#   FOUNDRY_STACK_MODELS=1  Claude is the install's provider, on the
#                           ANTHROPIC_API_KEY of this shell;
#   FOUNDRY_STACK_OLLAMA=1  Ollama in Docker (the ollama profile) with
#                           FOUNDRY_STACK_OLLAMA_MODEL (the install's default
#                           model unless set), on the GPUs with
#                           FOUNDRY_STACK_GPU=1, which the suite chooses in
#                           Settings › AI models. Its models stay in the volume
#                           helix-foundry-stack-ollama between runs;
#   FOUNDRY_STACK_BEDROCK=1 Amazon Bedrock is the install's provider: the
#                           long-term key FOUNDRY_BEDROCK_API_KEY in
#                           FOUNDRY_BEDROCK_REGION, else both read from the
#                           connector tests' secret in Secrets Manager
#                           (foundry-connector-tests/bedrock, us-west-1), with
#                           Claude Sonnet drafting, asking and verifying and
#                           Claude Haiku extracting.
# FOUNDRY_STACK_SUBGRAPHS=1 runs only tests/stack/subgraph-reload.spec.ts,
# which needs a provider: the sample company split into subgraphs, with
# foundry.ontology.split_subgraphs and foundry.graph.remap_in_place on
# (tests/stack/subgraphs.yaml), in two runs of the suite around a change to
# the sample's invoices and usage, which this script makes in its database.
# FOUNDRY_STACK_ACCESS=1 runs only tests/stack/zz-subgraph-access.spec.ts,
# which needs a provider too: the sample split, its subgraphs granted to
# service credentials and read through them, in phases around a restart of
# foundry with foundry.ontology.split_subgraphs off, with the grant tables'
# rows counted where a version change must leave them as they are and after a
# credential is revoked.
set -eu
cd "$(dirname "$0")/../.."
# Its own project, so wiping its volumes never touches an installation. The
# two would share ports 3000, 8081 and 8333, so it refuses to run beside one.
if docker compose ls -q | grep -qx helix-foundry; then
  echo "Helix Foundry is running here (project helix-foundry); stop it first." >&2
  exit 1
fi
# The site and foundry from source unless FOUNDRY_*IMAGE names others; the
# agent is local/compose.yaml's unless FOUNDRY_AGENT_IMAGE names one.
export FOUNDRY_SITE_IMAGE="${FOUNDRY_SITE_IMAGE:-helix-foundry/site:local}"
if [ -z "${FOUNDRY_IMAGE:-}" ]; then
  export FOUNDRY_IMAGE=helix-foundry/foundry:local
  docker build -t "$FOUNDRY_IMAGE" backend
fi
compose="docker compose -p helix-foundry-stack -f local/compose.yaml -f tests/stack/compose.yaml"
if [ -n "${FOUNDRY_STACK_SUBGRAPHS:-}${FOUNDRY_STACK_ACCESS:-}" ]; then
  compose="$compose -f tests/stack/subgraphs.yaml"
fi
# Ollama's profile, overriding local/.env's.
export COMPOSE_PROFILES=
if [ -n "${FOUNDRY_STACK_OLLAMA:-}" ]; then
  export COMPOSE_PROFILES=ollama \
    FOUNDRY_OLLAMA_MODEL="${FOUNDRY_STACK_OLLAMA_MODEL:-qwen3.5:4b}" \
    FOUNDRY_OLLAMA_DIGEST=
  compose="$compose -f tests/stack/ollama.yaml"
  if [ -n "${FOUNDRY_STACK_GPU:-}" ]; then
    compose="$compose -f local/compose.gpu.yaml"
  fi
  docker volume create helix-foundry-stack-ollama >/dev/null
fi
# The install's AI provider, overriding local/.env's if there is one: none
# without models, so drafts and uploads wait for one, nothing is billed, and
# nothing on this machine (an Ollama, a key in this shell) is found instead;
# with FOUNDRY_STACK_MODELS=1, Claude with the ANTHROPIC_API_KEY of this
# shell; with FOUNDRY_STACK_BEDROCK=1, Bedrock. Either way none of another
# kind's fields from local/.env, which Foundry refuses for Claude.
if [ -n "${FOUNDRY_STACK_BEDROCK:-}" ]; then
  if [ -z "${FOUNDRY_BEDROCK_API_KEY:-}" ]; then
    bedrock=$(aws secretsmanager get-secret-value --region us-west-1 \
      --secret-id foundry-connector-tests/bedrock --query SecretString --output text)
    FOUNDRY_BEDROCK_API_KEY=$(printf '%s' "$bedrock" | jq -r .api_key)
    FOUNDRY_BEDROCK_REGION="${FOUNDRY_BEDROCK_REGION:-$(printf '%s' "$bedrock" | jq -r .region)}"
    unset bedrock
  fi
  export FOUNDRY_AI_PROVIDER=bedrock \
    FOUNDRY_AI_API_KEY="$FOUNDRY_BEDROCK_API_KEY" \
    FOUNDRY_AI_REGION="${FOUNDRY_BEDROCK_REGION:?FOUNDRY_STACK_BEDROCK needs FOUNDRY_BEDROCK_REGION}" \
    FOUNDRY_AI_DRAFT_MODEL=us.anthropic.claude-sonnet-5-5 FOUNDRY_AI_ASK_MODEL=us.anthropic.claude-sonnet-5-5 \
    FOUNDRY_AI_EXTRACT_MODEL=us.anthropic.claude-haiku-5-5 FOUNDRY_AI_VERIFY_MODEL=us.anthropic.claude-sonnet-5-5 \
    FOUNDRY_AI_MODEL= FOUNDRY_AI_BASE_URL= FOUNDRY_AI_ENDPOINT= FOUNDRY_AI_API= \
    FOUNDRY_AI_CONTEXT_TOKENS=
elif [ -n "${FOUNDRY_STACK_MODELS:-}" ]; then
  export FOUNDRY_AI_PROVIDER=anthropic \
    FOUNDRY_AI_API_KEY="${ANTHROPIC_API_KEY:?FOUNDRY_STACK_MODELS needs ANTHROPIC_API_KEY}" \
    FOUNDRY_AI_DRAFT_MODEL=claude-opus-5-5 FOUNDRY_AI_ASK_MODEL=claude-sonnet-5-5 \
    FOUNDRY_AI_EXTRACT_MODEL=claude-haiku-5-5 FOUNDRY_AI_VERIFY_MODEL=claude-sonnet-5-5 \
    FOUNDRY_AI_BASE_URL= FOUNDRY_AI_REGION= FOUNDRY_AI_ENDPOINT= FOUNDRY_AI_API= \
    FOUNDRY_AI_CONTEXT_TOKENS=
else
  export FOUNDRY_AI_PROVIDER=none \
    FOUNDRY_AI_API_KEY= FOUNDRY_AI_MODEL= FOUNDRY_AI_DRAFT_MODEL= FOUNDRY_AI_ASK_MODEL= \
    FOUNDRY_AI_EXTRACT_MODEL= FOUNDRY_AI_VERIFY_MODEL= \
    FOUNDRY_AI_BASE_URL= FOUNDRY_AI_REGION= FOUNDRY_AI_ENDPOINT= FOUNDRY_AI_API= \
    FOUNDRY_AI_CONTEXT_TOKENS=
fi
# Its own secrets and port, as a fresh clone's: init-secrets would otherwise
# write a real install's token, from this shell or an old local/.env, into the
# volumes this run keeps, and the suite looks for the MCP on 8081.
export FOUNDRY_LOCAL_TOKEN= FOUNDRY_S3_SECRET= FOUNDRY_MYSQL_PASSWORD= FOUNDRY_CONNECTOR_KEY= \
  FOUNDRY_MCP_PORT=
# With the profile on, so a last run's Ollama goes too. This also takes back
# the ports of a run that was killed before it could stop.
COMPOSE_PROFILES=ollama $compose down -v --remove-orphans
# Stop this run's containers however it ends, keeping its volumes and its exit
# status. A shell runs its EXIT trap on a signal only if a trap for that signal
# exits (dash, /bin/sh on Linux).
trap 'status=$?; trap - EXIT; COMPOSE_PROFILES=ollama $compose down --remove-orphans || true; exit $status' EXIT
trap 'exit 130' INT
trap 'exit 143' TERM
$compose up -d --wait
# The test runner receives the disposable install's token through its environment,
# never its command line, logs or checkout.
FOUNDRY_STACK_OWNER_TOKEN=$($compose exec -T foundry cat /secrets/site-token)
export FOUNDRY_STACK_OWNER_TOKEN
# The suite's Ollama needs its model pulled and loaded, which --wait doesn't
# wait for.
if [ -n "${FOUNDRY_STACK_OLLAMA:-}" ]; then
  $compose wait ollama-pull
fi
# The checkout is copied in, without its node_modules: the container installs
# its own (Linux binaries, its own store) and never writes to this one but for
# the results, as this user.
# Playwright clears its output directory first, which it can't do to a mount
# point it doesn't own the parent of: the mount is the parent.
mkdir -p test-results
# suite PHASE [FILE...]: the suite, or FILEs of it, with
# FOUNDRY_STACK_SUBGRAPHS_PHASE=PHASE (empty: the subgraph suite skips),
# its results in test-results/stack, or test-results/stack-PHASE.
suite() {
  phase=$1
  shift
  docker run --rm --network host --user "$(id -u):$(id -g)" -e HOME=/tmp \
    -v "$PWD":/src:ro -v "$PWD/test-results":/out \
    -e FOUNDRY_STACK_OWNER_TOKEN -e FOUNDRY_INTEGRATION_URL=http://localhost:8081 \
    -e FOUNDRY_URL=http://localhost:3000 -e FOUNDRY_STACK_MODELS="${FOUNDRY_STACK_MODELS:-}" \
    -e FOUNDRY_STACK_OWN_KEY="${FOUNDRY_STACK_MODELS:+${ANTHROPIC_API_KEY:-}}" \
    -e FOUNDRY_STACK_OLLAMA_MODEL="${FOUNDRY_STACK_OLLAMA:+$FOUNDRY_OLLAMA_MODEL}" \
    -e FOUNDRY_STACK_SUBGRAPHS_PHASE="$phase" \
    mcr.microsoft.com/playwright:v1.62.0-noble \
    sh -c 'mkdir /tmp/site && tar -C /src --exclude=./node_modules --exclude="./.next*" --exclude=./test-results -cf - . | tar -C /tmp/site -xf - &&
      cd /tmp/site && corepack pnpm install --frozen-lockfile --silent &&
      corepack pnpm exec playwright test -c playwright.stack.config.ts --output "/out/stack${FOUNDRY_STACK_SUBGRAPHS_PHASE:+-$FOUNDRY_STACK_SUBGRAPHS_PHASE}" "$@"' \
    suite "$@"
}
if [ -n "${FOUNDRY_STACK_ACCESS:-}" ]; then
  access=tests/stack/zz-subgraph-access.spec.ts
  # count SQL: the install's store, as foundry's user.
  count() {
    $compose exec -T mysql sh -c 'mysql -N -uhelix -p"$(cat /secrets/mysql-password)" helix -e "$0" 2>/dev/null' "$1"
  }
  rows() {
    count "SELECT (SELECT COUNT(*) FROM foundry_access_subgraph_grants), (SELECT COUNT(*) FROM foundry_access_grants)"
  }
  suite access-split "$access"
  suite access-grant "$access"
  FOUNDRY_STACK_SPLIT=false $compose up -d --wait foundry
  suite access-off "$access"
  FOUNDRY_STACK_SPLIT=true $compose up -d --wait foundry
  suite access-on "$access"
  before=$(rows)
  suite access-move "$access"
  after=$(rows)
  if [ "$before" != "$after" ]; then
    echo "moving a table between subgraphs changed the grant tables: $before, then $after" >&2
    exit 1
  fi
  suite access-unsplit "$access"
  suite access-delete "$access"
  revoked=$(jq -r .k.id test-results/l6-state.json)
  left=$(count "SELECT COUNT(*) FROM foundry_access_subgraph_grants WHERE principal_id = '$revoked'")
  if [ "$left" != 0 ]; then
    echo "the revoked credential still holds $left subgraph grants" >&2
    exit 1
  fi
  echo "grant tables (subgraph, source): $before before the move and after it; the revoked credential holds 0"
  exit 0
fi
if [ -z "${FOUNDRY_STACK_SUBGRAPHS:-}" ]; then
  suite ""
  exit 0
fi
# The subgraph suite: the sample loaded and split, then its invoices and
# usage changed at the source (three unpaid invoices paid, one month's
# active users one more), then the rest, which syncs and reloads them.
suite split tests/stack/subgraph-reload.spec.ts
$compose exec -T acme-db psql -U acme -d acme -v ON_ERROR_STOP=1 -c "
  UPDATE invoices SET status = 'paid', paid_on = due_on
    WHERE invoice_id IN (SELECT invoice_id FROM invoices WHERE status <> 'paid' ORDER BY invoice_id LIMIT 3);
  UPDATE product_usage SET active_users = active_users + 1
    WHERE (account_id, month) = (SELECT account_id, month FROM product_usage ORDER BY account_id, month LIMIT 1);"
suite reload tests/stack/subgraph-reload.spec.ts
