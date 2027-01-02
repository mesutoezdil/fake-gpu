#!/usr/bin/env bash
# Queue two jobs that each need all eight GPUs and watch Spur run them in turn.
#
#   demo/spur/run.sh [CONTEXT]      default kind-$CLUSTER_NAME, else kind-amd-spur
set -euo pipefail
case ${1:-} in
-h | --help)
    sed -n '2,/^set /{/^set /d;s/^# \{0,1\}//;p;}' "${BASH_SOURCE[0]}"
    exit
    ;;
esac
cd "$(dirname "${BASH_SOURCE[0]}")"
context=${1:-kind-${CLUSTER_NAME:-amd-spur}}

k() {
    printf '\n$ kubectl -n spur %s\n' "$*"
    kubectl --context "$context" -n spur "$@"
}
state() { k wait "spurjob/$1" --for="jsonpath={.status.state}=$2" --timeout=180s; }
pods() { kubectl --context "$context" -n spur get pods -l "spur.amd.com/job-name=$1" -o name; }

# Jobs of an earlier run, and their pods: Spur offers the GPUs again as soon as
# a job is deleted, kubelet only once the pod is gone.
kubectl --context "$context" -n spur delete spurjob first second --ignore-not-found > /dev/null
kubectl --context "$context" -n spur wait pod -l spur.amd.com/job-name --for=delete --timeout=120s > /dev/null
# The controller answers before the operator has registered the node: the
# first jobs would see no GPUs. Wait for a node with GPUs (%G prints gpu:amd-gpu:8,
# or gpu:0 while it has none), and fail on the listing, not on a job that
# waits for ever.
gpus() { awk 'NR > 1 { n = split($2, part, ":"); if (part[n] + 0 > 0) found = 1 } END { exit !found }'; }
listing=
for _ in $(seq 60); do
    listing=$(kubectl --context "$context" -n spur exec spurctld-0 -- spur nodes -N -o "%N %G" 2> /dev/null || true)
    gpus <<< "$listing" && break
    sleep 2
done
gpus <<< "$listing" ||
    { echo "Spur has no node with GPUs after 120 s; spur nodes says:" >&2; echo "$listing" >&2; exit 1; }
k exec spurctld-0 -- spur nodes
k apply -f jobs.yaml -l order=1
state first Running
k apply -f jobs.yaml -l order=2
state second Pending
k get spurjobs
[ -z "$(pods second)" ] || { echo "the second job has a pod although no GPU is free" >&2; exit 1; }
echo "The second job waits in Spur's queue. It has no pod for Kubernetes to schedule."
state first Completed
state second Completed
# Each job must have had the whole node, which a node registered without its GPUs would not give.
for job in first second; do
    logs=$(k logs -l "spur.amd.com/job-name=$job")
    echo "$logs"
    grep -q ' has 8 GPUs$' <<< "$logs" || { echo "the $job job did not get 8 GPUs" >&2; exit 1; }
done
k get spurjobs
