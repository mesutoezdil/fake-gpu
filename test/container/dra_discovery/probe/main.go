// probe is the mock's side of the discovery check.
//
//	probe render PROFILE DIR    write the profile's tree to DIR
//	probe check PROFILE         compare AMD's findings, JSON on stdin, with it
//
// PARTITION_MODE selects SPX or DPX. Run it from the repository root.
package main

import (
	"encoding/json"
	"fmt"
	"log"
	"maps"
	"os"
	"slices"
	"strings"

	"github.com/mesutoezdil/fake-gpu/pkg/profile"
	"github.com/mesutoezdil/fake-gpu/pkg/sysfs"
)

// devices are GetAMDGPUs' results: attributes by sysfs device name.
type devices map[string]map[string]any

func main() {
	log.SetFlags(0)
	if len(os.Args) < 3 {
		log.Fatal("usage: probe render PROFILE DIR | probe check PROFILE")
	}
	slug := os.Args[2]
	p, err := load(slug)
	if err != nil {
		log.Fatal(err)
	}
	if os.Args[1] == "render" {
		if err := sysfs.New(p, os.Args[3]).Render(); err != nil {
			log.Fatal(err)
		}
		return
	}
	var found devices
	if err := json.NewDecoder(os.Stdin).Decode(&found); err != nil {
		log.Fatalf("%s: AMD's discovery printed no result: %v", slug, err)
	}
	wrong := differences(expected(p), found)
	for _, line := range wrong {
		log.Printf("%s: %s", slug, line)
	}
	if len(wrong) > 0 {
		os.Exit(1)
	}
	fmt.Printf("PASS: %s: AMD's discovery finds all %d devices of the profile, every field right\n", slug, len(found))
}

func load(slug string) (*profile.Profile, error) {
	p, err := profile.Load("profiles/" + slug + ".yaml")
	if err != nil {
		return nil, err
	}
	mode := os.Getenv("PARTITION_MODE")
	if mode == "" {
		mode = "SPX"
	}
	return profile.Partition(p, mode)
}

// expected is what a node with these GPUs should report.
func expected(p *profile.Profile) devices {
	c := p.Card
	want := devices{}
	cpus := 1 // KFD counts the CPU nodes first, one per NUMA node
	for _, rc := range p.Topology.RootComplexes {
		cpus = max(cpus, rc.NUMA+1)
	}
	for i, d := range p.Devices {
		// A partition besides the first is a platform device, not a PCI one.
		name := d.BDF
		if d.Slice > 0 {
			name = fmt.Sprintf("amdgpu_xcp_%d", d.Index)
		}
		root, _ := p.Root(d.BDF)
		slot, _, _ := strings.Cut(d.BDF, ".")
		want[name] = map[string]any{
			"card":                 d.Index,
			"renderD":              d.RenderMinor,
			"nodeId":               cpus + i,
			"pciAddr":              d.BDF,
			"kfdID":                slot + ":0", // shared by the partitions of a GPU
			"pcieRoot":             root.ID,
			"numaNode":             root.NUMA,
			"deviceID":             fmt.Sprintf("0x%x", c.Device),
			"productName":          strings.ReplaceAll(c.ProductName(), " ", "_"),
			"driverVersion":        p.Software.Driver,
			"computePartitionType": strings.ToLower(c.Partition.Compute),
			"memoryPartitionType":  strings.ToLower(c.Partition.Memory),
			"simdCount":            c.Compute.CUs * c.Compute.SIMDPerCU,
			"simdPerCU":            c.Compute.SIMDPerCU,
			"cuCount":              c.Compute.CUs,
			"vramBytes":            c.Memory.VRAM,
		}
	}
	return want
}

// differences lists every device or field that is missing, extra or wrong.
func differences(want, got devices) []string {
	var out []string
	for _, name := range union(want, got) {
		w, g := want[name], got[name]
		if w == nil || g == nil {
			out = append(out, fmt.Sprintf("%s: in the profile %t, found by AMD %t", name, w != nil, g != nil))
			continue
		}
		for _, key := range union(w, g) {
			if a, b := text(w[key]), text(g[key]); a != b {
				out = append(out, fmt.Sprintf("%s %s: profile says %s, AMD reads %s", name, key, a, b))
			}
		}
	}
	return out
}

func union[V any](a, b map[string]V) []string {
	keys := maps.Clone(a)
	maps.Copy(keys, b)
	return slices.Sorted(maps.Keys(keys))
}

// text makes a value comparable with one that went through JSON.
func text(v any) string {
	if f, ok := v.(float64); ok {
		return fmt.Sprintf("%.0f", f)
	}
	return fmt.Sprint(v)
}
