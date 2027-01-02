#!/usr/bin/env bash
# Run one cluster suite from start to finish on a kind cluster of its own:
# build the images from this checkout, create the cluster, install the chart,
# run the checks, delete the cluster.
#
#   scripts/ci/cluster.sh allocation     dashboards, allocation and restarts
#   scripts/ci/cluster.sh upstream-dra   the DRA driver installed on its own: from the
#                                        chart of this repository, then AMD's own, then HAMi's
#   scripts/ci/cluster.sh partition      fixed MI300X DPX partitions
#   scripts/ci/cluster.sh profile        scheduling and faults for one PROFILE
#   scripts/ci/cluster.sh switch         helm upgrade to other GPUs; with the
#                                        plugin also GPU health
#   scripts/ci/cluster.sh nri            pods the NRI plugin changes, and others; with
#                                        either allocator
#   scripts/ci/cluster.sh telemetry      AMD's exporter with Prometheus Operator
#   scripts/ci/cluster.sh demo           the presenter demos
#
#   ALLOCATOR=dra|device-plugin   default dra; profile always uses the plugin
#   BACKEND=nodes|cuse            cuse needs the cuse module on the host
#   PROFILE=mi300x                GPU model for the profile suite
#   PUBLISHED=1                   test the published release, build nothing;
#                                 needs a docker login to its registry
#   PREBUILT_IMAGES=DIR           load the images from DIR/NAME.tar.zst instead of
#                                 building them; CI builds each of them once
#   IMAGE_CACHE=DIR               load the Docker Hub images the suite pulls from
#                                 the directories in DIR, made by scripts/ci/image-cache.sh
#   KEEP_CLUSTER=1                leave the cluster running
#   CLUSTER_NAME=fake-gpu         the demo suite needs the default
#   IMAGE_REGISTRY=NAME           build and install images under another name,
#                                 so two checkouts do not share tags
#
# Needs docker, kind, kubectl, helm, Python 3 and, to build, Go. Host ports
# 3000, 8080, 13000 and 19090 must be free. Logs of a failure go to tmp/ci/logs.
set -euo pipefail
cd "$(dirname "${BASH_SOURCE[0]}")/../.."
source scripts/release.env

suite=${1:?usage: cluster.sh SUITE}
allocator=${ALLOCATOR:-dra}
backend=${BACKEND:-nodes}
profile=${PROFILE:-mi300x}
published=${PUBLISHED:-0}
cluster=${CLUSTER_NAME:-fake-gpu}
export KUBECONFIG="$PWD/tmp/ci/kubeconfig" KIND_EXPERIMENTAL_PROVIDER=docker
export FAKE_GPU_CHART=charts/fake-gpu CHART_VERSION
if [ "$published" = 1 ]; then FAKE_GPU_CHART=oci://$IMAGE_REGISTRY/fake-gpu; fi

# What the suite installs, and the images that takes.
images=(node mock)
# The suites reach the console and Grafana through the kind node ports.
values=(--set dashboard.enabled=true --set monitoring.grafana.nodePort=30300 --set-string monitoring.grafana.adminPassword=fake-gpu)
# A runner with a display adapter owns one of the card numbers the mock uses.
if compgen -G '/dev/dri/card*' >/dev/null; then values+=(--set keepRealNodes=true); fi
exporter=true # chart default: AMD exporter, Prometheus and Grafana
stack=bundled # what serves the metrics: bundled, operator or none
case $suite in
    allocation | demo) ;;
    partition) values+=(--set gpu.partition=DPX) ;;
    upstream-dra) values+=(--set dra.enabled=false) exporter=false ;;
    switch) if [ "$allocator" = dra ]; then exporter=false; else values+=(--set monitoring.enabled=false) stack=none; fi ;;
    nri) values+=(--set nri.enabled=true) exporter=false ;;
    profile) allocator=device-plugin values+=(--set "gpu.profile=$profile") exporter=false ;;
    telemetry) values+=(--set monitoring.enabled=false) stack=operator ;;
    *) echo "unknown suite $suite" >&2; exit 1 ;;
esac
case $allocator in
    dra) images+=(dra) ;;
    device-plugin) values+=(--set dra.enabled=false --set devicePlugin.enabled=true) ;;
    *) echo "ALLOCATOR must be dra or device-plugin" >&2; exit 1 ;;
esac
if $exporter; then
    images+=(exporter)
else
    values+=(--set monitoring.enabled=false --set metricsExporter.enabled=false)
    stack=none
fi
# The categories of scripts/ci/image-cache.sh this suite needs.
cached=()
[ "$allocator" != device-plugin ] || cached+=(device-plugin)
[ "$stack" = none ] || cached+=("$stack")
case $backend in
    nodes) ;;
    cuse)
        # Elsewhere Docker runs in a VM, whose modules this script cannot see.
        [ "$(uname)" != Linux ] || [ -c /dev/cuse ] || { echo "/dev/cuse is missing; run: sudo modprobe cuse" >&2; exit 1; }
        images[1]=driver
        values+=(--set driverMock.enabled=true --set "image.repository=${DRIVER_IMAGE%:*}")
        ;;
    *) echo "BACKEND must be nodes or cuse" >&2; exit 1 ;;
esac
if [ "$IMAGE_REGISTRY" != ghcr.io/mesutoezdil ]; then
    # Before the others, so the cuse backend's image still wins.
    values=(--set "image.repository=${MOCK_IMAGE%:*},dra.image.repository=${DRA_IMAGE%:*},metricsExporter.image=$EXPORTER_IMAGE"
        ${values[@]+"${values[@]}"})
fi

section() { printf '\n=== %s\n' "$*"; }

forwards=()
created=false
finish() {
    local status=$?
    trap - EXIT
    set +e
    for pid in ${forwards[@]+"${forwards[@]}"}; do kill "$pid" 2>/dev/null; done
    if $created && [ $status -ne 0 ]; then
        section "Cluster state after the failure"
        kubectl get nodes,pods,resourceclaims -A -o wide
        kubectl get events -A --sort-by=.lastTimestamp | tail -40
        kind export logs tmp/ci/logs --name "$cluster" >/dev/null
    fi
    if $created && [ "${KEEP_CLUSTER:-0}" != 1 ]; then kind delete cluster --name "$cluster"; fi
    exit $status
}
trap finish EXIT

create_cluster() {
    if grep -Fxq "$cluster" <<< "$(kind get clusters 2>/dev/null)"; then
        echo "kind cluster $cluster already exists; delete it first" >&2
        exit 1
    fi
    mkdir -p tmp/ci
    if [ "$published" = 1 ]; then
        :
    elif [ -n "${PREBUILT_IMAGES:-}" ]; then
        section "Load ${images[*]}"
        local part
        for part in "${images[@]}"; do zstd -dc "$PREBUILT_IMAGES/$part.tar.zst" | docker load; done
    else
        section "Build ${images[*]}"
        CONTAINER_RUNTIME=docker scripts/build-images.sh "${images[@]}"
    fi
    created=true
    # demo/setup.sh creates the published demo's cluster, as a reader would.
    [ "$suite-$published" != demo-1 ] || return 0
    section "Create the cluster"
    kind create cluster --name "$cluster" --image "$NODE_IMAGE" --config deploy/kind-node/kind-config.yaml
    # In the background, beside the pulls and loads below; cached images that did not load are pulled by the kubelet.
    local dir loading=()
    for dir in ${IMAGE_CACHE:+"$IMAGE_CACHE"/*/}; do
        [ -s "$dir/index" ] || continue
        scripts/ci/image-cache.sh kind-load "$dir" "$cluster" ${cached[@]+"${cached[@]}"} &
        loading+=($!)
    done
    # What the test pods run. The registry limits anonymous pulls, and kubelet
    # waits minutes between its attempts.
    local image
    while read -r image; do
        for _ in {1..20}; do
            ! docker exec "$cluster-control-plane" crictl pull "$image" || break
            sleep 15
        done
    done < <(grep -rhoE 'public\.ecr\.aws/[a-z0-9/._:-]+' deploy/workloads test/e2e | sort -u)
    if [ "$published" = 1 ]; then
        scripts/ci/node-registry-auth.sh "$cluster"
        return
    fi
    local part pid
    for part in "${images[@]}"; do
        case $part in
            mock) kind load docker-image --name "$cluster" "$MOCK_IMAGE" ;;
            driver) kind load docker-image --name "$cluster" "$DRIVER_IMAGE" ;;
            dra) kind load docker-image --name "$cluster" "$DRA_IMAGE" ;;
            exporter) kind load docker-image --name "$cluster" "$EXPORTER_IMAGE" ;;
        esac
    done
    for pid in ${loading[@]+"${loading[@]}"}; do wait "$pid" || true; done
}

install() {
    section "Install the chart"
    helm upgrade --install fake-gpu "$FAKE_GPU_CHART" --version "$CHART_VERSION" \
        --namespace fake-gpu --create-namespace ${values[@]+"${values[@]}"} --wait --timeout 8m
}

check() {
    section "$*"
    env "$@"
}

# forward NAMESPACE SERVICE LOCAL:REMOTE, kept up until this script ends.
# kubectl gives up when the pod is not running yet, as after helm --wait for
# what an operator starts, and when it is replaced.
forward() {
    (
        trap 'kill $!; exit' TERM
        while :; do
            kubectl -n "$1" port-forward "svc/$2" "$3" >/dev/null &
            wait $! || sleep 1
        done
    ) &
    forwards+=($!)
}

driver_checks() {
    check ALLOCATOR="$allocator" DRIVER_IMAGE="$DRIVER_IMAGE" "$@" python3 -u test/e2e/driver/allocated.py
}

restart_checks() {
    if [ "$backend" = cuse ]; then
        driver_checks
        check PROVIDER_RESTART_MODE=unclean python3 -u test/e2e/driver/restart.py
        driver_checks
    fi
    check PROVIDER_RESTART_MODE=graceful python3 -u test/e2e/driver/restart.py
    if [ "$backend" = cuse ]; then driver_checks; fi
}

telemetry_checks() {
    local round
    for round in "first start" "after an exporter restart"; do
        section "Telemetry, $round"
        check PROMETHEUS_URL=http://localhost:19090 GRAFANA_URL="$1" python3 -u test/e2e/telemetry/pipeline.py
        check PROMETHEUS_URL=http://localhost:19090 ALLOCATOR="$allocator" python3 -u test/e2e/telemetry/attribution.py
        [ "$round" = "first start" ] || break
        kubectl -n fake-gpu rollout restart ds/fake-gpu-metrics-exporter
        kubectl -n fake-gpu rollout status ds/fake-gpu-metrics-exporter --timeout=300s
    done
}

create_cluster
case $suite in
    allocation)
        install
        check python3 -u test/e2e/demo/ports.py
        if [ "$allocator" = dra ]; then
            check INSTALL_DRIVER=0 test/e2e/dra/run.sh
            check python3 -u test/e2e/dra/constraints.py
            check python3 -u test/e2e/dra/lifecycle.py
        fi
        check MODE="$allocator" python3 -u test/e2e/demo/workloads.py
        restart_checks
        if [ "$backend" = cuse ]; then
            forward fake-gpu fake-gpu-prometheus 19090:9090
            telemetry_checks http://localhost:3000
        fi
        ;;
    upstream-dra)
        install
        check DRA_CHART=shipped test/e2e/dra/run.sh
        check DRA_CHART=upstream test/e2e/dra/run.sh
        check DRA_CHART=hami test/e2e/dra/run.sh
        ;;
    partition)
        install
        check python3 -u test/e2e/dra/partitions.py
        if [ "$backend" = cuse ]; then driver_checks PARTITION_MODE=DPX; fi
        ;;
    switch)
        install
        if [ "$allocator" = device-plugin ]; then check python3 -u test/e2e/profile/health.py; fi
        check python3 -u test/e2e/profile/switch.py
        ;;
    nri)
        install
        check python3 -u test/e2e/nri/inject.py
        ;;
    profile)
        install
        check PROFILE="$profile" python3 -u test/e2e/profile/scheduling.py
        if [ "$profile-$backend" = mi300x-nodes ]; then
            check MODE=device-plugin python3 -u test/e2e/demo/workloads.py
        fi
        ;;
    telemetry)
        install
        section "Replace the bundled monitoring"
        scripts/setup-monitoring.sh
        # Helm does not wait for what the operator starts, and a port-forward
        # to a pod that is not running ends at once.
        kubectl -n monitoring wait prometheus/monitoring-kube-prometheus-prometheus --for condition=Available --timeout 5m
        forward monitoring monitoring-kube-prometheus-prometheus 19090:9090
        forward monitoring monitoring-grafana 13000:80
        telemetry_checks http://localhost:13000
        ;;
    demo)
        config=$PWD/tmp/ci/demo.yaml
        cp demo/config.yaml "$config"
        if [ "$allocator" = device-plugin ]; then
            sed -e '/^dra:/{n;s/true/false/;}' -e '/^devicePlugin:/{n;s/false/true/;}' demo/config.yaml > "$config"
        fi
        if compgen -G '/dev/dri/card*' >/dev/null; then printf 'keepRealNodes: true\n' >> "$config"; fi
        section "Set the demo up"
        if [ "$published" = 1 ]; then
            KIND_NODE_REGISTRY_AUTH=1 demo/setup.sh --config "$config"
        else
            demo/setup.sh --config "$config" --skip-cluster
        fi
        check python3 -u test/e2e/demo/ports.py
        check ALLOCATOR="$allocator" DEMO_CONFIG="$config" python3 -u test/e2e/demo/presenter.py
        section "Turn both dashboards off and on again"
        helm upgrade fake-gpu "$FAKE_GPU_CHART" --version "$CHART_VERSION" --namespace fake-gpu --reuse-values \
            --set dashboard.enabled=false --set monitoring.grafana.enabled=false --wait --timeout 5m
        check python3 -u test/e2e/demo/ports.py closed
        demo/setup.sh --config "$config" --skip-cluster
        check python3 -u test/e2e/demo/ports.py
        ;;
esac
section "$suite passed"
