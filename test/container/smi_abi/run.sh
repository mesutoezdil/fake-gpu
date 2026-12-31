#!/usr/bin/env bash
# Builds libamd_smi.so.27, checks that it exports every call amdsmi.h declares,
# and runs contract.c against it three times: as released, with the address and
# undefined-behaviour sanitizers, and with the thread sanitizer.
#
#   CONTAINER_RUNTIME   podman (default) or docker
#   ABI_PLATFORM        container platform, default the machine's own
#   SMI_NATIVE=1        use the host's gcc instead of a container
set -euo pipefail
root="$(cd "$(dirname "${BASH_SOURCE[0]}")/../../.." && pwd)"

if [ "${SMI_NATIVE:-0}" != 1 ]; then
    # The thread sanitizer turns address randomization off, which the default
    # seccomp profile refuses.
    exec "${CONTAINER_RUNTIME:-podman}" run --rm ${ABI_PLATFORM:+--platform "$ABI_PLATFORM"} \
        --security-opt seccomp=unconfined -e SMI_NATIVE=1 -v "$root:/repo:ro" \
        docker.io/library/gcc:14 bash /repo/test/container/smi_abi/run.sh
fi

lib="$root/pkg/mocksmi"
here="$root/test/container/smi_abi"
work="$(mktemp -d)"
trap 'rm -rf "$work"' EXIT

check() { # name, compiler flags
    local dir="$work/$1"
    mkdir "$dir"
    cp -R "$here/state" "$dir/state"
    # shellcheck disable=SC2086
    gcc -Wall -Wextra -Werror -O1 -g $2 -shared -fPIC -Wl,-soname,libamd_smi.so.27 \
        -Wl,--version-script="$lib/version.map" -o "$dir/libamd_smi.so.27" "$lib/mock.c" "$lib/unsupported.c"
    # shellcheck disable=SC2086
    gcc -Wall -Wextra -Werror -O1 -g $2 -pthread -I"$lib" -o "$dir/contract" "$here/contract.c" "$dir/libamd_smi.so.27"
    echo "== $1"
    MOCK_AMDSMI_STATE_DIR="$dir/state" LD_LIBRARY_PATH="$dir" "$dir/contract"
}

check release ""
gcc -E -P "$lib/amdsmi.h" | grep -oE 'amdsmi_[A-Za-z0-9_]+ *\(' | tr -d ' (' | sort -u >"$work/declared"
nm -D --defined-only "$work/release/libamd_smi.so.27" | grep -oE 'amdsmi_[A-Za-z0-9_]+' | sort -u >"$work/exported"
missing="$(comm -23 "$work/declared" "$work/exported")"
if [ ! -s "$work/declared" ] || [ -n "$missing" ]; then
    echo "not exported: $missing" >&2
    exit 1
fi
echo "all $(wc -l <"$work/declared") declared calls are exported"

# QEMU's memory layout keeps sanitizers from starting, even in an empty program.
echo 'int main(void) { return 0; }' >"$work/probe.c"
sanitize() { # name, compiler flags
    # shellcheck disable=SC2086
    gcc $2 -o "$work/probe" "$work/probe.c"
    if "$work/probe" 2>/dev/null; then
        check "$1" "$2"
    else
        echo "== $1: skipped, the sanitizer does not start on this machine"
    fi
}
sanitize address "-fsanitize=address,undefined -fno-sanitize-recover=all"
sanitize thread "-fsanitize=thread"
