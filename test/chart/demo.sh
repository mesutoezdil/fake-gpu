#!/usr/bin/env bash
# demo/config.yaml configures the kind cluster and the chart at once. Needs
# Helm and Python 3.
set -euo pipefail
ROOT=$(cd "$(dirname "$0")/../.." && pwd)
source "$ROOT/test/chart/render.sh"

# from_config FILE [HELM ARGS...]: one output of the kind configuration chart.
from_config() {
    local file=$1
    shift
    helm template kind "$ROOT/deploy/kind-node/config-chart" --show-only "templates/$file" "$@" | grep -v '^#\|^---\|^$'
}

render chart -f "$ROOT/demo/config.yaml"
from_config kind.yaml -f "$ROOT/demo/config.yaml" > "$OUT/kind"
for port in 30080 30300; do
    has "$OUT/kind" "containerPort: $port"
    has "$OUT/chart" "nodePort: $port"
done
pass "the cluster maps the node ports that the chart opens"

diff <(from_config kind.yaml) <(grep -v '^#' "$ROOT/deploy/kind-node/kind-config.yaml") ||
    fail "deploy/kind-node/kind-config.yaml is not the default configuration"
pass "the static kind configuration is the default one"

from_config runtime.json --set kind.grafanaPort=3100 --set-string monitoring.grafana.adminPassword=12345 > "$OUT/runtime"
python3 - "$OUT/runtime" <<'E2' || fail "runtime.json" "$(cat "$OUT/runtime")"
import json, sys
got = json.load(open(sys.argv[1]))
assert got["grafanaURL"] == "http://localhost:3100" and got["grafanaPassword"] == "12345" and got["mockDashboardEnabled"] is True
E2
if from_config kind.yaml --set kind.grafanaPort=8080 > /dev/null 2>&1; then fail "accepted one host port for two services"; fi
pass "the demo script reads the ports and password from the same values"
