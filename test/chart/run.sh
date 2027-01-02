#!/usr/bin/env bash
# What the chart has to render, and what it has to refuse. Needs only Helm.
set -euo pipefail
ROOT=$(cd "$(dirname "$0")/../.." && pwd)
source "$ROOT/test/chart/render.sh"
PLUGIN=(--set 'dra.enabled=false,devicePlugin.enabled=true')

for profile in "$ROOT"/profiles/*.yaml; do
    name=$(basename "$profile" .yaml)
    if grep -q '^mode: wsl' "$profile"; then
        # No KFD or DRM nodes for the bundled allocators to hand out.
        render all --set "gpu.profile=$name,dra.enabled=false"
    else
        render all --set "gpu.profile=$name"
    fi
    has "$OUT/all" "$(grep -m1 'product_name' "$profile")"
done
pass "every profile renders its own card"

rejects 'choose one of: mi210, mi250x' --set gpu.profile=mi999
rejects 'needs gpu.profile=mi300x' --set gpu.partition=DPX,gpu.profile=mi210
rejects 'no KFD or DRM nodes' --set gpu.profile=rx6900xt
rejects 'no KFD or DRM nodes' --set gpu.profile=rx6900xt,dra.enabled=false,devicePlugin.enabled=true
rejects 'would crash-loop' --set gpu.profile=rx6900xt,dra.enabled=false,metricsExporter.enabled=true
rejects 'no metrics exporter for Prometheus' --set gpu.profile=rx6900xt,dra.enabled=false,monitoring.enabled=true
rejects 'metricsExporter.serviceMonitor' --set gpu.profile=rx6900xt,dra.enabled=false,metricsExporter.serviceMonitor.enabled=true
rejects 'metricsExporter.serviceMonitor' --set gpu.profile=rx6900xt,dra.enabled=false,metricsExporter.dashboard.enabled=true
rejects '/gpu/partition' --set gpu.partition=CPX
rejects 'disable one' --set devicePlugin.enabled=true
rejects 'needs metricsExporter.enabled' --set metricsExporter.enabled=false
pass "impossible GPU, allocator and monitoring settings are refused"

rejects "'proflie' not allowed" --set gpu.proflie=mi210
rejects "'devicePlugins' not allowed" --set devicePlugins.enabled=true
rejects '/monitoring/grafana/nodePort' --set monitoring.grafana.nodePort=70000
rejects '/mockRootDir' --set mockRootDir=relative
rejects '/monitoring/grafana/resources' --set monitoring.grafana.resources.limit.memory=1Gi
rejects '/monitoring/prometheus/resources/limits/memory' --set-json 'monitoring.prometheus.resources.limits.memory=[1]'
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

render boards --set metricsExporter.dashboard.enabled=true
python3 - "$OUT/boards" <<'PY'
import json, re, sys
text = open(sys.argv[1]).read()
bundled, sidecar = (json.loads(json.loads(m)) for m in re.findall(r'^  (?:board|fake-gpu.json): (".*")$', text, re.M))
assert bundled == sidecar, 'the two monitoring stacks have different dashboards'
panels = bundled['panels']
assert all(p['title'] and p['targets'][0]['expr'] for p in panels) and len({p['id'] for p in panels}) == len(panels)
for y in {p['gridPos']['y'] for p in panels}:
    row = [p['gridPos'] for p in panels if p['gridPos']['y'] == y]
    assert [r['x'] for r in row] == [sum(r['w'] for r in row[:i]) for i in range(len(row))] and sum(r['w'] for r in row) == 24, row
    assert len({r['h'] for r in row}) == 1, row
queries = ' '.join(p['targets'][0]['expr'] for p in panels)
for metric in re.search(r'gpu_\(([a-z_|]+)\)', text)[1].split('|'):
    assert 'gpu_' + metric in queries, f'gpu_{metric} is kept but has no panel'
# AMD's exporter puts the pod in its labels, so a bare metric draws a GPU once per pod.
for p in panels:
    expr = p['targets'][0]['expr']
    assert p['type'] != 'table' or 'unit' not in p['fieldConfig']['defaults'], f'{p["title"]}: every number gets the unit, the GPU too'
    assert p['type'] in ('stat', 'table') or not re.match(r'amd_', expr), f'{p["title"]} is not one line per GPU: {expr}'
PY
pass "both monitoring stacks get one dashboard, which shows every metric they keep"

render hardened --set nri.enabled=true
has "$OUT/hardened" 'priorityClassName: system-node-critical'
has "$OUT/hardened" 'livenessProbe:'
render lease --show-only templates/agent.yaml
lacks "$OUT/lease" '--lease-ttl'
render lease --show-only templates/agent.yaml --set agent.leaseTTL=1m
has "$OUT/lease" '--lease-ttl=1m'
rejects '/agent/leaseTTL' --set agent.leaseTTL=soon
render web --show-only templates/monitoring.yaml --set-string 'monitoring.nodeSelector.pool=web' --set 'monitoring.tolerations[0].operator=Exists'
[ "$(grep -c 'pool: web' "$OUT/web")" = 2 ] || fail "Prometheus and Grafana ignore monitoring.nodeSelector"
[ "$(grep -c 'allowPrivilegeEscalation: false' "$OUT/web")" = 2 ] || fail "the monitoring pods are not hardened"
render tags
[ "$(grep -c 'app.kubernetes.io/managed-by: Helm' "$OUT/tags")" -gt 12 ] || fail "resources lack the release labels"
pass "the agent, the monitoring pods and the labels are complete"

# A WSL profile has no AMD SMI state: no exporter and no monitoring stack, and
# the agent and the cleanup hook reach the node's DXCore directory.
render wsl --set gpu.profile=rx6900xt,dra.enabled=false
lacks "$OUT/wsl" 'metrics-exporter'
lacks "$OUT/wsl" 'amd-metrics-exporter'
lacks "$OUT/wsl" 'name: fake-gpu-prometheus'
lacks "$OUT/wsl" 'name: fake-gpu-grafana'
render wsl --set gpu.profile=rx6900xt,dra.enabled=false,metricsExporter.enabled=false,monitoring.enabled=false
lacks "$OUT/wsl" 'metrics-exporter'
render wsl --set gpu.profile=rx6900xt,dra.enabled=false --show-only templates/agent.yaml
has "$OUT/wsl" 'mountPath: /usr/lib/wsl/lib'
has "$OUT/wsl" 'path: /usr/lib/wsl/lib'
render wsl --set gpu.profile=rx6900xt,dra.enabled=false --show-only templates/cleanup.yaml
has "$OUT/wsl" 'path: /usr/lib/wsl/lib'
has "$OUT/wsl" 'libdxcore.so libd3d12.so libd3d12core.so'
render native --show-only templates/agent.yaml
lacks "$OUT/native" '/usr/lib/wsl/lib'
render native --show-only templates/cleanup.yaml
lacks "$OUT/native" '/usr/lib/wsl/lib'
render native
has "$OUT/native" 'name: fake-gpu-metrics-exporter'
has "$OUT/native" 'name: fake-gpu-grafana'
pass "a WSL profile skips the exporter and monitoring, and handles the node's DXCore files"

render unhooked --set cleanup.enabled=false
lacks "$OUT/unhooked" 'post-delete'
render cleanup --show-only templates/cleanup.yaml
has "$OUT/cleanup" 'helm.sh/hook: post-delete'
has "$OUT/cleanup" 'spec.driver=gpu.amd.com'
render cleanup --show-only templates/cleanup.yaml --set dra.enabled=false
lacks "$OUT/cleanup" 'resourceslices'
render cleanup --show-only templates/cleanup.yaml
has "$OUT/cleanup" 'rm -rf /var/lib/kubelet/plugins/gpu.amd.com'
has "$OUT/cleanup" 'rm -f /var/lib/kubelet/plugins_registry/gpu.amd.com-reg.sock'
has "$OUT/cleanup" 'rm -f /var/lib/kubelet/device-plugins/amd.com_gpu'
render cleanup --show-only templates/cleanup.yaml "${PLUGIN[@]}"
has "$OUT/cleanup" 'rm -f /var/lib/kubelet/device-plugins/amd.com_gpu'
lacks "$OUT/cleanup" 'nodes/status'
has "$OUT/cleanup" 'name: plugin-pods-gone'
has "$OUT/cleanup" 'rm -rf /var/lib/kubelet/plugins/gpu.amd.com'
pass "uninstall cleans the nodes, the kubelet's plugin files and the ResourceSlices"

# helm template prints NOTES.txt only with --debug; NOTES are read from the install output.
for source in oci local; do
    helm install fake-gpu "$CHART" -n fake-gpu --dry-run=client --set chartSource=$source > "$OUT/notes-$source"
done
has "$OUT/notes-oci" 'oci://ghcr.io/mesutoezdil/fake-gpu --version'
lacks "$OUT/notes-local" 'oci://'
has "$OUT/notes-local" 'helm upgrade fake-gpu charts/fake-gpu'
pass "the upgrade command follows chartSource"

render safe
lacks "$OUT/safe" 'nodePort'
lacks "$OUT/safe" 'kind: NetworkPolicy'
has "$OUT/safe" 'type: ClusterIP'
render open --set dashboard.enabled=true --set monitoring.grafana.nodePort=30300
has "$OUT/open" 'nodePort: 30080'
has "$OUT/open" 'nodePort: 30300'
render pass --show-only templates/monitoring.yaml --set-string monitoring.grafana.adminPassword=chosen
has "$OUT/pass" 'password: "chosen"'
render pass --show-only templates/monitoring.yaml
lacks "$OUT/pass" 'password: "chosen"'
grep -Eq 'password: "[A-Za-z0-9]{24}"' "$OUT/pass" || fail "Grafana has no generated password"
render policy --show-only templates/networkpolicy.yaml --set networkPolicy.enabled=true --set 'networkPolicy.allowFrom[0].namespaceSelector.matchLabels.team=obs'
has "$OUT/policy" 'kind: NetworkPolicy'
has "$OUT/policy" 'port: 8080'
has "$OUT/policy" 'team: obs'
pass "the defaults open no node port and generate the Grafana password"

for check in dra demo driver_mock; do "$ROOT/test/chart/$check.sh"; done

# The DRA chart on its own and the post-renderer; needs Helm and Python.
python3 -m unittest discover -s "$ROOT/test/e2e/dra" -p 'test_*.py' -v 2>&1 | tail -n 20
[ "${PIPESTATUS[0]}" -eq 0 ] || fail "test/e2e/dra/test_manifests.py"
pass "the DRA chart's names and the post-renderer behave"
