#!/bin/sh
# Copies the extraction of the VC sample's documents out of a stack that read them with a model into
# backend/sample/vc-extractions/<SHA-256 of the document>.json.gz, where sample.Extraction finds it. Record them again when
# the engine's prompts, the sample's draft (backend/sample/vc.json) or the documents (tests/findings/vc/{memos,press}) change:
#
#   rm -rf backend/sample/vc-extractions && mkdir backend/sample/vc-extractions && touch backend/sample/vc-extractions/placeholder.txt
#   docker build -t "$FOUNDRY_IMAGE" backend   # an image that ships none, or the model is not asked for the ones it ships
#   FOUNDRY_STACK_MODELS=1 FOUNDRY_STACK_SPEC=findings-press.spec.ts sh tests/stack/run.sh
#   docker compose -p helix-foundry-stack -f local/compose.yaml -f tests/stack/compose.yaml up -d --wait storage
#   scripts/sample-extractions.sh
#
# It reads the S3 store of that stack on 127.0.0.1:8333 (aws cli, with the install's secret from its volume) and the
# documents the spec wrote to test-results/findings-press/documents.json.
set -eu
cd "$(dirname "$0")/.."
export AWS_ACCESS_KEY_ID=foundry AWS_DEFAULT_REGION=us-east-1
AWS_SECRET_ACCESS_KEY=$(docker exec helix-foundry-stack-storage-1 cat /secrets/s3-secret)
export AWS_SECRET_ACCESS_KEY
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
workspace=$(python3 -c 'import json;print(json.load(open("test-results/findings-press/documents.json"))["workspaceId"])')
aws --endpoint-url http://127.0.0.1:8333 s3 sync "s3://foundry-data/ws/$workspace/documents" "$tmp" \
  --exclude '*' --include '*/extractions/*' --only-show-errors
python3 - "$tmp" <<'PY'
import glob, json, os, shutil, sys

tmp = sys.argv[1]
out = "backend/sample/vc-extractions"
documents = json.load(open("test-results/findings-press/documents.json"))["documents"]
shutil.rmtree(out, ignore_errors=True)
os.makedirs(out)
for doc in documents:
    found = glob.glob(f"{tmp}/{doc['id']}/extractions/*.json.gz")
    assert len(found) == 1, f"{doc['name']}: {len(found)} saved extractions"
    shutil.copy(found[0], f"{out}/{doc['sha256']}.json.gz")
print(f"{len(documents)} extractions in {out}")
PY
