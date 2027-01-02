# HIP programs

fake-gpu cannot execute GPU code. It offers two substitutes: a library with the
device and memory functions of HIP, for testing how a program picks cards and
handles memory, and a way to show load on a card while a kernel runs on the CPU.

## Devices and memory

`libfakehip.so` enumerates the cards and allocates "device" memory from the host.
Pages are not reserved, so a 64 GiB allocation costs nothing until it is
written. The limit is the card's VRAM. What a process holds appears as used VRAM
in `amd-smi`, sysfs and Grafana until it frees it or exits.

### What the library has

The library has the device and memory half of the HIP runtime:
`hipGetDeviceCount`, `hipGetDeviceProperties`, `hipSetDevice`, `hipMalloc`,
`hipFree`, `hipMemcpy`, `hipMemset`, `hipMemGetInfo` and their neighbours, with
the error codes HIP 6.4 returns. A program that only allocates and copies builds
against `fakehip.h` and runs here:

```c
#include <fakehip.h>

void *weights;
if (hipMalloc(&weights, (size_t)64 << 30) == hipErrorOutOfMemory)
    /* your out-of-memory path, testable without a GPU */;
```

### Allocation calls

| Call | Behaviour |
| --- | --- |
| `hipMalloc`, `hipMallocPitch` | Count against the card and fail with `hipErrorOutOfMemory` above its free VRAM. The pitch is the width rounded up to 256 bytes. |
| `hipMallocAsync`, `hipMallocFromPoolAsync` | Same as `hipMalloc`. The stream is ignored and the allocation is complete when the call returns; every pool draws on the card, and a null pool is refused. |
| `hipMallocManaged` | Succeeds above the VRAM of the card, as the real one spills to host memory. It counts against no card, so `hipMemGetInfo` and the used VRAM in `amd-smi` do not change. Flags are `hipMemAttachGlobal` and `hipMemAttachHost`. |
| `hipHostMalloc` | Host memory, counts against no card. |
| `hipFree`, `hipFreeAsync`, `hipHostFree` | Release any of the above. |

`hipMallocArray`, `hipMalloc3D`, `hipFreeArray` and
the other texture and array calls do not exist: they need the channel and array
types of HIP, and a program that uses them fails to link or load.

Programs that share a writable state directory share the card's VRAM. With a
read-only one, each program has the whole card and its usage shows nowhere. A forked child counts as a new program
and does not inherit its parent's allocations. On a crashed card every
allocation fails with `hipErrorOutOfMemory`.

`ROCR_VISIBLE_DEVICES` picks cards first, and `HIP_VISIBLE_DEVICES`, or
`CUDA_VISIBLE_DEVICES` when that is unset or empty, then narrows and reorders
what is left. Both take indices and `GPU-<unique id>`, and both stop at the first
invalid entry. They differ as in ROCm: an empty `ROCR_VISIBLE_DEVICES` hides
every card while an empty `HIP_VISIBLE_DEVICES` hides none, and a repeated card
ends the first list but is skipped in the second.

`hipGetDeviceProperties` fills in name, unique ID, VRAM, compute units, clocks,
PCI address, architecture, LDS size and wave size, plus the values HIP sets alike
for every AMD device. The other fields are zero, among them registers, work-group
limits, textures and caches. `gcnArchName` is the bare target, `gfx942`, without
the `sramecc` and `xnack` suffixes. Two cards are peers when the KFD topology
links them.

For source that includes `hip/hip_runtime.h`, put a file of that name on the
include path with the line `#include <fakehip.h>` in it. AMD's `device_query`
sample builds and runs that way.

There is no kernel launch. Programs have to be built against `fakehip.h`, or
call the library directly.

### Under the name of ROCm 7

Tools that look for `libamdhip64`, such as the memory hook of HAMi, and programs
linked to `libamdhip64.so.7` do not load `libfakehip.so`, which has its own
soname. The image therefore also has the same library under the soname
`libamdhip64.so.7`, in `/usr/lib64/fake-rocm7`. `make libamdhip64.so.7` in
`pkg/hipshim` builds it. It is in a directory of its own so that it never
shadows a real ROCm install; a program uses it when that directory is on
`LD_LIBRARY_PATH`:

```bash
LD_LIBRARY_PATH=/usr/lib64/fake-rocm7 ./program
```

It is the same code as `libfakehip.so`, so a program that needs a function the
library lacks, a kernel launch or a stream call for example, still fails to
start. `libfakehip.so` is unchanged.

## In a pod

`nri.enabled=true` mounts the library into every container that has a GPU, and
sets the variables that point to it. The container runtime must have NRI on;
containerd 2 has it by default, and so does kind.

```bash
helm upgrade fake-gpu charts/fake-gpu -n fake-gpu --reuse-values \
    --set nri.enabled=true --wait
```

This pod needs no compiler. It holds 32 GiB on the card, with the
[device plugin](device-plugin.md) as allocator; for DRA replace `limits` with a
[claim](dra.md#ask-for-more).

```yaml
apiVersion: v1
kind: Pod
metadata:
  name: hip
spec:
  containers:
    - name: main
      image: public.ecr.aws/docker/library/python:3.13-slim
      command: [python3, -u, -c]
      args:
        - |
          import ctypes, signal
          hip = ctypes.CDLL("libfakehip.so")
          count, block = ctypes.c_int(), ctypes.c_void_p()
          hip.hipGetDeviceCount(ctypes.byref(count))
          error = hip.hipMalloc(ctypes.byref(block), ctypes.c_size_t(32 << 30))
          print("devices", count.value, "hipMalloc", error)
          signal.pause()
      resources:
        limits:
          amd.com/gpu: 1
```

```text
$ kubectl logs hip
devices 1 hipMalloc 0
$ kubectl -n fake-gpu exec ds/fake-gpu -c node-agent -- amd-smi process
GPU: 0
    PROCESS_INFO:
        NAME: N/A
        PID: 1
        MEMORY_USAGE:
            GTT_MEM: N/A
            CPU_MEM: N/A
            VRAM_MEM: 32.0 GB
```

As with ROCm, the program sees only the cards whose render nodes are in the
container's `/dev/dri`, numbered from 0. Which card of the node that is shows in
`amd-smi process` on the agent.

`amd-smi` and `rocm-smi` are in the pod as well, whatever the image, and show the
same cards. They keep the node's numbers, so a pod that has only `renderD130`
lists GPU 2:

```bash
kubectl exec hip -- amd-smi list
```

The images must use glibc; Alpine images cannot load the library.

What the NRI plugin adds to a container:

- `/opt/fake-gpu` with the libraries, `amd-smi`, `rocm-smi` and the state of the
  cards, read-only except for its `hip` directory.
- `LD_LIBRARY_PATH`, `FAKE_GPU_STATE_DIR` and `FAKE_GPU=1`, and
  `/opt/fake-gpu/driver/usr/bin` at the end of `PATH`.

The annotation `fake-gpu.amd.com/inject: "false"` keeps a pod out of it.
`fake-gpu.amd.com/devices: "true"` does the opposite: a pod without an
allocation gets `/dev/kfd` and all render nodes. Pods in `kube-system` and in the
namespace of the release are left alone, and so are privileged containers: they
are allowed every device, which is not a GPU allocation.

## Without a cluster

The agent puts library and header below `/var/lib/fake-gpu/driver/usr`. A
container that mounts the `state` volume of the Docker mode can compile and run
against them. `test/container/hipshim/live.sh` does that, first with AMD's
`device_query` sample, then with a client that allocates memory and is killed.

## Real kernels on the CPU

AMD's HIP CPU Runtime compiles HIP kernels for the CPU.
[examples/hip-cpu](../../examples/hip-cpu/README.md) builds one, and `fakegpuctl
exec` reports load on a card for as long as it runs:

```text
$ test/container/hipcpu/run.sh
PASS: HIP kernel computed the right result on the CPU: saxpy ok: 16777216 elements, 400 rounds, y = 802
PASS: card 0 reported 92 % load while the kernel ran
PASS: card 0 went back to idle
```

The computation is real, the load is the number you asked for.
