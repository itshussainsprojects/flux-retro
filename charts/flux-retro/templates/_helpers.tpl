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

{{/*
DEP-13: the host names LAN mode answers for, comma-separated: those of the
route and of the ingress, when enabled, and lanMode.hosts.
*/}}
{{- define "flux-retro.lanHosts" -}}
{{- $hosts := list }}
{{- if .Values.httpRoute.enabled }}
{{- range .Values.httpRoute.hostnames }}{{- $hosts = append $hosts . }}{{- end }}
{{- end }}
{{- if .Values.ingress.enabled }}
{{- range .Values.ingress.hosts }}{{- $hosts = append $hosts .host }}{{- end }}
{{- end }}
{{- range .Values.lanMode.hosts }}{{- $hosts = append $hosts . }}{{- end }}
{{- join "," (uniq (compact $hosts)) }}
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
{{- if .Values.lanMode.enabled }}
{{- /* DEP-13: LAN mode is one of three ways in, never two at once. */ -}}
{{- if .Values.insecureNoAuth }}
{{- fail "flux-retro: lanMode.enabled and insecureNoAuth cannot be combined. insecureNoAuth is reachable by port-forward only; lanMode is served through the Service. Choose one." }}
{{- end }}
{{- if .Values.oidc.issuerURL }}
{{- fail "flux-retro: lanMode.enabled and oidc.issuerURL cannot be combined. LAN mode has no sign-in. Choose one." }}
{{- end }}
{{- if not (include "flux-retro.lanHosts" .) }}
{{- fail "flux-retro: lanMode.enabled needs a host name to answer for. Enable httpRoute or ingress with a host name, or set lanMode.hosts." }}
{{- end }}
{{- if and .Values.ingress.enabled .Values.ingress.tls }}
{{- fail "flux-retro: lanMode.enabled cannot be combined with ingress.tls. LAN mode is served over plain HTTP only; to serve flux-retro over HTTPS, configure OIDC." }}
{{- end }}
{{- else if not .Values.insecureNoAuth }}
{{- if not .Values.oidc.issuerURL }}
{{- fail "flux-retro: oidc.issuerURL is required. Configure OIDC (oidc.issuerURL, oidc.clientID, oidc.redirectURL and oidc.clientSecret or oidc.existingSecret). To run WITHOUT authentication you must ask for it: lanMode.enabled=true for a network you trust (served through an httpRoute or ingress), or insecureNoAuth=true for local development (the UI is then reachable only through kubectl port-forward)." }}
{{- end }}
{{- if not .Values.oidc.clientID }}
{{- fail "flux-retro: oidc.clientID is required when oidc.issuerURL is set." }}
{{- end }}
{{- if not .Values.oidc.redirectURL }}
{{- fail "flux-retro: oidc.redirectURL is required when oidc.issuerURL is set (https://<host>/auth/callback)." }}
{{- end }}
{{- end }}
{{- /* DEP-12: a route that could not work, or would answer for every host, is refused. */ -}}
{{- if .Values.httpRoute.enabled }}
{{- if .Values.insecureNoAuth }}
{{- fail "flux-retro: httpRoute.enabled cannot be combined with insecureNoAuth=true. Without login the web listener is bound to 127.0.0.1 inside the pod, so a Gateway could never reach it; use kubectl port-forward, or configure OIDC." }}
{{- end }}
{{- if not .Values.httpRoute.parentRefs }}
{{- fail "flux-retro: httpRoute.parentRefs is required when httpRoute.enabled is set: name the Gateway to attach to (name, namespace and, to pick one listener, sectionName)." }}
{{- end }}
{{- range .Values.httpRoute.parentRefs }}
{{- if not .name }}
{{- fail "flux-retro: every entry of httpRoute.parentRefs needs a name, the name of the Gateway." }}
{{- end }}
{{- end }}
{{- if not .Values.httpRoute.hostnames }}
{{- fail "flux-retro: httpRoute.hostnames is required when httpRoute.enabled is set. Without a host name the route would answer for every name the Gateway serves." }}
{{- end }}
{{- end }}
{{- if not (has .Values.scanMode (list "annotated" "all")) }}
{{- fail (printf "flux-retro: scanMode must be \"annotated\" or \"all\", got %q." .Values.scanMode) }}
{{- end }}
{{- end }}
