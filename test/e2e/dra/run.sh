#!/usr/bin/env bash
# The basic DRA checks, against the driver of the fake-gpu chart or against
# a standalone install of one of the two charts.
#
#   test/e2e/dra/run.sh                     install the shipped chart with DRA_IMAGE first
#   DRA_CHART=upstream test/e2e/dra/run.sh  install AMD's own chart and image
#   INSTALL_DRIVER=0 test/e2e/dra/run.sh    use the driver that is there
#
#   DRA_CHART  shipped, the chart of this repository with the image of
#              scripts/release.env, or upstream, AMD's chart at DRA_COMMIT with
#              AMD's image of DRA_VERSION, whose /sys sys-remap.sh redirects
#              or hami, HAMi's chart and image, which also need the mock's
#              libamd_smi and smi state, and whose cards must then have a uuid
#   DRA_NS     namespace for the driver, default amd-gpu-dra
#   KEEP=1     leave the driver and the test namespace
#
# Installing takes helm, and with DRA_CHART=upstream git, and fake-gpu running
# with dra.enabled=false on nodes labelled fake-gpu.amd.com/type=sgpu.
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

    version=$(kubectl version -o json | python3 -c 'import json, sys; print(json.load(sys.stdin)["serverVersion"]["gitVersion"])')
    case ${DRA_CHART:-shipped} in
        shipped)
            helm template amd-gpu-dra charts/fake-gpu/charts/k8s-gpu-dra-driver --namespace "$namespace" \
                --kube-version "$version" --values deploy/dra/values-mock.yaml \
                --set "image.repository=${DRA_IMAGE%:*},image.tag=${DRA_IMAGE##*:}" > "$work/driver.yaml"
            ;;
        upstream)
            git init --quiet "$work/amd"
            git -C "$work/amd" fetch --quiet --depth 1 https://github.com/ROCm/k8s-gpu-dra-driver "$DRA_COMMIT"
            git -C "$work/amd" checkout --quiet FETCH_HEAD
            helm template amd-gpu-dra "$work/amd/helm-charts-k8s" --namespace "$namespace" --kube-version "$version" \
                --values deploy/dra/values-mock.yaml --set "image.tag=$DRA_VERSION" | deploy/dra/sys-remap.sh > "$work/driver.yaml"
            ;;
        hami)
            git init --quiet "$work/hami"
            git -C "$work/hami" fetch --quiet --depth 1 https://github.com/Project-HAMi/amd-dra-driver "$HAMI_DRA_COMMIT"
            git -C "$work/hami" checkout --quiet FETCH_HEAD
            helm template amd-gpu-dra "$work/hami/helm-charts-k8s" --namespace "$namespace" --kube-version "$version" \
                --values deploy/dra/values-mock.yaml \
                --set "image.repository=ghcr.io/project-hami/amd-dra-driver,image.tag=$HAMI_DRA_VERSION" \
                | MOCK_SMI_AT=/usr/lib64/libamd_smi.so.27 deploy/dra/sys-remap.sh > "$work/driver.yaml"
            ;;
        *) echo "DRA_CHART must be shipped, upstream or hami" >&2; exit 1 ;;
    esac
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
EXPECT_UUID=$([ "${DRA_CHART:-shipped}" = hami ] && echo 1 || echo 0) python3 -u test/e2e/dra/claims.py
