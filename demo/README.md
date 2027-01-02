# Demos

Each demo is one command. It prints the `kubectl` and `helm` commands of its
steps with their output, waits for the result it promises and exits non-zero if
that does not come. All of them work with either allocator, share the namespace
`fake-gpu-demo` and leave their last state there.

## Set up

You need Docker, kind v0.33 or newer, kubectl, Helm, Go and Python 3. From the
repository root:

```bash
demo/setup.sh                              # AMD's DRA driver
demo/setup.sh --allocator device-plugin    # or AMD's device plugin
```

This builds three images from the checkout, creates the kind cluster `fake-gpu`
and installs the chart. The first build downloads AMD's 1.3 GB exporter image.
On an existing cluster, `--skip-cluster --allocator ...` changes the allocator.
If the kind node has a real `/dev/dri`, as on OrbStack and Docker Desktop, the
script installs with `keepRealNodes=true`, because the agent refuses to start
beside a real device otherwise.
The console is then on [localhost:8080](http://localhost:8080) and Grafana on
[localhost:3000](http://localhost:3000), user `admin`, password `fake-gpu`.
[config.yaml](config.yaml) holds the ports; pass a copy with `--config`. When a
port is taken, as by the first cluster when you start a second, the script takes
the next free one and prints it. `CONSOLE_PORT` and `GRAFANA_PORT` set them
yourself.

A cluster under another name is `CLUSTER_NAME=other demo/setup.sh`, and its
kubectl context is `kind-other`. `demo/run.py` uses that context when
`CLUSTER_NAME` is set for it too, and otherwise the current kubectl context;
`--context` overrides both.

`FAKE_GPU_CHART=oci://ghcr.io/mesutoezdil/fake-gpu demo/setup.sh` installs the
published release instead of building. It installs the version in
`scripts/release.env`, so that release must be published. If the registry refuses, log in to `ghcr.io` with docker and helm, and set
`KIND_NODE_REGISTRY_AUTH=1`.

## Allocation

```bash
python3 demo/run.py allocate
```

A pod takes four GPUs and lists the four it can see. A second pod wants all
eight and stays Pending with the scheduler's own reason:

```text
Pending: 0/1 nodes are available: 1 cannot allocate all claims. preemption: 0/1 nodes are available: 1 Preemption is not helpful for scheduling.
```

The first pod is deleted, its GPUs come back and the second one starts with
eight. The manifests are
[several-gpus-dra.yaml](../deploy/workloads/several-gpus-dra.yaml) and
[several-gpus-device-plugin.yaml](../deploy/workloads/several-gpus-device-plugin.yaml).
[dra-claim.yaml](../deploy/workloads/dra-claim.yaml) is the smallest DRA pod,
with a second claim template that selects a GPU by model.

## A service that uses a GPU

```bash
python3 demo/run.py service --replicas 2
```

[The service](../deploy/workloads/gpu-service/base/app.py) holds 48 GiB of its
GPU's memory through the mock's HIP library and keeps the GPU busy while it
answers a request. It loads no model and computes nothing. The demo sends one
request and reads what AMD's exporter says about the pods meanwhile:

```text
amd_gpu_gfx_activity{gpu_id="0", pod="gpu-service-67c646c6b-j95m6"} 3
amd_gpu_gfx_activity{gpu_id="1", pod="gpu-service-67c646c6b-7s69w"} 91
amd_gpu_used_vram{gpu_id="0", pod="gpu-service-67c646c6b-j95m6"} 49452
amd_gpu_used_vram{gpu_id="1", pod="gpu-service-67c646c6b-7s69w"} 49152
```

The same numbers move in Grafana, on the dashboard for AMD's exporter.

## Faults

```bash
python3 demo/run.py fault                  # an uncorrectable ECC error on GPU 0
python3 demo/run.py fault crash --gpu 3
```

The demo breaks a GPU, waits until Prometheus and the scheduler know, then
recovers it and waits again. [Faults](faults/README.md) has the six faults, the
metric each one moves and which of them cost the cluster a GPU.

## Partitions

```bash
python3 demo/run.py partitions
```

This upgrades the release to `gpu.partition=DPX`. Every MI300X becomes two 96
GiB devices, and with DRA one pod gets both halves of a card, one for each of
its containers:

```text
left   gpu-11-139   0000:a7:00.0
right  gpu-10-138   0000:a7:00.0
```

With the device plugin the demo ends at 16 allocatable GPUs, since
`amd.com/gpu` cannot ask for two halves of one card.

The partition modes in the console are something else. They redraw the fleet,
also as QPX and CPX, without changing what Kubernetes can allocate:

```bash
curl -X POST 'localhost:8080/api/partitions/set?mode=CPX'    # 64 entries, 8 GPUs to allocate
curl -X POST 'localhost:8080/api/partitions/set?mode=SPX'
```

## Another GPU model

```bash
python3 demo/run.py profile mi355x
python3 demo/run.py profile mi300x         # back, also from DPX
```

This too is a `helm upgrade`. The allocator offers the new cards when it
returns: eight of 288 GiB for an MI355X, sixteen devices for `mi250x`. The
[profile reference](../docs/reference/profiles.md) describes the models.

## Elsewhere

[Spur](spur/README.md) queues batch jobs on a cluster of its own.
[openshift-local/run.sh](openshift-local/run.sh) installs the mock on OpenShift
Local and has the service above admitted under `restricted-v2`; the
[guide](../docs/guides/openshift-local.md) covers that cluster.

## Clean up

```bash
python3 demo/run.py cleanup     # the demo namespace, and every fault
demo/setup.sh --teardown        # the cluster
```
