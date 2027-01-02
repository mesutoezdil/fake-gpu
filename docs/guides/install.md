# Install on Kubernetes

This installs the complete chart on a kind cluster: the mock cards, an
allocator, AMD's metrics exporter, Prometheus and Grafana. For scheduling alone
the [quick start](../getting-started.md) needs one image less to build.

You need Docker, kind v0.33 or newer, kubectl, Helm, git and Go 1.26. The chart
needs Kubernetes 1.32; the DRA examples use `resource.k8s.io/v1`, which arrived
in 1.34. Run the commands from the root of a checkout.

## Published release

To install the release without building anything, into a cluster you have:

```bash
helm install fake-gpu oci://ghcr.io/mesutoezdil/fake-gpu --version 0.3.1 \
    --namespace fake-gpu --create-namespace --wait
```

On a kind cluster this took about 2m17s. If the node has a real `/dev/dri`, as
on OrbStack and Docker Desktop, add `--set keepRealNodes=true`, see
[kind on a machine with a display adapter](#kind-on-a-machine-with-a-display-adapter).
The rest of this page builds from a checkout, the developer path.

## Images

Build the images from your checkout, so that they match the chart in it. The chart
finds them on the node under their release names and pulls nothing from GHCR.
The current release is 0.3.1, published as `oci://ghcr.io/mesutoezdil/fake-gpu`;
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

The chart opens no node port by default. Reach the console and Grafana with
`kubectl port-forward`, as the notes of the release print. Grafana's password is
generated:

```bash
kubectl -n fake-gpu port-forward svc/fake-gpu-metrics 8080:8080
kubectl -n fake-gpu port-forward svc/fake-gpu-grafana 3000:3000
kubectl -n fake-gpu get secret fake-gpu-grafana -o jsonpath='{.data.password}' | base64 -d
```

The kind configuration maps the node ports 30080 and 30300 to
[localhost:8080](http://localhost:8080) and [localhost:3000](http://localhost:3000).
To use them, install with `--set dashboard.enabled=true --set monitoring.grafana.nodePort=30300`;
`demo/setup.sh` does, with the Grafana password `fake-gpu`. kind cannot add ports to an
existing cluster. For other ports, change `hostPort` in
`deploy/kind-node/kind-config.yaml` before you create it.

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
| `metricsExporter.enabled` | unset, on | AMD's metrics exporter, also the source of GPU health. Unset it is off for a WSL profile, and `true` is refused there |
| `monitoring.enabled` | unset, on | Prometheus and Grafana; needs the exporter. Unset it is off for a WSL profile, and `true` is refused there |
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
| `imagePullSecrets` | none | Pull secrets for the agent, exporter, Prometheus, Grafana, device plugin and the hooks. They are looked up in the release namespace. The DRA driver takes `dra.imagePullSecrets` |
| `tolerations` | `operator: Exists` | Tolerations of the agent, the device plugin, the exporter and the hooks |
| `api.port` | `8080` | The port of the agent's API and console |
| `dashboard.enabled` | `false` | Opens the console and the API on the node port below. Off, they are a ClusterIP Service |
| `dashboard.nodePort` | `30080` | The node port of the console, when `dashboard.enabled`. It must differ from `monitoring.grafana.nodePort` |
| `networkPolicy.enabled`, `networkPolicy.allowFrom` | `false`, none | A NetworkPolicy that limits the agent's API to the release namespace and to the peers in `allowFrom`, see [Security defaults](#security-defaults) |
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
| `monitoring.grafana.nodePort` | `0`, none | The node port of Grafana. `0` keeps it a ClusterIP Service |
| `monitoring.grafana.adminPassword` | empty, generated | The password of the Grafana user `admin`. Empty makes a random one once, kept in the Secret `<release>-grafana` |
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
| `chartSource` | empty | `oci` or `local`: where the release was installed from, which the upgrade command in the install notes uses. `demo/setup.sh` sets it |
| `agent.priorityClassName` | `system-node-critical` | Priority class of the agent pod |
| `agent.leaseTTL` | empty, the agent's 30s | How long a workload lease of `fakegpuctl exec` lives without a renewal, a Go duration such as `1m`. Passed as `-lease-ttl` |
| `agent.resources.requests`, `agent.resources.limits` | `cpu: 20m`, `memory: 32Mi`; `memory: 256Mi` | Requests and limits of the agent |
| `agent.livenessProbe.initialDelaySeconds`, `agent.livenessProbe.periodSeconds`, `agent.livenessProbe.timeoutSeconds`, `agent.livenessProbe.failureThreshold` | `30`, `10`, `3`, `6` | Timings of the agent's liveness probe on `/healthz` |
| `nri.resources.requests`, `nri.resources.limits` | `cpu: 10m`, `memory: 16Mi`; `memory: 128Mi` | Requests and limits of the NRI plugin container |
| `cleanup.enabled` | `true` | A hook that cleans the nodes and the ResourceSlices on `helm uninstall`, see [Remove it](#remove-it) |
| `devicePlugin.imagePullSecrets` | none, the top-level ones | Pull secrets for the device plugin. They must exist in `devicePlugin.namespace`, which is not the release namespace by default |
| `monitoring.nodeSelector`, `monitoring.tolerations` | none | Placement of Prometheus and Grafana. The top-level `nodeSelector` and `tolerations` do not apply to them |

Leave the chart off nodes with a GPU. The agent creates `/dev/kfd` and the nodes
in `/dev/dri` that have the numbers of its cards. If a real device of any
vendor, an NVIDIA card as much as an AMD one, already owns one of them, the
agent stops with an error and leaves that node alone, because a pod given the
fake card would get the real one. `keepRealNodes=true` makes it keep that node
and go on, which suits a display adapter that no pod asks for.

### kind on a machine with a display adapter

Docker Desktop and OrbStack, and any Linux host with a GPU or display adapter,
hand `/dev/dri/card0` and `renderD128` to the kind node. The mock's first card
is `renderD128` too, so the default agent stops with `belongs to a real device`
and crash-loops, and `helm install --wait` times out. Install with

```bash
helm install fake-gpu charts/fake-gpu -n fake-gpu --create-namespace \
    --set keepRealNodes=true --wait --timeout 10m
```

The mock keeps the real node for that number, so a pod given the first card
gets the adapter's node. See [troubleshooting](../troubleshooting.md#the-agent-crash-loops-with-belongs-to-a-real-device).

### Security defaults

The API and the console ask for no login, and anyone who can reach the agent can
inject faults and change the cards. So the chart opens nothing to the nodes by
default:

- `dashboard.enabled` is `false`: the agent's Service is a ClusterIP, so no node
  port opens. The API still runs inside the cluster; reach it with
  `kubectl port-forward`.
- Grafana has no node port (`monitoring.grafana.nodePort` is `0`), and its
  password is random, made at the first install and kept through upgrades and
  rollbacks in the Secret `<release>-grafana`. `monitoring.grafana.adminPassword`
  sets one of your own.
- `networkPolicy.enabled=true` adds a NetworkPolicy that lets only the release
  namespace reach the agent's port. Put a Prometheus operator's namespace or the
  address a node port arrives from into `networkPolicy.allowFrom`, as
  NetworkPolicyPeer entries. It needs a CNI that enforces NetworkPolicy.

```bash
helm upgrade fake-gpu charts/fake-gpu -n fake-gpu --reuse-values \
    --set dashboard.enabled=true --set monitoring.grafana.nodePort=30300
```

opens the two node ports again, as the demo does. There is no token for the API;
do not open a node port on a cluster that is open to people you do not trust.

## Change the cards

Delete the pods that hold a GPU, then upgrade:

```bash
helm upgrade fake-gpu charts/fake-gpu -n fake-gpu --reuse-values \
    --set gpu.profile=mi250x --wait
```

The agent, the exporter and the allocator restart by themselves and publish the
new cards. The same goes for `gpu.partition` and for `helm rollback`: a hook
stamps the DRA driver with the current cards after every upgrade and rollback,
so the driver restarts exactly when they differ from those it started with.
`DPX` exists only for MI300X: with `gpu.profile=mi250x` the install fails with
`gpu.partition=DPX needs gpu.profile=mi300x`. The console can switch the profile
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

A post-delete hook (`cleanup.enabled`, on by default) does the cleaning of a
cluster that stays. It waits for the pods of the release to end, deletes the
DRA driver's ResourceSlices (`spec.driver=gpu.amd.com`), and runs a short-lived
privileged DaemonSet in the release namespace that removes, on every node:

- `/dev/kfd` and the nodes in `/dev/dri` that the mock made. A node that the
  kernel registered under its own name is a real device and stays.
- The state directory `/var/lib/fake-gpu` (`sys`, `dev`, `smi`, `health`,
  `cdi`, `hip`, `driver`), emptied; the directory itself may stay.
- `amd.json` in `/etc/cdi` and `/var/run/cdi`, and the DRA driver's
  `k8s.gpu.amd.com-*.yaml` in `/var/run/cdi`.
- With the DRA driver, `/var/lib/kubelet/plugins/gpu.amd.com` (its socket and
  `checkpoint.json`) and `gpu.amd.com-reg.sock` in `/var/lib/kubelet/plugins_registry`.
- With the device plugin, the socket `amd.com_gpu` in
  `/var/lib/kubelet/device-plugins`. The hook also waits for the device plugin's
  pods, which may run in another namespace.

The hook needs the release namespace to allow a privileged pod, as the agent
does, RBAC to delete ResourceSlices, and a way to pull `registry.k8s.io/kubectl`. `helm uninstall --no-hooks` or
`--set cleanup.enabled=false` at install skips it; a hook that fails leaves its
Job and the DaemonSet `fake-gpu-cleanup-nodes` behind to look at.

Without the hook, delete the same by hand on every node, and the slices once:

```bash
kubectl delete resourceslices --field-selector spec.driver=gpu.amd.com
# on each node, as root; skip any node that belongs to a real device
rm -f /dev/kfd /dev/dri/card[1-9] /dev/dri/renderD129 /dev/dri/renderD13[0-5]
rm -f /etc/cdi/amd.json /var/run/cdi/amd.json /var/run/cdi/k8s.gpu.amd.com-*.yaml
rm -rf /var/lib/fake-gpu
rm -rf /var/lib/kubelet/plugins/gpu.amd.com
rm -f /var/lib/kubelet/plugins_registry/gpu.amd.com-reg.sock /var/lib/kubelet/device-plugins/amd.com_gpu
```

Check `ls -l /dev/dri` first: the numbers above are those of the MI300X
profile, and `card0` and `renderD128` are what a real adapter uses.

What the hook cannot remove: after the device plugin, the node keeps the capacity
`amd.com/gpu` with an allocatable count of 0. The kubelet remembers the plugin in
`kubelet_internal_checkpoint` and writes the capacity back into the node's status
after every patch, even after a restart. The hook does not stop the kubelet, so
that stays to you. On a node that stays, as root:

```bash
systemctl stop kubelet
rm /var/lib/kubelet/device-plugins/kubelet_internal_checkpoint
systemctl start kubelet
kubectl patch node NODE --subresource=status --type=merge \
    -p '{"status":{"capacity":{"amd.com/gpu":null},"allocatable":{"amd.com/gpu":null}}}'
```

## Users in the images

The agent and driver images run as root on purpose. The agent makes device
nodes with `mknod` and writes state under `/var/lib/fake-gpu`, which needs
root and a privileged pod. The images carry a `HEALTHCHECK` on `/healthz` for
plain `docker run`; in Kubernetes only the probes of the chart count.
