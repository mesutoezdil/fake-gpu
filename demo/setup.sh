#!/usr/bin/env bash
# Create the kind cluster the demos run on and install fake-gpu into it.
#
#   demo/setup.sh [--allocator dra|device-plugin] [--config FILE] [--skip-cluster]
#   demo/setup.sh --teardown
#
#   --allocator     override the allocator chosen in the config
#   --config        values file, default demo/config.yaml
#   --skip-cluster  the cluster and its images are already there: only (re)install
#   --teardown      delete the cluster
#
#   CLUSTER_NAME    default fake-gpu; the kubectl context is kind-CLUSTER_NAME
#   CONSOLE_PORT, GRAFANA_PORT
#                   host ports of the console and Grafana. Without them the
#                   ports of the config, or the next free ones when a port is
#                   taken, as by the first cluster when you start a second.
#   FAKE_GPU_CHART  default charts/fake-gpu, whose images are built from this
#                   checkout. An oci:// chart uses the published images instead.
#   KIND_NODE_REGISTRY_AUTH=1  hand the node your docker login for those images
#
# Needs docker, kind v0.33, kubectl, helm and, to build, Go.
set -euo pipefail
ROOT=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)
source "$ROOT/scripts/release.env"

die() { echo "setup.sh: $*" >&2; exit 1; }
usage() { sed -n '2,/^set /{/^set /d;s/^# \{0,1\}//;p;}' "${BASH_SOURCE[0]}"; }

cluster=${CLUSTER_NAME:-fake-gpu}
chart=${FAKE_GPU_CHART:-$ROOT/charts/fake-gpu}
config=$ROOT/demo/config.yaml
new_cluster=true
allocator=()
while [ $# -gt 0 ]; do
    case $1 in
        --allocator)
            case ${2:-} in
                dra) allocator=(--set dra.enabled=true --set devicePlugin.enabled=false) ;;
                device-plugin) allocator=(--set dra.enabled=false --set devicePlugin.enabled=true) ;;
                *) die "--allocator takes dra or device-plugin" ;;
            esac
            shift
            ;;
        --config) config=${2:?--config needs a file}; shift ;;
        --skip-cluster) new_cluster=false ;;
        --teardown) exec kind delete cluster --name "$cluster" ;;
        -h | --help) usage; exit ;;
        *) usage >&2; die "unknown argument $1" ;;
    esac
    shift
done
[ -r "$config" ] || die "cannot read $config"

images=()
node=$NODE_IMAGE
source_set=(--set chartSource=oci)
if [[ $chart != oci://* ]]; then
    source_set=()
    node=docker.io/kindest/node:v1.37.0
    images=(--set chartSource=local --set "image.repository=${MOCK_IMAGE%:*}" --set "image.tag=${MOCK_IMAGE##*:}"
        --set "dra.image.repository=${DRA_IMAGE%:*}" --set "dra.image.tag=${DRA_IMAGE##*:}"
        --set "metricsExporter.image=$EXPORTER_IMAGE")
fi

# What the kind configuration chart makes of the same values.
portset=()
from_config() {
    helm template kind "$ROOT/deploy/kind-node/config-chart" --show-only "templates/$1" -f "$config" \
        ${portset[@]+"${portset[@]}"} | grep -v '^#\|^---'
}

# The host ports to use: a new cluster takes free ones, an existing one keeps
# what docker says it was created with.
if $new_cluster; then
    ports=$(from_config runtime.json | python3 -c '
import json, os, re, socket, sys
on = json.load(sys.stdin)
taken, out = set(), []
def busy(port):
    with socket.socket() as s:
        try:
            s.bind(("127.0.0.1", port))
        except OSError:
            return True
    return False
for key, env in (("console", "CONSOLE_PORT"), ("grafana", "GRAFANA_PORT")):
    want = int(re.search(r":(\d+)$", on[key + "URL"])[1])
    port = int(os.environ.get(env) or want)
    while on[key] and not os.environ.get(env) and (port in taken or busy(port)):
        port += 1
    if on[key] and port != want and not os.environ.get(env):
        print(f"setup.sh: host port {want} is taken; the {key} will be on {port}", file=sys.stderr)
    taken.add(port)
    out.append(port)
print(*out)')
    read -r console_port grafana_port <<< "$ports"
else
    sentinel=$(helm template kind "$ROOT/deploy/kind-node/config-chart" --show-only templates/kind.yaml -f "$config" \
        --set hostPorts.console=1 --set hostPorts.grafana=2)
    console_port=$(sed -n 's/.*containerPort: \([0-9]*\), hostPort: 1,.*/\1/p' <<< "$sentinel")
    grafana_port=$(sed -n 's/.*containerPort: \([0-9]*\), hostPort: 2,.*/\1/p' <<< "$sentinel")
    for var in console_port grafana_port; do
        [ -n "${!var}" ] || { printf -v "$var" %s 0; continue; }
        printf -v "$var" %s "$(docker port "$cluster-control-plane" "${!var}/tcp" 2> /dev/null | sed -n '1s/.*://p')"
    done
fi
[ "${console_port:-0}" -gt 0 ] && portset+=(--set "hostPorts.console=$console_port")
[ "${grafana_port:-0}" -gt 0 ] && portset+=(--set "hostPorts.grafana=$grafana_port")

if $new_cluster; then
    if grep -Fxq "$cluster" <<< "$(kind get clusters 2>/dev/null)"; then
        die "kind cluster $cluster exists; use --skip-cluster to install into it or --teardown to delete it"
    fi
    if [ ${#images[@]} -gt 0 ]; then
        # The DRA driver always, so that --skip-cluster can change the allocator.
        parts=(mock dra)
        built=("$MOCK_IMAGE" "$DRA_IMAGE")
        # AMD's exporter is a large download that not every config uses.
        rendered=$(helm template fake-gpu "$chart" --namespace fake-gpu --kube-version 1.37.0 -f "$config" "${images[@]}")
        if grep -Fq "$EXPORTER_IMAGE" <<< "$rendered"; then
            parts+=(exporter)
            built+=("$EXPORTER_IMAGE")
        fi
        CONTAINER_RUNTIME=docker "$ROOT/scripts/build-images.sh" "${parts[@]}"
    fi
    kind create cluster --name "$cluster" --image "$node" --config <(from_config kind.yaml)
    if [ ${#images[@]} -gt 0 ]; then
        kind load docker-image --name "$cluster" "${built[@]}"
    elif [ "${KIND_NODE_REGISTRY_AUTH:-0}" = 1 ]; then
        "$ROOT/scripts/ci/node-registry-auth.sh" "$cluster"
    fi
fi

# A node with a real /dev/dri, as on OrbStack and Docker Desktop, has device
# nodes the agent refuses to take over, so those hosts need keepRealNodes. Once
# the agent runs, /dev/dri holds its own nodes too: a reinstall keeps the
# setting of the release instead of looking again.
real=()
if helm status fake-gpu -n fake-gpu --kube-context "kind-$cluster" > /dev/null 2>&1; then
    if grep -Eq '"keepRealNodes": ?true' <<< "$(helm get values fake-gpu -n fake-gpu --kube-context "kind-$cluster" -o json)"; then
        real=(--set keepRealNodes=true)
    fi
else
    for node in $(kind get nodes --name "$cluster"); do
        if docker exec "$node" sh -c 'ls /dev/dri 2> /dev/null | grep -q .'; then
            echo "setup.sh: $node has a real /dev/dri; installing with keepRealNodes=true" >&2
            real=(--set keepRealNodes=true)
            break
        fi
    done
fi

helm upgrade --install fake-gpu "$chart" --version "$CHART_VERSION" --kube-context "kind-$cluster" \
    --namespace fake-gpu --create-namespace -f "$config" ${source_set[@]+"${source_set[@]}"} ${images[@]+"${images[@]}"} \
    ${allocator[@]+"${allocator[@]}"} ${real[@]+"${real[@]}"} --wait --timeout 10m

# --wait returns once the pods are ready, before the kubelet has the GPUs: the
# device plugin registers and the driver publishes a moment later.
kc=(kubectl --context "kind-$cluster")
expected=$("${kc[@]}" -n fake-gpu exec ds/fake-gpu -c node-agent -- wget -qO- http://localhost:8080/api/gpus |
    python3 -c 'import json, sys; print(len(json.load(sys.stdin)["gpus"]))')
if helm get values fake-gpu -n fake-gpu --kube-context "kind-$cluster" -a -o json |
    python3 -c 'import json, sys; sys.exit(not json.load(sys.stdin)["dra"]["enabled"])'; then
    what="ResourceSlices of gpu.amd.com"
    mode=dra
    read_cmd=(get resourceslices -o json)
else
    what="allocatable amd.com/gpu"
    mode=device-plugin
    read_cmd=(get nodes -o json)
fi
published() {
    "${kc[@]}" "${read_cmd[@]}" 2> /dev/null | python3 -c '
import json, sys
items = json.load(sys.stdin)["items"]
if sys.argv[1] == "dra":
    print(sum(len(i["spec"].get("devices", [])) for i in items if i["spec"]["driver"] == "gpu.amd.com"))
else:
    print(sum(int(i["status"]["allocatable"].get("amd.com/gpu", 0)) for i in items))' "$mode" || echo 0
}
have=0
for _ in $(seq 90); do
    have=$(published)
    [ "$have" = "$expected" ] && break
    sleep 2
done
[ "$have" = "$expected" ] || die "after 180 s the cluster has $have of $expected GPUs in $what; see kubectl -n fake-gpu get pods"
echo "setup.sh: $expected GPUs in $what"

from_config runtime.json | python3 -c '
import json, sys
on = json.load(sys.stdin)
if on["console"]: print("console  " + on["consoleURL"])
if on["grafana"]: print("Grafana  {grafanaURL}  admin / {grafanaPassword}".format(**on))'
