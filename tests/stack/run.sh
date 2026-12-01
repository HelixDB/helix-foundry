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
#                           helix-foundry-stack-ollama between runs.
#   FOUNDRY_STACK_EXCLUDED=1    the install's provider is an Ollama that nothing serves (the server is never called:
#                               findings leaves such a provider out from its kind alone): runs
#                               tests/stack/findings-excluded.spec.ts alone.
#   FOUNDRY_STACK_DBDOWN=1      the database stopping: tests/stack/findings-dbdown.spec.ts alone, in three phases (the
#                               sample loaded; HelixDB stopped while a findings run is asked for; HelixDB started again).
#   FOUNDRY_STACK_PRESS=1       the fund's memos and press: tests/stack/findings-press.spec.ts alone. The whole suite
#                               runs it too (it deletes the ontologies it made, so that zz-integrations.spec.ts finds
#                               no sample's ontology to accept the Acme upload it expects refused); this runs it by
#                               itself, and with FOUNDRY_STACK_MODELS=1 it records the fund's shipped extraction.
# The upgrade of a Foundry volume to this build's HelixDB:
#   FOUNDRY_STACK_UPGRADE_FROM=<image>  starts the stack on that HelixDB image (a release, as local/compose.yaml pins it
#                               before a bump), runs tests/stack/upgrade.spec.ts before, stops the stack, starts the
#                               same volumes on the HelixDB image of FOUNDRY_HELIX_IMAGE (or the compose file's) and
#                               runs it after: the loaded sample must answer the same and its findings run.
# For the findings recording (scripts/findings-record.sh), which runs only
# its own spec and reads the stack's MySQL while it runs:
#   FOUNDRY_STACK_SPEC=<file>   runs that spec of tests/stack alone, with no other project (stack.spec.ts, which the
#                               whole suite runs first, is left out);
#   FOUNDRY_STACK_GREP=<title>  with it, only the tests whose title matches;
#   FOUNDRY_STACK_PROFILES=...  the compose profiles it starts: eval, the planted Acme and VC databases the findings
#                               specs read (acme-eval-db, vc-db), unless set, even to nothing;
#   FOUNDRY_STACK_PASS=A,B      passes those environment variables to the suite
#                               (FINDINGS_RECORD, FINDINGS_RECORD_RUNS, ...).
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
if [ -n "${FOUNDRY_STACK_DBDOWN:-}" ]; then
  export FOUNDRY_STACK_SPEC=findings-dbdown.spec.ts
fi
if [ -n "${FOUNDRY_STACK_PRESS:-}" ]; then
  export FOUNDRY_STACK_SPEC=findings-press.spec.ts
fi
if [ -n "${FOUNDRY_STACK_UPGRADE_FROM:-}" ]; then
  # the stack starts on the old image; the new one is the compose file's own or FOUNDRY_HELIX_IMAGE as given
  upgrade_to="${FOUNDRY_HELIX_IMAGE:-}"
  export FOUNDRY_HELIX_IMAGE="$FOUNDRY_STACK_UPGRADE_FROM"
  export FOUNDRY_STACK_SPEC=upgrade.spec.ts
fi
compose="docker compose -p helix-foundry-stack -f local/compose.yaml -f tests/stack/compose.yaml"
# Ollama's profile, overriding local/.env's.
profiles="${FOUNDRY_STACK_PROFILES-eval}"
export COMPOSE_PROFILES="$profiles"
if [ -n "${FOUNDRY_STACK_OLLAMA:-}" ]; then
  export COMPOSE_PROFILES="ollama${profiles:+,$profiles}" \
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
# shell. Either way none of another kind's fields from local/.env, which
# Foundry refuses for Claude.
if [ -n "${FOUNDRY_STACK_EXCLUDED:-}" ]; then
  export FOUNDRY_AI_PROVIDER=ollama FOUNDRY_AI_BASE_URL=http://127.0.0.1:11434 FOUNDRY_AI_MODEL=excluded-server \
    FOUNDRY_AI_API_KEY= FOUNDRY_AI_DRAFT_MODEL= FOUNDRY_AI_ASK_MODEL= FOUNDRY_AI_EXTRACT_MODEL= FOUNDRY_AI_VERIFY_MODEL= \
    FOUNDRY_AI_REGION= FOUNDRY_AI_ENDPOINT= FOUNDRY_AI_API= FOUNDRY_AI_CONTEXT_TOKENS=
  FOUNDRY_STACK_SPEC=findings-excluded.spec.ts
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
COMPOSE_PROFILES=ollama,eval $compose down -v --remove-orphans
# Stop this run's containers however it ends, keeping its volumes and its exit
# status. A shell runs its EXIT trap on a signal only if a trap for that signal
# exits (dash, /bin/sh on Linux).
trap 'status=$?; trap - EXIT; COMPOSE_PROFILES=ollama,eval $compose down --remove-orphans || true; exit $status' EXIT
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
# Environment variables named by FOUNDRY_STACK_PASS reach the suite as they are.
pass=""
for name in $(printf '%s' "${FOUNDRY_STACK_PASS:-}" | tr ',' ' '); do
  pass="$pass -e $name"
done
suite() {
  # shellcheck disable=SC2086
docker run --rm -e FOUNDRY_STACK_PHASE="${1:-}" --network host --user "$(id -u):$(id -g)" -e HOME=/tmp \
    -v "$PWD":/src:ro -v "$PWD/test-results":/out \
    -e FOUNDRY_STACK_OWNER_TOKEN -e FOUNDRY_INTEGRATION_URL=http://localhost:8081 \
    -e FOUNDRY_URL=http://localhost:3000 -e FOUNDRY_STACK_MODELS="${FOUNDRY_STACK_MODELS:-}" -e FOUNDRY_STACK_EXCLUDED="${FOUNDRY_STACK_EXCLUDED:-}" -e FOUNDRY_STACK_DBDOWN="${FOUNDRY_STACK_DBDOWN:-}" -e FOUNDRY_STACK_PRESS="${FOUNDRY_STACK_PRESS:-}" \
    -e FOUNDRY_STACK_OWN_KEY="${FOUNDRY_STACK_MODELS:+${ANTHROPIC_API_KEY:-}}" \
    -e FOUNDRY_STACK_OLLAMA_MODEL="${FOUNDRY_STACK_OLLAMA:+$FOUNDRY_OLLAMA_MODEL}" $pass \
    mcr.microsoft.com/playwright:v1.62.0-noble \
    sh -c 'mkdir /tmp/site && tar -C /src --exclude=./node_modules --exclude="./.next*" --exclude=./test-results -cf - . | tar -C /tmp/site -xf - &&
      cd /tmp/site && corepack pnpm install --frozen-lockfile --silent &&
      corepack pnpm exec playwright test -c playwright.stack.config.ts --output /out/stack "$@"' sh ${FOUNDRY_STACK_SPEC:+--no-deps "tests/stack/$FOUNDRY_STACK_SPEC"} ${FOUNDRY_STACK_GREP:+-g "$FOUNDRY_STACK_GREP"}
}
if [ -n "${FOUNDRY_STACK_DBDOWN:-}" ]; then
  suite up
  $compose stop helix
  suite down
  $compose up -d --wait helix
  suite back
else
  suite ${FOUNDRY_STACK_UPGRADE_FROM:+before}
fi
if [ -n "${FOUNDRY_STACK_UPGRADE_FROM:-}" ]; then
  $compose stop
  if [ -n "$upgrade_to" ]; then export FOUNDRY_HELIX_IMAGE="$upgrade_to"; else unset FOUNDRY_HELIX_IMAGE; fi
  $compose up -d --wait
  suite after
fi
