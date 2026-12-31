#!/usr/bin/env bash
# Openable CUSE devices are off unless asked for. Needs only Helm.
set -euo pipefail
ROOT=$(cd "$(dirname "$0")/../.." && pwd)
source "$ROOT/test/chart/render.sh"
AGENT=(--show-only templates/agent.yaml)

render static "${AGENT[@]}"
lacks "$OUT/static" 'device-backend'
render cuse "${AGENT[@]}" --set driverMock.enabled=true
has "$OUT/cuse" '--device-backend=cuse'
# The devices are mounted in the pod and have to appear on the node, but nothing
# kubelet mounts in the pod's own /dev may.
has "$OUT/cuse" '--cuse-host-dev=/host-dev'
has <(grep -A1 'mountPath: /host-dev$' "$OUT/cuse") 'mountPropagation: Bidirectional'
if grep -q 'mountPath: /dev$' "$OUT/cuse"; then fail "the node's /dev covers the pod's"; fi
pass "driverMock.enabled selects the CUSE backend"
