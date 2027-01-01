package fleet

import (
	"math"
	"math/rand"
	"sync"
	"time"
)

// Thermal model. Real cards differ by cooler and airflow; tune here.
const (
	ambientC       = 35.0 // inlet air
	fullLoadRiseC  = 55.0 // rise above ambient at the power cap
	thermalAlpha   = 0.15 // share of the gap to steady state closed per tick
	throttleTempC  = 100  // junction limit that forces throttling
	throttleFactor = 0.5  // power budget and clock multiplier while throttled
	loadJitterPct  = 3    // utilization wobble around a held target
)

// Simulator derives telemetry from load once per tick: utilization sets
// power, power sets the temperature the GPU drifts toward, and throttling
// cuts both.
type Simulator struct {
	fleet *Fleet
	// Rand drives the noise; replace it before Start for a fixed sequence.
	Rand *rand.Rand
	// OnTick sees every GPU after each tick, under the fleet lock, so writes
	// it makes are ordered with the API's.
	OnTick func(*GPU)

	hipRoot string         // state directory of libfakehip clients; empty: off
	hip     map[int]uint64 // their last readable usage; only Step touches it

	mu   sync.Mutex
	stop chan struct{}
}

// NewSimulator drives f.
func NewSimulator(f *Fleet) *Simulator {
	return &Simulator{fleet: f, Rand: rand.New(rand.NewSource(time.Now().UnixNano()))}
}

// TrackHIP counts device memory libfakehip clients hold under root as used VRAM.
func (s *Simulator) TrackHIP(root string) {
	s.fleet.Serialize(func() {
		s.hipRoot, s.hip = root, nil
	})
}

// Start ticks every interval until Stop. Starting twice is a no-op.
func (s *Simulator) Start(interval time.Duration) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.stop != nil {
		return
	}
	s.stop = make(chan struct{})
	go func(stop <-chan struct{}) {
		t := time.NewTicker(interval)
		defer t.Stop()
		for {
			select {
			case <-stop:
				return
			case <-t.C:
				s.Step()
			}
		}
	}(s.stop)
}

// Stop ends the ticks.
func (s *Simulator) Stop() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.stop != nil {
		close(s.stop)
		s.stop = nil
	}
}

// Step runs one tick.
func (s *Simulator) Step() {
	s.fleet.Serialize(func() {
		if s.hipRoot != "" {
			if usage, ok := ReadHIPUsage(s.hipRoot); ok {
				s.hip = usage
			}
		}
		s.step()
	})
}

func (s *Simulator) step() {
	f := s.fleet
	f.mu.Lock()
	defer f.mu.Unlock()
	all := make([]*GPU, 0, len(f.gpus)+len(f.hidden))
	for i := range f.gpus {
		all = append(all, &f.gpus[i])
	}
	for i := range f.hidden {
		all = append(all, &f.hidden[i])
	}
	for _, g := range all {
		if g.Status != Crashed {
			s.hold(g, s.hip)
			s.load(g)
			if g.PowerCapW > 0 {
				s.power(g, f)
			}
		}
	}
	if s.OnTick != nil {
		for _, g := range all {
			s.OnTick(g)
		}
	}
}

// hold stacks memory a HIP client holds on what was in use before it came,
// and drops it again when the client goes.
func (s *Simulator) hold(g *GPU, hip map[int]uint64) {
	if s.hipRoot == "" || g.virtual {
		return
	}
	base := min(g.memoryBase, g.MemTotalMB)
	held := min(hip[g.Index]>>20, uint64(g.MemTotalMB-base))
	g.MemUsedMB = base + int(held)
}

// load sets utilization, the input everything else follows: a held target
// with jitter, background noise on an idle healthy GPU, otherwise the value
// as written.
func (s *Simulator) load(g *GPU) {
	switch {
	case g.TargetUtil > 0:
		g.Util = clamp(g.TargetUtil+s.Rand.Intn(2*loadJitterPct+1)-loadJitterPct, 0, 100)
	case g.Util < 8 && g.Status == Healthy:
		g.Util = s.Rand.Intn(8)
	}
}

// demand is the power draw and graphics clock of a GPU at its utilization:
// from the profile's idle draw to the cap, and across its clock range.
func (f *Fleet) demand(g *GPU) (watts, mhz float64) {
	idle, low, high := 0.25, 500.0, 2100.0 // about an MI300X
	if p, ok := f.profiles[g.Profile]; ok {
		c := p.Card
		if cap := defaultCap(c); cap > 0 {
			idle = float64(c.Power.Socket) / float64(cap)
		}
		low, high = float64(c.Clocks.GFXMin), float64(c.Clocks.GFXMax)
	}
	load := float64(g.Util) / 100
	watts, mhz = float64(g.PowerCapW)*(idle+(1-idle)*load), low+(high-low)*load
	if g.Throttled {
		watts, mhz = watts*throttleFactor, mhz*throttleFactor
	}
	return watts, mhz
}

// power derives power, temperature and clock from utilization.
func (s *Simulator) power(g *GPU, f *Fleet) {
	// A GPU throttles on request, or by itself at the junction limit.
	threshold := throttleTempC
	if p, ok := f.profiles[g.Profile]; ok && p.Card.Thermal.Slowdown > 0 {
		threshold = int(p.Card.Thermal.Slowdown)
	}
	g.Throttled = g.Status == Throttling || g.TempC >= threshold
	watts, mhz := f.demand(g)
	g.PowerW = clamp(int(watts)+s.Rand.Intn(11)-5, 0, g.PowerCapW)
	g.GFXClockMHz = int(mhz)

	// Temperature chases the steady state of the current draw, so a load
	// change shows up with thermal lag.
	if g.Status != Overheating {
		target := ambientC + fullLoadRiseC*float64(g.PowerW)/float64(g.PowerCapW)
		gap := target - float64(g.TempC)
		step := gap * thermalAlpha
		if math.Abs(step) < 1 && math.Abs(gap) >= 1 {
			step = math.Copysign(1, step)
		}
		g.TempC = clamp(int(math.Round(float64(g.TempC)+step))+s.Rand.Intn(3)-1, 30, 110)
	}
}

func clamp(v, lo, hi int) int { return max(lo, min(v, hi)) }
