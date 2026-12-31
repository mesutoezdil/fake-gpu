#!/usr/bin/env bash
# The optional CUSE and libdrm image. Options: see build-images.sh.
exec "$(dirname "${BASH_SOURCE[0]}")/build-images.sh" "$@" driver
