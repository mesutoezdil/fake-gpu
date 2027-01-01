package main

import (
	"errors"
	"fmt"
	"io"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"
)

// show is a flag of rocm-smi and what it prints for each GPU.
type show struct {
	opt
	title string
	get   func(*card) []pair
}

var shows = []show{
	{opt{name: "showproductname", help: "Product"}, "Product Info", product},
	{opt{name: "showid", short: 'i', help: "Device IDs"}, "ID", func(c *card) []pair {
		return []pair{{"Device Name", c.Name}, {"Device ID", hexID(known(c.DeviceID), 4)}, {"Device Rev", hexID(c.number(1, "revision"), 2)},
			{"Subsystem ID", hexID(c.number(1, "subsystem_device"), 4)}, {"GUID", c.kfdID()}}
	}},
	{opt{name: "showuniqueid", help: "Unique ID"}, "Unique ID", func(c *card) []pair {
		if id := c.serial(); id != 0 {
			return []pair{{"Unique ID", fmt.Sprintf("%#x", id)}}
		}
		return []pair{{"Unique ID", na}}
	}},
	{opt{name: "showserial", help: "Serial number"}, "Serial Number", lacking("Serial Number")},
	{opt{name: "showvbios", short: 'v', help: "VBIOS version"}, "VBIOS", lacking("VBIOS version")},
	{opt{name: "showbus", help: "PCI address"}, "PCI Bus ID", func(c *card) []pair { return []pair{{"PCI Bus", strings.ToUpper(c.BDF)}} }},
	{opt{name: "showmemvendor", help: "Memory vendor"}, "Memory Vendor", func(c *card) []pair {
		return []pair{{"GPU memory vendor", orNA(c.device("mem_info_vram_vendor"))}}
	}},
	{opt{name: "showtemp", short: 't', help: "Temperatures"}, "Temperature", func(c *card) []pair {
		return []pair{{"Temperature (Sensor edge) (C)", decimal(c.edge())}, {"Temperature (Sensor junction) (C)", decimal(c.temp(2, "input"))},
			{"Temperature (Sensor memory) (C)", decimal(c.temp(3, "input"))}}
	}},
	{opt{name: "showfan", short: 'f', help: "Fan speed"}, "Current Fan Metric", lacking("Fan speed (%)")},
	{opt{name: "showclocks", short: 'c', help: "Clocks"}, "Current clock frequencies", func(c *card) []pair {
		return slices.Concat(clockLevel(c, "mclk"), clockLevel(c, "sclk"))
	}},
	{opt{name: "showgpuclocks", short: 'g', help: "Graphics clock"}, "Current clock frequencies", func(c *card) []pair { return clockLevel(c, "sclk") }},
	{opt{name: "showperflevel", short: 'p', help: "Performance level"}, "Show Performance Level", func(c *card) []pair {
		return []pair{{"Performance Level", orNA(c.device("power_dpm_force_performance_level"))}}
	}},
	{opt{name: "showmaxpower", short: 'M', help: "Power cap"}, "Power Cap", func(c *card) []pair {
		return []pair{{"Max Graphics Package Power (W)", decimal(orCap(c, "cap"))}}
	}},
	{opt{name: "showpower", short: 'P', help: "Power"}, "Power Consumption", func(c *card) []pair {
		return []pair{{c.powerKind() + " Graphics Package Power (W)", decimal(c.PowerW)}}
	}},
	{opt{name: "showuse", short: 'u', help: "Load"}, "% time GPU is busy", func(c *card) []pair { return []pair{{"GPU use (%)", c.Util}} }},
	{opt{name: "showmemuse", short: 'm', help: "Memory in use, in percent"}, "Current Memory Use", func(c *card) []pair {
		return []pair{{"GPU Memory Allocated (VRAM%)", vramPercent(c)}, {"GPU Memory Read/Write Activity (%)", c.number(1, "mem_busy_percent")}}
	}},
	{opt{name: "showmeminfo", args: many, help: "Memory in use, in bytes: vram, vis_vram, gtt or all"}, "Memory Usage (Bytes)", nil},
	{opt{name: "showvoltage", help: "Voltage"}, "Current voltage", lacking("Voltage (mV)")},
	{opt{name: "showreplaycount", help: "PCIe replays"}, "PCIe Replay Counter", func(c *card) []pair {
		return []pair{{"PCIe Replay Count", c.number(1, "pcie_replay_count")}}
	}},
	{opt{name: "showxgmierr", help: "xGMI errors"}, "XGMI Error status", func(c *card) []pair {
		n := c.number(1, "xgmi_error")
		if n != na {
			n = fmt.Sprintf("%v (%s)", n, []string{"No errors detected", "Single error detected", "Multiple errors detected"}[min(n.(int), 2)])
		}
		return []pair{{"XGMI Error count", n}}
	}},
	{opt{name: "showcomputepartition", help: "Compute partition"}, "Current Compute Partition", func(c *card) []pair {
		return []pair{{"Compute Partition", c.mode("compute")}}
	}},
	{opt{name: "showmemorypartition", help: "Memory partition"}, "Current Memory Partition", func(c *card) []pair {
		return []pair{{"Memory Partition", c.mode("memory")}}
	}},
	{opt{name: "showpagesinfo", help: "Pages taken out of use, in any state"}, "Pages Info", pagesIn("R", "P", "F")},
	{opt{name: "showretiredpages", help: "Pages out of use"}, "Pages Info", pagesIn("R")},
	{opt{name: "showpendingpages", help: "Pages to be taken out"}, "Pages Info", pagesIn("P")},
	{opt{name: "showunreservablepages", help: "Pages that could not be taken out"}, "Pages Info", pagesIn("F")},
	{opt{name: "showclkfrq", short: 's', help: "Clock levels"}, "Supported clock frequencies", func(c *card) []pair {
		var out []pair
		for _, table := range []string{"sclk", "mclk"} {
			mhz, at := c.clock(table)
			for i, v := range mhz {
				mark := ""
				if i == at {
					mark = " *"
				}
				out = append(out, pair{fmt.Sprintf("%s level %d", table, i), fmt.Sprintf("%dMhz%s", v, mark)})
			}
		}
		if out == nil {
			return []pair{{"Supported clock frequencies", na}}
		}
		return out
	}},
	{opt{name: "showbw", short: 'b', help: "PCIe bandwidth, which the mock has no counter for"}, "Measured PCIe Bandwidth", lacking("Estimated maximum PCIe bandwidth over the last second")},
	{opt{name: "showprofile", short: 'l', help: "Power profiles, of which the mock has none"}, "Show Power Profiles", lacking("Available Power Profiles")},
	{opt{name: "showsclkrange", help: "Range of the graphics clock"}, "Show Valid sclk Range", clockRange("sclk")},
	{opt{name: "showmclkrange", help: "Range of the memory clock"}, "Show Valid mclk Range", clockRange("mclk")},
	{opt{name: "showrasinfo", help: "Error counts"}, "RAS Info", func(c *card) []pair {
		return []pair{{"Uncorrectable ECC errors", c.ECCErrors}, {"Correctable ECC errors", c.corrected()}}
	}},
	{opt{name: "showhw", help: "Hardware of the GPUs"}, "Hardware Info", func(c *card) []pair {
		return []pair{{"NODE", c.nodeID()}, {"DID", hexID(known(c.DeviceID), 4)}, {"GUID", c.kfdID()}, {"GFX VER", c.target()},
			{"VBIOS", na}, {"BUS", strings.ToUpper(c.BDF)}, {"PARTITION ID", c.slice}}
	}},
	{opt{name: "showfwinfo", help: "Firmware versions, of which the mock has none"}, "Firmware Information", lacking("Firmware version")},
	{opt{name: "showpidgpus", args: some, help: "GPUs the processes run on"}, "GPUs Indexed by PID", func(c *card) []pair {
		var out []pair
		for _, p := range c.processes() {
			out = append(out, pair{fmt.Sprintf("PID %d", p.pid), fmt.Sprintf("GPU %d", c.Index)})
		}
		if out == nil {
			return []pair{{"PIDs", "No KFD PIDs currently running"}}
		}
		return out
	}},
	{opt{name: "showtoponuma", help: "NUMA nodes"}, "Numa Nodes", func(c *card) []pair {
		node := c.number(1, "numa_node")
		return []pair{{"(Topology) Numa Node", node}, {"(Topology) Numa Affinity", node}}
	}},
}

// lattices are the topology flags, printed as a table of all pairs.
var lattices = []struct {
	opt
	title, key string
	self       any
	get        func(link) any
}{
	{opt{name: "showtopoweight", help: "Weight of the links"}, "Weight between two GPUs", "Weight", 0, func(l link) any { return l.weight }},
	{opt{name: "showtopohops", help: "Hops between GPUs"}, "Hops between two GPUs", "Hops", 0, func(l link) any { return l.hops }},
	{opt{name: "showtopotype", help: "Type of the links"}, "Link Type between two GPUs", "Link type", 0, func(l link) any { return l.kind }},
	{opt{name: "showtopoaccess", help: "Which GPUs reach each other directly"}, "Link accessibility between two GPUs", "Link accessibility", "True",
		func(l link) any { return map[bool]string{true: "True", false: "False"}[l.direct] }},
}

func clockRange(table string) func(*card) []pair {
	return func(c *card) []pair {
		mhz, _ := c.clock(table)
		if len(mhz) == 0 {
			return []pair{{"Valid " + table + " range", na}}
		}
		return []pair{{"Valid " + table + " range", fmt.Sprintf("%dMhz - %dMhz", slices.Min(mhz), slices.Max(mhz))}}
	}
}

func lacking(key string) func(*card) []pair {
	return func(*card) []pair { return []pair{{key, na}} }
}

func product(c *card) []pair {
	return []pair{{"Card Series", c.Name}, {"Card Model", hexID(known(c.DeviceID), 4)}, {"Card Vendor", "Advanced Micro Devices Inc. [AMD/ATI]"},
		{"Card SKU", na}, {"Subsystem ID", hexID(c.number(1, "subsystem_device"), 4)}, {"Device Rev", hexID(c.number(1, "revision"), 2)},
		{"Node ID", c.nodeID()}, {"GUID", c.kfdID()}, {"GFX Version", c.target()}}
}

// decimal prints a reading as the float the real tool has.
func decimal(v any) any {
	if n, ok := v.(int); ok {
		return fmt.Sprintf("%d.0", n)
	}
	return v
}

// powerKind follows the sensor the driver offers.
func (c *card) powerKind() string {
	if c.number(1, "hwmon/hwmon*/power1_average") == na && c.number(1, "hwmon/hwmon*/power1_input") != na {
		return "Current Socket"
	}
	return "Average"
}

func vramPercent(c *card) any {
	total, used, _ := c.memory("vram")
	if total == 0 {
		return na
	}
	return int(used * 100 / total)
}

func clockLevel(c *card, table string) []pair {
	mhz, at := c.clock(table)
	if at < 0 {
		return []pair{{table + " clock speed:", na}, {table + " clock level:", na}}
	}
	return []pair{{table + " clock speed:", fmt.Sprintf("(%dMhz)", mhz[at])}, {table + " clock level:", at}}
}

func pagesIn(states ...string) func(*card) []pair {
	return func(c *card) []pair {
		pages, ok := c.badPages()
		if !ok {
			return []pair{{"Pages", na}}
		}
		var out []pair
		for _, s := range states {
			for _, p := range pages[pageStates[s]] {
				p := p.(obj)
				out = append(out, pair{fmt.Sprintf("Page %#x", p[0].val), fmt.Sprintf("%#x %s", p[1].val, p[2].val)})
			}
		}
		return out
	}
}

// rocmSMIVersion is what ROCm 10.2 ships.
const rocmSMIVersion = "4.0.0+fake-gpu"

var heaps = []string{"vram", "vis_vram", "gtt"}

func rocmSMI(dir string, args []string, out io.Writer) error {
	opts := []opt{
		{name: "device", short: 'd', args: many, help: "Only these GPUs"},
		{name: "showallinfo", short: 'a', help: "Everything below"},
		{name: "showdriverversion", help: "Kernel driver"},
		{name: "showpids", args: some, help: "Processes on the GPUs"},
		{name: "showtopo", help: "All about the links"},
		{name: "version", short: 'V', help: "Version of this tool"},
		{name: "showverbose", help: "Accepted: the output is always the same"},
		{name: "resetclocks", short: 'r', help: "Accepted: the mock has no clocks to reset"},
		{name: "json", help: "Print JSON"},
		{name: "csv", help: "Print CSV"},
		{name: "loglevel", args: one, help: "Accepted and ignored"},
		{name: "help", short: 'h', help: "Show this help"},
	}
	for _, s := range shows {
		opts = append(opts, s.opt)
	}
	for _, l := range lattices {
		opts = append(opts, l.opt)
	}
	set, err := parse("rocm-smi", opts, args)
	if err != nil {
		return err
	}
	has := func(name string) bool { _, ok := set[name]; return ok }
	format := ""
	switch {
	case has("json") && has("csv"):
		return errors.New("--json and --csv exclude each other")
	case has("json"):
		format = "json"
	case has("csv"):
		format = "csv"
	}
	log := &rocmLog{format: format, out: out, system: obj{}}
	if has("help") {
		fmt.Fprintf(out, "usage: rocm-smi [options]\n\nReads the GPUs that fake-gpu mocks.\n\n")
		return describe(out, opts)
	}
	if has("version") {
		log.system = obj{{"ROCM-SMI version", rocmSMIVersion}}
		if format == "" {
			_, err := fmt.Fprintln(out, "ROCM-SMI version: "+rocmSMIVersion)
			return err
		}
		return log.flush()
	}
	node, err := load(dir)
	if err != nil {
		return fmt.Errorf("no mock GPU state in %s: %w", dir, err)
	}
	node = reachable(node)
	cards := node
	if has("device") {
		cards = nil
		for _, d := range set["device"] {
			i, err := strconv.Atoi(d)
			if err != nil || i < 0 || i >= len(node) {
				return fmt.Errorf("no such device: %s", d)
			}
			if !slices.Contains(cards, node[i]) {
				cards = append(cards, node[i])
			}
		}
	}
	if len(node) == 0 {
		return errors.New(noGPUs)
	}
	if err := unusable(cards, has("device")); err != nil {
		return err
	}
	asked := func(o opt) bool {
		return has("showallinfo") || has(o.name) || has("showtopo") && strings.HasPrefix(o.name, "showtopo")
	}
	anything := has("showallinfo") || slices.ContainsFunc(opts, func(o opt) bool { return strings.HasPrefix(o.name, "show") && o.name != "showverbose" && has(o.name) })
	if !anything && has("resetclocks") {
		_, err := fmt.Fprintln(out, "Clocks are not reset: fake-gpu has no hardware to change")
		return err
	}
	if !anything {
		if format != "" {
			return errors.New("the concise view has no JSON or CSV, add a --show option")
		}
		return concise(out, cards)
	}
	memory := set["showmeminfo"]
	for i, m := range memory {
		if memory[i] = strings.ToLower(m); memory[i] != "all" && !slices.Contains(heaps, memory[i]) {
			return fmt.Errorf("--showmeminfo: no such memory type: %s", m)
		}
	}
	if len(memory) == 0 || slices.Contains(memory, "all") {
		memory = heaps
	}

	for _, c := range cards {
		log.cards = append(log.cards, obj{})
		log.names = append(log.names, c.Index)
	}
	log.line("\n")
	log.spacer(" ROCm System Management Interface ")
	if has("showdriverversion") || has("showallinfo") {
		log.spacer(" Version of System Component ")
		driver := any(na)
		if len(node) > 0 {
			driver = node[0].driver()
		}
		log.global("Driver version", driver, fmt.Sprintf("Driver version: %v", driver))
		log.spacer("")
	}
	for _, s := range shows {
		if !asked(s.opt) {
			continue
		}
		log.spacer(" " + s.title + " ")
		for i, c := range cards {
			if s.get != nil {
				log.add(i, s.get(c))
				continue
			}
			for _, heap := range memory {
				size, use := any(na), any(na)
				if total, used, ok := c.memory(heap); ok {
					size, use = total, used
				}
				heap = strings.ToUpper(heap)
				log.add(i, []pair{{heap + " Total Memory (B)", size}, {heap + " Total Used Memory (B)", use}})
			}
		}
		log.spacer("")
	}
	for _, l := range lattices {
		if !asked(l.opt) {
			continue
		}
		log.spacer(" " + l.title + " ")
		head := strings.Repeat(" ", 6)
		for _, c := range cards {
			head += fmt.Sprintf("%-12s", fmt.Sprintf("GPU%d", c.Index))
		}
		log.line(head)
		for i, from := range cards {
			row := fmt.Sprintf("%-6s", fmt.Sprintf("GPU%d", from.Index))
			for j, to := range cards {
				v := l.self
				if i != j {
					v = l.get(from.to(to))
				}
				row += fmt.Sprintf("%-12v", v)
				if i < j {
					log.global(fmt.Sprintf("(Topology) %s between DRM devices %d and %d", l.key, from.Index, to.Index), v, "")
				}
			}
			log.line(row)
		}
		log.spacer("")
	}
	if has("showpids") || has("showallinfo") {
		log.pids(node)
	}
	log.spacer(" End of ROCm SMI Log ")
	if format == "json" && len(log.system) == 0 {
		driver := any(na)
		if len(node) > 0 {
			driver = node[0].driver()
		}
		log.global("Driver version", driver, "")
	}
	return log.flush()
}

// rocmLog prints text as it comes, and JSON and CSV at the end.
type rocmLog struct {
	format string
	out    io.Writer
	system obj
	cards  []obj
	names  []int
	err    error
}

func (l *rocmLog) line(s string) {
	if l.format == "" && l.err == nil {
		_, l.err = fmt.Fprintln(l.out, s)
	}
}

const logWidth = 90

func (l *rocmLog) spacer(title string) { l.line(spacer(title, logWidth)) }

func spacer(title string, width int) string {
	width += width % 2
	if len(title)%2 == 1 {
		title += "="
	}
	side := strings.Repeat("=", max(0, (width-len(title))/2))
	return side + title + side
}

func (l *rocmLog) add(card int, values []pair) {
	for _, v := range values {
		if _, twice := l.cards[card].get(v.key); !twice {
			l.cards[card] = append(l.cards[card], pair{v.key, fmt.Sprint(v.val)})
		}
	}
	for i := 0; i < len(values); i++ {
		v := values[i]
		// Text has speed and level of a clock on one line.
		if name, ok := strings.CutSuffix(v.key, " clock speed:"); ok {
			i++
			l.line(fmt.Sprintf("GPU[%d]\t\t: %s clock level: %v: %v", l.names[card], name, values[i].val, v.val))
			continue
		}
		l.line(fmt.Sprintf("GPU[%d]\t\t: %s: %v", l.names[card], v.key, v.val))
	}
}

// global records a value of the whole node.
func (l *rocmLog) global(key string, v any, text string) {
	l.system = append(l.system, pair{key, fmt.Sprint(v)})
	if text != "" {
		l.line(text)
	}
}

func (l *rocmLog) pids(cards []*card) {
	l.spacer(" KFD Processes ")
	defer l.spacer("")
	var order []int
	gpus, vram := map[int]int{}, map[int]uint64{}
	for _, c := range cards {
		for _, p := range c.processes() {
			if gpus[p.pid] == 0 {
				order = append(order, p.pid)
			}
			gpus[p.pid]++
			vram[p.pid] += p.vram
		}
	}
	if len(order) == 0 {
		l.line("No KFD PIDs currently running")
		return
	}
	const row = "%-8v\t%-12v\t%-6v\t%-14v\t%-9v\t%-12v\t"
	l.line("KFD process information:")
	l.line(fmt.Sprintf(row, "PID", "PROCESS NAME", "GPU(s)", "VRAM USED", "SDMA USED", "CU OCCUPANCY"))
	for _, pid := range order {
		l.global(fmt.Sprintf("PID%d", pid), fmt.Sprintf("unknown, %d, %d, unknown, unknown", gpus[pid], vram[pid]),
			fmt.Sprintf(row, pid, "UNKNOWN", gpus[pid], vram[pid], "UNKNOWN", "UNKNOWN"))
	}
}

func (l *rocmLog) flush() error {
	if l.err != nil || l.format == "" {
		return l.err
	}
	if l.format == "json" {
		all := obj{}
		for i, c := range l.cards {
			if len(c) > 0 {
				all = append(all, pair{fmt.Sprintf("card%d", l.names[i]), c})
			}
		}
		if len(l.system) > 0 {
			all = append(all, pair{"system", l.system})
		}
		b, err := compact(all)
		if err != nil {
			return err
		}
		_, err = fmt.Fprintf(l.out, "%s\n", b)
		return err
	}
	if len(l.system) > 0 {
		fmt.Fprintln(l.out, "name, value")
		for _, p := range l.system {
			fmt.Fprintf(l.out, "%q, %q\n", p.key, p.val)
		}
		fmt.Fprintln(l.out)
	}
	var keys []string
	for _, c := range l.cards {
		for _, p := range c {
			if !slices.Contains(keys, p.key) {
				keys = append(keys, p.key)
			}
		}
	}
	if len(keys) == 0 {
		return nil
	}
	fmt.Fprintf(l.out, "device,%s\n", strings.Join(keys, ","))
	for i, c := range l.cards {
		cells := []string{fmt.Sprintf("card%d", l.names[i])}
		for _, k := range keys {
			v, ok := c.get(k)
			if !ok {
				v = na
			}
			cells = append(cells, strings.ReplaceAll(fmt.Sprint(v), ",", ""))
		}
		if _, err := fmt.Fprintln(l.out, strings.Join(cells, ",")); err != nil {
			return err
		}
	}
	return nil
}

// concise is the table rocm-smi prints when nothing is asked for.
func concise(out io.Writer, cards []*card) error {
	withUnit := func(v any, unit string) string {
		if v == na {
			return na
		}
		return fmt.Sprint(v) + unit
	}
	kind, sensor := "(Avg)", "(Edge)"
	if len(cards) > 0 && cards[0].powerKind() != "Average" {
		kind = "(Socket)"
	}
	if len(cards) > 0 && cards[0].edge() == na {
		sensor = "(Junction)"
	}
	rows := [][]string{
		{"Device", "Node", "IDs", "", "Temp", "Power", "Partitions", "SCLK", "MCLK", "Fan", "Perf", "PwrCap", "VRAM%", "GPU%"},
		{"", "", "(DID,", "GUID)", sensor, kind, "(Mem, Compute, ID)", "", "", "", "", "", "", ""},
	}
	for _, c := range cards {
		heat := c.edge()
		if sensor != "(Edge)" {
			heat = c.temp(2, "input")
		}
		clock := func(table string) string {
			if mhz, at := c.clock(table); at >= 0 {
				return fmt.Sprintf("%dMhz", mhz[at])
			}
			return na
		}
		rows = append(rows, []string{strconv.Itoa(c.Index), fmt.Sprint(c.nodeID()), fmt.Sprintf("%v, ", hexID(known(c.DeviceID), 4)), fmt.Sprint(c.kfdID()),
			withUnit(decimal(heat), "°C"), withUnit(decimal(c.PowerW), "W"), fmt.Sprintf("%v, %v, %d", c.mode("memory"), c.mode("compute"), c.slice),
			clock("sclk"), clock("mclk"), na, fmt.Sprint(orNA(c.device("power_dpm_force_performance_level"))),
			withUnit(decimal(orCap(c, "cap")), "W"), withUnit(vramPercent(c), "%"), withUnit(c.Util, "%")})
	}
	widths := make([]int, len(rows[0]))
	total := 0
	for i := range widths {
		for _, r := range rows {
			widths[i] = max(widths[i], utf8.RuneCountInString(r[i])+2)
		}
		total += widths[i]
	}
	var b strings.Builder
	fmt.Fprintf(&b, "\n\n%s\n%s\n", spacer(" ROCm System Management Interface ", total), spacer(" Concise Info ", total))
	for n, r := range rows {
		for i, cell := range r {
			fmt.Fprintf(&b, "%-*s", widths[i], cell)
		}
		b.WriteByte('\n')
		if n == 1 {
			b.WriteString(spacer("", total) + "\n")
		}
	}
	fmt.Fprintf(&b, "%s\n%s\n", spacer("", total), spacer(" End of ROCm SMI Log ", total))
	_, err := io.WriteString(out, b.String())
	return err
}
