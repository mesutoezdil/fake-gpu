#!/usr/bin/env bash
# Let the nodes of a kind cluster pull private images from IMAGE_REGISTRY
# with this machine's login. Only that registry's entry is copied.
#
#   scripts/ci/node-registry-auth.sh CLUSTER
set -euo pipefail
ROOT=$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)
source "$ROOT/scripts/release.env"
cluster=${1:?usage: node-registry-auth.sh CLUSTER}
runtime=${KIND_EXPERIMENTAL_PROVIDER:-docker}

login=$(python3 - "${IMAGE_REGISTRY%%/*}" <<'PY'
import json
import os
import sys
from pathlib import Path

registry = sys.argv[1]
home = Path.home()
for path in [os.environ.get('REGISTRY_AUTHFILE'),
             Path(os.environ.get('DOCKER_CONFIG', home / '.docker')) / 'config.json',
             Path(os.environ.get('XDG_RUNTIME_DIR', '/nonexistent')) / 'containers/auth.json',
             home / '.config/containers/auth.json']:
    if path and Path(path).is_file():
        entry = json.loads(Path(path).read_text()).get('auths', {}).get(registry)
        # An entry without auth means the secret is in a credential helper.
        if entry and entry.get('auth'):
            print(json.dumps({'auths': {registry: {'auth': entry['auth']}}}))
            sys.exit()
sys.exit(f'no stored login for {registry}; log in without a credential helper')
PY
)
nodes=$(kind get nodes --name "$cluster")
[ -n "$nodes" ] || { echo "kind cluster $cluster has no nodes" >&2; exit 1; }
for node in $nodes; do
    "$runtime" exec -i "$node" sh -c 'umask 077 && cat > /var/lib/kubelet/config.json' <<< "$login"
    # The kubelet reads the file at startup.
    "$runtime" exec "$node" systemctl restart kubelet
done
