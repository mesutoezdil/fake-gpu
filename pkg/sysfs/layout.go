package sysfs

import (
	"crypto/md5"
	"fmt"
	"path"
	"slices"
	"strings"

	"github.com/mesutoezdil/fake-gpu/pkg/profile"
)

// layout is a tree to write: files, symlinks and empty directories by path
// below the root.
type layout struct {
	files map[string]string
	links map[string]string // link -> target, both relative to the root
	dirs  []string
}

func newLayout() *layout {
	return &layout{files: map[string]string{}, links: map[string]string{}}
}

func (l *layout) file(p, content string)      { l.files[p] = content }
func (l *layout) line(p, value string)        { l.files[p] = value + "\n" }
func (l *layout) lines(p string, v ...string) { l.files[p] = strings.Join(v, "\n") + "\n" }
func (l *layout) link(p, target string)       { l.links[p] = target }

func hex4(v uint32) string { return fmt.Sprintf("0x%04x", v) }

// Paths shared by the static layout and the runtime updates.
const (
	topology = "sys/class/kfd/kfd/topology"
	drmClass = "sys/class/drm"
	module   = "sys/module/amdgpu"
	bound    = module + "/drivers/pci:amdgpu"
	pciDrv   = "sys/bus/pci/drivers/amdgpu"
)

const mi300a = 0x74a0 // PCI ID of the APU, which is wired to its own CPU cores

func node(id int) string   { return fmt.Sprintf("%s/nodes/%d", topology, id) }
func xcp(index int) string { return fmt.Sprintf("sys/devices/platform/amdgpu_xcp_%d", index) }

// cpus is the number of NUMA nodes of the host. Each is a CPU node, and KFD
// counts those before the GPUs.
func cpus(p *profile.Profile) int {
	n := 1
	for _, d := range p.Devices {
		n = max(n, cpuNodeOf(p, d)+1)
	}
	return n
}

// cpuNodeOf is the CPU node nearest to a card. A root complex without a NUMA
// node puts it on node 0, except for an APU, which brings the node it is part
// of: one per card, in the order of the cards.
func cpuNodeOf(p *profile.Profile, d profile.Device) int {
	if n := p.NUMA(d.BDF); n >= 0 || p.Card.Device != mi300a {
		return max(n, 0)
	}
	seen := map[string]bool{}
	for _, o := range p.Devices {
		if o.BDF == d.BDF {
			break
		}
		seen[o.BDF] = true
	}
	return len(seen)
}

// gpuAt is the KFD node of a card.
func gpuAt(p *profile.Profile, d profile.Device) int { return cpus(p) + d.Index }

// home is the directory /sys/class/drm/cardN/device resolves to: the PCI
// device, or the amdgpu_xcp platform device of a partition other than the
// first. A card the topology does not list sits under pci0000:00.
func home(p *profile.Profile, d profile.Device) string {
	if d.Slice > 0 {
		return xcp(d.Index)
	}
	rc, ok := p.Root(d.BDF)
	if !ok {
		rc.ID = "pci0000:00"
	}
	return path.Join("sys/devices", rc.ID, d.BDF)
}

// drmNames are the card and the render node amdgpu registers for d.
func drmNames(d profile.Device) []string {
	return []string{fmt.Sprintf("card%d", d.Index), fmt.Sprintf("renderD%d", d.RenderMinor)}
}

func cleanSegment(s string) bool {
	return s != "" && s != "." && s != ".." && !strings.ContainsAny(s, `/\`)
}

func validateProfile(p *profile.Profile) error {
	if p == nil {
		return fmt.Errorf("nil profile")
	}
	for i, d := range p.Devices {
		if d.Index != i {
			return fmt.Errorf("device %d has index %d, want %d", i, d.Index, i)
		}
		if d.RenderMinor < 0 || d.RenderMinor >= 1<<20 {
			return fmt.Errorf("device %d has invalid render minor %d", i, d.RenderMinor)
		}
		if !cleanSegment(d.BDF) {
			return fmt.Errorf("device %d has invalid PCI BDF %q", i, d.BDF)
		}
	}
	for _, rc := range p.Topology.RootComplexes {
		if !cleanSegment(rc.ID) {
			return fmt.Errorf("invalid root complex ID %q", rc.ID)
		}
	}
	return nil
}

// build lays out every static surface of p: KFD topology, DRM cards, the
// amdgpu module and its bound devices, PCI devices, driver links and the
// host files kind mounts over.
func build(p *profile.Profile) (*layout, error) {
	if err := validateProfile(p); err != nil {
		return nil, err
	}
	l := newLayout()
	if p.WSL() {
		host(l, p) // the guest has no KFD topology, DRM card, amdgpu module or PCI device
		return l, nil
	}
	if err := kfd(l, p); err != nil {
		return nil, err
	}
	for _, d := range p.Devices {
		if d.Slice > 0 {
			continue // its attributes are those of the card, on the PCI device
		}
		if err := drm(l, p, d); err != nil {
			return nil, err
		}
	}
	driver(l, p)
	for _, d := range p.Devices {
		bind(l, p, d)
	}
	host(l, p)
	return l, nil
}

// The host has 128 cores and 512 GiB of memory, split evenly over its NUMA nodes.
const (
	hostCores  = 128
	apuCores   = 24 // Zen 4 cores of one MI300A
	hostMemory = uint64(512) << 30
)

// kfd writes the topology KFD exposes: the CPU nodes, then the GPUs.
func kfd(l *layout, p *profile.Profile) error {
	l.line(topology+"/generation_id", "1")
	l.lines(topology+"/system_properties", "platform_oem 0", "platform_id 0", "platform_rev 0")
	n := cpus(p)
	for cpu := range n {
		if err := cpuNode(l, p, cpu, n); err != nil {
			return err
		}
	}
	// KFD creates these for every node, filled or not, and rocm_smi gives up
	// when one is missing.
	for id := range n + len(p.Devices) {
		for _, name := range []string{"mem_banks", "caches", "io_links", "p2p_links", "perf"} {
			l.dirs = append(l.dirs, node(id)+"/"+name)
		}
	}
	for _, d := range p.Devices {
		if err := gpuNode(l, p, d); err != nil {
			return fmt.Errorf("gpu node %d: %w", d.Index, err)
		}
	}
	return nil
}

// cpuNode writes CPU node cpu of n. Each has a link to every other one, with
// the distance Linux reports between two EPYC sockets as its weight.
func cpuNode(l *layout, p *profile.Profile, cpu, n int) error {
	dir, cores := node(cpu), coresPerNode(p, n)
	var attached []profile.Device // the cards this CPU node is the nearest of
	var hive uint64               // KFD puts a CPU wired to its GPU over xGMI in the hive too
	for _, d := range p.Devices {
		if cpuNodeOf(p, d) == cpu {
			attached = append(attached, d)
		}
		if p.Card.Device == mi300a && cpuNodeOf(p, d) == cpu {
			var err error
			if hive, err = hiveOf(p, d); err != nil {
				return err
			}
		}
	}
	l.line(dir+"/gpu_id", "0")
	l.line(dir+"/name", "CPU")
	l.lines(dir+"/properties", cpuProperties(cores, cpu*cores, n-1+len(attached), hive)...)
	l.lines(dir+"/mem_banks/0/properties", "heap_type 0", fmt.Sprintf("size_in_bytes %d", hostMemory/uint64(n)),
		"flags 0", "width 0", "mem_clk_max 0")
	link := 0
	for peer := range n {
		if peer != cpu {
			l.file(fmt.Sprintf("%s/io_links/%d/properties", dir, link), ioLink(1, cpu, peer, 32, 0, 0, true))
			link++
		}
	}
	// The reverse of each card's first link.
	for _, d := range attached {
		l.file(fmt.Sprintf("%s/io_links/%d/properties", dir, link), cpuLink(p, gpuAt(p, d), cpu, false))
		link++
	}
	return nil
}

// coresPerNode is the cores of one CPU node: an APU has its own 24 Zen 4
// cores, the other hosts share their 128 evenly.
func coresPerNode(p *profile.Profile, n int) int {
	if p.Card.Device == mi300a {
		return apuCores
	}
	return hostCores / n
}

// cpuLink is the link between a card and its CPU node, seen from the card
// when toCPU is set and from the CPU otherwise. The APU reaches its CPU inside
// the package.
func cpuLink(p *profile.Profile, gpu, cpu int, toCPU bool) string {
	from, to := cpu, gpu
	if toCPU {
		from, to = gpu, cpu
	}
	if p.Card.Device == mi300a {
		return ioLink(p.XGMI.LinkType, from, to, inSocket, inSocketMBps, inSocketMBps, true)
	}
	return ioLink(2, from, to, 20, 0, 0, true)
}

func cpuProperties(cores, firstCore, links int, hive uint64) []string {
	props := []string{fmt.Sprintf("cpu_cores_count %d", cores)}
	for _, k := range []string{"simd_count", "mem_banks_count 1", "caches_count", fmt.Sprintf("io_links_count %d", links), "p2p_links_count",
		fmt.Sprintf("cpu_core_id_base %d", firstCore), "simd_id_base", "max_waves_per_simd", "lds_size_in_kb", "gds_size_in_kb", "num_gws",
		"wave_front_size", "array_count", "simd_arrays_per_engine", "cu_per_simd_array", "simd_per_cu",
		"max_slots_scratch_cu", "gfx_target_version", "vendor_id", "device_id", "location_id", "domain",
		"drm_render_minor", fmt.Sprintf("hive_id %d", hive), "num_sdma_engines", "num_sdma_xgmi_engines", "num_sdma_queues_per_engine",
		"num_cp_queues", "max_engine_clk_fcompute", "local_mem_size", "fw_version", "capability", "debug_prop",
		"sdma_fw_version", "unique_id", "num_xcc"} {
		if !strings.Contains(k, " ") {
			k += " 0"
		}
		props = append(props, k)
	}
	return props
}

func gpuNode(l *layout, p *profile.Profile, d profile.Device) error {
	// KFD prints unique_id and hive_id in decimal, even where a profile
	// holds hex; a decimal-only reader would take 0x... for zero.
	unique, err := profile.ParseID(d.UniqueID)
	if err != nil {
		return fmt.Errorf("invalid unique_id for GPU %d: %w", d.Index, err)
	}
	c, k := p.Card, p.Card.Compute
	bdf := profile.ParseBDF(d.BDF)
	dir := node(gpuAt(p, d))
	links := peers(p, d)
	hive, err := hiveOf(p, d)
	if err != nil {
		return err
	}
	l.line(dir+"/gpu_id", fmt.Sprint(d.Index+1))
	l.line(dir+"/name", c.Name)
	l.lines(dir+"/properties",
		"cpu_cores_count 0",
		fmt.Sprintf("simd_count %d", k.SIMDs),
		"mem_banks_count 1",
		"caches_count 0",
		fmt.Sprintf("io_links_count %d", 1+len(links)),
		fmt.Sprintf("p2p_links_count %d", len(links)),
		"cpu_core_id_base 0",
		"simd_id_base 0",
		fmt.Sprintf("max_waves_per_simd %d", k.WavesPerSIMD),
		fmt.Sprintf("lds_size_in_kb %d", k.LDSKiB),
		fmt.Sprintf("gds_size_in_kb %d", k.GDSKiB),
		"num_gws 0",
		fmt.Sprintf("wave_front_size %d", k.Wavefront),
		fmt.Sprintf("array_count %d", k.Arrays),
		fmt.Sprintf("simd_arrays_per_engine %d", k.ArraysPerEngine),
		fmt.Sprintf("cu_per_simd_array %d", k.CUsPerArray),
		fmt.Sprintf("simd_per_cu %d", k.SIMDPerCU),
		"max_slots_scratch_cu 32",
		fmt.Sprintf("gfx_target_version %d", c.GFXTarget),
		fmt.Sprintf("vendor_id %d", c.Vendor),
		fmt.Sprintf("device_id %d", c.Device),
		fmt.Sprintf("location_id %d", bdf.Location()|uint32(d.Slice)),
		fmt.Sprintf("domain %d", bdf.Domain),
		fmt.Sprintf("drm_render_minor %d", d.RenderMinor),
		fmt.Sprintf("hive_id %d", hive),
		fmt.Sprintf("num_sdma_engines %d", k.SDMAEngines),
		fmt.Sprintf("num_sdma_xgmi_engines %d", k.SDMAXGMIEngines),
		"num_sdma_queues_per_engine 8",
		fmt.Sprintf("num_cp_queues %d", k.CPQueues),
		fmt.Sprintf("max_engine_clk_fcompute %d", c.Clocks.GFXMax),
		"local_mem_size 0", // KFD always prints 0, the size is in mem_banks
		"fw_version 0",
		"capability 11066",
		"debug_prop 2304",
		"sdma_fw_version 0",
		fmt.Sprintf("unique_id %d", unique),
		fmt.Sprintf("num_xcc %d", k.XCCs),
	)
	l.lines(dir+"/mem_banks/0/properties",
		"heap_type 1",
		fmt.Sprintf("size_in_bytes %d", c.Memory.VRAM),
		"flags 0",
		fmt.Sprintf("width %d", c.Memory.BusWidth),
		fmt.Sprintf("mem_clk_max %d", c.Memory.MaxClockMHz),
	)
	// Link 0 leads to the CPU node next to the card, then one xGMI link per
	// peer card. The APU reaches its CPU inside the package.
	cpu := cpuNodeOf(p, d)
	l.file(dir+"/io_links/0/properties", cpuLink(p, gpuAt(p, d), cpu, true))
	for i, peer := range links {
		l.file(fmt.Sprintf("%s/io_links/%d/properties", dir, i+1), xgmiLink(p, d, peer, true))
		l.file(fmt.Sprintf("%s/p2p_links/%d/properties", dir, i), xgmiLink(p, d, peer, true))
	}
	return nil
}

// hiveOf is the xGMI hive d belongs to, 0 for none.
func hiveOf(p *profile.Profile, d profile.Device) (uint64, error) {
	id, err := profile.ParseID(p.HiveID(d))
	if err != nil {
		return 0, fmt.Errorf("invalid hive ID of GPU %d: %w", d.Index, err)
	}
	return id, nil
}

// peers are the devices d has an xGMI link to: every other one of the hive,
// partitions of the same card included.
func peers(p *profile.Profile, d profile.Device) []profile.Device {
	var out []profile.Device
	for _, peer := range p.Devices {
		if peer.Index != d.Index && (peer.BDF == d.BDF || p.HiveID(d) != "" && p.HiveID(peer) == p.HiveID(d)) {
			out = append(out, peer)
		}
	}
	return out
}

func ioLink(kind uint32, from, to, weight int, minMBps, maxMBps uint32, up bool) string {
	flags := 0
	if up {
		flags = 1
	}
	return strings.Join([]string{
		fmt.Sprintf("type %d", kind),
		"version_major 0",
		"version_minor 0",
		fmt.Sprintf("node_from %d", from),
		fmt.Sprintf("node_to %d", to),
		fmt.Sprintf("weight %d", weight),
		"min_latency 0",
		"max_latency 0",
		fmt.Sprintf("min_bandwidth %d", minMBps),
		fmt.Sprintf("max_bandwidth %d", maxMBps),
		"recommended_transfer_size 0",
		fmt.Sprintf("flags %d", flags),
	}, "\n") + "\n"
}

// Weight and bandwidth of a link inside one package, and the weight of one to
// another card, as the driver sets them.
const inSocket, inSocketMBps, hop = 13, 819200, 15

func xgmiLink(p *profile.Profile, from, to profile.Device, up bool) string {
	// As kfd_fill_gpu_xgmi_link_to_gpu does: a partitioned card knows no
	// bandwidth to other cards.
	kind, a, b := p.XGMI.LinkType, gpuAt(p, from), gpuAt(p, to)
	switch {
	case from.BDF == to.BDF:
		return ioLink(kind, a, b, inSocket, inSocketMBps, inSocketMBps, up)
	case p.Card.Partition.Compute == "DPX":
		return ioLink(kind, a, b, 2*inSocket+hop, 0, 0, up)
	}
	// Cards that are no direct neighbours are reached over other cards: the
	// weight grows by a hop each, and no bandwidth is known.
	links, hops := p.XGMIRoute(from, to)
	return ioLink(kind, a, b, hop*hops, 0, p.XGMI.LinkGBps*1000*uint32(links), up)
}

// drm writes the device behind /sys/class/drm/cardN: identity, the amdgpu
// attributes with their boot values, the hwmon sensors and the xGMI hive.
func drm(l *layout, p *profile.Profile, d profile.Device) error {
	c := p.Card
	unique, err := profile.ParseID(d.UniqueID)
	if err != nil {
		return fmt.Errorf("invalid unique_id for GPU %d: %w", d.Index, err)
	}
	hive, err := hiveOf(p, d)
	if err != nil {
		return err
	}
	dir := home(p, d)
	l.link("sys/bus/pci/devices/"+d.BDF, dir)
	l.line(dir+"/class", "0x038000")
	l.line(dir+"/vendor", hex4(c.Vendor))
	l.line(dir+"/device", hex4(c.Device))
	l.line(dir+"/numa_node", fmt.Sprint(p.NUMA(d.BDF)))
	// AMD's DRA driver (productName) and node labeller (product-name) read it.
	l.line(dir+"/product_name", c.ProductName())
	l.file(dir+"/uevent", uevent(c, d.BDF))
	const uW, mC, Hz = 1_000_000, 1000, 1_000_000
	for name, v := range map[string]string{
		"subsystem_vendor":                  hex4(c.SubsystemVendor),
		"subsystem_device":                  hex4(c.SubsystemDevice),
		"unique_id":                         fmt.Sprintf("%016x", unique),
		"mem_info_vram_total":               fmt.Sprint(c.Memory.VRAM),
		"mem_info_vis_vram_total":           fmt.Sprint(c.Memory.VisibleVRAM),
		"mem_info_gtt_total":                fmt.Sprint(c.Memory.GTT),
		"mem_info_vram_used":                fmt.Sprint(c.Memory.VRAMUsed),
		"mem_info_vis_vram_used":            fmt.Sprint(c.Memory.VRAMUsed),
		"mem_info_gtt_used":                 "0",
		"current_link_speed":                linkSpeed(c.PCIe.Gen),
		"current_link_width":                fmt.Sprint(c.PCIe.Width),
		"max_link_speed":                    linkSpeed(c.PCIe.MaxGen),
		"max_link_width":                    fmt.Sprint(c.PCIe.MaxWidth),
		"gpu_busy_percent":                  fmt.Sprint(c.Utilization.GFX),
		"mem_busy_percent":                  fmt.Sprint(c.Utilization.UMC),
		"pp_dpm_sclk":                       dpm(c.Clocks.GFXMin, c.Clocks.GFXMax, c.Clocks.GFX),
		"pp_dpm_mclk":                       dpm(c.Clocks.MemMin, c.Clocks.MemMax, c.Clocks.Mem),
		"power_dpm_force_performance_level": "auto",
		"thermal_throttling_logging":        d.BDF + ": thermal throttling logging enabled, with interval 60 seconds",

		// The amdgpu hwmon device, labels included.
		"hwmon/hwmon0/name":               "amdgpu",
		"hwmon/hwmon0/temp1_label":        "edge",
		"hwmon/hwmon0/temp2_label":        "junction",
		"hwmon/hwmon0/temp3_label":        "mem",
		"hwmon/hwmon0/temp1_input":        fmt.Sprint(c.Thermal.Edge * mC),
		"hwmon/hwmon0/temp2_input":        fmt.Sprint(c.Thermal.Hotspot * mC),
		"hwmon/hwmon0/temp3_input":        fmt.Sprint(c.Thermal.Mem * mC),
		"hwmon/hwmon0/temp1_crit":         fmt.Sprint(c.Thermal.Slowdown * mC),
		"hwmon/hwmon0/temp2_crit":         fmt.Sprint(c.Thermal.Slowdown * mC),
		"hwmon/hwmon0/temp3_crit":         fmt.Sprint(c.Thermal.Slowdown * mC),
		"hwmon/hwmon0/temp1_emergency":    fmt.Sprint(c.Thermal.Shutdown * mC),
		"hwmon/hwmon0/power1_label":       "PPT",
		"hwmon/hwmon0/" + powerSensor(c):  fmt.Sprint(uint64(c.Power.Socket) * uW),
		"hwmon/hwmon0/power1_cap":         fmt.Sprint(uint64(c.Power.DefaultCap) * uW),
		"hwmon/hwmon0/power1_cap_default": fmt.Sprint(uint64(c.Power.DefaultCap) * uW),
		"hwmon/hwmon0/power1_cap_max":     fmt.Sprint(uint64(c.Power.MaxCap) * uW),
		"hwmon/hwmon0/power1_cap_min":     fmt.Sprint(uint64(c.Power.MinCap) * uW),
		"hwmon/hwmon0/freq1_label":        "sclk",
		"hwmon/hwmon0/freq2_label":        "mclk",
		"hwmon/hwmon0/freq1_input":        fmt.Sprint(uint64(c.Clocks.GFX) * Hz),
		"hwmon/hwmon0/freq2_input":        fmt.Sprint(uint64(c.Clocks.Mem) * Hz),
	} {
		l.line(dir+"/"+name, v)
	}
	if hive != 0 {
		l.line(dir+"/xgmi_hive_info/xgmi_hive_id", fmt.Sprint(hive))
		l.line(dir+"/xgmi_device_id", d.XGMIID)
		l.line(dir+"/xgmi_error", "0")
	}
	if c.Compute.XCCs > 1 { // others have no partitions and no such files
		partitions(l, dir, c)
	}
	if c.Firmware.PMFW != "" {
		l.line(dir+"/fw_version/smc_fw_version", c.Firmware.PMFW)
	}
	l.file(dir+"/ras/gpu_vram_bad_pages", "")
	mask := 0
	if c.ECC.Enabled {
		mask = 1 // bit 0 is UMC, the only block with a counter here
	}
	l.line(dir+"/ras/features", fmt.Sprintf("feature mask: 0x%x", mask))
	l.file(dir+"/ras/umc_err_count", errCount(c.ECC.Uncorrectable, c.ECC.Correctable))
	return nil
}

// partitions writes the current modes and those the driver offers. The
// compute modes are those of the XCC count that suit the current memory mode
// (__aqua_vanjaram_is_valid_mode), so DPX with NPS2 offers DPX alone. The memory
// modes are the ones the card supports (adev->gmc.supported_nps_modes), whatever
// the compute mode: a switch the compute mode cannot take fails when requested.
func partitions(l *layout, dir string, c profile.Card) {
	l.line(dir+"/current_compute_partition", c.Partition.Compute)
	l.line(dir+"/current_memory_partition", c.Partition.Memory)
	memory := ""
	switch { // MI300A has no NPS switch, so its list is empty
	case c.Device == mi300a:
	case c.GFXTarget >= 90500:
		memory = "NPS1, NPS2"
	default:
		memory = "NPS1, NPS2, NPS4"
	}
	var compute []string
	for _, m := range c.ComputeModes() {
		if slices.Contains(profile.MemoryModes(m.Name, c.GFXTarget >= 90500), c.Partition.Memory) {
			compute = append(compute, m.Name)
		}
	}
	l.line(dir+"/available_compute_partition", strings.Join(compute, ", "))
	l.line(dir+"/available_memory_partition", memory)
}

// errCount is a ras/umc_err_count file: uncorrectable, correctable and
// deferred errors.
func errCount(ue, ce uint64) string { return fmt.Sprintf("ue: %d\nce: %d\nde: 0\n", ue, ce) }

func uevent(c profile.Card, bdf string) string {
	return fmt.Sprintf("DRIVER=amdgpu\nPCI_CLASS=38000\nPCI_ID=%04X:%04X\nPCI_SUBSYS_ID=%04X:%04X\nPCI_SLOT_NAME=%s\n",
		c.Vendor, c.Device, c.SubsystemVendor, c.SubsystemDevice, bdf)
}

// driver writes the amdgpu module. amd-smi needs initstate "live", and AMD's
// DRA driver and node labeller read the version through the driver links.
// srcversion is a made-up hash in modpost's format, fixed per driver version.
func driver(l *layout, p *profile.Profile) {
	l.line(module+"/refcnt", "1")
	l.line(module+"/version", p.Software.Driver)
	l.line(module+"/srcversion", fmt.Sprintf("%X", md5.Sum([]byte(p.Software.Driver)))[:24])
	l.line(module+"/initstate", "live")
	l.link(pciDrv+"/module", module)
}

// bind lays out what appears when amdgpu binds a device: the driver links,
// the DRM nodes and the module's driver entry. AMD's device plugin walks
// pci:amdgpu/<BDF>/drm/cardN/device/vendor and wants 0x1002 there. That entry
// is a copy, not a link into sys/devices: workloads get sys/module/amdgpu
// mounted on its own.
//
// A partition other than the first is an amdgpu_xcp platform device: DRM
// nodes, no driver and no amdgpu attribute. rocm_smi tells the two apart by
// the missing vendor file.
func bind(l *layout, p *profile.Profile, d profile.Device) {
	c := p.Card
	dev := home(p, d)
	for _, name := range drmNames(d) {
		l.link(drmClass+"/"+name, dev+"/drm/"+name)
		l.link(dev+"/drm/"+name+"/device", dev)
	}
	if d.Slice > 0 {
		alias := "platform:" + path.Base(dev)
		l.line(dev+"/modalias", alias)
		l.line(dev+"/uevent", "MODALIAS="+alias)
		return
	}
	l.link(dev+"/driver", pciDrv)
	l.link(pciDrv+"/"+d.BDF, dev)
	dir := bound + "/" + d.BDF
	l.line(dir+"/numa_node", fmt.Sprint(p.NUMA(d.BDF)))
	if c.Compute.XCCs > 1 {
		partitions(l, dir, c)
	} else { // the kernel has neither file here, but the plugin labels by them
		l.line(dir+"/current_compute_partition", c.Partition.Compute)
		l.line(dir+"/current_memory_partition", c.Partition.Memory)
	}
	l.line(dir+"/vendor", hex4(c.Vendor))
	l.line(dir+"/device", hex4(c.Device))
	l.file(dir+"/uevent", uevent(c, d.BDF))
	for _, name := range drmNames(d) {
		l.line(dir+"/drm/"+name+"/device/vendor", hex4(c.Vendor))
	}
}

// host covers the paths a container runtime or kind bind-mounts over /sys;
// without them containerd fails with "mount point does not exist".
func host(l *layout, p *profile.Profile) {
	const zero = "00000000-0000-0000-0000-000000000000"
	l.line("sys/class/dmi/id/product_name", p.Card.Name)
	l.line("sys/class/dmi/id/board_vendor", "AMD")
	l.line("sys/class/dmi/id/product_serial", "mock-serial")
	l.line("sys/class/dmi/id/product_uuid", zero)
	l.line("sys/devices/virtual/dmi/id/product_uuid", zero) // kind mounts the host UUID here
	n := cpus(p)
	for cpu := range n {
		cores := coresPerNode(p, n)
		l.line(fmt.Sprintf("sys/devices/system/node/node%d/cpulist", cpu), fmt.Sprintf("%d-%d", cpu*cores, (cpu+1)*cores-1))
	}
}

// powerSensor is the hwmon file with the socket power. From GC 9.4.3 on the
// Instinct SMU knows no average, and amdgpu hides power1_average.
func powerSensor(c profile.Card) string {
	if c.GFXTarget >= 90402 && c.GFXTarget < 100000 {
		return "power1_input"
	}
	return "power1_average"
}

// linkSpeed is a PCIe generation as sysfs prints link speed.
func linkSpeed(gen uint32) string {
	speeds := []string{"Unknown", "2.5 GT/s PCIe", "5.0 GT/s PCIe", "8.0 GT/s PCIe", "16.0 GT/s PCIe", "32.0 GT/s PCIe", "64.0 GT/s PCIe"}
	if int(gen) >= len(speeds) {
		return speeds[0]
	}
	return speeds[gen]
}

// dpm is a pp_dpm_* table; the star marks the clock in use. Between the two
// ends the driver inserts it as a level of its own.
func dpm(lo, hi, current uint32) string {
	switch {
	case lo == 0 || lo >= hi:
		return fmt.Sprintf("0: %dMhz *", max(lo, hi))
	case current <= lo:
		return fmt.Sprintf("0: %dMhz *\n1: %dMhz", lo, hi)
	case current >= hi:
		return fmt.Sprintf("0: %dMhz\n1: %dMhz *", lo, hi)
	}
	return fmt.Sprintf("0: %dMhz\n1: %dMhz *\n2: %dMhz", lo, current, hi)
}
