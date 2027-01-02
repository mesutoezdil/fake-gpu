# Device plugin

AMD's Kubernetes device plugin 1.31.0.12 counts the mock cards and registers
them with kubelet as `amd.com/gpu`. Pods ask for them in `resources.limits`,
which works on any cluster the chart supports.

## Switch it on

The chart runs one allocator, so the DRA driver goes off. On a new cluster with
the images from the [install guide](install.md):

```bash
helm install fake-gpu charts/fake-gpu -n fake-gpu --create-namespace \
    --set dra.enabled=false --set devicePlugin.enabled=true
```

With `helm upgrade --reuse-values` and the same two settings an existing
installation changes over. Delete the pods that hold a claim first.

```bash
kubectl get nodes -o custom-columns='NODE:.metadata.name,GPUS:.status.allocatable.amd\.com/gpu'
```

```text
NODE                     GPUS
fake-gpu-control-plane   8
```

The plugin runs in `kube-system` as the DaemonSet `fake-gpu-device-plugin`.
That is the default of `devicePlugin.namespace`: the plugin is a node-level
component that works in the kubelet's plugin directory, and clusters often
allow such pods only there. Set the value to use another namespace.

## Ask for a GPU

```yaml
apiVersion: v1
kind: Pod
metadata:
  name: one-gpu
spec:
  containers:
    - name: main
      image: public.ecr.aws/docker/library/busybox:1.36
      command: [sh, -c, "ls /dev/kfd /dev/dri && exec sleep infinity"]
      resources:
        limits:
          amd.com/gpu: 1
```

```text
$ kubectl logs one-gpu
/dev/kfd

/dev/dri:
card0
renderD128
```

With `keepRealNodes=true`, a pod given the first card gets the host's real
`card0` and `renderD128`.

A pod that asks for more cards than are free stays `Pending`. `amd.com/gpu` says
nothing about the model; label the nodes, or use [DRA](dra.md), when a pod must
have a certain card. Profiles with [DPX](partition-allocation.md) count every half
of an MI300X as one GPU.

`amd-smi` and `rocm-smi` inside a workload pod work only when the NRI plugin is
enabled (`--set nri.enabled=true`). It mounts them at
`/opt/fake-gpu/driver/usr/bin` and puts that directory at the end of `PATH`, so
any image will do, even busybox. [amd-smi.yaml](../../deploy/workloads/amd-smi.yaml)
is a pod that runs it. Without NRI the pod gets the device nodes but neither the
tools nor the mock state; an `amd-smi` copied into it reports
`Unable to detect any GPU devices, check amdgpu version and module status (sudo
modprobe amdgpu) Error code: -1`. The tools show only the cards whose render
nodes the pod has, and keep the numbers the cards have on the node. See
[HIP programs](hip.md#in-a-pod).

Changing `gpu.profile` while GPU pods run leaves them on the old cards. Delete
them first, then upgrade.

## Health

The plugin asks AMD's metrics exporter how the cards are, and an unhealthy card
leaves `allocatable` while `capacity` keeps it. A crash or an uncorrectable ECC
error makes a card unhealthy. Overheating, throttling, retired pages and a lost
xGMI link do not; AMD's exporter does not judge those.

```bash
kubectl -n fake-gpu exec ds/fake-gpu -c node-agent -- fakegpuctl ecc-error -gpu 0
kubectl get nodes -w -o custom-columns='GPUS:.status.allocatable.amd\.com/gpu'
kubectl -n fake-gpu exec ds/fake-gpu -c node-agent -- fakegpuctl recover -gpu 0
```

The count drops to 7 and comes back after `recover`. The exporter checks every
30 seconds, so allow a minute each way. Pods that already hold the card keep
running, as they would on a real node.

With `metricsExporter.enabled=false` nobody reports health, and the plugin
notices a changed card only after a restart:

```bash
kubectl -n kube-system rollout restart ds/fake-gpu-device-plugin
```

## Tests

`test/e2e/profile/scheduling.py` checks the count, exhaustion, release and
rediscovery after a crash. `PROFILE=mi250x scripts/ci/cluster.sh profile` runs
it on a cluster of its own.
