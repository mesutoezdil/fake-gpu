package main

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/mesutoezdil/fake-gpu/pkg/console"
	"github.com/mesutoezdil/fake-gpu/pkg/fleet"
	"github.com/mesutoezdil/fake-gpu/pkg/profile"
	"github.com/mesutoezdil/fake-gpu/pkg/sysfs"
	"gopkg.in/yaml.v3"
)

func TestExecReportsIdleFailure(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.Path, "idle") {
			http.Error(w, "sync failed", 500)
			return
		}
		w.Write([]byte(`{"index":0,"status":"healthy"}`))
	}))
	defer server.Close()
	for _, exit := range []string{"0", "3"} {
		var out, errOut bytes.Buffer
		code := run([]string{"-api", server.URL, "exec", "-gpu", "0", "--", "sh", "-c", "exit " + exit}, &out, &errOut)
		if (exit == "0" && code != 1) || (exit == "3" && code != 3) || !strings.Contains(errOut.String(), "restoring idle") {
			t.Fatalf("command exit %s: code %d, %s", exit, code, errOut.String())
		}
	}
}

// TestMain lets a test run this binary as fakegpuctl, or as a command that
// counts the interrupts it gets.
func TestMain(m *testing.M) {
	switch out := os.Getenv("COUNT_INTERRUPTS"); {
	case os.Getenv("RUN_FAKEGPUCTL") != "":
		os.Unsetenv("RUN_FAKEGPUCTL")
		main()
	case out != "":
		interrupts := make(chan os.Signal, 8)
		signal.Notify(interrupts, os.Interrupt)
		os.WriteFile(out, []byte("ready"), 0o644)
		<-interrupts
		// A copy of the interrupt would follow the first at once; count until
		// no more comes for a while.
		n := 1
		for quiet := time.NewTimer(300 * time.Millisecond); ; {
			select {
			case <-interrupts:
				n++
				quiet.Reset(300 * time.Millisecond)
				continue
			case <-quiet.C:
			}
			break
		}
		os.WriteFile(out, []byte(strconv.Itoa(n)), 0o644)
	default:
		os.Exit(m.Run())
	}
}

// leases serves the workload API and reports each released lease.
func leases(t *testing.T) (url string, released chan string) {
	released = make(chan string, 8)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/idle") {
			released <- r.URL.Query().Get("lease")
		}
		w.Write([]byte(`{}`))
	}))
	t.Cleanup(server.Close)
	return server.URL, released
}

func waitFor(t *testing.T, path, want string) {
	t.Helper()
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		got, _ := os.ReadFile(path)
		if string(got) == want {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("%s holds %q, want %q", path, got, want)
		}
	}
}

func TestExecReleasesTheCardWhenKilled(t *testing.T) {
	for _, sig := range []syscall.Signal{syscall.SIGHUP, syscall.SIGQUIT, syscall.SIGTERM, syscall.SIGINT} {
		url, released := leases(t)
		marker := filepath.Join(t.TempDir(), "started")
		cmd := exec.Command(os.Args[0], "-api", url, "exec", "-gpu", "0", "--", "sh", "-c", "printf up > "+marker+"; exec sleep 30")
		cmd.Env = append(os.Environ(), "RUN_FAKEGPUCTL=1")
		cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true} // no terminal
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		waitFor(t, marker, "up")
		cmd.Process.Signal(sig)
		cmd.Wait()
		if code := cmd.ProcessState.ExitCode(); code != 128+int(sig) {
			t.Errorf("%v: exit code %d", sig, code)
		}
		if len(released) != 1 {
			t.Errorf("%v left the card busy", sig)
		}
	}
}

func TestExecDeliversCtrlCOnce(t *testing.T) {
	python, err := exec.LookPath("python3")
	if err != nil {
		t.Skip("python3 provides the terminal")
	}
	url, _ := leases(t)
	count := filepath.Join(t.TempDir(), "count")
	const terminal = `
import os, pty, sys, time
count = sys.argv[1]
pid, tty = pty.fork()
if pid == 0:
    os.execvp(sys.argv[2], sys.argv[2:])
while not os.path.exists(count):
    time.sleep(0.01)
time.sleep(0.2)
os.write(tty, b"\x03")
try:
    while os.read(tty, 1024):
        pass
except OSError:
    pass  # the last user of the terminal is gone
os.waitpid(pid, 0)
`
	cmd := exec.Command(python, "-c", terminal, count, os.Args[0], "-api", url, "exec", "-gpu", "0", "--", os.Args[0])
	cmd.Env = append(os.Environ(), "RUN_FAKEGPUCTL=1", "COUNT_INTERRUPTS="+count)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	waitFor(t, count, "1")
}

func TestExecRejectsGPUOverride(t *testing.T) {
	var out, errOut bytes.Buffer
	if code := run([]string{"exec", "-gpu", "0", "gpu=1", "--", "true"}, &out, &errOut); code != 2 {
		t.Fatalf("gpu override: exit %d: %s", code, errOut.String())
	}
}

func TestCtlDrivesTheRealAPI(t *testing.T) {
	data, err := os.ReadFile("../../profiles/mi300x.yaml")
	if err != nil {
		t.Fatal(err)
	}
	var p profile.Profile
	if err := yaml.Unmarshal(data, &p); err != nil {
		t.Fatal(err)
	}
	state := fleet.New(&p, "mi300x")
	server := httptest.NewServer(console.New(state, nil))
	defer server.Close()
	call := func(want int, args ...string) string {
		t.Helper()
		var out, errOut bytes.Buffer
		if code := run(append([]string{"-api", server.URL}, args...), &out, &errOut); code != want {
			t.Fatalf("%v: exit %d: %s%s", args, code, out.String(), errOut.String())
		}
		return out.String() + errOut.String()
	}

	if got := call(0, "retire-page", "-gpu", "2", "count=3"); !strings.Contains(got, "GPU 2: page_retired") {
		t.Fatalf("action output %q", got)
	}
	if g, _ := state.Get(2); g.RetiredPages != 3 {
		t.Fatalf("count=3 did not reach the API: %+v", g)
	}
	for _, args := range [][]string{{"throttle", "-gpu", "1"}, {"throttle", "-gpu", "1"}} {
		if got := call(0, args...); !strings.Contains(got, "GPU 1: throttling") {
			t.Fatalf("a repeated fault: %q", got)
		}
	}
	if got := call(0, "throttle", "-gpu", "1", "set=0"); !strings.Contains(got, "GPU 1: healthy") {
		t.Fatalf("set=0 toggles: %q", got)
	}
	call(0, "busy", "-gpu", "0", "util=77")
	if g, _ := state.Get(0); g.TargetUtil != 77 {
		t.Fatalf("util=77 did not reach the API: %+v", g)
	}
	list := call(0, "list")
	if strings.Count(list, "AMD Instinct MI300X") != 8 || !strings.Contains(list, "page_retired") {
		t.Fatalf("list:\n%s", list)
	}
	if got := call(1, "throttle", "-gpu", "42"); !strings.Contains(got, "404") {
		t.Fatalf("missing GPU: %q", got)
	}
	call(1, "no-such-action", "-gpu", "0")
	call(2, "throttle")
	call(2, "busy", "-gpu", "0", "util")
	call(2)
	call(2, "list", "-gpu", "3")
	call(0, "-h")
	call(0, "busy", "-h")
	server.Close()
	call(1, "list")
}

func TestScenarioRunsFaultsAndChecks(t *testing.T) {
	data, err := os.ReadFile("../../profiles/mi300x.yaml")
	if err != nil {
		t.Fatal(err)
	}
	var p profile.Profile
	if err := yaml.Unmarshal(data, &p); err != nil {
		t.Fatal(err)
	}
	state := fleet.New(&p, "mi300x")
	sim := fleet.NewSimulator(state)
	sim.Start(5 * time.Millisecond)
	defer sim.Stop()
	server := httptest.NewServer(console.New(state, nil))
	defer server.Close()

	write := func(body string) string {
		t.Helper()
		path := filepath.Join(t.TempDir(), "scenario.yaml")
		if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
		return path
	}
	run := func(want int, body string) string {
		t.Helper()
		var out, errOut bytes.Buffer
		if code := run([]string{"-api", server.URL, "run", write(body)}, &out, &errOut); code != want {
			t.Fatalf("exit %d, want %d:\n%s%s", code, want, out.String(), errOut.String())
		}
		return out.String() + errOut.String()
	}

	// Steps run in time order even when written out of order.
	got := run(0, `
name: load then throttle
steps:
  - {at: 300ms, gpu: 1, do: throttle, expect: {status: throttling, throttled: "true", power_w: "<= 380"}, within: 3s}
  - {at: 0s, gpu: 1, do: busy, args: {util: "90"}, expect: {utilization_pct: ">= 87", power_w: "> 500"}, within: 3s}
  - {at: 600ms, gpu: 1, do: recover, expect: {status: healthy, target_utilization_pct: "0"}, within: 3s}
`)
	busyAt, throttleAt := strings.Index(got, "busy -> healthy"), strings.Index(got, "throttle -> throttling")
	if busyAt < 0 || throttleAt < 0 || busyAt > throttleAt || !strings.Contains(got, "scenario passed") {
		t.Fatalf("steps out of order or not passed:\n%s", got)
	}

	// An expectation that never holds fails the run and says what it saw.
	if got := run(1, `
steps:
  - {at: 0s, gpu: 2, do: retire-page, expect: {retired_pages: ">= 5"}, within: 400ms}
`); !strings.Contains(got, "retired_pages is 1, want >= 5") {
		t.Fatalf("failure message: %s", got)
	}
	run(1, "steps:\n  - {at: 0s, gpu: 0, expect: {no_such_field: \"1\"}}\n")
	run(1, "steps:\n  - {at: 0s, gpu: 0, expect: {status: \"> 3\"}, within: 200ms}\n")
	run(1, "steps: []\n")
	run(1, "steps:\n  - {at: 0s, gpu: 99, do: throttle}\n")

	for body, want := range map[string]string{
		"steps:\n  - {at: 0s, gpu: 0, do: busy, expects: {status: crashed}}\n":                    "expects not found",
		"steps:\n  - {at: 0s, gpu: 0, exppect: {status: crashed}}\n":                              "exppect not found",
		"steps:\n  - {at: 0s, do: crash}\n":                                                       "step 1 has no gpu",
		"steps:\n  - {at: 0s, gpu: 0}\n":                                                          "step 1 has no do",
		"steps:\n  - {at: 0s, gpu: 0, args: {util: \"5\"}, expect: {status: healthy}}\n":          "args but no do",
		"steps:\n  - {at: 0s, gpu: 0, do: recover}\n---\nsteps: []\n":                             "more than one",
		"steps:\n  - {at: -5s, gpu: 0, do: recover}\n":                                            "negative",
		"steps:\n  - {at: 0s, gpu: 0, expect: {status: healthy}, within: -5s}\n":                  "negative",
		"steps:\n  - {at: 20ms, gpu: 0, do: recover}\n  - {at: 0s, gpu: 0, do: no-such-action}\n": "step 2 (no-such-action)",
	} {
		if got := run(1, body); !strings.Contains(got, want) {
			t.Fatalf("%q: %s", body, got)
		}
	}

	// The shipped examples must at least parse into steps.
	examples, _ := filepath.Glob("../../examples/scenarios/*.yaml")
	if len(examples) < 2 {
		t.Fatal("example scenarios missing")
	}
	for _, file := range examples {
		if sc, err := loadScenario(file); err != nil || sc.Name == "" {
			t.Fatalf("%s: %v %+v", file, err, sc)
		}
	}
}

func TestExecHoldsTheCardBusyWhileTheCommandRuns(t *testing.T) {
	data, err := os.ReadFile("../../profiles/mi300x.yaml")
	if err != nil {
		t.Fatal(err)
	}
	var p profile.Profile
	if err := yaml.Unmarshal(data, &p); err != nil {
		t.Fatal(err)
	}
	state := fleet.New(&p, "mi300x")
	server := httptest.NewServer(console.New(state, nil))
	defer server.Close()

	dir := t.TempDir()
	marker, release := filepath.Join(dir, "started"), filepath.Join(dir, "release")
	done := make(chan int)
	if _, err := state.Busy(3, 95, 70); err != nil {
		t.Fatal(err)
	}
	go func() {
		var out, errOut bytes.Buffer
		done <- run([]string{"-api", server.URL, "exec", "-gpu", "3", "util=80", "--",
			"sh", "-c", "touch " + marker + "; while [ ! -e " + release + " ]; do sleep 0.02; done; exit 3"}, &out, &errOut)
	}()
	for i := 0; ; i++ {
		if _, err := os.Stat(marker); err == nil {
			break
		}
		if i > 200 {
			t.Fatal("command never started")
		}
		time.Sleep(10 * time.Millisecond)
	}
	if g, _ := state.Get(3); g.TargetUtil != 80 {
		t.Fatalf("card not busy while the command runs: %+v", g)
	}
	if err := os.WriteFile(release, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if code := <-done; code != 3 {
		t.Fatalf("exit code %d, want the command's 3", code)
	}
	if g, _ := state.Get(3); g.TargetUtil != 0 {
		t.Fatalf("card left busy after the command: %+v", g)
	}

	var out, errOut bytes.Buffer
	if code := run([]string{"-api", server.URL, "exec", "-gpu", "3", "--", "/no/such/binary"}, &out, &errOut); code != 127 {
		t.Fatalf("missing binary: exit %d", code)
	}
	if code := run([]string{"-api", server.URL, "exec", "-gpu", "3", "--", "./main_test.go"}, &out, &errOut); code != 126 {
		t.Fatalf("file that is not executable: exit %d", code)
	}
	if g, _ := state.Get(3); g.TargetUtil != 0 {
		t.Fatal("card left busy after a command that could not start")
	}
	if code := run([]string{"-api", server.URL, "exec", "-gpu", "3"}, &out, &errOut); code != 2 {
		t.Fatalf("no command: exit %d", code)
	}
}

func TestScenarioChecksRenderedFiles(t *testing.T) {
	data, err := os.ReadFile("../../profiles/mi300x.yaml")
	if err != nil {
		t.Fatal(err)
	}
	var p profile.Profile
	if err := yaml.Unmarshal(data, &p); err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	renderer := sysfs.New(&p, root)
	if err := renderer.Render(); err != nil {
		t.Fatal(err)
	}
	state := fleet.New(&p, "mi300x")
	sim := fleet.NewSimulator(state)
	sim.Start(5 * time.Millisecond)
	defer sim.Stop()
	server := httptest.NewServer(console.New(state, renderer))
	defer server.Close()
	t.Setenv("FAKE_GPU_STATE_DIR", root)

	play := func(path string) (int, string) {
		var out, errOut bytes.Buffer
		code := run([]string{"-api", server.URL, "run", path}, &out, &errOut)
		return code, out.String() + errOut.String()
	}
	// The scenario the image ships has to pass against a real renderer.
	if code, got := play("../../examples/scenarios/faults.yaml"); code != 0 {
		t.Fatalf("shipped fault scenario failed:\n%s", got)
	}

	bad := filepath.Join(t.TempDir(), "bad.yaml")
	body := "steps:\n  - {at: 0s, gpu: 0, do: retire-page, files: {sys/class/drm/card0/device/ras/gpu_vram_bad_pages: \"lines 5\"}, within: 300ms}\n"
	if err := os.WriteFile(bad, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	if code, got := play(bad); code != 1 || !strings.Contains(got, "has 1 lines, want 5") {
		t.Fatalf("file expectation: exit %d\n%s", code, got)
	}
	missing := filepath.Join(t.TempDir(), "missing.yaml")
	if err := os.WriteFile(missing, []byte("steps:\n  - {at: 0s, gpu: 0, files: {sys/no/such/file: \"1\"}, within: 200ms}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if code, _ := play(missing); code != 1 {
		t.Fatal("a missing file passed")
	}
}

func TestThermalRunawayFitsEveryProfile(t *testing.T) {
	c, err := profile.LoadDir("../../profiles")
	if err != nil {
		t.Fatal(err)
	}
	for _, slug := range c.Slugs {
		if code, got := playFast(t, fleet.New(c.Profiles[slug], slug), "thermal-runaway.yaml"); code != 0 {
			t.Errorf("%s:\n%s", slug, got)
		}
	}
}

// The faults an earlier command left must not change what a scenario does.
func TestLinkFlapRunsOnAFaultedFleet(t *testing.T) {
	c, err := profile.LoadDir("../../profiles")
	if err != nil {
		t.Fatal(err)
	}
	state := fleet.New(c.Profiles["mi300x"], "mi300x")
	for range 2 {
		state.Set(2, fleet.PageRetired, 2)
		state.Set(3, fleet.XGMIDown, 0)
		if code, got := playFast(t, state, "link-flap.yaml"); code != 0 {
			t.Fatal(got)
		}
	}
}

// playFast runs a shipped scenario with milliseconds between its steps
// instead of seconds.
func playFast(t *testing.T, state *fleet.Fleet, file string) (int, string) {
	t.Helper()
	sim := fleet.NewSimulator(state)
	sim.Start(5 * time.Millisecond)
	defer sim.Stop()
	server := httptest.NewServer(console.New(state, nil))
	defer server.Close()
	raw, err := os.ReadFile("../../examples/scenarios/" + file)
	if err != nil {
		t.Fatal(err)
	}
	fast := filepath.Join(t.TempDir(), file)
	if err := os.WriteFile(fast, regexp.MustCompile(`at: (\d+)s`).ReplaceAll(raw, []byte("at: ${1}ms")), 0o644); err != nil {
		t.Fatal(err)
	}
	var out, errOut bytes.Buffer
	code := run([]string{"-api", server.URL, "run", fast}, &out, &errOut)
	return code, out.String() + errOut.String()
}

func TestFileChecksStayInStateDir(t *testing.T) {
	parent := t.TempDir()
	root := filepath.Join(parent, "state")
	if err := os.MkdirAll(filepath.Join(root, "sys"), 0o755); err != nil {
		t.Fatal(err)
	}
	for path, body := range map[string]string{filepath.Join(parent, "secret"): "hidden", filepath.Join(root, "sys/ok"): "1"} {
		if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(filepath.Join(parent, "secret"), filepath.Join(root, "sys/link")); err != nil {
		t.Fatal(err)
	}
	t.Setenv("FAKE_GPU_STATE_DIR", root)
	if got := fileHolds("sys/ok", "1"); got != "" {
		t.Fatalf("a file of the state dir failed: %s", got)
	}
	for _, path := range []string{"../secret", filepath.Join(parent, "secret"), "sys/link", "sys/../../secret"} {
		if got := fileHolds(path, "~hidden"); !strings.Contains(got, "outside") && !strings.Contains(got, "leads") {
			t.Errorf("%s was not refused: %q", path, got)
		}
	}
}
