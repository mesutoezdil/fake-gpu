#!/usr/bin/env bash
# Runs inside the privileged container started by run.sh.
set -euo pipefail
cd /src
source test/lib/common.sh

apt-get update -qq >/dev/null
apt-get install -y -qq --no-install-recommends gcc make libc6-dev libdrm-dev libfuse3-dev pkg-config procps curl >/dev/null
work=$(mktemp -d /work.XXXXXX)
trap 'pkill -9 -x node-agent 2>/dev/null || true; pkill -9 -x mock-device 2>/dev/null || true; rm -rf "$work"' EXIT
read -r -a fuse <<< "$(pkg-config --cflags --libs fuse3)"
read -r -a drm <<< "$(pkg-config --cflags libdrm)"
gcc -std=gnu11 -O2 -Wall -Wextra -Werror -pthread -o /usr/local/bin/mock-device pkg/mockdriver/native/device.c "${fuse[@]}"
make -s -C pkg/mocksmi && make -s -C pkg/hipshim
mkdir -p /usr/lib64 /opt/fake-gpu/lib
cp pkg/mocksmi/libamd_smi.so pkg/hipshim/libfakehip.so /usr/lib64/
ln -sf libamd_smi.so /usr/lib64/libamd_smi.so.27
gcc -std=gnu11 -O2 -Wall -Wextra -Werror "${drm[@]}" -fPIC -fvisibility=hidden -shared -Wl,-soname,libdrm_amdgpu.so.1 \
    -o /opt/fake-gpu/lib/libdrm_amdgpu.so.1 pkg/mockdriver/native/drm.c
CGO_ENABLED=0 go build -o /usr/local/bin/node-agent ./cmd/node-agent

[ -e /dev/cuse ] || fail "no /dev/cuse"
[ "$(stat -c %t:%T /dev/dri/card0)" = "e2:0" ] || fail "no real 226:0 at /dev/dri/card0"
[ "$(stat -c %t:%T /dev/dri/renderD128)" = "e2:80" ] || fail "no real 226:128 at /dev/dri/renderD128"

agent_pid=
start() {
    node-agent -device-backend cuse -config profiles/mi300x.yaml -profiles profiles -root "$work/root" -api 127.0.0.1:8099 >>"$work/agent.log" 2>&1 &
    agent_pid=$!
    eventually 60 bash -c '[ "$(stat -c %t /dev/dri/card0)" != e2 ] && curl -fs http://127.0.0.1:8099/api/gpus >/dev/null' \
        || fail "agent did not come up" "$(tail -20 "$work/agent.log")"
}
covered() { grep -qE ' /dev/dri/(card0|renderD128) ' /proc/self/mountinfo; }
helpers() { pgrep -x mock-device | wc -l; }
no_helpers() { [ "$(helpers)" = 0 ]; }
restored() {
    [ "$(stat -c %t:%T /dev/dri/card0)" = "e2:0" ] && [ "$(stat -c %t:%T /dev/dri/renderD128)" = "e2:80" ] &&
        ! grep -qE ' /dev/dri/(card|renderD)[0-9]+ ' /proc/self/mountinfo
}
api() { curl -fs -X POST "http://127.0.0.1:8099/api/$1"; }

# Clean stop gives the real nodes back and leaves no helper.
start
[ "$(helpers)" = 17 ] || fail "want 17 helpers for 8 GPUs and kfd, have $(helpers)"
covered || fail "real nodes are not covered while the agent runs"
pass "8 GPUs: 17 helpers, real 226:0 and 226:128 covered"
kill -TERM "$agent_pid"; wait "$agent_pid" || true
eventually 10 restored || fail "real nodes not restored after SIGTERM" "$(grep dri /proc/self/mountinfo)"
eventually 10 no_helpers || fail "helpers left after SIGTERM" "$(pgrep -ax mock-device)"
pass "SIGTERM restores 226:0 and 226:128 and stops every helper"

# SIGKILL: the helpers must follow the agent, and a restart must recover.
start
kill -KILL "$agent_pid"; wait "$agent_pid" 2>/dev/null || true
eventually 10 no_helpers || fail "helpers outlived a SIGKILLed agent" "$(pgrep -ax mock-device)"
pass "SIGKILL takes the helpers with the agent"
start
[ "$(helpers)" = 17 ] || fail "restart after SIGKILL: want 17 helpers, have $(helpers)"
covered || fail "restart after SIGKILL did not cover the nodes"
kill -TERM "$agent_pid"; wait "$agent_pid" || true
eventually 10 restored || fail "real nodes not restored after SIGKILL and restart" "$(grep dri /proc/self/mountinfo)"
eventually 10 no_helpers || fail "helpers left after restart and stop"
pass "restart after SIGKILL recovers and a later stop restores the real nodes"

# Profile switch and crash: nodes follow the profile, a crashed GPU stays off the host.
start
api "actions/crash?gpu=3" >/dev/null
eventually 10 bash -c '[ ! -e /dev/dri/card3 ]' || fail "crashed GPU 3 still in /dev"
api "profiles/switch?profile=mi300x" >/dev/null
[ ! -e /dev/dri/card3 ] || fail "a profile reload put the crashed GPU back"
pass "a crashed GPU stays out of /dev across a profile reload"
api "actions/recover?gpu=3" >/dev/null
eventually 10 bash -c '[ -c /dev/dri/card3 ]' || fail "recovered GPU 3 not back in /dev"
for slug in mi300a mi300x; do
    api "profiles/switch?profile=$slug" >/dev/null
    n=$(printf '%s\n' /dev/dri/card* | wc -l)
    [ "$n" = "$( [ $slug = mi300a ] && echo 4 || echo 8 )" ] || fail "$slug: $n cards in /dev/dri"
    [ "$(helpers)" = $((2 * n + 1)) ] || fail "$slug: $n cards but $(helpers) helpers"
    [ ! -e "/dev/dri/card$n" ] || fail "$slug: stale card$n"
    [ "$(printf '%s\n' /dev/dri/renderD* | wc -l)" = "$n" ] || fail "$slug: stale render nodes: $(ls /dev/dri)"
    pass "profile switch to $slug keeps helpers and nodes in step ($n GPUs)"
done
kill -TERM "$agent_pid"; wait "$agent_pid" || true
eventually 10 restored || fail "real nodes not restored after profile switch"
eventually 10 no_helpers || fail "helpers left after profile switch"
echo "CUSE lifecycle OK"
