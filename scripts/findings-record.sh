#!/bin/sh
# Records the findings fixtures' answers into backend/findings/testdata/{acme,acme-model,vc}: runs tests/stack/findings-record.spec.ts
# on a fresh local stack (tests/stack/run.sh, whose images must exist: it builds foundry's from backend/ and takes the
# site's and the agent's as they are), dumps what the worker measured and published from the stack's MySQL at each phase
# the spec signals, and assembles the recordings with `findings-eval record`. The detectors and the gate replay them in
# `go test ./findings` (detect_recorded_test.go) and `findings-eval gates`.
#
#   scripts/findings-record.sh                    acme and vc, the no-AI path
#   scripts/findings-record.sh --ai model         the model path: needs ANTHROPIC_API_KEY in this shell (never printed); its Acme
#                                                 recording goes to testdata/acme-model, the no-AI one stays in testdata/acme
#   scripts/findings-record.sh --fixture vc --scale 5k
#                                                 the 5k fund (node scripts/vc-fund.mjs --scale 5k first): the passes the plan's
#                                                 row counts, ⌈hits/20⌉ of them, each a phase of its own (the spec reads the hits)
#   FINDINGS_RECORD_SAME_LOAD=1 scripts/findings-record.sh --fixture acme
#                                                 each further run of an Acme snapshot is another run of the load the first
#                                                 made, not a new load of the same data: the same state a run measures, fewer loads
#   scripts/findings-record.sh --fixture vc --runs 2
#                                                 the loads a snapshot is recorded after (default 4 for Acme, 3 for the fund,
#                                                 and ⌈hits/20⌉ - 2 = 6 for the 5k fund): all the fund's runs fall on one day of the workspace's
#                                                 20,000 background Helix requests, and three a snapshot can pass it
#                                                 FINDINGS_RECORD_RUNS (and so --runs) at 5k replaces the loops the hits give
#                                                 (⌈hits/20⌉ - 2): it bypasses that derivation and is for a short try only
#   FINDINGS_RECORD_CONFIRM_FIRST=V6|V7 scripts/findings-record.sh --ai model --fixture vc
#                                                 the model path confirms that planted variant first (default: the order the
#                                                 hunter proposed them); the other is then tried and, if the criteria have no room,
#                                                 refused and recorded in the index as unconfirmed with its reason
#   scripts/findings-record.sh --fixture vc --snapshots vc+7d
#                                                 only these snapshots of the fund (vc, vc+7d, vc+14d, comma separated), each
#                                                 recorded as its own run of the recorder: a workspace's day is 20,000 requests
#                                                 and one recorder's three snapshots need more, so each runs in a stack of its own
#   scripts/findings-record.sh --check            records again and writes nothing: exit 1 when a recording differs
#   scripts/findings-record.sh --dry-run          checks the inputs and prints what it would run, starting nothing
#
# Each recording also holds the catalogue the worker plans from, which the recorder asks the ontology agent for over the
# last load's version (the agent of FOUNDRY_AGENT_IMAGE, run from its image, or the binary FINDINGS_RECORD_ENGINE names): source gaps, coverage and freshness
# replay against it.
#
# Idempotent: it wipes the stack's volumes as run.sh does, rewrites every recording it makes from scratch, and a run on the
# same data makes the same files (loads and versions are named by their order, not their ids). The Acme ontology is pinned
# to the anchor day (an ontology with a sample generation is asked as of 2026-10-27); the VC one is asked on the day of the
# run until the worker takes a pinned day, so a VC recording carries that day and --check compares it too.
set -eu
cd "$(dirname "$0")/.."

fixture=all
ai=none
scale=400
runs_arg=
snaps_arg=
check=
dry=
while [ $# -gt 0 ]; do
  case "$1" in
    --fixture) fixture=$2; shift ;;
    --ai) ai=$2; shift ;;
    --scale) scale=$2; shift ;;
    --runs) runs_arg=$2; shift ;;
    --snapshots) snaps_arg=$2; shift ;;
    --check) check=--check ;;
    --dry-run) dry=1 ;;
    -h|--help) sed -n '2,/^set -eu/p' "$0" | sed '$d' | sed 's/^# \{0,1\}//'; exit 0 ;;
    *) echo "unknown argument: $1" >&2; exit 64 ;;
  esac
  shift
done
case "$fixture" in acme|vc|all) ;; *) echo "--fixture is acme, vc or all" >&2; exit 64 ;; esac
case "$ai" in none|model) ;; *) echo "--ai is none or model" >&2; exit 64 ;; esac
case "$scale" in 400|5k) ;; *) echo "--scale is 400 or 5k" >&2; exit 64 ;; esac
case "$snaps_arg" in ''|vc|vc+7d|vc+14d|vc,vc+7d|vc,vc+14d|vc+7d,vc+14d|vc,vc+7d,vc+14d) ;; *) echo "--snapshots is some of vc, vc+7d, vc+14d, comma separated, in that order" >&2; exit 64 ;; esac
[ -n "$snaps_arg" ] && [ "$scale" = 5k ] && { echo "--snapshots: the 5k fund has only its base snapshot" >&2; exit 64; }
case "$runs_arg" in ''|[1-9]) ;; *) echo "--runs is 1 to 9" >&2; exit 64 ;; esac
case "${FINDINGS_RECORD_CONFIRM_FIRST:-}" in ''|V6|V7) ;; *) echo "FINDINGS_RECORD_CONFIRM_FIRST is V6 or V7" >&2; exit 64 ;; esac
[ "$scale" = 5k ] && [ "$fixture" = all ] && fixture=vc
fixtures=$fixture
[ "$fixture" = all ] && fixtures="acme vc"

# What a run needs. A dry run says what is missing and goes on; a real one stops.
missing=
need() { [ -e "$1" ] || { echo "missing: $1 ($2)" >&2; missing=1; }; }
need local/acme/eval/anchor.sql "node scripts/sample-company.mjs --plant"
need local/acme/eval/anchor+7d.sql "node scripts/sample-company.mjs --plant"
need local/acme/eval/eval-v1.json "node scripts/sample-company.mjs --plant"
need tests/findings/vc/vc.sql "node scripts/vc-fund.mjs"
need tests/findings/vc/planted.json "node scripts/vc-fund.mjs"
need backend/sample/vc.json "node scripts/vc-fund.mjs"
if [ "$scale" = 5k ]; then need tests/findings/vc/5k/vc.sql "node scripts/vc-fund.mjs --scale 5k"; fi
if [ "$ai" = model ] && [ -z "${ANTHROPIC_API_KEY:-}" ]; then
  echo "missing: ANTHROPIC_API_KEY in this shell, which --ai model gives the stack as its provider" >&2
  missing=1
fi
[ -z "$dry" ] && for tool in docker go; do
  command -v "$tool" >/dev/null 2>&1 || { echo "missing: $tool" >&2; missing=1; }
done
if [ -n "$missing" ] && [ -z "$dry" ]; then exit 1; fi

# The directory the spec and this script meet in: run.sh mounts test-results as the container's /out.
dump=${FINDINGS_RECORD_DUMP_DIR:-test-results/findings-record}

# dump_phase writes the measures, findings, runs and goals of an ontology, as JSON lines, at the state the spec waits in.
dump_phase() {
  phase=$1
  ont=$(sed -n 's/.*"ontologyId":"\([^"]*\)".*/\1/p' "$dump/$phase.ready")
  # FINDINGS_RECORD_MYSQL is a command that reads SQL on stdin and writes its rows as `mysql -N -B --raw` does: a test
  # points it at another MySQL; the stack's is the default.
  if [ -z "${FINDINGS_RECORD_MYSQL:-}" ]; then
    mysql_container=$(docker ps -q -f label=com.docker.compose.project=helix-foundry-stack -f label=com.docker.compose.service=mysql)
    [ -n "$mysql_container" ] || { echo "the stack's MySQL is not running" >&2; return 1; }
  fi
  query() { # name, SQL on stdin
    if [ -n "${FINDINGS_RECORD_MYSQL:-}" ]; then
      sh -c "$FINDINGS_RECORD_MYSQL" >"$dump/$phase.$1.jsonl"
    else
      docker exec -i "$mysql_container" sh -c 'mysql --default-character-set=utf8mb4 -uhelix -p"$(cat /secrets/mysql-password)" helix -N -B --raw 2>/dev/null' >"$dump/$phase.$1.jsonl"
    fi
  }
  echo "SELECT JSON_OBJECT('key', key_text, 'identity', identity, 'family', family, 'basis', basis, 'read', read_json, 'answer', answer_json,
    'failure', failure, 'unfilled', unfilled = 1, 'time_dependent', time_dependent = 1, 'load_id', load_id, 'load_rev', load_rev,
    'version_id', version_id, 'asked_on', CAST(asked_on AS CHAR), 'prev_basis', prev_basis, 'prev_answer', prev_answer_json,
    'prev_unfilled', prev_unfilled = 1, 'prev_time_dependent', prev_time_dependent = 1, 'prev_load_id', prev_load_id,
    'prev_load_rev', prev_load_rev, 'prev_version_id', prev_version_id, 'prev_asked_on', CAST(prev_asked_on AS CHAR))
    FROM foundry_finding_measures WHERE ontology_id = '$ont' ORDER BY key_text" | query measures
  echo "SELECT JSON_OBJECT('fingerprint', fingerprint, 'kind', kind, 'family', family, 'origin', origin, 'challenge', challenge,
    'status', status, 'goal_id', goal_id, 'subject_id', subject_id, 'text_json', text_json, 'body_json', body_json,
    'targets_json', targets_json, 'quoted_docs', quoted_docs, 'identities', identities,
    'proof', (SELECT p.proof_json FROM foundry_finding_proofs p WHERE p.ontology_id = f.ontology_id AND p.fingerprint = f.fingerprint
      AND p.expired_at IS NULL AND f.status IN ('new', 'acknowledged', 'accepted')
      AND ((f.kind = 'change' AND f.origin = 'detector') OR (f.kind = 'insight' AND f.family = 'hunt') OR f.kind = 'decision')))
    FROM foundry_findings f WHERE f.ontology_id = '$ont' ORDER BY f.fingerprint" | query findings
  echo "SELECT JSON_OBJECT('id', id, 'load_id', load_id, 'load_rev', load_rev, 'version_id', version_id, 'asked_on', CAST(asked_on AS CHAR),
    'status', status, 'coverage', coverage) FROM foundry_finding_runs WHERE ontology_id = '$ont' ORDER BY started_at" | query runs
  echo "SELECT JSON_OBJECT('id', id, 'last_hunt', last_hunt, 'variants_json', variants_json, 'criteria', criteria_json, 'criteria_rev', criteria_rev) FROM foundry_goals
    WHERE ontology_id = '$ont' AND kind = 'hunt'" | query goals
  # What the engine plans the catalogue from and what the worker's source-change guard compares: the ontology's versions,
  # and per load its generation's tables, the snapshots it holds, the document sets it holds and whether it was enriched.
  echo "SELECT JSON_OBJECT('id', id, 'ontology_toml', JSON_UNQUOTE(JSON_EXTRACT(definition, '$.ontology_toml')),
    'mappings_toml', JSON_UNQUOTE(JSON_EXTRACT(definition, '$.mappings_toml'))) FROM foundry_ontology_versions WHERE ontology_id = '$ont'" | query versions
  echo "SELECT JSON_OBJECT('id', l.id, 'version_id', l.version_id, 'input', g.input, 'marked', a.load_id IS NOT NULL,
    'enriched', EXISTS (SELECT 1 FROM foundry_load_enrichments e WHERE e.load_id = l.id))
    FROM foundry_loads l JOIN foundry_ontology_versions v ON v.id = l.version_id
    LEFT JOIN foundry_ontology_generations g ON g.id = v.generation_id LEFT JOIN foundry_load_access a ON a.load_id = l.id
    WHERE l.ontology_id = '$ont' AND l.status IN ('ready', 'partial') ORDER BY l.created_at, l.id" | query loads
  echo "SELECT JSON_OBJECT('load_id', s.load_id, 'connector_id', s.connector_id, 'table', s.table_name, 'synced_at', CAST(s.synced_at AS CHAR))
    FROM foundry_load_sources s JOIN foundry_loads l ON l.id = s.load_id WHERE l.ontology_id = '$ont' ORDER BY s.load_id, s.connector_id, s.table_name" | query sources
  echo "SELECT DISTINCT JSON_OBJECT('load_id', ld.load_id, 'set_id', ld.set_id) FROM foundry_load_documents ld
    JOIN foundry_loads l ON l.id = ld.load_id WHERE l.ontology_id = '$ont' ORDER BY 1" | query sets
  touch "$dump/$phase.done"
  echo "dumped $phase ($(wc -l <"$dump/$phase.measures.jsonl") measures, $(wc -l <"$dump/$phase.findings.jsonl") findings)"
}

# store_version inserts the version the spec asks for (<name>.version.json, with the tables it reads in
# <name>.generation.json and its ids and ontology in <name>.version-ready): a local install serves no route that stores
# a hand-made agent draft, so it is a generated agent_bundle version with the eval's definition, numbered after the
# ontology's others, that reads no document set, and the generation naming its tables that a load asks for.
store_version() {
  name=$1
  field() { sed -n "s/.*\"$1\":\"\([^\"]*\)\".*/\1/p" "$dump/$name.version-ready"; }
  ont=$(field ontologyId)
  id=$(field id)
  gen=$(field generationId)
  mysql_container=$(docker ps -q -f label=com.docker.compose.project=helix-foundry-stack -f label=com.docker.compose.service=mysql)
  [ -n "$mysql_container" ] || { echo "the stack's MySQL is not running" >&2; return 1; }
  hex() { od -An -v -tx1 "$1" | tr -d ' \n'; }
  echo "INSERT INTO foundry_ontology_generations (id, workspace_id, ontology_id, status, input)
    SELECT '$gen', workspace_id, id, 'succeeded', CAST(CONVERT(UNHEX('$(hex "$dump/$name.generation.json")') USING utf8mb4) AS JSON)
    FROM foundry_ontologies WHERE id = '$ont';
    INSERT INTO foundry_ontology_versions (id, workspace_id, ontology_id, version, format, definition, source, generation_id,
    document_set_ids, created_by_user_id)
    SELECT '$id', o.workspace_id, o.id, (SELECT COALESCE(MAX(version), 0) + 1 FROM foundry_ontology_versions WHERE ontology_id = o.id),
    'agent_bundle', CAST(CONVERT(UNHEX('$(hex "$dump/$name.version.json")') USING utf8mb4) AS JSON), 'generated', '$gen', JSON_ARRAY(), NULL
    FROM foundry_ontologies o WHERE o.id = '$ont'" |
    docker exec -i "$mysql_container" sh -c 'mysql --default-character-set=utf8mb4 -uhelix -p"$(cat /secrets/mysql-password)" helix 2>/dev/null' >/dev/null
  touch "$dump/$name.version-done"
  echo "stored version $name"
}

# owe_now makes the run the ontology is owed due now (<name>.owe-ready holds its id): a load's run is due minutes after
# it, and the first one a quarter of an hour after the ontology was made, which a recording has no use to wait for.
# With "hunt":true it makes the ontology's hunt goals due as well and forgets the day's calls (a goal's pass is asked
# for once a day through the API, which a recording of several runs a day cannot keep to).
owe_now() {
  name=$1
  ont=$(sed -n 's/.*"ontologyId":"\([^"]*\)".*/\1/p' "$dump/$name.owe-ready")
  mysql_container=$(docker ps -q -f label=com.docker.compose.project=helix-foundry-stack -f label=com.docker.compose.service=mysql)
  [ -n "$mysql_container" ] || { echo "the stack's MySQL is not running" >&2; return 1; }
  sql="UPDATE foundry_finding_owed SET due_at = NOW(6) WHERE ontology_id = '$ont' AND (lease_until IS NULL OR lease_until <= NOW(6));"
  if grep -q '"hunt":true' "$dump/$name.owe-ready"; then
    sql="$sql DELETE FROM foundry_finding_calls WHERE ontology_id = '$ont';
      UPDATE foundry_goals SET hunt_due_at = NOW(6), h1_due_at = NOW(6) WHERE ontology_id = '$ont' AND status = 'active' AND kind = 'hunt';
      UPDATE foundry_finding_owed SET viewed_at = NOW(6) WHERE ontology_id = '$ont';"
  fi
  echo "$sql" |
    docker exec -i "$mysql_container" sh -c 'mysql --default-character-set=utf8mb4 -uhelix -p"$(cat /secrets/mysql-password)" helix 2>/dev/null'
  touch "$dump/$name.owe-done"
}

# sql_rows runs the SQL on stdin against the stack's MySQL (or FINDINGS_RECORD_MYSQL's) and writes its rows as `mysql -N -B --raw` does.
sql_rows() {
  if [ -n "${FINDINGS_RECORD_MYSQL:-}" ]; then
    sh -c "$FINDINGS_RECORD_MYSQL"
    return
  fi
  mysql_container=$(docker ps -q -f label=com.docker.compose.project=helix-foundry-stack -f label=com.docker.compose.service=mysql)
  [ -n "$mysql_container" ] || { echo "the stack's MySQL is not running" >&2; return 1; }
  docker exec -i "$mysql_container" sh -c 'mysql --default-character-set=utf8mb4 -uhelix -p"$(cat /secrets/mysql-password)" helix -N -B --raw 2>/dev/null'
}

# day_room holds the recording until the workspace's UTC day has room for another load's runs. A workspace's background
# Helix requests are bounded at 20,000 a UTC day (plan §12), and the bound is the product's: a recording that needs more
# than a day's worth waits for the day to change, it never raises, resets or goes round it. The next load is taken to cost
# one and a half times the dearest load so far (all the runs on it), 3,000 before any; a day with nothing used is always
# room enough, as one load cannot be made smaller.
day_room() {
  name=$1
  ws=$(sed -n 's/.*"workspaceId":"\([^"]*\)".*/\1/p' "$dump/$name.day-ready")
  while :; do
    row=$(echo "SELECT COALESCE((SELECT SUM(helix_requests) FROM foundry_finding_runs WHERE workspace_id = '$ws' AND started_at >= UTC_DATE()), 0),
      COALESCE((SELECT MAX(s) FROM (SELECT SUM(helix_requests) s FROM foundry_finding_runs WHERE workspace_id = '$ws' GROUP BY load_id) t), 0)" | sql_rows) || return 1
    used=${row%%[[:space:]]*}
    dearest=${row##*[[:space:]]}
    need=$((dearest * 3 / 2))
    [ "$need" -lt 3000 ] && need=3000
    if [ "$used" -eq 0 ] || [ $((used + need)) -le "${FINDINGS_RECORD_DAY_BOUND:-20000}" ]; then break; fi
    echo "day-room $name: $used of the UTC day's ${FINDINGS_RECORD_DAY_BOUND:-20000} requests used, the next load needs about $need: waiting for the day to change ($(date -u +%H:%MZ))"
    sleep "${FINDINGS_RECORD_DAY_POLL:-60}"
  done
  touch "$dump/$name.day-done"
}

# serve answers what the spec waits for, once: the dump of a phase, the storing of a version and a run made due.
serve() {
  for ready in "$dump"/*.ready; do
    [ -e "$ready" ] || continue
    phase=$(basename "$ready" .ready)
    [ -e "$dump/$phase.done" ] || dump_phase "$phase" || return 1
  done
  for ready in "$dump"/*.version-ready; do
    [ -e "$ready" ] || continue
    name=$(basename "$ready" .version-ready)
    [ -e "$dump/$name.version-done" ] || store_version "$name" || return 1
  done
  for ready in "$dump"/*.owe-ready; do
    [ -e "$ready" ] || continue
    name=$(basename "$ready" .owe-ready)
    [ -e "$dump/$name.owe-done" ] || owe_now "$name" || return 1
  done
  for ready in "$dump"/*.day-ready; do
    [ -e "$ready" ] || continue
    name=$(basename "$ready" .day-ready)
    [ -e "$dump/$name.day-done" ] || day_room "$name" || return 1
  done
}

# engine_name names the ontology agent of the build the stack runs (FOUNDRY_AGENT_IMAGE, else compose's) for the recorder,
# which asks it for each recording's catalogue (it plans it from the version alone): `docker:<image>` runs that image's
# agent in a container, so this machine's libc does not matter. FINDINGS_RECORD_ENGINE names a binary on this machine.
engine_name() {
  [ -n "${FINDINGS_RECORD_ENGINE:-}" ] && { echo "$FINDINGS_RECORD_ENGINE"; return 0; }
  image=${FOUNDRY_AGENT_IMAGE:-$(sed -n 's/^  agent: &agent-image \${FOUNDRY_AGENT_IMAGE:-\(.*\)}$/\1/p' local/compose.yaml)}
  [ -n "$image" ] || { echo "no agent image: set FOUNDRY_AGENT_IMAGE or FINDINGS_RECORD_ENGINE" >&2; return 1; }
  echo "docker:$image"
}

record_one() {
  f=$1
  # a run measures at most 200 keys and the catalogue and its segmented windows are ~500, so a snapshot is recorded
  # as the state after several loads of it: four for Acme, three for the fund
  runs=3
  [ "$f" = acme ] && runs=4
  snapshots=${snaps_arg:-vc,vc+7d,vc+14d}
  vcsql=
  if [ "$f" = vc ] && [ "$scale" = 5k ]; then runs=; snapshots=vc; vcsql=../tests/findings/vc/5k/vc.sql; fi
  [ -n "$runs_arg" ] && runs=$runs_arg
  prefix=
  [ "$scale" = 5k ] && prefix=--prefix=5k
  if [ -n "$dry" ]; then
    echo "would run: FINDINGS_RECORD=$f FINDINGS_RECORD_AI=$ai FINDINGS_RECORD_RUNS=$runs FINDINGS_RECORD_SNAPSHOTS=$snapshots ${vcsql:+FINDINGS_EVAL_VC_SQL=$vcsql }${FINDINGS_RECORD_CONFIRM_FIRST:+FINDINGS_RECORD_CONFIRM_FIRST=$FINDINGS_RECORD_CONFIRM_FIRST }\\"
    echo "  FOUNDRY_STACK_SPEC=findings-record.spec.ts FOUNDRY_STACK_PROFILES=eval ${ai:+$( [ "$ai" = model ] && echo FOUNDRY_STACK_MODELS=1 )} sh tests/stack/run.sh"
    echo "would dump the MySQL of each phase the spec signals into $dump, then:"
    echo "  (cd backend && go run ./cmd/findings-eval record --dump ../$dump --ai $ai --engine docker:<FOUNDRY_AGENT_IMAGE> ${check:+$check }$prefix)"
    return 0
  fi
  rm -rf "$dump"
  mkdir -p "$dump"
  export FINDINGS_RECORD=$f FINDINGS_RECORD_AI=$ai FINDINGS_RECORD_RUNS=$runs FINDINGS_RECORD_SNAPSHOTS=$snapshots FINDINGS_RECORD_SCALE=$scale
  export FOUNDRY_STACK_SPEC=findings-record.spec.ts FOUNDRY_STACK_PROFILES=eval
  export FOUNDRY_STACK_PASS=FINDINGS_RECORD,FINDINGS_RECORD_AI,FINDINGS_RECORD_RUNS,FINDINGS_RECORD_SNAPSHOTS,FINDINGS_RECORD_SCALE,FINDINGS_RECORD_SAME_LOAD,FINDINGS_RECORD_CONFIRM_FIRST
  [ "$ai" = model ] && export FOUNDRY_STACK_MODELS=1
  [ -n "$vcsql" ] && export FINDINGS_EVAL_VC_SQL=$vcsql
  sh tests/stack/run.sh &
  stack=$!
  trap 'kill $stack 2>/dev/null || true' INT TERM
  # Serve the spec's phases until the run ends.
  while kill -0 "$stack" 2>/dev/null; do
    serve || { kill "$stack" 2>/dev/null || true; wait "$stack" 2>/dev/null || true; exit 1; }
    sleep 2
  done
  status=0
  wait "$stack" || status=$?
  trap - INT TERM
  if [ "$status" -ne 0 ]; then echo "the stack run failed ($status): test-results/stack has its trace" >&2; return "$status"; fi
  [ -e "$dump/index.json" ] || { echo "the spec wrote no index.json: it did not finish" >&2; return 1; }
  engine=$(engine_name) || return 1
  # shellcheck disable=SC2086
  (cd backend && go run ./cmd/findings-eval record --dump "../$dump" --ai "$ai" --engine "$engine" $check $prefix) || return 1
}

if [ -n "${FINDINGS_RECORD_SERVE_ONLY:-}" ]; then
  # test hook: answer what a spec running against a stack that is up waits for, once, and stop
  mkdir -p "$dump"
  serve
  exit $?
fi
if [ -n "${FINDINGS_RECORD_DUMP_ONLY:-}" ]; then
  # test hook: dump the phase of this name (its <phase>.ready is in $dump) and stop
  dump_phase "$FINDINGS_RECORD_DUMP_ONLY"
  exit 0
fi
for f in $fixtures; do record_one "$f"; done
if [ -n "$dry" ]; then
  [ -n "$missing" ] && echo "(dry run: the inputs above are missing)"
  echo "then: (cd backend && go run ./cmd/findings-eval gates)"
  exit 0
fi
echo "recorded. Now: (cd backend && go test ./findings -run TestDetectRecorded -v && go run ./cmd/findings-eval gates)"
