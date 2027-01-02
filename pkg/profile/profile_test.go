package profile

import (
	"fmt"
	"log"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
)

func catalog(t *testing.T) *Catalog {
	t.Helper()
	c, err := LoadDir("../../profiles")
	if err != nil {
		t.Fatal(err)
	}
	if len(c.Slugs) != 8 {
		t.Fatalf("want the eight shipped profiles, got %v", c.Slugs)
	}
	// The rest describe a native node; the WSL card has its own test.
	c.Slugs = slices.DeleteFunc(c.Slugs, func(slug string) bool { return c.Profiles[slug].WSL() })
	for slug, p := range c.Profiles {
		if p.WSL() {
			delete(c.Profiles, slug)
		}
	}
	return c
}

// Load validates; a shipped profile also has to drive the simulator.
func TestShippedProfiles(t *testing.T) {
	for slug, p := range catalog(t).Profiles {
		c := p.Card
		if c.Vendor != 0x1002 || c.Power.MaxCap == 0 || c.Clocks.GFXMax == 0 || c.Partition.Compute != "SPX" {
			t.Errorf("%s: %+v", slug, c)
		}
		if c.Compute.Arrays*c.Compute.CUsPerArray < c.Compute.CUs {
			t.Errorf("%s: %d CUs do not fit %d arrays of %d", slug, c.Compute.CUs, c.Compute.Arrays, c.Compute.CUsPerArray)
		}
	}
}

// The numbers AMD publishes, as docs/reference/profiles.md cites them.
func TestHardwareNumbers(t *testing.T) {
	type hw struct {
		device, target, cus, sps, arrays, perArray, sdmaXGMI, lds uint32
		gib                                                       uint64
		watts, linkGBps                                           uint32
		cards                                                     int
	}
	c := catalog(t)
	for slug, want := range map[string]hw{
		"mi210":  {0x740f, 90010, 104, 6656, 8, 14, 3, 64, 64, 300, 50, 8},
		"mi250x": {0x7408, 90010, 110, 7040, 8, 14, 3, 64, 64, 250, 50, 16}, // per die, two make 500 W
		"mi300a": {0x74a0, 90402, 228, 14592, 24, 10, 14, 64, 128, 550, 64, 4},
		"mi300x": {0x74a1, 90402, 304, 19456, 32, 10, 14, 64, 192, 750, 64, 8},
		"mi325x": {0x74a5, 90402, 304, 19456, 32, 10, 14, 64, 256, 1000, 64, 8},
		"mi350x": {0x75a0, 90500, 256, 16384, 32, 9, 14, 160, 288, 1000, 72, 8},
		"mi355x": {0x75a3, 90500, 256, 16384, 32, 9, 14, 160, 288, 1400, 72, 8},
	} {
		p := c.Profiles[slug]
		d, k := p.Card, p.Card.Compute
		got := hw{d.Device, d.GFXTarget, k.CUs, k.StreamProcessors, k.Arrays, k.CUsPerArray, k.SDMAXGMIEngines, k.LDSKiB,
			d.Memory.VRAM >> 30, d.Power.MaxCap, p.XGMI.LinkGBps, len(p.Devices)}
		if got != want {
			t.Errorf("%s:\n got %+v\nwant %+v", slug, got, want)
		}
		if k.WavesPerSIMD != 8 || k.CPQueues != 24 || k.ArraysPerEngine != 1 || k.SDMAEngines != 2 || k.SIMDs != 4*k.CUs {
			t.Errorf("%s: compute %+v", slug, k)
		}
	}
}

// MI210 cards are bridged in fours and MI250X GCDs form nodes of eight; every
// other model is one hive.
func TestPeers(t *testing.T) {
	for slug, p := range catalog(t).Profiles {
		hives := map[string]int{}
		for _, d := range p.Devices {
			hives[p.HiveID(d)]++
			want := len(p.Devices) - 1
			if slug == "mi210" {
				want = 3
			}
			if slug == "mi250x" {
				want = 7
			}
			if got := len(p.Peers(d)); got != want {
				t.Errorf("%s GPU %d: %d peers, want %d", slug, d.Index, got, want)
			}
		}
		if want := map[bool]int{true: 2, false: 1}[slug == "mi210" || slug == "mi250x"]; len(hives) != want {
			t.Errorf("%s: hives %v, want %d", slug, hives, want)
		}
	}
	lone := Profile{Devices: []Device{{BDF: "a"}, {BDF: "b"}}}
	if lone.Peers(lone.Devices[0]) != nil {
		t.Error("cards without a hive have no xGMI peers")
	}
}

func TestPartitioningKeepsTheModes(t *testing.T) {
	whole, err := Load("../../profiles/mi300x.yaml")
	if err != nil {
		t.Fatal(err)
	}
	split, err := Partition(whole, "DPX")
	if err != nil {
		t.Fatal(err)
	}
	if got, want := split.Card.ComputeModes(), whole.Card.ComputeModes(); !slices.Equal(got, want) {
		t.Errorf("a card in DPX offers %v, want %v", got, want)
	}
}

func TestNoNUMANode(t *testing.T) {
	text, err := os.ReadFile("../../profiles/mi300x.yaml")
	if err != nil {
		t.Fatal(err)
	}
	p, err := loadText(t, strings.ReplaceAll(string(text), "numa_node: 0", "numa_node: -1"))
	if err != nil {
		t.Fatal(err)
	}
	if got := p.NUMA(p.Devices[0].BDF); got != -1 {
		t.Errorf("NUMA node %d, want -1", got)
	}
}

func TestComputeModes(t *testing.T) {
	c := catalog(t)
	for slug, want := range map[string]string{
		"mi210": "[{SPX 1}]", "mi250x": "[{SPX 1}]", "mi300a": "[{SPX 1} {TPX 3} {CPX 6}]",
		"mi300x": "[{SPX 1} {DPX 2} {QPX 4} {CPX 8}]",
	} {
		if got := fmt.Sprint(c.Profiles[slug].Card.ComputeModes()); got != want {
			t.Errorf("%s: %s, want %s", slug, got, want)
		}
	}
}

func loadText(t *testing.T, text string) (*Profile, error) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "p.yaml")
	if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
	return Load(path)
}

const small = `device_defaults:
  name: Card
  device_id: 0x74a1
  compute: {cu_count: 2, simd_per_cu: 4, wave_front_size: 64}
  memory: {vram_size_bytes: 1024, vram_used_bytes: 1}
  power: {max_power_cap_w: 100}
xgmi: {hive_id: "7"}
pcie_topology:
  root_complexes:
    - {id: "pci0000:00", numa_node: 0, devices: ["0000:03:00.0", "0000:04:00.0"]}
`

const listed = small + `devices:
  - {index: 0, pci_bdf: "0000:03:00.0"}
  - {index: 1, pci_bdf: "0000:04:00.0"}
`

func TestDerivedValues(t *testing.T) {
	for _, text := range []string{small, listed} {
		p, err := loadText(t, text)
		if err != nil {
			t.Fatal(err)
		}
		c := p.Card
		if c.SubsystemDevice != 0x74a1 || c.Compute.SIMDs != 8 || c.Compute.StreamProcessors != 128 || c.Memory.VisibleVRAM != 1024 || c.Power.DefaultCap != 100 || p.XGMI.LinkType != 11 {
			t.Fatalf("card %+v", c)
		}
		want := Device{Index: 1, BDF: "0000:04:00.0", RenderMinor: 129, UniqueID: "0xfa4e74a100000002",
			UUID: "faff74a1-0000-1000-804e-74a100000002", XGMIID: "17"}
		if len(p.Devices) != 2 || p.Devices[1] != want {
			t.Fatalf("got %+v\nwant %+v", p.Devices, want)
		}
	}
}

func TestLoadRejects(t *testing.T) {
	for _, tc := range []struct{ name, old, new, msg string }{
		{"unknown key", "vram_size_bytes", "vram_sise_bytes", "vram_sise_bytes not found"},
		{"unknown device key", "{index: 1,", "{index: 1, colour: red,", "colour not found"},
		{"no name", "name: Card", `name: ""`, "name is missing"},
		{"no VRAM", "vram_size_bytes: 1024, ", "", "vram_size_bytes is missing"},
		{"used above total", "vram_used_bytes: 1}", "vram_used_bytes: 1025}", "exceeds"},
		{"no SIMDs", "cu_count: 2, ", "", "simd_count"},
		{"cap order", "max_power_cap_w: 100", "max_power_cap_w: 100, min_power_cap_w: 101", "must not exceed"},
		{"compute mode", "xgmi:", "  partition: {mode: XPX}\nxgmi:", `"XPX"`},
		{"memory mode", "xgmi:", "  partition: {nps_mode: NPS9}\nxgmi:", `"NPS9"`},
		{"hive", `hive_id: "7"`, `hive_id: "x"`, "xgmi.hive_id"},
		{"link to itself", `hive_id: "7"`, `hive_id: "7", links: [{a: 0, b: 0, count: 1}]`, "xgmi.links"},
		{"link without a card", `hive_id: "7"`, `hive_id: "7", links: [{a: 0, b: 2, count: 1}]`, "xgmi.links"},
		{"link count", `hive_id: "7"`, `hive_id: "7", links: [{a: 0, b: 1, count: 0}]`, "xgmi.links"},
		{"uneven hives", `hive_id: "7"`, `hive_id: "7", gpus_per_hive: 3`, "gpus_per_hive"},
		{"index gap", "index: 1", "index: 9", "device 1 has index 9"},
		{"duplicate index", "index: 1", "index: 0", "device 1 has index 0"},
		{"partition index", "{index: 1,", "{index: 1, partition_index: 1,", "partition_index"},
		{"low render minor", "{index: 1,", "{index: 1, drm_render_minor: -4,", "below 128"},
		{"duplicate render minor", "{index: 1,", "{index: 1, drm_render_minor: 128,", "duplicate drm_render_minor 128"},
		{"duplicate uuid", "{index: 1,", `{index: 1, uuid: faff74a1-0000-1000-804e-74a100000001,`, "duplicate uuid"},
		{"duplicate unique ID", "{index: 1,", `{index: 1, uuid: u, unique_id: "0xfa4e74a100000001",`, "belongs to 0000:03:00"},
		{"malformed unique ID", "{index: 1,", `{index: 1, unique_id: zz,`, "unique_id"},
		{"duplicate address", `1, pci_bdf: "0000:04:00.0"`, `1, pci_bdf: "0000:03:00.0"`, "duplicate pci_bdf"},
		{"malformed address", `1, pci_bdf: "0000:04:00.0"`, `1, pci_bdf: garbage`, `pci_bdf "garbage"`},
		{"escaping address", `1, pci_bdf: "0000:04:00.0"`, `1, pci_bdf: "../../../outside"`, "pci_bdf"},
		{"trailing newline", `1, pci_bdf: "0000:04:00.0"`, `1, pci_bdf: "0000:04:00.0\n"`, "pci_bdf"},
		{"address without root", `, "0000:04:00.0"]`, "]", "under 0 root complexes"},
		{"address under two roots", `"0000:04:00.0"]}`, `"0000:04:00.0"]}` + "\n" + `    - {id: "pci0000:80", devices: ["0000:04:00.0"]}`, "under 2 root complexes"},
		{"address without device", `"0000:04:00.0"]}`, `"0000:04:00.0", "0000:05:00.0"]}`, "has no device"},
		{"escaping root", `"pci0000:00"`, `"../../x"`, "root complex id"},
		{"negative NUMA node", "numa_node: 0", "numa_node: -2", "below -1"},
		{"NUMA node beyond the root complexes", "numa_node: 0", "numa_node: 5000", "needs more root complexes"},
		{"second document", "devices:\n  - ", "---\ndevices:\n  - ", "single YAML document"},
	} {
		if !strings.Contains(listed, tc.old) {
			t.Fatalf("%s: %q is not in the base file", tc.name, tc.old)
		}
		_, err := loadText(t, strings.Replace(listed, tc.old, tc.new, 1))
		if err == nil || !strings.Contains(err.Error(), tc.msg) || !strings.Contains(err.Error(), "p.yaml") {
			t.Errorf("%s: error %v, want the file name and %q", tc.name, err, tc.msg)
		}
	}
	for _, text := range []string{"", "# nothing\n", "\n", "---\n", "null\n", "{}\n"} {
		if _, err := loadText(t, text); err == nil {
			t.Errorf("%q loaded", text)
		}
	}
}

// What capture-profile finds on a suspended or integrated GPU, and on a card
// that is already partitioned, still loads.
func TestCapturedProfilesLoad(t *testing.T) {
	if _, err := Load("../../examples/captured/rx9070xt.yaml"); err != nil {
		t.Fatal(err)
	}
	if _, err := loadText(t, strings.Replace(listed, "max_power_cap_w: 100", "max_power_cap_w: 0", 1)); err != nil {
		t.Errorf("no power cap: %v", err)
	}
	cpx := strings.ReplaceAll(strings.Replace(listed, "xgmi:", "  partition: {mode: CPX}\nxgmi:", 1), "0000:04:00.0", "0000:03:00.1")
	cpx = strings.Replace(cpx, "{index: 1,", `{index: 1, uuid: u, unique_id: "0xfa4e74a100000001",`, 1)
	if _, err := loadText(t, cpx); err != nil {
		t.Errorf("partitions sharing a unique ID: %v", err)
	}
}

// One broken file is named in the log and does not hide the others.
func TestLoadDirLogsBrokenFiles(t *testing.T) {
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "good.yaml"), []byte(small), 0o644)
	os.WriteFile(filepath.Join(dir, "broken.yaml"), nil, 0o644)
	var out strings.Builder
	log.SetOutput(&out)
	defer log.SetOutput(os.Stderr)
	c, err := LoadDir(dir)
	if err != nil || fmt.Sprint(c.Slugs) != "[good]" || !strings.Contains(out.String(), "broken.yaml") {
		t.Fatalf("%v %+v, log %q", err, c, out.String())
	}
}

func TestPartition(t *testing.T) {
	c := catalog(t)
	spx := c.Profiles["mi300x"]
	before, err := Load("../../profiles/mi300x.yaml")
	if err != nil {
		t.Fatal(err)
	}

	same, err := Partition(spx, "spx")
	if err != nil || len(same.Devices) != len(spx.Devices) || same.Card.Partition.Compute != "SPX" {
		t.Fatalf("SPX: %v", err)
	}
	dpx, err := Partition(spx, "DPX")
	if err != nil {
		t.Fatal(err)
	}
	if len(dpx.Devices) != 16 || dpx.Card.Partition.Memory != "NPS2" || dpx.Card.Partition.Compute != "DPX" {
		t.Fatalf("DPX shape: %d devices, %+v", len(dpx.Devices), dpx.Card.Partition)
	}
	if dpx.Card.Memory.VRAM*2 != spx.Card.Memory.VRAM || dpx.Card.Compute.CUs*2 != spx.Card.Compute.CUs {
		t.Fatal("capacity not split in two")
	}
	if dpx.Card.Power.MaxCap != spx.Card.Power.MaxCap || dpx.Card.Power.DefaultCap != spx.Card.Power.DefaultCap {
		t.Fatal("partitions do not keep the socket power cap")
	}
	if k := dpx.Card.Compute; k.Arrays != 16 || k.SDMAEngines != 2 || k.SDMAXGMIEngines != 6 || k.StreamProcessors != 9728 {
		t.Fatalf("DPX compute %+v", k)
	}
	uuids := map[string]bool{} // AMD SMI callers pass a 38 byte buffer
	for i, d := range dpx.Devices {
		card := spx.Devices[i/2]
		if d.Index != i || d.Slice != i%2 || d.RenderMinor != 128+i || d.BDF != card.BDF || d.UniqueID != card.UniqueID || len(d.UUID) != 36 || uuids[d.UUID] {
			t.Fatalf("slice %d: %+v of %+v", i, d, card)
		}
		uuids[d.UUID] = true
	}
	if !reflect.DeepEqual(spx, before) {
		t.Fatal("the input profile changed")
	}

	for _, mode := range []string{"CPX", "QPX", "", "bogus"} {
		if _, err := Partition(spx, mode); err == nil {
			t.Errorf("mode %q accepted", mode)
		}
	}
	if _, err := Partition(c.Profiles["mi210"], "DPX"); err == nil {
		t.Error("DPX accepted for MI210")
	}
	if _, err := Partition(dpx, "DPX"); err == nil {
		t.Error("an already partitioned profile was split again")
	}
	if _, err := Partition(dpx, "SPX"); err == nil {
		t.Error("an already partitioned profile was relabeled as SPX")
	}
}

func TestLookups(t *testing.T) {
	p := catalog(t).Profiles["mi300x"]
	d := p.Devices[3]
	if rc, ok := p.Root(d.BDF); !ok || p.NUMA(d.BDF) != rc.NUMA {
		t.Fatal("root complex lookup")
	}
	if p.NUMA("ffff:ff:1f.7") != -1 {
		t.Fatal("unknown address must have no NUMA node")
	}
	if p.RenderMinor(3) != d.RenderMinor || p.RenderMinor(40) != 168 {
		t.Fatal("render minor lookup")
	}
	if got := (&Card{Name: "A"}).ProductName(); got != "A" {
		t.Fatal("product name falls back to the name")
	}
	if got := (&Card{Name: "A", Product: "A OAM"}).ProductName(); got != "A OAM" {
		t.Fatal("product name")
	}
}

func TestParseID(t *testing.T) {
	for in, want := range map[string]uint64{"": 0, "0": 0, "010": 10, "08": 8, "42": 42, "0x2a": 42, "0X2A": 42, "18446744073709551615": 1<<64 - 1} {
		if got, err := ParseID(in); err != nil || got != want {
			t.Errorf("ParseID(%q) = %d, %v", in, got, err)
		}
	}
	for _, bad := range []string{"x", "-1", "0x", "18446744073709551616"} {
		if _, err := ParseID(bad); err == nil {
			t.Errorf("ParseID(%q) accepted", bad)
		}
	}
}

func TestParseBDF(t *testing.T) {
	b := ParseBDF("0001:c3:1a.5")
	if b != (BDF{1, 0xc3, 0x1a, 5}) || b.Location() != 0xc3<<8|0x1a<<3|5 {
		t.Fatalf("%+v", b)
	}
	if ParseBDF("garbage") != (BDF{}) {
		t.Fatal("a malformed address must parse to zero")
	}
}

func TestLoadErrors(t *testing.T) {
	if _, err := Load("../../profiles/none.yaml"); err == nil {
		t.Fatal("missing file loaded")
	}
	if _, err := LoadDir("../../no-such-dir"); err == nil {
		t.Fatal("missing directory loaded")
	}
}

// The cards of an MI250X node: four packages of two GCDs, four links inside a
// package, two or one between them.
func TestXGMIRoute(t *testing.T) {
	p := catalog(t).Profiles["mi250x"]
	for _, x := range []struct{ a, b, links, hops int }{
		{0, 1, 4, 1}, {6, 7, 4, 1}, {0, 4, 2, 1}, {2, 6, 2, 1}, {0, 6, 1, 1}, {1, 7, 1, 1}, {3, 5, 1, 1},
		{0, 2, 0, 2}, {0, 3, 0, 2}, {1, 6, 0, 2}, {0, 5, 0, 2}, {8, 9, 4, 1}, {8, 12, 2, 1}, {9, 14, 0, 2},
	} {
		links, hops := p.XGMIRoute(p.Devices[x.a], p.Devices[x.b])
		rlinks, rhops := p.XGMIRoute(p.Devices[x.b], p.Devices[x.a])
		if links != x.links || hops != x.hops || rlinks != links || rhops != hops {
			t.Errorf("GCD %d to %d: %d links, %d hops; back %d, %d; want %d, %d", x.a, x.b, links, hops, rlinks, rhops, x.links, x.hops)
		}
	}
	for pkg := range 4 { // each package has five links to the others
		out := 0
		for _, a := range p.Devices[2*pkg : 2*pkg+2] {
			for _, b := range p.Devices[:8] {
				if b.Index/2 != pkg {
					links, _ := p.XGMIRoute(a, b)
					out += links
				}
			}
		}
		if out != 5 {
			t.Errorf("package %d has %d links to the others", pkg, out)
		}
	}
	if links, hops := catalog(t).Profiles["mi300x"].XGMIRoute(Device{}, Device{}); links != 1 || hops != 1 {
		t.Error("a hive without a link list is fully connected")
	}
}

// The Radeon card of a WSL guest: AMD's published numbers, and the limits of
// what /dev/dxg shows.
func TestWSLProfile(t *testing.T) {
	c, err := LoadDir("../../profiles")
	if err != nil {
		t.Fatal(err)
	}
	p := c.Profiles["rx6900xt"]
	if p == nil || !p.WSL() || len(p.Devices) != 1 {
		t.Fatalf("%+v", p)
	}
	d := p.Card
	if d.Device != 0x73bf || d.GFXTarget != 100300 || d.Compute.CUs != 80 || d.Memory.VRAM != 16<<30 ||
		d.Clocks.GFXMax != 2250 || d.Memory.BusWidth != 256 || d.Architecture != "rdna2" {
		t.Errorf("%+v", d)
	}
	if catalog(t).Profiles["mi300x"].WSL() {
		t.Error("an Instinct profile is a native node")
	}

	base, err := os.ReadFile("../../profiles/rx6900xt.yaml")
	if err != nil {
		t.Fatal(err)
	}
	for name, tc := range map[string]struct{ old, new, msg string }{
		"unknown mode": {"mode: wsl", "mode: hyperv", `"hyperv"`},
		"two cards":    {`devices: ["0000:00:00.0"]`, `devices: ["0000:00:00.0", "0000:01:00.0"]`, "shows one card"},
		"a hive":       {"pcie_topology:", "xgmi: {hive_id: \"7\"}\npcie_topology:", "no xGMI hive"},
	} {
		text := string(base)
		if !strings.Contains(text, tc.old) {
			t.Fatalf("%s: %q is not in the profile", name, tc.old)
		}
		if _, err := loadText(t, strings.Replace(text, tc.old, tc.new, 1)); err == nil || !strings.Contains(err.Error(), tc.msg) {
			t.Errorf("%s: %v, want %q", name, err, tc.msg)
		}
	}
}
