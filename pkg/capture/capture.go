// Package capture builds a profile from the amdgpu sysfs tree of a real
// machine, so the mock can stand in for hardware it has never seen.
package capture

import (
	"fmt"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"

	"github.com/mesutoezdil/fake-gpu/pkg/profile"
)

// Options steer Capture.
type Options struct {
	BDF          string // reference GPU; empty picks the one with the most VRAM
	Name         string // marketing name; empty falls back to sysfs product_name
	Architecture string
	KeepIDs      bool // keep the real unique, hive and xGMI device IDs instead of placeholders
}

const (
	amd      = 0x1002
	xgmiType = 11
	uW, mC   = 1_000_000, 1000
)

// gpu is one KFD GPU node and the sysfs directories describing it.
type gpu struct {
	props, bank map[string]uint64
	bdf         string
	xgmi        uint32   // links to other cards
	linkMBps    uint64   // bandwidth of the first of them
	dirs        []string // PCI device, DRM cards, their hwmon devices
	node        int      // KFD node number
	links       []link   // xGMI links to other cards
}

// link is one xGMI io_link to another GPU node.
type link struct {
	to int
	bw uint64 // MB/s; zero when the card is reached over others
}

// attr is the trimmed content of the first readable attribute. A runtime
// suspended GPU answers EBUSY for its live sensors, hence "readable".
func (g *gpu) attr(name string) (string, bool) {
	for _, dir := range g.dirs {
		if b, err := os.ReadFile(filepath.Join(dir, name)); err == nil {
			return strings.TrimSpace(string(b)), true
		}
	}
	return "", false
}

// num is the leading number of an attribute, decimal or 0x hex.
func (g *gpu) num(name string) (uint64, bool) {
	s, ok := g.attr(name)
	if !ok {
		return 0, false
	}
	v, err := strconv.ParseUint(strings.Fields(s + " x")[0], 0, 64)
	return v, err == nil
}

// scaled is num divided by unit, and whether the attribute was there.
func (g *gpu) scaled(name string, unit uint64) (uint32, bool) {
	v, ok := g.num(name)
	return U32(v / unit), ok
}

// vram prefers dedicated VRAM: KFD's memory bank of an integrated GPU
// counts shared system memory and would outrank a discrete card.
func (g *gpu) vram() uint64 {
	if v, ok := g.num("mem_info_vram_total"); ok {
		return v
	}
	return g.bank["size_in_bytes"]
}

// scan reads every AMD GPU node of the KFD topology under sys.
func scan(sys string) []*gpu {
	nodes, _ := filepath.Glob(filepath.Join(sys, "class/kfd/kfd/topology/nodes/*"))
	sort.Slice(nodes, func(a, b int) bool { return nodeNumber(nodes[a]) < nodeNumber(nodes[b]) })
	cards, _ := filepath.Glob(filepath.Join(sys, "class/drm/card*/device"))
	var gpus []*gpu
	for _, dir := range nodes {
		props := ReadProps(filepath.Join(dir, "properties"))
		if props["vendor_id"] != amd || props["simd_count"] == 0 {
			continue // the CPU, or a node that cannot be read
		}
		loc := props["location_id"]
		g := &gpu{
			props: props,
			bank:  ReadProps(filepath.Join(dir, "mem_banks/0/properties")),
			bdf:   fmt.Sprintf("%04x:%02x:%02x.%x", props["domain"], loc>>8&0xff, loc>>3&0x1f, loc&7),
			node:  nodeNumber(dir),
		}
		links, _ := filepath.Glob(filepath.Join(dir, "io_links/*/properties"))
		for _, file := range links {
			l := ReadProps(file)
			to := ReadProps(filepath.Join(filepath.Dir(dir), strconv.FormatUint(l["node_to"], 10), "properties"))
			if cpu := to["cpu_cores_count"] > 0 && to["simd_count"] == 0; l["type"] == xgmiType && !cpu { // an MI300A reaches its CPU over xGMI
				if bw := l["max_bandwidth"]; g.xgmi == 0 || bw > 0 && (g.linkMBps == 0 || bw < g.linkMBps) {
					g.linkMBps = bw // a link of one lane group; others are several of them
				}
				g.xgmi++
				g.links = append(g.links, link{Int(l["node_to"]), l["max_bandwidth"]})
			}
		}
		g.dirs = []string{filepath.Join(sys, "bus/pci/devices", g.bdf)}
		for _, c := range cards {
			if b, err := os.ReadFile(filepath.Join(c, "uevent")); err == nil && strings.Contains(string(b), "PCI_SLOT_NAME="+g.bdf) {
				g.dirs = append(g.dirs, c)
			}
		}
		for _, d := range append([]string(nil), g.dirs...) {
			hwmon, _ := filepath.Glob(filepath.Join(d, "hwmon/hwmon*"))
			g.dirs = append(g.dirs, hwmon...)
		}
		gpus = append(gpus, g)
	}
	return gpus
}

func nodeNumber(dir string) int {
	n, _ := strconv.Atoi(filepath.Base(dir))
	return n
}

func normalizeBDF(s string) string {
	s = strings.ToLower(strings.TrimSpace(s))
	if strings.Count(s, ":") == 1 {
		s = "0000:" + s
	}
	return s
}

// Capture builds a profile from the sysfs tree under root ("/" on a real
// machine). A profile describes one model, so cards of another model than
// the reference GPU are left out; notes say so, and name every value that
// could not be read.
func Capture(root string, o Options) (*profile.Profile, []string, error) {
	sys := filepath.Join(root, "sys")
	all := scan(sys)
	if len(all) == 0 {
		return nil, nil, fmt.Errorf("no AMD GPU in %s/class/kfd/kfd/topology; is the amdgpu driver loaded?", sys)
	}
	wantBDF := normalizeBDF(o.BDF)
	ref := all[0]
	for _, g := range all {
		if wantBDF == g.bdf || (wantBDF == "" && g.vram() > ref.vram()) {
			ref = g
		}
	}
	if wantBDF != "" && ref.bdf != wantBDF {
		return nil, nil, fmt.Errorf("no AMD GPU at %s", o.BDF)
	}

	c := &capturer{ref: ref}
	var gpus []*gpu
	for _, g := range all {
		if g.props["device_id"] == ref.props["device_id"] {
			gpus = append(gpus, g)
		} else {
			c.notef("left out %s (device 0x%04x): another model, capture it with --gpu %s", g.bdf, g.props["device_id"], g.bdf)
		}
	}

	if err := whole(gpus); err != nil {
		return nil, nil, err
	}

	p := &profile.Profile{Version: "1.0"}
	if v, err := os.ReadFile(filepath.Join(sys, "module/amdgpu/version")); err == nil {
		p.Software.Driver = strings.TrimSpace(string(v))
	} else if v, err := os.ReadFile(filepath.Join(root, "proc/sys/kernel/osrelease")); err == nil {
		p.Software.Driver = strings.TrimSpace(string(v)) // in-tree driver
	}
	c.card(&p.Card, o)
	var hives []uint64
	if hive := ref.props["hive_id"]; hive != 0 || ref.xgmi > 0 {
		p.XGMI = profile.XGMI{LinksPerGPU: ref.xgmi, LinkType: xgmiType, LinkGBps: uint32(ref.linkMBps / 1000)}
		var note string
		hives, p.XGMI.GPUsPerHive, note = splitHives(gpus)
		if note != "" {
			c.notes = append(c.notes, note)
		}
		p.XGMI.Links = hiveLinks(gpus, p.XGMI.GPUsPerHive, ref.linkMBps)
		switch {
		case hive != 0 && o.KeepIDs:
			p.XGMI.Hive = fmt.Sprintf("0x%016x", hives[0])
		case hive != 0:
			p.XGMI.Hive = "0xfa4e100000000001"
		}
	}
	p.Devices, p.Topology = devices(root, gpus, p.Card.Device, o.KeepIDs)
	if len(hives) > 1 && o.KeepIDs {
		for i := range p.Devices {
			p.Devices[i].Hive = strconv.FormatUint(hives[i/int(p.XGMI.GPUsPerHive)], 10)
		}
	}
	return p, c.notes, nil
}

// splitHives reads the hives of the cards, in order. Several equal hives,
// each of consecutive cards, are what gpus_per_hive describes; anything else
// is captured as one hive and noted.
func splitHives(gpus []*gpu) (ids []uint64, perHive uint32, note string) {
	var runs []int
	for i, g := range gpus {
		if id := g.props["hive_id"]; i == 0 || id != ids[len(ids)-1] {
			ids = append(ids, id)
			runs = append(runs, 0)
		}
		runs[len(runs)-1]++
	}
	if len(ids) == 1 {
		return ids, 0, ""
	}
	seen := map[uint64]bool{}
	for i, id := range ids {
		if id == 0 || seen[id] || runs[i] != runs[0] {
			return ids[:1], 0, "the cards are in hives of different sizes or order: captured as one hive"
		}
		seen[id] = true
	}
	return ids, uint32(runs[0]), ""
}

// hiveLinks lists the direct links of the first hive by position, with the
// number of lanes groups each has. Empty means every pair has one, which is
// what a profile takes it to be.
func hiveLinks(gpus []*gpu, perHive uint32, linkMBps uint64) []profile.XGMILink {
	n := int(perHive)
	if n == 0 {
		n = len(gpus)
	}
	if linkMBps == 0 || n < 2 {
		return nil
	}
	pos := map[int]int{}
	for i, g := range gpus[:n] {
		pos[g.node] = i
	}
	var links []profile.XGMILink
	uniform := true
	for a, g := range gpus[:n] {
		for _, l := range g.links {
			b, ok := pos[l.to]
			if !ok || b <= a || l.bw == 0 {
				continue
			}
			count := int((l.bw + linkMBps/2) / linkMBps)
			links = append(links, profile.XGMILink{A: a, B: b, Count: max(count, 1)})
			uniform = uniform && count == 1
		}
	}
	if uniform && len(links) == n*(n-1)/2 {
		return nil
	}
	return links
}

// whole refuses partitioned cards. KFD has a node per partition and numbers
// them in the function bits of location_id, so they would read as PCI devices
// that do not exist, and a profile describes the full card anyway.
func whole(gpus []*gpu) error {
	seen := map[string]bool{}
	for _, g := range gpus {
		slot, _, _ := strings.Cut(g.bdf, ".")
		mode, ok := g.attr("current_compute_partition")
		if (ok && mode != "" && mode != "SPX") || seen[slot] {
			return fmt.Errorf("the card at %s.0 is partitioned (compute mode %q); switch it to SPX and capture again", slot, mode)
		}
		seen[slot] = true
	}
	return nil
}

// capturer reads the reference GPU and records what it could not.
type capturer struct {
	ref   *gpu
	notes []string
}

func (c *capturer) notef(format string, args ...any) {
	c.notes = append(c.notes, fmt.Sprintf(format, args...))
}

// read is the first of the attributes that is there, divided by unit. A
// value none of them has is noted and left 0.
func (c *capturer) read(what string, unit uint64, names ...string) uint32 {
	for _, name := range names {
		if v, ok := c.ref.scaled(name, unit); ok {
			return v
		}
	}
	c.notef("%s unknown: %s not readable", what, strings.Join(names, ", "))
	return 0
}

// bytes reads a memory size, noting it when it is not there.
func (c *capturer) bytes(what, name string) uint64 {
	v, ok := c.ref.num(name)
	if !ok {
		c.notef("%s unknown: %s not readable", what, name)
	}
	return v
}

// linkGen reads a link speed such as "32.0 GT/s PCIe" as its generation.
func (c *capturer) linkGen(what, name string) uint32 {
	speed, _ := c.ref.attr(name)
	gen := PCIeGen(speed)
	if gen == 0 {
		c.notef("%s unknown: %s not readable", what, name)
	}
	return gen
}

func (c *capturer) card(d *profile.Card, o Options) {
	g, k := c.ref, c.ref.props
	d.Product, _ = g.attr("product_name")
	d.Name = o.Name
	if d.Name == "" {
		d.Name = d.Product
	}
	if d.Name == "" {
		d.Name = fmt.Sprintf("AMD GPU 1002:%04x", k["device_id"])
		c.notef("name is a placeholder: no product_name in sysfs, pass --name")
	}
	d.Architecture = o.Architecture
	if d.Architecture == "" {
		d.Architecture = "unknown"
	}
	d.Vendor, d.Device = amd, U32(k["device_id"])
	d.SubsystemVendor = c.read("subsystem vendor", 1, "subsystem_vendor")
	d.SubsystemDevice = c.read("subsystem device", 1, "subsystem_device")
	d.GFXTarget = U32(k["gfx_target_version"])

	d.Compute = profile.Compute{
		SIMDPerCU: U32(k["simd_per_cu"]), SIMDs: U32(k["simd_count"]),
		Wavefront: U32(k["wave_front_size"]), Arrays: U32(k["array_count"]),
		ArraysPerEngine: U32(k["simd_arrays_per_engine"]), CUsPerArray: U32(k["cu_per_simd_array"]),
		XCCs: U32(k["num_xcc"]), WavesPerSIMD: U32(k["max_waves_per_simd"]),
		LDSKiB: U32(k["lds_size_in_kb"]), GDSKiB: U32(k["gds_size_in_kb"]),
		SDMAEngines: U32(k["num_sdma_engines"]), SDMAXGMIEngines: U32(k["num_sdma_xgmi_engines"]),
		CPQueues: U32(k["num_cp_queues"]),
	}
	if d.Compute.SIMDPerCU > 0 {
		d.Compute.CUs = d.Compute.SIMDs / d.Compute.SIMDPerCU
		d.Compute.StreamProcessors = d.Compute.CUs * 64 // also where shaders run in waves of 32
	}

	m := &d.Memory
	c.notef("VRAM type unknown: sysfs has only its vendor, set vram_type by hand")
	m.VRAM, m.BusWidth, m.MaxClockMHz = g.bank["size_in_bytes"], U32(g.bank["width"]), U32(g.bank["mem_clk_max"])
	if v, ok := g.num("mem_info_vram_total"); ok {
		m.VRAM = v
	}
	m.VRAMUsed = c.bytes("VRAM in use", "mem_info_vram_used")
	if m.VisibleVRAM, _ = g.num("mem_info_vis_vram_total"); m.VisibleVRAM == 0 {
		m.VisibleVRAM = m.VRAM
	}
	m.GTT = c.bytes("GTT size", "mem_info_gtt_total")

	d.Power.MaxCap = c.read("power cap", uW, "power1_cap_max")
	if d.Power.MaxCap == 0 {
		c.notef("max_power_cap_w is 0, so the mock cannot derive power or temperature: set it by hand. A suspended GPU hides its sensors until it is active again; an integrated GPU has no power cap at all")
	}
	d.Power.DefaultCap = c.read("default power cap", uW, "power1_cap_default", "power1_cap")
	d.Power.MinCap = c.read("lowest power cap", uW, "power1_cap_min")
	d.Power.Socket = c.read("power", uW, "power1_average", "power1_input")

	// GC 9.4.3 and later have no edge sensor, so amdgpu hides temp1_* there.
	d.Thermal.Edge = c.read("edge temperature", mC, "temp1_input", "temp2_input")
	if _, ok := g.attr("temp1_input"); !ok && d.Thermal.Edge > 0 {
		c.notef("edge temperature is the hotspot's: the card has no edge sensor")
	}
	d.Thermal.Hotspot = c.read("hotspot temperature", mC, "temp2_input")
	d.Thermal.Mem = c.read("memory temperature", mC, "temp3_input")
	d.Thermal.Slowdown = c.read("slowdown temperature", mC, "temp1_crit", "temp2_crit")
	d.Thermal.Shutdown = c.read("shutdown temperature", mC, "temp1_emergency", "temp2_emergency")

	clk := &d.Clocks
	var ok bool
	if clk.GFXMin, clk.GFXMax, clk.GFX, ok = levels(g, "pp_dpm_sclk"); !ok {
		c.notef("GFX clock range unknown: pp_dpm_sclk not readable")
	}
	if clk.MemMin, clk.MemMax, clk.Mem, ok = levels(g, "pp_dpm_mclk"); !ok {
		c.notef("memory clock range unknown: pp_dpm_mclk not readable")
		clk.MemMax, clk.Mem = m.MaxClockMHz, m.MaxClockMHz
	}

	d.PCIe.Gen = c.linkGen("PCIe speed", "current_link_speed")
	d.PCIe.Width = c.read("PCIe width", 1, "current_link_width")
	d.PCIe.MaxGen = c.linkGen("highest PCIe speed", "max_link_speed")
	d.PCIe.MaxWidth = c.read("highest PCIe width", 1, "max_link_width")

	d.ECC.Enabled = rasEnabled(g)
	d.Firmware.PMFW, _ = g.attr("fw_version/smc_fw_version")
	nps := "NPS1"
	if s, ok := g.attr("current_memory_partition"); ok && s != "" {
		nps = s
	}
	d.Partition = profile.Modes{Compute: "SPX", Memory: nps}
}

func rasEnabled(g *gpu) bool {
	if s, ok := g.attr("ras/features"); ok {
		for _, f := range strings.Fields(s) {
			if strings.HasPrefix(f, "0x") || strings.HasPrefix(f, "0X") {
				if mask, err := strconv.ParseUint(f, 0, 64); err == nil {
					return mask != 0
				}
			}
		}
	}
	for _, dir := range g.dirs {
		if _, err := os.Stat(filepath.Join(dir, "ras")); err == nil {
			return true
		}
	}
	return false
}

var rootComplex = regexp.MustCompile(`pci[0-9a-f]{4}:[0-9a-f]{2}`)

// devices lists the captured cards and groups them by PCIe root complex.
func devices(root string, gpus []*gpu, model uint32, keepIDs bool) ([]profile.Device, profile.Topology) {
	resolvedRoot, err := filepath.EvalSymlinks(root)
	if err != nil {
		resolvedRoot = filepath.Clean(root)
	}
	var devs []profile.Device
	roots := map[string]*profile.RootComplex{}
	for i, g := range gpus {
		d := profile.Device{
			Index: i, BDF: g.bdf, RenderMinor: Int(g.props["drm_render_minor"]),
			UUID:     fmt.Sprintf("GPU-amd-%04x-0000-0000-%012d", model, i),
			UniqueID: fmt.Sprintf("0x%016x", 0xfa4e000000000000+uint64(i)+1),
		}
		if d.XGMIID, _ = g.attr("xgmi_device_id"); d.XGMIID != "" && !keepIDs {
			d.XGMIID = strconv.Itoa(i + 1)
		}
		if keepIDs {
			d.UniqueID = fmt.Sprintf("0x%016x", g.props["unique_id"])
		}
		devs = append(devs, d)

		id, numa := "pci0000:00", 0
		if resolved, err := filepath.EvalSymlinks(g.dirs[0]); err == nil {
			search := resolved
			if rel, err := filepath.Rel(resolvedRoot, resolved); err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
				search = rel
			} else if _, after, ok := strings.Cut(resolved, "/sys/devices/"); ok {
				search = after
			}
			if m := rootComplex.FindString(search); m != "" {
				id = m
			}
		}
		// -1 means no NUMA affinity and is kept.
		if s, ok := g.attr("numa_node"); ok {
			if n, err := strconv.Atoi(s); err == nil && n >= -1 {
				numa = n
			}
		}
		if roots[id] == nil {
			roots[id] = &profile.RootComplex{ID: id, NUMA: numa}
		}
		roots[id].Devices = append(roots[id].Devices, g.bdf)
	}
	ids := make([]string, 0, len(roots))
	for id := range roots {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	var t profile.Topology
	for _, id := range ids {
		t.RootComplexes = append(t.RootComplexes, *roots[id])
	}
	return devs, t
}

// U32 is v, or 0 for unknown when v does not fit: cut to size it would be
// another number.
func U32(v uint64) uint32 {
	if v > math.MaxUint32 {
		return 0
	}
	return uint32(v)
}

// Int is U32 for the numbers of nodes and devices.
func Int(v uint64) int {
	if v > math.MaxInt32 {
		return 0
	}
	return int(v)
}

// ReadProps parses the "key value" lines of a KFD property file.
func ReadProps(path string) map[string]uint64 {
	props := map[string]uint64{}
	data, _ := os.ReadFile(path)
	for _, line := range strings.Split(string(data), "\n") {
		if f := strings.Fields(line); len(f) == 2 {
			if v, err := strconv.ParseUint(f[1], 0, 64); err == nil {
				props[f[0]] = v
			}
		}
	}
	return props
}

var dpmLevel = regexp.MustCompile(`(?i)(\d+)\s*mhz\s*(\*?)`)

// DPM reads a pp_dpm_* table such as "0: 600Mhz *\n1: 2200Mhz": the clock of
// each level, and which one has the star, -1 when none does.
func DPM(table string) (mhz []uint32, current int) {
	current = -1
	for i, m := range dpmLevel.FindAllStringSubmatch(table, -1) {
		v, _ := strconv.ParseUint(m[1], 10, 31)
		mhz = append(mhz, uint32(v))
		if m[2] == "*" {
			current = i
		}
	}
	return mhz, current
}

// levels is the range of a DPM table and the clock in use.
func levels(g *gpu, name string) (lo, hi, current uint32, ok bool) {
	table, _ := g.attr(name)
	mhz, star := DPM(table)
	if len(mhz) == 0 {
		return 0, 0, 0, false
	}
	lo, hi = slices.Min(mhz), slices.Max(mhz)
	current = lo
	if star >= 0 {
		current = mhz[star]
	}
	return lo, hi, current, true
}

// PCIeGen is the generation of a link speed such as "32.0 GT/s PCIe", 0 when
// it is none.
func PCIeGen(speed string) uint32 {
	for gen, prefix := range []string{"2.5 ", "5.0 ", "8.0 ", "16.0 ", "32.0 ", "64.0 "} {
		if strings.HasPrefix(speed, prefix) {
			return uint32(gen + 1)
		}
	}
	return 0
}
