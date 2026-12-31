{{/* vim: set filetype=mustache: */}}
{{/*
Expand the name of the chart.
*/}}
{{- define "console.name" -}}
{{- default .Chart.Name .Values.nameOverride | trunc 63 | trimSuffix "-" -}}
{{- end -}}

{{/*
Create a default fully qualified app name.
We truncate at 63 chars because some Kubernetes name fields are limited to this (by the DNS naming spec).
If release name contains chart name it will be used as a full name.
*/}}
{{- define "console.fullname" -}}
{{- if .Values.fullnameOverride -}}
{{- .Values.fullnameOverride | trunc 63 | trimSuffix "-" -}}
{{- else -}}
{{- $name := default .Chart.Name .Values.nameOverride -}}
{{- if contains $name .Release.Name -}}
{{- .Release.Name | trunc 63 | trimSuffix "-" -}}
{{- else -}}
{{- printf "%s-%s" .Release.Name $name | trunc 63 | trimSuffix "-" -}}
{{- end -}}
{{- end -}}
{{- end -}}

{{/*
Create chart name and version as used by the chart label.
*/}}
{{- define "console.chart" -}}
{{- printf "%s-%s" .Chart.Name .Chart.Version | replace "+" "_" | trunc 63 | trimSuffix "-" -}}
{{- end -}}


{{- define "console.annotations" -}}
platform.plural.sh/repository-url: https://github.com/pluralsh/plural.git
{{- end -}}

{{/*
Common labels
*/}}
{{- define "console.labels" -}}
app.kubernetes.io/name: {{ include "console.name" . }}
helm.sh/chart: {{ include "console.chart" . }}
app.kubernetes.io/instance: {{ .Release.Name }}
{{- if .Chart.AppVersion }}
app.kubernetes.io/version: {{ .Chart.AppVersion | quote }}
{{- end }}
app.kubernetes.io/managed-by: {{ .Release.Service }}
{{- end -}}

{{- define "console.migration-name" -}}
console-migration-{{ .Release.Revision }}
{{- end -}}

{{- define "console.plural-config" -}}
apiVersion: platform.plural.sh/v1alpha1
kind: Config
metadata:
  name: prod
spec: {{ .Values.secrets.config | toYaml | nindent 2 }}
{{- end -}}

{{- define "console.env" -}}
- name: HOST
  value: {{ .Values.ingress.console_dns }}
{{- if .Values.externalIngress.hostname }}
- name: EXT_HOST
  value: {{ .Values.externalIngress.hostname | quote }}
{{- end }}
- name: CONSOLE_VERSION
  value: {{ .Chart.AppVersion | quote }}
- name: KAS_DNS
  value: {{ .Values.ingress.kas_dns }}
- name: NAMESPACE
  valueFrom:
    fieldRef:
      fieldPath: metadata.namespace
- name: POD_IP
  valueFrom:
    fieldRef:
      fieldPath: status.podIP
{{ if .Values.cloud.pgRootCert }}
- name: PGSSLROOTCERT
  value: '/opt/app/certs/ca.cert'
{{ end }}
- name: POD_NAME
  valueFrom:
    fieldRef:
      fieldPath: metadata.name
- name: POSTGRES_URL
  valueFrom:
    secretKeyRef:
      name: {{ .Values.postgres.dsnSecret | quote }}
      key: {{ .Values.postgres.dsnKey | quote }}
      optional: true
{{- end -}}

{{- define "console.gatewayApi.hostnames" -}}
{{- if . }}
hostnames:
- {{ . | quote }}
{{- end }}
{{- end }}

{{- define "console.gatewayApi.parentRefs" }}
{{- $parentRefs := .parentRefs | default .Values.gatewayApi.parentRefs }}
{{- range $parentRefs }}
- name: {{ .name }}
  {{- with .namespace }}
  namespace: {{ . }}
  {{- end }}
  {{- with .sectionName }}
  sectionName: {{ . }}
  {{- end }}
  {{- with .group }}
  group: {{ . }}
  {{- end }}
  {{- with .kind }}
  kind: {{ . }}
  {{- end }}
{{- end }}
{{- end }}

{{- define "console.gatewayApi.annotations" -}}
{{- $base := default dict .base -}}
{{- $extra := default dict .extra -}}
{{- $merged := mergeOverwrite (deepCopy $base) $extra -}}
{{- if $merged }}
annotations:
{{ toYaml $merged | indent 2 }}
{{- end }}
{{- end }}

{{/*
Local embedding server selector labels.
*/}}
{{- define "embedding-server.selectorLabels" -}}
app.kubernetes.io/name: embedding-server
app.kubernetes.io/instance: {{ .Release.Name }}
{{- end -}}

{{/*
Local embedding server labels.
*/}}
{{- define "embedding-server.labels" -}}
helm.sh/chart: {{ include "console.chart" . }}
{{ include "embedding-server.selectorLabels" . }}
app.kubernetes.io/managed-by: {{ .Release.Service }}
{{- end -}}

{{/*
Local embedding server pod labels. Selector labels always take precedence over
custom pod labels so the Deployment and Service selectors cannot be changed.
*/}}
{{- define "embedding-server.podLabels" -}}
{{- $labels := deepCopy (default (dict) .Values.ai.localEmbeddings.podLabels) -}}
{{- $selectorLabels := include "embedding-server.selectorLabels" . | fromYaml -}}
{{- toYaml (mergeOverwrite $labels $selectorLabels) -}}
{{- end -}}

{{/*
Custom CA volumeMounts for console / KAS containers.
*/}}
{{- define "console.certs.volumeMounts" -}}
{{- range $cert := .Values.certs }}
- name: {{ $cert.name }}
  mountPath: /etc/ssl/certs/{{ $cert.file }}
  subPath: {{ $cert.file }}
  readOnly: true
{{- end }}
{{- end -}}

{{/*
Custom CA volumes backed by chart-rendered ConfigMaps.
*/}}
{{- define "console.certs.volumes" -}}
{{- range $cert := .Values.certs }}
- name: {{ $cert.name }}
  configMap:
    name: {{ include "console.fullname" $ }}-{{ $cert.name }}
    defaultMode: 0644
{{- end }}
{{- end -}}

{{/*
Checksum of chart-managed CA data so pods with subPath mounts restart on rotation.
*/}}
{{- define "console.certs.checksum" -}}
{{- if .Values.certs -}}
{{- .Values.certs | toYaml | sha256sum -}}
{{- end -}}
{{- end -}}

{{/*
Agent helm values for bootstrap. Chart certs are merged into agentHelmValues so
private-CA installs can still set custom agent values (e.g. vendored images).
User-provided keys win over the CA defaults (deep merge).
*/}}
{{- define "console.agentHelmValues" -}}
{{- if or .Values.console.config.agentHelmValues .Values.certs -}}
{{- $ca := dict -}}
{{- if .Values.certs -}}
{{- $ca = dict "certs" .Values.certs "spawnedWorkloads" (dict "caBundle" (dict "enabled" true)) -}}
{{- end -}}
{{- $user := .Values.console.config.agentHelmValues | default dict -}}
{{- mergeOverwrite (deepCopy $ca) $user | toYaml -}}
{{- end -}}
{{- end -}}

{{/*
Mount large agent helm values from a Secret file instead of envFrom.
Merged CA PEMs blow ARG_MAX when injected as CONSOLE_AGENT_HELM_VALUES.
*/}}
{{- define "console.agentHelmValues.volume" -}}
{{- if include "console.agentHelmValues" . }}
- name: agent-helm-values
  secret:
    secretName: console-agent-helm-values
    defaultMode: 0644
{{- end -}}
{{- end -}}

{{- define "console.agentHelmValues.volumeMount" -}}
{{- if include "console.agentHelmValues" . }}
- name: agent-helm-values
  mountPath: /etc/console/agent-helm-values.yaml
  subPath: values.yaml
  readOnly: true
{{- end -}}
{{- end -}}

{{- define "console.agentHelmValues.env" -}}
{{- if include "console.agentHelmValues" . }}
- name: CONSOLE_AGENT_HELM_VALUES_PATH
  value: /etc/console/agent-helm-values.yaml
{{- end -}}
{{- end -}}

{{/* Must match Console.SecretStore.placeholder/0, which the runtime treats as unset */}}
{{- define "console.secretStore.placeholder" -}}
__PLRL_SECRET_STORE_PLACEHOLDER__
{{- end -}}

{{- define "console.secretStore.validate" -}}
{{- if not (has .Values.secretStore.provider (list "aws" "gcp" "azure" "vault")) -}}
{{- fail "secretStore.provider must be one of aws, gcp, azure, vault when secretStore.enabled is true" -}}
{{- end -}}
{{- if not .Values.secretStore.name -}}
{{- fail "secretStore.name is required when secretStore.enabled is true" -}}
{{- end -}}
{{- end -}}

{{/* podLabels, plus the AKS workload identity label when azure secret store is enabled so the webhook injects its token */}}
{{- define "console.podLabels" -}}
{{- $labels := deepCopy (.Values.podLabels | default dict) -}}
{{- if and .Values.secretStore.enabled (eq .Values.secretStore.provider "azure") -}}
{{- $_ := set $labels "azure.workload.identity/use" "true" -}}
{{- end -}}
{{- if $labels -}}
{{ toYaml $labels }}
{{- end -}}
{{- end -}}
