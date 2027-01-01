#!/bin/sh
# Start AMD's GPU Agent, then the exporter that reads from it.
set -eu

# Without the agent's state volume the GPU Agent aborts on a failed assertion
# that says nothing about the cause.
state=${FAKE_GPU_STATE_DIR:-/var/lib/fake-gpu}
if [ ! -d "$state" ]; then
    echo "fake-gpu: state directory $state is missing; mount the node agent's state volume there (or set FAKE_GPU_STATE_DIR)" >&2
    exit 1
fi

emulator=
if [ -x /native/qemu-x86_64 ]; then emulator=/native/qemu-x86_64; fi

socket=/var/run/gpuagent.sock
rm -f "$socket"
$emulator /home/amd/bin/gpuagent -s "$socket" &

# The agent opens its socket after it has enumerated the GPUs.
until [ -S "$socket" ]; do
    kill -0 $! 2>/dev/null || { echo "gpuagent exited before it was ready" >&2; exit 1; }
    sleep 1
done

# Nothing restarts the agent in here, so leave that to the container runtime.
exec $emulator /home/amd/bin/server -exit-on-agent-down "$@"
