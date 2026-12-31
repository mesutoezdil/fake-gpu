{{- define "fake-gpu.fullname" -}}
{{- $name := .Values.nameOverride | default .Chart.Name -}}
{{- $full := ternary .Release.Name (printf "%s-%s" .Release.Name $name) (contains $name .Release.Name) -}}
{{- .Values.fullnameOverride | default $full | trunc 37 | trimSuffix "-" -}}
{{- end }}

{{- define "fake-gpu.selector" -}}
app.kubernetes.io/name: {{ .Values.nameOverride | default .Chart.Name }}
app.kubernetes.io/instance: {{ .Release.Name }}
{{- end }}

{{- define "fake-gpu.labels" -}}
{{ include "fake-gpu.selector" . }}
app.kubernetes.io/version: {{ .Chart.AppVersion }}
app.kubernetes.io/managed-by: {{ .Release.Service }}
{{- end }}

{{- define "fake-gpu.partition" -}}
{{ .Values.gpu.partition | default "SPX" }}
{{- end }}

{{- define "fake-gpu.image" -}}
{{ .Values.image.repository }}:{{ .Values.image.tag | default .Chart.AppVersion }}
{{- end }}

{{/* Changes exactly when the GPUs on the node do. */}}
{{- define "fake-gpu.configHash" -}}
{{- $profile := .Files.Get (printf "profiles/%s.yaml" .Values.gpu.profile) -}}
{{- list $profile (include "fake-gpu.partition" .) .Values.mockRootDir | join "\n" | sha256sum | trunc 10 -}}
{{- end }}

{{/*
AMD's device plugin and GPU Agent look for GPUs once, at startup. Hold them
back until this node's agent has rendered the current configuration. The
Service name carries the configuration hash, so an agent that still serves the
previous profile does not count, and a new profile restarts the pod. The
agent's own image does the waiting, as the node has it already.
*/}}
{{- define "fake-gpu.waitForAgent" -}}
- name: wait-for-agent
  image: {{ include "fake-gpu.image" . }}
  imagePullPolicy: {{ .Values.image.pullPolicy }}
  command:
    - sh
    - -c
    - until wget -qO /dev/null -T 2 "$AGENT"; do sleep 1; done
  env:
    - name: AGENT
      value: http://{{ include "fake-gpu.fullname" . }}-agent-{{ include "fake-gpu.configHash" . }}.{{ .Release.Namespace }}.svc:{{ .Values.api.port }}/healthz
{{- end }}

{{- define "fake-gpu.placement" -}}
{{- with .Values.nodeSelector }}
nodeSelector: {{- toYaml . | nindent 2 }}
{{- end }}
{{- with .Values.tolerations }}
tolerations: {{- toYaml . | nindent 2 }}
{{- end }}
{{- end }}
