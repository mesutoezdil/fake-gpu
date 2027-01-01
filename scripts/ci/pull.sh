#!/usr/bin/env bash
# Pull images, and try again when a registry says "toomanyrequests": runners
# share addresses, so anonymous pulls are limited.
#
#   scripts/ci/pull.sh IMAGE...
set -euo pipefail

for image; do
    for attempt in 1 2 3 4 5 6 7 8; do
        docker pull --quiet "$image" >/dev/null && continue 2
        echo "pull of $image failed (attempt $attempt)" >&2
        sleep $((attempt * 15))
    done
    echo "cannot pull $image" >&2
    exit 1
done
