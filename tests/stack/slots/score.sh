# usage (in a slot, /work, after a sync and a vendor): sh tests/stack/slots/score.sh [keep]
# The gate scoring of the recordings in the tree: go test of the recorded detectors, findings-eval replay and gates, the swarm
# eval and precision (the last two and the drafts rows call the model provider: about $0.30). Output in /logs/score-<keep>/.
. "$(dirname "$0")/env.sh"
keep=${1:-score}
out=/logs/score-$keep; rm -rf "$out"; mkdir -p "$out"
cd backend
step build go build -o /logs/findings-eval ./cmd/findings-eval || exit 1
step detect sh -c "go test ./findings -run TestDetectRecorded -v -count=1 2>&1 | grep -v '^=== ' | cut -c1-300 > $out/detect.txt"
step replay sh -c "/logs/findings-eval replay > $out/replay.txt 2>&1"
export FOUNDRY_AI_PROVIDER=anthropic FOUNDRY_AI_ASK_MODEL=claude-sonnet-5-5 FOUNDRY_AI_VERIFY_MODEL=claude-sonnet-5-5
(set -a; . /etc/decision-discovery/ai.env; set +a; export FOUNDRY_AI_API_KEY=$ANTHROPIC_API_KEY
 step gates sh -c "/logs/findings-eval gates > $out/gates.txt 2>&1"
 step swarm sh -c "/logs/findings-eval swarm --out $out/swarm-findings.json --trace $out/swarm.trace > $out/swarm.txt 2>&1"
 step precision sh -c "/logs/findings-eval precision --findings $out/swarm-findings.json > $out/precision.txt 2>&1")
echo "results in $out"; grep -a -E "pass,|fail" "$out/gates.txt" | tail -3
