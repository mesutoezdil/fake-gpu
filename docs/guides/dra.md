# DRA

The chart installs AMD's DRA driver v1.0.1. The driver reads the mock sysfs,
publishes the cards of a node in a ResourceSlice, and hands a pod the device
nodes of the card its claim was given. You need a cluster from the
[quick start](../getting-started.md) or the [install guide](install.md), with
Kubernetes 1.34 or newer.

## See what is offered

```bash
kubectl get resourceslices
kubectl get resourceslices -o jsonpath='{.items[0].spec.devices[0]}' | python3 -m json.tool
```

Every card is one device. An MI300X looks like this:

```json
{
    "attributes": {
        "deviceID": {"string": "0x74a1"},
        "driverVersion": {"version": "6.19.4"},
        "numaNode": {"int": 0},
        "partitionProfile": {"string": "spx_nps1"},
        "productName": {"string": "AMD_Instinct_MI300X_OAM"},
        "resource.kubernetes.io/pciBusID": {"string": "0000:27:00.0"},
        "resource.kubernetes.io/pcieRoot": {"string": "pci0000:00"},
        "type": {"string": "amdgpu"}
    },
    "capacity": {
        "computeUnits": {"value": "304"},
        "memory": {"value": "192Gi"},
        "simdUnits": {"value": "1216"}
    },
    "name": "gpu-1-129"
}
```

The name holds the card and render numbers, so `gpu-1-129` is `card1` and
`renderD129`. With `keepRealNodes=true`, as on Docker Desktop and OrbStack, a pod given the
first card gets the real `card0` and `renderD128` of the host, so the numbers in
the examples here can differ.

## Ask for one GPU

[dra-claim.yaml](../../deploy/workloads/dra-claim.yaml) has a claim template for
any GPU, a second one that insists on an MI300X, and a pod that uses the first:

```bash
kubectl apply -f deploy/workloads/dra-claim.yaml
kubectl wait --for=condition=Ready pod/one-gpu --timeout=120s
kubectl logs one-gpu
kubectl get resourceclaims
kubectl delete -f deploy/workloads/dra-claim.yaml
```

The log lists `/dev/kfd`, one `card` node and one `renderD` node. The claim made
from the template belongs to the pod and disappears with it.

## Ask for more

A claim can count, compare capacities and tie devices together. This one takes
two cards with at least 128 GiB each below the same PCI root:

```yaml
apiVersion: resource.k8s.io/v1
kind: ResourceClaim
metadata:
  name: neighbours
spec:
  devices:
    requests:
      - name: gpus
        exactly:
          deviceClassName: gpu.amd.com
          count: 2
          selectors:
            - cel:
                expression: device.capacity["gpu.amd.com"].memory.compareTo(quantity("128Gi")) >= 0
    constraints:
      - matchAttribute: resource.kubernetes.io/pcieRoot
---
apiVersion: v1
kind: Pod
metadata:
  name: neighbours
spec:
  resourceClaims:
    - name: gpus
      resourceClaimName: neighbours
  containers:
    - name: main
      image: public.ecr.aws/docker/library/busybox:1.36
      command: [sh, -c, "ls /dev/dri && exec sleep infinity"]
      resources:
        claims:
          - name: gpus
```

```text
$ kubectl logs neighbours
card0
card1
renderD128
renderD129
```

With `keepRealNodes=true`, the pod that gets the first card lists the real
`card0` and `renderD128` of the host in place of the mock's.

A claim you create yourself outlives the pod. It goes back to `pending` when the
last pod that used it is gone, and the cards are free again.

For two containers on one card, see
[partitions of one card](partition-allocation.md).

## A broken card stays on offer

AMD's driver v1.0.1 looks at the cards once, when it starts. A crashed or faulty
card stays in the ResourceSlice and can still be claimed. A pod that gets a
crashed one hangs in `ContainerCreating` with the event
`FailedPrepareDynamicResources`, because the device nodes are gone. Restart the
driver to make it look again, and once more after `recover`:

```bash
kubectl -n fake-gpu rollout restart ds/fake-gpu-dra-kubeletplugin
```

The [device plugin](device-plugin.md#health) follows faults by itself.

## The admission webhook

The optional webhook (`webhook.enabled`) gets its certificate from cert-manager.
AMD's webhook binary reads the certificate once, when it starts, so a renewed
certificate is not served until the pod restarts. The chart makes up for that
in three ways:

- the certificate lasts five years and is renewed 30 days ahead
  (`webhook.certificate.duration` and `renewBefore`);
- the Deployment carries a checksum of the Certificate, so a `helm upgrade`
  that changes its settings restarts the pods;
- the Deployment is annotated for [stakater Reloader](https://github.com/stakater/Reloader),
  which restarts it when cert-manager renews the secret. Set
  `webhook.certificate.reloader` to `false` to drop the annotation.

Without Reloader, a renewal is not picked up until the pods restart for
another reason; run `kubectl rollout restart` on the webhook Deployment after
a renewal. The CA bundle of the webhook configuration is refreshed by
cert-manager without any restart.

## HAMi's driver

[HAMi's amd-dra-driver](https://github.com/Project-HAMi/amd-dra-driver) also
works on the fake cards, with GPU sharing on. Run the commands below from a
checkout of that repository, with this one's `deploy/dra/sys-remap.sh` on the
path you give. It needs the same change as AMD's driver, its `/sys` at `/var/lib/fake-gpu/sys`, and it asks its own copy of
`libamd_smi` for the uuid of a card, which finds no real card. Render HAMi's
chart through [sys-remap.sh](../../deploy/dra/sys-remap.sh) and set
`MOCK_SMI_AT` to the library's path in the driver's image, so that the mock
library the agent stages is mounted over it:

```bash
helm template amd-gpu-dra helm-charts-k8s --namespace amd-gpu-dra \
    | MOCK_SMI_AT=/usr/lib64/libamd_smi.so.27 deploy/dra/sys-remap.sh \
    | kubectl apply -f -
```

`MOCK_SYS` and `MOCK_SMI` move the two host paths if `mockRootDir` is not the
default. Without `MOCK_SMI_AT` only the `/sys` volume changes, and the cards
have no uuid. The `upstream-dra` suite runs HAMi's published image this way and
checks that every card has its own uuid.

The agent refuses to start on a node where a real device, of any vendor, owns
`/dev/kfd` or a render node the mock needs, so the driver never finds a real card
next to the fake ones; see [`keepRealNodes`](install.md#settings).

## The driver image

The chart's default is a small image around AMD's released driver binary. AMD's
own image is `docker.io/rocm/k8s-gpu-dra-driver:v1.0.1`. It exists for amd64
only, and the quick start uses it so that there is one image less to build.

The chart mounts `/var/lib/fake-gpu/sys` where the driver expects `/sys`. To
install AMD's chart yourself and keep the driver separate from this one, set
`dra.enabled=false` here and pass the rendered manifest through
[sys-remap.sh](../../deploy/dra/sys-remap.sh), which makes the same change. The
test [run.sh](../../test/e2e/dra/run.sh) shows the complete sequence.

## Tests

Claims, shared claims, exhaustion, release, driver restarts and constraints are
covered by the scripts in `test/e2e/dra`. This builds the images, creates a
cluster, runs them and removes the cluster:

```bash
scripts/ci/cluster.sh allocation
```

`scripts/ci/cluster.sh upstream-dra` installs the driver on its own instead, first
from this repository's chart with its image, then from AMD's chart and image.
[Testing](../contributing/testing.md) has the details.
