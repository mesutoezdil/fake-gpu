package smistate

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"

	"github.com/mesutoezdil/fake-gpu/pkg/fleet"
	"github.com/mesutoezdil/fake-gpu/pkg/profile"
)

func gpus(t *testing.T, slug string) []fleet.GPU {
	t.Helper()
	p, err := profile.Load("../../profiles/" + slug + ".yaml")
	if err != nil {
		t.Fatal(err)
	}
	return fleet.FromProfile(p, slug)
}

func TestRoundTrip(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "smi")
	all := gpus(t, "mi300x")
	if err := Sync(dir, all); err != nil {
		t.Fatal(err)
	}
	want := all[3]
	want.Status, want.Throttled, want.RetiredPages, want.PowerW, want.TempC, want.ECCErrors = fleet.PageRetired, true, 4, 321, 72, 7
	if err := Write(dir, &want); err != nil {
		t.Fatal(err)
	}
	got, err := Read(dir)
	if err != nil || len(got) != len(all) {
		t.Fatalf("%v, %d GPUs", err, len(got))
	}
	g := got[3]
	if g.DeviceID != want.DeviceID || g.ComputeUnits != want.ComputeUnits || g.RenderMinor != want.RenderMinor || g.MemMaxMHz != want.MemMaxMHz {
		t.Fatalf("snapshot lost profile identity: %+v", g)
	}
	if g.Status != want.Status || !g.Throttled || g.RetiredPages != 4 || g.PowerW != 321 || g.TempC != 72 || g.ECCErrors != 7 ||
		g.Name != want.Name || g.BDF != want.BDF || g.UUID != UUID(want.UUID) || g.MemTotalMB != want.MemTotalMB {
		t.Fatalf("round trip lost state: %+v", g)
	}
	data, _ := os.ReadFile(filepath.Join(dir, "gpu3"))
	if rows := strings.Split(strings.TrimSpace(string(data)), "\n"); len(rows) < 6 || !strings.HasPrefix(rows[0], "72 321 ") {
		t.Fatalf("snapshot layout %q", data)
	}
	if tmp, _ := filepath.Glob(filepath.Join(dir, ".*")); len(tmp) != 0 {
		t.Fatalf("temporary files left: %v", tmp)
	}
}

func TestReadRejectsInvalidCounts(t *testing.T) {
	dir := t.TempDir()
	for _, count := range []string{"-1", "65", "999999999"} {
		if err := os.WriteFile(filepath.Join(dir, "count"), []byte(count), 0o644); err != nil {
			t.Fatal(err)
		}
		if _, err := Read(dir); err == nil || !strings.Contains(err.Error(), "out of range") {
			t.Fatalf("count %s: %v", count, err)
		}
	}
}

// A collector keeps the directory mounted while the agent re-renders
// another profile: the inode stays and GPUs that are gone disappear.
func TestSyncKeepsTheDirectoryAndDropsStaleGPUs(t *testing.T) {
	dir := t.TempDir()
	if err := Sync(dir, gpus(t, "mi250x")); err != nil {
		t.Fatal(err)
	}
	before, _ := os.Stat(dir)
	if err := os.WriteFile(filepath.Join(dir, "unrelated"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := Sync(dir, gpus(t, "mi300a")); err != nil {
		t.Fatal(err)
	}
	after, _ := os.Stat(dir)
	if !os.SameFile(before, after) {
		t.Fatal("directory replaced")
	}
	names, _ := filepath.Glob(filepath.Join(dir, "gpu*"))
	if len(names) != 4 {
		t.Fatalf("GPU files after shrinking to four: %v", names)
	}
	if _, err := os.Stat(filepath.Join(dir, "unrelated")); err != nil {
		t.Fatal("a file that is not a GPU snapshot was removed")
	}
	if count, _ := os.ReadFile(filepath.Join(dir, "count")); string(count) != "4\n" {
		t.Fatalf("count %q", count)
	}
}

func TestOlderSnapshotsWithoutStatus(t *testing.T) {
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "count"), []byte("1\n"), 0o644)
	os.WriteFile(filepath.Join(dir, "gpu0"), []byte("40 100 750 5 300 196608 0 500 1300\nX\nU\n0000:05:00.0\n"), 0o644)
	g, err := Read(dir)
	if err != nil || len(g) != 1 || g[0].Status != fleet.Healthy || g[0].TempC != 40 || g[0].Name != "X" {
		t.Fatalf("%v %+v", err, g)
	}
}

func TestReadErrors(t *testing.T) {
	for name, files := range map[string]map[string]string{
		"no count":    {},
		"bad count":   {"count": "x\n"},
		"missing gpu": {"count": "1\n"},
		"truncated":   {"count": "1\n", "gpu0": "1 2 3\nname\n"},
		"bad numbers": {"count": "1\n", "gpu0": "a b c d e f g h i\nn\nu\nb\n"},
		"bad status":  {"count": "1\n", "gpu0": "1 2 3 4 5 6 7 8 9\nn\nu\nb\nhealthy x\n"},
	} {
		dir := t.TempDir()
		for f, body := range files {
			os.WriteFile(filepath.Join(dir, f), []byte(body), 0o644)
		}
		if _, err := Read(dir); err == nil {
			t.Errorf("%s: read succeeded", name)
		}
	}
}

// The library's contract test reads test/container/smi_abi/state, so those
// files must be what Write produces: two MI300X-like cards in DPX, the second
// slice of the first one loaded and faulty.
func TestSnapshotsMatchTheLibraryFixture(t *testing.T) {
	p := &profile.Profile{
		Software: profile.Software{Driver: "6.19.4"},
		Card: profile.Card{
			Name: "AMD Instinct MI300X", Device: 0x74a1, SubsystemVendor: 0x1002, SubsystemDevice: 0x74a2, GFXTarget: 90402,
			Compute:   profile.Compute{CUs: 304, XCCs: 8},
			Memory:    profile.Memory{Type: "hbm3", VRAM: 196608 << 20, VRAMUsed: 300 << 20, VisibleVRAM: 131072 << 20, GTT: 512000 << 20},
			Power:     profile.Power{Socket: 180, MaxCap: 750},
			Thermal:   profile.Thermal{Edge: 49},
			Clocks:    profile.Clocks{GFXMin: 500, GFX: 600, GFXMax: 2100, MemMin: 900, Mem: 1300, MemMax: 1300},
			Partition: profile.Modes{Compute: "SPX", Memory: "NPS1"},
			PCIe:      profile.PCIe{Gen: 4, MaxGen: 4, Width: 16, MaxWidth: 16},
		},
		XGMI: profile.XGMI{Hive: "0x11"},
		Devices: []profile.Device{
			{Index: 0, UUID: "a", BDF: "0000:05:00.0", RenderMinor: 128, UniqueID: "0x9c4f000000000001"},
			{Index: 1, UUID: "b", BDF: "0001:26:00.0", RenderMinor: 129, UniqueID: "0x9c4f000000000002"},
		},
	}
	p, err := profile.Partition(p, "DPX")
	if err != nil {
		t.Fatal(err)
	}
	all := fleet.FromProfile(p, "")
	for i := range all { // how partitions get their UUIDs is not this test's business
		all[i].UUID = fmt.Sprintf("gpu-%d", i)
	}
	g := &all[1]
	g.TempC, g.PowerW, g.Util, g.MemUsedMB, g.ECCErrors, g.GFXClockMHz, g.MemClockMHz = 72, 321, 88, 4096, 7, 1700, 1200
	g.Status, g.Throttled, g.RetiredPages = fleet.ECCError, true, 5
	dir := t.TempDir()
	if err := Sync(dir, all); err != nil {
		t.Fatal(err)
	}
	const fixture = "../../test/container/smi_abi/state/"
	for _, name := range []string{"count", "gpu0", "gpu1", "gpu2", "gpu3"} {
		got, _ := os.ReadFile(filepath.Join(dir, name))
		if want, err := os.ReadFile(fixture + name); err != nil || string(got) != string(want) {
			t.Errorf("%s: %v\ngot:\n%s\nfixture:\n%s", name, err, got, want)
		}
	}
}

// AMD GPU Agent parses the UUID as RFC 4122: version 8, variant 10.
func TestUUID(t *testing.T) {
	u := UUID("GPU-mi300x-0")
	if !regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-8[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$`).MatchString(u) {
		t.Fatalf("%q", u)
	}
	if UUID("GPU-mi300x-0") != u || UUID("GPU-mi300x-1") == u {
		t.Fatal("UUIDs must be stable and distinct")
	}
	if UUID(u) != u {
		t.Fatalf("UUID is not idempotent: %q != %q", UUID(u), u)
	}
}

func TestWriteSanitizesStringsAndSyncNeverExposesMissingGPUs(t *testing.T) {
	dir := t.TempDir()
	if err := Write(dir, &fleet.GPU{Index: -1}); err == nil {
		t.Fatal("negative GPU index accepted")
	}
	g := gpus(t, "mi300x")[0]
	g.Name = "Custom\nInjected\rCard"
	g.VRAMType = "hbm3\nextra"
	g.UUID = UUID(g.UUID)
	wantUUID := g.UUID
	if err := Sync(dir, []fleet.GPU{g}); err != nil {
		t.Fatal(err)
	}
	got, err := Read(dir)
	if err != nil || len(got) != 1 {
		t.Fatalf("Read after sanitized Write: %v %+v", err, got)
	}
	if got[0].UUID != wantUUID || strings.ContainsAny(got[0].Name, "\r\n") || got[0].VRAMType != "hbm3_extra" {
		t.Fatalf("round-trip corrupted fields: %+v", got[0])
	}

	// Growing under concurrent readers never exposes count before the new gpuN files exist.
	small, large := gpus(t, "mi300a"), gpus(t, "mi250x")
	if err := Sync(dir, small); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	stop := make(chan struct{})
	errCh := make(chan error, 1)
	wg.Add(1)
	go func() {
		defer wg.Done()
		for {
			select {
			case <-stop:
				return
			default:
				list, err := Read(dir)
				if err != nil || (len(list) != len(small) && len(list) != len(large)) {
					select {
					case errCh <- fmt.Errorf("len=%d err=%v", len(list), err):
					default:
					}
					return
				}
			}
		}
	}()
	if err := Sync(dir, large); err != nil {
		close(stop)
		wg.Wait()
		t.Fatal(err)
	}
	close(stop)
	wg.Wait()
	select {
	case err := <-errCh:
		t.Fatalf("concurrent Read during Sync grow failed: %v", err)
	default:
	}

	// Shrinking updates count before unlinking stale gpuN files, so even if unlinking fails partway, Read stays valid.
	blocked := filepath.Join(dir, "gpu5", "pin")
	os.Remove(filepath.Join(dir, "gpu5"))
	if err := os.MkdirAll(blocked, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := Sync(dir, small); err == nil {
		t.Fatal("expected error removing non-empty gpu5 directory")
	}
	if list, err := Read(dir); err != nil || len(list) != len(small) {
		t.Fatalf("count was not updated before stale file removal: len=%d err=%v", len(list), err)
	}
}

func TestReadRefusesWhatIsNotASnapshot(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "smi")
	if err := Sync(dir, gpus(t, "mi300x")[:2]); err != nil {
		t.Fatal(err)
	}
	outside := filepath.Join(t.TempDir(), "gpu0")
	if err := os.WriteFile(outside, []byte("0 0 0 0 0 0 0 0 0\nx\ny\nz\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	for name, prepare := range map[string]func(path string) error{
		"symlink out": func(path string) error { os.RemoveAll(path); return os.Symlink(outside, path) },
		"directory":   func(path string) error { os.RemoveAll(path); return os.Mkdir(path, 0o755) },
		"huge": func(path string) error {
			os.RemoveAll(path)
			return os.WriteFile(path, make([]byte, MaxFileSize+1), 0o644)
		},
	} {
		t.Run(name, func(t *testing.T) {
			if err := prepare(filepath.Join(dir, "gpu0")); err != nil {
				t.Fatal(err)
			}
			if _, err := Read(dir); err == nil || !strings.Contains(err.Error(), "gpu0") {
				t.Fatalf("Read took it: %v", err)
			}
		})
	}
}

func TestReadInStaysInRoot(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "in"), []byte("ok"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("in", filepath.Join(root, "alias")); err != nil {
		t.Fatal(err)
	}
	for _, rel := range []string{"in", "alias"} {
		if b, err := ReadIn(root, rel); err != nil || string(b) != "ok" {
			t.Fatalf("%s: %q %v", rel, b, err)
		}
	}
	for _, rel := range []string{"../x", "/etc/passwd", "a/../../x"} {
		if _, err := ReadIn(root, rel); err == nil {
			t.Fatalf("%s was read", rel)
		}
	}
}
