#!/usr/bin/env bash
# End to end against a running agent: AMD's device_query sample builds unchanged
# and describes the mock cards, then two HIP clients allocate device memory.
# Their allocations add up until one frees its memory and the other is killed.
set -euo pipefail
cd "$(dirname "$0")/../../.."
source test/lib/common.sh
read -r -a DOCKER <<< "${DOCKER:-docker}"
P=fakehip-live-$$
cleanup() { "${DOCKER[@]}" rm -f "$P-agent" "$P-client" "$P-client2" >/dev/null 2>&1 || true; "${DOCKER[@]}" volume rm "$P" >/dev/null 2>&1 || true; }
trap cleanup EXIT

"${DOCKER[@]}" build -q -t fake-gpu:hip-test . >/dev/null
"${DOCKER[@]}" volume create "$P" >/dev/null
"${DOCKER[@]}" run -d --name "$P-agent" -v "$P:/var/lib/fake-gpu" fake-gpu:hip-test \
  node-agent --config /etc/fake-gpu/profiles/mi300x.yaml >/dev/null
used() { "${DOCKER[@]}" exec "$P-agent" amd-smi metric --gpu 3 2>/dev/null | awk '/USED_VRAM:/ {print $2}' || true; }
# used_is MB: card 3 reports exactly MB of used VRAM.
used_is() { [ "$(used)" = "$1" ]; }
agent_up() { is_int "$(used)"; }
eventually 30 agent_up || fail "agent never reported card 3 VRAM" "$("${DOCKER[@]}" logs "$P-agent" 2>&1 | tail -20)"
base=$(used)

# The rocm-6.4.1 sample prints one block per card. Every MI300X links to the other seven.
SAMPLES=https://raw.githubusercontent.com/amd/rocm-examples/3bbd2987a3b46cfd2c8348c2317042f3ad604e38
# shellcheck disable=SC2016 # expanded by the shell in the container
out=$("${DOCKER[@]}" run --rm -w /work -v "$P:/var/lib/fake-gpu:ro" -e "SAMPLES=$SAMPLES" public.ecr.aws/docker/library/gcc:14 sh -ec '
  driver=/var/lib/fake-gpu/driver/usr
  curl -sSfO --retry 3 "$SAMPLES/HIP-Basic/device_query/main.cpp"
  curl -sSfO --retry 3 "$SAMPLES/Common/example_utils.hpp"
  mkdir hip
  echo "#include <fakehip.h>" > hip/hip_runtime.h
  g++ -std=c++17 -D__HIP_PLATFORM_AMD__ -I. -I"$driver/include" main.cpp -L"$driver/lib64" -lfakehip -o device_query
  LD_LIBRARY_PATH=$driver/lib64 ./device_query' 2>&1) || fail "device_query failed" "$out"
# lines PATTERN: how many lines of the sample's output match.
lines() { grep -cE "$1" <<< "$out" || true; }
if [ "$(lines '^Name: +AMD Instinct MI300X$')" = 8 ] && [ "$(lines '^gcnArchName: +gfx942$')" = 8 ] &&
  [ "$(lines '^totalGlobalMem: +192.00 GiB$')" = 8 ] && [ "$(lines '^peer\(s\): +(Device [0-7] (, )?){7}$')" = 8 ]; then
  pass "AMD's device_query sample runs unchanged and lists eight linked cards"
else
  fail "device_query does not describe eight linked MI300X" "$out"
fi

# Each client gets card 3 the way the CDI spec hands it out, and builds against
# the header and library the agent staged in the volume.
start_client() {
  "${DOCKER[@]}" run -d --name "$1" -w /work -v "$P:/var/lib/fake-gpu" -e ROCR_VISIBLE_DEVICES=3 public.ecr.aws/docker/library/gcc:14 sh -ec '
  cat > hold.c <<SRC
#include <fakehip.h>
#include <signal.h>
static void terminate(int signal) { (void)signal; }
int main(void) {
  sigset_t signals;
  int received;
  sigemptyset(&signals);
  sigaddset(&signals, SIGTERM);
  if (sigprocmask(SIG_BLOCK, &signals, NULL) || signal(SIGTERM, terminate) == SIG_ERR) return 1;
  void *p;
  if (hipMalloc(&p, (size_t)64 << 30) != hipSuccess) return 1;
  if (sigwait(&signals, &received)) return 1;
  return hipFree(p) != hipSuccess;
}
SRC
  gcc -I/var/lib/fake-gpu/driver/usr/include hold.c -L/var/lib/fake-gpu/driver/usr/lib64 -lfakehip -o hold
  LD_LIBRARY_PATH=/var/lib/fake-gpu/driver/usr/lib64 exec ./hold' >/dev/null
}

start_client "$P-client"
want=$((base + 65536))
eventually 60 used_is "$want" || fail "card 3 reports $(used) MB, want $want" "$("${DOCKER[@]}" logs "$P-client" 2>&1 | tail -5)"
start_client "$P-client2"
both=$((base + 2 * 65536))
eventually 60 used_is "$both" || fail "card 3 reports $(used) MB, want $both" "$("${DOCKER[@]}" logs "$P-client2" 2>&1 | tail -5)"
pass "the two 64 GiB client allocations show as used VRAM ($base -> $both MB)"

"${DOCKER[@]}" stop -t 10 "$P-client2" >/dev/null
[ "$("${DOCKER[@]}" wait "$P-client2")" = 0 ] || fail "the client could not free its allocation"
eventually 20 used_is "$want" || fail "VRAM still $(used) MB after the client freed it, want $want"
pass "freeing one client allocation leaves only the other one"

"${DOCKER[@]}" kill "$P-client" >/dev/null
eventually 20 used_is "$base" || fail "VRAM still $(used) MB after the client was killed, want $base"
pass "killing the client releases its VRAM"

"${DOCKER[@]}" exec "$P-agent" fakegpuctl busy -gpu 3 util=50 mem=80 >/dev/null
# shellcheck disable=SC2016 # expanded by the shell in the container
out=$("${DOCKER[@]}" run --rm -w /work -v "$P:/var/lib/fake-gpu" -v "$PWD/test/container/hipshim/busy.c:/busy.c:ro" \
  -e ROCR_VISIBLE_DEVICES=3 -e LD_LIBRARY_PATH=/var/lib/fake-gpu/driver/usr/lib64 public.ecr.aws/docker/library/gcc:14 sh -ec '
  gcc -I/var/lib/fake-gpu/driver/usr/include /busy.c -L"$LD_LIBRARY_PATH" -lfakehip -o busy
  ./busy 39322' 2>&1) || fail "a card at 80 % VRAM still grants what is in use" "$out"
pass "a HIP client gets only the 20 % of VRAM a mock workload leaves"

# The ROCm 7 soname build sits in a directory of its own in the image, and loads by that name.
[ "$("${DOCKER[@]}" exec "$P-agent" ls /usr/lib64 | grep -c '^libamdhip64')" = 0 ] || fail "libamdhip64 is in the library directory itself"
rocm7=$(mktemp -d "$PWD/.rocm7.XXXXXX")
trap 'rm -rf "$rocm7"; cleanup' EXIT
"${DOCKER[@]}" cp "$P-agent:/usr/lib64/fake-rocm7/libamdhip64.so.7" "$rocm7/" || fail "the image has no libamdhip64.so.7"
# shellcheck disable=SC2016 # expanded by the shell in the container
out=$("${DOCKER[@]}" run --rm -w /work -v "$rocm7:/rocm7:ro" -v "$P:/var/lib/fake-gpu:ro" -v "$PWD/test/container/hipshim/soname.c:/soname.c:ro" \
  -e LD_LIBRARY_PATH=/rocm7 -e ROCR_VISIBLE_DEVICES=3 public.ecr.aws/docker/library/gcc:14 sh -ec '
  gcc /soname.c -ldl -o soname
  ./soname' 2>&1) || fail "libamdhip64.so.7 from the image does not load or allocate" "$out"
pass "the image ships libamdhip64.so.7 in its own directory and it serves hipMallocManaged above VRAM"
