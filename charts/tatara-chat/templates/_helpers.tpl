{{/*
Expand the name of the chart.
*/}}
{{- define "tatara-chat.name" -}}
{{- default .Chart.Name .Values.nameOverride | trunc 63 | trimSuffix "-" }}
{{- end }}

{{/*
Create a default fully qualified app name.
We truncate at 63 chars because some Kubernetes name fields are limited to this (by the DNS naming spec).
If release name contains chart name it will be used as a full name.
*/}}
{{- define "tatara-chat.fullname" -}}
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

{{/*
Create chart name and version as used by the chart label.
*/}}
{{- define "tatara-chat.chart" -}}
{{- printf "%s-%s" .Chart.Name .Chart.Version | replace "+" "_" | trunc 63 | trimSuffix "-" }}
{{- end }}

{{/*
Common labels
*/}}
{{- define "tatara-chat.labels" -}}
helm.sh/chart: {{ include "tatara-chat.chart" . }}
{{ include "tatara-chat.selectorLabels" . }}
{{- if .Chart.AppVersion }}
app.kubernetes.io/version: {{ .Chart.AppVersion | quote }}
{{- end }}
app.kubernetes.io/managed-by: {{ .Release.Service }}
{{- end }}

{{/*
Selector labels
*/}}
{{- define "tatara-chat.selectorLabels" -}}
app.kubernetes.io/name: {{ include "tatara-chat.name" . }}
app.kubernetes.io/instance: {{ .Release.Name }}
{{- end }}

{{/*
Create the name of the service account to use
*/}}
{{- define "tatara-chat.serviceAccountName" -}}
{{- if .Values.serviceAccount.create }}
{{- default (include "tatara-chat.fullname" .) .Values.serviceAccount.name }}
{{- else }}
{{- default "default" .Values.serviceAccount.name }}
{{- end }}
{{- end }}

{{/*
Map camelCase values.* scalars to UPPER_SNAKE ConfigMap keys.
Strict: values.yaml carries only scalars; this macro is the single mapping point.
*/}}
{{- define "tatara-chat.envConfig" -}}
HTTP_ADDR: {{ .Values.httpAddr | quote }}
DB_CONNECT_TIMEOUT: {{ .Values.dbConnectTimeout | quote }}
OIDC_ISSUER: {{ .Values.oidcIssuer | quote }}
OIDC_AUDIENCE: {{ .Values.oidcAudience | quote }}
ROOM_TTL: {{ .Values.roomTtl | quote }}
ROOM_MAX_AGE: {{ .Values.roomMaxAge | quote }}
ROOM_RETENTION: {{ .Values.roomRetention | quote }}
SWEEP_INTERVAL: {{ .Values.sweepInterval | quote }}
MAX_POLL_WAIT: {{ .Values.maxPollWait | quote }}
POLL_WAIT_INTERVAL: {{ .Values.pollWaitInterval | quote }}
MAX_POLL_BATCH: {{ .Values.maxPollBatch | quote }}
LOG_LIMIT_DEFAULT: {{ .Values.logLimitDefault | quote }}
LOG_LIMIT_MAX: {{ .Values.logLimitMax | quote }}
LIST_ROOMS_LIMIT_DEFAULT: {{ .Values.listRoomsLimitDefault | quote }}
LIST_ROOMS_LIMIT_MAX: {{ .Values.listRoomsLimitMax | quote }}
MAX_MESSAGE_BYTES: {{ .Values.maxMessageBytes | quote }}
MAX_NAME_LEN: {{ .Values.maxNameLen | quote }}
LOG_LEVEL: {{ .Values.logLevel | quote }}
OTLP_ENDPOINT: {{ .Values.otlpEndpoint | quote }}
{{- end -}}
