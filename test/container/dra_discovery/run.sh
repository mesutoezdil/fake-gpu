#!/usr/bin/env bash
# Point the discovery code of AMD's DRA driver at the sysfs tree of each
# profile and compare every field it reports with the profile.
#
#   test/container/dra_discovery/run.sh [PROFILE...]    default: every profile
#
#   PARTITION_MODE      SPX (default) or DPX, which only mi300x supports
#   CONTAINER_RUNTIME   default docker, or podman where there is no docker
#
# Needs git and Go. AMD's code is pinned in scripts/release.env and stays as
# published; it is only given a main package that prints its result.
set -euo pipefail
cd "$(dirname "${BASH_SOURCE[0]}")/../../.."
source scripts/release.env

runtime=${CONTAINER_RUNTIME:-$(command -v docker >/dev/null && echo docker || echo podman)}
if [ $# -eq 0 ]; then
    # A WSL guest has no amdgpu sysfs for the driver's discovery to read.
    for file in profiles/*.yaml; do
        grep -q '^mode: wsl' "$file" || set -- "$@" "$(basename "$file" .yaml)"
    done
fi

work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT

git init --quiet "$work/amd"
git -C "$work/amd" fetch --quiet --depth 1 https://github.com/ROCm/k8s-gpu-dra-driver "$DRA_COMMIT"
git -C "$work/amd" checkout --quiet FETCH_HEAD
mkdir "$work/amd/cmd/discover"
cat > "$work/amd/cmd/discover/main.go" <<'GO'
package main

import (
	"encoding/json"
	"flag"
	"log"
	"os"

	"github.com/ROCm/k8s-gpu-dra-driver/pkg/amdgpu"
	"k8s.io/dynamic-resource-allocation/deviceattribute"
)

func main() {
	flag.Set("logtostderr", "true")
	flag.Set("stderrthreshold", "FATAL")
	flag.Parse()
	gpus := amdgpu.GetAMDGPUs()
	for name, gpu := range gpus {
		root, err := deviceattribute.GetPCIeRootAttributeByPCIBusID(gpu["pciAddr"].(string))
		if err != nil {
			log.Fatalf("%s: %v", name, err)
		}
		gpu["pcieRoot"] = root.Value.StringValue
	}
	if err := json.NewEncoder(os.Stdout).Encode(gpus); err != nil {
		log.Fatal(err)
	}
}
GO
(cd "$work/amd" && CGO_ENABLED=0 GOOS=linux GOARCH="$(go env GOHOSTARCH)" go build -o "$work/discover" ./cmd/discover)
go build -o "$work/probe" ./test/container/dra_discovery/probe

for profile; do
    tree=$work/$profile
    "$work/probe" render "$profile" "$tree"
    cp "$work/discover" "$tree/"
    # The tree becomes the root directory, so its sys is AMD's /sys.
    if ! "$runtime" run --rm -v "$tree:/tree:ro" public.ecr.aws/docker/library/busybox:1.36 \
        chroot /tree /discover > "$work/found.json" 2> "$work/log"; then
        cat "$work/log" >&2
        exit 1
    fi
    if ! "$work/probe" check "$profile" < "$work/found.json"; then
        grep '^[WEF]' "$work/log" >&2 || true
        exit 1
    fi
done
