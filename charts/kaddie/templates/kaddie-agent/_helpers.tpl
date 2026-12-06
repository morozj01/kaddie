{{- define "kaddie.agent.selectorLabels" -}}
app.kubernetes.io/name: kaddie-agent
{{- end -}}

{{- define "kaddie.agent.labels" -}}
{{ include "kaddie.agent.selectorLabels" . }}
{{ include "kaddie.labels" . }}
{{- end -}}

{{/*
config.yaml, in the shape of the agent ConfigMap sample. Numbers are cast to
integers here because Helm reads every YAML number as a float, and toYaml
would print 3500000 as 3.5e+06, which the agent refuses.
*/}}
{{- define "kaddie.agent.config" -}}
{{- $a := .Values.agent -}}
{{- $ns := include "kaddie.namespace" . -}}
{{- $llm := dict
  "provider" $a.llm.provider
  "endpoint" $a.llm.endpoint
  "model" $a.llm.model
  "credentialsSecret" $a.llmSecretName
  "contextWindowTokens" (int64 $a.llm.contextWindowTokens)
  "maxOutputTokens" (int64 $a.llm.maxOutputTokens)
  "timeoutSeconds" (int64 $a.llm.timeoutSeconds)
  "promptSet" $a.llm.promptSet -}}
{{- $budgets := dict
  "maxTurns" (int64 $a.budgets.maxTurns)
  "maxToolCalls" (int64 $a.budgets.maxToolCalls)
  "maxInputTokensPerRun" (int64 $a.budgets.maxInputTokensPerRun)
  "wallClock" $a.budgets.wallClock
  "maxProposals" (int64 $a.budgets.maxProposals)
  "maxReadProposals" (int64 $a.budgets.maxReadProposals) -}}
{{- $ctx := dict
  "clearAt" $a.context.clearAt
  "summarizeAt" $a.context.summarizeAt
  "keepRecentToolResults" (int64 $a.context.keepRecentToolResults)
  "keepRecentTurns" (int64 $a.context.keepRecentTurns)
  "tailRecords" (int64 $a.context.tailRecords)
  "maxCompactionsPerRun" (int64 $a.context.maxCompactionsPerRun)
  "headerBytes" (int64 $a.context.headerBytes)
  "caseFileBytes" (int64 $a.context.caseFileBytes)
  "tailBytes" (int64 $a.context.tailBytes) -}}
{{- $cfg := dict
  "llm" $llm
  "budgets" $budgets
  "context" $ctx
  "transcriptLogging" $a.transcriptLogging
  "endpoints" (dict
    "sessions" (printf "https://kaddie-sessions.%s.svc:%d" $ns (int .Values.sessions.api.port))
    "tools" (printf "https://kaddie-tools.%s.svc:8443" $ns)) -}}
{{- toYaml $cfg -}}
{{- end -}}
