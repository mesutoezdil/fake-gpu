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
# The devices are created in the pod and have to appear on the node.
has <(grep -A1 'mountPath: /dev$' "$OUT/cuse") 'mountPropagation: Bidirectional'
pass "driverMock.enabled selects the CUSE backend"
