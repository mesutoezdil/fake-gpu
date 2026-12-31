#!/bin/sh
# Start AMD's GPU Agent, then the exporter that reads from it.
set -eu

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
