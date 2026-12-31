# GPU profiles

A profile is one YAML file that describes one GPU model and the node it sits
in. The agent renders sysfs, the KFD topology and its API from it. The files
are in `profiles/`; the chart and the image ship the same ones, and
`gpu.profile` selects one by file name.

## Models

| Profile | PCI ID | Target | GPUs per node | CUs | VRAM | Power cap | xGMI, one link, one way |
|---|---|---|---|---|---|---|---|
| `mi210` | `1002:740f` | gfx90a | 8, in two hives of 4 | 104 | 64 GiB HBM2e | 300 W | 50 GB/s |
| `mi250x` | `1002:7408` | gfx90a | 16 dies on 8 modules | 110 per die | 64 GiB HBM2e per die | 250 W per die | 50 GB/s |
| `mi300a` | `1002:74a0` | gfx942 | 4 | 228 | 128 GiB HBM3 | 550 W | 64 GB/s |
| `mi300x` | `1002:74a1` | gfx942 | 8 | 304 | 192 GiB HBM3 | 750 W | 64 GB/s |
| `mi325x` | `1002:74a5` | gfx942 | 8 | 304 | 256 GiB HBM3E | 1000 W | 64 GB/s |
| `mi350x` | `1002:75a0` | gfx950 | 8 | 256 | 288 GiB HBM3E | 1000 W | 72 GB/s |
| `mi355x` | `1002:75a3` | gfx950 | 8 | 256 | 288 GiB HBM3E | 1400 W | 72 GB/s |

AMD's product pages quote link bandwidth for both directions together: 100,
128 and 144 GB/s. KFD reports one direction, and so do the profiles.

An MI250X module is two GPUs to the driver. The real driver reports the
module's 500 W on the first die and no power on the second. The mock gives
each die half, so the sum over a node is right but a single die is not.

## Where the numbers come from

- CUs, engine and memory clocks, VRAM, bus width, PCIe generation, link
  bandwidth and board power: AMD's product pages for
  [MI210](https://www.amd.com/en/products/accelerators/instinct/mi200/mi210.html),
  [MI250X](https://www.amd.com/en/products/accelerators/instinct/mi200/mi250x.html),
  [MI300A](https://www.amd.com/en/products/accelerators/instinct/mi300/mi300a.html),
  [MI300X](https://www.amd.com/en/products/accelerators/instinct/mi300/mi300x.html),
  [MI325X](https://www.amd.com/en/products/accelerators/instinct/mi300/mi325x.html),
  [MI350X](https://www.amd.com/en/products/accelerators/instinct/mi350/mi350x.html) and
  [MI355X](https://www.amd.com/en/products/accelerators/instinct/mi350/mi355x.html).
  The MI210 page lacks the 300 W, which is in its
  [brochure](https://www.amd.com/content/dam/amd/en/documents/instinct-business-docs/product-briefs/instinct-mi210-brochure.pdf).
  HBM3 and HBM3E pages quote the data rate; the driver's memory clock is a
  quarter of it.
- PCI IDs: [pci.ids](https://pci-ids.ucw.cz/read/PC/1002).
- LDS size: ROCm's
  [hardware specifications](https://rocm.docs.amd.com/en/latest/reference/gpu-arch-specs.html).
- `gfx_target_version` and the split of SDMA engines into PCIe and xGMI ones:
  [kfd_device.c](https://github.com/torvalds/linux/blob/master/drivers/gpu/drm/amd/amdkfd/kfd_device.c).
  The five engines of MI210 and MI250X:
  [amdgpu_discovery.c](https://github.com/torvalds/linux/blob/master/drivers/gpu/drm/amd/amdgpu/amdgpu_discovery.c).
- Arrays, waves per SIMD, CP queues, PCI addresses and NUMA nodes: the KFD
  dumps of an MI210 and an MI300X node in the
  [test data](https://github.com/ROCm/k8s-device-plugin/tree/master/testdata)
  of AMD's device plugin. The MI300X dump is of a card split into eight, so
  its per-XCC values are multiplied by eight here.
- Four arrays of nine CUs per XCD on MI350X and MI355X: the
  [CDNA 4 white paper](https://www.amd.com/content/dam/amd/en/documents/instinct-tech-docs/white-papers/amd-cdna-4-architecture-whitepaper.pdf).
- Driver and ROCm versions, and MI300A addresses, idle power, idle memory
  clock and temperature limits: the sample output in the
  [AMD SMI manual](https://rocm.docs.amd.com/projects/amdsmi/en/latest/how-to/using-AMD-SMI-CLI-tool.html).

## What is estimated

No public source or dump was found for these, so do not test against them:

- Idle power and temperatures, except on MI300A, and VRAM in use at idle.
- Lowest engine and memory clocks, except the MI300A memory clock.
- Temperature limits outside MI300A. MI300X and later copy its hotspot
  limits.
- GTT size, which on a real node is half of the host's memory. The profiles
  assume a 512 GiB host.
- The SDMA engine count of MI300A, MI350X and MI355X. They use the 16 that
  the MI300X dump adds up to.
- Waves per SIMD and CP queues outside MI210 and MI300X, and the MI250X
  array layout, which is taken from MI210 because the die is the same.
- The 72 GB/s of MI350X and MI355X. It is half of what the product pages say;
  firmware can report another link speed to the driver.
- PCI addresses and NUMA nodes of MI250X. MI325X, MI350X and MI355X reuse the
  MI300X addresses. Root complexes are made up for every model.
- Subsystem IDs, which repeat the device ID.

Unique IDs, UUIDs and hive IDs are invented. VRAM is the full nominal size; a
real driver reserves a little, so an MI300X shows 196592 MiB instead of 196608.

## File format

This is a complete file. `profiles/` has fuller ones.

```yaml
device_defaults:
  name: My GPU
  device_id: 0x74a1
  gfx_target_version: 90402
  architecture: cdna3
  compute: {num_xcc: 8, cu_count: 304, simd_per_cu: 4, wave_front_size: 64}
  memory: {vram_size_bytes: 206158430208}
  power: {max_power_cap_w: 750}
  clocks: {max_gfx_clk_mhz: 2100, max_mem_clk_mhz: 1300}
xgmi:
  hive_id: "42"
  bandwidth_per_link_gbps: 64
pcie_topology:
  root_complexes:
    - id: pci0000:00
      numa_node: 0
      devices: ["0000:05:00.0", "0000:27:00.0"]
```

Each address becomes one GPU, numbered in file order. Values that follow from
others can be left out:

| Left out | Becomes |
|---|---|
| `vendor_id`, `subsystem_vendor_id`, `subsystem_device_id` | `0x1002`, the vendor, the device |
| `simd_count`, `stream_processors` | CUs times SIMDs per CU, CUs times wavefront size |
| `vis_vram_size_bytes`, `default_power_cap_w` | all VRAM, the maximum cap |
| current clocks, current PCIe link | the lowest clock, the widest and fastest link |
| `partition` | SPX and NPS1 |
| `devices` | one entry per address under `pcie_topology` |
| `drm_render_minor`, `unique_id`, `uuid`, `xgmi_device_id` of a device | 128 plus the index, IDs made from the PCI device ID and the index |

UUIDs have the layout AMD SMI builds from the device ID and the unique ID. A
startup partition carries its number in the byte that is `ff` for a full GPU.

`xgmi.gpus_per_hive` splits the GPUs, in order, into hives of that size.

The agent refuses a file with an unknown or repeated key, no GPUs, no name,
VRAM or SIMDs, indexes that do not count up from 0, a repeated address, UUID,
unique ID or render minor, a malformed address or root complex, or an address
that is not under exactly one root complex. The error lists every problem in
the values at once. In the catalog directory a broken file is logged and left out.

`capture-profile` writes the same format from a real machine, with every value
spelled out. A captured `max_power_cap_w` of 0 is accepted, but the simulated
power and temperature stay flat until you set it.
