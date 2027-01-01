#!/usr/bin/env bash
# Put AMD's Spur batch scheduler on a kind cluster of its own, amd-spur.
#
#   demo/spur/setup.sh [--skip-cluster | --teardown]
#
# Options and environment are those of demo/setup.sh.
set -euo pipefail
case " $* " in *" -h "* | *" --help "*)
    sed -n '2,/^set /{/^set /d;s/^# \{0,1\}//;p;}' "${BASH_SOURCE[0]}"
    exit
    ;;
esac
cd "$(dirname "${BASH_SOURCE[0]}")"
export CLUSTER_NAME=${CLUSTER_NAME:-amd-spur}
../setup.sh --config "$PWD/config.yaml" "$@"
case " $* " in *" --teardown "*) exit ;; esac
context=kind-$CLUSTER_NAME
# The operator offers Spur only the nodes with this label.
kubectl --context "$context" label nodes --all --overwrite spur.amd.com/managed=true
kubectl --context "$context" apply -k .
kubectl --context "$context" -n spur rollout status statefulset/spurctld --timeout=300s
kubectl --context "$context" -n spur rollout status deployment/spur-k8s-operator --timeout=300s
echo "next     demo/spur/run.sh $context"
