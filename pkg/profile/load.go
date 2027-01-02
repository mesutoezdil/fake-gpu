package profile

import (
	"cmp"
	"errors"
	"fmt"
	"io"
	"os"
	"regexp"
	"slices"

	"gopkg.in/yaml.v3"
)

// Load reads one profile file and rejects anything the mock cannot render
// faithfully: unknown keys, missing essentials and inconsistent devices.
func Load(path string) (*Profile, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	dec := yaml.NewDecoder(f)
	dec.KnownFields(true)
	var p Profile
	if err := dec.Decode(&p); errors.Is(err, io.EOF) {
		return nil, fmt.Errorf("%s: the profile is empty", path)
	} else if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	if err := dec.Decode(new(yaml.Node)); !errors.Is(err, io.EOF) {
		return nil, fmt.Errorf("%s: want a single YAML document", path)
	}
	if err := p.Validate(); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return &p, nil
}

// UnmarshalYAML decodes a profile and fills in what the file leaves out. It
// takes a function, not a *yaml.Node, because Node.Decode would forget the
// decoder's KnownFields setting.
func (p *Profile) UnmarshalYAML(decode func(any) error) error {
	type plain Profile
	if err := decode((*plain)(p)); err != nil {
		return err
	}
	p.derive()
	return nil
}

// derive sets every zero field that follows from another one.
func (p *Profile) derive() {
	c := &p.Card
	c.Vendor = cmp.Or(c.Vendor, 0x1002)
	c.SubsystemVendor = cmp.Or(c.SubsystemVendor, c.Vendor)
	c.SubsystemDevice = cmp.Or(c.SubsystemDevice, c.Device)
	c.Compute.SIMDs = cmp.Or(c.Compute.SIMDs, c.Compute.CUs*c.Compute.SIMDPerCU)
	c.Compute.StreamProcessors = cmp.Or(c.Compute.StreamProcessors, c.Compute.CUs*c.Compute.Wavefront)
	c.Memory.VisibleVRAM = cmp.Or(c.Memory.VisibleVRAM, c.Memory.VRAM)
	c.Memory.MaxClockMHz = cmp.Or(c.Memory.MaxClockMHz, c.Clocks.MemMax)
	c.Power.DefaultCap = cmp.Or(c.Power.DefaultCap, c.Power.MaxCap)
	c.Clocks.GFX = cmp.Or(c.Clocks.GFX, c.Clocks.GFXMin)
	c.Clocks.Mem = cmp.Or(c.Clocks.Mem, c.Clocks.MemMin)
	c.PCIe.Gen = cmp.Or(c.PCIe.Gen, c.PCIe.MaxGen)
	c.PCIe.Width = cmp.Or(c.PCIe.Width, c.PCIe.MaxWidth)
	c.Partition.Compute = cmp.Or(c.Partition.Compute, "SPX")
	c.Partition.Memory = cmp.Or(c.Partition.Memory, "NPS1")

	if len(p.Devices) == 0 {
		for _, rc := range p.Topology.RootComplexes {
			for _, bdf := range rc.Devices {
				p.Devices = append(p.Devices, Device{Index: len(p.Devices), BDF: bdf})
			}
		}
	}
	perHive := int(p.XGMI.GPUsPerHive)
	hive, hiveErr := ParseID(p.XGMI.Hive)
	for i := range p.Devices {
		d := &p.Devices[i]
		d.RenderMinor = cmp.Or(d.RenderMinor, 128+i)
		// Synthetic, and different for every model and card.
		d.UniqueID = cmp.Or(d.UniqueID, fmt.Sprintf("0xfa4e%04x%08x", c.Device, i+1))
		d.UUID = cmp.Or(d.UUID, uuid(c.Device, d.UniqueID, 0xff))
		if p.XGMI.Hive == "" {
			continue
		}
		slot := i
		if perHive > 0 && hiveErr == nil {
			d.Hive = cmp.Or(d.Hive, fmt.Sprint(hive+uint64(i/perHive)))
			slot = i % perHive
		}
		// The driver's own node_id when no firmware assigns one.
		d.XGMIID = cmp.Or(d.XGMIID, fmt.Sprint(slot+16))
	}
	if p.XGMI.Hive != "" {
		p.XGMI.LinkType = cmp.Or(p.XGMI.LinkType, 11) // HSA_IOLINKTYPE_XGMI
	}
}

// uuid builds the ID AMD SMI reports for a GPU: device ID and unique ID
// packed into a version 1 UUID. AMD SMI always sets function to 0xff; the
// mock puts the slice there for partitions, whose IDs would clash otherwise.
func uuid(device uint32, uniqueID string, function uint8) string {
	id, _ := ParseID(uniqueID) // Validate reports a malformed one
	return fmt.Sprintf("%02x%02x%04x-0000-1000-80%02x-%012x",
		id>>56, function, uint16(device), uint8(id>>48), id&(1<<48-1))
}

// Addresses and root names become path components, so nothing else may pass.
// Domains above ffff exist behind Intel VMD.
var (
	validBDF  = regexp.MustCompile(`^[0-9a-f]{4,8}:[0-9a-f]{2}:[01][0-9a-f]\.[0-7]$`)
	validRoot = regexp.MustCompile(`^pci[0-9a-f]{4,8}:[0-9a-f]{2}$`)
)

// Validate reports every inconsistency at once. A zero power cap passes: it
// is what capture-profile finds on integrated and on suspended GPUs.
func (p *Profile) Validate() error {
	var errs []error
	bad := func(format string, args ...any) { errs = append(errs, fmt.Errorf(format, args...)) }
	c := &p.Card

	if p.Mode != "" && !p.WSL() {
		bad("mode %q is not %q; leave it out for a native node", p.Mode, ModeWSL)
	}
	if p.WSL() && len(p.Devices) != 1 {
		bad("mode wsl: /dev/dxg shows one card, the profile lists %d", len(p.Devices))
	}
	if p.WSL() && p.XGMI.Hive != "" {
		bad("mode wsl: a guest has no xGMI hive")
	}
	if c.Name == "" {
		bad("device_defaults.name is missing")
	}
	if c.Memory.VRAM == 0 {
		bad("memory.vram_size_bytes is missing")
	}
	if c.Memory.VRAMUsed > c.Memory.VRAM {
		bad("memory.vram_used_bytes %d exceeds vram_size_bytes %d", c.Memory.VRAMUsed, c.Memory.VRAM)
	}
	if c.Compute.SIMDs == 0 {
		bad("compute needs simd_count, or cu_count and simd_per_cu")
	}
	if w := c.Power; w.MaxCap > 0 && (w.DefaultCap > w.MaxCap || w.MinCap > w.MaxCap) {
		bad("power: default cap %d W and min cap %d W must not exceed max_power_cap_w %d", w.DefaultCap, w.MinCap, w.MaxCap)
	}
	if !slices.Contains([]string{"SPX", "DPX", "TPX", "QPX", "CPX"}, c.Partition.Compute) {
		bad("partition.mode %q is not SPX, DPX, TPX, QPX or CPX", c.Partition.Compute)
	}
	if !slices.Contains([]string{"NPS1", "NPS2", "NPS4", "NPS8"}, c.Partition.Memory) {
		bad("partition.nps_mode %q is not NPS1, NPS2, NPS4 or NPS8", c.Partition.Memory)
	}
	if _, err := ParseID(p.XGMI.Hive); err != nil {
		bad("xgmi.hive_id: %w", err)
	}
	if n := int(p.XGMI.GPUsPerHive); n > 0 && (p.XGMI.Hive == "" || len(p.Devices)%n != 0) {
		bad("xgmi.gpus_per_hive %d needs a hive_id and must divide the %d devices", n, len(p.Devices))
	}
	if links := p.XGMI.Links; len(links) > 0 {
		size := int(p.XGMI.GPUsPerHive)
		if size == 0 {
			size = len(p.Devices)
		}
		for _, l := range links {
			if l.A < 0 || l.B < 0 || l.A >= size || l.B >= size || l.A == l.B || l.Count < 1 {
				bad("xgmi.links: %+v must join two different cards of a hive of %d with at least one link", l, size)
			}
		}
		if dist := xgmiHops(links, 0); len(dist) != size {
			bad("xgmi.links leave cards of the hive without a route")
		}
	}

	behind := map[string]int{} // address -> root complexes listing it
	seen := map[string]bool{}
	once := func(what string, v any) {
		key := fmt.Sprint(what, " ", v)
		if seen[key] {
			bad("duplicate %s", key)
		}
		seen[key] = true
	}
	for _, rc := range p.Topology.RootComplexes {
		once("root complex", rc.ID)
		if !validRoot.MatchString(rc.ID) {
			bad("root complex id %q: want the form pci0000:00", rc.ID)
		}
		if rc.NUMA < -1 {
			bad("root complex %s: numa_node %d is below -1, the value for no NUMA affinity", rc.ID, rc.NUMA)
		}
		if rc.NUMA >= len(p.Topology.RootComplexes) {
			bad("root complex %s: numa_node %d needs more root complexes: the host has at most one NUMA node per root complex (%d)", rc.ID, rc.NUMA, len(p.Topology.RootComplexes))
		}
		for _, bdf := range rc.Devices {
			behind[bdf]++
		}
	}
	if len(p.Devices) == 0 {
		bad("no devices: list addresses under pcie_topology.root_complexes")
	}
	owner := map[uint64]string{} // unique ID -> address without the function
	for i, d := range p.Devices {
		if d.Index != i {
			bad("device %d has index %d: indexes must count up from 0", i, d.Index)
		}
		if d.Slice != 0 {
			bad("device %d: partition_index is set at startup and must be 0 here", i)
		}
		if !validBDF.MatchString(d.BDF) {
			bad("device %d: pci_bdf %q: want lowercase domain:bus:device.function, like 0000:03:00.0", i, d.BDF)
			continue
		}
		if n := behind[d.BDF]; n != 1 {
			bad("device %d: %s is listed under %d root complexes, want 1", i, d.BDF, n)
		}
		once("pci_bdf", d.BDF)
		once("uuid", d.UUID)
		once("drm_render_minor", d.RenderMinor)
		if d.RenderMinor < 128 {
			bad("device %d: drm_render_minor %d is below 128", i, d.RenderMinor)
		}
		if _, err := ParseID(d.Hive); err != nil {
			bad("device %d: xgmi_hive_id: %w", i, err)
		}
		// Partitions of one card share its unique ID and differ in function.
		id, err := ParseID(d.UniqueID)
		slot := d.BDF[:len(d.BDF)-2]
		if err != nil {
			bad("device %d: unique_id: %w", i, err)
		} else if o, ok := owner[id]; ok && id != 0 && o != slot {
			bad("device %d: unique_id %s belongs to %s already", i, d.UniqueID, o)
		}
		owner[id] = slot
		delete(behind, d.BDF)
	}
	for bdf := range behind {
		bad("root complex address %q has no device", bdf)
	}
	return errors.Join(errs...)
}
