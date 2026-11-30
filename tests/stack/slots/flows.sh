# usage (in a slot, /work): sh tests/stack/slots/flows.sh [flow...]   flows: full press excluded dbdown upgrade models (default all)
# One stack flow after another, each on a fresh stack (run.sh), every step timed. Needs the slot's images; models bills.
. "$(dirname "$0")/env.sh"
set -- ${@:-full press excluded dbdown upgrade models}
for f in "$@"; do
  case "$f" in
    full) step full-noai sh tests/stack/run.sh ;;
    press) FOUNDRY_STACK_PRESS=1 step press sh tests/stack/run.sh ;;
    excluded) FOUNDRY_STACK_EXCLUDED=1 step excluded sh tests/stack/run.sh ;;
    dbdown) FOUNDRY_STACK_DBDOWN=1 step dbdown sh tests/stack/run.sh ;;
    upgrade) FOUNDRY_STACK_UPGRADE_FROM=ghcr.io/helixdb/helixdb:v0.0.18 step upgrade sh tests/stack/run.sh ;;
    models) FOUNDRY_STACK_MODELS=1 FOUNDRY_STACK_SPEC=findings-models.spec.ts with_key step models sh tests/stack/run.sh ;;
    *) echo "unknown flow: $f" >&2; exit 2 ;;
  esac
done
