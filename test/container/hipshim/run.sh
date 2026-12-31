#!/usr/bin/env bash
# Builds libfakehip and runs its contracts; HIPSHIM_NATIVE=1 uses the host compiler.
set -euo pipefail
ROOT="$(cd "$(dirname "$0")/../../.." && pwd)"
FIXTURE="$(mktemp -d)"
trap 'rm -rf "$FIXTURE"' EXIT
mkdir -p "$FIXTURE/smi" "$FIXTURE/hip" && chmod 777 "$FIXTURE" "$FIXTURE/hip"
printf '8\n' > "$FIXTURE/smi/count"
for i in 0 1 2 3 4 5 6 7; do
  printf '45 120 750 0 300 196608 0 500 1300\nAMD Instinct MI300X\n00000000-0000-0000-0000-00000000000%d\n0000:05:00.0\nhealthy 0 0\n' "$i" > "$FIXTURE/smi/gpu$i"
done
# Expanded by the test shell, including inside the compiler container.
# shellcheck disable=SC2016
CHECK='
  set -eu
  src=$1
  build=$(mktemp -d)
  trap '\''rm -rf "$build"'\'' EXIT
  cd "$build"
  gcc -O2 -Wall -Wextra -Werror -fPIC -shared -o libfakehip.so "$src/pkg/hipshim/fakehip.c" -lpthread
  for test in alloc visibility shared fork; do
    gcc -Wall -Wextra -Werror -I"$src/pkg/hipshim" "$src/test/container/hipshim/$test.c" -L. -lfakehip -o "$test"
  done
  export LD_LIBRARY_PATH=.
  HIP_VISIBLE_DEVICES=5,2 ./alloc
  ./fork
  env -u HIP_VISIBLE_DEVICES ./visibility 8
  HIP_VISIBLE_DEVICES= ./visibility 8
  HIP_VISIBLE_DEVICES=-1 ./visibility 0
  HIP_VISIBLE_DEVICES=garbage ./visibility 0
  HIP_VISIBLE_DEVICES=2garbage ./visibility 0
  HIP_VISIBLE_DEVICES=02 ./visibility 0
  HIP_VISIBLE_DEVICES=+2 ./visibility 0
  HIP_VISIBLE_DEVICES=" 2" ./visibility 0
  HIP_VISIBLE_DEVICES=999999999999999999999999 ./visibility 0
  HIP_VISIBLE_DEVICES=8,2 ./visibility 0
  HIP_VISIBLE_DEVICES=2,8,5 ./visibility 1
  HIP_VISIBLE_DEVICES=2,2,5 ./visibility 2
  HIP_VISIBLE_DEVICES=2,,5 ./visibility 1
  printf "45 120 750 0 300 65536 0 500 1300\nAMD Instinct MI210\n" > "$FAKE_GPU_STATE_DIR/smi/gpu2"
  HIP_VISIBLE_DEVICES=5,2 ./visibility 2 65536
  env -u HIP_VISIBLE_DEVICES FAKE_GPU_STATE_DIR=/nowhere ./visibility 0
  printf "45 120 750 0 0 32 0 500 1300\nAMD test\n" > "$FAKE_GPU_STATE_DIR/smi/gpu0"
  HIP_VISIBLE_DEVICES=0 ./shared
'
if [[ ${HIPSHIM_NATIVE:-0} == 1 ]]; then
  FAKE_GPU_STATE_DIR="$FIXTURE" sh -c "$CHECK" sh "$ROOT"
else
  "${CONTAINER_RUNTIME:-docker}" run --rm -v "$ROOT:/src:ro" -v "$FIXTURE:/state" \
    -e FAKE_GPU_STATE_DIR=/state docker.io/library/gcc:14 sh -c "$CHECK" sh /src
fi
