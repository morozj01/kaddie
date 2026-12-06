{{/*
Kubernetes version gate (base §13, T53). Chart.yaml's kubeVersion already
makes Helm refuse an older cluster; this repeats the check with a message
that names the requirement. Renderers that template without a live cluster,
such as reconcilers, must pass the cluster's version with --kube-version.
In the default TLS mode it also requires cert-manager (T6.13); those
renderers pass --api-versions cert-manager.io/v1 the same way.
Included from namespace.yaml, which every render contains.
*/}}
{{- define "kaddie.versionGate" -}}
{{- if semverCompare "<1.28.0-0" .Capabilities.KubeVersion.Version -}}
{{- fail (printf "kaddie requires Kubernetes 1.28 or later (SelfSubjectReview must be GA); this cluster reports %s" .Capabilities.KubeVersion.Version) -}}
{{- end -}}
{{- if and (eq .Values.tls.mode "certManager") (not (.Capabilities.APIVersions.Has "cert-manager.io/v1")) -}}
{{- fail "kaddie's default tls.mode (certManager) requires cert-manager, but this cluster doesn't serve cert-manager.io/v1: install cert-manager, pass --api-versions cert-manager.io/v1 when rendering without a live cluster, or set tls.mode=existing and create the TLS Secrets yourself" -}}
{{- end -}}
{{- end -}}
