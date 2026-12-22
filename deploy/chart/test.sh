#!/bin/sh
# Lints and renders deploy/chart/foundry in both modes (team mode on AWS and
# on Azure), and checks what each renders and what each refuses. Needs helm 3.14+ (or 4). CI runs it
# (.github/workflows/chart.yml); run it before changing the chart:
#
#   deploy/chart/test.sh
set -eu
chart=$(cd "$(dirname "$0")/foundry" && pwd)
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
failures=0

fail() {
  echo "FAIL: $*" >&2
  failures=$((failures + 1))
}

# has FILE PATTERN WHAT: FILE holds a line matching PATTERN.
has() { grep -Eq -- "$2" "$1" || fail "$3"; }
# lacks FILE PATTERN WHAT: FILE holds no line matching PATTERN.
lacks() { ! grep -Eq -- "$2" "$1" || fail "$3"; }
# kinds FILE: each kind:name the render holds, one a line.
kinds() { awk '/^kind:/{k=$2} /^  name:/{if(k!=""){print k":"$2; k=""}}' "$1" | sort; }

for mode in local team team-azure; do
  echo "== $mode"
  helm lint --strict "$chart" -f "$chart/ci/$mode-values.yaml" >/dev/null
  helm template t "$chart" -f "$chart/ci/$mode-values.yaml" >"$work/$mode.yaml"
  kinds "$work/$mode.yaml" | sed 's/^/  /'
done

# Local mode: the POC's install, unchanged.
local=$work/local.yaml
has "$local" '^kind: StatefulSet$' "local renders StatefulSets"
has "$local" 'name: t-foundry-mysql$' "local runs its own MySQL"
has "$local" 'chrislusf/seaweedfs' "local runs SeaweedFS beside foundry"
has "$local" 'HELIX_LOCAL__SECRETS_DIR' "local reads the secrets directory"
has "$local" 'ghcr.io/helixdb/foundry-site:' "local runs the local site"
lacks "$local" 'HELIX_LOCAL__TEAM__' "local sets no team config"
lacks "$local" '^kind: (Route|Ingress)$' "local is never exposed"
has "$local" 'HELIX_LOCAL__S3__ENDPOINT, value: "http://localhost:8333"' "local names its SeaweedFS"

# Both modes: an agent turn for each attempt at once, and /work sized for them.
for mode in local team team-azure; do
  grep -A1 -- '- --max-concurrent-turns' "$work/$mode.yaml" | grep -q '"8"' || fail "$mode runs the agent with 8 turns"
  has "$work/$mode.yaml" 'HELIX_FOUNDRY__GRAPH__AGENT__MAX_WORK_BYTES, value: "3221225472"' "$mode caps a load's work"
  has "$work/$mode.yaml" 'HELIX_FOUNDRY__ONTOLOGY__AGENT__CACHE_KEEP_BYTES, value: "4294967296"' "$mode caps the draft cache"
  has "$work/$mode.yaml" 'sizeLimit: 32Gi' "$mode's work volume holds them"
  has "$work/$mode.yaml" 'HELIX_FOUNDRY__GRAPH__HELIX_TIMEOUT_SECS, value: "60"' "$mode sets each Helix request's time of a load"
  has "$work/$mode.yaml" 'HELIX_FOUNDRY__GRAPH__LEASE, value: "2m"' "$mode sets a load's lease"
  has "$work/$mode.yaml" 'HELIX_FOUNDRY__GRAPH__RETRY_BACKOFF, value: "2m"' "$mode sets a load's retry wait"
  # foundry claims no load before HelixDB has opened its store.
  has "$work/$mode.yaml" 'httpGet: \{ path: /readyz, port: 8080 \}' "$mode reads HelixDB ready from its /readyz"
  has "$work/$mode.yaml" 'until curl -fs -o /dev/null --max-time 5 http://t-foundry-helix:8080/readyz; do sleep 2; done' "$mode starts foundry once HelixDB is ready"
done

# A longer Helix timeout of a load renders with its lease and retry wait.
helm template t "$chart" -f "$chart/ci/team-values.yaml" \
  --set graph.helixTimeoutSecs=180 --set graph.lease=6m --set graph.retryBackoff=6m >"$work/graph.yaml"
has "$work/graph.yaml" 'HELIX_FOUNDRY__GRAPH__HELIX_TIMEOUT_SECS, value: "180"' "graph.helixTimeoutSecs renders"
has "$work/graph.yaml" 'HELIX_FOUNDRY__GRAPH__LEASE, value: "6m"' "graph.lease renders"
has "$work/graph.yaml" 'HELIX_FOUNDRY__GRAPH__RETRY_BACKOFF, value: "6m"' "graph.retryBackoff renders"

# Team mode: RDS, S3, the team site, a Route, and nothing for Helix.
team=$work/team.yaml
lacks "$team" 'name: t-foundry-mysql$' "team runs no MySQL"
lacks "$team" 'seaweedfs' "team runs no SeaweedFS"
lacks "$team" 'HELIX_LOCAL__SECRETS_DIR' "team reads no secrets directory"
has "$team" '^kind: Route$' "team renders a Ryvn Route"
has "$team" '- foundry\.acme\.example' "the Route serves the domain"
has "$team" 'ghcr.io/helixdb/foundry-site-team:0\.1\.11' "team runs the team site"
has "$team" 'serviceAccountName: foundry$' "the pod runs as the named service account"
has "$team" 'name: HELIX_LOCAL__TEAM__ENABLED, value: "true"' "team mode is on"
has "$team" 'HELIX_LOCAL__TEAM__OWNER_EMAILS, value: "ada@acme\.example,grace@acme\.example"' "owners are comma-separated"
has "$team" 'HELIX_LOCAL__AWS_SECRETS__DB' "the database password comes from Secrets Manager"
has "$team" 'value: "foundry@tcp\(foundry-acme\.abc123\.us-east-2\.rds\.amazonaws\.com:3306\)/foundry\?parseTime=true&multiStatements=true&tls=preferred"' "the DSN names RDS without a password"
lacks "$team" 'HELIX_LOCAL__S3__' "S3 is AWS's own, with the pod's role"
has "$team" 'HELIX_FOUNDRY__SYNC__DATA_BUCKET, value: "foundry-acme-data-123456789012"' "the bucket is set"
has "$team" 'HELIX_FOUNDRY__SLACK__ENABLED, value: "false"' "Slack (Helix's relay) is off"
has "$team" 'FOUNDRY_SSO_LABEL, value: "Sign in with Acme SSO"' "the site's SSO label"
has "$team" 'HELIX_TELEMETRY_LEVEL, value: "off"' "HelixDB sends no telemetry"
has "$team" 'FOUNDRY_TELEMETRY, value: "off"' "the site sends no telemetry"
lacks "$team" 'storageClassName: ""' "an empty storage class is left out"

# Team mode on Azure: Azure Database for MySQL over verified TLS, Blob
# Storage and Key Vault, as the pod's managed identity; nothing of AWS.
azure=$work/team-azure.yaml
has "$azure" 'azure\.workload\.identity/client-id: "22222222-2222-2222-2222-222222222222"' "the service account names the managed identity"
has "$azure" 'azure\.workload\.identity/use: "true"' "the pod asks for workload identity"
has "$azure" 'HELIX_LOCAL__AZURE_KEY_VAULT__URL, value: "https://kv-contoso\.vault\.azure\.net"' "secrets are in Key Vault"
has "$azure" 'HELIX_LOCAL__AZURE_KEY_VAULT__DB, value: "foundry-mysql"' "the database password comes from Key Vault"
has "$azure" 'HELIX_LOCAL__AZURE_BLOB__URL, value: "https://stcontoso\.blob\.core\.windows\.net"' "objects are in Blob Storage"
has "$azure" 'HELIX_FOUNDRY__SYNC__DATA_BUCKET, value: "foundry-data"' "the container is the data bucket"
has "$azure" 'value: "foundry@tcp\(mysql-contoso\.mysql\.database\.azure\.com:3306\)/foundry\?parseTime=true&multiStatements=true&tls=true"' "the DSN verifies Azure's certificate, with no password"
lacks "$azure" 'HELIX_LOCAL__AWS_SECRETS__|HELIX_AWS_REGION|HELIX_LOCAL__S3__' "nothing of AWS on Azure"
lacks "$team" 'azure\.workload\.identity|HELIX_LOCAL__AZURE_' "nothing of Azure on AWS"
lacks "$azure" 'name: t-foundry-mysql$' "Azure runs no MySQL"
has "$azure" 'storageClassName: "managed-csi-premium"' "Azure's disks are Premium SSD"

# Team mode on a cluster without Ryvn's Routes: a plain Ingress, its host
# taken from site.origin.
ingress=$work/ingress.yaml
helm template t "$chart" -f "$chart/ci/team-values.yaml" --set route.enabled=false --set ingress.enabled=true >"$ingress"
has "$ingress" '^kind: Ingress$' "an Ingress when asked"
lacks "$ingress" '^kind: Route$' "no Route once it is off"
has "$ingress" 'cert-manager.io/cluster-issuer: "external-issuer"' "the Ingress names its issuer"
has "$ingress" 'host: "foundry\.acme\.example"' "the Ingress host is site.origin's"
has "$ingress" 'secretName: "t-foundry-tls"' "the Ingress has a TLS secret"

# Email: off by default; on, each mode's password comes from its own place.
lacks "$local" 'HELIX_LOCAL__MAIL__' "local sends no email by default"
lacks "$team" 'HELIX_LOCAL__MAIL__' "team sends no email by default"
mail=$work/mail-local.yaml
helm template t "$chart" -f "$chart/ci/local-values.yaml" --set mail.host=smtp.acme.example \
  --set mail.username=foundry --set 'mail.from=Foundry <foundry@acme.example>' \
  --set mail.to=ada@acme.example --set mail.passwordSecret.name=smtp >"$mail"
has "$mail" 'HELIX_LOCAL__MAIL__HOST, value: "smtp\.acme\.example"' "local names the SMTP server"
has "$mail" 'HELIX_LOCAL__MAIL__TO, value: "ada@acme\.example"' "local emails its owner"
lacks "$mail" 'HELIX_LOCAL__MAIL__PASSWORD' "local puts no password in the environment"
has "$mail" '^          projected:$' "local projects the password into the secrets volume"
has "$mail" 'name: "smtp"$' "the Secret is the one named"
has "$mail" '\{ key: "password", path: smtp-password \}' "as the secrets directory's smtp-password"
lacks "$local" '^          projected:$' "local without mail keeps the plain secrets volume"
lacks "$mail" 'HELIX_LOCAL__AWS_SECRETS__SMTP_PASSWORD' "local reads no AWS secret"
mail=$work/mail-team.yaml
# shellcheck disable=SC2086
helm template t "$chart" -f "$chart/ci/team-values.yaml" --set mail.host=smtp.acme.example \
  --set mail.port=465 --set mail.tls=tls --set mail.username=foundry \
  --set 'mail.from=Foundry <foundry@acme.example>' \
  --set aws.secrets.smtpPassword=foundry/acme/smtp-password >"$mail"
has "$mail" 'HELIX_LOCAL__MAIL__PORT, value: "465"' "team sets the SMTP port"
has "$mail" 'HELIX_LOCAL__MAIL__TLS, value: "tls"' "team sets the TLS mode"
has "$mail" 'HELIX_LOCAL__AWS_SECRETS__SMTP_PASSWORD, value: "foundry/acme/smtp-password"' "team reads the password from Secrets Manager"
lacks "$mail" 'HELIX_LOCAL__MAIL__(TO|PASSWORD)' "team names no owner address or password"
mail=$work/mail-azure.yaml
helm template t "$chart" -f "$chart/ci/team-azure-values.yaml" --set mail.host=smtp.contoso.example \
  --set mail.username=foundry --set 'mail.from=Foundry <foundry@contoso.example>' \
  --set azure.keyVault.secrets.smtpPassword=foundry-smtp-password >"$mail"
has "$mail" 'HELIX_LOCAL__AZURE_KEY_VAULT__SMTP_PASSWORD, value: "foundry-smtp-password"' "Azure reads the password from Key Vault"
lacks "$mail" 'HELIX_LOCAL__AWS_SECRETS__SMTP_PASSWORD' "Azure reads no AWS secret"

# What each mode refuses.
refuses() {
  what=$1
  shift
  if helm template t "$chart" "$@" >/dev/null 2>"$work/err"; then
    fail "renders despite: $what"
  else
    echo "  refuses: $what ($(sed -n 's/.*: \(.*\)$/\1/p' "$work/err" | tail -1))"
  fi
}
team_args="-f $chart/ci/team-values.yaml"
# shellcheck disable=SC2086
refuses "team without owners" $team_args --set team.ownerEmails=null
# shellcheck disable=SC2086
refuses "team on http" $team_args --set site.origin=http://foundry.acme.example
# shellcheck disable=SC2086
refuses "team without the team site" $team_args --set images.siteTeam.tag=
# shellcheck disable=SC2086
refuses "team without RDS" $team_args --set mysql.external.host=
# shellcheck disable=SC2086
refuses "team without the database secret" $team_args --set aws.secrets.db=
# shellcheck disable=SC2086
refuses "team without a bucket" $team_args --set storage.s3.bucket=
# shellcheck disable=SC2086
refuses "team mail to one address" $team_args --set mail.host=smtp.acme.example --set mail.from=f@acme.example --set mail.to=ada@acme.example
# shellcheck disable=SC2086
refuses "team mail without its password" $team_args --set mail.host=smtp.acme.example --set mail.from=f@acme.example --set mail.username=foundry
azure_args="-f $chart/ci/team-azure-values.yaml"
# shellcheck disable=SC2086
refuses "an unknown cloud" $team_args --set cloud=gcp
# shellcheck disable=SC2086
refuses "Azure without its identity" $azure_args --set azure.clientId=
# shellcheck disable=SC2086
refuses "Azure without a vault" $azure_args --set azure.keyVault.url=
# shellcheck disable=SC2086
refuses "Azure without the database secret" $azure_args --set azure.keyVault.secrets.db=
# shellcheck disable=SC2086
refuses "Azure without a container" $azure_args --set storage.azureBlob.container=
# shellcheck disable=SC2086
refuses "Azure with an S3 bucket too" $azure_args --set storage.s3.bucket=foundry-data
# shellcheck disable=SC2086
refuses "Azure mail without its password" $azure_args --set mail.host=smtp.contoso.example --set mail.from=f@contoso.example --set mail.username=foundry
refuses "local mail without an owner address" --set mail.host=smtp.acme.example --set mail.from=f@acme.example
refuses "local mail without its password" --set mail.host=smtp.acme.example --set mail.from=f@acme.example --set mail.to=a@acme.example --set mail.username=foundry
refuses "mail without a sender" --set mail.host=smtp.acme.example --set mail.to=a@acme.example
refuses "a password in the clear" --set mail.host=smtp.acme.example --set mail.from=f@acme.example --set mail.to=a@acme.example --set mail.tls=none --set mail.username=foundry --set mail.passwordSecret.name=smtp
refuses "an unknown TLS mode" --set mail.host=smtp.acme.example --set mail.from=f@acme.example --set mail.to=a@acme.example --set mail.tls=ssl
refuses "mail links to an address" --set mail.host=smtp.acme.example --set mail.from=f@acme.example --set mail.to=a@acme.example --set site.origin=http://127.0.0.1:3000
refuses "local exposed" --set route.enabled=true
refuses "local on a shared origin" --set site.origin=https://foundry.acme.example
refuses "an unknown mode" --set mode=hosted

if [ "$failures" -gt 0 ]; then
  echo "$failures check(s) failed" >&2
  exit 1
fi
echo "chart checks passed"
