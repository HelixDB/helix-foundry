# usage (in a slot, /work): sh tests/stack/slots/record.sh <acme|vc> <none|model> <keep> [findings-record.sh arguments, --scale 5k, --snapshots vc+7d, --runs 2]
# One findings recording on the slot's stack (scripts/findings-record.sh), with the stored proofs saved verbatim beside the
# recorder's dump (proofwatch.sh) and the foundry log kept. Keeps dump, testdata and log in /logs/keep-<keep>. Exit status is
# the recorder's; when the recorder's own assembling failed but its dump is complete, `~/slots/assemble` finishes it on the host.
. "$(dirname "$0")/env.sh"
fixture=$1; ai=$2; keep=$3; shift 3
dump=test-results/findings-record
mkdir -p "$dump"
sh tests/stack/slots/proofwatch.sh "$dump" &
# the log is followed once the container runs: following one that compose has only created ends at once with nothing
(until [ "$(docker inspect -f '{{.State.Running}}' helix-foundry-stack-foundry-1 2>/dev/null)" = true ]; do sleep 2; done
 docker logs -f --timestamps helix-foundry-stack-foundry-1 > "/logs/foundry-$keep.log" 2>&1) &
marker=/tmp/record-start-$keep; touch "$marker"
t0=$(date +%s); echo "=== record $keep start $(date -u +%H:%MZ)"
if [ "$ai" = model ]; then with_key sh scripts/findings-record.sh --fixture "$fixture" --ai model "$@"; rc=$?
else sh scripts/findings-record.sh --fixture "$fixture" "$@"; rc=$?; fi
echo "=== record $keep rc=$rc wall=$(($(date +%s) - t0))s end $(date -u +%H:%MZ)"
pkill -f proofwatch.sh
d=/logs/keep-$keep; rm -rf "$d"; mkdir -p "$d"
cp -r "$dump" "$d/findings-record"; cp -r backend/findings/testdata "$d/testdata"
# what this recording wrote, so a pull takes those files and no other copy of the slot's tree overwrites another recording's
(cd backend/findings/testdata && find . -type f -newer "$marker" | sed 's|^\./||') > "$d/written.txt"
[ -e "$dump/index.json" ] && echo "dump complete: $d/findings-record (index.json present)"
echo "kept $d"
exit $rc
