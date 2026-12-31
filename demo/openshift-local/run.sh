#!/usr/bin/env bash
# fake-gpu and AMD's device plugin on OpenShift Local, and a GPU service there
# that OpenShift admits under its restricted-v2 SCC.
#
#   demo/openshift-local/run.sh render       print what install would apply
#   demo/openshift-local/run.sh install      apply it and wait
#   demo/openshift-local/run.sh verify       check SCC, device and answer
#   demo/openshift-local/run.sh cleanup      delete both namespaces
#
#   KUBE_CONTEXT    default crc-admin, which crc start creates
#   IMAGE_REGISTRY  where the cluster pulls the fake-gpu image from, default
#                   ghcr.io/mesutoezdil; push it with scripts/build-images.sh
#
# Needs a running OpenShift Local, kubectl or CRC's oc as kubectl, and helm.
set -euo pipefail
cd "$(dirname "${BASH_SOURCE[0]}")"
# shellcheck source=scripts/release.env
source ../../scripts/release.env

context=${KUBE_CONTEXT:-crc-admin}
k() { kubectl --context "$context" "$@"; }

# The chart with the device plugin and without monitoring.
render() {
    helm template fake-gpu ../../charts/fake-gpu --namespace amd-mock --kube-version 1.37.0 -f ../spur/config.yaml \
        --set "image.repository=${MOCK_IMAGE%:*}" --set "image.tag=${MOCK_IMAGE##*:}" > mock/chart.yaml
}

case ${1:-} in
    render)
        render
        kubectl kustomize mock
        echo ---
        kubectl kustomize service
        ;;
    install)
        render
        k apply -k mock
        k -n amd-mock rollout status ds/fake-gpu --timeout=300s
        k -n amd-mock rollout status ds/fake-gpu-device-plugin --timeout=300s
        k apply -k service
        k -n fake-gpu-demo rollout status deployment/gpu-service --timeout=300s
        ;;
    verify)
        pod=$(k -n fake-gpu-demo get pod -l app=gpu-service --field-selector=status.phase=Running -o name)
        k -n fake-gpu-demo exec "$pod" -- ls -l /dev/kfd /dev/dri
        k get --raw '/api/v1/namespaces/fake-gpu-demo/services/gpu-service:80/proxy/work?seconds=2'
        scc=$(k -n fake-gpu-demo get "$pod" -o 'jsonpath={.metadata.annotations.openshift\.io/scc}')
        echo "admitted under SCC: ${scc:-none}"
        [ "$scc" = restricted-v2 ] || { echo "expected restricted-v2" >&2; exit 1; }
        ;;
    cleanup) k delete namespace fake-gpu-demo amd-mock --ignore-not-found ;;
    *)
        sed -n '2,/^set /{/^set /d;s/^# \{0,1\}//;p;}' run.sh
        [ "${1:-}" = --help ] || exit 1
        ;;
esac
