# Partitions of one card

`gpu.partition=DPX` starts every MI300X as two devices, and Kubernetes schedules
them separately. Two containers can then each hold one half of the same card.
Only the `mi300x` profile has this mode: with another profile, such as `mi250x`,
the chart fails with `gpu.partition=DPX needs gpu.profile=mi300x`.

## Start in DPX

```bash
helm upgrade fake-gpu charts/fake-gpu -n fake-gpu --reuse-values \
    --set gpu.partition=DPX --wait
kubectl get resourceslices -o jsonpath='{range .items[*].spec.devices[*]}{.name}{"\t"}{.attributes.partitionProfile.string}{"\t"}{.capacity.memory.value}{"\t"}{.attributes.resource\.kubernetes\.io/pciBusID.string}{"\n"}{end}'
```

Eight cards become sixteen devices, `gpu-0-128` to `gpu-15-143`. Each half has
96 GiB, 152 compute units and the memory mode NPS2. Both halves of a card have
the same PCI address and unique ID. The first half looks like a normal card in
sysfs. The second is a platform device named `amdgpu_xcp_N` with nothing but its
DRM nodes, which is how the amdgpu driver presents it.

The device plugin can schedule the halves too: it reports 16 `amd.com/gpu`. It
cannot promise that two of them share a card; a DRA constraint can.

## Two containers on one card

```yaml
apiVersion: resource.k8s.io/v1
kind: ResourceClaim
metadata:
  name: one-card
spec:
  devices:
    requests:
      - name: left
        exactly:
          deviceClassName: gpu.amd.com
      - name: right
        exactly:
          deviceClassName: gpu.amd.com
    constraints:
      - requests: [left, right]
        matchAttribute: resource.kubernetes.io/pciBusID
---
apiVersion: v1
kind: Pod
metadata:
  name: one-card
spec:
  resourceClaims:
    - name: card
      resourceClaimName: one-card
  containers:
    - name: left
      image: public.ecr.aws/docker/library/busybox:1.36
      command: [sh, -c, "ls /dev/dri && exec sleep infinity"]
      resources:
        claims:
          - {name: card, request: left}
    - name: right
      image: public.ecr.aws/docker/library/busybox:1.36
      command: [sh, -c, "ls /dev/dri && exec sleep infinity"]
      resources:
        claims:
          - {name: card, request: right}
```

`kubectl logs one-card -c left` and `-c right` show different render nodes, and
the claim's status names two devices with one PCI address. The
[demo](../../demo/README.md#partitions) runs the same thing with a
check at the end.

<a id="responsibilities-of-each-layer"></a>

## Who does what

The agent renders sixteen devices because the profile says DPX. AMD's driver
finds them in sysfs and publishes them. The Kubernetes scheduler picks two that
satisfy the constraint, and the container runtime gives each container the nodes
of its own request. Nothing below that exists: no memory or compute limit
separates the halves.

## What amd-smi shows

`amd-smi partition -a` in the agent lists the profiles the card supports. It
prints the GPU on its first row and a `*` on the current mode, and the partition
ID only on that row. Each profile has its partition count, memory modes and XCCs
per partition:

```bash
fgpu amd-smi partition -a
```

It is not the list of modes you can switch to. Cards with one XCC, such as MI210
and MI250X, print N/A. See [Troubleshooting](../troubleshooting.md#rocm-smi-or-amd-smi-prints-na).

## Limits

- The mode is fixed when the agent starts. The API refuses to change it with
  status 409.
- The selector "Split into" of the console, available on whole cards, changes what
  the console, the API, the CDI spec, the nodes in `/dev` and `amd-smi` list.
  Sysfs and the allocators keep the whole cards.
- AMD SMI counts ECC errors per card, on its first half. An error injected into
  the second half shows up as an unhealthy first half in the exporter.

`scripts/ci/cluster.sh partition` runs the allocation tests on a cluster of its
own.
