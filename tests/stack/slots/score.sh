# usage (in a slot, /work, after a sync and a vendor): sh tests/stack/slots/score.sh [keep]
# The gate scoring of the recordings in the tree: go test of the recorded detectors, findings-eval replay and gates, the swarm
# eval and precision (the last two and the drafts rows call the model provider: about $0.30). Output in /logs/score-<keep>/.
. "$(dirname "$0")/env.sh"
keep=${1:-score}
out=/logs/score-$keep; rm -rf "$out"; mkdir -p "$out"
# the gates' lead-lifecycle test needs a MySQL: a private one for this run, on a port no stack uses
docker rm -f score-mysql >/dev/null 2>&1
docker run -d --name score-mysql -p 127.0.0.1:13307:3306 --tmpfs /var/lib/mysql:rw,size=4g -e MYSQL_ROOT_PASSWORD=helix \
  -e MYSQL_DATABASE=helix_provision_test -e MYSQL_USER=helix -e MYSQL_PASSWORD=helix mysql:8.0.46 \
  --default-authentication-plugin=mysql_native_password --character-set-server=utf8mb4 --collation-server=utf8mb4_unicode_ci >/dev/null
trap 'docker rm -f score-mysql >/dev/null 2>&1' EXIT
export HELIX_TEST_ROOT_DSN='root:helix@tcp(127.0.0.1:13307)/'
export HELIX_TEST_DSN='helix:helix@tcp(127.0.0.1:13307)/helix_provision_test?parseTime=true&multiStatements=true'
for _ in $(seq 60); do docker exec score-mysql mysqladmin ping -h 127.0.0.1 -uhelix -phelix >/dev/null 2>&1 && break; sleep 2; done
cd backend
step build go build -o /logs/findings-eval ./cmd/findings-eval || exit 1
step detect sh -c "go test ./findings -run TestDetectRecorded -v -count=1 2>&1 | grep -v '^=== ' | cut -c1-300 > $out/detect.txt"
replay() {
  # the two Acme paths' recordings carry the same file names: an output is named by its directory too
  for r in findings/testdata/acme/*.json findings/testdata/acme-model/*.json findings/testdata/vc/*.json; do
    [ -f "$r" ] || continue
    o="$out/replay.$(basename "$(dirname "$r")").$(basename "$r").txt"
    /logs/findings-eval replay --recording "$r" > "$o" 2>&1
    echo "$r: $(grep -a -c '^true ' "$o") of $(grep -a -c -E '^(true|false) ' "$o") signals verified"
  done > "$out/replay.txt"
}
step replay replay
export FOUNDRY_AI_PROVIDER=anthropic FOUNDRY_AI_ASK_MODEL=claude-sonnet-5-5 FOUNDRY_AI_VERIFY_MODEL=claude-sonnet-5-5
(set -a; . /etc/decision-discovery/ai.env; set +a; export FOUNDRY_AI_API_KEY=$ANTHROPIC_API_KEY
 step gates sh -c "/logs/findings-eval gates > $out/gates.txt 2>&1"
 step swarm sh -c "/logs/findings-eval swarm --out $out/swarm-findings.json --trace $out/swarm.trace > $out/swarm.txt 2>&1"
 step precision sh -c "/logs/findings-eval precision --findings $out/swarm-findings.json > $out/precision.txt 2>&1")
echo "results in $out"; grep -a -E "pass,|fail" "$out/gates.txt" | tail -3
