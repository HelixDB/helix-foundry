{{- define "foundry.fullname" -}}
{{- if contains .Chart.Name .Release.Name -}}
{{- .Release.Name | trunc 40 | trimSuffix "-" -}}
{{- else -}}
{{- printf "%s-%s" .Release.Name .Chart.Name | trunc 40 | trimSuffix "-" -}}
{{- end -}}
{{- end -}}

{{- define "foundry.labels" -}}
app.kubernetes.io/name: {{ .Chart.Name }}
app.kubernetes.io/instance: {{ .Release.Name }}
app.kubernetes.io/managed-by: {{ .Release.Service }}
helm.sh/chart: {{ printf "%s-%s" .Chart.Name .Chart.Version }}
{{- end -}}

{{- define "foundry.selector" -}}
app.kubernetes.io/name: {{ .root.Chart.Name }}
app.kubernetes.io/instance: {{ .root.Release.Name }}
app.kubernetes.io/component: {{ .component }}
{{- end -}}

{{/* repository:tag@digest, or repository:tag without a digest. */}}
{{- define "foundry.image" -}}
{{- if .digest -}}
{{- printf "%s:%s@%s" .repository .tag .digest -}}
{{- else -}}
{{- printf "%s:%s" .repository .tag -}}
{{- end -}}
{{- end -}}

{{/* Written once by the init-secrets Job and never owned by the Helm release. */}}
{{- define "foundry.secretName" -}}
{{- printf "%s-install-secrets" (include "foundry.fullname" .) -}}
{{- end -}}

{{- define "foundry.storageClass" -}}
{{- if .Values.persistence.storageClassName }}
storageClassName: {{ .Values.persistence.storageClassName | quote }}
{{- end }}
{{- end -}}

{{/* "true" in team mode, "" in local mode; refuses any other mode. */}}
{{- define "foundry.team" -}}
{{- if eq .Values.mode "team" -}}
true
{{- else if ne .Values.mode "local" -}}
{{- fail (printf "mode must be local or team, got %q" .Values.mode) -}}
{{- end -}}
{{- end -}}

{{/*
"true" for a team install on Azure (cloud: azure), "" on AWS or in local
mode; refuses any other cloud.
*/}}
{{- define "foundry.azure" -}}
{{- if include "foundry.team" . -}}
{{- if eq .Values.cloud "azure" -}}
true
{{- else if ne .Values.cloud "aws" -}}
{{- fail (printf "cloud must be aws or azure, got %q" .Values.cloud) -}}
{{- end -}}
{{- end -}}
{{- end -}}

{{- define "foundry.serviceAccountName" -}}
{{- default (printf "%s-api" (include "foundry.fullname" .)) .Values.serviceAccount.name -}}
{{- end -}}

{{/* The host of site.origin. */}}
{{- define "foundry.siteHost" -}}
{{- (urlParse .Values.site.origin).host -}}
{{- end -}}

{{- define "foundry.siteImage" -}}
{{- if include "foundry.team" . -}}
{{- include "foundry.image" .Values.images.siteTeam -}}
{{- else -}}
{{- include "foundry.image" .Values.images.site -}}
{{- end -}}
{{- end -}}

{{/*
Refuses values a mode can't run with, so a broken install fails at render
rather than in a pod. Included once, from foundry.yaml.
*/}}
{{- define "foundry.validate" -}}
{{- $origin := urlParse .Values.site.origin -}}
{{- with .Values.mail -}}
{{- if .host -}}
{{- if not (has .tls (list "starttls" "tls" "none")) -}}
{{- fail (printf "mail.tls must be starttls, tls or none, got %q" .tls) -}}
{{- end -}}
{{- if not .from -}}
{{- fail "mail.host needs mail.from: the address emails come from" -}}
{{- end -}}
{{- if and .username (eq .tls "none") -}}
{{- fail "mail.tls none sends the password in the clear: use starttls or tls with mail.username" -}}
{{- end -}}
{{- if include "foundry.team" $ -}}
{{- if .to -}}
{{- fail "team mode emails each member at the address their identity provider verified: leave mail.to empty" -}}
{{- end -}}
{{- if include "foundry.azure" $ -}}
{{- if and .username (not $.Values.azure.keyVault.secrets.smtpPassword) -}}
{{- fail "mail.username needs azure.keyVault.secrets.smtpPassword in team mode on Azure" -}}
{{- end -}}
{{- else if and .username (not $.Values.aws.secrets.smtpPassword) -}}
{{- fail "mail.username needs aws.secrets.smtpPassword in team mode" -}}
{{- end -}}
{{- else -}}
{{- if not .to -}}
{{- fail "local mode needs mail.to: the owner has no email address of its own" -}}
{{- end -}}
{{- if and .username (not .passwordSecret.name) -}}
{{- fail "mail.username needs mail.passwordSecret.name in local mode" -}}
{{- end -}}
{{- if ne $origin.hostname "localhost" -}}
{{- fail (printf "emails link the site, which needs https or localhost: site.origin %q won't do with mail.host" $.Values.site.origin) -}}
{{- end -}}
{{- end -}}
{{- end -}}
{{- end -}}
{{- if include "foundry.team" . -}}
{{- if not .Values.images.siteTeam.tag -}}
{{- fail "team mode needs images.siteTeam.tag: the team site's release (ghcr.io/helixdb/foundry-site-team)" -}}
{{- end -}}
{{- if ne $origin.scheme "https" -}}
{{- fail (printf "team mode needs an https site.origin, got %q" .Values.site.origin) -}}
{{- end -}}
{{- if or (ne (trimSuffix "/" $origin.path) "") $origin.query -}}
{{- fail (printf "site.origin must be an origin (no path), got %q" .Values.site.origin) -}}
{{- end -}}
{{- if not .Values.team.ownerEmails -}}
{{- fail "team mode needs team.ownerEmails: at least one owner" -}}
{{- end -}}
{{- if not (and .Values.team.oidc.issuer .Values.team.oidc.clientId) -}}
{{- fail "team mode needs team.oidc.issuer and team.oidc.clientId" -}}
{{- end -}}
{{- if not (hasPrefix "https://" .Values.team.oidc.issuer) -}}
{{- fail (printf "team.oidc.issuer must be https, got %q" .Values.team.oidc.issuer) -}}
{{- end -}}
{{- if include "foundry.azure" . -}}
{{- with .Values.azure -}}
{{- if not .clientId -}}
{{- fail "team mode on Azure needs azure.clientId: the managed identity foundry signs in as" -}}
{{- end -}}
{{- if not (hasPrefix "https://" .keyVault.url) -}}
{{- fail (printf "team mode on Azure needs an https azure.keyVault.url, got %q" .keyVault.url) -}}
{{- end -}}
{{- if not (and .keyVault.secrets.connectorKey .keyVault.secrets.oidcClientSecret .keyVault.secrets.db) -}}
{{- fail "team mode on Azure needs azure.keyVault.secrets.connectorKey, oidcClientSecret and db" -}}
{{- end -}}
{{- end -}}
{{- with .Values.storage.azureBlob -}}
{{- if not (hasPrefix "https://" .url) -}}
{{- fail (printf "team mode on Azure needs an https storage.azureBlob.url, got %q" .url) -}}
{{- end -}}
{{- if not .container -}}
{{- fail "team mode on Azure needs storage.azureBlob.container" -}}
{{- end -}}
{{- end -}}
{{- if .Values.storage.s3.bucket -}}
{{- fail "team mode on Azure keeps its objects in storage.azureBlob: leave storage.s3.bucket empty" -}}
{{- end -}}
{{- if not .Values.mysql.external.host -}}
{{- fail "team mode needs mysql.external.host (Azure Database for MySQL)" -}}
{{- end -}}
{{- else -}}
{{- if not (and .Values.aws.secrets.connectorKey .Values.aws.secrets.oidcClientSecret .Values.aws.secrets.db) -}}
{{- fail "team mode needs aws.secrets.connectorKey, aws.secrets.oidcClientSecret and aws.secrets.db" -}}
{{- end -}}
{{- if not .Values.mysql.external.host -}}
{{- fail "team mode needs mysql.external.host (RDS)" -}}
{{- end -}}
{{- if not .Values.storage.s3.bucket -}}
{{- fail "team mode needs storage.s3.bucket" -}}
{{- end -}}
{{- if not .Values.aws.region -}}
{{- fail "team mode needs aws.region" -}}
{{- end -}}
{{- end -}}
{{- else -}}
{{- if not (has $origin.hostname (list "localhost" "127.0.0.1" "::1")) -}}
{{- fail (printf "local mode answers only a loopback site.origin, got %q: use mode: team for a shared install" .Values.site.origin) -}}
{{- end -}}
{{- if or .Values.route.enabled .Values.ingress.enabled -}}
{{- fail "local mode has no sign-in, so it can't be exposed: route and ingress are for mode: team" -}}
{{- end -}}
{{- end -}}
{{- end -}}
