{{- define "kaddie.tools.selectorLabels" -}}
app.kubernetes.io/name: kaddie-tools
{{- end -}}

{{- define "kaddie.tools.labels" -}}
{{ include "kaddie.tools.selectorLabels" . }}
{{ include "kaddie.labels" . }}
{{- end -}}

{{/* kaddie-tools chart refusals. Included from the Deployment. */}}
{{- define "kaddie.tools.validate" -}}
{{- $t := .Values.tools -}}
{{- if gt (len $t.sources) 0 -}}
{{- fail (printf "tools.sources lists %d external sources, but the v1 kaddie-tools binary serves the built-in tools only: external sources arrive with T9.1 (v1.1)" (len $t.sources)) -}}
{{- end -}}
{{- if not $t.redactionKeySecretName -}}
{{- fail "tools.redactionKeySecretName is empty: name the Secret that holds the redaction key as hmacKey" -}}
{{- end -}}
{{- end -}}

{{/* The mount path of every volume of the pod. */}}
{{- define "kaddie.tools.mountPaths" -}}
{{- toJson (dict "config" "/etc/kaddie-tools" "sa-token" "/var/run/secrets/kubernetes.io/serviceaccount" "tls" "/var/run/secrets/kaddie/tls" "redaction-key" "/var/run/secrets/kaddie/redaction" "tmp" "/tmp") -}}
{{- end -}}

{{/* config.yaml, in the shape of kaddie-tools tab §5. */}}
{{- define "kaddie.tools.config" -}}
{{- $t := .Values.tools -}}
{{- $cfg := dict
  "defaults" $t.defaults
  "sources" $t.sources
  "agentRead" (dict "ownership" .Values.agentRead.ownership)
  "proposals" (dict "expirySeconds" .Values.proposals.expirySeconds) -}}
{{- toYaml $cfg -}}
{{- end -}}
