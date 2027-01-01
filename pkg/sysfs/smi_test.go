package sysfs

import (
	"fmt"
	"os"
	"strings"
	"testing"

	"github.com/mesutoezdil/fake-gpu/pkg/fleet"
	"github.com/mesutoezdil/fake-gpu/pkg/profile"
)

// The library must report what the sysfs files of the same card say: in DPX
// for every slice, and after the node moved to another profile. Switching one
// tray is display state and leaves the snapshots alone.
func TestSMIStateFollowsTheRenderedProfile(t *testing.T) {
	load := func(slug string) *profile.Profile {
		p, err := profile.Load("../../profiles/" + slug + ".yaml")
		if err != nil {
			t.Fatal(err)
		}
		return p
	}
	dpx, err := profile.Partition(load("mi300x"), "DPX")
	if err != nil {
		t.Fatal(err)
	}
	other := load("mi210")
	tree := New(dpx, t.TempDir())
	f := fleet.New(dpx, "mi300x")
	f.AddCatalog(&profile.Catalog{Slugs: []string{"mi210"}, Profiles: map[string]*profile.Profile{"mi210": other}})

	read := func(rel string) string {
		data, err := os.ReadFile(tree.path(rel))
		if err != nil {
			t.Fatal(err)
		}
		return strings.TrimSpace(string(data))
	}
	compare := func(p *profile.Profile) {
		t.Helper()
		for _, d := range p.Devices {
			dir := card(d.Index - d.Slice) // the kernel has these files on the first slice only
			hex := func(name string) string { return strings.TrimPrefix(read(dir+"/"+name), "0x") }
			snapshot := read(fmt.Sprintf("smi/gpu%d", d.Index)) + "\n"
			for _, line := range []string{
				fmt.Sprintf("slice %d", d.Slice),
				"compute " + read(bound+"/"+d.BDF+"/current_compute_partition"),
				"memory " + read(bound+"/"+d.BDF+"/current_memory_partition"),
				"visible_vram " + read(dir+"/mem_info_vis_vram_total"),
				"gtt " + read(dir+"/mem_info_gtt_total"),
				"unique_id " + read(dir+"/unique_id"),
				"subsystem " + hex("subsystem_vendor") + " " + hex("subsystem_device"),
				"driver " + read(module+"/version"),
				"vram_type " + p.Card.Memory.Type,
				fmt.Sprintf("pcie_gen %d", p.Card.PCIe.Gen),
				fmt.Sprintf("pcie_max_width %d", p.Card.PCIe.MaxWidth),
				fmt.Sprintf("gfx_min %d", p.Card.Clocks.GFXMin),
				fmt.Sprintf("mem_min %d", p.Card.Clocks.MemMin),
				fmt.Sprintf("vram_bit_width %d", p.Card.Memory.BusWidth),
				fmt.Sprintf("l2_cache_kb %d", p.Card.Compute.L2KiB),
			} {
				if !strings.Contains(snapshot, "\n"+line+"\n") {
					t.Errorf("gpu%d lacks %q:\n%s", d.Index, line, snapshot)
				}
			}
			// A profile without a sourced counter frequency leaves the line out.
			if got := strings.Contains(snapshot, "\ngpu_counter_freq "); got != (p.Card.Clocks.CounterKHz != 0) {
				t.Errorf("gpu%d counter frequency line is %v for %d kHz", d.Index, got, p.Card.Clocks.CounterKHz)
			}
		}
	}
	apply := func(gpus []fleet.GPU) {
		t.Helper()
		for i := range gpus {
			if err := tree.Apply(&gpus[i]); err != nil {
				t.Fatal(err)
			}
		}
	}

	if err := tree.Render(); err != nil {
		t.Fatal(err)
	}
	compare(dpx)
	gpus, _ := f.All()
	apply(gpus)
	compare(dpx)

	before := read("smi/gpu0")
	tray, ok := f.SwitchTray(0, "mi210")
	if !ok {
		t.Fatal("tray switch refused")
	}
	apply(tray)
	if after := read("smi/gpu0"); after != before {
		t.Errorf("tray switch changed the snapshot:\n%s", after)
	}

	gpus, p, ok := f.Switch("mi210")
	if !ok {
		t.Fatal("profile switch refused")
	}
	if err := tree.Switch(p); err != nil {
		t.Fatal(err)
	}
	compare(other)
	apply(gpus)
	compare(other)
}
