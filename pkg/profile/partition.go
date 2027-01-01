package profile

import (
	"fmt"
	"strings"
)

// startupModes is the number of schedulable compute partitions per card for each
// startup mode. Only MI300X DPX (with NPS2 memory) is modelled beyond SPX.
var startupModes = map[string]int{"SPX": 1, "DPX": 2}

// MemoryPartition is the memory mode a card runs in when its compute mode is
// mode and nothing else chose one: DPX on MI300X takes NPS2, the rest keep base.
func MemoryPartition(mode, base string) string {
	if mode == "DPX" {
		return "NPS2"
	}
	return base
}

// Partition returns the profile a node reports when its cards boot in mode.
//
// In DPX every card becomes two DRM/KFD devices: they keep the card's PCI
// address and unique ID, because AMD's discovery finds the parent of each
// amdgpu_xcp platform device through them, and get their own index, render
// minor and UUID. Capacity is split evenly; the power caps stay those of the socket. This is what discovery and
// allocation see; there is no execution or isolation behind it.
func Partition(p *Profile, mode string) (*Profile, error) {
	mode = strings.ToUpper(mode)
	n, ok := startupModes[mode]
	if !ok {
		return nil, fmt.Errorf("invalid partition mode %q: use SPX or DPX", mode)
	}
	if n > 1 && !strings.Contains(p.Card.Name, "MI300X") {
		return nil, fmt.Errorf("schedulable partitions currently support MI300X only")
	}
	return Split(p, mode, n)
}

// Split is Partition for any mode of Card.ComputeModes: n devices of each
// card, for a node that changes its mode while it runs.
func Split(p *Profile, mode string, n int) (*Profile, error) {
	if p.Card.Partition.Compute != "SPX" {
		return nil, fmt.Errorf("partition input must be a physical SPX profile")
	}
	if n < 1 {
		return nil, fmt.Errorf("cannot split a card into %d", n)
	}
	out := *p
	out.Devices = append([]Device(nil), p.Devices...)
	out.Card.Partition.Compute = mode
	if n == 1 {
		return &out, nil
	}
	c := &out.Card
	c.Partition.Memory = MemoryPartition(mode, c.Partition.Memory)
	c.Memory.VRAM /= uint64(n)
	c.Memory.VRAMUsed /= uint64(n)
	c.Memory.VisibleVRAM /= uint64(n)
	c.Compute.CUs /= uint32(n)
	c.Compute.SIMDs /= uint32(n)
	c.Compute.StreamProcessors /= uint32(n)
	c.Compute.Arrays /= uint32(n)
	// KFD hands each node its share of the SDMA engines and calls the first
	// two PCIe engines, the rest xGMI (kfd_get_num_sdma_engines).
	sdma := (c.Compute.SDMAEngines + c.Compute.SDMAXGMIEngines) / uint32(n)
	c.Compute.SDMAEngines = min(sdma, 2)
	c.Compute.SDMAXGMIEngines = sdma - c.Compute.SDMAEngines
	c.Compute.XCCs /= uint32(n)
	c.Power.Socket /= uint32(n)

	out.Devices = make([]Device, 0, n*len(p.Devices))
	for _, card := range p.Devices {
		for s := range n {
			d := card
			d.Index = len(out.Devices)
			d.RenderMinor = 128 + d.Index
			d.Slice = s
			d.UUID = uuid(c.Device, card.UniqueID, uint8(s))
			out.Devices = append(out.Devices, d)
		}
	}
	return &out, nil
}

// ComputeMode is a compute partition mode and the devices it makes of a card.
type ComputeMode struct {
	Name   string
	Slices int
}

// ComputeModes lists the modes amdgpu accepts for the card's XCC count, by
// the rules of __is_valid_mode in aqua_vanjaram.c. Cards with one XCC, such
// as MI210 and MI250X, cannot be partitioned.
func (c *Card) ComputeModes() []ComputeMode {
	n := int(c.Compute.XCCs) * max(startupModes[c.Partition.Compute], 1) // Partition splits the XCCs
	modes := []ComputeMode{{"SPX", 1}}
	if n <= 1 {
		return modes
	}
	if n%4 == 0 {
		modes = append(modes, ComputeMode{"DPX", 2})
	}
	if n%3 == 0 {
		modes = append(modes, ComputeMode{"TPX", 3})
	}
	if n/4 >= 2 {
		modes = append(modes, ComputeMode{"QPX", 4})
	}
	return append(modes, ComputeMode{"CPX", n})
}

// MemoryModes are the memory modes a compute mode runs with, by
// __aqua_vanjaram_get_px_mode_info. gfx950 (MI350 series) adds NPS2 to QPX
// and CPX.
func MemoryModes(mode string, gfx950 bool) []string {
	switch mode {
	case "SPX":
		return []string{"NPS1"}
	case "DPX":
		return []string{"NPS1", "NPS2"}
	}
	if gfx950 {
		return []string{"NPS1", "NPS4", "NPS2"}
	}
	return []string{"NPS1", "NPS4"}
}
