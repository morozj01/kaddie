{{- define "kaddie.sessions.selectorLabels" -}}
app.kubernetes.io/name: kaddie-sessions
{{- end -}}

{{- define "kaddie.sessions.labels" -}}
{{ include "kaddie.sessions.selectorLabels" . }}
{{ include "kaddie.labels" . }}
{{- end -}}

{{/* The driver whose sidecar runs: filesystem or custom. */}}
{{- define "kaddie.sessions.driver" -}}{{ .Values.sessions.store.driver }}{{- end -}}

{{- define "kaddie.sessions.driverImage" -}}
{{- if eq .Values.sessions.store.driver "custom" -}}
{{- toJson .Values.sessions.store.custom.image -}}
{{- else -}}
{{- toJson .Values.sessions.store.filesystem.image -}}
{{- end -}}
{{- end -}}

{{/* repository@digest, refusing anything but a sha256 digest (harness §6.5). */}}
{{- define "kaddie.sessions.imageRef" -}}
{{- $name := .name -}}
{{- $img := .image -}}
{{- if not (and $img.repository (regexMatch "^sha256:[a-f0-9]{64}$" (default "" $img.digest))) -}}
{{- fail (printf "%s must set a repository and a sha256 digest (tags are refused); got repository %q digest %q" $name (default "" $img.repository) (default "" $img.digest)) -}}
{{- end -}}
{{- printf "%s@%s" $img.repository $img.digest -}}
{{- end -}}

{{/* Session Store §3.5 and §4 chart refusals. Included from the Deployment. */}}
{{- define "kaddie.sessions.validate" -}}
{{- $s := .Values.sessions -}}
{{- if ne (int $s.replicas) 1 -}}
{{- fail (printf "sessions.replicas is %d: it must be 1, because v1 has no standby forwarding and a second replica would answer every request NotLeader; several replicas arrive with T11.8 (v1.2)" (int $s.replicas)) -}}
{{- end -}}
{{- if $s.webhooks.enabled -}}
{{- fail "sessions.webhooks.enabled is true, but the v1 kaddie-sessions binary has no webhook listener: webhooks arrive with T8.4 (v1.1)" -}}
{{- end -}}
{{- if not (kindIs "invalid" $s.retentionDays) -}}
{{- if or (lt (int $s.retentionDays) 1) (gt (int $s.retentionDays) 3650) -}}
{{- fail (printf "sessions.retentionDays is %v: set it between 1 and 3650, or null to keep sessions forever" $s.retentionDays) -}}
{{- end -}}
{{- end -}}
{{- if lt (int $s.budgets.run.leaseSeconds) 30 -}}
{{- fail (printf "sessions.budgets.run.leaseSeconds is %v: it must be at least 30, because the agent heartbeats at least every 20 s" $s.budgets.run.leaseSeconds) -}}
{{- end -}}
{{- end -}}

{{/* config.yaml, in the shape of Session Store §4. */}}
{{- define "kaddie.sessions.config" -}}
{{- $s := .Values.sessions -}}
{{- $cfg := dict
  "api" $s.api
  "caches" $s.caches
  "leaderElection" $s.leaderElection
  "store" (dict "driver" $s.store.driver "socket" $s.store.socket)
  "retentionDays" $s.retentionDays
  "budgets" $s.budgets
  "quotas" $s.quotas
  "webhooks" (pick $s.webhooks "enabled" "port" "rateLimitPerMinute" "secrets")
  "proposals" (dict "expirySeconds" .Values.proposals.expirySeconds)
  "proposalRetention" $s.proposalRetention
  "triggers" $s.triggers -}}
{{- toYaml $cfg -}}
{{- end -}}
