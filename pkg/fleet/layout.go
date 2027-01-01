package fleet

import (
	"fmt"
	"slices"

	"github.com/mesutoezdil/fake-gpu/pkg/profile"
)

// Tray is one server tray of the rack the console draws.
type Tray struct {
	Index   int    `json:"index"`
	First   int    `json:"start_gpu"`
	Last    int    `json:"end_gpu"`
	GPUs    int    `json:"gpu_count"`
	Profile string `json:"profile_slug"`
	Name    string `json:"profile_name"`
}

// TraySize is the GPUs per tray: an OAM baseboard holds eight, smaller
// fleets come as trays of four.
func TraySize(gpus int) int {
	if gpus >= 8 {
		return 8
	}
	return 4
}

// oam models sit on a fixed eight-GPU baseboard that cannot be split.
var oam = map[string]bool{
	"AMD Instinct MI250X": true,
	"AMD Instinct MI300X": true,
	"AMD Instinct MI325X": true,
	"AMD Instinct MI350X": true,
	"AMD Instinct MI355X": true,
}

// Splittable reports whether trays of this model may run different profiles.
func Splittable(model string) bool { return !oam[model] }

// Trays lists the trays and the profile each runs.
func (f *Fleet) Trays() []Tray {
	f.mu.RLock()
	defer f.mu.RUnlock()
	size := TraySize(len(f.gpus))
	trays := make([]Tray, 0, (len(f.gpus)+size-1)/size)
	for first := 0; first < len(f.gpus); first += size {
		last := min(first+size, len(f.gpus)) - 1
		trays = append(trays, Tray{
			Index: first / size, First: first, Last: last, GPUs: last - first + 1,
			Profile: f.gpus[first].Profile, Name: f.gpus[first].Name,
		})
	}
	return trays
}

// SwitchTray moves the tray holding GPU i to another profile. Only the
// API state changes: the rendered tree keeps the running profile, whose cards
// go on in the background, healthy and idle.
func (f *Fleet) SwitchTray(i int, slug string) ([]GPU, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	p, ok := f.profiles[slug]
	if i < 0 || i >= len(f.gpus) || !ok {
		return nil, false
	}
	size := TraySize(len(f.gpus))
	first := i / size * size
	last := min(first+size, len(f.gpus))
	c := p.Card
	cards := FromProfile(f.profiles[f.slug], f.slug)
	for j := first; j < last; j++ {
		g := &f.gpus[j]
		if !g.virtual {
			f.hidden = append(f.hidden, cards[j])
		}
		g.PCIeGen, g.PCIeMaxGen, g.PCIeWidth, g.PCIeMaxWidth = c.PCIe.Gen, c.PCIe.MaxGen, c.PCIe.Width, c.PCIe.MaxWidth
		g.DeviceID, g.ComputeUnits, g.GFXTarget = c.Device, c.Compute.CUs, c.GFXTarget
		g.CardCUs, g.CardVRAMMB, g.CardXCCs = c.Compute.CUs, int(c.Memory.VRAM/mib), c.Compute.XCCs
		g.GFXMaxMHz, g.MemMaxMHz = c.Clocks.GFXMax, c.Clocks.MemMax
		g.Name, g.Architecture, g.Partition, g.Profile = c.Name, c.Architecture, c.Partition.Compute, slug
		g.MemoryPartition = c.Partition.Memory
		g.PowerCapW, g.PowerW = int(defaultCap(c)), int(c.Power.Socket)
		g.maxCapW = int(c.Power.MaxCap)
		g.MemTotalMB, g.MemUsedMB = int(c.Memory.VRAM/mib), int(c.Memory.VRAMUsed/mib)
		g.memoryBase, g.virtual = g.MemUsedMB, true
		g.TempC, g.GFXClockMHz, g.MemClockMHz = int(c.Thermal.Edge), int(c.Clocks.GFX), int(c.Clocks.Mem)
		g.Status, g.ECCErrors, g.RetiredPages, g.Throttled = Healthy, 0, 0, false
		g.Util, g.TargetUtil = 0, 0
	}
	return append([]GPU(nil), f.gpus[first:last]...), true
}

// Mode is a compute partition mode of the console's virtual model.
type Mode struct {
	Name        string `json:"mode"`
	Slices      int    `json:"partitions"`
	Description string `json:"description"`
}

var modeText = map[string]string{
	"SPX": "Single partition: the whole GPU",
	"DPX": "Two partitions",
	"TPX": "Three partitions",
	"QPX": "Four partitions",
	"CPX": "One partition per XCD",
}

// Modes are the compute partition modes the running model has.
func (f *Fleet) Modes() []Mode {
	f.mu.RLock()
	defer f.mu.RUnlock()
	return f.modes()
}

func (f *Fleet) modes() []Mode {
	var out []Mode
	if p, ok := f.profiles[f.slug]; ok {
		for _, m := range p.Card.ComputeModes() {
			out = append(out, Mode{m.Name, m.Slices, modeText[m.Name]})
		}
	}
	return out
}

// SetMode shows every card as the partitions of a mode, and reports false for
// one the running model does not have. It is display state: the entries are
// derived from the running profile each time, so modes never compound, and
// nothing schedulable changes. The rendered tree goes on showing the whole
// cards, healthy and idle.
func (f *Fleet) SetMode(name string) (Mode, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	modes := f.modes()
	i := slices.IndexFunc(modes, func(m Mode) bool { return m.Name == name })
	if i < 0 {
		return Mode{}, false
	}
	m, p := modes[i], f.profiles[f.slug]
	cards := FromProfile(p, f.slug)
	n := m.Slices
	gpus := make([]GPU, 0, n*len(cards))
	for _, card := range cards {
		for s := range n {
			g := card
			g.Partition = m.Name
			g.Slice = s
			if n > 1 {
				g.virtual = true
				g.Index = len(gpus)
				g.UUID = fmt.Sprintf("%s-part%d", card.UUID, s)
				g.MemTotalMB, g.MemUsedMB = card.MemTotalMB/n, card.MemUsedMB/n
				g.memoryBase = g.MemUsedMB
				g.PowerW = card.PowerW / n // the cap stays the socket's
				g.ComputeUnits = card.ComputeUnits / uint32(n)
				g.RenderMinor = 128 + g.Index
				g.MemoryPartition = profile.MemoryPartition(m.Name, card.MemoryPartition)
			}
			gpus = append(gpus, g)
		}
	}
	f.gpus, f.hidden = gpus, nil
	if n > 1 {
		f.hidden = cards
	}
	return m, true
}
