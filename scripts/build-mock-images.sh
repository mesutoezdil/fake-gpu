#!/usr/bin/env bash
# The node agent image and the chart. Options: see build-images.sh.
exec "$(dirname "${BASH_SOURCE[0]}")/build-images.sh" "$@" mock chart
