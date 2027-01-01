package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/mesutoezdil/fake-gpu/pkg/fleet"
	"github.com/mesutoezdil/fake-gpu/pkg/profile"
	"github.com/mesutoezdil/fake-gpu/pkg/smistate"
	"github.com/mesutoezdil/fake-gpu/pkg/sysfs"
)

// node is a rendered node of MI300X that the CLI is pointed at.
type node struct {
	*profile.Profile
	root string
}

func (n node) bdf(gpu int) string { return n.Devices[gpu].BDF }

// celsius reads a sensor of the first GPU from the tree.
func (n node) celsius(t *testing.T, sensor string) int {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(n.root, "sys/class/drm/card0/device/hwmon/hwmon0", sensor))
	if err != nil {
		t.Fatal(err)
	}
	var milli int
	fmt.Sscan(string(b), &milli)
	return milli / 1000
}

// state renders the node, split into mode when one is given.
func state(t *testing.T, mode string, change func(gpus []fleet.GPU)) node {
	t.Helper()
	p, err := profile.Load("../../profiles/mi300x.yaml")
	if err == nil && mode != "" {
		p, err = profile.Partition(p, mode)
	}
	if err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	if err := sysfs.New(p, root).Render(); err != nil {
		t.Fatal(err)
	}
	smi := filepath.Join(root, "smi")
	if change != nil {
		gpus := fleet.FromProfile(p, "mi300x")
		change(gpus)
		if err := smistate.Sync(smi, gpus); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("FAKE_GPU_STATE_DIR", root)
	return node{p, root}
}

func cli(line string) (out, errOut string, code int) {
	var o, e bytes.Buffer
	code = run(strings.Fields(line), &o, &e)
	return o.String(), e.String(), code
}

func must(t *testing.T, line string) string {
	t.Helper()
	out, errOut, code := cli(line)
	if code != 0 || errOut != "" {
		t.Fatalf("%s: exit %d, %s", line, code, errOut)
	}
	return out
}

// at walks decoded JSON: "0.usage.gfx_activity.value".
func at(t *testing.T, line, path string) any {
	t.Helper()
	var v any
	if err := json.Unmarshal([]byte(must(t, line)), &v); err != nil {
		t.Fatalf("%s: %v", line, err)
	}
	for _, step := range strings.Split(path, ".") {
		switch node := v.(type) {
		case map[string]any:
			next, ok := node[step]
			if !ok {
				t.Fatalf("%s: no %q of %q", line, step, path)
			}
			v = next
		case []any:
			var i int
			if _, err := fmt.Sscan(step, &i); err != nil || i >= len(node) {
				t.Fatalf("%s: no %q of %q", line, step, path)
			}
			v = node[i]
		default:
			t.Fatalf("%s: %q of %q is below %v", line, step, path, v)
		}
	}
	return v
}

// The options of amdsmi_parser.py in ROCm 7.0, for the commands that read.
func TestAcceptsAMDsFlags(t *testing.T) {
	// Two GPUs are enough for hundreds of runs.
	if err := os.WriteFile(filepath.Join(state(t, "", nil).root, "smi/count"), []byte("2\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	device := "-g=0 --gpu=0"
	watch := "-w=1_-i=1 --watch=1_--iterations=1 -w=2_-W=1 --watch=2_--watch_time=1"
	for command, flags := range map[string]string{
		"version": "", "list": "-e --enumeration " + device,
		"static": "-a --asic -b --bus -V --vbios -d --driver -v --vram -c --cache -B --board -R --process-isolation -r --ras " +
			"-C --clock -p --partition -l --limit -P --soc-pstate -x --xgmi-plpd -u --numa " + device,
		"firmware": "-f --ucode-list --fw-list " + device, "ucode": "",
		"bad-pages": "-p --pending -r --retired -u --un-res " + device,
		"metric": "-m --mem-usage -u --usage -p --power -c --clock -t --temperature -P --pcie -e --ecc -k --ecc-blocks -V --voltage " +
			"-f --fan -C --voltage-curve -o --overdrive -l --perf-level -x --xgmi-err -E --energy -v --violation -T --throttle " + device + " " + watch,
		"process":  "-G --general -e --engine -p=1 --pid=1 -n=x --name=x " + device + " " + watch,
		"topology": "-a --access -w --weight -o --hops -t --link-type -b --numa-bw -c --coherent -n --atomics -d --dma -z --bi-dir " + device,
		"monitor": "-p --power-usage -t --temperature -u --gfx -m --mem -n --encoder -d --decoder -e --ecc -v --vram-usage -r --pcie " +
			"-q --process -V --violation " + device + " " + watch,
		"dmon": "", "xgmi": "-m --metric -l --link-status " + device, "partition": "-c --current -m --memory -a --accelerator " + device,
	} {
		for _, f := range append(strings.Fields(flags), "", "--loglevel=DEBUG") {
			for _, format := range []string{"", "--json", "--csv"} {
				line := strings.Join([]string{"amd-smi", command, strings.NewReplacer("_-", " -").Replace(f), format}, " ")
				out, errOut, code := cli(line)
				if code != 0 || out == "" {
					t.Errorf("%s: exit %d, %s", line, code, errOut)
				}
				if format == "--json" && !json.Valid([]byte(out)) && !strings.Contains(f, "-w") {
					t.Errorf("%s: not JSON:\n%s", line, out)
				}
			}
		}
	}
}

func TestRefuses(t *testing.T) {
	root := state(t, "", nil).root
	for line, want := range map[string]string{
		"list 3 --json":             `"code": -2`,
		"metric --gpu -5":           "Error code: -5",
		"metric --gpu 8":            "Can not find a device: GPU '8' Error code: -3",
		"metric --gpu 0 99":         "Error code: -3",
		"metric --gpu 0000:ff:00.0": "Error code: -3",
		"metric --gpu card0":        "Error code: -5",
		"metric --gpu":              "Error code: -6",
		"metric --gpu --json":       `"code": -6`,
		"metric --bogus":            "Error code: -2",
		"metric --p":                "Error code: -2", // power, pcie or perf-level
		"metric --json=1":           "Error code: -2",
		"metric --json --csv":       "Parameter '--csv' is invalid",
		"metric -i 3":               "Error code: -2",
		"metric -w 0":               "Error code: -5",
		"metric -w 9999999999":      "Error code: -5", // would overflow a Duration
		"metric -w 1 -W 9999999999": "Error code: -5",
		"static --clock nope":       "Error code: -5",
		"process --pid x":           "Error code: -5",
		"list --watch 1":            "Error code: -2",
		"version --gpu 0":           "Error code: -2",
		"bogus":                     "Error code: -10",
		"set --gpu 0":               "Error code: -7",
		"list --file /nowhere/x":    "Error code: -4",
	} {
		out, errOut, code := cli("amd-smi " + line)
		if code == 0 || out != "" || !strings.Contains(errOut, want) {
			t.Errorf("%s: exit %d, printed %q, error %q, want %q", line, code, out, errOut, want)
		}
	}
	for _, line := range []string{"showtemp", "--bogus", "-d 8 -t", "-d -1 -t", "-d", "--json", "--showmeminfo tape"} {
		if out, errOut, code := cli("rocm-smi " + line); code == 0 || out != "" || errOut == "" {
			t.Errorf("rocm-smi %s: exit %d, printed %q", line, code, out)
		}
	}
	t.Setenv("FAKE_GPU_STATE_DIR", filepath.Join(root, "none"))
	if _, _, code := cli("amd-smi list"); code == 0 {
		t.Error("list without a state succeeded")
	}
	if out := must(t, "amd-smi version"); !strings.HasPrefix(out, "AMDSMI Tool: ") {
		t.Errorf("version without a state: %q", out)
	}
}

func TestSelectsGPUs(t *testing.T) {
	n := state(t, "", nil)
	uuid := at(t, "amd-smi list --json", "2.uuid").(string)
	for given, want := range map[string]string{
		"0 1": "0 1", "all": "0 1 2 3 4 5 6 7", "3 1 3": "3 1", n.bdf(1): "1", strings.TrimPrefix(n.bdf(1), "0000:"): "1", strings.ToUpper(n.bdf(5)): "5",
		uuid: "2", strings.ToUpper(uuid) + " 0": "2 0",
	} {
		var got []string
		for _, line := range strings.Split(must(t, "amd-smi list --gpu "+given), "\n") {
			if gpu, ok := strings.CutPrefix(line, "GPU: "); ok {
				got = append(got, gpu)
			}
		}
		if strings.Join(got, " ") != want {
			t.Errorf("--gpu %s chose %v, want %s", given, got, want)
		}
	}
}

func TestJSONHasAMDsShape(t *testing.T) {
	n := state(t, "", func(gpus []fleet.GPU) {
		gpus[1].Throttled, gpus[1].Util, gpus[1].PowerW, gpus[1].ECCErrors = true, 85, 640, 3
	})
	// A newer agent appends rows.
	f, err := os.OpenFile(filepath.Join(n.root, "smi/gpu1"), os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	fmt.Fprintln(f, "a_newer_key 1")
	f.Close()

	for _, c := range []struct {
		line, path string
		want       any
	}{
		{"list", "1.bdf", n.bdf(1)},
		{"list", "1.partition_id", 0.0},
		{"list -e", "1.render", "renderD129"},
		{"list -e", "1.hip_id", 1.0},
		{"static", "gpu_data.1.asic.vendor_id", "0x1002"},
		{"static", "gpu_data.1.vram.type", "HBM3"},
		{"static", "gpu_data.1.asic.device_id", "0x74a1"},
		{"static", "gpu_data.1.asic.target_graphics_version", "gfx942"},
		{"static", "gpu_data.1.asic.oam_id", na},
		{"static", "gpu_data.1.bus.max_pcie_speed.value", 32.0},
		{"static", "gpu_data.1.bus.pcie_interface_version", "Gen 5"},
		{"static", "gpu_data.1.limit.max_power.unit", "W"},
		{"static", "gpu_data.1.vram.size.value", 196608.0},
		{"static", "gpu_data.1.vram.bit_width.value", 8192.0},
		{"static -p", "gpu_data.1.partition.accelerator_partition", "SPX"},
		{"static -C SYS", "gpu_data.1.clock.sys.frequency_levels.Level 1", "2100 MHz"},
		{"metric", "gpu_data.1.usage.gfx_activity.value", 85.0},
		{"metric", "gpu_data.1.power.socket_power.value", 640.0},
		{"metric", "gpu_data.1.power.throttle_status", "THROTTLED"},
		{"metric", "gpu_data.0.power.throttle_status", "UNTHROTTLED"},
		{"metric", "gpu_data.1.ecc.total_uncorrectable_count", 3.0},
		{"metric", "gpu_data.1.temperature.edge.unit", "C"},
		{"metric", "gpu_data.1.clock.gfx_0.max_clk.value", 2100.0},
		{"metric", "gpu_data.1.fan.rpm", na},
		{"metric", "gpu_data.1.mem_usage.total_vram.value", 196608.0},
		{"metric", "gpu_data.1.xgmi_err", "AMDSMI_XGMI_STATUS_NO_ERRORS"},
		{"monitor", "1.power_usage.value", 640.0},
		{"monitor", "1.vram_total.value", 192.0},
		{"monitor -q", "1.process_list.0.process_info", idle},
		{"process", "1.process_list.0.process_info", idle},
		{"bad-pages", "1.retired", "No bad pages found."},
		{"firmware", "1.fw_list", na},
		{"topology", "1.links.1.link_type", "SELF"},
		{"topology", "1.links.0.link_type", "XGMI"},
		{"topology", "1.links.0.num_hops", 1.0},
		{"topology", "1.links.0.bandwidth", fmt.Sprintf("0-%d", n.XGMI.LinkGBps*1000)},
		{"xgmi", "xgmi_metric.0.1.link_metrics.max_bandwidth.value", float64(n.XGMI.LinkGBps * 8)},
		{"xgmi", "link_status.1.link_status.6", "U"},
		{"xgmi", "link_status.1.link_status.7", "U"},
		{"xgmi", "link_status.1.link_status.1", "X"},
		{"xgmi", "link_status.1.link_status.0", "U"},
		{"partition", "current_partition.1.accelerator_type", "SPX"},
		{"partition", "memory_partition.1.current_memory_partition", "NPS1"},
		{"version", "0.tool", "AMDSMI Tool"},
		{"", "0.gpu_info_list.1.gfx_util", 85.0},
	} {
		if got := at(t, "amd-smi "+c.line+" --json", c.path); got != c.want {
			t.Errorf("%s: %s is %v, want %v", c.line, c.path, got, c.want)
		}
	}
	var one map[string][]map[string]any
	if err := json.Unmarshal([]byte(must(t, "amd-smi metric -g 1 -pu --json")), &one); err != nil {
		t.Fatal(err)
	}
	if gpu := one["gpu_data"]; len(gpu) != 1 || len(gpu[0]) != 3 {
		t.Errorf("metric -g 1 -pu has more than gpu, usage and power: %v", one)
	}
}

// Cards without xGMI between them meet at their CPU, or cross to the other one.
func TestLinksThroughTheCPUs(t *testing.T) {
	p, err := profile.Load("../../profiles/mi210.yaml")
	if err != nil {
		t.Fatal(err)
	}
	p.XGMI.Hive = ""
	for i := range p.Devices {
		p.Devices[i].Hive = ""
	}
	root := t.TempDir()
	if err := sysfs.New(p, root).Render(); err != nil {
		t.Fatal(err)
	}
	t.Setenv("FAKE_GPU_STATE_DIR", root)
	near, far := 1, len(p.Devices)-1
	if p.NUMA(p.Devices[0].BDF) != p.NUMA(p.Devices[near].BDF) || p.NUMA(p.Devices[0].BDF) == p.NUMA(p.Devices[far].BDF) {
		t.Fatal("the profile puts the cards elsewhere")
	}
	for to, want := range map[int][2]float64{near: {2, 40}, far: {3, 72}} {
		link := fmt.Sprintf("0.links.%d.", to)
		kind, hops, weight := at(t, "amd-smi topology --json", link+"link_type"), at(t, "amd-smi topology --json", link+"num_hops"), at(t, "amd-smi topology --json", link+"weight")
		if kind != "PCIE" || hops != want[0] || weight != want[1] {
			t.Errorf("GPU 0 to %d: %v, %v hops, weight %v, want %v", to, kind, hops, weight, want)
		}
	}
}

func TestTextAndCSV(t *testing.T) {
	n := state(t, "", nil)
	root, first, second := n.root, n.bdf(0), n.bdf(1)
	gpu := fleet.FromProfile(n.Profile, "mi300x")[0]
	for line, want := range map[string]string{
		"list --csv":                 "gpu,gpu_bdf,gpu_uuid,kfd_id,node_id,partition_id\r\n0," + first + ",",
		"metric -u --csv":            "gpu,gfx_activity,umc_activity,",
		"metric -c --csv":            "gpu,gfx_0_clk,gfx_0_min_clk,",
		"topology -w --csv":          "gpu,bdf,weight_gpu_0,weight_gpu_1,",
		"metric -u -g 0":             "GPU: 0\n    USAGE:\n        GFX_ACTIVITY: 0 %\n",
		"metric -t -g 0":             fmt.Sprintf("HOTSPOT: %d °C\n", n.celsius(t, "temp2_input")),
		"monitor":                    "GPU  XCP  POWER   GPU_T   MEM_T   GFX_CLK   GFX%   MEM%   ENC%   DEC%      VRAM_USAGE\n  0    0" + fmt.Sprintf("%5d W", gpu.PowerW),
		"topology -t -g 0 1":         "LINK TYPE TABLE:\n             " + first + " " + second + "\n" + first + " SELF         XGMI",
		"xgmi -l -g 0":               "GPU0   " + first + "  X     U     U     U     U     U     U     U     \n",
		"partition -c -g 0":          "\n0       NPS1    SPX   ",
		"metric --help":              "--perf-level",
		"--help":                     "bad-pages",
		"":                           "| AMD-SMI 27.2.0+fake-gpu ",
		"metric -c -g 0 --mem-usage": "    CLOCK:\n        GFX_0:\n            CLK: 500 MHz\n",
	} {
		if out := must(t, "amd-smi "+line); !strings.Contains(out, want) {
			t.Errorf("%s: no %q in\n%s", line, want, out)
		}
	}
	file := filepath.Join(root, "out")
	for range 2 {
		if out := must(t, "amd-smi list -g 0 --file "+file); out != "" {
			t.Errorf("--file printed %q", out)
		}
	}
	if b, _ := os.ReadFile(file); strings.Count(string(b), "GPU: 0\n") != 2 {
		t.Errorf("--file does not append: %q", b)
	}
	// Only the snapshots, as in a container that mounts nothing else.
	if err := os.RemoveAll(filepath.Join(root, "sys")); err != nil {
		t.Fatal(err)
	}
	if out := must(t, "amd-smi metric -g 0 -t -m"); !strings.Contains(out, fmt.Sprintf("EDGE: %d °C\n        HOTSPOT: N/A\n", gpu.TempC)) || !strings.Contains(out, fmt.Sprintf("TOTAL_VRAM: %d MB", gpu.MemTotalMB)) {
		t.Errorf("without the tree:\n%s", out)
	}
}

func TestBadPages(t *testing.T) {
	root := state(t, "", func(gpus []fleet.GPU) { gpus[0].RetiredPages, gpus[1].RetiredPages, gpus[2].RetiredPages = 2, 1, 1 }).root
	for gpu, table := range []string{"0x00001000 : 0x00001000 : R\n0x00002000 : 0x00001000 : R\n", "0x00003000 : 0x00001000 : P\n", ""} {
		path := filepath.Join(root, fmt.Sprintf("sys/class/drm/card%d/device/ras/gpu_vram_bad_pages", gpu))
		if err := os.WriteFile(path, []byte(table), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	for path, want := range map[string]any{
		"0.retired.1.page_address": 8192.0, "0.retired.1.status": "RESERVED", "0.pending": "No bad pages found.",
		"1.pending.page_address": 12288.0, "1.pending.page_size": 4096.0, "2.retired": na,
	} {
		if got := at(t, "amd-smi bad-pages --json", path); got != want {
			t.Errorf("%s is %v, want %v", path, got, want)
		}
	}
	if out := must(t, "rocm-smi -d 0 --showretiredpages"); !strings.Contains(out, "Page 0x2000: 0x1000 RESERVED") {
		t.Errorf("rocm-smi --showretiredpages:\n%s", out)
	}
}

func TestProcesses(t *testing.T) {
	root := state(t, "", nil).root
	if err := os.MkdirAll(filepath.Join(root, "hip"), 0o755); err != nil {
		t.Fatal(err)
	}
	client := func(name, usage string) *os.File {
		f, err := os.Create(filepath.Join(root, "hip", name))
		if err != nil {
			t.Fatal(err)
		}
		fmt.Fprint(f, usage)
		return f
	}
	live := client("my-host-4711-Ab12Cd", "1 1073741824\n3 1048576\n")
	defer live.Close()
	if err := syscall.Flock(int(live.Fd()), syscall.LOCK_EX); err != nil {
		t.Fatal(err)
	}
	client("my-host-4712-Ab12Cd", "1 4096\n").Close()

	// Without a starting client the CLI takes this long; with one it must
	// keep waiting ten times as long, and at least 100 ms.
	began := time.Now()
	cli("amd-smi process")
	window := max(10*time.Since(began), 100*time.Millisecond)

	// A client that starts holds .lock until its own file is locked.
	starting := client(".lock", "")
	if err := syscall.Flock(int(starting.Fd()), syscall.LOCK_EX); err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		cli("amd-smi process")
	}()
	select {
	case <-done:
		t.Error("the CLI probed the clients while one was starting")
	case <-time.After(window):
	}
	starting.Close()
	<-done

	const info = "0.process_list.0.process_info"
	for line, want := range map[string]any{info + ".pid": 4711.0, info + ".name": na, info + ".memory_usage.vram_mem.value": 1073741824.0} {
		if got := at(t, "amd-smi process -g 1 --json", line); got != want {
			t.Errorf("%s is %v, want %v", line, got, want)
		}
	}
	for _, line := range []string{"process -g 0", "process -g 1 --pid 4712", "process -g 1 --name python"} {
		if out := must(t, "amd-smi "+line); !strings.Contains(out, idle) {
			t.Errorf("%s:\n%s", line, out)
		}
	}
	if out := must(t, "amd-smi process -g 3 -G"); !strings.Contains(out, "MEM_USAGE: 1.0 MB") || strings.Contains(out, "VRAM_MEM") {
		t.Errorf("process -G:\n%s", out)
	}
	if out := must(t, "rocm-smi --showpids"); !strings.Contains(out, "4711") || strings.Contains(out, "4712") {
		t.Errorf("rocm-smi --showpids:\n%s", out)
	}
	if _, err := os.Stat(filepath.Join(root, "hip/my-host-4712-Ab12Cd")); err != nil {
		t.Error("the CLI removed a file of the agent")
	}
}

// Two partitions share an address, and only the first has the card's links
// and modes.
func TestPartitionedCards(t *testing.T) {
	n := state(t, "DPX", nil)
	for _, c := range []struct {
		line, path string
		want       any
	}{
		{"list", "1.partition_id", 1.0},
		{"list", "2.partition_id", 0.0},
		{"list --gpu " + n.bdf(2), "0.gpu", 2.0},
		{"partition", "current_partition.0.accelerator_type", "DPX"},
		{"partition", "current_partition.1.partition_id", "1"},
		{"xgmi", "link_status.1.gpu", 2.0},
		{"xgmi", "link_status.1.link_status.6", "U"},
		{"xgmi", "link_status.1.link_status.7", "U"},
		{"xgmi", "link_status.1.link_status.1", "X"},
		{"xgmi", "link_status.1.link_status.0", "U"},
	} {
		if got := at(t, "amd-smi "+c.line+" --json", c.path); got != c.want {
			t.Errorf("%s: %s is %v, want %v", c.line, c.path, got, c.want)
		}
	}
}

func TestROCmSMI(t *testing.T) {
	n := state(t, "", func(gpus []fleet.GPU) { gpus[1].Util = 85 })
	gpu := fleet.FromProfile(n.Profile, "mi300x")[0]
	for _, flags := range []string{"-a", "--showallinfo", "-i", "--showid", "-v", "--showvbios", "--showdriverversion", "--showmemvendor",
		"--showproductname", "--showserial", "--showuniqueid", "--showbus", "--showpagesinfo", "--showpendingpages", "--showretiredpages",
		"--showunreservablepages", "-f", "--showfan", "-P", "--showpower", "-t", "--showtemp", "-u", "--showuse", "--showmemuse", "--showvoltage",
		"-c", "--showclocks", "-g", "--showgpuclocks", "-M", "--showmaxpower", "-p", "--showperflevel", "--showmeminfo vram gtt", "--showpids",
		"--showpids details", "--showreplaycount", "--showxgmierr", "--showtopo", "--showtopoaccess", "--showtopoweight", "--showtopohops",
		"--showtopotype", "--showtoponuma", "--showcomputepartition", "--showmemorypartition", "-V", "--version", "-tuP -d 0 1"} {
		if out := must(t, "rocm-smi "+flags); out == "" {
			t.Errorf("rocm-smi %s printed nothing", flags)
		}
		if out := must(t, "rocm-smi --json "+flags); !json.Valid([]byte(out)) {
			t.Errorf("rocm-smi %s --json: %s", flags, out)
		}
		must(t, "rocm-smi --csv "+flags)
	}
	for _, c := range []struct {
		flags, path string
		want        any
	}{
		{"-u", "card1.GPU use (%)", "85"},
		{"-t", "card0.Temperature (Sensor junction) (C)", fmt.Sprintf("%d.0", n.celsius(t, "temp2_input"))},
		{"-M", "card0.Max Graphics Package Power (W)", fmt.Sprintf("%d.0", gpu.PowerCapW)},
		{"-c", "card0.sclk clock speed:", "(500Mhz)"},
		{"--showmeminfo vram", "card0.VRAM Total Memory (B)", "206158430208"},
		{"--showdriverversion", "system.Driver version", at(t, "amd-smi static -d --json", "gpu_data.0.driver.version")},
		{"--showtopotype", "system.(Topology) Link type between DRM devices 0 and 1", "XGMI"},
	} {
		if got := at(t, "rocm-smi --json "+c.flags, c.path); got != c.want {
			t.Errorf("rocm-smi %s: %s is %v, want %v", c.flags, c.path, got, c.want)
		}
	}
	for line, want := range map[string]string{
		"":              "VRAM%  GPU%",
		"-u":            "GPU[1]\t\t: GPU use (%): 85\n",
		"-c -d 0":       "GPU[0]\t\t: sclk clock level: 0: (500Mhz)\n",
		"-d 1 -u --csv": "device,GPU use (%)\ncard1,85\n",
	} {
		if out := must(t, "rocm-smi "+line); !strings.Contains(out, want) {
			t.Errorf("rocm-smi %s: no %q in\n%s", line, want, out)
		}
	}
}

func TestHumanListsPlainValues(t *testing.T) {
	var b strings.Builder
	human(&b, 0, obj{{"modes", []any{"SPX", 2, obj{{"name", "x"}}}}})
	if want := "MODES:\n    - SPX\n    - 2\n    NAME: x\n"; b.String() != want {
		t.Errorf("got\n%swant\n%s", b.String(), want)
	}
}

func TestMonitorVRAMPercent(t *testing.T) {
	state(t, "SPX", nil) // 300 of 196608 MB in use
	if out := must(t, "amd-smi monitor -v -g 0 --json"); !strings.Contains(out, `"value": 0.15,`) {
		t.Errorf("VRAM%% of an idle MI300X: %s", out)
	}
}

func TestMissingStateIsACodedError(t *testing.T) {
	t.Setenv("FAKE_GPU_STATE_DIR", t.TempDir())
	_, errOut, code := cli("amd-smi list --json")
	if code == 0 || !strings.Contains(errOut, `"code": -1`) || !strings.Contains(errOut, "Unable to detect any GPU devices") {
		t.Errorf("exit %d, %q", code, errOut)
	}
}

func TestNoGPUsIsAnError(t *testing.T) {
	n := state(t, "", nil)
	if err := os.WriteFile(filepath.Join(n.root, "smi/count"), []byte("0\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	_, errOut, code := cli("amd-smi list")
	if code == 0 || !strings.Contains(errOut, "Unable to detect any GPU devices") {
		t.Errorf("exit %d, %q", code, errOut)
	}
}

func TestPodSeesOnlyItsRenderNodes(t *testing.T) {
	state(t, "", nil)
	dri := t.TempDir()
	if err := os.WriteFile(filepath.Join(dri, "renderD130"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	old := driDir
	driDir = dri
	t.Cleanup(func() { driDir = old })

	if got := strings.Count(must(t, "amd-smi list"), "GPU: "); got != 8 {
		t.Errorf("without FAKE_GPU: %d GPUs, want all 8", got)
	}
	t.Setenv("FAKE_GPU", "1")
	if out := must(t, "rocm-smi"); strings.Count(out, "0x74a1") != 1 {
		t.Errorf("rocm-smi in a pod with renderD130: %q", out)
	}
	out := must(t, "amd-smi list")
	if strings.Count(out, "GPU: ") != 1 || !strings.Contains(out, "GPU: 2\n") {
		t.Errorf("in a pod with renderD130: %q", out)
	}
	if err := os.Remove(filepath.Join(dri, "renderD130")); err != nil {
		t.Fatal(err)
	}
	if _, errOut, code := cli("amd-smi list"); code == 0 || !strings.Contains(errOut, "Unable to detect any GPU devices") {
		t.Errorf("no render node: exit %d, %q", code, errOut)
	}
}

func TestBadSnapshotFailsOnlyItsGPU(t *testing.T) {
	n := state(t, "", nil)
	if err := os.WriteFile(filepath.Join(n.root, "smi/gpu0"), []byte("garbage\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	must(t, "amd-smi metric -u -g 1")
	_, errOut, code := cli("amd-smi metric -u -g 0")
	if code == 0 || !strings.Contains(errOut, "GPU 0") {
		t.Errorf("exit %d, %q", code, errOut)
	}
}

func TestCrashedGPUIsLost(t *testing.T) {
	state(t, "", func(gpus []fleet.GPU) { gpus[2].Status = fleet.Crashed })
	if out := must(t, "amd-smi list"); !strings.Contains(out, "GPU: 2") {
		t.Errorf("list does not show the crashed card:\n%s", out)
	}
	_, errOut, code := cli("amd-smi metric -g 2")
	if code == 0 || !strings.Contains(errOut, "Can not find a device: GPU '2' Error code: -3") || strings.Contains(errOut, "crashed") {
		t.Errorf("exit %d, %q", code, errOut)
	}
	must(t, "amd-smi metric -g 1")
}

func TestOptionsBeforeTheCommand(t *testing.T) {
	state(t, "", nil)
	if at(t, "amd-smi --json static", "gpu_data.0.gpu") != 0.0 {
		t.Error("--json before the command")
	}
	for _, line := range []string{"amd-smi --json --csv list", "amd-smi list --json --csv"} {
		if _, _, code := cli(line); code == 0 {
			t.Errorf("%s: exit 0", line)
		}
	}
	if out := must(t, "amd-smi -V"); !strings.HasPrefix(out, "AMDSMI Tool: 27.2.0") || !strings.Contains(out, "ROCm version: 10.2.0") {
		t.Errorf("-V: %q", out)
	}
	must(t, "amd-smi static -C gfx")
}

func TestThrottleReportsTheLimit(t *testing.T) {
	state(t, "", func(gpus []fleet.GPU) { gpus[1].Status, gpus[1].Throttled = fleet.Overheating, true })
	if got := at(t, "amd-smi metric -v -g 1 --json", "gpu_data.0.throttle.socket_thermal_violation_status"); got != "ACTIVE" {
		t.Errorf("socket_thermal status is %v", got)
	}
	if got := at(t, "amd-smi metric -T -g 0 --json", "gpu_data.0.throttle.ppt_violation_status"); got != "NOT ACTIVE" {
		t.Errorf("ppt status is %v", got)
	}
}

func TestROCmSMIOtherFlags(t *testing.T) {
	n := state(t, "", nil)
	for _, f := range strings.Fields("-m -b -s -l -r --showsclkrange --showmclkrange --showprofile --showrasinfo --showhw --showfwinfo --showpidgpus --showverbose") {
		if _, errOut, code := cli("rocm-smi " + f); code != 0 {
			t.Errorf("%s: exit %d, %s", f, code, errOut)
		}
	}
	if !strings.Contains(must(t, "rocm-smi --showsclkrange -d 0"), "Valid sclk range: 500Mhz - 2100Mhz") {
		t.Error("no sclk range")
	}
	if at(t, "rocm-smi --showtemp --json", "system.Driver version") == "" {
		t.Error("no system key")
	}
	_ = n
}

// Every profile of the card is listed, by the XCC count the snapshot holds.
func TestPartitionProfiles(t *testing.T) {
	for _, c := range []struct {
		file, want string
	}{
		{"mi210", ""},
		{"mi250x", ""},
		{"mi300x", "SPX:1:NPS1:8 DPX:2:NPS1,NPS2:4 QPX:4:NPS1,NPS4:2 CPX:8:NPS1,NPS4:1"},
		{"mi300a", "SPX:1:NPS1:6 TPX:3:NPS1:2 CPX:6:NPS1:1"},
		{"mi350x", "SPX:1:NPS1:8 DPX:2:NPS1,NPS2:4 QPX:4:NPS1,NPS2:2 CPX:8:NPS1,NPS2:1"},
	} {
		p, err := profile.Load("../../profiles/" + c.file + ".yaml")
		if err != nil {
			t.Fatal(err)
		}
		root := t.TempDir()
		if err := smistate.Sync(filepath.Join(root, "smi"), fleet.FromProfile(p, c.file)[:1]); err != nil {
			t.Fatal(err)
		}
		t.Setenv("FAKE_GPU_STATE_DIR", root)
		var got []string
		var sections map[string][]map[string]any
		if err := json.Unmarshal([]byte(must(t, "amd-smi partition -a --json")), &sections); err != nil {
			t.Fatal(err)
		}
		rows := sections["partition_profiles"]
		for _, r := range rows {
			if r["accelerator_type"] == na {
				continue
			}
			got = append(got, fmt.Sprintf("%v:%v:%v:%v", strings.TrimSuffix(r["accelerator_type"].(string), "*"), r["num_partitions"], r["memory_partition_caps"], r["resource_instances"]))
		}
		if strings.Join(got, " ") != c.want {
			t.Errorf("%s: profiles %q, want %q", c.file, got, c.want)
		}
	}
}

// The table lists what the hardware supports, in any mode, while the card
// offers fewer modes in sysfs, and the current one has its index.
func TestPartitionProfileIndex(t *testing.T) {
	state(t, "DPX", nil)
	for path, want := range map[string]any{"current_partition.0.accelerator_profile_index": 1.0,
		"current_partition.1.accelerator_profile_index": na} {
		if got := at(t, "amd-smi partition -c --json", path); got != want {
			t.Errorf("%s is %v, want %v", path, got, want)
		}
	}
	if got := at(t, "amd-smi partition -m --json", "memory_partition.0.memory_partition_caps"); got != "NPS1,NPS2,NPS4" {
		t.Errorf("memory caps %v", got)
	}
}

func TestPartitionProfilesText(t *testing.T) {
	state(t, "DPX", nil)
	out := must(t, "amd-smi partition -a")
	for _, want := range []string{"PROFILE_INDEX", "XCC", "ACCELERATOR_PARTITION_RESOURCES:", "Legend:"} {
		if !strings.Contains(out, want) {
			t.Errorf("no %q in\n%s", want, out)
		}
	}
	if !strings.Contains(out, "DPX*  ") || strings.Contains(out, "SPX*") {
		t.Errorf("only the current mode has a star:\n%s", out)
	}
}

// The profile rows follow amd-smi: the GPU shows on its first row, the partition
// ID only on the current mode, and the resources count on across profiles.
func TestPartitionProfileRows(t *testing.T) {
	state(t, "", nil)
	var sections map[string][]map[string]any
	if err := json.Unmarshal([]byte(must(t, "amd-smi partition -a -g 1 --json")), &sections); err != nil {
		t.Fatal(err)
	}
	rows := sections["partition_profiles"]
	if len(rows) != 4 {
		t.Fatalf("%d profiles: %v", len(rows), rows)
	}
	for i, r := range rows {
		gpu, star, id := any(""), "SPX", any(na)
		if i == 0 {
			gpu, star, id = 1.0, "SPX*", "0"
		}
		if i > 0 {
			star = []string{"", "DPX", "QPX", "CPX"}[i]
		}
		if r["gpu_id"] != gpu || r["accelerator_type"] != star || r["partition_id"] != id || r["resource_index"] != float64(i) {
			t.Errorf("row %d: %v", i, r)
		}
	}
	if !strings.Contains(must(t, "amd-smi partition -a -g 1"), "SPX*              0                1 ") {
		t.Error("partition ID is not padded to 17")
	}
}
