{{- define "flux-retro.name" -}}
{{- default .Chart.Name .Values.nameOverride | trunc 63 | trimSuffix "-" }}
{{- end }}

{{- define "flux-retro.fullname" -}}
{{- if .Values.fullnameOverride }}
{{- .Values.fullnameOverride | trunc 63 | trimSuffix "-" }}
{{- else }}
{{- $name := default .Chart.Name .Values.nameOverride }}
{{- if contains $name .Release.Name }}
{{- .Release.Name | trunc 63 | trimSuffix "-" }}
{{- else }}
{{- printf "%s-%s" .Release.Name $name | trunc 63 | trimSuffix "-" }}
{{- end }}
{{- end }}
{{- end }}

{{- define "flux-retro.selectorLabels" -}}
app.kubernetes.io/name: {{ include "flux-retro.name" . }}
app.kubernetes.io/instance: {{ .Release.Name }}
{{- end }}

{{- define "flux-retro.labels" -}}
helm.sh/chart: {{ printf "%s-%s" .Chart.Name .Chart.Version | replace "+" "_" | trunc 63 | trimSuffix "-" }}
{{ include "flux-retro.selectorLabels" . }}
app.kubernetes.io/version: {{ .Chart.AppVersion | quote }}
app.kubernetes.io/managed-by: {{ .Release.Service }}
{{- end }}

{{/* Name of the Secret holding oidc-client-secret and session-key (DEP-4). */}}
{{- define "flux-retro.secretName" -}}
{{- default (include "flux-retro.fullname" .) .Values.oidc.existingSecret }}
{{- end }}

{{/*
DEP-7: an unauthenticated UI is never the accidental default. Rendering fails
unless OIDC is configured or insecureNoAuth is set explicitly.
*/}}
{{- define "flux-retro.validate" -}}
{{- if not .Values.insecureNoAuth }}
{{- if not .Values.oidc.issuerURL }}
{{- fail "flux-retro: oidc.issuerURL is required. Configure OIDC (oidc.issuerURL, oidc.clientID, oidc.redirectURL and oidc.clientSecret or oidc.existingSecret), or set insecureNoAuth=true to run WITHOUT authentication for local development (the UI is then reachable only through kubectl port-forward)." }}
{{- end }}
{{- if not .Values.oidc.clientID }}
{{- fail "flux-retro: oidc.clientID is required when oidc.issuerURL is set." }}
{{- end }}
{{- if not .Values.oidc.redirectURL }}
{{- fail "flux-retro: oidc.redirectURL is required when oidc.issuerURL is set (https://<host>/auth/callback)." }}
{{- end }}
{{- end }}
{{- if not (has .Values.scanMode (list "annotated" "all")) }}
{{- fail (printf "flux-retro: scanMode must be \"annotated\" or \"all\", got %q." .Values.scanMode) }}
{{- end }}
{{- end }}
