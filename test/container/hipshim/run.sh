#!/usr/bin/env bash
# Builds libfakehip and runs its contracts; HIPSHIM_NATIVE=1 uses the host compiler.
set -euo pipefail
ROOT="$(cd "$(dirname "$0")/../../.." && pwd)"
FIXTURE="$PWD/.hipshim-state.$$"
(umask 077; mkdir "$FIXTURE")
trap 'rm -rf "$FIXTURE"' EXIT
mkdir -p "$FIXTURE/smi" "$FIXTURE/hip" && chmod 777 "$FIXTURE" "$FIXTURE/hip"
printf '8\n' > "$FIXTURE/smi/count"
# The CPU nodes come first: enough of them that the last cards are past node 64,
# as on a host with 64 partitions.
CPUS=60
for ((i = 0; i < CPUS; i++)); do
  mkdir -p "$FIXTURE/sys/class/kfd/kfd/topology/nodes/$i"
  printf 'cpu_cores_count 8\nsimd_count 0\n' > "$FIXTURE/sys/class/kfd/kfd/topology/nodes/$i/properties"
done
for i in 0 1 2 3 4 5 6 7; do
  printf '45 120 750 0 300 196608 0 500 1300\nAMD Instinct MI300X\n00000000-0000-0000-0000-00000000000%d\n0000:0%d:00.0\nhealthy 0 0\n29857 304 90402 %d 2100 1300\nvram_bit_width 8192\nl2_cache_kb 4096\n' \
    "$i" "$((i + 1))" "$((128 + i))" > "$FIXTURE/smi/gpu$i"
  # Unique IDs are printed in decimal and exceed 2^63; in hex they are
  # 9c4f000000000000 to 9c4f000000000007.
  node="$FIXTURE/sys/class/kfd/kfd/topology/nodes/$((CPUS + i))"
  mkdir -p "$node/io_links/0" "$node/io_links/1"
  printf 'simd_count 1216\nlds_size_in_kb 64\nwave_front_size 64\ncapability 0x00002b3a\ndrm_render_minor %d\nunique_id 1126322119307689984%d\n' \
    "$((128 + i))" "$i" > "$node/properties"
  # Every card links to the CPU and to its neighbour: 0-1, 2-3, 4-5, 6-7.
  printf 'type 2\nnode_from %d\nnode_to 0\n' "$((CPUS + i))" > "$node/io_links/0/properties"
  printf 'type 11\nnode_from %d\nnode_to %d\n' "$((CPUS + i))" "$((CPUS + (i ^ 1)))" > "$node/io_links/1/properties"
done
# Expanded by the test shell, including inside the compiler container.
# shellcheck disable=SC2016
CHECK='
  set -eu
  src=$1
  build=$PWD/.hipshim-build.$$
  (umask 077; mkdir "$build")
  trap '\''rm -rf "$build"'\'' EXIT
  cd "$build"
  gcc -O2 -Wall -Wextra -Werror -fPIC -shared -o libfakehip.so "$src/pkg/hipshim/fakehip.c" -lpthread
  gcc -O2 -Wall -Wextra -Werror -fPIC -shared -Wl,-soname,libamdhip64.so.7 -o libamdhip64.so.7 "$src/pkg/hipshim/fakehip.c" -lpthread
  readelf -d libamdhip64.so.7 | grep -q "SONAME.*\[libamdhip64.so.7\]"
  gcc -Wall -Wextra -Werror "$src/test/container/hipshim/soname.c" -ldl -o soname
  for test in managed alloc bounds visibility shared fork sticky unlisted busy props notopology; do
    gcc -Wall -Wextra -Werror -I"$src/pkg/hipshim" "$src/test/container/hipshim/$test.c" -L. -lfakehip -o "$test"
  done
  g++ -Wall -Wextra -Werror -I"$src/pkg/hipshim" "$src/test/container/hipshim/typed.cpp" -L. -lfakehip -o typed
  export LD_LIBRARY_PATH=.
  ./unlisted
  cp -R "$FAKE_GPU_STATE_DIR" fifo
  mkfifo fifo/hip/fifo
  FAKE_GPU_STATE_DIR=$PWD/fifo timeout 20 ./typed
  ./sticky
  ./managed
  mkdir rocm7 && cp libamdhip64.so.7 rocm7/
  LD_LIBRARY_PATH=rocm7 ./soname
  HIP_VISIBLE_DEVICES=5,2 ./alloc
  ./typed
  ./bounds
  ./visibility retry
  mv "$FAKE_GPU_STATE_DIR/smi/gpu7" gpu7
  ./visibility 0
  sed "1s/196608/17592186044416/" gpu7 > "$FAKE_GPU_STATE_DIR/smi/gpu7"
  ./visibility 0
  mv gpu7 "$FAKE_GPU_STATE_DIR/smi/gpu7"
  HIP_VISIBLE_DEVICES=5,2,4 ./props
  mkdir -p nt/smi nt/hip
  printf "1\n" > nt/smi/count
  printf "45 120 750 0 300 196608 0 500 1300\n%0200d\nu\n0000:03:00.0\nhealthy 0 0\n29857 304 90402 0 2100 1300\n" 0 > nt/smi/gpu0
  FAKE_GPU_STATE_DIR=$PWD/nt ./notopology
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
  sed "1s/196608/65536/" "$FAKE_GPU_STATE_DIR/smi/gpu2" > gpu2 && cat gpu2 > "$FAKE_GPU_STATE_DIR/smi/gpu2"
  HIP_VISIBLE_DEVICES=5,2 ./visibility 2 65536
  HIP_VISIBLE_DEVICES= CUDA_VISIBLE_DEVICES=5,2 ./visibility 2 65536
  HIP_VISIBLE_DEVICES=2 CUDA_VISIBLE_DEVICES=5,3 ./visibility 1 65536
  HIP_VISIBLE_DEVICES=5,GPU-9c4f000000000002 ./visibility 2 65536
  HIP_VISIBLE_DEVICES=GPU-9C4F000000000002 ./visibility 0
  HIP_VISIBLE_DEVICES=5,GPU-1 ./visibility 1
  ROCR_VISIBLE_DEVICES=2 ./visibility 1 65536
  ROCR_VISIBLE_DEVICES=5,2 ./visibility 2 65536
  ROCR_VISIBLE_DEVICES=5,2 HIP_VISIBLE_DEVICES=1 ./visibility 1 65536
  ROCR_VISIBLE_DEVICES=5,2 HIP_VISIBLE_DEVICES=5 ./visibility 0
  ROCR_VISIBLE_DEVICES=5,2 HIP_VISIBLE_DEVICES=GPU-9c4f000000000002 ./visibility 1 65536
  ROCR_VISIBLE_DEVICES=5,2 HIP_VISIBLE_DEVICES=GPU-9c4f000000000003 ./visibility 0
  ROCR_VISIBLE_DEVICES=" 5 , 0x2 " ./visibility 2 65536
  ROCR_VISIBLE_DEVICES=gpu-9C4F000000000002 ./visibility 1 65536
  ROCR_VISIBLE_DEVICES=GPU-9c4f ./visibility 0
  ROCR_VISIBLE_DEVICES=GPU ./visibility 0
  ROCR_VISIBLE_DEVICES=3,3,5 ./visibility 1
  ROCR_VISIBLE_DEVICES=3,8,5 ./visibility 1
  ROCR_VISIBLE_DEVICES=3,,5 ./visibility 0
  ROCR_VISIBLE_DEVICES=3, ./visibility 1
  ROCR_VISIBLE_DEVICES= ./visibility 0
  ROCR_VISIBLE_DEVICES=all ./visibility 0
  # A pod sees the cards whose render nodes it was given, numbered from 0.
  mkdir pod pod/dri
  gcc -O2 -Wall -Wextra -Werror -fPIC -shared -DDRI_DIR="\"pod/dri\"" -o pod/libfakehip.so "$src/pkg/hipshim/fakehip.c" -lpthread
  export LD_LIBRARY_PATH=pod
  FAKE_GPU=1 ./visibility 0
  : > pod/dri/renderD130
  FAKE_GPU=1 ./visibility 1 65536
  FAKE_GPU=1 ROCR_VISIBLE_DEVICES=0 ./visibility 1 65536
  FAKE_GPU=1 ROCR_VISIBLE_DEVICES=2 ./visibility 0
  : > pod/dri/renderD133
  FAKE_GPU=1 ./visibility 2
  ./visibility 8
  export LD_LIBRARY_PATH=.
  ./busy 196608
  echo "other_vram 157286" >> "$FAKE_GPU_STATE_DIR/smi/gpu0" # in use, but by no HIP client
  ./busy 39322
  sed "s/^healthy/crashed/" "$FAKE_GPU_STATE_DIR/smi/gpu0" > gpu0 && cat gpu0 > "$FAKE_GPU_STATE_DIR/smi/gpu0"
  ./busy 0
  env -u HIP_VISIBLE_DEVICES FAKE_GPU_STATE_DIR=/nowhere ./visibility 0
  printf "45 120 750 0 0 32 0 500 1300\nAMD test\n" > "$FAKE_GPU_STATE_DIR/smi/gpu0"
  HIP_VISIBLE_DEVICES=0 ./shared
'
if [[ ${HIPSHIM_NATIVE:-0} == 1 ]]; then
  FAKE_GPU_STATE_DIR="$FIXTURE" sh -c "$CHECK" sh "$ROOT"
else
  "${CONTAINER_RUNTIME:-docker}" run --rm -v "$ROOT:/src:ro" -v "$FIXTURE:/state" -w /work \
    -e FAKE_GPU_STATE_DIR=/state public.ecr.aws/docker/library/gcc:14 sh -c "$CHECK" sh /src
fi
