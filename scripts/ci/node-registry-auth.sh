#!/usr/bin/env bash
# Let the nodes of a kind cluster pull from IMAGE_REGISTRY with this machine's
# login. Only that registry's token is copied.
#
# kindest/node v1.37 runs containerd 2. An unset registry config_path becomes
# the list /etc/containerd/certs.d:/etc/docker/certs.d, and the image transfer
# service then ignores hosts.toml. Pin config_path to one directory. Kubelet
# does not read /var/lib/kubelet/config.json without a credential provider.
#
#   scripts/ci/node-registry-auth.sh CLUSTER
set -euo pipefail
ROOT=$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)
source "$ROOT/scripts/release.env"

registry_host() {
    local registry=${IMAGE_REGISTRY%%/*}
    case "$registry" in
        '' | *[!A-Za-z0-9._:-]*)
            echo "refusing unsafe registry host: ${registry}" >&2
            exit 1
            ;;
    esac
    printf '%s\n' "$registry"
}

registry_auth() {
    python3 - "$1" <<'PY'
import json
import os
import sys
from pathlib import Path

registry = sys.argv[1]
home = Path.home()
paths = [os.environ.get('REGISTRY_AUTHFILE'),
         Path(os.environ.get('DOCKER_CONFIG', home / '.docker')) / 'config.json',
         Path(os.environ.get('XDG_RUNTIME_DIR', '/nonexistent')) / 'containers/auth.json',
         home / '.config/containers/auth.json']
for path in paths:
    if not path or not Path(path).is_file():
        continue
    auths = json.loads(Path(path).read_text()).get('auths', {})
    for key in (registry, f'https://{registry}', f'http://{registry}'):
        token = (auths.get(key) or {}).get('auth')
        if not token:
            continue
        if any(char in token for char in '"\n\r'):
            sys.exit(f'refusing unsafe auth token for {registry}')
        print(token, end='')
        raise SystemExit(0)
sys.exit(f'no stored login for {registry}; log in without a credential helper')
PY
}

render_hosts() {
    local registry=$1 auth=$2
    printf '%s\n' \
        "server = \"https://${registry}\"" \
        "" \
        "[host.\"https://${registry}\"]" \
        "  capabilities = [\"pull\", \"resolve\"]" \
        "  [host.\"https://${registry}\".header]" \
        "    authorization = [\"Basic ${auth}\"]"
}

render_dropin() {
    cat <<'TOML'
version = 2

[plugins."io.containerd.cri.v1.images".registry]
  config_path = "/etc/containerd/certs.d"

[plugins."io.containerd.grpc.v1.cri".registry]
  config_path = "/etc/containerd/certs.d"
TOML
}

check_dump() {
    python3 - <<'PY'
import os
import sys

text = os.environ.get("CONFIG_DUMP", "")
key = "io.containerd.cri.v1.images"
start = text.find(key)
if start < 0:
    sys.exit("containerd config dump has no cri images plugin")
end = len(text)
search_from = start + len(key)
while True:
    nxt = text.find("\n[plugins.", search_from)
    if nxt < 0:
        break
    header_end = text.find("\n", nxt + 1)
    header = text[nxt + 1:] if header_end < 0 else text[nxt + 1:header_end]
    if key not in header:
        end = nxt
        break
    search_from = nxt + 1
window = text[start:end]
good = (
    'config_path = "/etc/containerd/certs.d"' in window
    or "config_path = '/etc/containerd/certs.d'" in window
)
if not good or "certs.d:" in window:
    sys.exit("containerd images plugin config_path is not /etc/containerd/certs.d")
PY
}

case ${1:-} in
    --render-hosts)
        registry=$(registry_host) || exit 1
        auth=$(registry_auth "$registry") || exit 1
        render_hosts "$registry" "$auth"
        exit 0
        ;;
    --render-dropin)
        render_dropin
        exit 0
        ;;
    --check-dump)
        check_dump
        exit 0
        ;;
esac

cluster=${1:?usage: node-registry-auth.sh CLUSTER}
runtime=${KIND_EXPERIMENTAL_PROVIDER:-docker}
registry=$(registry_host) || exit 1
auth=$(registry_auth "$registry") || exit 1
hosts_toml=$(render_hosts "$registry" "$auth")
nodes=$(kind get nodes --name "$cluster")
[ -n "$nodes" ] || { echo "kind cluster $cluster has no nodes" >&2; exit 1; }

# kind node names are single tokens.
# shellcheck disable=SC2086
for node in $nodes; do
    printf '%s\n' "$hosts_toml" | "$runtime" exec -i "$node" \
        sh -c "umask 077; mkdir -p /etc/containerd/certs.d/${registry}; cat > /etc/containerd/certs.d/${registry}/hosts.toml; chmod 600 /etc/containerd/certs.d/${registry}/hosts.toml"
    render_dropin | "$runtime" exec -i "$node" sh -c 'mkdir -p /etc/containerd/conf.d && cat > /etc/containerd/conf.d/registry-auth.toml'
    "$runtime" exec -i "$node" sh -s <<'EOF'
set -eu
config=/etc/containerd/config.toml
if ! grep -q '/etc/containerd/conf.d/\*\.toml' "$config"; then
    sed -i '1i imports = ["/etc/containerd/conf.d/*.toml"]' "$config"
fi
systemctl restart containerd
EOF
    CONFIG_DUMP=$("$runtime" exec "$node" containerd config dump) check_dump
done

kubectl --context "kind-${cluster}" wait --for=condition=Ready nodes --all --timeout=180s
