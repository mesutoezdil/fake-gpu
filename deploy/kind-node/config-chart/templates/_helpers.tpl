{{/* What is reachable from the host, as JSON: node port to host port. */}}
{{- define "ports" -}}
{{- $console := .Values.dashboard.enabled }}
{{- $grafana := and .Values.monitoring.enabled .Values.monitoring.grafana.enabled }}
{{- if and $console $grafana }}
  {{- if eq (int .Values.kind.mockDashboardPort) (int .Values.kind.grafanaPort) }}
    {{- fail "kind.mockDashboardPort and kind.grafanaPort must differ" }}
  {{- end }}
  {{- if eq (int .Values.dashboard.nodePort) (int .Values.monitoring.grafana.nodePort) }}
    {{- fail "dashboard.nodePort and monitoring.grafana.nodePort must differ" }}
  {{- end }}
{{- end }}
{{- dict "console" $console "grafana" $grafana | toJson }}
{{- end }}
