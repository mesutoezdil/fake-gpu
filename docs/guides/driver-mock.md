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
| libdrm: name, IDs, compute units, VRAM size and usage | | answered by a replacement `libdrm_amdgpu.so.1`, for the whole card on every partition node, as the real driver does: the VRAM in use is the sum over all partitions of the card, while AMD SMI, KFD and sysfs keep the numbers of each partition |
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

### OrbStack and Docker Desktop

OrbStack cannot run this backend. The nodes are created but every `open()` ends
with "Operation not permitted", in the kind node as well as in a plain
privileged container. CUSE itself works there (`/dev/cuse` opens, the helper
registers its device, `/sys/class/cuse/NAME/dev` shows the number). The kernel
refuses the `open()` before the helper sees a request, because the device
cgroup of the OrbStack VM allows a fixed list of device numbers and the number
the kernel picks for a CUSE device is never on it. A cgroup rule of a container
cannot widen what a parent cgroup denies, so `--privileged` and
`--device-cgroup-rule='c *:* rwm'` change nothing.

Measured on OrbStack with kernel 7.3.7-orbstack. The helper gets major 242, the
node is made by hand because the container `/dev` is a tmpfs, and `cat` fails:

```bash
source scripts/release.env
docker run --rm --privileged --entrypoint bash "$DRIVER_IMAGE" -c '
mock-device foo 0 0 & sleep 1
mknod /dev/foo c "$(grep " foo" /proc/devices | cut -d" " -f1)" 0
cat /dev/foo'
# cat: /dev/foo: Operation not permitted
```

`strace -e trace=openat cat /dev/foo` gives `openat(AT_FDCWD, "/dev/foo",
O_RDONLY) = -1 EPERM`, and `strace -f` on the helper shows it blocked in its
`read` on `/dev/cuse` with no `FUSE_OPEN` ever delivered. The same helper with
a number that is on the list opens, and the neighbouring minor does not:

```bash
docker run --rm --privileged --entrypoint bash "$DRIVER_IMAGE" -c '
mock-device foo 108 0 & sleep 1
mknod /dev/foo c 108 0
mknod /dev/bar c 108 1
exec 3</dev/foo && echo "108:0 opened"
exec 3</dev/bar'
# 108:0 opened
# bash: line 6: /dev/bar: Operation not permitted
```

The list is a BPF program of type `cgroup_device` that OrbStack attaches above
the containers. `bpftool` in a container with `--cgroupns=host` shows it at a
cgroup that is not the container's own:

```bash
docker run --rm --privileged --cgroupns=host --entrypoint bash "$DRIVER_IMAGE" -c '
apt-get update -qq >/dev/null && apt-get install -y -qq bpftool >/dev/null
cat /proc/self/cgroup; bpftool link list | grep -B1 cgroup_device'
```

Its allowed character devices are the usual container ones (1:3, 1:5, 5:0 and
the like), `/dev/cuse` and `/dev/fuse`, 136:\*, 180:\*, 189:\*, 250:\*, the
sound, binder and Bluetooth console numbers, and the two real DRM nodes 226:0
and 226:128. The only free number on it is 108:0. A card, a render node and `/dev/kfd` for
even one GPU need three, and 226:0 and 226:128 belong to the real DRM driver of
the VM. So there is nothing in the chart or the agent to change. Docker Desktop
was not tested.

What works on OrbStack and Docker Desktop is the default mock, without
`driverMock.enabled`: the device nodes have the right names and numbers and
cannot be opened, which is enough for schedulers and allocators, and it runs in
kind there (see [installation](install.md)). For opening `/dev/dri/renderD128`
and libdrm use a Linux machine or a Linux VM where the device cgroup allows the
number the kernel picks.

## Install

This continues the [installation](install.md#images). Build and load the second
image, then switch:

```bash
CONTAINER_RUNTIME=docker scripts/build-images.sh driver
source scripts/release.env
kind load docker-image --name fake-gpu "$DRIVER_IMAGE"

helm upgrade fake-gpu charts/fake-gpu -n fake-gpu --reuse-values \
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
