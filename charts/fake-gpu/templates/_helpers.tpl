{{- define "fake-gpu.fullname" -}}
{{- $name := .Values.nameOverride | default .Chart.Name -}}
{{- $full := ternary .Release.Name (printf "%s-%s" .Release.Name $name) (contains $name .Release.Name) -}}
{{- .Values.fullnameOverride | default $full | replace "." "-" | trunc 37 | trimSuffix "-" -}}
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

{{/* For resources whose own app.kubernetes.io/name is not the chart's. */}}
{{- define "fake-gpu.tags" -}}
app.kubernetes.io/instance: {{ .Release.Name }}
app.kubernetes.io/managed-by: {{ .Release.Service }}
{{- end }}

{{/* "true" for a profile of a WSL guest, which keeps no AMD SMI state. */}}
{{- define "fake-gpu.wsl" -}}
{{- if eq ((.Files.Get (printf "profiles/%s.yaml" .Values.gpu.profile) | fromYaml).mode | default "") "wsl" }}true{{ end }}
{{- end }}

{{/*
"true" when the metrics exporter runs. Unset, it runs except on a WSL profile,
where it has no AMD SMI state to read and would crash-loop.
*/}}
{{- define "fake-gpu.exporter" -}}
{{- $on := .Values.metricsExporter.enabled }}
{{- if kindIs "invalid" $on }}{{ $on = not (include "fake-gpu.wsl" .) }}{{ end }}
{{- if $on }}true{{ end }}
{{- end }}

{{/* "true" when the bundled Prometheus and Grafana run; unset, except on a WSL profile. */}}
{{- define "fake-gpu.monitoring" -}}
{{- $on := .Values.monitoring.enabled }}
{{- if kindIs "invalid" $on }}{{ $on = not (include "fake-gpu.wsl" .) }}{{ end }}
{{- if $on }}true{{ end }}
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
{{- include "fake-gpu.placementOf" .Values }}
{{- end }}

{{- define "fake-gpu.hardened" -}}
allowPrivilegeEscalation: false
capabilities: {drop: [ALL]}
seccompProfile: {type: RuntimeDefault}
{{- end }}

{{/* Takes a dict with nodeSelector and tolerations. */}}
{{- define "fake-gpu.placementOf" -}}
{{- with .nodeSelector }}
nodeSelector: {{- toYaml . | nindent 2 }}
{{- end }}
{{- with .tolerations }}
tolerations: {{- toYaml . | nindent 2 }}
{{- end }}
{{- end }}

{{/*
Directories of the node in a container, as a list of dicts: name, host, at,
and optionally ro, propagate or must (it has to exist, else it is created).
mounts is the container's side of it, volumes the pod's.
*/}}
{{- define "fake-gpu.mounts" -}}
{{- range . }}
- name: {{ .name }}
  mountPath: {{ .at }}
  {{- if .ro }}
  readOnly: true
  {{- end }}
  {{- if .propagate }}
  mountPropagation: Bidirectional
  {{- end }}
{{- end }}
{{- end }}

{{- define "fake-gpu.volumes" -}}
{{- range . }}
- name: {{ .name }}
  hostPath: {path: {{ .host }}, type: {{ ternary "Directory" "DirectoryOrCreate" (hasKey . "must") }}}
{{- end }}
{{- end }}

{{/*
A ServiceAccount with one role of its own. Takes a dict: name, namespace,
rules, cluster (rules for the whole cluster), and annotations.
*/}}
{{- define "fake-gpu.account" -}}
{{- $kind := ternary "ClusterRole" "Role" (hasKey . "cluster") }}
{{- $role := ternary (printf "%s-%s" .name .namespace) .name (hasKey . "cluster") }}
{{- $about := dict "name" $role "annotations" (.annotations | default dict) }}
{{- if not .cluster }}
{{- $_ := set $about "namespace" .namespace }}
{{- end }}
apiVersion: v1
kind: ServiceAccount
metadata: {{- dict "name" .name "namespace" .namespace "annotations" $about.annotations | toYaml | nindent 2 }}
---
apiVersion: rbac.authorization.k8s.io/v1
kind: {{ $kind }}
metadata: {{- toYaml $about | nindent 2 }}
rules: {{- .rules | nindent 2 }}
---
apiVersion: rbac.authorization.k8s.io/v1
kind: {{ $kind }}Binding
metadata: {{- toYaml $about | nindent 2 }}
roleRef: {apiGroup: rbac.authorization.k8s.io, kind: {{ $kind }}, name: {{ $role }}}
subjects:
  - {kind: ServiceAccount, name: {{ .name }}, namespace: {{ .namespace }}}
{{- end }}
