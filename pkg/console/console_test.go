package console

import (
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mesutoezdil/fake-gpu/pkg/cdi"
	"github.com/mesutoezdil/fake-gpu/pkg/fleet"
	"github.com/mesutoezdil/fake-gpu/pkg/profile"
	"github.com/mesutoezdil/fake-gpu/pkg/smistate"
	"github.com/mesutoezdil/fake-gpu/pkg/sysfs"
)

type fixture struct {
	t     *testing.T
	fleet *fleet.Fleet
	srv   *Server
}

func setup(t *testing.T, mode string, rendered bool) *fixture {
	t.Helper()
	c, err := profile.LoadDir("../../profiles")
	if err != nil {
		t.Fatal(err)
	}
	p, err := profile.Partition(c.Profiles["mi300x"], mode)
	if err != nil {
		t.Fatal(err)
	}
	f := fleet.New(p, "mi300x")
	f.AddCatalog(c)
	var tree *sysfs.Tree
	if rendered {
		tree = sysfs.New(p, t.TempDir())
		if err := tree.Render(); err != nil {
			t.Fatal(err)
		}
	}
	return &fixture{t, f, New(f, tree)}
}

func (x *fixture) do(method, url string, body string, code int) string {
	x.t.Helper()
	rec := httptest.NewRecorder()
	x.srv.ServeHTTP(rec, httptest.NewRequest(method, url, strings.NewReader(body)))
	if rec.Code != code {
		x.t.Fatalf("%s %s: HTTP %d, want %d: %s", method, url, rec.Code, code, rec.Body.String())
	}
	return rec.Body.String()
}

func (x *fixture) gpu(method, url string) fleet.GPU {
	x.t.Helper()
	var g fleet.GPU
	if err := json.Unmarshal([]byte(x.do(method, url, "", 200)), &g); err != nil {
		x.t.Fatal(err)
	}
	return g
}

// test/e2e/demo/ports.py checks the same title on a live cluster;
// checking it here catches a rename before CI does.
func TestConsolePage(t *testing.T) {
	x := setup(t, "SPX", false)
	for _, path := range []string{"/", "/anything"} {
		page := x.do("GET", path, "", 200)
		for _, want := range []string{"<title>fake-gpu console</title>", "/api/gpus", "/api/actions/", "</html>"} {
			if !strings.Contains(page, want) {
				t.Fatalf("%s lacks %q", path, want)
			}
		}
	}
	data, err := os.ReadFile("../../test/e2e/demo/ports.py")
	if err != nil || !strings.Contains(string(data), "<title>fake-gpu console</title>") {
		t.Fatalf("test/e2e/demo/ports.py no longer checks the title: %v", err)
	}
}

func TestActions(t *testing.T) {
	x := setup(t, "SPX", true)
	for _, action := range []string{"crash", "overheat", "ecc-error", "throttle", "retire-page", "xgmi-down", "busy"} {
		if g := x.gpu("POST", "/api/actions/"+action+"?gpu=0"); g.Status == fleet.Healthy && g.Util == 0 {
			t.Fatalf("%s had no effect", action)
		}
		if g := x.gpu("POST", "/api/actions/recover?gpu=0"); g.Status != fleet.Healthy || g.ECCErrors != 0 || g.TargetUtil != 0 {
			t.Fatalf("recover after %s: %+v", action, g)
		}
	}
	if g := x.gpu("POST", "/api/actions/overheat?gpu=1&temp=99"); g.TempC != 99 {
		t.Fatal(g)
	}
	if g := x.gpu("POST", "/api/actions/idle?gpu=1"); g.Status != fleet.Healthy {
		t.Fatal(g)
	}
	if g := x.gpu("POST", "/api/actions/busy?gpu=2&util=40&mem=10"); g.Util != 40 || g.MemUsedMB != g.MemTotalMB/10 {
		t.Fatal(g)
	}
	for _, util := range []string{"90", "90", "25"} {
		g := x.gpu("POST", "/api/actions/busy?gpu=2&util="+util+"&mem=20")
		if fmt.Sprint(g.Util) != util || g.TargetUtil != g.Util || g.MemUsedMB != g.MemTotalMB/5 {
			t.Fatal(g)
		}
		if !strings.Contains(x.do("GET", "/metrics", "", 200), fmt.Sprintf("gpu_gfx_activity{gpu_id=\"2\",card_model=%q,pci_bdf=%q} %s\n", g.Name, g.BDF, util)) {
			t.Fatalf("repeated busy did not publish utilization %s", util)
		}
	}
	if g := x.gpu("POST", "/api/actions/busy?gpu=3"); g.Util != 85 || g.MemUsedMB != g.MemTotalMB*70/100 {
		t.Fatalf("busy without parameters: %+v", g)
	}
	if g := x.gpu("POST", "/api/actions/retire-page?gpu=6&count=1024"); g.RetiredPages != 1024 {
		t.Fatal(g)
	}

	x.gpu("POST", "/api/actions/crash?gpu=7")
	for _, action := range []string{"busy", "overheat", "ecc-error", "throttle", "retire-page", "xgmi-down"} {
		if got := x.do("POST", "/api/actions/"+action+"?gpu=7", "", 409); !strings.Contains(got, "recover it first") {
			t.Fatal(got)
		}
	}
	for _, url := range []string{"/api/actions/crash", "/api/actions/crash?gpu=x", "/api/actions/crash?gpu=-1"} {
		x.do("POST", url, "", 400)
	}
	x.do("POST", "/api/actions/crash?gpu=99", "", 404)
	x.do("POST", "/api/actions/typo?gpu=0", "", 404)
}

func TestOnlySameOriginPostsChangeState(t *testing.T) {
	x := setup(t, "SPX", false)
	before, _ := x.fleet.All()
	unchanged := func(what string) {
		t.Helper()
		if after, _ := x.fleet.All(); len(after) != len(before) || after[2] != before[2] {
			t.Fatalf("%s changed the fleet", what)
		}
	}
	for _, url := range []string{
		"/api/actions/crash?gpu=2", "/api/workloads/start?gpu=2&lease=a", "/api/profiles/switch?profile=mi250x",
		"/api/profiles/switch-tray?gpu=2&profile=mi210", "/api/partitions/set?mode=CPX",
	} {
		x.do("GET", url, "", 405)
		x.do("HEAD", url, "", 405)
		unchanged("GET " + url)
	}
	for _, c := range []struct {
		site, origin string
		code         int
	}{
		{"cross-site", "http://evil.example", 403},
		{"same-site", "", 403},
		{"", "http://evil.example", 403},
		{"", "null", 403},
		{"", "http://example.com", 200}, // the host httptest requests go to
		{"same-origin", "http://proxy.example", 200},
	} {
		for method, url := range map[string]string{"POST": "/api/actions/throttle?gpu=2", "PATCH": "/api/gpus/2"} {
			r := httptest.NewRequest(method, url, strings.NewReader(`{"power_w":1}`))
			r.Header.Set("Sec-Fetch-Site", c.site)
			r.Header.Set("Origin", c.origin)
			rec := httptest.NewRecorder()
			x.srv.ServeHTTP(rec, r)
			if rec.Code != c.code {
				t.Fatalf("%s from %+v: HTTP %d", method, c, rec.Code)
			}
			if c.code != 200 {
				unchanged(method)
			}
		}
	}
}

func TestInvalidParametersChangeNothing(t *testing.T) {
	x := setup(t, "SPX", false)
	before, _ := x.fleet.Get(0)
	for _, call := range []string{
		"actions/busy?util=-5", "actions/busy?util=NaN", "actions/busy?util=101", "actions/busy?util=", "actions/busy?util=1e2",
		"actions/busy?utill=20", "actions/busy?mem=200", "actions/busy?util=20;mem=5", "actions/crash?force=1",
		"actions/ecc-error?count=0", "actions/ecc-error?count=-1", "actions/ecc-error?count=4611686018427387904",
		"actions/retire-page?count=zz", "actions/retire-page?count=1025", "actions/overheat?temp=NaN", "actions/overheat?temp=999",
		"workloads/start?lease=a&util=150", "workloads/start?lease=a&util=-5", "workloads/start?lease=a&utl=20",
	} {
		x.do("POST", "/api/"+call+"&gpu=0", "", 400)
		if after, _ := x.fleet.Get(0); after != before {
			t.Fatalf("%s changed the GPU: %+v", call, after)
		}
	}
	if g := x.gpu("POST", "/api/workloads/start?gpu=0&lease=b&util=20"); g.TargetUtil != 20 {
		t.Fatalf("a refused workload still counts: %+v", g)
	}
}

// The dashboard's buttons toggle a fault; set=1 does not.
func TestSetFaults(t *testing.T) {
	x := setup(t, "SPX", false)
	for action, want := range map[string]fleet.Status{
		"crash": fleet.Crashed, "overheat": fleet.Overheating, "ecc-error": fleet.ECCError,
		"throttle": fleet.Throttling, "retire-page": fleet.PageRetired, "xgmi-down": fleet.XGMIDown,
	} {
		url := "/api/actions/" + action + "?gpu=0"
		for _, set := range []string{"", "&set=1", "&set=1"} {
			if g := x.gpu("POST", url+set); g.Status != want {
				t.Fatalf("%s%s: %s", action, set, g.Status)
			}
		}
		if g := x.gpu("POST", url); g.Status != fleet.Healthy {
			t.Fatalf("%s no longer toggles: %s", action, g.Status)
		}
	}
	x.gpu("POST", "/api/actions/retire-page?gpu=0&count=2")
	if g := x.gpu("POST", "/api/actions/retire-page?gpu=0&count=4&set=1"); g.RetiredPages != 4 {
		t.Fatalf("%d pages, want exactly 4", g.RetiredPages)
	}
	if g := x.gpu("POST", "/api/actions/overheat?gpu=1&temp=99&set=1"); g.TempC != 99 {
		t.Fatal(g)
	}
}

func TestSyncFailureIsReported(t *testing.T) {
	x := setup(t, "SPX", true)
	path := filepath.Join(x.srv.tree.Root(), "smi/gpu0")
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(path, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, request := range []struct{ method, url, body string }{
		{"POST", "/api/actions/busy?gpu=0", ""},
		{"PATCH", "/api/gpus/0", `{"temperature_c":60}`},
	} {
		x.do(request.method, request.url, request.body, 500)
	}
	x.do("POST", "/api/profiles/switch?profile=mi250x", "", 500)
}

func TestGPUResource(t *testing.T) {
	x := setup(t, "SPX", false)
	if g := x.gpu("GET", "/api/gpus/3/"); g.Index != 3 {
		t.Fatal(g)
	}
	if g := x.gpu("POST", "/api/gpus/2"); g.Index != 2 {
		t.Fatal(g)
	}
	x.do("PATCH", "/api/gpus/2", `{"temperature_c":77}`, 200)
	x.do("PUT", "/api/gpus/2", `{"utilization_pct":33}`, 200)
	if g, _ := x.fleet.Get(2); g.TempC != 77 || g.Util != 33 {
		t.Fatal(g)
	}
	x.do("PATCH", "/api/gpus/2", `not json`, 400)
	x.do("PATCH", "/api/gpus/2", `{"temperature_c":"hot"}`, 400)
	x.do("PATCH", "/api/gpus/99", `{}`, 404)
	x.do("GET", "/api/gpus/99", "", 404)
	x.do("GET", "/api/gpus/x", "", 400)
	x.do("GET", "/api/gpus/-1", "", 400)

	var all struct {
		GPUs   []fleet.GPU  `json:"gpus"`
		System fleet.System `json:"system"`
		Trays  []fleet.Tray `json:"trays"`
	}
	if err := json.Unmarshal([]byte(x.do("GET", "/api/gpus", "", 200)), &all); err != nil || len(all.GPUs) != 8 || len(all.Trays) != 1 || all.System.Node != "fake-gpu-node" {
		t.Fatalf("%v %+v", err, all)
	}
}

func TestProfilesTraysAndPartitions(t *testing.T) {
	x := setup(t, "SPX", true)
	var catalog []fleet.Summary
	json.Unmarshal([]byte(x.do("GET", "/api/profiles", "", 200)), &catalog)
	if len(catalog) != 8 {
		t.Fatal(catalog)
	}
	var layout map[string]any
	json.Unmarshal([]byte(x.do("GET", "/api/trays/layout", "", 200)), &layout)
	if layout["tray_size"] != 8.0 || layout["can_split"] != false || layout["gpu_count"] != 8.0 {
		t.Fatal(layout)
	}

	for _, step := range []struct {
		mode  string
		total int
	}{{"DPX", 16}, {"CPX", 64}, {"QPX", 32}, {"SPX", 8}} {
		var out struct {
			Mode  string `json:"mode"`
			Total int    `json:"total_gpus"`
		}
		json.Unmarshal([]byte(x.do("POST", "/api/partitions/set?mode="+step.mode, "", 200)), &out)
		if out.Mode != step.mode || out.Total != step.total {
			t.Fatalf("%+v", out)
		}
		if !strings.Contains(x.do("GET", "/api/partitions", "", 200), `"current":"`+step.mode+`"`) {
			t.Fatal("current mode")
		}
	}
	x.do("POST", "/api/partitions/set", "", 400)
	x.do("POST", "/api/partitions/set?mode=TPX", "", 400)

	x.do("POST", "/api/profiles/switch", "", 400)
	x.do("POST", "/api/profiles/switch?profile=nope", "", 404)
	x.do("POST", "/api/profiles/switch?profile=mi250x", "", 200)
	if gpus, _ := x.fleet.All(); len(gpus) != 16 {
		t.Fatal(len(gpus))
	}
	x.do("POST", "/api/profiles/switch-tray?gpu=9&profile=mi210", "", 200)
	x.do("POST", "/api/profiles/switch-tray?gpu=9", "", 400)
	x.do("POST", "/api/profiles/switch-tray?gpu=99&profile=mi210", "", 404)
	if trays := x.fleet.Trays(); trays[1].Profile != "mi210" {
		t.Fatal(trays)
	}
}

// A fixed DPX node keeps its topology until it restarts.
func TestFixedPartitionsRefuseTopologyChanges(t *testing.T) {
	x := setup(t, "DPX", true)
	for _, url := range []string{"/api/partitions/set?mode=SPX", "/api/profiles/switch?profile=mi210", "/api/profiles/switch-tray?gpu=0&profile=mi210"} {
		x.do("POST", url, "", 409)
	}
	if gpus, _ := x.fleet.All(); len(gpus) != 16 {
		t.Fatal("topology changed")
	}
}

func TestMetricsAndHealth(t *testing.T) {
	x := setup(t, "SPX", false)
	x.gpu("POST", "/api/actions/xgmi-down?gpu=1")
	x.gpu("POST", "/api/actions/retire-page?gpu=2&count=3")
	text := x.do("GET", "/metrics", "", 200)
	for _, line := range []string{
		`gpu_temperature{gpu_id="0",card_model="AMD Instinct MI300X",pci_bdf="0000:05:00.0"} 49`,
		`gpu_total_vram{gpu_id="0",card_model="AMD Instinct MI300X",pci_bdf="0000:05:00.0"} 206158430208`,
		`gpu_clock{gpu_id="0",card_model="AMD Instinct MI300X",clock_type="mem"} 900`,
		`gpu_xgmi_link_up{gpu_id="1",card_model="AMD Instinct MI300X"} 0`,
		`gpu_xgmi_link_up{gpu_id="0",card_model="AMD Instinct MI300X"} 0`,
		`gpu_retired_pages{gpu_id="2",card_model="AMD Instinct MI300X"} 3`,
	} {
		if !strings.Contains(text, line+"\n") {
			t.Fatalf("metrics lack %s", line)
		}
	}
	if n := strings.Count(text, "\n"); n != 8*12 {
		t.Fatalf("%d metric lines, want 12 per GPU", n)
	}
	rec := httptest.NewRecorder()
	x.srv.ServeHTTP(rec, httptest.NewRequest("GET", "/healthz", nil))
	if rec.Code != http.StatusOK || rec.Body.String() != "ok" || !strings.HasPrefix(rec.Header().Get("Content-Type"), "text/plain") {
		t.Fatal("healthz")
	}
	rec = httptest.NewRecorder()
	x.srv.ServeHTTP(rec, httptest.NewRequest("GET", "/api/system", nil))
	if rec.Code != http.StatusOK || rec.Header().Get("Access-Control-Allow-Origin") != "" || rec.Header().Get("Content-Type") != "application/json" {
		t.Fatal("not JSON, or another site may read it", rec.Header())
	}
}

// MI210 cards are bridged in fours; a cut cable says nothing of the other four.
func TestLinkMetricStaysInTheHive(t *testing.T) {
	x := setup(t, "SPX", false)
	x.do("POST", "/api/profiles/switch?profile=mi210", "", 200)
	x.gpu("POST", "/api/actions/xgmi-down?gpu=1")
	text := x.do("GET", "/metrics", "", 200)
	for gpu := range 8 {
		up := 0
		if gpu > 3 {
			up = 1
		}
		if line := fmt.Sprintf(`gpu_xgmi_link_up{gpu_id="%d",card_model="AMD Instinct MI210"} %d`, gpu, up); !strings.Contains(text, line+"\n") {
			t.Errorf("metrics lack %s", line)
		}
	}
}

func TestMetricsEscapeCustomIdentity(t *testing.T) {
	x := setup(t, "SPX", false)
	if _, err := x.fleet.Patch(0, json.RawMessage(`{"name":"custom \"gpu\"\\lab"}`)); err != nil {
		t.Fatal(err)
	}
	text := x.do("GET", "/metrics", "", 200)
	want := `gpu_temperature{gpu_id="0",card_model="custom \"gpu\"\\lab",pci_bdf="0000:05:00.0"} 49` + "\n"
	if !strings.Contains(text, want) || strings.Count(text, "\n") != 8*12 {
		t.Fatalf("custom identity broke metric exposition:\n%s", text)
	}
}

func TestConcurrentFaultsKeepSurfacesConsistent(t *testing.T) {
	x := setup(t, "SPX", true)
	var wg sync.WaitGroup
	for range 12 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			rec := httptest.NewRecorder()
			x.srv.ServeHTTP(rec, httptest.NewRequest("POST", "/api/actions/crash?gpu=0", nil))
			if rec.Code != 200 {
				t.Errorf("crash: %d", rec.Code)
			}
		}()
	}
	wg.Wait()
	g, _ := x.fleet.Get(0)
	path := filepath.Join(x.srv.tree.Root(), "sys/module/amdgpu/drivers/pci:amdgpu", g.BDF)
	if _, err := os.Stat(path); g.Status != fleet.Healthy || err != nil {
		t.Fatalf("healthy GPU lost its binding: %+v %v", g, err)
	}
}

func TestVirtualPartitionCannotUnbindPhysicalGPU(t *testing.T) {
	x := setup(t, "SPX", true)
	x.do("POST", "/api/partitions/set?mode=DPX", "", 200)
	x.do("POST", "/api/actions/crash?gpu=0", "", 200)
	path := filepath.Join(x.srv.tree.Root(), "sys/module/amdgpu/drivers/pci:amdgpu/0000:05:00.0")
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("display-only crash unbound physical GPU: %v", err)
	}
}

func TestPatchCannotChangeTopology(t *testing.T) {
	x := setup(t, "DPX", true)
	for _, patch := range []string{`{"pci_bdf":"other"}`, `{"partition_index":3}`, `{"partition":"CPX"}`, `{"profile_slug":"mi210"}`} {
		x.do("PATCH", "/api/gpus/0", patch, 400)
	}
}

func TestPatchRefusesWhatItWouldIgnore(t *testing.T) {
	x := setup(t, "SPX", false)
	for _, body := range []string{`{"name":"x"}`, `{"nmae":1}`, `null`, `[1]`, `{"temperature_c":null}`, `{"status":"crashed"}`, `{"status":"healthy","temperature_c":60,"bogus":1}`} {
		x.do("PATCH", "/api/gpus/0", body, 400)
	}
	if g, _ := x.fleet.Get(0); g.Name != "AMD Instinct MI300X" || g.Status != fleet.Healthy || g.TempC == 60 {
		t.Fatalf("a refused patch changed the GPU: %+v", g)
	}
	// What a GET answered may be sent back.
	body := x.do("GET", "/api/gpus/0", "", 200)
	x.do("PUT", "/api/gpus/0", body, 200)
	x.do("POST", "/api/actions/crash?gpu=0", "", 200)
	x.do("PATCH", "/api/gpus/0", `{"temperature_c":70}`, 409)
}

func TestPatchRefusesTrailingDataAndPowerAboveTheProfile(t *testing.T) {
	x := setup(t, "SPX", false)
	x.do("PATCH", "/api/gpus/0", `{"temperature_c":70} junk`, 400)
	x.do("PATCH", "/api/gpus/0", `{"temperature_c":70}{"temperature_c":71}`, 400)
	if g, _ := x.fleet.Get(0); g.TempC == 70 || g.TempC == 71 {
		t.Fatalf("a refused patch changed the GPU: %+v", g)
	}
	x.do("PATCH", "/api/gpus/0", `{"power_w":751}`, 400) // the MI300X caps at 750 W
	x.do("PATCH", "/api/gpus/0", `{"power_cap_w":751}`, 400)
	x.do("PATCH", "/api/gpus/0", `{"power_w":750}`, 200)
	x.do("PATCH", "/api/gpus/0", "{\"temperature_c\":70}\n", 200)
}

func TestGPUResourceRefusesDelete(t *testing.T) {
	x := setup(t, "SPX", false)
	rec := httptest.NewRecorder()
	x.srv.ServeHTTP(rec, httptest.NewRequest("DELETE", "/api/gpus/0", nil))
	if rec.Code != 405 || !strings.Contains(rec.Header().Get("Allow"), "PATCH") {
		t.Fatalf("DELETE: %d, Allow %q", rec.Code, rec.Header().Get("Allow"))
	}
	if _, ok := x.fleet.Get(0); !ok {
		t.Fatal("DELETE removed the GPU")
	}
}

func TestAPIUUIDIsTheOneTheToolsShow(t *testing.T) {
	x := setup(t, "SPX", true)
	x.do("POST", "/api/partitions/set?mode=DPX", "", 200)
	var all struct{ GPUs []fleet.GPU }
	if err := json.Unmarshal([]byte(x.do("GET", "/api/gpus", "", 200)), &all); err != nil {
		t.Fatal(err)
	}
	shown, err := smistate.Read(filepath.Join(x.srv.tree.Root(), "smi"))
	if err != nil || len(shown) != len(all.GPUs) {
		t.Fatalf("tools see %d GPUs, API %d: %v", len(shown), len(all.GPUs), err)
	}
	for i, g := range all.GPUs {
		if shown[i].UUID != g.UUID || g.UUID != x.gpu("GET", fmt.Sprintf("/api/gpus/%d", i)).UUID {
			t.Fatalf("GPU %d: API %s, tools %s", i, g.UUID, shown[i].UUID)
		}
	}
}

func TestPartitionChangeRestagesNodesAndTools(t *testing.T) {
	x := setup(t, "SPX", true)
	var devices []int
	x.srv.OnProfile = func(p *profile.Profile) error { devices = append(devices, len(p.Devices)); return nil }
	smi := filepath.Join(x.srv.tree.Root(), "smi")
	x.do("POST", "/api/partitions/set?mode=DPX", "", 200)
	if shown, err := smistate.Read(smi); err != nil || len(shown) != 16 {
		t.Fatalf("after DPX the tools see %d GPUs: %v", len(shown), err)
	}
	x.do("POST", "/api/actions/crash?gpu=9", "", 200)
	if shown, _ := smistate.Read(smi); shown[9].Status != fleet.Crashed {
		t.Fatalf("a fault of a partition did not reach the tools: %+v", shown[9])
	}
	x.do("POST", "/api/partitions/set?mode=SPX", "", 200)
	if shown, err := smistate.Read(smi); err != nil || len(shown) != 8 {
		t.Fatalf("after SPX the tools see %d GPUs: %v", len(shown), err)
	}
	if fmt.Sprint(devices) != "[16 8]" {
		t.Fatalf("device nodes and CDI were staged for %v devices, want 16 then 8", devices)
	}
}

func TestWorkloadLeasesPreserveOtherCommands(t *testing.T) {
	x := setup(t, "SPX", false)
	x.do("POST", "/api/workloads/start?gpu=0&lease=first&util=70", "", 200)
	x.do("POST", "/api/workloads/start?gpu=0&lease=second&util=90", "", 200)
	g := x.gpu("POST", "/api/workloads/idle?gpu=0&lease=second")
	if g.TargetUtil != 70 {
		t.Fatalf("second command cleared first: %+v", g)
	}
	g = x.gpu("POST", "/api/workloads/idle?gpu=0&lease=first")
	if g.TargetUtil != 0 {
		t.Fatal(g)
	}
}

func TestWorkloadLeaseKeepsFaults(t *testing.T) {
	x := setup(t, "SPX", false)
	x.do("POST", "/api/actions/retire-page?gpu=0&count=2", "", 200)
	x.do("POST", "/api/workloads/start?gpu=0&lease=job", "", 200)
	x.do("POST", "/api/actions/ecc-error?gpu=0&count=7", "", 200)
	g := x.gpu("POST", "/api/workloads/idle?gpu=0&lease=job")
	if g.Status != fleet.ECCError || g.ECCErrors != 7 || g.RetiredPages != 2 || g.TargetUtil != 0 {
		t.Fatalf("the lease took the faults with it: %+v", g)
	}
}

// A client that was killed never releases its lease.
func TestLostLeasesEndWithTheirLoad(t *testing.T) {
	for _, reset := range []string{
		"/api/actions/recover?gpu=3", "/api/actions/idle?gpu=3", "/api/actions/crash?gpu=3",
		"/api/profiles/switch?profile=mi210", "/api/profiles/switch-tray?gpu=0&profile=mi210", "/api/partitions/set?mode=SPX",
	} {
		x := setup(t, "SPX", false)
		x.do("POST", "/api/workloads/start?gpu=3&lease=dead&util=90", "", 200)
		x.do("POST", reset, "", 200)
		if strings.Contains(reset, "crash") {
			x.do("POST", "/api/actions/crash?gpu=3", "", 200)
		}
		x.do("POST", "/api/workloads/start?gpu=3&lease=new&util=20", "", 200)
		if g := x.gpu("POST", "/api/workloads/idle?gpu=3&lease=dead"); g.TargetUtil != 20 {
			t.Fatalf("after %s the dead lease still counts: %+v", reset, g)
		}
	}
	x := setup(t, "SPX", false)
	x.do("POST", "/api/profiles/switch?profile=mi250x", "", 200)
	x.do("POST", "/api/workloads/start?gpu=12&lease=job", "", 200)
	x.do("POST", "/api/profiles/switch?profile=mi210", "", 200)
	x.do("POST", "/api/workloads/idle?gpu=12&lease=job", "", 200)
}

// A killed client cannot end its lease; the card frees itself without renewals.
func TestKilledClientLeaseExpires(t *testing.T) {
	x := setup(t, "SPX", false)
	now := time.Unix(1000, 0)
	x.srv.now = func() time.Time { return now }
	x.srv.LeaseTTL = 30 * time.Second
	x.do("POST", "/api/workloads/start?gpu=0&lease=killed&util=90", "", 200)
	x.do("POST", "/api/workloads/start?gpu=0&lease=alive&util=40", "", 200)
	now = now.Add(20 * time.Second)
	x.do("POST", "/api/workloads/renew?gpu=0&lease=alive", "", 200)
	now = now.Add(20 * time.Second)
	if g := x.gpu("GET", "/api/gpus/0"); g.TargetUtil != 40 {
		t.Fatalf("the expired lease still counts: %+v", g)
	}
	now = now.Add(31 * time.Second)
	x.srv.Expire()
	if g, _ := x.fleet.Get(0); g.TargetUtil != 0 {
		t.Fatalf("the card stays busy after every lease expired: %+v", g)
	}
	x.do("POST", "/api/workloads/renew?gpu=0&lease=alive", "", 404)
}

func TestLeaseLimits(t *testing.T) {
	x := setup(t, "SPX", false)
	x.do("POST", "/api/workloads/start?gpu=0&lease="+strings.Repeat("a", MaxLeaseID+1), "", 400)
	for i := range MaxLeasesPerGPU {
		x.do("POST", fmt.Sprintf("/api/workloads/start?gpu=0&lease=l%d", i), "", 200)
	}
	x.do("POST", "/api/workloads/start?gpu=0&lease=extra", "", 429)
	x.do("POST", "/api/workloads/start?gpu=0&lease=l0", "", 200) // a renewal is not a new lease
}

func TestPatchedCrashEndsWorkloads(t *testing.T) {
	x := setup(t, "SPX", false)
	x.do("POST", "/api/workloads/start?gpu=0&lease=dead&util=90", "", 200)
	x.do("POST", "/api/actions/crash?gpu=0", "", 200)
	x.do("POST", "/api/actions/recover?gpu=0", "", 200)
	x.do("POST", "/api/workloads/start?gpu=0&lease=new&util=20", "", 200)
	if g, _ := x.fleet.Get(0); g.TargetUtil != 20 {
		t.Fatalf("the workload survived the crash: %+v", g)
	}
}

func TestProfileSwitchUpdatesCDI(t *testing.T) {
	x := setup(t, "SPX", true)
	path := filepath.Join(t.TempDir(), "amd.json")
	x.srv.OnProfile = func(p *profile.Profile) error { return cdi.Generate(p, x.srv.tree.Root()).Write(path) }
	x.do("POST", "/api/profiles/switch?profile=mi250x", "", 200)
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var spec cdi.Spec
	if err := json.Unmarshal(data, &spec); err != nil || len(spec.Devices) != 17 {
		t.Fatalf("CDI inventory: %v %+v", err, spec)
	}
}

func TestTickRetriesFailedFaultSync(t *testing.T) {
	x := setup(t, "SPX", true)
	blocked := filepath.Join(x.srv.tree.Root(), "sys/class/kfd/kfd/topology/nodes/2/ras/fatal_error")
	if err := os.MkdirAll(blocked, 0o755); err != nil {
		t.Fatal(err)
	}
	x.do("POST", "/api/actions/crash?gpu=0", "", 500)
	if err := os.Remove(blocked); err != nil {
		t.Fatal(err)
	}
	sim := fleet.NewSimulator(x.fleet)
	sim.OnTick = func(g *fleet.GPU) {
		if err := x.srv.tree.Apply(g); err != nil {
			t.Fatal(err)
		}
	}
	sim.Step()
	path := filepath.Join(x.srv.tree.Root(), "sys/module/amdgpu/drivers/pci:amdgpu/0000:05:00.0")
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("failed crash was not reconciled: %v", err)
	}
}

func TestSlowClientsDoNotBlockOthers(t *testing.T) {
	for name, slow := range map[string]func(net.Conn){
		"unfinished body": func(c net.Conn) {
			fmt.Fprint(c, "PATCH /api/gpus/0 HTTP/1.1\r\nHost: x\r\nContent-Length: 100\r\n\r\n{")
		},
		"unread replies": func(c net.Conn) {
			c.SetWriteDeadline(time.Now().Add(time.Second))
			for {
				if _, err := fmt.Fprint(c, "GET /metrics HTTP/1.1\r\nHost: x\r\n\r\n"); err != nil {
					return
				}
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			server := httptest.NewUnstartedServer(setup(t, "SPX", false).srv)
			active := make(chan struct{}, 1)
			server.Config.ConnState = func(_ net.Conn, state http.ConnState) {
				if state == http.StateActive {
					select {
					case active <- struct{}{}:
					default:
					}
				}
			}
			server.Start()
			defer server.Close()
			conn, err := net.Dial("tcp", server.Listener.Addr().String())
			if err != nil {
				t.Fatal(err)
			}
			defer conn.Close()
			slow(conn)
			select {
			case <-active:
			case <-time.After(5 * time.Second):
				t.Fatal("the server never started reading the slow client")
			}
			client := &http.Client{Timeout: 2 * time.Second}
			for _, path := range []string{"/healthz", "/api/system"} {
				reply, err := client.Get(server.URL + path)
				if err != nil {
					t.Fatal(err)
				}
				reply.Body.Close()
				if reply.StatusCode != http.StatusOK {
					t.Fatalf("%s: HTTP %d", path, reply.StatusCode)
				}
			}
		})
	}
}

func TestVirtualSwitchRestoresCrashedPhysicalCardAndNonHiveMetrics(t *testing.T) {
	x := setup(t, "SPX", true)
	x.do("POST", "/api/profiles/switch?profile=mi250x", "", 200)
	g0, _ := x.fleet.Get(0)
	g9, _ := x.fleet.Get(9)
	bound0 := filepath.Join(x.srv.tree.Root(), "sys/module/amdgpu/drivers/pci:amdgpu", g0.BDF)
	bound9 := filepath.Join(x.srv.tree.Root(), "sys/module/amdgpu/drivers/pci:amdgpu", g9.BDF)

	// Crash GPU 0 (tray 0: 0-7) and GPU 9 (tray 1: 8-15), then switch tray 0: GPU 0 heals on sysfs, GPU 9 stays unbound.
	x.do("POST", "/api/actions/crash?gpu=0", "", 200)
	x.do("POST", "/api/actions/crash?gpu=9", "", 200)
	if _, err := os.Stat(bound0); !os.IsNotExist(err) {
		t.Fatal("GPU 0 still bound after crash")
	}
	x.do("POST", "/api/profiles/switch-tray?gpu=0&profile=mi210", "", 200)
	if _, err := os.Stat(bound0); err != nil {
		t.Fatalf("switching tray 0 did not restore physical GPU 0: %v", err)
	}
	if _, err := os.Stat(bound9); !os.IsNotExist(err) {
		t.Fatal("switching tray 0 unexpectedly restored tray 1's crashed GPU")
	}

	// Switch back to mi300x, crash GPU 5, then set virtual partition mode: physical GPU 5 is restored in sysfs.
	x.do("POST", "/api/profiles/switch?profile=mi300x", "", 200)
	g5, _ := x.fleet.Get(5)
	bound5 := filepath.Join(x.srv.tree.Root(), "sys/module/amdgpu/drivers/pci:amdgpu", g5.BDF)
	x.do("POST", "/api/actions/crash?gpu=5", "", 200)
	x.do("POST", "/api/partitions/set?mode=DPX", "", 200)
	if _, err := os.Stat(bound5); err != nil {
		t.Fatalf("setPartition did not restore physical GPU 5: %v", err)
	}

	// Non-xGMI cards (empty Hive) do not propagate link faults across independent PCIe slots.
	noHive := &profile.Profile{
		Card: profile.Card{
			Name: "PCIe Card", Device: 0x744c,
			Memory:    profile.Memory{VRAM: 48 << 30},
			Power:     profile.Power{Socket: 50, MaxCap: 300},
			Thermal:   profile.Thermal{Edge: 40},
			Clocks:    profile.Clocks{GFXMin: 500, GFX: 500, GFXMax: 2500, MemMin: 500, Mem: 1000, MemMax: 1000},
			Partition: profile.Modes{Compute: "SPX", Memory: "NPS1"},
		},
		Devices: []profile.Device{
			{Index: 0, UUID: "u0", BDF: "0000:01:00.0", RenderMinor: 128},
			{Index: 1, UUID: "u1", BDF: "0000:02:00.0", RenderMinor: 129},
		},
	}
	s := New(fleet.New(noHive, "pcie"), nil)
	rec := httptest.NewRecorder()
	s.ServeHTTP(rec, httptest.NewRequest("POST", "/api/actions/crash?gpu=0", nil))
	rec = httptest.NewRecorder()
	s.ServeHTTP(rec, httptest.NewRequest("GET", "/metrics", nil))
	if !strings.Contains(rec.Body.String(), `gpu_xgmi_link_up{gpu_id="1",card_model="PCIe Card"} 1`+"\n") {
		t.Fatalf("independent PCIe card lost link metric when peer crashed:\n%s", rec.Body.String())
	}
}
