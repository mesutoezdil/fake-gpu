#!/usr/bin/env bash
# The DRA guide's environment in one command: a kind cluster named amd-dra
# running the published chart, with its own kubeconfig. Takes the options of
# demo/setup.sh, such as --teardown.
set -euo pipefail
ROOT=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)
export CLUSTER_NAME=amd-dra KUBECONFIG="$ROOT/tmp/dra/kubeconfig"
mkdir -p "${KUBECONFIG%/*}"
"$ROOT/demo/setup.sh" "$@"
echo "export KUBECONFIG=$KUBECONFIG"
