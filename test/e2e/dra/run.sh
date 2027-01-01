#!/usr/bin/env bash
# The basic DRA checks, against the driver of the fake-gpu chart or against
# AMD's own release of it.
#
#   test/e2e/dra/run.sh                     install AMD's chart and image first
#   INSTALL_DRIVER=0 test/e2e/dra/run.sh    use the driver that is there
#
#   DRA_NS   namespace for AMD's chart, default amd-gpu-dra
#   KEEP=1   leave AMD's driver and the test namespace
#
# Installing takes git and helm, and fake-gpu running with dra.enabled=false on
# nodes labelled fake-gpu.amd.com/type=sgpu.
set -euo pipefail
cd "$(dirname "${BASH_SOURCE[0]}")/../../.."
source scripts/release.env

if [ "${INSTALL_DRIVER:-1}" = 1 ]; then
    namespace=${DRA_NS:-amd-gpu-dra}
    work=$(mktemp -d)
    finish() {
        local status=$?
        if [ -s "$work/namespace" ]; then
            [ "$status" -eq 0 ] || kubectl -n "$namespace" logs --all-containers --tail 40 \
                --selector app.kubernetes.io/component=kubeletplugin || true
            if [ "${KEEP:-0}" != 1 ]; then
                while read -r resource; do
                    kubectl -n "$namespace" delete --ignore-not-found "$resource" || status=1
                done < <(cat "$work/created" "$work/namespace")
            fi
        fi
        rm -rf "$work"
        exit "$status"
    }
    trap finish EXIT

    git init --quiet "$work/amd"
    git -C "$work/amd" fetch --quiet --depth 1 https://github.com/ROCm/k8s-gpu-dra-driver "$DRA_COMMIT"
    git -C "$work/amd" checkout --quiet FETCH_HEAD
    version=$(kubectl version -o json | python3 -c 'import json, sys; print(json.load(sys.stdin)["serverVersion"]["gitVersion"])')
    helm template amd-gpu-dra "$work/amd/helm-charts-k8s" --namespace "$namespace" --kube-version "$version" \
        --values deploy/dra/values-mock.yaml | deploy/dra/sys-remap.sh > "$work/driver.yaml"
    # Never adopt a namespace or cluster resource. Record partial creates, too.
    existing=$(kubectl get --ignore-not-found -f "$work/driver.yaml" -o name)
    if [ -n "$existing" ]; then
        printf 'Refusing to replace existing resources:\n%s\n' "$existing" >&2
        exit 1
    fi
    kubectl create namespace "$namespace" -o name > "$work/namespace"
    kubectl create -f "$work/driver.yaml" -o name > "$work/created"
    kubectl -n "$namespace" rollout status daemonset --selector app.kubernetes.io/component=kubeletplugin --timeout 5m
fi
python3 -u test/e2e/dra/claims.py
