package main

import (
	"fmt"
	"github.com/mesutoezdil/fake-gpu/pkg/fleet"
	"math"
	"slices"
	"strconv"
	"strings"

	"github.com/mesutoezdil/fake-gpu/pkg/capture"
)

var commands = []command{
	{name: "default", page: overview},
	{name: "version", help: "Versions of the tool and the driver", page: version},
	{name: "list", help: "The GPUs and their IDs", page: list, opts: []opt{
		{name: "enumeration", short: 'e', help: "Add the DRM, HSA and HIP IDs"}}},
	{name: "static", help: "What does not change while a GPU runs", page: sectioned(static, "partition"), opts: options(static)},
	{name: "firmware", alias: "ucode", help: "Firmware versions", page: firmware, opts: []opt{
		{name: "ucode-list", short: 'f', help: "All firmware (the default)"},
		{name: "fw-list", as: "ucode-list", help: "The same"}}},
	{name: "bad-pages", help: "Memory pages taken out of use", page: badPages, opts: badPageOptions},
	{name: "metric", help: "Load, power, clocks, temperatures and errors", watch: true, page: sectioned(metric), opts: options(metric)},
	{name: "process", help: "Processes with memory on a GPU", watch: true, page: processes, opts: []opt{
		{name: "general", short: 'G', help: "pid, name and memory"},
		{name: "engine", short: 'e', help: "Time on the engines"},
		{name: "pid", short: 'p', args: one, help: "Only this process"},
		{name: "name", short: 'n', args: one, help: "Only processes of this name"}}},
	{name: "topology", help: "How the GPUs are linked", page: topology, opts: topologyOptions()},
	{name: "monitor", alias: "dmon", help: "One line per GPU", watch: true, page: monitor, opts: monitorOptions},
	{name: "xgmi", help: "xGMI links and their state", page: xgmiLinks, opts: xgmiOptions},
	{name: "partition", help: "Compute and memory partitions", page: partitions, opts: partitionOptions},
}

// The versions the mocked library and its profiles report.
const (
	libVersion  = "27.2.0"
	toolVersion = libVersion + "+fake-gpu"
	rocmVersion = "10.2.0"
)

func version(r *request) (page, error) {
	driver := any(na)
	if len(r.node) > 0 {
		driver = r.node[0].driver()
	}
	return page{
		rows: []obj{{{"tool", "AMDSMI Tool"}, {"version", toolVersion}, {"amdsmi_library_version", libVersion}, {"rocm_version", rocmVersion},
			{"amdgpu_version", driver}, {"amd_hsmp_driver_version", na}}},
		text: fmt.Sprintf("AMDSMI Tool: %s | AMDSMI Library version: %s | ROCm version: %s | amdgpu version: %v | amd_hsmp version: %s\n",
			toolVersion, libVersion, rocmVersion, driver, na),
	}, nil
}

// hipID counts from the first GPU's KFD node.
func hipID(r *request, c *card) any {
	first := c.node
	for _, o := range r.node {
		if o.node > 0 {
			first = min(first, o.node)
		}
	}
	if c.node == 0 {
		return na
	}
	return c.node - first
}

func list(r *request) (page, error) {
	var p page
	for _, c := range r.cards {
		ids := obj{{"kfd_id", c.kfdID()}, {"node_id", c.nodeID()}, {"partition_id", c.slice}}
		if r.has("enumeration") {
			hip := any(na)
			if id := c.serial(); id != 0 {
				hip = fmt.Sprintf("GPU-%016x", id)
			}
			ids = append(ids, obj{{"render", fmt.Sprintf("renderD%d", c.RenderMinor)}, {"card", fmt.Sprintf("card%d", c.Index)},
				{"hsa_id", c.nodeID()}, {"hip_id", hipID(r, c)}, {"hip_uuid", hip}}...)
		}
		p.rows = append(p.rows, r.row(c, obj{{"bdf", c.BDF}, {"uuid", c.UUID}}, ids))
		p.csv(r.row(c, obj{{"gpu_bdf", c.BDF}, {"gpu_uuid", c.UUID}}, ids))
	}
	return p, nil
}

// csv adds a record to the only CSV table.
func (p *page) csv(o obj) {
	if p.tables == nil {
		p.tables = [][]obj{nil}
	}
	p.tables[0] = append(p.tables[0], o)
}

// section is a part of static or metric with its option. It may print more
// than one key.
type section struct {
	opt
	get func(*request, *card) obj
}

func options(all []section) []opt {
	var out []opt
	for _, s := range all {
		out = append(out, s.opt)
	}
	return out
}

func sectioned(all []section, onRequest ...string) func(*request) (page, error) {
	return func(r *request) (page, error) {
		if err := checkClocks(r); err != nil {
			return page{}, err
		}
		var p page
		for _, c := range r.cards {
			row := r.row(c)
			for _, s := range all {
				if r.wants(s.key(), options(all)) && (r.has(s.name) || !slices.Contains(onRequest, s.name)) {
					row = append(row, s.get(r, c)...)
				}
			}
			p.rows = append(p.rows, row)
		}
		p.json = obj{{"gpu_data", p.rows}}
		return p, nil
	}
}

// nothing is a record whose values the mock does not have.
func nothing(keys string) obj {
	var o obj
	for _, k := range strings.Fields(keys) {
		o = append(o, pair{k, na})
	}
	return o
}

// absent is a section with a single value the mock does not have.
func absent(keys string) func(*request, *card) obj {
	return func(*request, *card) obj { return nothing(keys) }
}

var static = []section{
	{opt{name: "asic", short: 'a', help: "Chip and its IDs"}, func(r *request, c *card) obj {
		serial := any(na)
		if id := c.serial(); id != 0 {
			serial = fmt.Sprintf("0x%016X", id)
		}
		return obj{{"asic", obj{{"market_name", c.Name}, {"vendor_id", "0x1002"}, {"vendor_name", "Advanced Micro Devices Inc. [AMD/ATI]"},
			{"subvendor_id", hexID(c.number(1, "subsystem_vendor"), 4)}, {"device_id", hexID(known(c.DeviceID), 4)},
			{"subsystem_id", hexID(c.number(1, "subsystem_device"), 4)}, {"rev_id", hexID(c.number(1, "revision"), 2)},
			{"asic_serial", serial}, {"oam_id", na}, {"num_compute_units", known(c.ComputeUnits)}, {"target_graphics_version", c.target()}}}}
	}},
	{opt{name: "bus", short: 'b', help: "PCIe address and limits"}, func(r *request, c *card) obj {
		speed := c.device("max_link_speed")
		gen := any(na)
		if g := capture.PCIeGen(speed); g > 0 {
			gen = fmt.Sprintf("Gen %d", g)
		}
		return obj{{"bus", obj{{"bdf", c.BDF}, {"max_pcie_width", c.number(1, "max_link_width")}, {"max_pcie_speed", transfers(speed)},
			{"pcie_interface_version", gen}, {"slot_type", na}}}}
	}},
	{opt{name: "vbios", short: 'V', help: "VBIOS"}, func(*request, *card) obj {
		return obj{{"vbios", nothing("name build_date part_number version")}}
	}},
	{opt{name: "limit", short: 'l', help: "Power and temperature limits"}, func(r *request, c *card) obj {
		return obj{{"limit", obj{{"max_power", in(orCap(c, "cap_max"), "W")}, {"min_power", in(c.cap("cap_min"), "W")},
			{"socket_power", in(orCap(c, "cap"), "W")},
			{"slowdown_edge_temperature", in(c.temp(1, "crit"), "C")}, {"slowdown_hotspot_temperature", in(c.temp(2, "crit"), "C")},
			{"slowdown_vram_temperature", in(c.temp(3, "crit"), "C")}, {"shutdown_edge_temperature", in(c.temp(1, "emergency"), "C")},
			{"shutdown_hotspot_temperature", in(c.temp(2, "emergency"), "C")}, {"shutdown_vram_temperature", in(c.temp(3, "emergency"), "C")}}}}
	}},
	{opt{name: "driver", short: 'd', help: "Kernel driver"}, func(r *request, c *card) obj {
		return obj{{"driver", obj{{"name", "amdgpu"}, {"version", c.driver()}}}}
	}},
	{opt{name: "board", short: 'B', help: "Board"}, func(r *request, c *card) obj {
		return obj{{"board", obj{{"model_number", na}, {"product_serial", na}, {"fru_id", na}, {"product_name", orNA(c.device("product_name"))},
			{"manufacturer_name", na}}}}
	}},
	{opt{name: "ras", short: 'r', help: "Error handling"}, func(*request, *card) obj {
		return obj{{"ras", nothing("eeprom_version bad_page_threshold parity_schema single_bit_schema double_bit_schema poison_schema ecc_block_state")}}
	}},
	{opt{name: "partition", short: 'p', help: "Partition modes"}, func(r *request, c *card) obj {
		return obj{{"partition", obj{{"accelerator_partition", c.mode("compute")}, {"memory_partition", c.mode("memory")}, {"partition_id", c.slice}}}}
	}},
	{opt{name: "soc-pstate", short: 'P', help: "SoC power state policy"}, absent("soc_pstate")},
	{opt{name: "xgmi-plpd", short: 'x', help: "xGMI link power down policy"}, absent("xgmi_plpd")},
	{opt{name: "process-isolation", short: 'R', help: "Process isolation"}, absent("process_isolation")},
	{opt{name: "numa", short: 'u', help: "NUMA node"}, func(r *request, c *card) obj {
		node := c.number(1, "numa_node")
		return obj{{"numa", obj{{"node", node}, {"affinity", node}, {"cpu_affinity", na}, {"socket_affinity", na}}}}
	}},
	{opt{name: "vram", short: 'v', help: "Memory"}, func(r *request, c *card) obj {
		total, _, _ := c.memory("vram")
		return obj{{"vram", obj{{"type", orNA(c.VRAMType)}, {"vendor", orNA(c.device("mem_info_vram_vendor"))}, {"size", in(int(total>>20), "MB")},
			{"bit_width", busWidth(c)}, {"max_bandwidth", quantity{na, "GB/s"}}}}}
	}},
	{opt{name: "cache", short: 'c', help: "Caches"}, absent("cache_info")},
	{opt{name: "clock", short: 'C', args: some, help: "Clock levels, of all clocks or those named"}, func(r *request, c *card) obj {
		var o obj
		for _, name := range clockNames {
			if want := r.set["clock"]; len(want) > 0 && !slices.ContainsFunc(want, func(w string) bool { n, _ := clockName(w); return n == name }) {
				continue
			}
			mhz, current := c.clock(clockFiles[name])
			if len(mhz) == 0 {
				o = append(o, pair{name, na})
				continue
			}
			var levels obj
			for i, v := range mhz {
				levels = append(levels, pair{fmt.Sprintf("Level %d", i), fmt.Sprintf("%d MHz", v)})
			}
			at := any(current)
			if current < 0 {
				at = na
			}
			o = append(o, pair{name, obj{{"current level", at}, {"frequency_levels", levels}}})
		}
		return obj{{"clock", o}}
	}},
}

var clockNames = strings.Fields("sys mem df soc dcef vclk0 vclk1 dclk0 dclk1")

// clockAliases are the names the real tool takes for the same clocks.
var clockAliases = map[string]string{"gfx": "sys", "gfx0": "sys", "sclk": "sys", "mclk": "mem", "fclk": "df", "socclk": "soc"}

// clockName resolves a name of --clock to one of clockNames.
func clockName(w string) (string, bool) {
	w = strings.ToLower(w)
	if a, ok := clockAliases[w]; ok {
		w = a
	}
	return w, slices.Contains(clockNames, w)
}

var clockFiles = map[string]string{"sys": "sclk", "mem": "mclk", "df": "fclk", "soc": "socclk", "dcef": "dcefclk",
	"vclk0": "vclk", "vclk1": "vclk1", "dclk0": "dclk", "dclk1": "dclk1"}

// checkClocks refuses names static --clock does not know. For metric the
// option takes none.
func checkClocks(r *request) error {
	for _, w := range r.set["clock"] {
		if _, ok := clockName(w); !ok {
			return failf(-5, "Value '%s' is not of valid type or format. Run 'amd-smi static -h' for more info.", w)
		}
	}
	return nil
}

// orCap is a power cap, which the snapshot has as well.
func orCap(c *card, which string) any {
	if w := c.cap(which); w != na {
		return w
	}
	return known(uint32(c.PowerCapW))
}

func busWidth(c *card) any {
	if c.node > 0 {
		for _, line := range strings.Split(c.file(fmt.Sprintf("%s/%d/mem_banks/0/properties", kfdNodes, c.node)), "\n") {
			if v, ok := strings.CutPrefix(line, "width "); ok {
				if bits, err := strconv.Atoi(strings.TrimSpace(v)); err == nil {
					return in(bits, "bit")
				}
			}
		}
	}
	return na
}

// transfers is a link speed such as "32.0 GT/s PCIe".
func transfers(speed string) any {
	number, _, _ := strings.Cut(speed, " ")
	v, err := strconv.ParseFloat(number, 64)
	if err != nil {
		return na
	}
	return quantity{v, "GT/s"}
}

func mb(bytes uint64) any { return quantity{int(bytes >> 20), "MB"} }

var metric = []section{
	{opt{name: "usage", short: 'u', help: "Load"}, func(r *request, c *card) obj {
		return obj{{"usage", append(obj{{"gfx_activity", in(c.Util, "%")}, {"umc_activity", in(c.number(1, "mem_busy_percent"), "%")}},
			nothing("mm_activity vcn_activity jpeg_activity gfx_busy_inst jpeg_busy vcn_busy")...)}}
	}},
	{opt{name: "power", short: 'p', help: "Power and throttling"}, func(r *request, c *card) obj {
		throttled := "UNTHROTTLED"
		if c.Throttled {
			throttled = "THROTTLED"
		}
		return obj{{"power", obj{{"socket_power", in(c.PowerW, "W")}, {"gfx_voltage", na}, {"soc_voltage", na}, {"mem_voltage", na},
			{"throttle_status", throttled}, {"power_management", na}}}}
	}},
	{opt{name: "clock", short: 'c', help: "Clocks"}, func(r *request, c *card) obj {
		var o obj
		for _, name := range strings.Fields("gfx_0 gfx_1 gfx_2 gfx_3 gfx_4 gfx_5 gfx_6 gfx_7 mem_0 vclk_0 vclk_1 vclk_2 vclk_3 dclk_0 dclk_1 dclk_2 dclk_3 fclk_0 socclk_0") {
			fields := nothing("clk min_clk max_clk clk_locked deep_sleep")
			switch name {
			case "gfx_0":
				fields = clocks(c, "sclk", c.GFXClockMHz, c.GFXMaxMHz)
			case "mem_0":
				fields = clocks(c, "mclk", c.MemClockMHz, c.MemMaxMHz)
			}
			o = append(o, pair{name, fields})
		}
		return obj{{"clock", o}}
	}},
	{opt{name: "temperature", short: 't', help: "Temperatures"}, func(r *request, c *card) obj {
		return obj{{"temperature", obj{{"edge", in(c.edge(), "C")}, {"hotspot", in(c.temp(2, "input"), "C")}, {"mem", in(c.temp(3, "input"), "C")}}}}
	}},
	{opt{name: "pcie", short: 'P', help: "PCIe link"}, func(r *request, c *card) obj {
		return obj{{"pcie", append(obj{{"width", c.number(1, "current_link_width")}, {"speed", transfers(c.device("current_link_speed"))},
			{"bandwidth", na}, {"replay_count", c.number(1, "pcie_replay_count")}},
			nothing("l0_to_recovery_count replay_roll_over_count nak_sent_count nak_received_count current_bandwidth_sent current_bandwidth_received max_packet_size lc_perf_other_end_recovery")...)}}
	}},
	{opt{name: "ecc", short: 'e', help: "Error counts"}, func(r *request, c *card) obj {
		return obj{{"ecc", append(obj{{"total_correctable_count", c.corrected()}, {"total_uncorrectable_count", c.ECCErrors}},
			nothing("total_deferred_count cache_correctable_count cache_uncorrectable_count")...)}}
	}},
	{opt{name: "ecc-blocks", short: 'k', help: "Error counts per block"}, absent("ecc_blocks")},
	{opt{name: "fan", short: 'f', help: "Fan"}, func(*request, *card) obj { return obj{{"fan", nothing("speed max rpm usage")}} }},
	{opt{name: "voltage-curve", short: 'C', help: "Voltage curve"}, func(*request, *card) obj {
		return obj{{"voltage_curve", nothing("point_0_frequency point_0_voltage point_1_frequency point_1_voltage point_2_frequency point_2_voltage")}}
	}},
	{opt{name: "overdrive", short: 'o', help: "Overdrive"}, absent("overdrive mem_overdrive")},
	{opt{name: "perf-level", short: 'l', help: "Performance level"}, func(r *request, c *card) obj {
		level := c.device("power_dpm_force_performance_level")
		if level != "" {
			level = "AMDSMI_DEV_PERF_LEVEL_" + strings.ToUpper(level)
		}
		return obj{{"perf_level", orNA(level)}}
	}},
	{opt{name: "xgmi-err", short: 'x', help: "xGMI errors"}, func(r *request, c *card) obj {
		names := map[string]string{"0": "NO_ERRORS", "1": "ERROR", "2": "MULTIPLE_ERRORS"}
		state := names[c.device("xgmi_error")]
		if state != "" {
			state = "AMDSMI_XGMI_STATUS_" + state
		}
		return obj{{"xgmi_err", orNA(state)}}
	}},
	{opt{name: "voltage", short: 'V', help: "Voltage"}, func(*request, *card) obj { return obj{{"voltage", nothing("vddboard")}} }},
	{opt{name: "energy", short: 'E', help: "Energy used"}, absent("energy")},
	{opt{name: "mem-usage", short: 'm', help: "Memory in use"}, func(r *request, c *card) obj {
		var o obj
		for _, h := range [][2]string{{"vram", "vram"}, {"visible_vram", "vis_vram"}, {"gtt", "gtt"}} {
			total, used, ok := c.memory(h[1])
			if !ok {
				o = append(o, nothing("total_"+h[0]+" used_"+h[0]+" free_"+h[0])...)
				continue
			}
			o = append(o, obj{{"total_" + h[0], mb(total)}, {"used_" + h[0], mb(used)}, {"free_" + h[0], mb(total - min(used, total))}}...)
		}
		return obj{{"mem_usage", o}}
	}},
	{opt{name: "violation", short: 'v', as: "throttle", help: "Limits hit, as counters"}, func(_ *request, c *card) obj {
		o := nothing("accumulation_counter")
		reasons := "prochot ppt socket_thermal vr_thermal hbm_thermal gfx_clk_below_host_limit gfx_clk_below_host_limit_power " +
			"gfx_clk_below_host_limit_thermal total_gfx_clk_below_host_limit low_utilization"
		active := c.limit()
		for _, kind := range strings.Fields("_accumulated _violation_status _violation_activity") {
			for _, reason := range strings.Fields(reasons) {
				var v any = na
				switch {
				case kind == "_accumulated":
				case reason == active && kind == "_violation_status":
					v = "ACTIVE"
				case reason == active:
					v = in(100, "%")
				case kind == "_violation_status" && (reason == "ppt" || reason == "socket_thermal"):
					v = "NOT ACTIVE"
				case reason == "ppt" || reason == "socket_thermal":
					v = in(0, "%")
				}
				o = append(o, pair{reason + kind, v})
			}
		}
		return obj{{"throttle", o}}
	}},
	{opt{name: "throttle", short: 'T', help: "The same"}, func(*request, *card) obj { return nil }},
}

// corrected is the count of corrected errors, which newer trees have.
func (c *card) corrected() any {
	for _, line := range strings.Split(c.device("ras/umc_err_count"), "\n") {
		if v, ok := strings.CutPrefix(line, "ce: "); ok {
			if n, err := strconv.Atoi(strings.TrimSpace(v)); err == nil {
				return n
			}
		}
	}
	return na
}

func clocks(c *card, table string, now int, highest uint32) obj {
	lo, hi, sleep := any(na), known(highest), any(na)
	if mhz, _ := c.clock(table); len(mhz) > 0 {
		floor := int(slices.Min(mhz))
		lo, hi, sleep = floor, int(slices.Max(mhz)), "DISABLED"
		if now < floor {
			sleep = "ENABLED"
		}
	}
	return obj{{"clk", in(now, "MHz")}, {"min_clk", in(lo, "MHz")}, {"max_clk", in(hi, "MHz")}, {"clk_locked", na}, {"deep_sleep", sleep}}
}

func firmware(r *request) (page, error) {
	var p page
	for _, c := range r.cards {
		p.rows = append(p.rows, r.row(c, nothing("fw_list")))
	}
	return p, nil
}

var badPageOptions = []opt{
	{name: "retired", short: 'r', help: "Pages out of use"},
	{name: "pending", short: 'p', help: "Pages to be taken out at the next reset"},
	{name: "un-res", short: 'u', help: "Pages that could not be taken out"},
}

func badPages(r *request) (page, error) {
	var p page
	for _, c := range r.cards {
		pages, ok := c.badPages()
		row := r.row(c)
		for i, letter := range []string{"R", "P", "F"} {
			if o := badPageOptions[i]; r.wants(o.name, badPageOptions) {
				found := pages[pageStates[letter]]
				v := any(found)
				switch {
				case !ok:
					v = na
				case len(found) == 0:
					v = "No bad pages found."
				case len(found) == 1:
					v = found[0]
				}
				row = append(row, pair{strings.ReplaceAll(o.name, "-", "_"), v})
			}
		}
		p.rows = append(p.rows, row)
	}
	return p, nil
}

const idle = "No running processes detected"

// clients are the records of a GPU's processes, filtered by --pid and --name.
func clients(r *request, c *card) []obj {
	general, engine := r.has("general"), r.has("engine")
	if general && engine {
		general, engine = false, false
	}
	var out []obj
	for _, p := range c.processes() {
		if pid, ok := r.set["pid"]; ok && pid[0] != strconv.Itoa(p.pid) {
			continue
		}
		if name, ok := r.set["name"]; ok && !strings.EqualFold(name[0], na) {
			continue // the mock knows no names
		}
		size := func(bytes uint64) any {
			if r.format != "" {
				return quantity{bytes, "B"}
			}
			return readable(bytes)
		}
		o := obj{{"name", na}, {"pid", p.pid}}
		if !engine {
			if !general {
				o = append(o, pair{"memory_usage", obj{{"gtt_mem", na}, {"cpu_mem", na}, {"vram_mem", size(p.vram)}}})
			}
			o = append(o, pair{"mem_usage", size(p.vram)})
		}
		if !general {
			o = append(o, pair{"usage", obj{{"gfx", na}, {"enc", na}}})
		}
		out = append(out, append(o, pair{"cu_occupancy", na}))
	}
	return out
}

func readable(bytes uint64) string {
	v, unit := float64(bytes), "B"
	for _, next := range []string{"KB", "MB", "GB", "TB"} {
		if v < 1024 {
			break
		}
		v, unit = v/1024, next
	}
	return fmt.Sprintf("%.1f %s", v, unit)
}

func processList(r *request, c *card) []any {
	var out []any
	for _, o := range clients(r, c) {
		out = append(out, obj{{"process_info", o}})
	}
	if out == nil {
		out = []any{obj{{"process_info", idle}}}
	}
	return out
}

func processes(r *request) (page, error) {
	if pid, ok := r.set["pid"]; ok {
		if _, err := strconv.ParseUint(pid[0], 10, 31); err != nil {
			return page{}, failf(-5, "Value '%s' is not of valid type or format. Run 'amd-smi process -h' for more info.", pid[0])
		}
	}
	var p page
	var text strings.Builder
	for _, c := range r.cards {
		all := processList(r, c)
		p.rows = append(p.rows, r.row(c, obj{{"process_list", all}}))
		row := r.row(c)
		human(&text, 0, row)
		for _, info := range all {
			human(&text, 1, info.(obj))
			p.csv(append(slices.Clone(row), info.(obj)...))
		}
		text.WriteByte('\n')
	}
	p.text = text.String()
	return p, nil
}

// column of the monitor. An extra one is printed only when its option is
// given.
type column struct {
	option, key, head string
	width             int
	extra             bool
	get               func(*card) any
}

var monitorOptions = []opt{
	{name: "power-usage", short: 'p', help: "Power and its cap"},
	{name: "temperature", short: 't', help: "Hotspot and memory temperature"},
	{name: "gfx", short: 'u', help: "Graphics clock and load"},
	{name: "mem", short: 'm', help: "Memory clock and load"},
	{name: "encoder", short: 'n', help: "Encoder"},
	{name: "decoder", short: 'd', help: "Decoder"},
	{name: "ecc", short: 'e', help: "Error counts and PCIe replays"},
	{name: "vram-usage", short: 'v', help: "Memory in use"},
	{name: "pcie", short: 'r', help: "PCIe bandwidth"},
	{name: "process", short: 'q', help: "Add the processes"},
	{name: "violation", short: 'V', help: "Limits hit"},
}

func unknown(*card) any { return na }

func megabytes(value func(total, used uint64) uint64) func(*card) any {
	return func(c *card) any {
		total, used, _ := c.memory("vram")
		return mb(value(total, used))
	}
}

var columns = []column{
	{"power-usage", "power_usage", "POWER", 7, false, func(c *card) any { return in(c.PowerW, "W") }},
	{"power-usage", "max_power", "PWR_CAP", 9, true, func(c *card) any { return in(orCap(c, "cap"), "W") }},
	{"temperature", "hotspot_temperature", "GPU_T", 8, false, func(c *card) any { return in(c.temp(2, "input"), "C") }},
	{"temperature", "memory_temperature", "MEM_T", 8, false, func(c *card) any { return in(c.temp(3, "input"), "C") }},
	{"gfx", "gfx_clk", "GFX_CLK", 10, false, func(c *card) any { return in(c.GFXClockMHz, "MHz") }},
	{"gfx", "gfx", "GFX%", 7, false, func(c *card) any { return in(c.Util, "%") }},
	{"mem", "mem", "MEM%", 7, false, func(c *card) any { return in(c.number(1, "mem_busy_percent"), "%") }},
	{"mem", "mem_clock", "MEM_CLOCK", 11, true, func(c *card) any { return in(c.MemClockMHz, "MHz") }},
	{"encoder", "encoder", "ENC%", 7, false, unknown},
	{"encoder", "vclock", "VCLOCK", 10, true, unknown},
	{"decoder", "decoder", "DEC%", 7, false, unknown},
	{"decoder", "dclock", "DCLOCK", 10, true, unknown},
	{"ecc", "single_bit_ecc", "SINGLE_ECC", 12, true, (*card).corrected},
	{"ecc", "double_bit_ecc", "DOUBLE_ECC", 12, true, func(c *card) any { return c.ECCErrors }},
	{"ecc", "pcie_replay", "PCIE_REPLAY", 13, true, func(c *card) any { return c.number(1, "pcie_replay_count") }},
	{"vram-usage", "vram_used", "VRAM_USED", 11, true, megabytes(func(_, used uint64) uint64 { return used })},
	{"vram-usage", "vram_free", "VRAM_FREE", 12, true, megabytes(func(total, used uint64) uint64 { return total - min(used, total) })},
	{"vram-usage", "vram_total", "VRAM_TOTAL", 12, true, megabytes(func(total, _ uint64) uint64 { return total })},
	{"vram-usage", "vram_percent", "VRAM%", 9, true, func(c *card) any {
		total, used, _ := c.memory("vram")
		if total == 0 {
			return na
		}
		return quantity{math.Round(float64(used)/float64(total)*1e4) / 100, "%"}
	}},
	{"pcie", "pcie_bw", "PCIE_BW", 12, true, unknown},
	{"violation", "pviol", "PVIOL", 7, true, func(c *card) any { return limitShare(c, "ppt") }},
	{"violation", "tviol", "TVIOL", 7, true, func(c *card) any { return limitShare(c, "socket_thermal") }},
	{"violation", "tviol_active", "TVIOL_ACTIVE", 14, true, func(c *card) any {
		if c.limit() == "socket_thermal" {
			return "ACTIVE"
		}
		return "NOT ACTIVE"
	}},
	{"violation", "phot_tviol", "PHOT_TVIOL", 12, true, unknown},
	{"violation", "vr_tviol", "VR_TVIOL", 10, true, unknown},
	{"violation", "hbm_tviol", "HBM_TVIOL", 11, true, unknown},
	{"violation", "gfx_clkviol", "GFX_CLKVIOL", 13, true, unknown},
}

func monitor(r *request) (page, error) {
	var text strings.Builder
	left := func(c *card) string {
		stamp := ""
		if r.stamp != 0 {
			stamp = fmt.Sprintf("%10v  ", r.stamp)
			if c == nil {
				stamp = fmt.Sprintf("%10s  ", "TIMESTAMP")
			}
		}
		if c == nil {
			return stamp + "GPU"
		}
		return fmt.Sprintf("%s%3d", stamp, c.Index)
	}
	// Asking only for the processes leaves the usual columns.
	given := func(o opt) bool { return o.name != "process" && r.has(o.name) }
	usual := !slices.ContainsFunc(monitorOptions, given)
	shown := slices.DeleteFunc(slices.Clone(columns), func(c column) bool { return usual && c.extra || !usual && !r.has(c.option) })

	text.WriteString(left(nil) + "  XCP")
	for _, col := range shown {
		fmt.Fprintf(&text, "%*s", col.width, col.head)
	}
	if usual {
		fmt.Fprintf(&text, "%16s", "VRAM_USAGE")
	}
	text.WriteByte('\n')

	var p page
	for _, c := range r.cards {
		row := r.row(c, obj{{"xcp", c.slice}})
		fmt.Fprintf(&text, "%s%5d", left(c), c.slice)
		for _, col := range shown {
			v := col.get(c)
			row = append(row, pair{col.key, v})
			fmt.Fprintf(&text, "%*s", col.width, fmt.Sprint(v))
		}
		if usual {
			total, used, _ := c.memory("vram")
			gb := func(b uint64) float64 { return math.Round(float64(b)/(1<<30)*10) / 10 }
			row = append(row, obj{{"vram_used", quantity{gb(used), "GB"}}, {"vram_total", quantity{gb(total), "GB"}}}...)
			fmt.Fprintf(&text, "%16s", fmt.Sprintf("%5.1f/%5.1f GB", gb(used), gb(total)))
		}
		text.WriteByte('\n')
		p.csv(slices.Clone(row))
		if r.has("process") {
			row = append(row, pair{"process_list", processList(r, c)})
		}
		p.rows = append(p.rows, row)
	}
	if r.has("process") {
		var table []obj
		const line = "%s%19v%9v%10v%10v%10v%10v%9v\n"
		fmt.Fprintf(&text, "\nPROCESS INFO:\n"+line, left(nil), "NAME", "PID", "GTT_MEM", "CPU_MEM", "VRAM_MEM", "MEM_USG", "CU%")
		for _, c := range r.cards {
			found := c.processes()
			for _, m := range found {
				fmt.Fprintf(&text, line, left(c), na, m.pid, na, na, readable(m.vram), readable(m.vram), na)
			}
			if len(found) == 0 {
				fmt.Fprintf(&text, line, left(c), na, na, na, na, na, na, na)
			}
			for _, info := range processList(r, c) {
				table = append(table, append(r.row(c), info.(obj)...))
			}
		}
		p.tables = append(p.tables, table)
	}
	p.text = text.String()
	return p, nil
}

// matrix is one property of the links between all pairs of GPUs.
type matrix struct {
	opt
	title, key, csv string
	get             func(l link, self bool) any
}

func perLink(self any, get func(link) any) func(link, bool) any {
	return func(l link, same bool) any {
		if same {
			return self
		}
		return get(l)
	}
}

func noLinkData(link) any { return na }

var matrices = []matrix{
	{opt{name: "access", short: 'a', help: "Which GPUs reach each other directly"}, "ACCESS TABLE", "link_status", "link_accessibility",
		perLink("ENABLED", func(l link) any {
			switch {
			case l.direct:
				return "ENABLED"
			case l.kind == na:
				return na
			}
			return "DISABLED"
		})},
	{opt{name: "weight", short: 'w', help: "Weight of the links"}, "WEIGHT TABLE", "weight", "weight", perLink(0, func(l link) any { return l.weight })},
	{opt{name: "hops", short: 'o', help: "Hops between GPUs"}, "HOPS TABLE", "num_hops", "hops", perLink(0, func(l link) any { return l.hops })},
	{opt{name: "link-type", short: 't', help: "Type of the links"}, "LINK TYPE TABLE", "link_type", "link_type", perLink("SELF", func(l link) any { return l.kind })},
	{opt{name: "numa-bw", short: 'b', help: "Bandwidth of the links"}, "NUMA BW TABLE", "bandwidth", "numa_bandwidth", perLink(na, func(l link) any { return l.speed })},
	{opt{name: "coherent", short: 'c', help: "Cache coherence"}, "CACHE COHERANCY TABLE", "coherent", "coherent", perLink("SELF", noLinkData)},
	{opt{name: "atomics", short: 'n', help: "Atomics"}, "ATOMICS TABLE", "atomics", "atomics", perLink("SELF", noLinkData)},
	{opt{name: "dma", short: 'd', help: "Peer to peer DMA"}, "DMA TABLE", "dma", "dma", perLink("SELF", noLinkData)},
	{opt{name: "bi-dir", short: 'z', help: "Traffic in both directions"}, "BI-DIRECTIONAL TABLE", "bi_dir", "bi_dir", perLink("SELF", noLinkData)},
}

func topologyOptions() []opt {
	var out []opt
	for _, m := range matrices {
		out = append(out, m.opt)
	}
	return out
}

func topology(r *request) (page, error) {
	shown := slices.DeleteFunc(slices.Clone(matrices), func(m matrix) bool { return !r.wants(m.name, topologyOptions()) })
	var p page
	for _, from := range r.cards {
		var links []obj
		flat := obj{{"gpu", from.Index}, {"bdf", from.BDF}}
		for _, m := range shown {
			for _, to := range r.cards {
				flat = append(flat, pair{fmt.Sprintf("%s_gpu_%d", m.csv, to.Index), m.get(from.to(to), from == to)})
			}
		}
		for _, to := range r.cards {
			l := obj{{"gpu", to.Index}, {"bdf", to.BDF}}
			for _, key := range strings.Fields("weight link_status link_type num_hops bandwidth coherent atomics dma bi_dir") {
				for _, m := range shown {
					if m.key == key {
						l = append(l, pair{key, m.get(from.to(to), from == to)})
					}
				}
			}
			links = append(links, l)
		}
		p.rows = append(p.rows, obj{{"gpu", from.Index}, {"bdf", from.BDF}, {"links", links}})
		p.csv(flat)
	}
	var text strings.Builder
	for _, m := range shown {
		fmt.Fprintf(&text, "%s:\n%12s", m.title, "")
		for _, c := range r.cards {
			fmt.Fprintf(&text, "%13s", c.BDF)
		}
		for _, from := range r.cards {
			fmt.Fprintf(&text, "\n%s ", from.BDF)
			for _, to := range r.cards {
				fmt.Fprintf(&text, "%-13v", m.get(from.to(to), from == to))
			}
		}
		text.WriteString("\n\n")
	}
	text.WriteString(`Legend:
  SELF = Current GPU
  ENABLED / DISABLED = Link is enabled or disabled
  N/A = Not supported
  T/F = True / False
  C/NC = Coherant / Non-Coherant io links
  64,32 = 64 bit and 32 bit atomic support
  <BW from>-<BW to>
`)
	p.text = text.String()
	return p, nil
}

var xgmiOptions = []opt{
	{name: "metric", short: 'm', help: "Speed and traffic of the links"},
	{name: "link-status", short: 'l', help: "Which links are up"},
}

func xgmiLinks(r *request) (page, error) {
	// Only the first partition of a card has its links.
	whole := func(all []*card) []*card {
		return slices.DeleteFunc(slices.Clone(all), func(c *card) bool { return c.slice > 0 })
	}
	cards := whole(r.cards)
	var metrics, states []any
	var tables [2][]obj
	var top, bottom strings.Builder
	fmt.Fprintf(&top, "\nLINK METRIC TABLE:\n%-7s%-14s%-10s%-15s%-11s", "", "bdf", "bit_rate", "max_bandwidth", "link_type")
	for _, c := range cards {
		fmt.Fprintf(&top, "%-13s", c.BDF)
	}
	bottom.WriteString("\nXGMI LINK STATUS:\n")
	fmt.Fprintf(&bottom, "%-7s%-14s", "", "bdf")
	for _, peer := range whole(r.node) {
		fmt.Fprintf(&bottom, "%-6s", fmt.Sprintf("GPU%d", peer.Index))
	}
	bottom.WriteByte('\n')
	for _, c := range cards {
		speed, kind := any(na), na
		var state []any
		// Entry i is the link to GPU i; the card itself and the cards it has
		// no link to are X.
		for _, peer := range whole(r.node) {
			l := c.to(peer)
			if peer == c || !l.direct {
				state = append(state, "X")
				continue
			}
			if kind = "XGMI"; l.mbps > 0 {
				speed = int(l.mbps * 8 / 1000)
			}
			state = append(state, map[bool]string{true: "U", false: "D"}[l.up])
		}
		var links []any
		for _, peer := range cards {
			links = append(links, obj{{"gpu", peer.Index}, {"bdf", peer.BDF}, {"read", na}, {"write", na}})
		}
		metrics = append(metrics, obj{{"gpu", c.Index}, {"bdf", c.BDF}, {"link_metrics", obj{{"bit_rate", quantity{na, "Gb/s"}},
			{"max_bandwidth", quantity{speed, "Gb/s"}}, {"link_type", kind}, {"links", links}}}})
		status := obj{{"gpu", c.Index}, {"bdf", c.BDF}, {"link_status", state}}
		states = append(states, status)
		tables[0] = append(tables[0], metrics[len(metrics)-1].(obj))
		tables[1] = append(tables[1], status)

		name := fmt.Sprintf("GPU%d", c.Index)
		fmt.Fprintf(&top, "\n%-7s%-14s%-10v%-15v%-11s", name, c.BDF, na, quantity{speed, "Gb/s"}, kind)
		for _, way := range []string{" Read", " Write"} {
			fmt.Fprintf(&top, "\n%-57s", way)
			for range cards {
				fmt.Fprintf(&top, "%-13s", na)
			}
		}
		fmt.Fprintf(&bottom, "%-7s%-14s", name, c.BDF)
		for _, s := range state {
			fmt.Fprintf(&bottom, "%-6s", s)
		}
		bottom.WriteByte('\n')
	}
	var p page
	var all obj
	if r.wants("metric", xgmiOptions) {
		all = append(all, pair{"xgmi_metric", []any{metrics}})
		p.tables = append(p.tables, tables[0])
		p.text += top.String() + "\n"
	}
	if r.wants("link-status", xgmiOptions) {
		all = append(all, pair{"link_status", states})
		p.tables = append(p.tables, tables[1])
		p.text += bottom.String()
	}
	p.json = all
	p.text += "\n\nLegend:\n  SELF = Current GPU\n  N/A = Not supported\n  U / D / X = Link is Up / Down / Disabled\n" +
		"  Read / Write = GPU Metric Accumulated Read / Write\n"
	return p, nil
}

var partitionOptions = []opt{
	{name: "current", short: 'c', help: "Modes in use"},
	{name: "memory", short: 'm', help: "Memory modes"},
	{name: "accelerator", short: 'a', help: "Compute profiles and their resources"},
}

func partitions(r *request) (page, error) {
	var current, memory, profiles, resources []obj
	for _, c := range r.cards {
		list := computeProfiles(c.CardXCCs, c.DeviceID, c.GFXTarget)
		index := any(na)
		if c.slice == 0 {
			if i := slices.IndexFunc(list, func(q computeProfile) bool { return q.mode == fmt.Sprint(c.mode("compute")) }); i >= 0 {
				index = list[i].index
			}
		}
		current = append(current, obj{{"gpu_id", c.Index}, {"memory", c.mode("memory")}, {"accelerator_type", c.mode("compute")},
			{"accelerator_profile_index", index}, {"partition_id", strconv.Itoa(c.slice)}})
		caps := strings.ReplaceAll(c.device("available_memory_partition"), ", ", ",")
		memory = append(memory, obj{{"gpu_id", c.Index}, {"memory_partition_caps", orNA(caps)}, {"current_memory_partition", c.mode("memory")}})
		if len(list) == 0 {
			profiles = append(profiles, obj{{"gpu_id", c.Index}, {"profile_index", na}, {"memory_partition_caps", na}, {"accelerator_type", na},
				{"partition_id", "0"}, {"num_partitions", na}, {"num_resources", na}, {"resource_index", na}, {"resource_type", na},
				{"resource_instances", na}, {"resources_shared", na}})
			resources = append(resources, nothing("resource_index resource_type resource_instances resources_shared"))
			continue
		}
		// As in amd-smi, the GPU shows on its first row only, * marks the
		// current mode, and only that row has a partition ID; slices after the
		// first have no current profile.
		for i, q := range list {
			gpu, mode, id := any(""), q.mode, any(na)
			if i == 0 {
				gpu = c.Index
			}
			if c.slice == 0 && fmt.Sprint(c.mode("compute")) == q.mode {
				mode += "*"
				id = strconv.Itoa(c.slice)
			}
			profiles = append(profiles, obj{{"gpu_id", gpu}, {"profile_index", q.index}, {"memory_partition_caps", q.memory},
				{"accelerator_type", mode}, {"partition_id", id}, {"num_partitions", q.partitions}, {"num_resources", 1},
				{"resource_index", q.index}, {"resource_type", "XCC"}, {"resource_instances", q.xccs}, {"resources_shared", 1}})
			resources = append(resources, obj{{"resource_index", q.index}, {"resource_type", "XCC"}, {"resource_instances", q.xccs}, {"resources_shared", 1}})
		}
	}
	var p page
	var all obj
	for _, t := range []struct {
		option, key, title string
		rows               []obj
	}{
		{"current", "current_partition", "CURRENT_PARTITION", current},
		{"memory", "memory_partition", "\nMEMORY_PARTITION", memory},
		{"accelerator", "partition_profiles", "\nACCELERATOR_PARTITION_PROFILES", profiles},
		{"accelerator", "partition_resources", "\nACCELERATOR_PARTITION_RESOURCES", resources},
	} {
		if !r.wants(t.option, partitionOptions) {
			continue
		}
		all = append(all, pair{t.key, t.rows})
		p.tables = append(p.tables, t.rows)
		p.text += t.title + ":\n"
		if len(t.rows) == 0 {
			continue
		}
		width := make([]int, len(t.rows[0]))
		for i, f := range t.rows[0] {
			width[i] = len(f.key) + 2
		}
		for _, row := range t.rows {
			for i, f := range row {
				width[i] = max(width[i], len(fmt.Sprint(f.val))+2)
			}
		}
		if t.key == "partition_profiles" {
			width[4] = 17 // PARTITION_ID, as amd-smi prints it
		}
		for i, f := range t.rows[0] {
			p.text += fmt.Sprintf("%-*s", width[i], strings.ToUpper(f.key))
		}
		for _, row := range t.rows {
			p.text += "\n"
			for i, f := range row {
				p.text += fmt.Sprintf("%-*v", width[i], f.val)
			}
		}
		p.text += "\n"
	}
	p.json = all
	p.text += "\n\nLegend:\n  * = Current mode\n"
	return p, nil
}

// overview is what amd-smi prints without a command.
func overview(r *request) (page, error) {
	driver := any(na)
	var gpus []obj
	var running []obj
	var b strings.Builder
	const (
		edge  = "+------------------------------------------------------------------------------+\n"
		split = "|-------------------------------------+----------------------------------------|\n"
	)
	if len(r.cards) > 0 {
		driver = r.cards[0].driver()
	}
	fmt.Fprintf(&b, "%s| AMD-SMI %-20s amdgpu version: %-8.8v ROCm version: %-8s |\n", edge, toolVersion, driver, rocmVersion)
	fmt.Fprintf(&b, "| Platform: %-20s %46s|\n%s", "Linux (mock)", "", split)
	b.WriteString("| BDF                        GPU-Name | Mem-Uti   Temp   UEC       Power-Usage |\n" +
		"| GPU  HIP-ID  OAM-ID  Partition-Mode | GFX-Uti    Fan               Mem-Usage |\n" +
		"|=====================================+========================================|\n")
	for i, c := range r.cards {
		mode := na
		if m := c.mode("compute"); m != na {
			mode = fmt.Sprintf("%v/%v", m, c.mode("memory"))
		}
		total, used, _ := c.memory("vram")
		load, heat, limit := c.number(1, "mem_busy_percent"), c.temp(2, "input"), orCap(c, "cap")
		gpus = append(gpus, obj{{"gpu_id", c.Index}, {"partition_mode", mode}, {"market_name", c.Name}, {"oam_id", na}, {"bdf", c.BDF},
			{"hip_id", hipID(r, c)}, {"mem_util", load}, {"gfx_util", c.Util}, {"temp", heat},
			{"power_usage", obj{{"current_power", c.PowerW}, {"power_limit", limit}}},
			{"mem_usage", obj{{"used_vram", int(used >> 20)}, {"total_vram", int(total >> 20)}}}, {"uncorr_ecc", c.ECCErrors}, {"fan", na}})
		name := c.Name
		if len(name) > 22 {
			name = "..." + name[len(name)-19:]
		}
		if i > 0 {
			b.WriteString(split)
		}
		fmt.Fprintf(&b, "| %-12.12s %22s | %-5v   %6v   %-5v   %13s |\n", c.BDF, name, in(load, "%"), in(heat, "C"), c.ECCErrors,
			fmt.Sprintf("%d/%v W", c.PowerW, limit))
		fmt.Fprintf(&b, "| %3d  %6v  %6s  %14s | %-5v   %6s   %21s |\n", c.Index, hipID(r, c), na, mode, in(c.Util, "%"), na,
			fmt.Sprintf("%d/%d MB", used>>20, total>>20))
		for _, p := range c.processes() {
			running = append(running, obj{{"gpu", c.Index}, {"pid", p.pid}, {"name", na}, {"gtt", na}, {"vram", readable(p.vram)},
				{"mem_usage", readable(p.vram)}, {"cu_occupancy", na}})
		}
	}
	b.WriteString("+-------------------------------------+----------------------------------------+\n" + edge +
		"| Processes:                                                                   |\n" +
		"|  GPU        PID  Process Name          GTT_MEM  VRAM_MEM  MEM_USAGE     CU % |\n" +
		"|==============================================================================|\n")
	for _, p := range running {
		b.WriteString("| ")
		for i, width := range []int{4, 9, -19, 8, 8, 9, 7} {
			fmt.Fprintf(&b, "%*v%s", width, p[i].val, []string{"  ", " |\n"}[i/6])
		}
	}
	if len(running) == 0 {
		b.WriteString("|  No running processes found                                                  |\n")
	}
	b.WriteString(edge)
	if running == nil {
		running = []obj{}
	}
	return page{
		json: []obj{{{"version_info", obj{{"amd-smi", toolVersion}, {"amdgpu version", driver}, {"rocm version", rocmVersion}}},
			{"gpu_info_list", gpus}, {"processes", running}}},
		tables: [][]obj{gpus},
		text:   b.String(),
	}, nil
}

// limit is the reason the card is held back: a hot card hits the thermal
// limit, any other throttled one the power limit.
func (c *card) limit() string {
	switch {
	case c.Status == fleet.Overheating:
		return "socket_thermal"
	case c.Throttled || c.Status == fleet.Throttling:
		return "ppt"
	}
	return ""
}

func limitShare(c *card, reason string) any {
	if c.limit() == reason {
		return quantity{100, "%"}
	}
	return quantity{0, "%"}
}
