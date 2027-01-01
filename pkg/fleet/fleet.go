package fleet

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"unicode"

	"github.com/mesutoezdil/fake-gpu/pkg/profile"
)

var (
	ErrNotFound = errors.New("gpu not found")
	ErrCrashed  = errors.New("gpu is crashed; recover it first")
)

const (
	maxTempC = 200
	// maxValue bounds the other readings, so that none overflows when a file
	// or metric carries it in bytes, microwatts or hertz.
	maxValue = 1 << 30
)

// System is the node-level part of the API.
type System struct {
	Driver  string `json:"amdgpu_version"`
	ROCm    string `json:"rocm_version"`
	AMDSMI  string `json:"amdsmi_version"`
	Profile string `json:"profile_name"`
	Node    string `json:"node_name"`
}

// Summary is one entry of the profile selector.
type Summary struct {
	Slug         string `json:"slug"`
	Name         string `json:"name"`
	Architecture string `json:"architecture"`
	MemoryGB     int    `json:"memory_gb"`
	GPUs         int    `json:"gpu_count"`
	TDPW         int    `json:"tdp_w"`
}

// Fleet is every GPU of the node. All methods are safe for concurrent use
// and hand out copies.
type Fleet struct {
	operations sync.Mutex
	mu         sync.RWMutex
	gpus       []GPU
	hidden     []GPU  // cards behind virtual entries; the rendered tree shows them
	slug       string // running profile; a switched tray shows another
	sys        System
	profiles   map[string]*profile.Profile
	catalog    []Summary
	hipOn      bool           // libfakehip clients are tracked
	hip        map[int]uint64 // the memory they hold, in bytes by GPU, when last readable
}

// Serialize orders API requests and simulator writes across all surfaces.
func (f *Fleet) Serialize(do func()) {
	f.operations.Lock()
	defer f.operations.Unlock()
	do()
}

// New boots a fleet from the running profile, known under slug.
func New(p *profile.Profile, slug string) *Fleet {
	p = copyProfile(p)
	return &Fleet{
		gpus: FromProfile(p, slug),
		slug: slug,
		sys: System{
			Driver:  p.Software.Driver,
			ROCm:    p.Software.ROCm,
			AMDSMI:  p.Software.AMDSMI,
			Profile: p.Card.Name,
			Node:    "fake-gpu-node",
		},
		profiles: map[string]*profile.Profile{slug: p},
		catalog:  []Summary{},
	}
}

func copyProfile(p *profile.Profile) *profile.Profile {
	out := *p
	out.Devices = slices.Clone(p.Devices)
	out.Topology.RootComplexes = slices.Clone(p.Topology.RootComplexes)
	for i := range out.Topology.RootComplexes {
		out.Topology.RootComplexes[i].Devices = slices.Clone(p.Topology.RootComplexes[i].Devices)
	}
	return &out
}

// AddCatalog makes the profiles of c available for switching. The running
// profile keeps its slug: its startup partitioning stays what recovery and
// virtual partitions start from.
func (f *Fleet) AddCatalog(c *profile.Catalog) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, slug := range c.Slugs {
		p := c.Profiles[slug]
		if slug != f.slug {
			f.profiles[slug] = copyProfile(p)
		}
		summary := Summary{
			Slug:         slug,
			Name:         p.Card.Name,
			Architecture: p.Card.Architecture,
			MemoryGB:     int(p.Card.Memory.VRAM >> 30),
			GPUs:         len(p.Devices),
			TDPW:         int(p.Card.Power.MaxCap),
		}
		if i := slices.IndexFunc(f.catalog, func(s Summary) bool { return s.Slug == slug }); i >= 0 {
			f.catalog[i] = summary
		} else {
			f.catalog = append(f.catalog, summary)
		}
	}
}

// Catalog lists the switchable profiles.
func (f *Fleet) Catalog() []Summary {
	f.mu.RLock()
	defer f.mu.RUnlock()
	return append([]Summary(nil), f.catalog...)
}

// All returns every GPU and the node state.
func (f *Fleet) All() ([]GPU, System) {
	f.mu.RLock()
	defer f.mu.RUnlock()
	return append([]GPU(nil), f.gpus...), f.sys
}

// Get returns one GPU.
func (f *Fleet) Get(i int) (GPU, bool) {
	f.mu.RLock()
	defer f.mu.RUnlock()
	if i < 0 || i >= len(f.gpus) {
		return GPU{}, false
	}
	return f.gpus[i], true
}

// trackHIP switches on the counting of device memory that libfakehip clients
// hold, and sets what they hold now; nil keeps the last usage.
func (f *Fleet) trackHIP(usage map[int]uint64) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.hipOn = true
	if usage != nil {
		f.hip = usage
	}
}

// hold stacks the memory a HIP client holds on what was in use before it came,
// and drops it again when the client goes. Called with the lock held.
func (f *Fleet) hold(g *GPU) {
	if !f.hipOn || g.virtual {
		return
	}
	base := min(g.memoryBase, g.MemTotalMB)
	held := min(f.hip[g.Index]>>20, uint64(g.MemTotalMB-base))
	g.MemUsedMB = base + int(held)
}

// update applies change to GPU i under the lock and returns the result.
func (f *Fleet) update(i int, change func(*GPU) error) (GPU, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if i < 0 || i >= len(f.gpus) {
		return GPU{}, ErrNotFound
	}
	g := f.gpus[i]
	if err := change(&g); err != nil {
		return f.gpus[i], err
	}
	if g.Status != Crashed {
		// A change that resets the load must not drop what a client holds
		// until the next tick.
		f.hold(&g)
	}
	f.gpus[i] = g
	return g, nil
}

// fixed is the GPU without the fields Patch may change.
func (g GPU) fixed() GPU {
	g.Name, g.Status, g.Throttled = "", "", false
	g.Util, g.TargetUtil, g.MemUsedMB, g.MemTotalMB = 0, 0, 0, 0
	g.TempC, g.PowerW, g.PowerCapW, g.GFXClockMHz, g.MemClockMHz = 0, 0, 0, 0, 0
	g.ECCErrors, g.RetiredPages, g.memoryBase = 0, 0, 0
	return g
}

// Patch overwrites the fields a JSON object names. A value of the wrong
// type rejects the whole patch.
func (f *Fleet) Patch(i int, patch json.RawMessage) (GPU, error) {
	return f.update(i, func(g *GPU) error {
		old := *g
		if err := json.Unmarshal(patch, g); err != nil {
			return fmt.Errorf("invalid patch: %w", err)
		}
		if old.Status == Crashed && g.Status != Crashed {
			// The GPU comes back as Recover leaves it, then takes the patch.
			*g = old
			f.idle(g)
			json.Unmarshal(patch, g)
		}
		if g.fixed() != old.fixed() {
			return errors.New("identity, topology and profile of a GPU are read-only")
		}
		if g.Util < 0 || g.Util > 100 || g.TargetUtil < 0 || g.TargetUtil > 100 ||
			g.MemUsedMB < 0 || g.MemTotalMB < 0 || g.MemUsedMB > g.MemTotalMB ||
			g.PowerW < 0 || g.PowerCapW < 0 || g.TempC < 0 || g.TempC > maxTempC || g.GFXClockMHz < 0 || g.MemClockMHz < 0 ||
			max(g.MemTotalMB, g.PowerW, g.PowerCapW, g.GFXClockMHz, g.MemClockMHz, g.ECCErrors) > maxValue ||
			g.ECCErrors < 0 || g.RetiredPages < 0 || g.RetiredPages > 1024 {
			return errors.New("invalid GPU telemetry range")
		}
		if g.maxCapW > 0 && max(g.PowerW, g.PowerCapW) > g.maxCapW {
			return fmt.Errorf("power_w and power_cap_w cannot exceed the profile's %d W", g.maxCapW)
		}
		switch g.Status {
		case Healthy, Crashed, Overheating, ECCError, Throttling, PageRetired, XGMIDown:
		default:
			return fmt.Errorf("invalid GPU status: %s", g.Status)
		}
		// amd-smi and libamd_smi.so read the name as one line of at most 127 bytes.
		if g.Name == "" || len(g.Name) > 127 || strings.ContainsFunc(g.Name, unicode.IsControl) {
			return errors.New("invalid GPU name")
		}
		if g.MemUsedMB != old.MemUsedMB {
			g.memoryBase = g.MemUsedMB
		}
		if g.Status == Crashed {
			g.shutDown()
		}
		return nil
	})
}

// shutDown stops everything a crashed GPU no longer reports.
func (g *GPU) shutDown() {
	g.Util, g.TargetUtil, g.PowerW, g.GFXClockMHz, g.MemClockMHz, g.TempC = 0, 0, 0, 0, 0, 0
}

// idle is the state recovery returns a GPU to: its profile's defaults, or
// MI300X values for a GPU whose profile is unknown.
func (f *Fleet) idle(g *GPU) {
	f.unload(g)
	g.Status, g.TempC, g.MemClockMHz = Healthy, 49, 1300
	if p, ok := f.profiles[g.Profile]; ok {
		g.TempC, g.MemClockMHz = int(p.Card.Thermal.Edge), int(p.Card.Clocks.Mem)
	}
	g.ECCErrors, g.RetiredPages, g.Throttled = 0, 0, false
}

// unload takes the load off a GPU. Whatever fault it is in stays.
func (f *Fleet) unload(g *GPU) {
	power, gfx, used := 183, 500, 300
	if p, ok := f.profiles[g.Profile]; ok {
		power, gfx = int(p.Card.Power.Socket), int(p.Card.Clocks.GFX)
		used = int(p.Card.Memory.VRAMUsed / mib)
		if g.virtual {
			for _, m := range p.Card.ComputeModes() {
				if m.Name == g.Partition {
					power, used = power/m.Slices, used/m.Slices
					break
				}
			}
		}
	}
	g.Util, g.TargetUtil = 0, 0
	g.PowerW, g.GFXClockMHz, g.MemUsedMB, g.memoryBase = power, gfx, used, used
}

// Recover clears any fault and load.
func (f *Fleet) Recover(i int) (GPU, error) {
	return f.update(i, func(g *GPU) error { f.idle(g); return nil })
}

// Set puts GPU i into fault s whatever it is in, so repeating it changes
// nothing. n is the exact temperature, error count or page count of the
// faults that have one.
func (f *Fleet) Set(i int, s Status, n int) (GPU, error) {
	return f.update(i, func(g *GPU) error {
		if g.Status == Crashed && s != Crashed {
			return ErrCrashed
		}
		switch s {
		case Crashed:
			g.shutDown()
		case Overheating:
			g.TempC = clamp(n, 0, maxTempC)
		case ECCError:
			g.ECCErrors = clamp(n, 1, maxValue)
		case Throttling:
			g.Throttled = true
		case PageRetired:
			g.RetiredPages = clamp(n, 1, 1024)
		case XGMIDown:
		default:
			return fmt.Errorf("%q is not a fault", s)
		}
		g.Status = s
		return nil
	})
}

// Unload ends the load on a GPU and keeps its fault and counters. A crashed
// GPU carries no load.
func (f *Fleet) Unload(i int) (GPU, error) {
	return f.update(i, func(g *GPU) error {
		if g.Status != Crashed {
			f.unload(g)
		}
		return nil
	})
}

// toggle sets a fault, or recovers the GPU when it is already in it.
func (f *Fleet) toggle(i int, s Status, set func(*GPU)) (GPU, error) {
	return f.update(i, func(g *GPU) error {
		if g.Status == s {
			f.idle(g)
		} else {
			g.Status = s
			set(g)
		}
		return nil
	})
}

// toggleLive is toggle for faults a crashed GPU cannot take.
func (f *Fleet) toggleLive(i int, s Status, set func(*GPU)) (GPU, error) {
	return f.update(i, func(g *GPU) error {
		switch g.Status {
		case Crashed:
			return ErrCrashed
		case s:
			f.idle(g)
		default:
			g.Status = s
			set(g)
		}
		return nil
	})
}

// Crash takes the GPU off the bus.
func (f *Fleet) Crash(i int) (GPU, error) {
	return f.toggle(i, Crashed, (*GPU).shutDown)
}

// Busy sets util percent of load with mem percent of VRAM in use. A faulted
// GPU works on in its fault.
func (f *Fleet) Busy(i, util, mem int) (GPU, error) {
	return f.update(i, func(g *GPU) error {
		if g.Status == Crashed {
			return ErrCrashed
		}
		if util < 0 || util > 100 || mem < 0 || mem > 100 {
			return errors.New("util and mem must be between 0 and 100")
		}
		g.Util, g.TargetUtil = util, util
		g.MemUsedMB = g.MemTotalMB * mem / 100
		g.memoryBase = g.MemUsedMB
		watts, mhz := f.demand(g)
		g.PowerW, g.GFXClockMHz = int(watts), int(mhz)
		return nil
	})
}

// Overheat pins the temperature.
func (f *Fleet) Overheat(i, tempC int) (GPU, error) {
	if tempC < 0 || tempC > maxTempC {
		return GPU{}, errors.New("temperature must be between 0 and 200 C")
	}
	return f.toggleLive(i, Overheating, func(g *GPU) { g.TempC = tempC })
}

// ECC adds uncorrectable errors.
func (f *Fleet) ECC(i, count int) (GPU, error) {
	if count < 1 || count > maxValue {
		return GPU{}, fmt.Errorf("ECC error count must be between 1 and %d", maxValue)
	}
	return f.toggleLive(i, ECCError, func(g *GPU) { g.ECCErrors = min(g.ECCErrors+count, maxValue) })
}

// Throttle halves the power budget; the simulator keeps it down.
func (f *Fleet) Throttle(i int) (GPU, error) {
	return f.toggleLive(i, Throttling, func(g *GPU) { g.Throttled = true })
}

// RetirePages takes VRAM pages out of service. It is the handled outcome of
// a memory error, so the GPU keeps running.
func (f *Fleet) RetirePages(i, count int) (GPU, error) {
	return f.update(i, func(g *GPU) error {
		if g.Status == Crashed {
			return ErrCrashed
		}
		if g.Status == PageRetired {
			f.idle(g)
			return nil
		}
		if count < 1 || count > 1024-g.RetiredPages {
			return errors.New("retired pages cannot exceed 1024")
		}
		g.Status, g.RetiredPages = PageRetired, g.RetiredPages+count
		return nil
	})
}

// XGMIDown takes the GPU's xGMI links down.
func (f *Fleet) XGMIDown(i int) (GPU, error) {
	return f.toggleLive(i, XGMIDown, func(*GPU) {})
}

// Profile returns a known profile.
func (f *Fleet) Profile(slug string) (*profile.Profile, bool) {
	f.mu.RLock()
	defer f.mu.RUnlock()
	p, ok := f.profiles[slug]
	if !ok {
		return nil, false
	}
	return copyProfile(p), true
}

// Switch boots every GPU again from another profile.
func (f *Fleet) Switch(slug string) ([]GPU, *profile.Profile, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	p, ok := f.profiles[slug]
	if !ok {
		return nil, nil, false
	}
	f.gpus, f.hidden, f.slug = FromProfile(p, slug), nil, slug
	f.sys.Profile, f.sys.Driver, f.sys.ROCm, f.sys.AMDSMI = p.Card.Name, p.Software.Driver, p.Software.ROCm, p.Software.AMDSMI
	return append([]GPU(nil), f.gpus...), copyProfile(p), true
}
