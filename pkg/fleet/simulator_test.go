package fleet

import (
	"math/rand"
	"os"
	"path/filepath"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
)

func seeded(f *Fleet) *Simulator {
	s := NewSimulator(f)
	s.Rand = rand.New(rand.NewSource(1))
	return s
}

func steps(s *Simulator, n int) {
	for range n {
		s.Step()
	}
}

func TestTelemetryFollowsLoad(t *testing.T) {
	f, _ := mi300x(t)
	s := seeded(f)
	must(t)(f.Busy(0, 90, 50))
	steps(s, 200)
	busy, _ := f.Get(0)
	idle, _ := f.Get(1)
	if busy.PowerW < 2*idle.PowerW || busy.TempC < idle.TempC+10 {
		t.Fatalf("load does not drive telemetry: busy %d W %d C, idle %d W %d C", busy.PowerW, busy.TempC, idle.PowerW, idle.TempC)
	}
	if busy.Throttled || busy.GFXClockMHz < 1800 {
		t.Fatalf("busy GPU throttled without cause: %+v", busy)
	}

	must(t)(f.Throttle(0))
	steps(s, 200)
	throttled, _ := f.Get(0)
	if !throttled.Throttled || throttled.PowerW > busy.PowerCapW/2+5 || throttled.GFXClockMHz >= 1800 {
		t.Fatalf("throttling has no effect: %+v", throttled)
	}

	// Past the junction limit a GPU throttles itself.
	must(t)(f.Overheat(1, 105))
	steps(s, 50)
	if hot, _ := f.Get(1); !hot.Throttled || hot.TempC != 105 {
		t.Fatalf("overheating GPU not throttled: %+v", hot)
	}

	// A crashed GPU stays dark.
	must(t)(f.Crash(2))
	steps(s, 20)
	if dead, _ := f.Get(2); dead.PowerW != 0 || dead.Util != 0 || dead.GFXClockMHz != 0 {
		t.Fatalf("crashed GPU draws power: %+v", dead)
	}
}

func TestTelemetrySpansTheProfileRange(t *testing.T) {
	c := profiles(t)
	for _, slug := range c.Slugs {
		p := c.Profiles[slug]
		if len(p.Devices) < 2 {
			continue // the test compares a busy card with an idle one
		}
		f := New(p, slug)
		s := seeded(f)
		must(t)(f.Busy(0, 100, 50))
		lo, hi, idlest := 1<<30, 0, 1<<30
		for range 300 {
			s.Step()
			busy, _ := f.Get(0)
			idle, _ := f.Get(1)
			lo, hi, idlest = min(lo, idle.GFXClockMHz), max(hi, busy.GFXClockMHz), min(idlest, idle.PowerW)
		}
		if clocks := p.Card.Clocks; lo < int(clocks.GFXMin) || hi != int(clocks.GFXMax) {
			t.Errorf("%s: clock runs from %d to %d MHz, want %d to %d", slug, lo, hi, clocks.GFXMin, clocks.GFXMax)
		}
		if socket := int(p.Card.Power.Socket); idlest < socket-6 {
			t.Errorf("%s: idle draw fell to %d W from %d W", slug, idlest, socket)
		}
	}
}

// The files describe whole cards, so those keep ticking behind a view of
// partitions or of another model.
func TestCardsTickBehindVirtualEntries(t *testing.T) {
	f, _ := mi300x(t)
	s := seeded(f)
	for name, view := range map[string]func(){
		"partitions":           func() { f.SetMode("CPX") },
		"tray":                 func() { f.SwitchTray(0, "mi210") },
		"tray of partitions":   func() { f.SetMode("CPX"); f.SwitchTray(0, "mi210") },
		"tray switched twice":  func() { f.SwitchTray(0, "mi210"); f.SwitchTray(0, "mi250x") },
		"partitions and whole": func() { f.SetMode("CPX"); f.SetMode("SPX") },
		"profile switch":       func() { f.SetMode("CPX"); f.Switch("mi300x") },
	} {
		f.Switch("mi300x")
		must(t)(f.Crash(4))
		view()
		seen := map[int]int{}
		s.OnTick = func(g *GPU) {
			if !g.Virtual() {
				seen[g.Index]++
				if g.Status != Healthy || g.Profile != "mi300x" {
					t.Errorf("%s: card %d is %s on %s", name, g.Index, g.Status, g.Profile)
				}
			}
		}
		s.Step()
		if len(seen) != 8 || seen[4] != 1 {
			t.Errorf("%s: ticks per card %v", name, seen)
		}
	}
}

func TestBusyHoldsRequestedLoad(t *testing.T) {
	f, _ := mi300x(t)
	s := seeded(f)
	must(t)(f.Busy(0, 95, 70))
	for i := range 2000 {
		s.Step()
		if g, _ := f.Get(0); g.Util < 92 || g.Util > 98 {
			t.Fatalf("tick %d: utilization %d left the 95%% target", i, g.Util)
		}
	}
	must(t)(f.Recover(0))
	s.Step()
	if g, _ := f.Get(0); g.TargetUtil != 0 || g.Util >= 8 {
		t.Fatalf("idle left load behind: %+v", g)
	}
}

func TestHIPClientMemoryCountsAsVRAM(t *testing.T) {
	f, _ := mi300x(t)
	root := t.TempDir()
	s := seeded(f)
	s.TrackHIP(root)
	s.Step()
	before, _ := f.Get(0)
	if err := os.MkdirAll(filepath.Join(root, "hip"), 0o755); err != nil {
		t.Fatal(err)
	}
	// A live client holds a lock on its file; a dead one left it unlocked.
	live, err := os.OpenFile(filepath.Join(root, "hip/host-100"), os.O_RDWR|os.O_CREATE, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	if err := syscall.Flock(int(live.Fd()), syscall.LOCK_EX); err != nil {
		t.Fatal(err)
	}
	live.WriteString("0 68719476736\n2 1073741824\nnot a line\n-1 5\n")
	dead := filepath.Join(root, "hip/host-200")
	if err := os.WriteFile(dead, []byte("0 34359738368\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	s.Step()
	g0, _ := f.Get(0)
	g2, _ := f.Get(2)
	if g0.MemUsedMB != before.MemUsedMB+65536 || g2.MemUsedMB != before.MemUsedMB+1024 {
		t.Fatalf("VRAM in use: GPU 0 %d MB, GPU 2 %d MB, baseline %d MB", g0.MemUsedMB, g2.MemUsedMB, before.MemUsedMB)
	}
	if _, err := os.Stat(dead); err == nil {
		t.Fatal("the file of a dead client was kept")
	}

	live.Close() // the client exits and its lock goes with it
	s.Step()
	if g0, _ = f.Get(0); g0.MemUsedMB != before.MemUsedMB {
		t.Fatalf("VRAM not released: %d MB, baseline %d MB", g0.MemUsedMB, before.MemUsedMB)
	}
}

func TestStartStop(t *testing.T) {
	f, _ := mi300x(t)
	s := NewSimulator(f)
	var ticks atomic.Int64
	s.OnTick = func(g *GPU) {
		if g.Index == 0 {
			ticks.Add(1)
		}
	}
	began := time.Now()
	s.Start(time.Millisecond)
	s.Start(time.Millisecond) // a second start is a no-op
	deadline := began.Add(5 * time.Second)
	for ticks.Load() < 3 {
		if time.Now().After(deadline) {
			t.Fatal("simulator does not tick")
		}
		time.Sleep(time.Millisecond)
	}
	// Watch for as long as it took to tick three times, ten times over, and for
	// at least 20 ms: a tick that still comes after Stop shows up in that time.
	window := max(10*time.Since(began), 20*time.Millisecond)
	s.Stop()
	s.Stop()
	stopped := ticks.Load()
	for end := time.Now().Add(window); time.Now().Before(end); time.Sleep(time.Millisecond) {
		if ticks.Load() > stopped+1 {
			t.Fatal("simulator ticks after Stop")
		}
	}
}

func TestHIPMemoryTracksCurrentBaseline(t *testing.T) {
	f, _ := mi300x(t)
	s := seeded(f)
	s.TrackHIP(t.TempDir())
	f.trackHIP(map[int]uint64{0: 64 << 20})
	must(t)(f.Busy(0, 90, 90))
	// The reset of a recovery or of the end of a workload lease keeps what the
	// client holds at once, not from the next tick on.
	if g, _ := f.Get(0); g.MemUsedMB != g.MemTotalMB*90/100+64 {
		t.Fatalf("busy dropped the client's memory: %+v", g)
	}
	must(t)(f.Recover(0))
	if g, _ := f.Get(0); g.MemUsedMB != 364 {
		t.Fatalf("recovery restored stale baseline: %+v", g)
	}
	must(t)(f.Busy(0, 90, 0))
	if g, err := f.Unload(0); err != nil || g.MemUsedMB != 364 {
		t.Fatalf("unload dropped the client's memory: %+v, %v", g, err)
	}
	f.Switch("mi210")
	f.trackHIP(map[int]uint64{})
	s.Step()
	if g := f.gpus[0]; g.MemUsedMB != g.MemOutsideHIP() || g.MemUsedMB > g.MemTotalMB {
		t.Fatalf("free restored old profile memory: %+v", g)
	}
}

func TestHIPClientsCannotStallATick(t *testing.T) {
	for name, block := range map[string]func(dir string) error{
		"held lock": func(dir string) error {
			lock, err := os.OpenFile(filepath.Join(dir, ".lock"), os.O_RDWR|os.O_CREATE, 0o666)
			if err != nil {
				return err
			}

			t.Cleanup(func() { lock.Close() })
			return syscall.Flock(int(lock.Fd()), syscall.LOCK_EX)
		},
		"fifo as lock":   func(dir string) error { return syscall.Mkfifo(filepath.Join(dir, ".lock"), 0o666) },
		"fifo as client": func(dir string) error { return syscall.Mkfifo(filepath.Join(dir, "host-1"), 0o666) },
	} {
		t.Run(name, func(t *testing.T) {
			f, _ := mi300x(t)
			root := t.TempDir()
			dir := filepath.Join(root, "hip")
			if err := os.MkdirAll(dir, 0o755); err != nil {
				t.Fatal(err)
			}
			s := seeded(f)
			s.TrackHIP(root)
			client, err := os.Create(filepath.Join(dir, "host-2"))
			if err != nil {
				t.Fatal(err)
			}
			defer client.Close()
			if err := syscall.Flock(int(client.Fd()), syscall.LOCK_EX); err != nil {
				t.Fatal(err)
			}
			client.WriteString("0 1073741824\n")
			s.Step()
			before, _ := f.Get(0)
			if err := block(dir); err != nil {
				t.Fatal(err)
			}
			done := make(chan struct{})
			go func() { s.Step(); close(done) }()
			select {
			case <-done:
			case <-time.After(2 * time.Second):
				t.Fatal("the tick waits on a client")
			}
			if after, _ := f.Get(0); after.MemUsedMB != before.MemUsedMB || after.MemUsedMB < 1024 {
				t.Fatalf("VRAM in use went from %d to %d MB", before.MemUsedMB, after.MemUsedMB)
			}
		})
	}
}

func TestTrackHIPConcurrentWithTicks(t *testing.T) {
	f, _ := mi300x(t)
	s := seeded(f)
	root := t.TempDir()
	done := make(chan struct{})
	go func() {
		defer close(done)
		for range 100 {
			s.Step()
		}
	}()
	for range 100 {
		s.TrackHIP(root)
		s.TrackHIP("")
	}
	<-done
}

func TestTelemetryUsesActivePowerCapAndThermalThreshold(t *testing.T) {
	p := profiles(t).Profiles["mi300x"]
	p.Card.Power.DefaultCap = 600
	p.Card.Thermal.Slowdown = 110
	f := New(p, "mi300x")
	s := seeded(f)
	s.Step()
	if g, _ := f.Get(0); g.PowerW < int(p.Card.Power.Socket)-5 {
		t.Fatalf("idle power changed with the active cap: %+v", g)
	}
	must(t)(f.Overheat(0, 105))
	s.Step()
	if g, _ := f.Get(0); g.Throttled {
		t.Fatal("throttled below the profile threshold")
	}
	must(t)(f.Set(0, Overheating, 110))
	s.Step()
	if g, _ := f.Get(0); !g.Throttled {
		t.Fatal("did not throttle at the profile threshold")
	}
}
