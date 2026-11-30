# Sourced inside a slot (sh, /work): the images a stack job runs, and `step`, which times one command.
# FINAL_TAG names the foundry and site images to run (default stack, the slot's own tags); FOUNDRY_AGENT_IMAGE the agent.
tag=${FINAL_TAG:-stack}
export FOUNDRY_IMAGE=helix-foundry/foundry:$tag FOUNDRY_SITE_IMAGE=helix-foundry/site:$tag \
  FOUNDRY_HELIX_IMAGE=dd/helixdb:aggregate-fold FOUNDRY_AGENT_IMAGE=${FOUNDRY_AGENT_IMAGE:-dd/ontology-agent:findings-reads}
export PATH=$PATH:/usr/local/go/bin GOFLAGS=-mod=vendor GOTOOLCHAIN=local CGO_ENABLED=0 GOCACHE=/logs/gocache
unset FINDINGS_RECORD_SAME_LOAD ANTHROPIC_API_KEY
step() {
  n=$1; shift
  t0=$(date +%s); echo "=== STEP $n start $(date -u +%H:%MZ)"
  "$@"; rc=$?
  echo "=== STEP $n rc=$rc wall=$(($(date +%s) - t0))s end $(date -u +%H:%MZ)"
  return $rc
}
# with_key runs a command with the model provider's key in its environment, never printed.
with_key() { ( set -a; . /etc/decision-discovery/ai.env; set +a; "$@" ); }
