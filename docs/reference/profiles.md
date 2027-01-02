# GPU profiles

A profile is a YAML file that describes the cards of a node. The image and the
chart use the eight files in [profiles](../../profiles). `gpu.profile` selects one
by its file name; every node of an installation gets the same.

## The cards

| Profile | GPUs | VRAM each | Compute units | GFX target | Power cap | PCIe | xGMI |
| --- | --- | --- | --- | --- | --- | --- | --- |
| `mi210` | 8 | 64 GiB HBM2e | 104 | gfx90a | 300 W | Gen4 | 2 hives of 4 |
| `mi250x` | 16 | 64 GiB HBM2e | 110 | gfx90a | 250 W | Gen4 | 2 hives of 8 |
| `mi300a` | 4 | 128 GiB HBM3 | 228 | gfx942 | 550 W | Gen5 | 1 hive |
| `mi300x` | 8 | 192 GiB HBM3 | 304 | gfx942 | 750 W | Gen5 | 1 hive |
| `mi325x` | 8 | 256 GiB HBM3E | 304 | gfx942 | 1000 W | Gen5 | 1 hive |
| `mi350x` | 8 | 288 GiB HBM3E | 256 | gfx950 | 1000 W | Gen5 | 1 hive |
| `mi355x` | 8 | 288 GiB HBM3E | 256 | gfx950 | 1400 W | Gen5 | 1 hive |
| `rx6900xt` | 1 | 16 GiB GDDR6 | 80 | gfx1030 | 300 W | Gen4 | none |

`rx6900xt` is the only profile with `mode: wsl`: a card that a WSL 2 or Hyper-V
guest sees as `/dev/dxg`, with no KFD, DRM or `amdgpu` sysfs. It has exactly one
card and no xGMI hive, and the
[WSL guide](../guides/wsl.md) says what the node agent does for it and what it
does not.

An MI250X module has two dies, and the driver shows each as a GPU. Eight modules
are therefore 16 GPUs, each with half of the module's memory and compute units and a
power cap of 250 W, half of the module's 500 W. The real driver reports the
module's power on the first die only.

The 16 dies form two hives of eight, the dies of four modules each, as in the
node AMD draws in its
[MI250 architecture document](https://rocm.docs.amd.com/en/latest/conceptual/gpu-arch/mi250.html).
The two dies of a module share four xGMI links of 50 GB/s. Between modules, dies
0 and 4 and dies 2 and 6 have two links, and 0-6, 1-7, 2-4, 3-5, 1-3 and 5-7 have
one (numbers within the hive). Every pair in a hive is still an io_link and a
p2p_link, as in the real driver, with weight 15 per hop. Pairs without a link
between them are two hops apart and report no bandwidth.

All profiles report driver 6.19.4, ROCm 10.2.0 and AMD SMI 27.2.0.

## Where the numbers come from

- Memory, compute units, peak clocks, bus width and power limits: AMD's product
  pages for the
  [MI210](https://www.amd.com/en/products/accelerators/instinct/mi200/mi210.html),
  [MI250X](https://www.amd.com/en/products/accelerators/instinct/mi200/mi250x.html),
  [MI300A](https://www.amd.com/en/products/accelerators/instinct/mi300/mi300a.html),
  [MI300X](https://www.amd.com/en/products/accelerators/instinct/mi300/mi300x.html),
  [MI325X](https://www.amd.com/en/products/accelerators/instinct/mi300/mi325x.html),
  [MI350X](https://www.amd.com/en/products/accelerators/instinct/mi350/mi350x.html)
  and
  [MI355X](https://www.amd.com/en/products/accelerators/instinct/mi350/mi355x.html).
  The memory clocks in the files are a quarter of the effective rates given there
  for HBM3 and HBM3E.
- GFX targets, compute dies, LDS size: AMD's
  [table of architecture specifications](https://rocm.docs.amd.com/en/latest/reference/gpu-arch-specs.html).
- PCI device IDs: the [PCI ID list](https://pci-ids.ucw.cz/read/PC/1002).
- SDMA engines and queues: the amdgpu driver, in
  [kfd_device.c](https://github.com/torvalds/linux/blob/master/drivers/gpu/drm/amd/amdkfd/kfd_device.c)
  and
  [amdgpu_discovery.c](https://github.com/torvalds/linux/blob/master/drivers/gpu/drm/amd/amdgpu/amdgpu_discovery.c).
- Memory bus width: 1024 bits per HBM stack, so 4096 for the four stacks of the
  MI210 and MI250X (per die) and 8192 for the eight of the others.
- L2 cache size (`l2_cache_size_kb`), as HIP reports it: 8 MiB for gfx90a, 4 MiB
  for gfx942 and gfx950. AMD's CDNA 2, 3 and 4 architecture white papers give them.
- GPU counter frequency (`gpu_counter_freq_khz`): amdgpu answers libdrm with
  `amdgpu_asic_get_xclk() * 10`, and
  [soc15_get_xclk](https://github.com/torvalds/linux/blob/master/drivers/gpu/drm/amd/amdgpu/soc15.c)
  returns a fixed 10000 for the SMU 13.0.6, 13.0.12 and 13.0.14 of the MI300A, MI300X,
  MI325X, MI350X and MI355X: 100000 kHz. The MI210 and MI250X leave it out, because
  their SMU 13.0.2 takes the value from the VBIOS clock table and none is published.

The Radeon card comes from AMD's
[RX 6900 XT page](https://www.amd.com/en/products/graphics/desktops/radeon/6000-series/amd-radeon-rx-6900-xt.html)
(80 compute units, 16 GB GDDR6, boost frequency 2250 MHz), the
[PCI ID list](https://pci-ids.ucw.cz/read/PC/1002/73bf) (device 0x73bf, Navi 21),
the ROCm table above (gfx1030, LDS size) and a board partner's specification
for the 256-bit bus and 16 Gbps memory
([ASRock](https://oc.asrock.com/Graphics-Card/AMD/Radeon%20RX%206900%20XT%2016G/)).
Its SIMDs per CU, wave size, shader array layout, L2 size, SDMA engines, queues,
power cap and memory clock are unverified, and the file marks each. The power cap
of 300 W is from memory of AMD's board power, not read from its page.

Estimates are marked in the files with a comment: idle power and temperatures,
temperature limits, lowest clocks, used memory at rest, the size of the host's
memory, and the number of xGMI SDMA engines of the MI300A, MI350X and MI355X.

The memory bus width, the L2 size and the counter frequency travel from the profile
through the snapshot (`vram_bit_width`, `l2_cache_kb` and `gpu_counter_freq`) to
`amdgpu_query_gpu_info` (`vram_bit_width`, `gpu_counter_freq`) and to `hipDeviceProp_t`
(`memoryBusWidth`, `l2CacheSize`). A value a profile does not state is 0, as before.
`family_id` is `AMDGPU_FAMILY_AI` for every gfx9 target; no profile uses another
architecture, so there is no value for the others. A profile without
`vis_vram_size_bytes`, and a snapshot without a `visible_vram` line, has all VRAM
visible, in libdrm, AMD SMI and sysfs alike.

PCI addresses, NUMA nodes, serial numbers and unique IDs are invented. They are
the same in every installation.

`amd-smi`, the SMI library and sysfs all report the PCIe generation of the
profile: Gen4 for the MI210 and MI250X, Gen5 for the others.

The simulated host has 128 cores and 512 GiB of memory, shared evenly by its NUMA
nodes, and each card's GTT size is half of that. A NUMA node is numbered below the
number of root complexes of the profile. The MI300A is the exception: every NUMA node
has its own 24 cores. The shipped profile has four, so 96 in all; a profile with
fewer NUMA nodes has fewer cores.

An MI300A is part of its CPU node. A root complex with `numa_node: -1` therefore gets
a CPU node of its own, numbered in the order of the cards, with 24 cores and its
share of the host memory (128 GiB for four); `numa_node` set to a number keeps
that node. KFD links each APU with its CPU node in both directions. Other cards
with `numa_node: -1` sit next to node 0.

## Partition modes

Only `mi300x` can start partitioned, in [DPX](../guides/partition-allocation.md).
Sysfs `available_memory_partition` lists the memory modes the card supports: NPS1,
NPS2 and NPS4 for the MI300X and MI325X, NPS1 and NPS2 for the MI350 series, none for the MI300A. They do not change with the compute mode.
`available_compute_partition` lists the compute modes that fit the current memory
mode, as the driver does: SPX, DPX, QPX and CPX in NPS1, and DPX alone in NPS2. It
has SPX, TPX and CPX for the MI300A, and no file for MI210 and MI250X. A partitioned
card keeps the power cap of the socket.

`amd-smi partition -a` lists every compute mode the hardware supports, whatever the
current one, with the memory modes each can use (SPX: NPS1, DPX: NPS1 and NPS2, QPX
and CPX: NPS1 and NPS4, or NPS1 and NPS2 on the MI350 series). So in SPX the table
says NPS1 for SPX while `partition -m` lists the memory modes of the card.

## Copy your own card

If you have an AMD GPU, describe it instead of picking from the list:

```bash
go run ./cmd/capture-profile --name "AMD Radeon RX 9070 XT" -o rx9070xt.yaml
node-agent --config rx9070xt.yaml --profiles profiles
```

`capture-profile` reads the `amdgpu` sysfs tree without root and writes a
profile for the card with the most VRAM;
[examples/captured/rx9070xt.yaml](../../examples/captured/rx9070xt.yaml) is what it
produced on a real one. Anything it could not read is listed
at the top of the file. A suspended card hides its power caps and sensors, so
run it while the GPU is awake. Unique, hive and xGMI device IDs are
replaced unless you pass `--keep-ids`. A card split into partitions is refused;
switch it to SPX first.

## Write your own

Copy the file that is closest. Little of it is needed. This describes a node with two
cards:

```yaml
device_defaults:
  name: Example Card
  device_id: 0x74a1
  gfx_target_version: 90402
  compute: {cu_count: 64, simd_per_cu: 4, wave_front_size: 64}
  memory: {vram_size_bytes: 34359738368}
  power: {max_power_cap_w: 300}
  clocks: {max_gfx_clk_mhz: 2000, min_gfx_clk_mhz: 500, max_mem_clk_mhz: 1200, min_mem_clk_mhz: 400}
pcie_topology:
  root_complexes:
    - id: pci0000:00
      numa_node: 0
      devices: ["0000:05:00.0", "0000:06:00.0"]
```

The cards are numbered in the order of the addresses. Device IDs, UUIDs, render
minors, stream processors and the like are derived unless the file sets them.
`numa_node: -1` is a root complex without a NUMA node, which is what Linux reports
in many VMs.
[profile.go](../../pkg/profile/profile.go) lists every key. An unknown key or a
contradiction, such as more used memory than there is, stops the agent with a
message.

The chart takes any file in `profiles/` of the checkout it is installed from. Put
yours there as `example.yaml` and set `gpu.profile=example`. In the Docker image,
mount it and start `node-agent --config`.
