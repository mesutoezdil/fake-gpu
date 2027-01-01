# Install on Kubernetes

This installs the complete chart on a kind cluster: the mock cards, an
allocator, AMD's metrics exporter, Prometheus and Grafana. For scheduling alone
the [quick start](../getting-started.md) needs one image less to build.

You need Docker, kind v0.33 or newer, kubectl, Helm, git and Go 1.26. The chart
needs Kubernetes 1.32; the DRA examples use `resource.k8s.io/v1`, which arrived
in 1.34. Run the commands from the root of a checkout.

## Images

Build the images from your checkout, so that they match the chart in it. The chart
finds them on the node under their release names and pulls nothing from GHCR.
The current release is 0.2.2, published as `oci://ghcr.io/mesutoezdil/fake-gpu`;
see [Releases](releases.md) for which version to use.

```bash
kind create cluster --name fake-gpu --image kindest/node:v1.37.0 \
    --config deploy/kind-node/kind-config.yaml

CONTAINER_RUNTIME=docker scripts/build-images.sh mock dra exporter

source scripts/release.env
kind load docker-image --name fake-gpu "$MOCK_IMAGE" "$DRA_IMAGE" "$EXPORTER_IMAGE"
```

The exporter image contains AMD's own and is about 1.3 GB, and `kind load
docker-image` can take many minutes for it, on a slow disk or under emulation on
arm64. To skip it, leave `exporter` out of the build and the load, and install
with `--set monitoring.enabled=false --set metricsExporter.enabled=false`. The
device plugin then no longer learns of unhealthy cards, see
[health](device-plugin.md#health). Or pull the image inside the node, which
needs no load:

```bash
docker exec fake-gpu-control-plane crictl pull "$EXPORTER_IMAGE"
```

(`EXPORTER_IMAGE` is set by `source scripts/release.env`, and the chart's
pull policy `IfNotPresent` then finds it.) This pulls from the registry that the
image name points to, so that registry must be reachable from the node.

## Install

```bash
helm install fake-gpu charts/fake-gpu -n fake-gpu --create-namespace --wait --timeout 10m
kubectl -n fake-gpu get pods
```

On a host where the kind node has a real `/dev/dri`, such as OrbStack and Docker
Desktop, add `--set keepRealNodes=true` to the `helm install` command. Without it
the agent stops with `belongs to a real device` and restarts in a loop, and
`--wait` times out. See [Settings](#settings).

```text
NAME                                   READY   STATUS    RESTARTS   AGE
fake-gpu-dra-kubeletplugin-4v284       1/1     Running   0          4m33s
fake-gpu-grafana-598cd8d9bf-n99zc      1/1     Running   0          4m33s
fake-gpu-l27rt                         1/1     Running   0          53s
fake-gpu-metrics-exporter-txzxq        1/1     Running   0          4m33s
fake-gpu-prometheus-65bfdc7c78-b6flm   1/1     Running   0          4m33s
```

The kind configuration maps two node ports to your machine. The console is on
[localhost:8080](http://localhost:8080), Grafana on
[localhost:3000](http://localhost:3000) with user `admin` and password
`fake-gpu`. kind cannot add ports to an existing cluster. For other ports, change
`hostPort` in `deploy/kind-node/kind-config.yaml` before you create it.

Install one release per cluster. The chart refuses a second one, because two
agents would write the same directory and device nodes.

## Choose the allocator

The chart runs one of AMD's two allocators and refuses both at once.

- AMD's DRA driver is the default. Pods ask for a GPU with a ResourceClaim and
  can select by model, memory or PCI root. See [DRA](dra.md).
- AMD's device plugin serves the `amd.com/gpu` resource and works on clusters
  without DRA. It also takes unhealthy cards out of scheduling while it runs;
  the DRA driver does not. See [device plugin](device-plugin.md).

## Settings

Set these with `--set` or in a values file. A misspelt key fails the install,
also under `dra`.
[values.yaml](../../charts/fake-gpu/values.yaml) has all of them; this table
lists every one, and `scripts/ci/check-repository.py` fails when a key of values.yaml is missing here.

| Value | Default | Effect |
| --- | --- | --- |
| `gpu.profile` | `mi300x` | The card, one of the files in [profiles](../../profiles) |
| `gpu.partition` | `SPX` | `DPX` starts every MI300X as [two devices](partition-allocation.md) |
| `dra.enabled` | `true` | AMD's DRA driver |
| `devicePlugin.enabled` | `false` | AMD's device plugin |
| `metricsExporter.enabled` | `true` | AMD's metrics exporter, also the source of GPU health |
| `monitoring.enabled` | `true` | Prometheus and Grafana; needs the exporter |
| `dashboard.enabled` | `true` | Puts the console on a node port. The API runs either way |
| `nri.enabled` | `false` | Mounts the mock libraries into GPU pods, see [HIP programs](hip.md#in-a-pod) |
| `kernelLog.enabled` | `false` | Writes faults to the [kernel log](faults.md#kernel-log) of the node |
| `driverMock.enabled` | `false` | Device nodes that [can be opened](driver-mock.md) |
| `nodeSelector` | all nodes | Which nodes get cards. Set `dra.kubeletPlugin.nodeSelector` to the same |
| `mockRootDir` | `/var/lib/fake-gpu` | The directory on the node. Set `dra.mockSysPath` to its `sys` |
| `nameOverride`, `fullnameOverride` | empty | Replace the chart's name, or the whole name of the resources (cut to 37 characters) |
| `image.repository` | `ghcr.io/mesutoezdil/fake-gpu` | The agent image |
| `image.tag` | the chart's appVersion | The tag of the agent image |
| `image.pullPolicy` | `IfNotPresent` | Pull policy of the agent image |
| `imagePullSecrets` | none | Pull secrets for the agent, exporter, Prometheus, Grafana, device plugin and restart hook. The DRA driver takes `dra.imagePullSecrets` |
| `tolerations` | `operator: Exists` | Tolerations of the agent, the device plugin and the exporter |
| `api.port` | `8080` | The port of the agent's API and console |
| `dashboard.nodePort` | `30080` | The node port of the console. It must differ from `monitoring.grafana.nodePort` |
| `prometheus.serviceMonitor.enabled` | `false` | A ServiceMonitor for the agent's `/metrics` |
| `prometheus.serviceMonitor.interval` | `15s` | Its scrape interval |
| `metricsExporter.image` | the fake exporter image | The exporter image |
| `metricsExporter.imagePullPolicy` | `IfNotPresent` | Pull policy of the exporter image |
| `metricsExporter.readinessTimeoutSeconds` | `5` | Readiness probe timeout of the exporter. Raise it where the exporter runs under emulation |
| `metricsExporter.serviceMonitor.enabled` | `false` | A ServiceMonitor for the exporter, for the Prometheus Operator |
| `metricsExporter.serviceMonitor.interval` | `15s` | Its scrape interval |
| `metricsExporter.dashboard.enabled` | `false` | The dashboard in a ConfigMap that the sidecar of a Grafana of your own finds |
| `monitoring.prometheus.image` | `docker.io/prom/prometheus:v3.15.0-distroless` | The image of the bundled Prometheus |
| `monitoring.prometheus.resources.requests` | `cpu: 100m`, `memory: 128Mi` | What Prometheus requests |
| `monitoring.prometheus.resources.limits` | `memory: 512Mi` | The limits of Prometheus |
| `monitoring.grafana.enabled` | `true` | Grafana |
| `monitoring.grafana.image` | `docker.io/grafana/grafana:13.2.3-distroless` | The image of the bundled Grafana |
| `monitoring.grafana.nodePort` | `30300` | The node port of Grafana |
| `monitoring.grafana.adminPassword` | `fake-gpu` | The password of the Grafana user `admin` |
| `monitoring.grafana.resources.requests` | `cpu: 100m`, `memory: 256Mi` | What Grafana requests |
| `monitoring.grafana.resources.limits` | `memory: 1Gi` | The limits of Grafana |
| `devicePlugin.image` | `docker.io/rocm/k8s-device-plugin:1.31.0.12` | The device plugin image |
| `devicePlugin.imagePullPolicy` | `IfNotPresent` | Pull policy of the device plugin image |
| `devicePlugin.namespace` | `kube-system` | Where the device plugin runs, see [device plugin](device-plugin.md) |
| `dra.allowDefaultNamespace` | `false` | Lets the DRA driver run in the `default` namespace |
| `dra.mockSysPath` | `/var/lib/fake-gpu/sys` | The `sys` directory of `mockRootDir` |
| `dra.image.repository`, `dra.image.tag` | `ghcr.io/mesutoezdil/amd-gpu-dra-driver`, `v1.0.1-fake.1` | The DRA driver image |
| `dra.image.pullPolicy` | `IfNotPresent` | Pull policy of the DRA driver image |
| `dra.kubeletPlugin.nodeSelector`, `dra.kubeletPlugin.tolerations` | all nodes, `operator: Exists` | Placement of the DRA driver |
| `keepRealNodes` | `false` | Keeps a node that a real device owns, see below |

Leave the chart off nodes with a GPU. The agent creates `/dev/kfd` and the nodes
in `/dev/dri` that have the numbers of its cards. If a real device of any
vendor, an NVIDIA card as much as an AMD one, already owns one of them, the
agent stops with an error and leaves that node alone, because a pod given the
fake card would get the real one. `keepRealNodes=true` makes it keep that node
and go on, which suits a display adapter that no pod asks for.

### Security defaults

The chart is for test clusters, and its defaults are open. The API and the console
ask for no login, and anyone who can reach the node can inject faults and change
the cards. The console is on NodePort 30080. Grafana is on NodePort 30300, with
the user `admin` and the password `fake-gpu`. Close what you do not need:

```bash
helm upgrade fake-gpu charts/fake-gpu -n fake-gpu --reuse-values \
    --set dashboard.enabled=false \
    --set monitoring.grafana.enabled=false
```

`dashboard.enabled=false` turns the console's service into a ClusterIP, so no node
port opens; the API keeps running and is reachable inside the cluster, for example
with `kubectl port-forward`. `monitoring.grafana.adminPassword` sets another
Grafana password. Do not install the chart on a cluster that is open to people you
do not trust.

## Change the cards

Delete the pods that hold a GPU, then upgrade:

```bash
helm upgrade fake-gpu charts/fake-gpu -n fake-gpu --reuse-values \
    --set gpu.profile=mi250x --wait
```

The agent, the exporter and the allocator restart by themselves and publish the
new cards. The same goes for `gpu.partition`, but `DPX` exists only for MI300X:
with `gpu.profile=mi250x` the install fails with `gpu.partition=DPX needs
gpu.profile=mi300x`. The console can switch the profile
of a running agent too, but nothing restarts then, and the allocator keeps
offering the old cards. Pods that still run when the profile changes stay on
the old cards, so delete them first.

## More than one node

Every node runs its own agent with its own cards and its own faults. The console
port leads to any one of the agents, a different one with each connection. Talk
to a certain node through its pod:

```bash
kubectl -n fake-gpu get pods -o wide -l app.kubernetes.io/name=fake-gpu
kubectl -n fake-gpu exec <pod> -c node-agent -- fakegpuctl list
```

## Remove it

```bash
helm uninstall fake-gpu -n fake-gpu
kind delete cluster --name fake-gpu
```

On a cluster that stays, uninstalling leaves files on every node: the state
directory `/var/lib/fake-gpu`, the device nodes in `/dev`, and `amd.json` in
`/etc/cdi` and `/var/run/cdi`. Delete them by hand if the node has another use.

With the device plugin, the kubelet also keeps the socket `amd.com_gpu` and the
file `plugins/gpu.amd.com/checkpoint.json` in its plugin directory, and the node
keeps the capacity `amd.com/gpu` with an allocatable count of 0 until the
kubelet restarts.

## Users in the images

The agent and driver images run as root on purpose. The agent makes device
nodes with `mknod` and writes state under `/var/lib/fake-gpu`, which needs
root and a privileged pod. The images carry a `HEALTHCHECK` on `/healthz` for
plain `docker run`; in Kubernetes only the probes of the chart count.
