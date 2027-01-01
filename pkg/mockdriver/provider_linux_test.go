package mockdriver

import (
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/mesutoezdil/fake-gpu/internal/needroot"
	"github.com/mesutoezdil/fake-gpu/pkg/profile"
	"golang.org/x/sys/unix"
)

// A dynamic major well above the fixed DRM (226) and KFD (234) numbers.
const testMajor = 511

func testProvider(t *testing.T) *Provider {
	t.Helper()
	return &Provider{
		root:      t.TempDir(),
		hostDev:   t.TempDir(),
		prefix:    "fake-gpu-test",
		major:     testMajor,
		endpoints: map[uint32]*endpoint{},
		hidden:    map[uint32]bool{},
		classDir:  t.TempDir(),
		Errors:    make(chan error, 1),
	}
}

// scriptedProvider runs a shell script as the helper: it registers itself in
// the fake class directory like a CUSE device and then waits for the agent's
// pipe to close, as mock-device does.
func scriptedProvider(t *testing.T) *Provider {
	t.Helper()
	p := testProvider(t)
	p.helper = filepath.Join(t.TempDir(), "helper.sh")
	dir := p.classDir + "/$1"
	script := "#!/bin/sh\nmkdir -p \"" + dir + "\" && echo \"" + strconv.Itoa(testMajor) + ":$3\" > \"" + dir + "/tmp\" && mv \"" + dir + "/tmp\" \"" + dir + "/dev\"\ncat <&3 >/dev/null\n"
	if err := os.WriteFile(p.helper, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return p
}

func gpuProfile(n int) *profile.Profile {
	prof := &profile.Profile{}
	for i := 0; i < n; i++ {
		prof.Devices = append(prof.Devices, profile.Device{Index: i, RenderMinor: firstRender + i})
	}
	return prof
}

func TestHelperExitsWhenAgentDies(t *testing.T) {
	p := scriptedProvider(t)
	began := time.Now()
	if err := p.start(255, "kfd"); err != nil {
		t.Fatal(err)
	}
	e := p.endpoints[255]
	t.Cleanup(e.stop)
	// The helper is up once its node exists; it must then stay alive ten times
	// as long as that took, and at least 300 ms.
	window := max(10*time.Since(began), 300*time.Millisecond)
	select {
	case <-e.done:
		t.Fatal("helper exited while the agent was alive")
	case <-time.After(window):
	}
	// What the kernel does to the pipe when the agent is killed.
	_ = e.alive.Close()
	select {
	case <-e.done:
	case <-time.After(5 * time.Second):
		t.Fatal("helper outlived the agent")
	}
}

func TestReconcileDropsNodesOfRemovedGPUs(t *testing.T) {
	requireRoot(t)
	p := scriptedProvider(t)
	if err := p.Reconcile(gpuProfile(2)); err != nil {
		t.Fatal(err)
	}
	defer p.Close()
	if err := p.Reconcile(gpuProfile(1)); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"dri/card1", "dri/renderD129"} {
		for _, base := range []string{filepath.Join(p.root, "dev"), p.hostDev} {
			if _, err := os.Lstat(filepath.Join(base, path)); !os.IsNotExist(err) {
				t.Errorf("%s/%s left after the GPU went away: %v", base, path, err)
			}
		}
	}
}

func TestReconcileKeepsCrashedGPUOffTheHost(t *testing.T) {
	requireRoot(t)
	p := scriptedProvider(t)
	if err := p.Reconcile(gpuProfile(2)); err != nil {
		t.Fatal(err)
	}
	defer p.Close()
	if err := p.RemoveDevice(1); err != nil {
		t.Fatal(err)
	}
	if err := p.Reconcile(gpuProfile(2)); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(filepath.Join(p.hostDev, "dri/renderD129")); !os.IsNotExist(err) {
		t.Fatalf("Reconcile put a crashed GPU back on the host: %v", err)
	}
	if err := p.RestoreDevice(1); err != nil {
		t.Fatal(err)
	}
	charDevice(t, filepath.Join(p.hostDev, "dri/renderD129"))
}

func TestReconcileRecordsMajorBeforeFinishing(t *testing.T) {
	p := scriptedProvider(t)
	if err := p.start(255, "kfd"); err != nil {
		t.Fatal(err)
	}
	defer p.endpoints[255].stop()
	if data, err := os.ReadFile(p.majorFile()); err != nil || string(data) != "511\n" {
		t.Fatalf("device-major = %q, %v", data, err)
	}
}

func TestClosedProviderStartsNothing(t *testing.T) {
	p := scriptedProvider(t)
	p.Close()
	if err := p.Reconcile(gpuProfile(1)); err == nil || len(p.endpoints) != 0 {
		t.Fatalf("Reconcile after Close: %v, %d endpoints", err, len(p.endpoints))
	}
}

func TestMountedAt(t *testing.T) {
	table := "36 1 8:1 / / rw - ext4 /dev/sda1 rw\n41 36 0:5 /card0 /dev/with\\040space/card0 rw - devtmpfs dev rw\n"
	if !mountedAt(table, "/dev/with space/card0") || !mountedAt(table, "/") || mountedAt(table, "/dev") {
		t.Error("mountedAt misreads the table")
	}
}

// fakeEndpoint stands in for a CUSE helper with a process that only waits.
func fakeEndpoint(t *testing.T, p *Provider, minor uint32, path string) *endpoint {
	t.Helper()
	cmd := exec.Command("sleep", "60")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	e := &endpoint{cmd: cmd, done: make(chan struct{}), minor: minor, path: path}
	go func() { _ = cmd.Wait(); close(e.done) }()
	t.Cleanup(func() { _ = cmd.Process.Kill(); <-e.done })
	p.endpoints[minor] = e
	return e
}

func requireRoot(t *testing.T) {
	t.Helper()
	needroot.Require(t)
}

func charDevice(t *testing.T, path string) (uint32, uint32) {
	t.Helper()
	var st unix.Stat_t
	if err := unix.Lstat(path, &st); err != nil {
		t.Fatal(err)
	}
	if st.Mode&unix.S_IFMT != unix.S_IFCHR {
		t.Fatalf("%s is not a character device", path)
	}
	return unix.Major(uint64(st.Rdev)), unix.Minor(uint64(st.Rdev))
}

func TestReconcileRejectsNonContiguousInventory(t *testing.T) {
	for _, dev := range []profile.Device{
		{Index: 0, RenderMinor: 130},
		{Index: -1, RenderMinor: 127},
		{Index: 64, RenderMinor: 192},
	} {
		p := testProvider(t)
		err := p.Reconcile(&profile.Profile{Devices: []profile.Device{dev}})
		if err == nil || !strings.Contains(err.Error(), "contiguous") {
			t.Errorf("%+v: Reconcile error = %v, want contiguous-index error", dev, err)
		}
		// Validation runs before any helper starts or any file is written.
		if len(p.endpoints) != 0 {
			t.Errorf("%+v: started %d endpoints before rejecting", dev, len(p.endpoints))
		}
		if _, err := os.Stat(filepath.Join(p.root, "device-major")); !os.IsNotExist(err) {
			t.Errorf("%+v: wrote device-major before rejecting", dev)
		}
	}
}

func TestWriteMajorIsAtomic(t *testing.T) {
	p := testProvider(t)
	if err := p.writeMajor(); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(p.root, "device-major"))
	if err != nil || string(data) != "511\n" {
		t.Fatalf("device-major = %q, %v", data, err)
	}
	if _, err := os.Stat(filepath.Join(p.root, "device-major.tmp")); !os.IsNotExist(err) {
		t.Fatal("temporary file left behind")
	}
}

func TestUnknownGPUIsAnError(t *testing.T) {
	p := testProvider(t)
	if err := p.RemoveDevice(3); err == nil || !strings.Contains(err.Error(), "no CUSE endpoint for GPU 3") {
		t.Errorf("RemoveDevice error = %v", err)
	}
	if err := p.RestoreDevice(3); err == nil || !strings.Contains(err.Error(), "no CUSE endpoint for GPU 3") {
		t.Errorf("RestoreDevice error = %v", err)
	}
}

func TestIsMountpoint(t *testing.T) {
	if !isMountpoint("/") {
		t.Error("/ is not reported as a mount point")
	}
	if isMountpoint(filepath.Join(t.TempDir(), "plain")) {
		t.Error("a plain temporary path is reported as a mount point")
	}
}

func TestCloseStopsHelpersAndForgetsMajor(t *testing.T) {
	p := testProvider(t)
	e := fakeEndpoint(t, p, 255, "kfd")
	if err := p.writeMajor(); err != nil {
		t.Fatal(err)
	}
	p.Close()
	select {
	case <-e.done:
	default:
		t.Fatal("helper still running after Close")
	}
	if len(p.endpoints) != 0 {
		t.Fatalf("%d endpoints left after Close", len(p.endpoints))
	}
	if _, err := os.Stat(filepath.Join(p.root, "device-major")); !os.IsNotExist(err) {
		t.Fatal("device-major kept after Close")
	}
}

func TestClosePreservesUnexpectedHostPathAndMajor(t *testing.T) {
	p := testProvider(t)
	fakeEndpoint(t, p, 255, "kfd")
	if err := p.writeMajor(); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(p.hostDev, "kfd")
	if err := os.Symlink("/dev/null", path); err != nil {
		t.Fatal(err)
	}
	p.Close()
	if target, err := os.Readlink(path); err != nil || target != "/dev/null" {
		t.Fatalf("unexpected host path changed: %q, %v", target, err)
	}
	if _, err := os.Stat(p.majorFile()); err != nil {
		t.Fatalf("ownership marker lost after failed cleanup: %v", err)
	}
}

func TestNodesCreatesBothCopiesIdempotently(t *testing.T) {
	requireRoot(t)
	p := testProvider(t)
	e := fakeEndpoint(t, p, 128, "dri/renderD128")
	// A stale plain file where the node belongs is replaced.
	stale := filepath.Join(p.hostDev, "dri/renderD128")
	if err := os.MkdirAll(filepath.Dir(stale), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(stale, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ {
		if err := p.nodes(e); err != nil {
			t.Fatalf("pass %d: %v", i, err)
		}
		for _, base := range []string{filepath.Join(p.root, "dev"), p.hostDev} {
			if major, minor := charDevice(t, filepath.Join(base, "dri/renderD128")); major != testMajor || minor != 128 {
				t.Fatalf("pass %d: %s node is %d:%d, want %d:128", i, base, major, minor, testMajor)
			}
		}
	}
}

func TestNodesRefusesUnrelatedDevice(t *testing.T) {
	requireRoot(t)
	p := testProvider(t)
	e := fakeEndpoint(t, p, 128, "dri/renderD128")
	// 1:3 is /dev/null: a registered device that belongs to someone else.
	path := filepath.Join(p.hostDev, "dri/renderD128")
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := unix.Mknod(path, unix.S_IFCHR|0o600, int(unix.Mkdev(1, 3))); err != nil {
		t.Fatal(err)
	}
	if err := p.nodes(e); err == nil || !strings.Contains(err.Error(), "refusing") {
		t.Fatalf("nodes error = %v, want a refusal", err)
	}
	if major, minor := charDevice(t, path); major != 1 || minor != 3 {
		t.Fatalf("unrelated device replaced with %d:%d", major, minor)
	}
}

func TestRemoveDeviceKeepsStagedCopy(t *testing.T) {
	requireRoot(t)
	p := testProvider(t)
	card := fakeEndpoint(t, p, 0, "dri/card0")
	render := fakeEndpoint(t, p, 128, "dri/renderD128")
	for _, e := range []*endpoint{card, render} {
		if err := p.nodes(e); err != nil {
			t.Fatal(err)
		}
	}
	if err := p.RemoveDevice(0); err != nil {
		t.Fatal(err)
	}
	for _, rel := range []string{"dri/card0", "dri/renderD128"} {
		if _, err := os.Lstat(filepath.Join(p.hostDev, rel)); !os.IsNotExist(err) {
			t.Errorf("host %s survived a simulated crash", rel)
		}
		charDevice(t, filepath.Join(p.root, "dev", rel))
	}
	if err := p.RestoreDevice(0); err != nil {
		t.Fatal(err)
	}
	for _, rel := range []string{"dri/card0", "dri/renderD128"} {
		charDevice(t, filepath.Join(p.hostDev, rel))
	}
}

// Nodes a killed agent left for GPUs the profile no longer has are removed,
// whether they carry the current major, the previous one or a dead one. A
// live device of another driver and unrelated names stay.
func TestReconcileRemovesNodesOfMissingGPUs(t *testing.T) {
	requireRoot(t)
	p := testProvider(t)
	p.previous = 1 // 1:5 is /dev/zero, live, but the number was ours
	fakeEndpoint(t, p, 0, "dri/card0")
	fakeEndpoint(t, p, 128, "dri/renderD128")
	fakeEndpoint(t, p, 255, "kfd")
	for _, dir := range []string{filepath.Join(p.root, "dev"), p.hostDev} {
		for name, dev := range map[string]uint64{
			"card7":      unix.Mkdev(testMajor, 7),
			"renderD135": unix.Mkdev(1, 5),
			"renderD136": unix.Mkdev(226, 136),
			"by-path":    unix.Mkdev(testMajor, 9),
		} {
			if err := mknod(filepath.Join(dir, "dri", name), dev); err != nil {
				t.Fatal(err)
			}
		}
	}
	// 5:0 is /dev/tty.
	if err := mknod(filepath.Join(p.hostDev, "dri/card9"), unix.Mkdev(5, 0)); err != nil {
		t.Fatal(err)
	}
	if err := p.Reconcile(&profile.Profile{Devices: []profile.Device{{Index: 0, RenderMinor: 128}}}); err != nil {
		t.Fatal(err)
	}
	for dir, want := range map[string]string{
		filepath.Join(p.root, "dev"): "by-path card0 renderD128",
		p.hostDev:                    "by-path card0 card9 renderD128",
	} {
		entries, err := os.ReadDir(filepath.Join(dir, "dri"))
		if err != nil {
			t.Fatal(err)
		}
		var names []string
		for _, e := range entries {
			names = append(names, e.Name())
		}
		if got := strings.Join(names, " "); got != want {
			t.Errorf("%s/dri holds %q, want %q", dir, got, want)
		}
	}
}

// A node with the number of an earlier agent is replaced even when another
// driver has been given that number since.
func TestNodesReplacesPreviousMajor(t *testing.T) {
	requireRoot(t)
	p := testProvider(t)
	p.previous = 1
	e := fakeEndpoint(t, p, 128, "dri/renderD128")
	host := filepath.Join(p.hostDev, e.path)
	if err := mknod(host, unix.Mkdev(1, 3)); err != nil {
		t.Fatal(err)
	}
	if err := p.nodes(e); err != nil {
		t.Fatal(err)
	}
	if major, _ := charDevice(t, host); major != testMajor {
		t.Fatalf("major %d, want %d", major, testMajor)
	}
}

// A mount an earlier agent left over a node is taken off before the node
// below it is judged.
func TestNodesUncoversStaleMount(t *testing.T) {
	requireRoot(t)
	p := testProvider(t)
	e := fakeEndpoint(t, p, 128, "dri/renderD128")
	host, old := filepath.Join(p.hostDev, e.path), filepath.Join(p.root, "old")
	for path, dev := range map[string]uint64{host: unix.Mkdev(testMajor-1, 1), old: unix.Mkdev(testMajor-1, 2)} {
		if err := mknod(path, dev); err != nil {
			t.Fatal(err)
		}
	}
	if err := unix.Mount(old, host, "", unix.MS_BIND, ""); err != nil {
		t.Skipf("bind mount: %v", err)
	}
	t.Cleanup(func() { _ = unix.Unmount(host, unix.MNT_DETACH) })
	if !isMountpoint(host) {
		t.Fatal("bind mount not recognised")
	}
	if err := p.nodes(e); err != nil {
		t.Fatal(err)
	}
	if major, minor := charDevice(t, host); isMountpoint(host) || major != testMajor || minor != 128 {
		t.Fatalf("host node %d:%d, still a mount point: %t", major, minor, isMountpoint(host))
	}
}
