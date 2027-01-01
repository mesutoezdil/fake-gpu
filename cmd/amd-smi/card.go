package main

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"syscall"

	"github.com/mesutoezdil/fake-gpu/pkg/capture"
	"github.com/mesutoezdil/fake-gpu/pkg/fleet"
	"github.com/mesutoezdil/fake-gpu/pkg/smistate"
)

const na = "N/A"

// card is one GPU: its snapshot, and the rest of the rendered tree, which
// lies beside the snapshots. A container that mounts only the snapshots gets
// N/A for what comes from the tree.
type card struct {
	fleet.GPU
	root  string
	slice int                       // partition of the physical card
	node  int                       // KFD node, 0 when the tree does not tell
	links map[int]map[string]uint64 // KFD io_links by the node they lead to
	bad   error                     // what is wrong with the snapshot, if anything
}

const kfdNodes = "sys/class/kfd/kfd/topology/nodes"

func load(dir string) ([]*card, error) {
	gpus, bad, err := smistate.ReadEach(dir)
	if err != nil {
		return nil, err
	}
	root := filepath.Dir(filepath.Clean(dir))
	nodes := map[int]string{} // by render minor
	dirs, _ := filepath.Glob(filepath.Join(root, kfdNodes, "*"))
	for _, d := range dirs {
		if p := capture.ReadProps(filepath.Join(d, "properties")); p["simd_count"] > 0 {
			nodes[capture.Int(p["drm_render_minor"])] = d
		}
	}
	cards := make([]*card, len(gpus))
	partitions := map[string]int{}
	for i, g := range gpus {
		c := &card{GPU: g, root: root, slice: partitions[g.BDF], bad: bad[i]}
		if c.bad != nil {
			cards[i] = c
			continue
		}
		partitions[g.BDF]++
		if d, ok := nodes[g.RenderMinor]; ok {
			node, _ := strconv.ParseUint(filepath.Base(d), 10, 31)
			c.node = int(node)
			c.links = readLinks(d)
		}
		cards[i] = c
	}
	return cards, nil
}

// unusable is why a command cannot be answered for the cards it is about: a
// snapshot that does not parse, or, when the user named the GPU, a lost one.
func unusable(cards []*card, named bool) error {
	for _, c := range cards {
		if c.bad != nil {
			return failf(-1, "Unable to read the state of GPU %d: %v", c.Index, c.bad)
		}
		if named && c.Status == fleet.Crashed {
			return failf(-3, "Can not find a device: GPU '%d' has crashed and is not responding", c.Index)
		}
	}
	return nil
}

// readLinks are the io_links of a KFD node, by the node they lead to.
func readLinks(node string) map[int]map[string]uint64 {
	links := map[int]map[string]uint64{}
	files, _ := filepath.Glob(filepath.Join(node, "io_links/*/properties"))
	for _, f := range files {
		p := capture.ReadProps(f)
		links[capture.Int(p["node_to"])] = p
	}
	return links
}

var (
	addressForm = regexp.MustCompile(`^(?:([0-9a-f]{1,8}):)?([0-9a-f]{1,2}):([0-9a-f]{1,2})\.([0-7])$`)
	uuidForm    = regexp.MustCompile(`^[0-9a-f]{8}(-[0-9a-f]{4}){3}-[0-9a-f]{12}$`)
)

// pick resolves the values of --gpu. The address of a partitioned card means
// its first partition.
func pick(all []*card, names []string, command string) ([]*card, error) {
	if len(names) == 0 {
		return all, nil
	}
	var out []*card
	for _, given := range names {
		name := strings.ToLower(given)
		if name == "all" {
			return all, nil
		}
		index, notNumber := strconv.ParseUint(name, 10, 32)
		if m := addressForm.FindStringSubmatch(name); m != nil {
			var part [4]uint64
			for i, s := range m[1:] {
				part[i], _ = strconv.ParseUint(s, 16, 32)
			}
			name = fmt.Sprintf("%04x:%02x:%02x.%x", part[0], part[1], part[2], part[3])
		} else if notNumber != nil && !uuidForm.MatchString(name) {
			return nil, failf(-5, "Value '%s' is not of valid type or format. Run 'amd-smi %s -h' for more info.", given, command)
		}
		i := slices.IndexFunc(all, func(c *card) bool {
			return notNumber == nil && uint64(c.Index) == index || strings.ToLower(c.BDF) == name || c.UUID == name
		})
		if i < 0 {
			return nil, failf(-3, "Can not find a device: GPU '%s'", given)
		}
		if !slices.Contains(out, all[i]) {
			out = append(out, all[i])
		}
	}
	return out, nil
}

// file is the trimmed content of the first file below the root that matches.
func (c *card) file(pattern string) string {
	found, _ := filepath.Glob(filepath.Join(c.root, pattern))
	for _, f := range found {
		if b, err := os.ReadFile(f); err == nil {
			return strings.TrimSpace(string(b))
		}
	}
	return ""
}

// device is the first of the card's sysfs attributes that is there.
func (c *card) device(names ...string) string {
	for _, n := range names {
		if s := c.file(fmt.Sprintf("sys/class/drm/card%d/device/%s", c.Index, n)); s != "" {
			return s
		}
	}
	return ""
}

func orNA(s string) any {
	if s == "" {
		return na
	}
	return s
}

// number is an attribute divided by unit, or N/A.
func (c *card) number(unit int64, names ...string) any {
	v, err := strconv.ParseInt(c.device(names...), 0, 64)
	if err != nil {
		return na
	}
	return int(v / unit)
}

// known is a snapshot value, N/A in snapshots too old to have it.
func known(v uint32) any {
	if v == 0 {
		return na
	}
	return int(v)
}

// hexID prints an ID as a fixed number of hex digits.
func hexID(v any, digits int) any {
	if n, ok := v.(int); ok {
		return fmt.Sprintf("0x%0*x", digits, n)
	}
	return v
}

const (
	mW = 1000 // hwmon units
	mC = 1000
	uW = 1000 * mW
)

// The sensors of amdgpu's hwmon: temp1 is the edge, temp2 the hotspot and
// temp3 the memory.
func (c *card) temp(sensor int, limit string) any {
	return c.number(mC, fmt.Sprintf("hwmon/hwmon*/temp%d_%s", sensor, limit))
}

// edge falls back to the snapshot when there is no tree. A tree without the
// sensor means a card without one.
func (c *card) edge() any {
	if t := c.temp(1, "input"); t != na || c.temp(2, "input") != na {
		return t
	}
	return c.TempC
}

func (c *card) cap(which string) any { return c.number(uW, "hwmon/hwmon*/power1_"+which) }

// mode is the compute or memory partition mode. The driver has it on the
// card, so only the first partition can tell.
func (c *card) mode(kind string) any {
	name := "current_" + kind + "_partition"
	if s := c.device(name); s != "" || c.slice > 0 {
		return orNA(s)
	}
	return orNA(c.file("sys/module/amdgpu/drivers/pci:amdgpu/" + c.BDF + "/" + name))
}

// target is the shader ISA: 90402 is gfx942 and 90010 is gfx90a.
func (c *card) target() any {
	if c.GFXTarget == 0 {
		return na
	}
	return fmt.Sprintf("gfx%d%x%x", c.GFXTarget/10000, c.GFXTarget/100%100, c.GFXTarget%100)
}

func (c *card) driver() any { return orNA(c.file("sys/module/amdgpu/version")) }

// serial is the unique ID as a number, 0 when unknown.
func (c *card) serial() uint64 {
	v, _ := strconv.ParseUint(c.device("unique_id"), 16, 64)
	return v
}

func (c *card) kfdID() any {
	if c.node == 0 {
		return na
	}
	id, err := strconv.Atoi(c.file(fmt.Sprintf("%s/%d/gpu_id", kfdNodes, c.node)))
	if err != nil {
		return na
	}
	return id
}

func (c *card) nodeID() any { return known(uint32(c.node)) }

// clock is a DPM table: its levels, and the one in use, -1 when unknown.
func (c *card) clock(name string) ([]uint32, int) { return capture.DPM(c.device("pp_dpm_" + name)) }

// memory is a heap's size and use in bytes. ok is false when unknown.
func (c *card) memory(heap string) (total, used uint64, ok bool) {
	total, err1 := strconv.ParseUint(c.device("mem_info_"+heap+"_total"), 10, 64)
	used, err2 := strconv.ParseUint(c.device("mem_info_"+heap+"_used"), 10, 64)
	if heap == "vram" && (err1 != nil || err2 != nil) {
		return uint64(c.MemTotalMB) << 20, uint64(c.MemUsedMB) << 20, true
	}
	return total, used, err1 == nil && err2 == nil
}

// pageStates are the letters amdgpu gives pages it takes out of use.
var pageStates = map[string]string{"R": "RESERVED", "P": "PENDING", "F": "UNRESERVABLE"}

// badPages lists those pages by state. ok is false when the list is missing
// although the card has some.
func (c *card) badPages() (pages map[string][]any, ok bool) {
	pages = map[string][]any{}
	for _, line := range strings.Split(c.device("ras/gpu_vram_bad_pages"), "\n") {
		var address, size int64
		var state string
		if n, _ := fmt.Sscanf(line, "%v : %v : %s", &address, &size, &state); n == 3 {
			name := pageStates[state]
			pages[name] = append(pages[name], obj{{"page_address", address}, {"page_size", size}, {"status", name}})
		}
	}
	return pages, len(pages) > 0 || c.RetiredPages == 0
}

// link is how a GPU reaches another one.
type link struct {
	kind         string // XGMI, PCIE or N/A
	hops, weight any
	speed        string // lowest and highest bandwidth in MB/s
	mbps         uint64
	direct, up   bool
}

const (
	pcie = 2 // KFD io_link types
	xgmi = 11
)

// to finds the link the way rocm_smi does: a direct one, else PCIe through
// the CPU both hang on, or through the two CPUs and the link between them. The
// weights add up.
func (c *card) to(d *card) link {
	if p, ok := c.links[d.node]; ok && d.node != 0 && p["type"] == xgmi {
		return link{"XGMI", 1, int(p["weight"]), fmt.Sprintf("%d-%d", p["min_bandwidth"], p["max_bandwidth"]),
			p["max_bandwidth"], true, p["flags"]&1 == 1}
	}
	for near, p := range c.links {
		for far, q := range d.links {
			if p["type"] != pcie || q["type"] != pcie {
				continue
			}
			if near == far {
				return link{kind: "PCIE", hops: 2, weight: int(p["weight"] + q["weight"]), speed: na}
			}
			if between, ok := readLinks(filepath.Join(c.root, kfdNodes, strconv.Itoa(near)))[far]; ok {
				return link{kind: "PCIE", hops: 3, weight: int(p["weight"] + between["weight"] + q["weight"]), speed: na}
			}
		}
	}
	return link{kind: na, hops: na, weight: na, speed: na}
}

// process is a libfakehip client holding memory on a GPU.
type process struct {
	pid  int
	vram uint64
}

// processes reads the usage files of libfakehip, named host-pid-random. A
// client keeps its file locked while it lives; the files of dead ones are the
// agent's to remove. The name of the process is not in there. A client takes
// its lock under .lock, so probing without that could make it give up.
func (c *card) processes() []process {
	if lock, err := os.Open(filepath.Join(c.root, "hip/.lock")); err == nil {
		defer lock.Close()
		if syscall.Flock(int(lock.Fd()), syscall.LOCK_SH) != nil {
			return nil
		}
	}
	var out []process
	files, _ := filepath.Glob(filepath.Join(c.root, "hip", "*-*-*"))
	for _, path := range files {
		f, err := os.Open(path)
		if err != nil {
			continue
		}
		dead := syscall.Flock(int(f.Fd()), syscall.LOCK_SH|syscall.LOCK_NB) == nil
		f.Close()
		if dead {
			continue
		}
		data, _ := os.ReadFile(path)
		part := strings.Split(filepath.Base(path), "-")
		p := process{}
		p.pid, _ = strconv.Atoi(part[len(part)-2])
		for _, line := range strings.Split(string(data), "\n") {
			var gpu int
			var bytes uint64
			if n, _ := fmt.Sscan(line, &gpu, &bytes); n == 2 && gpu == c.Index {
				p.vram += bytes
			}
		}
		if p.vram > 0 {
			out = append(out, p)
		}
	}
	return out
}
