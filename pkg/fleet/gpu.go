// Package fleet is the runtime state of a node's mock GPUs: what the API
// serves and changes, what the simulator drives, and what the renderers
// write out. It knows nothing about files or HTTP.
package fleet

import "github.com/mesutoezdil/fake-gpu/pkg/profile"

// Status is the fault a GPU is in; only one at a time.
type Status string

const (
	Healthy     Status = "healthy"
	Crashed     Status = "crashed"
	Overheating Status = "overheating"
	ECCError    Status = "ecc_error"
	Throttling  Status = "throttling"
	PageRetired Status = "page_retired"
	XGMIDown    Status = "xgmi_link_down"
)

// GPU is one card, or one partition of a card, as the API reports it. The
// JSON names are the API contract.
type GPU struct {
	DeviceID        uint32 `json:"-"`
	ComputeUnits    uint32 `json:"-"`
	CardCUs         uint32 `json:"-"` // of the whole card, which libdrm reports on every partition
	CardVRAMMB      int    `json:"-"`
	CardXCCs        uint32 `json:"-"`
	GFXTarget       uint32 `json:"-"`
	RenderMinor     int    `json:"-"`
	GFXMaxMHz       uint32 `json:"-"`
	MemMaxMHz       uint32 `json:"-"`
	GFXMinMHz       uint32 `json:"-"`
	MemMinMHz       uint32 `json:"-"`
	VisibleVRAM     uint64 `json:"-"` // bytes
	GTT             uint64 `json:"-"` // bytes
	VRAMType        string `json:"-"`
	VRAMBitWidth    uint32 `json:"-"` // of the whole card
	CounterKHz      uint32 `json:"-"`
	L2KiB           uint32 `json:"-"`
	PCIeGen         uint32 `json:"-"`
	PCIeMaxGen      uint32 `json:"-"`
	PCIeWidth       uint32 `json:"-"`
	PCIeMaxWidth    uint32 `json:"-"`
	SubsystemVendor uint32 `json:"-"`
	SubsystemDevice uint32 `json:"-"`
	UniqueID        uint64 `json:"-"` // of the card; its slices share it
	Driver          string `json:"-"` // amdgpu version
	Hive            string `json:"-"` // xGMI hive ID, empty for none
	virtual         bool
	memoryBase      int
	maxCapW         int    // the profile's highest power cap; 0 when unknown
	Slice           int    `json:"partition_index"`
	MemoryPartition string `json:"memory_partition"`
	Index           int    `json:"index"`
	UUID            string `json:"uuid"`
	Name            string `json:"name"`
	BDF             string `json:"pci_bdf"`
	NUMA            int    `json:"numa_node"`
	Architecture    string `json:"architecture"`
	Status          Status `json:"status"`
	TempC           int    `json:"temperature_c"`
	PowerW          int    `json:"power_w"`
	PowerCapW       int    `json:"power_cap_w"`
	Util            int    `json:"utilization_pct"`
	TargetUtil      int    `json:"target_utilization_pct"` // 0: no sustained load
	MemUsedMB       int    `json:"memory_used_mb"`
	MemTotalMB      int    `json:"memory_total_mb"`
	ECCErrors       int    `json:"ecc_errors"`
	RetiredPages    int    `json:"retired_pages"`
	Throttled       bool   `json:"throttled"`
	GFXClockMHz     int    `json:"clock_gfx_mhz"`
	MemClockMHz     int    `json:"clock_mem_mhz"`
	Partition       string `json:"partition"`
	Profile         string `json:"profile_slug"`
}

// Virtual marks dashboard entries that must not alter physical surfaces.
func (g *GPU) Virtual() bool { return g.virtual }

const mib = 1 << 20

func defaultCap(c profile.Card) uint32 {
	if c.Power.DefaultCap != 0 {
		return c.Power.DefaultCap
	}
	return c.Power.MaxCap
}

// FromProfile returns the GPUs a profile boots with, all healthy and idle.
func FromProfile(p *profile.Profile, slug string) []GPU {
	c := p.Card
	gpus := make([]GPU, len(p.Devices))
	for i, d := range p.Devices {
		unique, _ := profile.ParseID(d.UniqueID) // 0 is "none"; the renderer rejects a malformed one
		parts := 0                               // the partitions of this card share its address
		for _, o := range p.Devices {
			if o.BDF == d.BDF {
				parts++
			}
		}
		gpus[i] = GPU{
			DeviceID:        c.Device,
			ComputeUnits:    c.Compute.CUs,
			CardCUs:         c.Compute.CUs * uint32(parts),
			CardVRAMMB:      int(c.Memory.VRAM/mib) * parts,
			CardXCCs:        c.Compute.XCCs * uint32(parts),
			GFXTarget:       c.GFXTarget,
			RenderMinor:     d.RenderMinor,
			GFXMaxMHz:       c.Clocks.GFXMax,
			MemMaxMHz:       c.Clocks.MemMax,
			GFXMinMHz:       c.Clocks.GFXMin,
			MemMinMHz:       c.Clocks.MemMin,
			VisibleVRAM:     c.Memory.VisibleVRAM,
			GTT:             c.Memory.GTT,
			VRAMType:        c.Memory.Type,
			VRAMBitWidth:    c.Memory.BusWidth,
			CounterKHz:      c.Clocks.CounterKHz,
			L2KiB:           c.Compute.L2KiB,
			PCIeGen:         c.PCIe.Gen,
			PCIeMaxGen:      c.PCIe.MaxGen,
			PCIeWidth:       c.PCIe.Width,
			PCIeMaxWidth:    c.PCIe.MaxWidth,
			SubsystemVendor: c.SubsystemVendor,
			SubsystemDevice: c.SubsystemDevice,
			UniqueID:        unique,
			Driver:          p.Software.Driver,
			Hive:            p.HiveID(d),
			memoryBase:      int(c.Memory.VRAMUsed / mib),
			Index:           d.Index,
			Slice:           d.Slice,
			MemoryPartition: c.Partition.Memory,
			UUID:            d.UUID,
			Name:            c.Name,
			BDF:             d.BDF,
			NUMA:            p.NUMA(d.BDF),
			Architecture:    c.Architecture,
			Status:          Healthy,
			TempC:           int(c.Thermal.Edge),
			PowerW:          int(c.Power.Socket),
			PowerCapW:       int(defaultCap(c)),
			maxCapW:         int(c.Power.MaxCap),
			Util:            int(c.Utilization.GFX),
			MemUsedMB:       int(c.Memory.VRAMUsed / mib),
			MemTotalMB:      int(c.Memory.VRAM / mib),
			ECCErrors:       int(c.ECC.Uncorrectable),
			GFXClockMHz:     int(c.Clocks.GFX),
			MemClockMHz:     int(c.Clocks.Mem),
			Partition:       c.Partition.Compute,
			Profile:         slug,
		}
	}
	return gpus
}

// MemOutsideHIP is the VRAM in use that no HIP client holds, in MiB.
func (g *GPU) MemOutsideHIP() int { return g.memoryBase }
