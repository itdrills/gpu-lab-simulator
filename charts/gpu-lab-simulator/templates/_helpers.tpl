{{- define "gls.fullname" -}}
{{- printf "%s-device-plugin" .Release.Name | trunc 63 | trimSuffix "-" -}}
{{- end -}}

{{- define "gls.selectorLabels" -}}
app.kubernetes.io/name: {{ .Chart.Name }}
app.kubernetes.io/instance: {{ .Release.Name }}
app.kubernetes.io/component: device-plugin
{{- end -}}

{{- define "gls.labels" -}}
{{ include "gls.selectorLabels" . }}
app.kubernetes.io/version: {{ .Chart.AppVersion | quote }}
app.kubernetes.io/managed-by: {{ .Release.Service }}
helm.sh/chart: {{ printf "%s-%s" .Chart.Name .Chart.Version }}
simulator.itdrills.com/simulated: "true"
{{- end -}}

{{/* AMD presets start with "mi" (internal/inventory/presets.go). */}}
{{- define "gls.metrics.component" -}}
{{- if hasPrefix "mi" (.Values.inventory.devices.preset | default "") }}amd-exporter{{ else }}dcgm-exporter{{ end -}}
{{- end -}}

{{- define "gls.metrics.port" -}}
{{- if eq (include "gls.metrics.component" .) "amd-exporter" }}5000{{ else }}9400{{ end -}}
{{- end -}}

{{- define "gls.metrics.fullname" -}}
{{- printf "%s-%s" .Release.Name (include "gls.metrics.component" .) | trunc 63 | trimSuffix "-" -}}
{{- end -}}

{{- define "gls.metrics.selectorLabels" -}}
app.kubernetes.io/name: {{ .Chart.Name }}
app.kubernetes.io/instance: {{ .Release.Name }}
app.kubernetes.io/component: {{ include "gls.metrics.component" . }}
{{- end -}}

{{- define "gls.metrics.labels" -}}
{{ include "gls.metrics.selectorLabels" . }}
app.kubernetes.io/version: {{ .Chart.AppVersion | quote }}
app.kubernetes.io/managed-by: {{ .Release.Service }}
helm.sh/chart: {{ printf "%s-%s" .Chart.Name .Chart.Version }}
simulator.itdrills.com/simulated: "true"
{{- end -}}

{{- define "gls.image" -}}
{{- if not .Values.image.repository -}}
{{- fail "image.repository is required" -}}
{{- end -}}
{{- if .Values.image.digest -}}
{{ .Values.image.repository }}@{{ .Values.image.digest }}
{{- else -}}
{{ .Values.image.repository }}:{{ .Values.image.tag | default .Chart.AppVersion }}
{{- end -}}
{{- end -}}
