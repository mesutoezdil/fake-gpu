#!/usr/bin/env bash
# Builds the replacement libdrm_amdgpu and checks what it reports on partition
# nodes.
#
#   CONTAINER_RUNTIME   docker (default) or podman
#   DRM_NATIVE=1        use the host's gcc and libdrm headers
set -euo pipefail
root="$(cd "$(dirname "${BASH_SOURCE[0]}")/../../.." && pwd)"

if [ "${DRM_NATIVE:-0}" != 1 ]; then
    exec "${CONTAINER_RUNTIME:-docker}" run --rm -e DRM_NATIVE=1 -v "$root:/repo:ro" -w /work \
        docker.io/library/gcc:14 bash -c 'apt-get update -qq && apt-get install -y -qq --no-install-recommends libdrm-dev pkg-config >/dev/null && bash /repo/test/container/drm/run.sh'
fi

work="$PWD/.drm.$$"
(umask 077; mkdir "$work")
trap 'rm -rf "$work"' EXIT
cflags="-std=gnu11 -O2 -Wall -Wextra -Werror $(pkg-config --cflags libdrm)"
# shellcheck disable=SC2086
gcc $cflags -fPIC -fvisibility=hidden -shared -Wl,-soname,libdrm_amdgpu.so.1 -o "$work/libdrm_amdgpu.so.1" "$root/pkg/mockdriver/native/drm.c"
# shellcheck disable=SC2086
gcc $cflags -o "$work/partition" "$root/test/container/drm/partition.c" "$work/libdrm_amdgpu.so.1"
cd "$work"
LD_LIBRARY_PATH="$work" ./partition
