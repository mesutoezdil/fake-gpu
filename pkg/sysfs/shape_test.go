package sysfs_test

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/mesutoezdil/fake-gpu/pkg/profile"
	"github.com/mesutoezdil/fake-gpu/pkg/sysfs"
)

// AMD's rocm_smi takes the PCI address from the link target of
// class/drm/cardN and gives up when a node lacks one of KFD's directories.
// This looks at the rendered files only.
func TestDevicesHaveTheKernelsShape(t *testing.T) {
	catalog, err := profile.LoadDir("../../profiles")
	if err != nil {
		t.Fatal(err)
	}
	profiles := catalog.Profiles
	delete(profiles, "rx6900xt") // no amdgpu tree in a guest
	if profiles["dpx"], err = profile.Partition(profiles["mi300x"], "DPX"); err != nil {
		t.Fatal(err)
	}
	for slug, p := range profiles {
		t.Run(slug, func(t *testing.T) {
			root := t.TempDir()
			if err := sysfs.New(p, root).Render(); err != nil {
				t.Fatal(err)
			}
			resolve := func(rel string) string {
				dir, err := filepath.EvalSymlinks(filepath.Join(root, "sys", rel))
				if err != nil {
					t.Error(err)
				}
				return dir
			}
			for _, d := range p.Devices {
				dev := resolve("bus/pci/devices/" + d.BDF)
				if d.Slice > 0 {
					dev = resolve(fmt.Sprintf("devices/platform/amdgpu_xcp_%d", d.Index))
				}
				for _, name := range []string{fmt.Sprintf("card%d", d.Index), fmt.Sprintf("renderD%d", d.RenderMinor)} {
					if got := resolve("class/drm/" + name); got != dev+"/drm/"+name {
						t.Errorf("%s of %s is %s", name, d.BDF, got)
					}
					if got := resolve("class/drm/" + name + "/device"); got != dev {
						t.Errorf("the device of %s is %s, want %s", name, got, dev)
					}
				}
			}
			nodes, _ := filepath.Glob(filepath.Join(root, "sys/class/kfd/kfd/topology/nodes/*"))
			if len(nodes) <= len(p.Devices) {
				t.Errorf("%d KFD nodes for %d GPUs", len(nodes), len(p.Devices))
			}
			for _, node := range nodes {
				for _, name := range []string{"mem_banks/0", "caches", "io_links", "p2p_links", "perf"} {
					if _, err := os.Stat(filepath.Join(node, name)); err != nil {
						t.Error(err)
					}
				}
			}
		})
	}
}
