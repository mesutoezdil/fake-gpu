#!/usr/bin/env bash
# The images behind the telemetry pipeline, and the chart. Options: see build-images.sh.
exec "$(dirname "${BASH_SOURCE[0]}")/build-images.sh" "$@" mock exporter chart
