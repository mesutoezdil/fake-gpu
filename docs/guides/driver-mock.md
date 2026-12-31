# CUSE and libdrm

By default the device nodes have the right names and numbers and nothing behind
them. That is enough for schedulers and allocators; `open()` fails. Some
programs, HAMi for one, open the render node and ask libdrm how much memory the
card has. For them there is a second image whose nodes can be opened.

| | Default nodes | CUSE nodes |
| --- | --- | --- |
| `open("/dev/dri/renderD128")` | fails | works |
| `open("/dev/kfd")` | fails | works |
| `read`, `write` | | `EOPNOTSUPP` |
| `ioctl` | | `ENOTTY` |
| libdrm: name, IDs, compute units, VRAM size and usage | | answered by a replacement `libdrm_amdgpu.so.1` |
| Other libdrm queries | | `EOPNOTSUPP` |

Command submission, buffers and everything ROCm needs from KFD do not work with
either.

## Requirements

The node needs Linux with the `cuse` module and must not run the real amdgpu
driver:

```bash
sudo modprobe cuse
ls -l /dev/cuse
```

Docker Desktop and OrbStack are no replacement for a Linux machine here. On
OrbStack the nodes are created but every `open()` ends with "Operation not
permitted", in the kind node as well as in a plain privileged container.

## Install

This continues the [installation](install.md#images). Build and load the second
image, then switch:

```bash
CONTAINER_RUNTIME=docker scripts/build-images.sh driver
source scripts/release.env
kind load docker-image --name fake-gpu "$DRIVER_IMAGE"

helm upgrade fake-gpu charts/fake-gpu -n amd-mock --reuse-values \
    --set driverMock.enabled=true \
    --set image.repository="${DRIVER_IMAGE%:*}" --wait
```

With `driverMock.enabled` alone the agent does not start: the default image lacks
the helper programs.

Programs find the replacement for libdrm on their own if the [NRI
plugin](hip.md#in-a-pod) is on. Otherwise mount `/var/lib/fake-gpu` and set
`LD_LIBRARY_PATH` to its `driver/usr/lib64`.

## Behaviour

- The kernel picks the major number of the devices when the agent starts. It is
  in `/var/lib/fake-gpu/device-major`. The usual numbers, 226 for DRM and 234 for
  KFD, are not used, so a rule that allows only those does not match.
- Every device has a helper process. If one dies, the agent exits and its
  container restarts with a new set.
- On a crashed card or one with an ECC error, libdrm fails to initialize with
  `ENODEV`. The other cards are not affected.
- A DRM node of the host that has the number of a mock card is covered while the
  agent runs, not deleted.

## Go back

Two mounts of the agent pod can stay on the node after it stops, on
`/dev/termination-log` and `/dev/shm`. As long as they are there, pods that mount
the node's `/dev` fail with an error about `/dev/termination-log`, the new agent
among them. Remove them after switching `driverMock` off:

```bash
docker exec fake-gpu-control-plane umount /dev/termination-log /dev/shm
kubectl -n amd-mock delete pod --all
```

Deleting the kind cluster has the same effect.

## Check it

`test/e2e/driver/native.py` opens every device of every profile from an
unprivileged container and needs no cluster:

```bash
source scripts/release.env
CONTAINER_RUNTIME=docker DRIVER_IMAGE="$DRIVER_IMAGE" \
    python3 -u test/e2e/driver/native.py
```

`BACKEND=cuse scripts/ci/cluster.sh allocation` opens them from pods that were
given a card.
