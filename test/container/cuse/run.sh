#!/usr/bin/env bash
# The CUSE backend on a real kernel: helper processes, host /dev nodes and the
# real DRM nodes it covers, through clean stops, SIGKILL, restarts and profile
# switches. Needs docker, a host with the cuse module and a DRM device at
# /dev/dri/card0 (any VM with a virtual display has one).
set -euo pipefail
cd "$(dirname "$0")/../../.."
docker info >/dev/null 2>&1 || { echo "docker is not usable" >&2; exit 1; }
exec docker run --rm --privileged --init -v "$PWD":/src -w /src "${GO_IMAGE:-public.ecr.aws/docker/library/golang:1.27.5-bookworm}" \
    bash test/container/cuse/inner.sh
