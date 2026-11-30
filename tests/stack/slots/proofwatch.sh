# usage (in a slot): sh proofwatch.sh <dumpdir>   Saves each phase's stored proofs verbatim as <phase>.proofs.jsonl the moment
# <phase>.ready appears. The recorder's own dump goes through MySQL's JSON type, which rewrites a double to 15-17 digits, so a
# dumped proof no longer matches its answers; splice.py puts these texts back. Stop it with `pkill -f proofwatch.sh`.
dump=$1
while :; do
  for r in "$dump"/*.ready; do
    [ -e "$r" ] || continue
    p=${r%.ready}
    [ -e "$p.proofs.jsonl" ] && continue
    if [ -e "$p.done" ]; then : > "$p.proofs.jsonl"; continue; fi
    ont=$(sed -n 's/.*"ontologyId":"\([^"]*\)".*/\1/p' "$r")
    [ -n "$ont" ] || continue
    m=$(docker ps -q -f label=com.docker.compose.project=helix-foundry-stack -f label=com.docker.compose.service=mysql)
    [ -n "$m" ] || continue
    echo "SELECT JSON_OBJECT('fingerprint', fingerprint, 'proof_text', proof_json) FROM foundry_finding_proofs WHERE ontology_id = '$ont' AND expired_at IS NULL ORDER BY fingerprint" |
      docker exec -i "$m" sh -c 'mysql --default-character-set=utf8mb4 -uhelix -p"$(cat /secrets/mysql-password)" helix -N -B --raw 2>/dev/null' > "$p.proofs.tmp" && mv "$p.proofs.tmp" "$p.proofs.jsonl"
  done
  sleep 0.3
done
