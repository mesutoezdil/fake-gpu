package sysfs

import (
	"os"
	"testing"

	"github.com/mesutoezdil/fake-gpu/internal/needroot"
	"github.com/mesutoezdil/fake-gpu/pkg/fleet"
	"github.com/mesutoezdil/fake-gpu/pkg/profile"
	"golang.org/x/sys/unix"
)

// A killed agent leaves its character devices behind. Opening one that has no
// driver fails with ENXIO, so the next agent must take them over as they are,
// drop those its profile lacks, and still manage them through a crash.
// Needs root for mknod; CI runs it with sudo.
func TestTakesOverDevicesOfAKilledAgent(t *testing.T) {
	needroot.Require(t)
	profiles := catalog(t).Profiles
	before, after := profiles["mi300x"], profiles["mi300a"]
	host := t.TempDir()
	killed, _ := rendered(t, before)

	type number struct{ major, minor uint32 }
	at := func(path string) (n number, there bool) {
		t.Helper()
		var st unix.Stat_t
		if err := unix.Lstat(path, &st); err == unix.ENOENT {
			return n, false
		} else if err != nil {
			t.Fatal(err)
		}
		if st.Mode&unix.S_IFMT != unix.S_IFCHR {
			t.Fatalf("%s has mode %o, want a character device", path, st.Mode)
		}
		return number{unix.Major(uint64(st.Rdev)), unix.Minor(uint64(st.Rdev))}, true
	}
	plant := func(path string, n number) {
		t.Helper()
		os.Remove(path)
		if err := unix.Mknod(path, unix.S_IFCHR|0o660, int(unix.Mkdev(n.major, n.minor))); err != nil {
			t.Fatal(err)
		}
	}
	// 240 is a major nothing claims, so a node that keeps it was not remade.
	plant(killed.path("dev/kfd"), number{240, 7})
	for _, d := range before.Devices {
		plant(killed.path("dev/dri/"+drmNames(d)[1]), number{240, uint32(d.RenderMinor)})
	}

	tree := New(after, killed.Root())
	if err := tree.Render(); err != nil {
		t.Fatalf("restart over left-over devices: %v", err)
	}
	if n, there := at(tree.path("dev/kfd")); !there || n != (number{240, 7}) {
		t.Errorf("dev/kfd was replaced: %v", n)
	}
	wanted := map[int]profile.Device{}
	for _, d := range after.Devices {
		wanted[d.RenderMinor] = d
	}
	for _, d := range before.Devices {
		n, there := at(tree.path("dev/dri/" + drmNames(d)[1]))
		if _, want := wanted[d.RenderMinor]; there != want || (there && n.major != 240) {
			t.Errorf("%s: there %v as %v, want there %v", drmNames(d)[1], there, n, want)
		}
	}

	if err := os.Mkdir(host+"/dri", 0o755); err != nil {
		t.Fatal(err)
	}
	tree.SetHostDev(host)
	d := after.Devices[0]
	g := apply(t, tree, fleet.FromProfile(after, "mi300a")[0], func(g *fleet.GPU) { g.Status = fleet.Crashed })
	for _, dev := range []string{tree.path("dev"), host} {
		if _, there := at(dev + "/dri/" + drmNames(d)[1]); there {
			t.Errorf("crash left the render node in %s", dev)
		}
	}
	apply(t, tree, g, func(g *fleet.GPU) { g.Status = fleet.Healthy })
	for _, dev := range []string{tree.path("dev"), host} {
		for i, minor := range []int{d.Index, d.RenderMinor} {
			if n, there := at(dev + "/dri/" + drmNames(d)[i]); !there || n != (number{226, uint32(minor)}) {
				t.Errorf("recovery made %s/dri/%s %v, want 226:%d", dev, drmNames(d)[i], n, minor)
			}
		}
	}
}
