package main

import (
	"strconv"
	"strings"
)

// computeProfile is a compute partition mode of a card with the given XCC
// count, as the amdgpu driver accepts it (__aqua_vanjaram_is_valid_mode) and
// as pkg/mocksmi lists it in amdsmi_get_gpu_accelerator_partition_profile_config.
type computeProfile struct {
	index      int
	mode       string
	partitions int
	xccs       int // XCCs of each partition
	memory     string
}

// computeProfiles lists the modes of a card with xcc XCCs, in the order of
// the driver: SPX, DPX, TPX, QPX, CPX. A card with a single XCC has none.
func computeProfiles(xcc uint32, device, target uint32) []computeProfile {
	if xcc < 2 {
		return nil
	}
	var out []computeProfile
	for _, m := range []struct {
		name  string
		slice int
		valid bool
	}{
		{"SPX", 1, true},
		{"DPX", 2, xcc%4 == 0},
		{"TPX", 3, xcc%3 == 0},
		{"QPX", 4, xcc/4 >= 2},
		{"CPX", int(xcc), true},
	} {
		if !m.valid {
			continue
		}
		out = append(out, computeProfile{len(out), m.name, m.slice, int(xcc) / m.slice, memoryCaps(m.name, device, target)})
	}
	return out
}

// memoryCaps are the memory modes a compute mode can run with. MI300A has no
// NPS switch, and gfx950 (MI350 series) takes NPS2 in QPX and CPX as well.
func memoryCaps(mode string, device, target uint32) string {
	switch mode {
	case "SPX":
		return "NPS1"
	case "DPX":
		return "NPS1,NPS2"
	}
	switch {
	case device == 0x74a0:
		return "NPS1"
	case mode != "TPX" && target >= 90500:
		return "NPS1,NPS2,NPS4"
	}
	return "NPS1,NPS4"
}

func idList(n int) string {
	ids := make([]string, n)
	for i := range ids {
		ids[i] = strconv.Itoa(i)
	}
	return strings.Join(ids, ",")
}
