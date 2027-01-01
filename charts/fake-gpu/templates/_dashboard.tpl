{{/* files/dashboard.yaml as the JSON Grafana loads. */}}
{{- define "fake-gpu.dashboard" -}}
{{- $file := .Files.Get "files/dashboard.yaml" | fromYaml }}
{{- $panels := list }}
{{- $y := 0 }}
{{- range $row := $file.rows }}
{{- $n := len $row.panels }}
{{- range $i, $p := $row.panels }}
{{- $x := div (mul 24 $i) $n }}
{{- $panel := deepCopy (get $file.kinds $p.kind) }}
{{- $now := has $panel.type (list "stat" "table") }}
{{- $query := $p.query }}
{{- /* AMD's exporter names the pod on a GPU, so each new pod starts another
       series. One line per GPU has to leave those labels out. */}}
{{- if and (not $now) (hasPrefix "amd_" $query) }}
{{- $query = printf "max by (hostname, gpu_id) (%s)" $query }}
{{- end }}
{{- $target := dict "refId" "A" "expr" $query "instant" $now "range" (not $now) "legendFormat" (ternary $p.title "{{hostname}}{{instance}} GPU {{gpu_id}}" $now) }}
{{- if eq $panel.type "table" }}
{{- $_ := set $target "format" "table" }}
{{- end }}
{{- $_ := mustMergeOverwrite $panel (dict
    "id" (add (len $panels) 1)
    "title" $p.title
    "description" ($p.about | default "")
    "datasource" (dict "type" "prometheus" "uid" "prometheus")
    "gridPos" (dict "x" $x "y" $y "w" (sub (div (mul 24 (add $i 1)) $n) $x) "h" $row.height)
    "fieldConfig" (dict "defaults" ($p.field | default dict))
    "targets" (list $target)) }}
{{- $panels = append $panels $panel }}
{{- end }}
{{- $y = add $y $row.height }}
{{- end }}
{{- dict "uid" "fake-gpu" "title" $file.title "schemaVersion" 39 "refresh" "5s" "time" (dict "from" "now-15m" "to" "now") "panels" $panels | toJson }}
{{- end }}
