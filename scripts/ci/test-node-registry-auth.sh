#!/usr/bin/env bash
# node-registry-auth.sh must hand containerd a hosts.toml token and a single
# registry config_path. The colon-separated default makes hosts.toml ignored.
set -euo pipefail
ROOT=$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)
SCRIPT=$ROOT/scripts/ci/node-registry-auth.sh
WORK=$ROOT/scripts/ci/.node-registry-auth-test.$$
mkdir "$WORK"
trap 'rm -rf "$WORK"' EXIT
export HOME=$WORK XDG_RUNTIME_DIR=$WORK/run
unset REGISTRY_AUTHFILE || true

mkdir -p "$WORK/docker"
printf '%s\n' '{"auths":{"ghcr.io":{"auth":"dG9rZW4="}}}' > "$WORK/docker/config.json"
hosts=$(DOCKER_CONFIG=$WORK/docker "$SCRIPT" --render-hosts)
grep -q 'server = "https://ghcr.io"' <<<"$hosts"
grep -Fq 'authorization = ["Basic dG9rZW4="]' <<<"$hosts"
if grep -q kubelet <<<"$hosts"; then
    echo "hosts.toml mentioned kubelet" >&2
    exit 1
fi

mkdir -p "$WORK/https"
printf '%s\n' '{"auths":{"https://ghcr.io":{"auth":"aHR0cHM="}}}' > "$WORK/https/config.json"
https=$(DOCKER_CONFIG=$WORK/https "$SCRIPT" --render-hosts)
grep -Fq 'Basic aHR0cHM=' <<<"$https"

mkdir -p "$WORK/empty"
printf '%s\n' '{"auths":{}}' > "$WORK/empty/config.json"
if DOCKER_CONFIG=$WORK/empty "$SCRIPT" --render-hosts >/dev/null; then
    echo "missing login was accepted" >&2
    exit 1
fi

dropin=$("$SCRIPT" --render-dropin)
grep -q 'io.containerd.cri.v1.images' <<<"$dropin"
grep -q 'io.containerd.grpc.v1.cri' <<<"$dropin"
grep -q 'config_path = "/etc/containerd/certs.d"' <<<"$dropin"
if grep -q 'certs.d:' <<<"$dropin"; then
    echo "drop-in used a colon-separated config_path" >&2
    exit 1
fi

good='[plugins."io.containerd.cri.v1.images".registry]
  config_path = "/etc/containerd/certs.d"
'
CONFIG_DUMP="$good" "$SCRIPT" --check-dump

nested='[plugins."io.containerd.cri.v1.images"]
  snapshotter = "overlayfs"
[plugins."io.containerd.cri.v1.images".registry]
  config_path = "/etc/containerd/certs.d"
[plugins."io.containerd.grpc.v1.cri".registry]
  config_path = "/etc/containerd/certs.d:/etc/docker/certs.d"
'
CONFIG_DUMP="$nested" "$SCRIPT" --check-dump

bad='[plugins."io.containerd.cri.v1.images".registry]
  config_path = "/etc/containerd/certs.d:/etc/docker/certs.d"
'
if CONFIG_DUMP="$bad" "$SCRIPT" --check-dump; then
    echo "colon config_path was accepted" >&2
    exit 1
fi
