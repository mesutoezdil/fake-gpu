package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mesutoezdil/fake-gpu/internal/needroot"
	"github.com/mesutoezdil/fake-gpu/pkg/cdi"
	"github.com/mesutoezdil/fake-gpu/pkg/profile"
	"github.com/mesutoezdil/fake-gpu/pkg/sysfs"
	"golang.org/x/sys/unix"
)

// The kernel's encoding must agree with makedev for every number the agent uses.
func TestMakedevMatchesKernelEncoding(t *testing.T) {
	for _, dev := range [][2]uint32{{234, 0}, {226, 0}, {226, 127}, {226, 128}, {226, 191}} {
		if got, want := makedev(dev[0], dev[1]), unix.Mkdev(dev[0], dev[1]); got != want {
			t.Errorf("makedev(%d, %d) = %#x, unix.Mkdev = %#x", dev[0], dev[1], got, want)
		}
	}
}

// A live switch to a larger profile must give the CDI spec character devices
// to point at, and a switch back must not leave the extra ones behind.
func TestCreateDeviceNodesOnProfileSwitch(t *testing.T) {
	needroot.Require(t)
	root := t.TempDir()
	small, err := profile.Load("../../profiles/mi300a.yaml")
	if err != nil {
		t.Fatal(err)
	}
	large, err := profile.Load("../../profiles/mi250x.yaml")
	if err != nil {
		t.Fatal(err)
	}
	tree := sysfs.New(small, root)
	if err := tree.Render(); err != nil {
		t.Fatal(err)
	}
	if err := createDeviceNodes(small, root); err != nil {
		t.Fatal(err)
	}
	old := small
	for _, p := range []*profile.Profile{large, small} {
		if err := tree.Switch(p); err != nil {
			t.Fatal(err)
		}
		if err := switchDeviceNodes(p, nodeNames(old), root); err != nil {
			t.Fatal(err)
		}
		old = p
		for _, device := range cdi.Generate(p, root).Devices {
			for _, node := range device.Edits.Nodes {
				if info, err := os.Stat(node.HostPath); err != nil || info.Mode()&os.ModeCharDevice == 0 {
					t.Errorf("%s: CDI device %s: %s is no character device (%v)", p.Card.Name, device.Name, node.HostPath, err)
				}
			}
		}
		if entries, _ := os.ReadDir(filepath.Join(root, "dev/dri")); len(entries) != 2*len(p.Devices) {
			t.Errorf("%s: %d nodes for %d cards", p.Card.Name, len(entries), len(p.Devices))
		}
	}
}

// A restart with fewer cards knows the old ones only from the staged nodes.
func TestRestartDropsStaleNodes(t *testing.T) {
	needroot.Require(t)
	root := t.TempDir()
	two := &profile.Profile{Devices: []profile.Device{{Index: 0, RenderMinor: 128}, {Index: 1, RenderMinor: 129}}}
	if err := createDeviceNodes(two, root); err != nil {
		t.Fatal(err)
	}
	one := &profile.Profile{Devices: two.Devices[:1]}
	if err := switchDeviceNodes(one, stagedNodes(root), root); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(stagedNodes(root), " "); got != "card0 renderD128" {
		t.Fatalf("nodes left: %s", got)
	}
}

func TestMknodRefusesRealDevices(t *testing.T) {
	needroot.Require(t)
	defer func(f func(string) bool) { realNode = f }(realNode)
	realNode = hasDriver
	// 1:3 is the kernel's null device, so only a node of that name is its own.
	for name, kept := range map[string]bool{"null": true, "renderD128": false} {
		path := filepath.Join(t.TempDir(), name)
		if err := unix.Mknod(path, unix.S_IFCHR|0o600, int(unix.Mkdev(1, 3))); err != nil {
			t.Fatal(err)
		}
		err := mknod(path, 226, 1<<19) // no real card has this number
		if errors.Is(err, errRealDevice) != kept || (err != nil) != kept {
			t.Fatalf("%s: mknod error %v, want a real device error: %v", name, err, kept)
		}
		var st unix.Stat_t
		if err := unix.Stat(path, &st); err != nil {
			t.Fatal(err)
		}
		if got := unix.Major(uint64(st.Rdev)) == 1; got != kept {
			t.Errorf("%s: kept %v, want %v", name, got, kept)
		}
	}
}

// The card's node can be missing while its number still reaches the card.
func TestMknodRefusesRealNumbers(t *testing.T) {
	needroot.Require(t)
	dir, err := os.MkdirTemp("/dev", "fake-gpu-test")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	path := filepath.Join(dir, "null") // 1:3 is the kernel's null device
	if err := mknod(path, 1, 3); !errors.Is(err, errRealDevice) {
		t.Fatalf("mknod error %v, want a real device error", err)
	}
	if _, err := os.Lstat(path); err == nil {
		t.Fatal("the node was left behind")
	}
	defer func() { keepRealNodes = false }()
	keepRealNodes = true
	if err := mknod(path, 1, 3); err != nil {
		t.Fatal(err)
	}
}

// Needs root for mknod; CI runs it with sudo next to the renderer restart test.
func TestCreateDeviceNodes(t *testing.T) {
	needroot.Require(t)
	root := t.TempDir()
	profile := &profile.Profile{Devices: []profile.Device{{Index: 0, RenderMinor: 128}, {Index: 1, RenderMinor: 129}}}
	// A stale plain file where a node belongs is replaced, not kept.
	if err := os.MkdirAll(filepath.Join(root, "dev/dri"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "dev/dri/renderD128"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := createDeviceNodes(profile, root); err != nil {
		t.Fatal(err)
	}
	want := map[string][2]uint32{"kfd": {234, 0}}
	for _, d := range profile.Devices {
		want[fmt.Sprintf("dri/renderD%d", d.RenderMinor)] = [2]uint32{226, uint32(d.RenderMinor)}
		want[fmt.Sprintf("dri/card%d", d.Index)] = [2]uint32{226, uint32(d.Index)}
	}
	for rel, dev := range want {
		var st unix.Stat_t
		if err := unix.Stat(filepath.Join(root, "dev", rel), &st); err != nil {
			t.Fatalf("%s: %v", rel, err)
		}
		if st.Mode&unix.S_IFMT != unix.S_IFCHR {
			t.Errorf("%s is not a character device", rel)
		}
		if st.Mode&0o777 != 0o660 {
			t.Errorf("%s has mode %o", rel, st.Mode&0o777)
		}
		if major, minor := unix.Major(uint64(st.Rdev)), unix.Minor(uint64(st.Rdev)); major != dev[0] || minor != dev[1] {
			t.Errorf("%s = %d:%d, want %d:%d", rel, major, minor, dev[0], dev[1])
		}
	}
}

// A WSL profile gets /dev/dxg and no KFD or render node; switching between
// the two kinds of node leaves nothing of the other behind.
func TestDeviceNodesOfAWSLProfile(t *testing.T) {
	needroot.Require(t)
	root := t.TempDir()
	guest, err := profile.Load("../../profiles/rx6900xt.yaml")
	if err != nil {
		t.Fatal(err)
	}
	native, err := profile.Load("../../profiles/mi300a.yaml")
	if err != nil {
		t.Fatal(err)
	}
	if err := createDeviceNodes(native, root); err != nil {
		t.Fatal(err)
	}
	if err := switchDeviceNodes(guest, nodeNames(native), root); err != nil {
		t.Fatal(err)
	}
	var st unix.Stat_t
	if err := unix.Stat(filepath.Join(root, "dev/dxg"), &st); err != nil || st.Mode&unix.S_IFMT != unix.S_IFCHR || st.Rdev != unix.Mkdev(10, 127) {
		t.Fatalf("/dev/dxg: %v %+v", err, st)
	}
	for _, rel := range []string{"dev/kfd", "dev/dri/card0", "dev/dri/renderD128"} {
		if _, err := os.Lstat(filepath.Join(root, rel)); !os.IsNotExist(err) {
			t.Errorf("%s stays in a guest: %v", rel, err)
		}
	}
	if err := switchDeviceNodes(native, nil, root); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(filepath.Join(root, "dev/dxg")); !os.IsNotExist(err) {
		t.Errorf("/dev/dxg stays on a native node: %v", err)
	}
	if _, err := os.Lstat(filepath.Join(root, "dev/kfd")); err != nil {
		t.Error(err)
	}
}
