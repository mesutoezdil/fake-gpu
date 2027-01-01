# Troubleshooting

Start with the state of the pods and the log of the agent:

```bash
kubectl -n fake-gpu get pods -o wide
kubectl -n fake-gpu logs ds/fake-gpu -c node-agent
kubectl -n fake-gpu exec ds/fake-gpu -c node-agent -- fakegpuctl list
```

If the last command lists the cards, the mock works, and the problem is in the
allocator, the exporter or the pod.

## Install

### Pods are in `ImagePullBackOff`

The images are not public, so the node has to have them already.
Compare what the pod wants with what is there:

```bash
kubectl -n fake-gpu get pods -o jsonpath='{..image}'
docker exec fake-gpu-control-plane crictl images | grep -E 'fake|amd'
```

Load what is missing with `kind load docker-image`. If that command ends with
`content digest ... not found`, one image in the list was pulled for several
platforms and none was loaded. Load the images you built without it.

### Helm refuses the values

| Message | What to do |
| --- | --- |
| `disable one` | DRA and the device plugin are both on. Set `dra.enabled=false` or `devicePlugin.enabled=false` |
| `install it once per cluster` | There is a release already. Upgrade or uninstall that one |
| `additional properties ... not allowed` | A key is misspelt or in the wrong place |
| Message about `dra.mockSysPath` or `nodeSelector` | Two settings must agree, see [Settings](guides/install.md#settings) |

### The agent crash-loops with `belongs to a real device`

```bash
kubectl -n fake-gpu logs ds/fake-gpu -c node-agent
```

`/dev/dri/renderD128 belongs to a real device` (the message ends with a hint for
`keepRealNodes=true`) means that the node has a GPU or
display adapter whose device nodes the mock needs too. kind on Docker Desktop
or OrbStack is the common case, and any Linux host with a display adapter.
Install, or upgrade, with `--set keepRealNodes=true` so that the agent keeps
that node and goes on, as long as no pod asks for the real device. See
[install](guides/install.md#kind-on-a-machine-with-a-display-adapter).

### kind fails before any pod starts

Kubernetes 1.37 needs kind v0.33 or newer. A port that is taken shows as `port is
already allocated`: change `hostPort` in `deploy/kind-node/kind-config.yaml` and
create the cluster again.

## Scheduling

### A pod with a claim stays `Pending`

Look at `kubectl describe pod` and `kubectl get resourceclaims`. The usual reasons
are that other claims hold the cards, among them claims without a pod that you
have to delete yourself, or that no card satisfies the selector. Compare it with
the attributes in `kubectl get resourceslices -o yaml`.

### No ResourceSlice

The API needs Kubernetes 1.34 for `resource.k8s.io/v1`. After an installation the
slice appears within a minute. If it does not:

```bash
kubectl -n fake-gpu logs ds/fake-gpu-dra-kubeletplugin
```

### `amd.com/gpu` is missing or too low

Missing means that the device plugin is off, which is the default, or not
running; it is in `kube-system`. Too low means that a card is
[unhealthy](guides/device-plugin.md#health). `fakegpuctl list` shows which, and
`fakegpuctl recover -gpu N` brings it back within a minute.

### A pod hangs in `ContainerCreating` with `FailedPrepareDynamicResources`

The claim was given a crashed card. Recover it, or see
[DRA](guides/dra.md#a-broken-card-stays-on-offer).

### The number of cards did not change after a switch in the console

The console switches the agent, its CDI spec and `amd-smi`, not the allocators. Use
[`helm upgrade`](guides/install.md#change-the-cards) to have the allocator follow.

## In the pod

### `open /dev/kfd` or `/dev/dri/renderD128` fails

There is no driver behind the default nodes. [CUSE nodes](guides/driver-mock.md)
can be opened. ROCm still does not run on them.

### `libfakehip.so: cannot open shared object file`

The library is in a pod only with [`nri.enabled=true`](guides/hip.md#in-a-pod),
and only if the pod started after that and has a GPU. Alpine images cannot load
it.

### `AMD_VISIBLE_DEVICES` has no effect

That variable belongs to AMD's container runtime, which cannot read the mock
cards on a kind node. Ask for the card through the device plugin or DRA.

## Telemetry

### Grafana shows no data

The exporter needs up to a minute after a start, longer on arm64 where it is
emulated. Then check that it sees cards:

```bash
kubectl -n fake-gpu port-forward svc/fake-gpu-metrics-exporter 5000:5000
curl -s localhost:5000/metrics | grep amd_gpu_health
```

If this lists the cards, look at the targets of Prometheus on
`localhost:9090/targets` after a port-forward to `svc/fake-gpu-prometheus`.

### A fault does not appear in the exporter

Retired pages and xGMI have no metric in AMD's exporter v1.5.2. The table in
[Faults](guides/faults.md#what-each-fault-changes) names the metric for each
fault.

### `rocm-smi` or `amd-smi` prints N/A

The mock has no value for it, for example fan speed and voltage.
`amd-smi partition -a` lists every compute profile the hardware supports (SPX, DPX,
TPX, QPX, CPX, where the XCC count allows) with the partitions, memory modes and XCCs of each, from the XCC
count in the state, laid out as amd-smi does: the GPU on its first row, `*` on
the current mode, and a partition ID on that row only. It is not the list of
modes you can switch to now, which is `available_compute_partition` in sysfs. Cards with one XCC, such
as MI210 and MI250X, print N/A. A crashed card named with `--gpu` answers
`Can not find a device: GPU 'N'` with code -3, and stays in `amd-smi list`.

## CUSE

### The agent does not start with `driverMock.enabled=true`

It needs the image `fake-gpu-driver` and the module `cuse` on the host. See
[Install](guides/driver-mock.md#install).
