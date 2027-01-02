package sysfs

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/mesutoezdil/fake-gpu/pkg/fleet"
	"github.com/mesutoezdil/fake-gpu/pkg/profile"
)

func catalog(t *testing.T) *profile.Catalog {
	t.Helper()
	c, err := profile.LoadDir("../../profiles")
	if err != nil || len(c.Slugs) != 8 {
		t.Fatalf("%v %v", err, c)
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

func rendered(t *testing.T, p *profile.Profile) (*Tree, func(string) string) {
	t.Helper()
	tree := New(p, t.TempDir())
	if err := tree.Render(); err != nil {
		t.Fatal(err)
	}
	return tree, func(rel string) string {
		t.Helper()
		b, err := os.ReadFile(filepath.Join(tree.Root(), rel))
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
}

// card is where consumers read a card's attributes.
func card(index int) string { return fmt.Sprintf("%s/card%d/device", drmClass, index) }

func exists(t *testing.T, tree *Tree, rel string) bool {
	t.Helper()
	_, err := os.Lstat(filepath.Join(tree.Root(), rel))
	return err == nil
}

func props(text string) map[string]string {
	m := map[string]string{}
	for _, line := range strings.Split(text, "\n") {
		if f := strings.Fields(line); len(f) == 2 {
			m[f[0]] = f[1]
		}
	}
	return m
}

func TestKFDTopology(t *testing.T) {
	for slug, p := range catalog(t).Profiles {
		t.Run(slug, func(t *testing.T) {
			tree, read := rendered(t, p)
			c := p.Card
			sockets := map[string]int{"mi210": 2, "mi250x": 2, "mi300a": 4, "mi300x": 2, "mi325x": 2, "mi350x": 2, "mi355x": 2}[slug]
			cores, memory := 0, uint64(0)
			for i := range sockets {
				var attached []profile.Device
				for _, d := range p.Devices {
					if max(p.NUMA(d.BDF), 0) == i {
						attached = append(attached, d)
					}
				}
				cpu := props(read(node(i) + "/properties"))
				n, _ := strconv.Atoi(cpu["cpu_cores_count"])
				if cores += n; n == 0 || cpu["simd_count"] != "0" || len(cpu) != 37 || cpu["io_links_count"] != strconv.Itoa(sockets-1+len(attached)) {
					t.Fatalf("CPU node %d: %v", i, cpu)
				}
				if slug == "mi300a" && n != 24 {
					t.Errorf("CPU node %d has %d cores, an APU has 24", i, n)
				}
				bank, _ := strconv.ParseUint(props(read(node(i) + "/mem_banks/0/properties"))["size_in_bytes"], 10, 64)
				memory += bank
				// every card's link to its CPU has its reverse here
				for k, d := range attached {
					back := props(read(fmt.Sprintf("%s/io_links/%d/properties", node(i), sockets-1+k)))
					forth := props(read(fmt.Sprintf("%s/io_links/0/properties", node(sockets+d.Index))))
					if back["node_from"] != strconv.Itoa(i) || back["node_to"] != strconv.Itoa(sockets+d.Index) ||
						back["type"] != forth["type"] || back["weight"] != forth["weight"] {
						t.Errorf("CPU node %d: link to GPU %d is %v, forth is %v", i, d.Index, back, forth)
					}
				}
				if got, want := read(fmt.Sprintf("sys/devices/system/node/node%d/cpulist", i)), fmt.Sprintf("%d-%d\n", i*n, i*n+n-1); got != want {
					t.Errorf("cpulist of node %d is %q, want %q", i, got, want)
				}
				if link := props(read(node(i) + "/io_links/0/properties")); link["node_from"] != strconv.Itoa(i) || link["node_to"] == strconv.Itoa(i) || link["weight"] != "32" {
					t.Errorf("link of CPU node %d: %v", i, link)
				}
			}
			if want := map[bool]int{true: 96, false: 128}[slug == "mi300a"]; cores != want {
				t.Errorf("%d CPU cores, want %d", cores, want)
			}
			if memory != hostMemory || c.Memory.GTT != hostMemory/2 {
				t.Errorf("host memory %d, GTT %d", memory, c.Memory.GTT)
			}
			for pos, d := range p.Devices {
				dir := node(sockets + pos)
				if read(dir+"/name") != c.Name+"\n" || read(dir+"/gpu_id") != fmt.Sprintf("%d\n", d.Index+1) {
					t.Fatal("node identity")
				}
				k := props(read(dir + "/properties"))
				bdf := profile.ParseBDF(d.BDF)
				for key, want := range map[string]uint64{
					"simd_count": uint64(c.Compute.SIMDs), "gfx_target_version": uint64(c.GFXTarget), "vendor_id": uint64(c.Vendor),
					"device_id": uint64(c.Device), "drm_render_minor": uint64(d.RenderMinor), "local_mem_size": 0,
					"location_id": uint64(bdf.Location()), "domain": uint64(bdf.Domain), "io_links_count": uint64(1 + len(p.Peers(d))),
				} {
					if k[key] != strconv.FormatUint(want, 10) {
						t.Errorf("GPU %d %s = %s, want %d", d.Index, key, k[key], want)
					}
				}
				if bank := props(read(dir + "/mem_banks/0/properties")); bank["size_in_bytes"] != strconv.FormatUint(c.Memory.VRAM, 10) {
					t.Fatal("memory bank")
				}
				up, want := props(read(dir+"/io_links/0/properties")), [4]string{"2", "20", "0", strconv.Itoa(p.NUMA(d.BDF))}
				if slug == "mi300a" { // the CPU is in the same package
					want = [4]string{"11", "13", "819200", strconv.Itoa(d.Index)}
				}
				if got := [4]string{up["type"], up["weight"], up["max_bandwidth"], up["node_to"]}; got != want {
					t.Errorf("GPU %d: link to the CPU %v, want %v", d.Index, got, want)
				}
				if exists(t, tree, fmt.Sprintf("%s/io_links/%d", dir, 1+len(p.Peers(d)))) {
					t.Fatal("one link too many")
				}
				if k["p2p_links_count"] != strconv.Itoa(len(p.Peers(d))) || len(p.Peers(d)) > 0 &&
					!exists(t, tree, fmt.Sprintf("%s/p2p_links/%d/properties", dir, len(p.Peers(d))-1)) ||
					exists(t, tree, fmt.Sprintf("%s/p2p_links/%d", dir, len(p.Peers(d)))) {
					t.Errorf("GPU %d: p2p_links_count %s for %d peers", d.Index, k["p2p_links_count"], len(p.Peers(d)))
				}
			}
		})
	}
}

// An MI250X hive is the eight GCDs of four packages: direct neighbours report
// their links, the others the hops through them.
func TestMI250XLinks(t *testing.T) {
	p := catalog(t).Profiles["mi250x"]
	tree, read := rendered(t, p)
	cpus := 2
	for _, x := range []struct {
		from, to int
		weight   string
		maxMBps  string
	}{
		{0, 1, "15", "200000"}, {0, 4, "15", "100000"}, {0, 6, "15", "50000"},
		{0, 2, "30", "0"}, {0, 3, "30", "0"}, {1, 6, "30", "0"}, {9, 10, "30", "0"}, {9, 8, "15", "200000"},
	} {
		from := p.Devices[x.from]
		for i, peer := range peers(p, from) {
			if peer.Index != x.to {
				continue
			}
			for _, kind := range []string{"io_links", "p2p_links"} {
				n := i
				if kind == "io_links" {
					n++ // link 0 leads to the CPU
				}
				k := props(read(fmt.Sprintf("%s/%s/%d/properties", node(cpus+x.from), kind, n)))
				if k["node_to"] != strconv.Itoa(cpus+x.to) || k["weight"] != x.weight || k["max_bandwidth"] != x.maxMBps {
					t.Errorf("GCD %d to %d %s: %v, want weight %s bandwidth %s", x.from, x.to, kind, k, x.weight, x.maxMBps)
				}
			}
		}
	}
	for _, far := range []int{8, 15} { // another node is another hive
		for _, peer := range peers(p, p.Devices[0]) {
			if peer.Index == far {
				t.Errorf("GCD 0 is linked to GCD %d of another hive", far)
			}
		}
	}
	if got := props(read(node(cpus) + "/properties"))["io_links_count"]; got != "8" || !exists(t, tree, node(cpus)+"/p2p_links/6/properties") {
		t.Errorf("GCD 0 has io_links_count %s, want the CPU and seven GCDs", got)
	}
}

// KFD prints every property in decimal, and libhsakmt stops at the first
// value sscanf cannot read as one.
func TestKFDPropertiesAreDecimal(t *testing.T) {
	tree, read := rendered(t, catalog(t).Profiles["mi300x"])
	files := 0
	filepath.WalkDir(tree.path(topology), func(path string, _ os.DirEntry, err error) error {
		if err != nil {
			t.Fatal(err)
		}
		if filepath.Base(path) != "properties" {
			return nil
		}
		files++
		rel, _ := filepath.Rel(tree.Root(), path)
		for key, value := range props(read(rel)) {
			if _, err := strconv.ParseUint(value, 10, 64); err != nil {
				t.Errorf("%s: %s %s", rel, key, value)
			}
		}
		return nil
	})
	if files < 9 {
		t.Fatalf("%d property files", files)
	}
}

// KFD prints IDs in decimal; a decimal-only reader would see 0x... as 0.
func TestUniqueIDIsDecimal(t *testing.T) {
	base := catalog(t).Profiles["mi300x"]
	for in, want := range map[string]string{
		"0x9c4f000000000001": "11263221193076899841", "11263221293014450177": "11263221293014450177",
		"18446744073709551615": "18446744073709551615", "0": "0", "": "0",
	} {
		p := *base
		p.Devices = append([]profile.Device(nil), base.Devices...)
		p.Devices[0].UniqueID = in
		_, read := rendered(t, &p)
		if got := props(read(node(2) + "/properties"))["unique_id"]; got != want {
			t.Errorf("%q: unique_id %s, want %s", in, got, want)
		}
	}
	p := *base
	p.Devices = append([]profile.Device(nil), base.Devices...)
	p.Devices[0].UniqueID = "not-a-number"
	if err := New(&p, t.TempDir()).Render(); err == nil {
		t.Fatal("invalid unique ID accepted")
	}
	p = *base
	p.XGMI.Hive = "hive"
	if err := New(&p, t.TempDir()).Render(); err == nil {
		t.Fatal("invalid hive ID accepted")
	}
}

// AMD's DRA driver and node labeller read these paths, through links that
// must resolve wherever the tree is mounted and after a profile switch.
func TestDiscoveryPaths(t *testing.T) {
	c := catalog(t)
	tree := New(c.Profiles[c.Slugs[0]], t.TempDir())
	if err := tree.Render(); err != nil {
		t.Fatal(err)
	}
	for _, slug := range c.Slugs {
		p := c.Profiles[slug]
		if err := tree.Switch(p); err != nil {
			t.Fatal(err)
		}
		read := func(rel string) string {
			b, err := os.ReadFile(filepath.Join(tree.Root(), rel))
			if err != nil {
				t.Fatalf("%s: %v", slug, err)
			}
			return string(b)
		}
		for _, d := range p.Devices {
			cardDir := card(d.Index)
			if read(cardDir+"/driver/module/version") != p.Software.Driver+"\n" || read(cardDir+"/product_name") != p.Card.ProductName()+"\n" {
				t.Fatalf("%s card %d", slug, d.Index)
			}
			if read("sys/bus/pci/devices/"+d.BDF+"/driver/module/version") != p.Software.Driver+"\n" {
				t.Fatalf("%s: PCI driver path", slug)
			}
			if read(bound+"/"+d.BDF+fmt.Sprintf("/drm/card%d/device/vendor", d.Index)) != "0x1002\n" {
				t.Fatalf("%s: device plugin path", slug)
			}
			if !strings.Contains(read(cardDir+"/uevent"), "PCI_SLOT_NAME="+d.BDF+"\n") {
				t.Fatal("uevent")
			}
		}
		for _, rel := range []string{"sys/class/dmi/id/product_uuid", "sys/devices/virtual/dmi/id/product_uuid"} {
			if len(strings.TrimSpace(read(rel))) != 36 {
				t.Fatalf("%s: kind mounts a UUID over %s", slug, rel)
			}
		}
		if read(module+"/initstate") != "live\n" {
			t.Fatal("amd-smi needs initstate live")
		}
	}
}

// A profile whose topology misses a card still renders it.
func TestCardOutsideTheTopology(t *testing.T) {
	p := *catalog(t).Profiles["mi210"]
	p.Topology = profile.Topology{}
	_, read := rendered(t, &p)
	if read("sys/bus/pci/devices/"+p.Devices[0].BDF+"/numa_node") != "-1\n" || read(card(0)+"/vendor") != "0x1002\n" {
		t.Fatal("card without a root complex")
	}
}

// Consumers hold bind mounts to sys/ and smi/ across a rolling update, so
// re-rendering keeps those inodes and drops what the new profile lacks.
func TestRerenderKeepsMountedDirectories(t *testing.T) {
	c := catalog(t)
	tree := New(c.Profiles["mi250x"], t.TempDir())
	if err := tree.Render(); err != nil {
		t.Fatal(err)
	}
	stat := func(rel string) os.FileInfo {
		info, err := os.Stat(filepath.Join(tree.Root(), rel))
		if err != nil {
			t.Fatal(err)
		}
		return info
	}
	sys, smi := stat("sys"), stat("smi")
	if err := New(c.Profiles["mi300a"], tree.Root()).Render(); err != nil {
		t.Fatal(err)
	}
	if !os.SameFile(sys, stat("sys")) || !os.SameFile(smi, stat("smi")) {
		t.Fatal("a mounted directory was replaced")
	}
	nodes, _ := os.ReadDir(filepath.Join(tree.Root(), topology, "nodes"))
	if len(nodes) != 8 || exists(t, tree, "smi/gpu15") || exists(t, tree, card(15)) {
		t.Fatalf("stale inventory: %d KFD nodes", len(nodes))
	}
}

func TestDevicePlaceholders(t *testing.T) {
	tree, read := rendered(t, catalog(t).Profiles["mi300x"])
	for _, rel := range []string{"dev/kfd", "dev/dri/renderD128", "dev/dri/renderD135"} {
		if read(rel) != "" {
			t.Fatal(rel)
		}
	}
	os.Remove(filepath.Join(tree.Root(), "dev/kfd"))
	os.Mkdir(filepath.Join(tree.Root(), "dev/kfd"), 0o755)
	if err := tree.Render(); err == nil {
		t.Fatal("a directory where /dev/kfd belongs was accepted")
	}
}

func TestProfileSwitchReconcilesStagedDevices(t *testing.T) {
	c := catalog(t)
	tree, _ := rendered(t, c.Profiles["mi300x"])
	for _, slug := range []string{"mi250x", "mi300a", "mi300x"} {
		if err := tree.Switch(c.Profiles[slug]); err != nil {
			t.Fatal(err)
		}
		entries, err := os.ReadDir(filepath.Join(tree.Root(), "dev/dri"))
		if err != nil || len(entries) != len(c.Profiles[slug].Devices) {
			t.Fatalf("%s device inventory: %d, %v", slug, len(entries), err)
		}
		for _, d := range c.Profiles[slug].Devices {
			if !exists(t, tree, fmt.Sprintf("dev/dri/renderD%d", d.RenderMinor)) {
				t.Fatalf("%s missing renderD%d", slug, d.RenderMinor)
			}
		}
	}
}

type recorder struct {
	reconciled        int
	removed, restored []int
}

func (r *recorder) Reconcile(*profile.Profile) error { r.reconciled++; return nil }
func (r *recorder) RemoveDevice(i int) error         { r.removed = append(r.removed, i); return nil }
func (r *recorder) RestoreDevice(i int) error        { r.restored = append(r.restored, i); return nil }

func TestBackend(t *testing.T) {
	p := catalog(t).Profiles["mi300x"]
	b := &recorder{}
	tree := New(p, t.TempDir())
	tree.SetBackend(b)
	if err := tree.Render(); err != nil {
		t.Fatal(err)
	}
	if exists(t, tree, "dev/kfd") || b.reconciled != 1 {
		t.Fatal("with a backend the tree must not make placeholders")
	}
	if err := tree.Switch(p); err != nil || b.reconciled != 2 {
		t.Fatal("a profile switch must reconcile the backend")
	}
	g := fleet.FromProfile(p, "mi300x")[0]
	g.Status = fleet.Crashed
	tree.Apply(&g)
	g.Status = fleet.Healthy
	tree.Apply(&g)
	if fmt.Sprint(b.removed, b.restored) != "[0] [0]" {
		t.Fatalf("crash and recovery bypassed the backend: %v %v", b.removed, b.restored)
	}
}

func TestSchedulablePartitions(t *testing.T) {
	spx := catalog(t).Profiles["mi300x"]
	p, err := profile.Partition(spx, "DPX")
	if err != nil {
		t.Fatal(err)
	}
	tree, read := rendered(t, p)
	for _, d := range p.Devices {
		render := fmt.Sprintf("/drm/renderD%d/device/vendor", d.RenderMinor)
		parent := bound + "/" + d.BDF
		if d.Slice == 0 {
			if read(parent+render) != "0x1002\n" || read(parent+"/current_memory_partition") != "NPS2\n" || read(parent+"/current_compute_partition") != "DPX\n" {
				t.Fatal("first slice is the PCI device")
			}
		} else {
			if !exists(t, tree, xcp(d.Index)+fmt.Sprintf("/drm/renderD%d", d.RenderMinor)) || exists(t, tree, parent+fmt.Sprintf("/drm/card%d", d.Index)) {
				t.Fatal("second slice is an amdgpu_xcp platform device, not another PCI function")
			}
		}
		// rocm_smi takes a card with a vendor file for a PCI device and
		// searches its path for the address forever.
		if exists(t, tree, card(d.Index)+"/vendor") != (d.Slice == 0) || exists(t, tree, card(d.Index)+"/driver") != (d.Slice == 0) {
			t.Fatalf("card%d: only the first slice has the attributes of a PCI device", d.Index)
		}
		// One link to the CPU, one to the sibling, one to each slice elsewhere.
		k := props(read(node(gpuAt(p, d)) + "/properties"))
		if want := profile.ParseBDF(d.BDF).Location() + uint32(d.Slice); k["io_links_count"] != "16" || k["location_id"] != fmt.Sprint(want) {
			t.Fatalf("GPU %d: io_links_count %s, location_id %s", d.Index, k["io_links_count"], k["location_id"])
		}
	}

	g := fleet.FromProfile(p, "mi300x")[0]
	for _, status := range []fleet.Status{fleet.Healthy, fleet.XGMIDown} {
		apply(t, tree, g, func(g *fleet.GPU) { g.Status = status })
		outside := map[fleet.Status]string{fleet.Healthy: "1", fleet.XGMIDown: "0"}[status]
		for link, want := range map[int][5]string{1: {"3", "13", "819200", "819200", "1"}, 2: {"4", "41", "0", "0", outside}} {
			k := props(read(fmt.Sprintf("%s/io_links/%d/properties", node(2), link)))
			if got := [5]string{k["node_to"], k["weight"], k["min_bandwidth"], k["max_bandwidth"], k["flags"]}; got != want {
				t.Errorf("%s: link %d of GPU 0 = %v, want %v", status, link, got, want)
			}
		}
	}
}

// rocm_smi reads the modes from the card, AMD's node labeller from the module
// and only looks whether the available_* files exist.
func TestPartitionModes(t *testing.T) {
	c := catalog(t).Profiles
	dpx, err := profile.Partition(c["mi300x"], "DPX")
	if err != nil {
		t.Fatal(err)
	}
	nps4 := *c["mi300x"]
	nps4.Card.Partition.Memory = "NPS4"
	for _, x := range []struct {
		p                                 *profile.Profile
		current, compute, nps, memoryList string
	}{
		{c["mi300x"], "SPX", "SPX, DPX, QPX, CPX", "NPS1", "NPS1, NPS2, NPS4"},
		{c["mi300a"], "SPX", "SPX, TPX, CPX", "NPS1", ""},
		{c["mi355x"], "SPX", "SPX, DPX, QPX, CPX", "NPS1", "NPS1, NPS2"},
		{dpx, "DPX", "DPX", "NPS2", "NPS1, NPS2, NPS4"},
		{&nps4, "SPX", "QPX, CPX", "NPS4", "NPS1, NPS2, NPS4"},
	} {
		_, read := rendered(t, x.p)
		for _, dir := range []string{card(0), bound + "/" + x.p.Devices[0].BDF} {
			for name, want := range map[string]string{"current_compute_partition": x.current, "available_compute_partition": x.compute,
				"current_memory_partition": x.nps, "available_memory_partition": x.memoryList} {
				if got := read(dir + "/" + name); got != want+"\n" {
					t.Errorf("%s: %s/%s = %q, want %q", x.p.Card.Name, dir, name, got, want)
				}
			}
		}
	}
	tree, read := rendered(t, c["mi210"])
	if exists(t, tree, bound+"/"+c["mi210"].Devices[0].BDF+"/available_compute_partition") || exists(t, tree, card(0)+"/current_compute_partition") {
		t.Fatal("MI210 has no partitions")
	}
	if !regexp.MustCompile(`^[0-9A-F]{24}\n$`).MatchString(read(card(0) + "/driver/module/srcversion")) {
		t.Fatal("module srcversion")
	}
}

func TestDPXRecoveryKeepsTheSibling(t *testing.T) {
	p, err := profile.Partition(catalog(t).Profiles["mi300x"], "DPX")
	if err != nil {
		t.Fatal(err)
	}
	tree, read := rendered(t, p)
	gpus := fleet.FromProfile(p, "mi300x")
	for _, i := range []int{1, 0} {
		g := gpus[i]
		g.Status = fleet.Crashed
		tree.Apply(&g)
		if exists(t, tree, tree.binding(p.Devices[i])) {
			t.Fatalf("slice %d still bound", i)
		}
		if i == 0 && !exists(t, tree, tree.binding(p.Devices[1])) {
			t.Fatal("crashing the first slice unbound the second")
		}
		g.Status = fleet.Healthy
		tree.Apply(&g)
	}
	parent := bound + "/" + p.Devices[0].BDF
	if read(parent+"/drm/renderD128/device/vendor") != "0x1002\n" || read(xcp(1)+"/drm/renderD129/device/modalias") != "platform:amdgpu_xcp_1\n" || read(parent+"/current_memory_partition") != "NPS2\n" {
		t.Fatal("recovery did not restore both slices")
	}
	if exists(t, tree, parent+"/drm/renderD129") {
		t.Fatal("recovery made the second slice a PCI device")
	}
}

func apply(t *testing.T, tree *Tree, g fleet.GPU, change func(*fleet.GPU)) fleet.GPU {
	t.Helper()
	change(&g)
	if err := tree.Apply(&g); err != nil {
		t.Fatal(err)
	}
	return g
}

func TestFaultsReachTheTree(t *testing.T) {
	p := catalog(t).Profiles["mi300x"]
	tree, read := rendered(t, p)
	g := fleet.FromProfile(p, "mi300x")[0]
	ras := node(2) + "/ras/"
	pages := card(0) + "/ras/gpu_vram_bad_pages"
	umc := card(0) + "/ras/umc_err_count"
	if read(umc) != "ue: 0\nce: 0\nde: 0\n" || read(card(0)+"/ras/features") != "feature mask: 0x1\n" {
		t.Fatal("the driver's RAS files at boot")
	}

	g = apply(t, tree, g, func(g *fleet.GPU) { g.Status, g.RetiredPages = fleet.PageRetired, 3 })
	if strings.Count(read(pages), " : 0x00001000 : R\n") != 3 || read(ras+"fatal_error") != "0\n" {
		t.Fatal("retired pages are listed and are not fatal")
	}
	g = apply(t, tree, g, func(g *fleet.GPU) { g.Status, g.RetiredPages = fleet.PageRetired, 5000 })
	if strings.Count(read(pages), "\n") != MaxBadPages {
		t.Fatal("the bad page list is bounded")
	}
	g = apply(t, tree, g, func(g *fleet.GPU) { g.Status, g.RetiredPages, g.ECCErrors = fleet.ECCError, 0, 2 })
	if read(ras+"fatal_error") != "1\n" || read(ras+"ecc_uncorrectable") != "2\n" || read(umc) != "ue: 2\nce: 0\nde: 0\n" || read(pages) != "" {
		t.Fatal("ECC")
	}
	g = apply(t, tree, g, func(g *fleet.GPU) { g.Status, g.ECCErrors = fleet.Crashed, 0 })
	binding := bound + "/" + g.BDF
	if read(ras+"fatal_error") != "1\n" || exists(t, tree, binding) {
		t.Fatal("a crash unbinds the device")
	}
	apply(t, tree, g, func(g *fleet.GPU) { g.Status = fleet.Healthy })
	if read(ras+"fatal_error") != "0\n" || read(umc) != "ue: 0\nce: 0\nde: 0\n" || !strings.Contains(read(binding+"/uevent"), "PCI_SLOT_NAME="+g.BDF) || read(binding+"/current_compute_partition") != "SPX\n" {
		t.Fatal("recovery rebinds the device as rendered")
	}
}

// A crashed card is off the driver and has no DRM node anywhere, while its
// PCI device stays on the bus. Partitions share the PCI function, so one of
// them going away must not unbind the other.
func TestCrashUnbindsTheDriver(t *testing.T) {
	spx := catalog(t).Profiles["mi300x"]
	dpx, err := profile.Partition(spx, "DPX")
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		p            *profile.Profile
		index        int
		gone, remain []string
	}{
		{spx, 1, []string{pciDrv + "/" + spx.Devices[1].BDF, home(spx, spx.Devices[1]) + "/driver",
			home(spx, spx.Devices[1]) + "/drm", "sys/class/drm/card1", "sys/class/drm/renderD129", "dev/dri/renderD129"},
			[]string{"sys/bus/pci/devices/" + spx.Devices[1].BDF + "/vendor", "sys/class/drm/card0", "dev/dri/renderD128"}},
		{dpx, 0, []string{"sys/class/drm/card0", "dev/dri/renderD128"},
			[]string{"sys/bus/pci/drivers/amdgpu/0000:05:00.0", card(1) + "/uevent", "dev/dri/renderD129"}},
		{dpx, 1, []string{"sys/class/drm/card1", "sys/devices/platform/amdgpu_xcp_1", "dev/dri/renderD129"},
			[]string{"sys/bus/pci/drivers/amdgpu/0000:05:00.0", card(0) + "/driver/module/version", "dev/dri/renderD128"}},
	} {
		tree, _ := rendered(t, c.p)
		g := apply(t, tree, fleet.FromProfile(c.p, "mi300x")[c.index], func(g *fleet.GPU) { g.Status = fleet.Crashed })
		for _, rel := range c.gone {
			if exists(t, tree, rel) {
				t.Errorf("%s GPU %d: %s survived the crash", c.p.Card.Partition.Compute, c.index, rel)
			}
		}
		for _, rel := range c.remain {
			if !exists(t, tree, rel) {
				t.Errorf("%s GPU %d: the crash took %s", c.p.Card.Partition.Compute, c.index, rel)
			}
		}
		apply(t, tree, g, func(g *fleet.GPU) { g.Status = fleet.Healthy })
		for _, rel := range append(c.gone, c.remain...) {
			if !exists(t, tree, rel) {
				t.Errorf("%s GPU %d: recovery did not restore %s", c.p.Card.Partition.Compute, c.index, rel)
			}
		}
	}
}

// Exporters poll these files while the simulator rewrites them every second.
func TestReadersNeverSeeAnEmptyFile(t *testing.T) {
	p := catalog(t).Profiles["mi300x"]
	tree, _ := rendered(t, p)
	g := apply(t, tree, fleet.FromProfile(p, "mi300x")[0], func(*fleet.GPU) {}) // creates the ras files
	stop := make(chan struct{})
	var readers sync.WaitGroup
	for _, rel := range []string{node(2) + "/ras/fatal_error", node(2) + "/ras/ecc_uncorrectable",
		node(2) + "/io_links/1/properties", card(0) + "/xgmi_error", card(0) + "/gpu_busy_percent"} {
		readers.Add(1)
		go func() {
			defer readers.Done()
			for reads := 0; ; reads++ {
				if b, err := os.ReadFile(tree.path(rel)); err != nil || len(b) == 0 {
					t.Errorf("%s: read %d: %q, %v", rel, reads, b, err)
					return
				}
				select {
				case <-stop:
					return
				default:
				}
			}
		}()
	}
	for i := range 100 {
		g.Status = []fleet.Status{fleet.Healthy, fleet.XGMIDown}[i%2]
		if err := tree.Apply(&g); err != nil {
			t.Error(err)
			break
		}
	}
	close(stop)
	readers.Wait()
}

func TestXGMILinksNeedBothEnds(t *testing.T) {
	p := catalog(t).Profiles["mi300x"]
	tree, read := rendered(t, p)
	gpus := fleet.FromProfile(p, "mi300x")
	up := func(from, to int) bool {
		t.Helper()
		for i := 1; i < len(p.Devices); i++ {
			k := props(read(fmt.Sprintf("%s/io_links/%d/properties", node(from+2), i)))
			if k["node_to"] == strconv.Itoa(to+2) {
				return k["flags"] == "1"
			}
		}
		t.Fatalf("no link %d-%d", from, to)
		return false
	}
	set := func(i int, s fleet.Status) { apply(t, tree, gpus[i], func(g *fleet.GPU) { g.Status = s }) }

	set(0, fleet.XGMIDown)
	if up(0, 1) || up(1, 0) || !up(1, 2) || read(card(0)+"/xgmi_error") != "1\n" {
		t.Fatal("GPU 0 down")
	}
	if !strings.Contains(read(node(2)+"/io_links/0/properties"), "flags 1\n") {
		t.Fatal("PCIe link to the CPU went down")
	}
	set(1, fleet.XGMIDown)
	set(0, fleet.Healthy)
	if up(0, 1) || !up(0, 2) {
		t.Fatal("a link stays down while one end is down")
	}
	set(1, fleet.Healthy)
	if !up(0, 1) || read(card(0)+"/xgmi_error") != "0\n" {
		t.Fatal("links restored")
	}
}

// Without a host device directory a crash stays inside the root.
func TestCrashManagesOnlyTheConfiguredDeviceDir(t *testing.T) {
	base := catalog(t).Profiles["mi300x"]
	p := *base
	p.Devices = append([]profile.Device(nil), base.Devices...)
	for i := range p.Devices {
		p.Devices[i].RenderMinor += 5 // an iGPU took renderD128
	}
	dev := t.TempDir()
	plant := func() {
		for _, n := range []string{"dri/renderD128", "dri/renderD133", "dri/card0"} {
			writeFile(filepath.Join(dev, n), "")
		}
	}
	there := func(n string) bool { _, err := os.Stat(filepath.Join(dev, n)); return err == nil }
	g := fleet.FromProfile(&p, "mi300x")[0]

	plant()
	unmanaged, _ := rendered(t, &p)
	apply(t, unmanaged, g, func(g *fleet.GPU) { g.Status = fleet.Crashed })
	if !there("dri/renderD133") || !there("dri/card0") {
		t.Fatal("a tree without a device directory removed nodes")
	}

	managed, _ := rendered(t, &p)
	managed.SetHostDev(dev)
	apply(t, managed, g, func(g *fleet.GPU) { g.Status = fleet.Crashed })
	if there("dri/renderD133") || there("dri/card0") || !there("dri/renderD128") {
		t.Fatal("a crash removes the card's own nodes and nothing else")
	}
	apply(t, managed, g, func(g *fleet.GPU) { g.Status = fleet.Healthy })
	binding := bound + "/" + g.BDF + "/drm"
	if !exists(t, managed, binding+"/renderD133") || exists(t, managed, binding+"/renderD128") {
		t.Fatal("recovery binds the profile's render minor")
	}
}

// Entries of the console's virtual partition modes are display state.
func TestVirtualEntriesTouchNothing(t *testing.T) {
	p := catalog(t).Profiles["mi300x"]
	tree, _ := rendered(t, p)
	log := filepath.Join(t.TempDir(), "kmsg")
	tree.SetKernelLog(log)
	physical := fleet.FromProfile(p, "mi300x")[1]
	for _, g := range []fleet.GPU{
		{Index: 40, BDF: physical.BDF, Status: fleet.Crashed},
		{Index: 1, BDF: p.Devices[0].BDF, Status: fleet.Crashed}, // slice 1 of card 0 in CPX
	} {
		for _, write := range []func(*fleet.GPU) error{tree.Apply, tree.Telemetry, tree.SMI} {
			if err := write(&g); err != nil {
				t.Fatal(err)
			}
		}
	}
	if exists(t, tree, card(40)) || exists(t, tree, "smi/gpu40") || !exists(t, tree, bound+"/"+physical.BDF) {
		t.Fatal("a virtual entry changed the rendered tree")
	}
	if _, err := os.Stat(log); err == nil {
		t.Fatal("a virtual entry reached the kernel log")
	}
}

func TestKernelLog(t *testing.T) {
	p := catalog(t).Profiles["mi300x"]
	tree, _ := rendered(t, p)
	path := filepath.Join(t.TempDir(), "kernel.log")
	tree.SetKernelLog(path)
	gpus := fleet.FromProfile(p, "mi300x")
	for _, step := range []struct {
		i int
		s fleet.Status
	}{{0, fleet.Healthy}, {0, fleet.PageRetired}, {0, fleet.Healthy}, {1, fleet.XGMIDown}, {2, fleet.Throttling},
		{3, fleet.Overheating}, {4, fleet.ECCError}, {5, fleet.Crashed}, {5, fleet.Healthy}, {6, fleet.Status("odd")}} {
		apply(t, tree, gpus[step.i], func(g *fleet.GPU) { g.Status, g.RetiredPages, g.ECCErrors = step.s, 2, 3 })
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	// "amdgpu:" lines are the real driver's formats; {n} is its event number.
	want := []string{
		`^amdgpu 0000:05:00\.0: fake-gpu: 2 VRAM page\(s\) retired$`,
		`^amdgpu 0000:05:00\.0: fake-gpu: recovered$`,
		`^amdgpu 0000:27:00\.0: amdgpu: \{4\} socket: 0, die: 0, 1 new uncorrectable hardware errors detected in xgmi_wafl block$`,
		`^amdgpu 0000:47:00\.0: amdgpu: WARN: GPU thermal throttling temperature reached, expect performance decrease\. TEMP_HOTSPOT\.$`,
		`^amdgpu 0000:65:00\.0: amdgpu: ERROR: GPU over temperature range\(SW CTF\) detected!$`,
		`^amdgpu 0000:85:00\.0: amdgpu: \{7\} socket: 0, die: 0, 3 new uncorrectable hardware errors detected in umc block$`,
		`^amdgpu 0000:a7:00\.0: fake-gpu: device lost$`,
		`^amdgpu 0000:a7:00\.0: amdgpu: GPU reset\(1\) succeeded!$`,
		`^amdgpu 0000:c7:00\.0: fake-gpu: status odd$`,
	}
	lines := strings.Split(strings.TrimSpace(string(data)), "\n")
	if len(lines) != len(want) {
		t.Fatalf("%d lines, want %d:\n%s", len(lines), len(want), data)
	}
	for i, pattern := range want {
		if !regexp.MustCompile(pattern).MatchString(lines[i]) {
			t.Errorf("line %d %q does not match %s", i, lines[i], pattern)
		}
	}
}

func TestTelemetry(t *testing.T) {
	p := catalog(t).Profiles["mi300x"]
	tree, read := rendered(t, p)
	attr := func(name string) string { return strings.TrimSpace(read(card(0) + "/" + name)) }
	for name, want := range map[string]string{
		"mem_info_vram_total": "206158430208", "hwmon/hwmon0/power1_cap_max": "750000000", "current_link_speed": "32.0 GT/s PCIe",
		"pp_dpm_sclk": "0: 500Mhz *\n1: 2100Mhz", "hwmon/hwmon0/temp2_label": "junction", "hwmon/hwmon0/freq1_label": "sclk",
		"hwmon/hwmon0/power1_label": "PPT", "hwmon/hwmon0/freq2_input": "900000000", "power_dpm_force_performance_level": "auto",
	} {
		if got := attr(name); got != want {
			t.Errorf("boot %s = %q, want %q", name, got, want)
		}
	}
	g := fleet.FromProfile(p, "mi300x")[0]
	g.Util, g.MemUsedMB, g.TempC, g.PowerW, g.GFXClockMHz, g.MemClockMHz = 91, 4096, 70, 600, 2050, 1100
	if err := tree.Telemetry(&g); err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string]string{
		"gpu_busy_percent": "91", "mem_info_vram_used": "4294967296", "mem_info_vis_vram_used": "4294967296",
		"hwmon/hwmon0/temp1_input": "70000", "hwmon/hwmon0/temp2_input": "76000", "hwmon/hwmon0/temp3_input": "66000",
		"hwmon/hwmon0/power1_input": "600000000", "hwmon/hwmon0/freq1_input": "2050000000", "pp_dpm_sclk": "0: 500Mhz\n1: 2050Mhz *\n2: 2100Mhz",
		"pp_dpm_mclk": "0: 900Mhz\n1: 1100Mhz *\n2: 1300Mhz", "hwmon/hwmon0/freq2_input": "1100000000",
	} {
		if got := attr(name); got != want {
			t.Errorf("live %s = %q, want %q", name, got, want)
		}
	}
	if exists(t, tree, card(0)+"/hwmon/hwmon0/power1_average") {
		t.Error("amdgpu hides power1_average on MI300X")
	}
	mi210, _ := rendered(t, catalog(t).Profiles["mi210"])
	if !exists(t, mi210, card(0)+"/hwmon/hwmon0/power1_average") || exists(t, mi210, card(0)+"/hwmon/hwmon0/power1_input") {
		t.Error("MI210 reports average power")
	}
	if tmp, _ := filepath.Glob(filepath.Join(tree.Root(), card(0), "*.tmp")); len(tmp) != 0 {
		t.Fatalf("temporary files left: %v", tmp)
	}
}

func TestKernelFormats(t *testing.T) {
	p := *catalog(t).Profiles["mi300x"]
	p.Card.Vendor = 0x1002
	p.Card.SubsystemVendor = 0x1028
	p.XGMI.Hive = "0x1234567890abcdef"
	_, read := rendered(t, &p)
	const event = "DRIVER=amdgpu\nPCI_CLASS=38000\nPCI_ID=1002:74A1\nPCI_SUBSYS_ID=1028:74A1\nPCI_SLOT_NAME=0000:05:00.0\n"
	for rel, want := range map[string]string{
		card(0) + "/uevent":                      event,
		bound + "/0000:05:00.0/uevent":           event,
		card(0) + "/xgmi_hive_info/xgmi_hive_id": "1311768467294899695\n",
	} {
		if got := read(rel); got != want {
			t.Errorf("%s = %q, want %q", rel, got, want)
		}
	}
	if got := uevent(profile.Card{Vendor: 0x1d0f, Device: 0x1234, SubsystemVendor: 0x1028, SubsystemDevice: 0x5678}, "0000:01:00.0"); !strings.Contains(got, "PCI_ID=1D0F:1234\n") {
		t.Fatalf("uevent vendor formatting: %q", got)
	}
}

// MI210 cards are bridged in fours. A cable fault stays inside its bridge.
func TestLinksStayInTheHive(t *testing.T) {
	p := catalog(t).Profiles["mi210"]
	tree, read := rendered(t, p)
	apply(t, tree, fleet.FromProfile(p, "mi210")[0], func(g *fleet.GPU) { g.Status = fleet.XGMIDown })
	for _, d := range p.Devices {
		up, down := 0, 0
		for i := 1; exists(t, tree, fmt.Sprintf("%s/io_links/%d", node(gpuAt(p, d)), i)); i++ {
			link := props(read(fmt.Sprintf("%s/io_links/%d/properties", node(gpuAt(p, d)), i)))
			var to int
			fmt.Sscan(link["node_to"], &to)
			if p.HiveID(p.Devices[to-cpus(p)]) != p.HiveID(d) {
				t.Errorf("GPU %d is linked to GPU %d of another hive", d.Index, to-cpus(p))
			}
			if link["flags"] == "1" {
				up++
			} else {
				down++
			}
		}
		want := [2]int{3, 0}
		if d.Index == 0 {
			want = [2]int{0, 3}
		} else if p.HiveID(d) == p.HiveID(p.Devices[0]) {
			want = [2]int{2, 1}
		}
		if got := [2]int{up, down}; got != want {
			t.Errorf("GPU %d: links up, down %v, want %v", d.Index, got, want)
		}
	}
}

func TestFormatting(t *testing.T) {
	for gen, want := range map[uint32]string{0: "Unknown", 1: "2.5 GT/s PCIe", 5: "32.0 GT/s PCIe", 6: "64.0 GT/s PCIe", 7: "Unknown"} {
		if linkSpeed(gen) != want {
			t.Errorf("gen %d: %s", gen, linkSpeed(gen))
		}
	}
	for _, c := range []struct {
		lo, hi, cur uint32
		want        string
	}{{0, 2100, 0, "0: 2100Mhz *"}, {2100, 2100, 0, "0: 2100Mhz *"}, {500, 2100, 500, "0: 500Mhz *\n1: 2100Mhz"}, {500, 2100, 1400, "0: 500Mhz\n1: 1400Mhz *\n2: 2100Mhz"}, {500, 2100, 2200, "0: 500Mhz\n1: 2100Mhz *"}} {
		if got := dpm(c.lo, c.hi, c.cur); got != c.want {
			t.Errorf("dpm(%d, %d, %d) = %q", c.lo, c.hi, c.cur, got)
		}
	}
}

func TestValidationClampingAndHostSwitch(t *testing.T) {
	base := catalog(t).Profiles["mi300x"]
	clone := func() *profile.Profile {
		p := *base
		p.Devices = append([]profile.Device(nil), base.Devices...)
		p.Topology.RootComplexes = append([]profile.RootComplex(nil), base.Topology.RootComplexes...)
		return &p
	}

	badBDF := clone()
	badBDF.Devices[0].BDF = "../escape"
	if err := New(badBDF, t.TempDir()).Render(); err == nil {
		t.Fatal("accepted traversal BDF")
	}
	emptyBDF := clone()
	emptyBDF.Devices[0].BDF = ""
	if err := New(emptyBDF, t.TempDir()).Render(); err == nil {
		t.Fatal("accepted empty BDF")
	}
	badIndex := clone()
	badIndex.Devices[1].Index = 5
	if err := New(badIndex, t.TempDir()).Render(); err == nil {
		t.Fatal("accepted non-contiguous device index")
	}
	badRC := clone()
	badRC.Topology.RootComplexes[0].ID = "../../escape"
	if err := New(badRC, t.TempDir()).Render(); err == nil {
		t.Fatal("accepted traversal root complex ID")
	}

	// Linux dev_t encoding for minor >= 256 must keep major 226.
	dev := linuxDev(226, 260)
	gotMajor := (dev >> 8) & 0xfff
	gotMinor := (dev & 0xff) | ((dev >> 12) &^ 0xff)
	if gotMajor != 226 || gotMinor != 260 {
		t.Fatalf("linuxDev(226, 260) decoded to %d:%d", gotMajor, gotMinor)
	}

	// Negative telemetry and error counts clamp to 0 instead of wrapping uint64.
	tree, read := rendered(t, base)
	g := fleet.FromProfile(base, "mi300x")[0]
	g.Util, g.MemUsedMB, g.TempC, g.PowerW, g.GFXClockMHz, g.MemClockMHz, g.ECCErrors, g.RetiredPages = -5, -100, -10, -50, -200, -100, -3, -2
	if err := tree.Apply(&g); err != nil {
		t.Fatal(err)
	}
	if got := strings.TrimSpace(read(card(0) + "/mem_info_vram_used")); got != "0" {
		t.Fatalf("negative vram wrapped to %s", got)
	}
	if got := strings.TrimSpace(read(card(0) + "/hwmon/hwmon0/power1_input")); got != "0" {
		t.Fatalf("negative power wrapped to %s", got)
	}
	if got := strings.TrimSpace(read(card(0) + "/ras/umc_err_count")); !strings.HasPrefix(got, "ue: 0\n") {
		t.Fatalf("negative ecc wrapped to %q", got)
	}

	// Switching profiles cleans stale card* nodes in staged dev/dri and drops old hostDev nodes while keeping unrelated ones.
	host := t.TempDir()
	for _, n := range []string{"dri/renderD120", "dri/renderD135", "dri/card7"} {
		if err := writeFile(filepath.Join(host, n), ""); err != nil {
			t.Fatal(err)
		}
	}
	if err := writeFile(tree.path("dev/dri/card7"), ""); err != nil {
		t.Fatal(err)
	}
	tree.SetHostDev(host)
	if err := tree.Switch(catalog(t).Profiles["mi300a"]); err != nil {
		t.Fatal(err)
	}
	if exists(t, tree, "dev/dri/card7") || exists(t, tree, "dev/dri/renderD135") {
		t.Fatal("stale staged nodes survived profile shrink")
	}
	if _, err := os.Stat(filepath.Join(host, "dri/card7")); !os.IsNotExist(err) {
		t.Fatal("stale host card7 survived profile shrink")
	}
	if _, err := os.Stat(filepath.Join(host, "dri/renderD120")); err != nil {
		t.Fatal("unrelated host renderD120 was removed")
	}
}

// A card whose root complex has numa_node -1 gets one CPU node and -1 in sysfs.
func withoutNUMA(p profile.Profile) *profile.Profile {
	roots := slices.Clone(p.Topology.RootComplexes)
	for i := range roots {
		roots[i].NUMA = -1
	}
	p.Topology.RootComplexes = roots
	return &p
}

// An APU is part of its own CPU node, so four of them make four nodes of 24
// cores and 128 GiB, each linked to its card and back.
func TestNoNUMAAffinityAPU(t *testing.T) {
	p := withoutNUMA(*catalog(t).Profiles["mi300a"])
	_, read := rendered(t, p)
	if cpus(p) != 4 {
		t.Fatalf("%d CPU nodes, want 4", cpus(p))
	}
	for cpu := range 4 {
		if cores := props(read(node(cpu) + "/properties"))["cpu_cores_count"]; cores != "24" {
			t.Errorf("CPU node %d has %s cores, want 24", cpu, cores)
		}
		if size := props(read(node(cpu) + "/mem_banks/0/properties"))["size_in_bytes"]; size != strconv.FormatUint(128<<30, 10) {
			t.Errorf("CPU node %d has %s bytes, want 128 GiB", cpu, size)
		}
		if got, want := read(fmt.Sprintf("sys/devices/system/node/node%d/cpulist", cpu)), fmt.Sprintf("%d-%d\n", cpu*24, cpu*24+23); got != want {
			t.Errorf("cpulist of node %d is %q, want %q", cpu, got, want)
		}
	}
	for _, d := range p.Devices {
		if read("sys/bus/pci/devices/"+d.BDF+"/numa_node") != "-1\n" {
			t.Fatalf("%s: numa_node not -1", d.BDF)
		}
		gpu := gpuAt(p, d)
		up := props(read(fmt.Sprintf("%s/io_links/0/properties", node(gpu))))
		if up["node_to"] != strconv.Itoa(d.Index) {
			t.Fatalf("%s: link to CPU node %s, want %d", d.BDF, up["node_to"], d.Index)
		}
		// The CPU node links to every other CPU node first, then to its card.
		back := props(read(fmt.Sprintf("%s/io_links/3/properties", node(d.Index))))
		if back["node_from"] != strconv.Itoa(d.Index) || back["node_to"] != strconv.Itoa(gpu) {
			t.Fatalf("%s: link back %v, want node %d to %d", d.BDF, back, d.Index, gpu)
		}
		if got := props(read(node(d.Index) + "/properties"))["io_links_count"]; got != "4" {
			t.Fatalf("CPU node %d has %s io links, want 4", d.Index, got)
		}
	}
	if got := props(read(node(4) + "/properties"))["simd_count"]; got == "0" {
		t.Fatal("node 4 is a CPU, want the first GPU")
	}
}

// A discrete card has no CPU of its own: without NUMA nodes the host is one.
func TestNoNUMAAffinity(t *testing.T) {
	p := withoutNUMA(*catalog(t).Profiles["mi300x"])
	_, read := rendered(t, p)
	for _, d := range p.Devices {
		if up := props(read(fmt.Sprintf("%s/io_links/0/properties", node(1+d.Index)))); up["node_to"] != "0" {
			t.Fatalf("%s: link to CPU node %s, want 0", d.BDF, up["node_to"])
		}
	}
	if got := props(read(node(1) + "/properties"))["simd_count"]; got == "0" {
		t.Fatal("node 1 is a CPU, want the first GPU")
	}
}

// A WSL guest has the card as /dev/dxg and nothing of amdgpu: no KFD, DRM,
// PCI or module directories, and no KFD or render nodes.
func TestWSLTree(t *testing.T) {
	c, err := profile.LoadDir("../../profiles")
	if err != nil {
		t.Fatal(err)
	}
	wsl, native := c.Profiles["rx6900xt"], c.Profiles["mi300x"]
	tree, _ := rendered(t, native)
	if !exists(t, tree, "dev/kfd") || exists(t, tree, "dev/dxg") {
		t.Fatal("a native node has /dev/kfd and no /dev/dxg")
	}
	if err := tree.Switch(wsl); err != nil {
		t.Fatal(err)
	}
	for _, rel := range []string{"dev/dxg", "usr/lib/wsl/lib/libdxcore.so", "usr/lib/wsl/lib/libd3d12.so", "usr/lib/wsl/lib/libd3d12core.so", "sys/class/dmi/id/product_name"} {
		if !exists(t, tree, rel) {
			t.Errorf("%s is missing", rel)
		}
	}
	for _, rel := range []string{"dev/kfd", "dev/dri/renderD128", "sys/class/kfd", "sys/class/drm", "sys/module/amdgpu", "sys/bus/pci"} {
		if exists(t, tree, rel) {
			t.Errorf("%s is there in a guest", rel)
		}
	}
	g := fleet.FromProfile(wsl, "rx6900xt")[0]
	if err := tree.Apply(&g); err != nil || exists(t, tree, "sys/class/drm") {
		t.Fatalf("telemetry wrote amdgpu files: %v", err)
	}
	if err := tree.Switch(native); err != nil {
		t.Fatal(err)
	}
	if exists(t, tree, "dev/dxg") || !exists(t, tree, "dev/kfd") {
		t.Error("back on a native node /dev/dxg stays and /dev/kfd is missing")
	}

	guest := New(wsl, t.TempDir())
	guest.SetBackend(&recorder{})
	if err := guest.Render(); err == nil {
		t.Error("the CUSE backend has no /dev/dxg, yet it was accepted")
	}
}
