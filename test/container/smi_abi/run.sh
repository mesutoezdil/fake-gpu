#!/usr/bin/env bash
set -euo pipefail
ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/../../.." && pwd)"
FIXTURE="$(mktemp -d)"
trap 'rm -rf "$FIXTURE"' EXIT
printf '8\n' > "$FIXTURE/count"
for i in {0..7}; do printf '72 230 750 50 300 196608 7 500 1300\nAMD Instinct MI300X\n00000000-0000-0000-0000-%012d\n0000:05:00.0\n' "$i" > "$FIXTURE/gpu$i"; done
printf '72 230 750 50 300 196608 7 500 1300\nAMD Instinct MI300X\n00000000-0000-0000-0000-000000000001\n0001:26:03.2\n' > "$FIXTURE/gpu1"
printf 'page_retired 1 3\n' >> "$FIXTURE/gpu2"
printf 'xgmi_link_down 0 0\n' >> "$FIXTURE/gpu3"
# shellcheck disable=SC2016
CHECK='
 set -eu
 src=$1
 build=$(mktemp -d)
 trap '\''rm -rf "$build"'\'' EXIT
 gcc -shared -fPIC -pthread -I"$src/pkg/mocksmi" "$src/pkg/mocksmi/mock.c" "$src/pkg/mocksmi/unsupported.c" -Wl,--version-script="$src/pkg/mocksmi/version.map" -o "$build/libamd_smi.so"
 for test in abi sensors; do
   gcc -I"$src/pkg/mocksmi" -pthread "$src/test/container/smi_abi/$test.c" -L"$build" -lamd_smi -Wl,-rpath,"$build" -o "$build/$test"
 done
 "$build/abi"
 printf "0 0 300 0 0 65536 4294967296 0 0\nAMD Instinct MI210\nuuid\n0000:05:00.0\ncrashed 0 0\n29711 104 90010 133 1700 1600\n" > "$MOCK_AMDSMI_STATE_DIR/gpu0"
 "$build/sensors"
'
if [[ ${SMI_NATIVE:-0} == 1 ]]; then
  MOCK_AMDSMI_STATE_DIR="$FIXTURE" sh -c "$CHECK" sh "$ROOT"
else
  "${CONTAINER_RUNTIME:-podman}" run --rm --platform "${ABI_PLATFORM:-linux/amd64}" -v "$ROOT:/src:ro" -v "$FIXTURE:/state" -e MOCK_AMDSMI_STATE_DIR=/state docker.io/library/gcc:14 sh -c "$CHECK" sh /src
fi
