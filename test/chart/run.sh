#!/usr/bin/env bash
# What the chart has to render, and what it has to refuse. Needs only Helm.
set -euo pipefail
ROOT=$(cd "$(dirname "$0")/../.." && pwd)
source "$ROOT/test/chart/render.sh"
PLUGIN=(--set 'dra.enabled=false,devicePlugin.enabled=true')

for profile in "$ROOT"/profiles/*.yaml; do
    name=$(basename "$profile" .yaml)
    render all --set "gpu.profile=$name"
    has "$OUT/all" "$(grep -m1 'product_name' "$profile")"
done
pass "every profile renders its own card"

rejects 'choose one of: mi210, mi250x' --set gpu.profile=mi999
rejects 'needs gpu.profile=mi300x' --set gpu.partition=DPX,gpu.profile=mi210
rejects '/gpu/partition' --set gpu.partition=CPX
rejects 'disable one' --set devicePlugin.enabled=true
rejects 'needs metricsExporter.enabled' --set metricsExporter.enabled=false
pass "impossible GPU, allocator and monitoring settings are refused"

rejects "'proflie' not allowed" --set gpu.proflie=mi210
rejects "'devicePlugins' not allowed" --set devicePlugins.enabled=true
rejects '/monitoring/grafana/nodePort' --set monitoring.grafana.nodePort=70000
rejects '/mockRootDir' --set mockRootDir=relative
pass "misspelt keys and malformed values are refused"

render plugin "${PLUGIN[@]}"
lacks "$OUT/plugin" ':latest'
has "$OUT/plugin" '-pulse=10'
# The device plugin and the exporter meet in the directory of the health socket.
for component in device-plugin metrics-exporter; do
    render part "${PLUGIN[@]}" --show-only "templates/$component.yaml"
    has "$OUT/part" 'mountPath: /var/lib/amd-metrics-exporter'
    has "$OUT/part" 'path: /var/lib/fake-gpu/health'
done
pass "the device plugin gets GPU health from the exporter"

# hash_of COMPONENT [HELM ARGS...]: the agent Service a component waits for.
hash_of() {
    local component=$1
    shift
    render part "${PLUGIN[@]}" --show-only "templates/$component.yaml" "$@"
    grep -o 'http://fake-gpu-agent-[0-9a-f]*' "$OUT/part" || fail "$component does not wait for the agent"
}
for component in device-plugin metrics-exporter; do
    base=$(hash_of "$component")
    [ "$base" = "$(hash_of "$component" --set api.port=9000)" ] || fail "$component restarts without a GPU change"
    [ "$base" != "$(hash_of "$component" --set gpu.profile=mi210)" ] || fail "$component ignores a new profile"
    [ "$base" != "$(hash_of "$component" --set gpu.partition=DPX)" ] || fail "$component ignores a new partition"
done
render agent "${PLUGIN[@]}" --show-only templates/agent.yaml
has "$OUT/agent" "name: ${base#http://}"
pass "the device plugin and the exporter start after the agent and follow the profile"

render monitored
for metric in $(grep -oE 'gpu_\([a-z_|]+\)' "$OUT/monitored" | head -1 | tr -d '()' | sed 's/^gpu_//' | tr '|' ' '); do
    has "$ROOT/charts/fake-gpu/files/grafana-dashboard.yaml" "\"gpu_$metric\""
done
pass "every agent metric Prometheus keeps has a panel"

cmp -s "$ROOT/deploy/metrics-exporter/grafana-dashboard.yaml" "$ROOT/charts/fake-gpu/files/grafana-dashboard.yaml" ||
    fail "the two monitoring stacks have different dashboards"
pass "both monitoring stacks use one dashboard"

for check in dra demo driver_mock; do "$ROOT/test/chart/$check.sh"; done
