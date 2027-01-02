# WSL 2 and Hyper-V guests

On WSL 2 and on a Hyper-V GPU-PV guest, an AMD card does not look like a card on
a Linux host. It is one device, `/dev/dxg`, and the guest has no KFD, no DRM and
no PCI entries for it, and no `amdgpu` sysfs. HAMi's
[amd-device-plugin#342](https://github.com/Project-HAMi/amd-device-plugin/pull/342)
and [amd-dra-driver#100](https://github.com/Project-HAMi/amd-dra-driver/pull/100)
schedule such a card by asking a small helper that links AMD's
[librocdxg](https://github.com/ROCm/librocdxg) for the product name, the compute
units, the VRAM and the GFX version.

A profile with `mode: wsl` makes the node look like that guest. The chart ships
one, `rx6900xt`, described in [GPU profiles](../reference/profiles.md).

## What it gives you

With `gpu.profile=rx6900xt`, the node agent:

- makes `/dev/dxg` a character device (10:127) on the node and in the mock root,
  and no `/dev/kfd`, `/dev/dri/card*` or `renderD*`;
- renders a sysfs tree without `amdgpu`: no `class/kfd`, `class/drm`,
  `module/amdgpu` or `bus/pci`, only the host files that container runtimes mount
  over `/sys`;
- puts empty placeholders for `libdxcore.so`, `libd3d12.so` and `libd3d12core.so`
  under `usr/lib/wsl/lib` in the mock root, where a discovery step looks for
  them;
- writes a CDI spec whose devices, `all` and `0`, hold `/dev/dxg` and those three
  files, with no `ROCR_VISIBLE_DEVICES`;
- keeps no AMD SMI state and writes no telemetry files, because a guest has
  nothing to read them from.

The cluster has to run without the bundled allocators, as they hand out KFD and
render nodes: the chart refuses `gpu.profile=rx6900xt` unless `dra.enabled=false`
and `devicePlugin.enabled=false`.

```bash
helm upgrade --install fake-gpu charts/fake-gpu -n fake-gpu --create-namespace \
  --set gpu.profile=rx6900xt --set dra.enabled=false
```

Then install the allocator that reads `/dev/dxg` in its place. The device nodes
exist on the node and in `<mockRootDir>` (`/var/lib/fake-gpu` by default); the
DXCore placeholders exist only in the latter, so point the allocator's DXCore
host path there (`<mockRootDir>/usr/lib`) instead of the node's `/usr/lib`.

The profile needs the `nodes` device backend: the CUSE backend has no `/dev/dxg`,
and the agent refuses to start with both.

## What it does not give you

`librocdxg` is not simulated. The helper of both HAMi projects opens it through
the HSA thunk interface (`hsaKmtOpenKFD`, `hsaKmtGetNodeProperties`,
`hsaKmtGetNodeMemoryProperties` and the calls around them), and those calls
return large structs whose exact layout depends on the version of the library.
A stand-in built from the public header alone could look right and disagree with
the real one in a field the helper reads, so there is none. Without the real
library the helper fails: the placeholders cannot be loaded, and nothing else
answers for them.

What that leaves unverified:

- the device number 10:127 is a placeholder. `dxgkrnl` registers `/dev/dxg` as a
  misc device with a dynamic minor, so on a real guest it varies, and opening the
  mock node fails as it does for the mock `/dev/kfd`;
- the DXCore placeholders are empty files that only satisfy a check for their
  presence;
- HAMi's VRAM and compute-unit accounting from the helper's answers, and any
  HIP program on the card, are not exercised. HIP and the runtime need the real
  driver stack.

Numbers of the card that did not come from a public source are marked in
[the profile](../../profiles/rx6900xt.yaml) as unverified or as estimates.
