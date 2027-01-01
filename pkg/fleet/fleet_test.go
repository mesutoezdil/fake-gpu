package fleet

import (
	"encoding/json"
	"errors"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/mesutoezdil/fake-gpu/pkg/profile"
	"gopkg.in/yaml.v3"
)

func profiles(t *testing.T) *profile.Catalog {
	t.Helper()
	c, err := profile.LoadDir("../../profiles")
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func mi300x(t *testing.T) (*Fleet, *profile.Profile) {
	t.Helper()
	c := profiles(t)
	f := New(c.Profiles["mi300x"], "mi300x")
	f.AddCatalog(c)
	return f, c.Profiles["mi300x"]
}

func must(t *testing.T) func(GPU, error) GPU {
	return func(g GPU, err error) GPU {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
		return g
	}
}

func TestBootState(t *testing.T) {
	f, p := mi300x(t)
	gpus, sys := f.All()
	if len(gpus) != 8 || sys.Profile != p.Card.Name || sys.Driver != p.Software.Driver || sys.Node != "fake-gpu-node" {
		t.Fatalf("%d GPUs, %+v", len(gpus), sys)
	}
	g := gpus[2]
	if g.Status != Healthy || g.BDF != p.Devices[2].BDF || g.NUMA != p.NUMA(g.BDF) || g.MemTotalMB != int(p.Card.Memory.VRAM>>20) || g.Profile != "mi300x" {
		t.Fatalf("%+v", g)
	}
	if _, ok := f.Get(8); ok {
		t.Fatal("GPU 8 of 8")
	}
	if _, ok := f.Get(-1); ok {
		t.Fatal("GPU -1")
	}
}

func TestFaultsToggle(t *testing.T) {
	f, p := mi300x(t)
	ok := must(t)
	idle := func(g GPU) bool {
		return g.Status == Healthy && g.Util == 0 && g.ECCErrors == 0 && g.RetiredPages == 0 && !g.Throttled &&
			g.TempC == int(p.Card.Thermal.Edge) && g.PowerW == int(p.Card.Power.Socket)
	}
	for _, step := range []struct {
		name string
		do   func() (GPU, error)
		want func(GPU) bool
	}{
		{"crash", func() (GPU, error) { return f.Crash(0) }, func(g GPU) bool { return g.Status == Crashed && g.PowerW == 0 && g.GFXClockMHz == 0 }},
		{"crash again recovers", func() (GPU, error) { return f.Crash(0) }, idle},
		{"overheat", func() (GPU, error) { return f.Overheat(0, 99) }, func(g GPU) bool { return g.Status == Overheating && g.TempC == 99 }},
		{"overheat again recovers", func() (GPU, error) { return f.Overheat(0, 99) }, idle},
		{"ecc", func() (GPU, error) { return f.ECC(0, 3) }, func(g GPU) bool { return g.Status == ECCError && g.ECCErrors == 3 }},
		{"ecc again recovers", func() (GPU, error) { return f.ECC(0, 3) }, idle},
		{"throttle", func() (GPU, error) { return f.Throttle(0) }, func(g GPU) bool { return g.Status == Throttling && g.Throttled }},
		{"retire after throttle", func() (GPU, error) { return f.RetirePages(0, 5) }, func(g GPU) bool { return g.Status == PageRetired && g.RetiredPages == 5 && g.Throttled }},
		{"recover", func() (GPU, error) { return f.Recover(0) }, idle},
		{"xgmi", func() (GPU, error) { return f.XGMIDown(0) }, func(g GPU) bool { return g.Status == XGMIDown }},
		{"xgmi again recovers", func() (GPU, error) { return f.XGMIDown(0) }, idle},
	} {
		if g := ok(step.do()); !step.want(g) {
			t.Fatalf("%s: %+v", step.name, g)
		}
	}
}

func TestSetIsRepeatable(t *testing.T) {
	f, _ := mi300x(t)
	for _, want := range []GPU{
		{Status: Overheating, TempC: 99}, {Status: ECCError, ECCErrors: 3}, {Status: Throttling},
		{Status: PageRetired, RetiredPages: 4}, {Status: XGMIDown}, {Status: Crashed},
	} {
		n := want.TempC + want.ECCErrors + want.RetiredPages
		must(t)(f.Recover(0))
		first := must(t)(f.Set(0, want.Status, n))
		if first.Status != want.Status || want.TempC != 0 && first.TempC != want.TempC || first.ECCErrors != want.ECCErrors || first.RetiredPages != want.RetiredPages {
			t.Fatalf("%s: %+v", want.Status, first)
		}
		if again := must(t)(f.Set(0, want.Status, n)); again != first {
			t.Fatalf("%s again: %+v", want.Status, again)
		}
	}
	if _, err := f.Set(0, Throttling, 0); !errors.Is(err, ErrCrashed) {
		t.Fatal(err)
	}
	if _, err := f.Set(1, Healthy, 0); err == nil {
		t.Fatal("healthy is not a fault")
	}
}

func TestCrashedGPURefusesFaults(t *testing.T) {
	f, _ := mi300x(t)
	must(t)(f.Crash(1))
	for name, do := range map[string]func() (GPU, error){
		"busy":     func() (GPU, error) { return f.Busy(1, 90, 50) },
		"overheat": func() (GPU, error) { return f.Overheat(1, 105) },
		"ecc":      func() (GPU, error) { return f.ECC(1, 2) },
		"throttle": func() (GPU, error) { return f.Throttle(1) },
		"retire":   func() (GPU, error) { return f.RetirePages(1, 1) },
		"xgmi":     func() (GPU, error) { return f.XGMIDown(1) },
	} {
		g, err := do()
		if !errors.Is(err, ErrCrashed) || g.Status != Crashed {
			t.Fatalf("%s on a crashed GPU: %v %+v", name, err, g)
		}
	}
	if _, err := f.Throttle(99); !errors.Is(err, ErrNotFound) {
		t.Fatal(err)
	}
}

func TestBusyUpdatesAndScales(t *testing.T) {
	f, p := mi300x(t)
	idle, limit, clocks := int(p.Card.Power.Socket), int(p.Card.Power.MaxCap), p.Card.Clocks
	g := must(t)(f.Busy(2, 40, 10))
	if g.Util != 40 || g.TargetUtil != 40 || g.MemUsedMB != g.MemTotalMB/10 || g.PowerW != idle+(limit-idle)*40/100 ||
		g.GFXClockMHz != int(clocks.GFXMin+(clocks.GFXMax-clocks.GFXMin)*40/100) {
		t.Fatalf("busy: %+v", g)
	}
	for _, util := range []int{60, 60, 95, 20, 0} {
		g = must(t)(f.Busy(2, util, 70))
		if g.Util != util || g.TargetUtil != util || g.MemUsedMB != g.MemTotalMB*70/100 {
			t.Fatalf("busy util=%d: %+v", util, g)
		}
	}
}

func TestLoadKeepsFaults(t *testing.T) {
	f, _ := mi300x(t)
	ok := must(t)
	ok(f.Overheat(0, 105))
	ok(f.XGMIDown(1))
	ok(f.ECC(2, 7))
	ok(f.RetirePages(3, 2))
	sim := seeded(f)
	for name, load := range map[string]func(int) (GPU, error){
		"busy":   func(i int) (GPU, error) { return f.Busy(i, 60, 40) },
		"unload": f.Unload,
	} {
		for i, want := range []GPU{
			{Status: Overheating, TempC: 105},
			{Status: XGMIDown},
			{Status: ECCError, ECCErrors: 7},
			{Status: PageRetired, RetiredPages: 2},
		} {
			g := ok(load(i))
			if g.Status != want.Status || g.ECCErrors != want.ECCErrors || g.RetiredPages != want.RetiredPages {
				t.Fatalf("%s lost the fault of GPU %d: %+v", name, i, g)
			}
			sim.Step()
			if g, _ := f.Get(i); want.TempC != 0 && g.TempC != want.TempC {
				t.Fatalf("%s unpinned the temperature: %+v", name, g)
			}
		}
	}
	if g := ok(f.Unload(2)); g.TargetUtil != 0 || g.MemUsedMB != 300 {
		t.Fatalf("load left behind: %+v", g)
	}
	ok(f.Crash(4))
	if g := ok(f.Unload(4)); g.Status != Crashed || g.PowerW != 0 {
		t.Fatalf("unload woke a crashed GPU: %+v", g)
	}
}

func TestBusyRejectsInvalidPercentages(t *testing.T) {
	f, _ := mi300x(t)
	before, _ := f.Get(0)
	for _, values := range [][2]int{{-1, 50}, {101, 50}, {50, -1}, {50, 101}} {
		if _, err := f.Busy(0, values[0], values[1]); err == nil {
			t.Fatalf("accepted percentages %v", values)
		}
		if after, _ := f.Get(0); after != before {
			t.Fatal("invalid load changed the card")
		}
	}
}

func TestRetirementLimitAndTemperatureValidation(t *testing.T) {
	f, _ := mi300x(t)
	must(t)(f.RetirePages(0, 1024))
	if g := must(t)(f.RetirePages(0, 1)); g.Status != Healthy || g.RetiredPages != 0 {
		t.Fatalf("a second call recovers at the limit too: %+v", g)
	}
	must(t)(f.RetirePages(0, 1024))
	must(t)(f.Throttle(0))
	if _, err := f.RetirePages(0, 1); err == nil {
		t.Fatal("retirement exceeded the sysfs page limit")
	}
	for _, temp := range []int{-1, 201} {
		if _, err := f.Overheat(0, temp); err == nil {
			t.Fatalf("accepted temperature %d", temp)
		}
	}
}

func TestECCCountStaysInRange(t *testing.T) {
	f, _ := mi300x(t)
	must(t)(f.ECC(0, maxValue))
	must(t)(f.Throttle(0))
	if g := must(t)(f.ECC(0, maxValue)); g.ECCErrors != maxValue {
		t.Fatalf("%d errors", g.ECCErrors)
	}
	must(t)(f.Patch(0, json.RawMessage(`{"temperature_c":60}`)))
	for _, count := range []int{0, -1, maxValue + 1} {
		if _, err := f.ECC(1, count); err == nil {
			t.Fatalf("accepted %d errors", count)
		}
	}
}

func TestPatchRejectsInvalidStateAtomically(t *testing.T) {
	f, _ := mi300x(t)
	before, _ := f.Get(0)
	for _, patch := range []string{
		`{"index":1}`, `{"PCI_BDF":"dead:00:00.0"}`, `{"UUID":"x"}`, `{"Partition":"CPX"}`, `{"Profile_slug":"zzz"}`,
		`{"NUMA_node":7}`, `{"Memory_Partition":"NPS4"}`, `{"Partition_index":3}`, `{"Architecture":"x"}`, `{"status":"unknown"}`, `{"utilization_pct":101}`,
		`{"target_utilization_pct":-1}`, `{"memory_used_mb":-1}`,
		`{"memory_total_mb":1}`, `{"ecc_errors":-1}`, `{"retired_pages":-1}`,
		`{"name":""}`, `{"name":"a\nb"}`, `{"name":"` + strings.Repeat("x", 128) + `"}`,
		`{"temperature_c":201}`, `{"memory_total_mb":9000000000000000000}`, `{"power_w":9000000000000}`,
		`{"temperature_c":60,"power_w":-1}`, `{"clock_gfx_mhz":-1}`,
	} {
		if _, err := f.Patch(0, json.RawMessage(patch)); err == nil {
			t.Fatalf("accepted %s", patch)
		}
		if after, _ := f.Get(0); after != before {
			t.Fatalf("rejected patch changed state: %+v", after)
		}
	}
}

func TestPatch(t *testing.T) {
	f, _ := mi300x(t)
	g := must(t)(f.Patch(4, json.RawMessage(`{"temperature_c":77,"status":"throttling","throttled":true}`)))
	if g.TempC != 77 || g.Status != Throttling || !g.Throttled || g.Index != 4 {
		t.Fatalf("%+v", g)
	}
	if _, err := f.Patch(4, json.RawMessage(`{"temperature_c":"hot","power_w":1}`)); err == nil {
		t.Fatal("a mistyped field was accepted")
	}
	if g, _ := f.Get(4); g.PowerW == 1 || g.TempC != 77 {
		t.Fatalf("a rejected patch changed the GPU: %+v", g)
	}
	// The API's own answer is a valid patch.
	same, _ := json.Marshal(g)
	if again := must(t)(f.Patch(4, same)); again != g {
		t.Fatalf("%+v, want %+v", again, g)
	}
	if _, err := f.Patch(40, json.RawMessage(`{}`)); !errors.Is(err, ErrNotFound) {
		t.Fatal(err)
	}
}

func TestPatchedCrashIsACrash(t *testing.T) {
	f, p := mi300x(t)
	must(t)(f.Busy(0, 90, 50))
	must(t)(f.Patch(0, json.RawMessage(`{"status":"crashed"}`)))
	seeded(f).Step()
	if g, _ := f.Get(0); g.Status != Crashed || g.Util != 0 || g.TargetUtil != 0 || g.PowerW != 0 || g.GFXClockMHz != 0 {
		t.Fatalf("crashed GPU still runs: %+v", g)
	}
	g := must(t)(f.Patch(0, json.RawMessage(`{"status":"healthy","temperature_c":60}`)))
	if g.TempC != 60 || g.MemClockMHz != int(p.Card.Clocks.Mem) || g.PowerW == 0 {
		t.Fatalf("recovered GPU is still off: %+v", g)
	}
}

// Recovery returns to the profile the node booted, so a DPX slice goes back
// to half a card, not to a whole one from the catalog file.
func TestRecoveryUsesTheRunningProfile(t *testing.T) {
	c := profiles(t)
	dpx, err := profile.Partition(c.Profiles["mi300x"], "DPX")
	if err != nil {
		t.Fatal(err)
	}
	f := New(dpx, "mi300x")
	f.AddCatalog(c)
	g := must(t)(f.Recover(1))
	if g.PowerW != int(dpx.Card.Power.Socket) || g.MemUsedMB != int(dpx.Card.Memory.VRAMUsed>>20) {
		t.Fatalf("recovered to %d W, %d MB; DPX idles at %d W, %d MB", g.PowerW, g.MemUsedMB, dpx.Card.Power.Socket, dpx.Card.Memory.VRAMUsed>>20)
	}
	if cat := f.Catalog(); len(cat) != 7 || cat[3].Slug != "mi300x" || cat[3].GPUs != 8 || cat[3].MemoryGB != 192 || cat[3].TDPW != 750 {
		t.Fatalf("catalog %+v", cat)
	}

	// A GPU whose profile is unknown recovers to MI300X values.
	f.mu.Lock()
	f.gpus[0].Profile = "gone"
	f.mu.Unlock()
	if g := must(t)(f.Recover(0)); g.TempC != 49 || g.PowerW != 183 || g.MemUsedMB != 300 {
		t.Fatalf("%+v", g)
	}
}

func TestSwitch(t *testing.T) {
	f, _ := mi300x(t)
	gpus, p, ok := f.Switch("mi250x")
	if !ok || len(gpus) != 16 || p.Card.Name != "AMD Instinct MI250X" {
		t.Fatalf("%d GPUs, %v", len(gpus), ok)
	}
	if _, sys := f.All(); sys.Profile != p.Card.Name || sys.Driver != p.Software.Driver || sys.AMDSMI != p.Software.AMDSMI {
		t.Fatalf("%+v", sys)
	}
	if _, _, ok := f.Switch("nope"); ok {
		t.Fatal("unknown profile")
	}
}

func TestTrays(t *testing.T) {
	c := profiles(t)
	f := New(c.Profiles["mi250x"], "mi250x")
	f.AddCatalog(c)
	trays := f.Trays()
	if len(trays) != 2 || trays[1].First != 8 || trays[1].Last != 15 || trays[1].GPUs != 8 {
		t.Fatalf("%+v", trays)
	}
	tray, ok := f.SwitchTray(9, "mi210")
	if !ok || len(tray) != 8 || tray[0].Index != 8 || tray[0].Name != "AMD Instinct MI210" || tray[0].Profile != "mi210" {
		t.Fatalf("%+v", tray)
	}
	if trays = f.Trays(); trays[0].Profile != "mi250x" || trays[1].Profile != "mi210" {
		t.Fatalf("%+v", trays)
	}
	if _, ok := f.SwitchTray(16, "mi210"); ok {
		t.Fatal("GPU 16 of 16")
	}
	if _, ok := f.SwitchTray(0, "nope"); ok {
		t.Fatal("unknown profile")
	}
	if TraySize(4) != 4 || TraySize(8) != 8 || TraySize(16) != 8 {
		t.Fatal("tray size")
	}
	if Splittable("AMD Instinct MI300X") || Splittable("AMD Instinct MI250X") || !Splittable("AMD Instinct MI210") {
		t.Fatal("OAM baseboards cannot be split")
	}
}

// Virtual partitions are derived from the boot profile every time, so modes
// never compound and every entry keeps its card's PCI identity.
func TestModes(t *testing.T) {
	f, p := mi300x(t)
	for _, name := range []string{"DPX", "CPX", "QPX", "SPX", "CPX", "SPX"} {
		m, ok := f.SetMode(name)
		if !ok {
			t.Fatal(name)
		}
		gpus, _ := f.All()
		if len(gpus) != 8*m.Slices {
			t.Fatalf("%s: %d entries", name, len(gpus))
		}
		uuids := map[string]bool{}
		for i, g := range gpus {
			if g.Index != i || g.Partition != name || g.BDF != p.Devices[i/m.Slices].BDF || uuids[g.UUID] ||
				g.MemTotalMB != int(p.Card.Memory.VRAM>>20)/m.Slices || g.Slice != i%m.Slices {
				t.Fatalf("%s entry %d: %+v", name, i, g)
			}
			uuids[g.UUID] = true
		}
	}
	empty := &Fleet{}
	empty.SetMode("CPX")
	if gpus, _ := empty.All(); len(gpus) != 0 || len(empty.Trays()) != 0 {
		t.Fatal("an empty fleet grew entries")
	}
}

// A mode shares out the card: the partitions add up to it, follow the startup
// partitioning in memory mode and render minors, and keep the socket's power cap.
func TestModesSplitTheCard(t *testing.T) {
	for slug, p := range profiles(t).Profiles {
		f := New(p, slug)
		for _, m := range f.Modes() {
			f.SetMode(m.Name)
			gpus, _ := f.All()
			whole := FromProfile(p, slug)
			for c := range whole {
				var cus uint32
				for _, g := range gpus[c*m.Slices : (c+1)*m.Slices] {
					cus += g.ComputeUnits
					if g.PowerCapW != whole[c].PowerCapW || g.PCIeGen != p.Card.PCIe.Gen {
						t.Errorf("%s %s: cap %d gen %d", slug, m.Name, g.PowerCapW, g.PCIeGen)
					}
					if m.Slices > 1 && g.RenderMinor != 128+g.Index {
						t.Errorf("%s %s gpu%d: render minor %d", slug, m.Name, g.Index, g.RenderMinor)
					}
				}
				if cus != p.Card.Compute.CUs {
					t.Errorf("%s %s: %d CUs in card %d, want %d", slug, m.Name, cus, c, p.Card.Compute.CUs)
				}
			}
		}
	}
	f, p := mi300x(t)
	dpx, err := profile.Partition(p, "DPX")
	if err != nil {
		t.Fatal(err)
	}
	f.SetMode("DPX")
	if g, _ := f.Get(1); g.MemoryPartition != dpx.Card.Partition.Memory || g.MemoryPartition != "NPS2" {
		t.Errorf("DPX memory mode %s, want %s", g.MemoryPartition, dpx.Card.Partition.Memory)
	}
	f.SetMode("CPX")
	if g, _ := f.Get(1); g.MemoryPartition != p.Card.Partition.Memory {
		t.Errorf("CPX memory mode %s", g.MemoryPartition)
	}
}

// What a card can be split into follows from its XCCs.
func TestModesFollowTheModel(t *testing.T) {
	for slug, want := range map[string]string{"mi210": "SPX", "mi300a": "SPX TPX CPX", "mi300x": "SPX DPX QPX CPX"} {
		p := profiles(t).Profiles[slug]
		f := New(p, slug)
		var names []string
		for _, m := range f.Modes() {
			names = append(names, m.Name)
		}
		if got := strings.Join(names, " "); got != want {
			t.Errorf("%s offers %s, want %s", slug, got, want)
		}
		for _, name := range []string{"DPX", "TPX", "CPX", "spx", ""} {
			_, ok := f.SetMode(name)
			if gpus, _ := f.All(); ok != slices.Contains(names, name) || !ok && gpus[0].Partition == name {
				t.Errorf("%s accepted %q: %v", slug, name, ok)
			}
		}
	}
	f := New(profiles(t).Profiles["mi300a"], "mi300a")
	f.SetMode("CPX")
	if gpus, _ := f.All(); len(gpus) != 4*6 {
		t.Errorf("CPX makes %d of 4 MI300A", len(gpus))
	}
}

func TestModeAfterTraySwitchKeepsTheRunningProfile(t *testing.T) {
	c := profiles(t)
	f := New(c.Profiles["mi210"], "mi210")
	f.AddCatalog(c)
	f.SwitchTray(0, "mi250x")
	f.SetMode("SPX")
	gpus, _ := f.All()
	if len(gpus) != 8 || gpus[0].Profile != "mi210" || gpus[0].Virtual() {
		t.Fatalf("%d GPUs, first %+v", len(gpus), gpus[0])
	}
}

func TestProfileOwnership(t *testing.T) {
	c := profiles(t)
	p := c.Profiles["mi300x"]
	want := p.Card
	bdf := p.Devices[0].BDF
	rootDevice := p.Topology.RootComplexes[0].Devices[0]
	f := New(p, "mi300x")
	p.Card.Name, p.Devices[0].BDF, p.Topology.RootComplexes[0].Devices[0] = "changed", "changed", "changed"
	stored, _ := f.Profile("mi300x")
	if stored.Card != want || stored.Devices[0].BDF != bdf || stored.Topology.RootComplexes[0].Devices[0] != rootDevice {
		t.Fatal("fleet retained the caller's profile")
	}
	stored.Card.Name, stored.Devices[0].BDF, stored.Topology.RootComplexes[0].Devices[0] = "changed", "changed", "changed"
	gpus, returned, _ := f.Switch("mi300x")
	if gpus[0].Name != want.Name || gpus[0].BDF != bdf || returned.Topology.RootComplexes[0].Devices[0] != rootDevice {
		t.Fatal("profile lookup exposed fleet state")
	}
	returned.Card.Name = "changed"
	again, _ := f.Profile("mi300x")
	if again.Card.Name != want.Name {
		t.Fatal("switch exposed fleet state")
	}
	f.AddCatalog(c)
	c.Profiles["mi210"].Devices[0].BDF = "changed"
	if gpus, _, _ := f.Switch("mi210"); gpus[0].BDF == "changed" {
		t.Fatal("catalog retained the caller's profile")
	}
}

func TestCatalogRegistrationUpdatesWithoutDuplicates(t *testing.T) {
	f, _ := mi300x(t)
	c := profiles(t)
	c.Profiles["mi210"].Card.Power.MaxCap = 275
	f.AddCatalog(c)
	got := f.Catalog()
	if len(got) != len(c.Slugs) {
		t.Fatalf("catalog has %d entries", len(got))
	}
	if got[0].Slug != "mi210" || got[0].TDPW != 275 {
		t.Fatalf("catalog did not refresh: %+v", got[0])
	}
}

func TestBootUsesActiveCapAndECCCounts(t *testing.T) {
	p := profiles(t).Profiles["mi300x"]
	p.Card.Power.DefaultCap = 600
	p.Card.ECC.Uncorrectable = 3
	g, _ := New(p, "mi300x").Get(0)
	if g.PowerCapW != 600 || g.ECCErrors != 3 {
		t.Fatalf("boot state: %+v", g)
	}
}

func TestVirtualRecoveryKeepsSliceDefaults(t *testing.T) {
	f, p := mi300x(t)
	for _, name := range []string{"DPX", "QPX", "CPX"} {
		m, _ := f.SetMode(name)
		must(t)(f.Crash(1))
		g := must(t)(f.Recover(1))
		if g.PowerW != int(p.Card.Power.Socket)/m.Slices ||
			g.MemUsedMB != int(p.Card.Memory.VRAMUsed/mib)/m.Slices ||
			g.MemOutsideHIP() != g.MemUsedMB || g.PowerW > g.PowerCapW {
			t.Fatalf("%s recovery: %+v", name, g)
		}
	}
}

func TestTraySwitchUpdatesMemoryPartitionAndCap(t *testing.T) {
	f, _ := mi300x(t)
	p := profiles(t).Profiles["mi300x"]
	p.Card.Partition.Memory = "NPS4"
	p.Card.Power.DefaultCap = 600
	f.AddCatalog(&profile.Catalog{Slugs: []string{"custom"}, Profiles: map[string]*profile.Profile{"custom": p}})
	gpus, ok := f.SwitchTray(0, "custom")
	if !ok || gpus[0].MemoryPartition != "NPS4" || gpus[0].PowerCapW != 600 {
		t.Fatalf("tray switch: %+v, %v", gpus, ok)
	}
}

func TestFaultScenarioCrashRecovery(t *testing.T) {
	data, err := os.ReadFile("../../examples/scenarios/faults.yaml")
	if err != nil {
		t.Fatal(err)
	}
	var sc struct {
		Steps []struct {
			GPU int    `yaml:"gpu"`
			Do  string `yaml:"do"`
		} `yaml:"steps"`
	}
	if err := yaml.Unmarshal(data, &sc); err != nil {
		t.Fatal(err)
	}
	f, _ := mi300x(t)
	crashed, recovered := false, false
	for _, st := range sc.Steps {
		switch {
		case st.Do == "crash":
			g := must(t)(f.Crash(st.GPU))
			seeded(f).Step()
			after, _ := f.Get(st.GPU)
			if g.Status != Crashed || after.PowerW != 0 || after.Util != 0 || after.GFXClockMHz != 0 {
				t.Fatalf("scenario crash: %+v", after)
			}
			crashed = true
		case st.Do == "recover" && crashed:
			g := must(t)(f.Recover(st.GPU))
			if g.Status != Healthy || g.GFXClockMHz <= 0 {
				t.Fatalf("scenario recovery: %+v", g)
			}
			recovered = true
		}
	}
	if !crashed || !recovered {
		t.Fatal("fault scenario must crash a GPU and recover it")
	}
}

func TestConcurrentUse(t *testing.T) {
	f, _ := mi300x(t)
	sim := NewSimulator(f)
	done := make(chan struct{})
	go func() {
		defer close(done)
		for range 200 {
			sim.Step()
		}
	}()
	for i := range 200 {
		f.Busy(i%8, 70, 50)
		f.All()
		f.Trays()
		if i%50 == 0 {
			f.SetMode([]string{"SPX", "DPX", "QPX", "CPX"}[i/50%4])
		}
	}
	<-done
	if len(f.Catalog()) != 7 {
		t.Fatal("catalog changed under load")
	}
}
