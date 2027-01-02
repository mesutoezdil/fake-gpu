// node-agent renders a node's mock AMD GPUs, serves their API and console,
// and keeps their telemetry moving until it is told to stop.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io/fs"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/mesutoezdil/fake-gpu/pkg/cdi"
	"github.com/mesutoezdil/fake-gpu/pkg/console"
	"github.com/mesutoezdil/fake-gpu/pkg/fleet"
	"github.com/mesutoezdil/fake-gpu/pkg/mockdriver"
	"github.com/mesutoezdil/fake-gpu/pkg/profile"
	"github.com/mesutoezdil/fake-gpu/pkg/smistate"
	"github.com/mesutoezdil/fake-gpu/pkg/sysfs"
	"golang.org/x/sys/unix"
)

type config struct {
	profile, profiles, root, api, partition, backend, kernelLog, cuseDev string
	keepRealNodes                                                        bool
	leaseTTL                                                             time.Duration
}

func main() {
	var c config
	flag.StringVar(&c.profile, "config", "/etc/fake-gpu/config.yaml", "path to GPU profile config")
	flag.StringVar(&c.profiles, "profiles", "/etc/fake-gpu/profiles", "directory containing all GPU profile YAML files")
	flag.StringVar(&c.root, "root", "/var/lib/fake-gpu", "root directory for staged surfaces")
	flag.StringVar(&c.api, "api", ":8080", "address for the status/control API and dashboard")
	flag.StringVar(&c.partition, "partition", "SPX", "fixed startup compute partition: SPX or MI300X DPX/NPS2")
	flag.StringVar(&c.backend, "device-backend", "nodes", "device backend: nodes or cuse (requires optional driver image)")
	flag.StringVar(&c.kernelLog, "kernel-log", "", "append a line per fault transition to this file; /dev/kmsg writes to the real kernel log")
	flag.StringVar(&c.cuseDev, "cuse-host-dev", "/dev", "host device directory for the CUSE backend")
	flag.BoolVar(&c.keepRealNodes, "keep-real-nodes", false, "keep the nodes of real devices and go on, so that pods asking for a mock card get the real device's nodes")
	flag.DurationVar(&c.leaseTTL, "lease-ttl", console.DefaultLeaseTTL, "how long a workload lease lives without a renewal from fakegpuctl exec")
	flag.Parse()
	if err := run(c); err != nil {
		log.Fatal(err)
	}
}

func run(c config) error {
	if c.leaseTTL < 0 {
		return fmt.Errorf("lease-ttl must be positive")
	}
	if c.leaseTTL == 0 {
		c.leaseTTL = console.DefaultLeaseTTL
	}
	if c.backend != "nodes" && c.backend != "cuse" {
		return fmt.Errorf("device-backend must be nodes or cuse")
	}
	keepRealNodes = c.keepRealNodes
	// From here on a stop signal has to reach the deferred cleanup.
	stop := make(chan os.Signal, 1)
	signal.Notify(stop, syscall.SIGTERM, syscall.SIGINT)
	defer signal.Stop(stop)
	log.Printf("fake-gpu node agent starting: config %s, root %s", c.profile, c.root)
	boot, err := profile.Load(c.profile)
	if err != nil {
		return fmt.Errorf("reading config: %w", err)
	}
	p, err := profile.Partition(boot, c.partition)
	if err != nil {
		return fmt.Errorf("partition configuration: %w", err)
	}
	if p.WSL() && c.backend == "cuse" {
		return fmt.Errorf("a wsl profile needs device-backend nodes: the CUSE backend has no /dev/dxg")
	}
	log.Printf("profile: %s (%d GPUs, %s)", p.Card.Name, len(p.Devices), p.Card.Architecture)
	listener, err := net.Listen("tcp", c.api)
	if err != nil {
		return fmt.Errorf("API listener: %w", err)
	}
	defer listener.Close()
	warnExposed(listener.Addr())

	tree := sysfs.New(p, c.root)
	tree.SetKernelLog(c.kernelLog)
	var provider *mockdriver.Provider
	if c.backend == "cuse" {
		if provider, err = mockdriver.New(c.root, c.cuseDev, "mock-device"); err != nil {
			return err
		}
		defer provider.Close()
		tree.SetBackend(provider)
	}
	previous := stagedNodes(c.root)
	if err := tree.Render(); err != nil {
		return fmt.Errorf("rendering surfaces: %w", err)
	}
	if err := stage(c.root, provider != nil); err != nil {
		return err
	}
	log.Printf("surfaces staged at %s: sys/class/kfd, sys/module/amdgpu, sys/bus/pci, dev, smi", c.root)
	makeNodes := os.Getuid() == 0 && provider == nil
	if makeNodes {
		tree.SetHostDev("/dev")
		if err := deviceNodes(p, previous, c.root); err != nil {
			return err
		}
	}
	writeCDI(p, c.root)

	f := gpus(p, c)
	sim := fleet.NewSimulator(f)
	sim.OnTick = func(g *fleet.GPU) {
		if g.Virtual() { // a partition the tree does not render, which the tools show
			if err := smistate.Write(filepath.Join(c.root, "smi"), g); err != nil {
				log.Printf("warning: GPU state sync: %v", err)
			}
			return
		}
		if err := tree.Apply(g); err != nil {
			log.Printf("warning: GPU state sync: %v", err)
		}
	}
	// HIP clients publish their allocations here, as any user.
	hip := filepath.Join(c.root, "hip")
	if err := shareDir(hip); err != nil {
		log.Printf("warning: HIP clients cannot report their memory: %v", err)
	}
	sim.TrackHIP(c.root)
	sim.Start(time.Second)
	defer sim.Stop()

	handler := console.New(f, tree)
	handler.LeaseTTL = c.leaseTTL
	go func() {
		for range time.Tick(time.Second) {
			handler.Expire()
		}
	}()
	var switching sync.Mutex
	current := p
	handler.OnProfile = func(p *profile.Profile) error {
		switching.Lock()
		defer switching.Unlock()
		if makeNodes {
			if err := deviceNodes(p, nodeNames(current), c.root); err != nil {
				return err
			}
		}
		current = p
		writeCDI(p, c.root)
		return cdi.Generate(p, c.root).Write(filepath.Join(c.root, "cdi/amd.json"))
	}
	server := &http.Server{Handler: handler, ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 30 * time.Second, WriteTimeout: 30 * time.Second, IdleTimeout: 60 * time.Second}
	defer func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		server.Shutdown(ctx)
	}()
	failed := make(chan error, 1)
	go func() { failed <- server.Serve(listener) }()
	log.Printf("dashboard listening on %s", listener.Addr())
	return wait(stop, provider, failed)
}

// warnExposed says loudly that the API, which has no authentication and
// changes GPU state, can be reached from other hosts. The chart binds every
// interface on purpose: Prometheus and the console come through the pod network.
func warnExposed(addr net.Addr) {
	if tcp, ok := addr.(*net.TCPAddr); ok && !tcp.IP.IsLoopback() {
		log.Printf("WARNING: the API on %s has no authentication and is open to every host that can reach this port; "+
			"bind it to 127.0.0.1 with -api, or restrict the port with a NetworkPolicy or a firewall", addr)
	}
}

// gpus boots the fleet. Helm mounts the selected profile as config.yaml, so
// the catalog entry with the same model names it; otherwise the file does.
func gpus(p *profile.Profile, c config) *fleet.Fleet {
	slug := profileSlug(c.profile)
	catalog, err := profile.LoadDir(c.profiles)
	if err != nil {
		log.Printf("warning: loading profile catalog from %s: %v", c.profiles, err)
		return fleet.New(p, slug)
	}
	if filepath.Base(c.profile) == "config.yaml" {
		slug = "config"
		for _, s := range catalog.Slugs {
			if catalog.Profiles[s].Card.Name == p.Card.Name {
				slug = s
				break
			}
		}
	}
	if _, listed := catalog.Profiles[slug]; !listed {
		// A profile of the user's own. Listed, it can be switched back to.
		catalog.Slugs = append(catalog.Slugs, slug)
		catalog.Profiles[slug] = p
	}
	f := fleet.New(p, slug)
	f.AddCatalog(catalog)
	log.Printf("loaded %d profiles from %s", len(catalog.Slugs), c.profiles)
	return f
}

// profileSlug is the profile's file name without extension, "mi300x" for
// ".../mi300x.yaml". config.yaml counts as mi300x when there is no
// catalog to name it.
func profileSlug(path string) string {
	slug := strings.TrimSuffix(filepath.Base(path), filepath.Ext(path))
	if slug == "config" {
		return "mi300x"
	}
	return slug
}

// stage copies the mock libraries to the root, where workload containers
// mount them from. The CUSE backend also needs its libdrm.
func stage(root string, cuse bool) error {
	lib := filepath.Join(root, "driver/usr/lib64")
	if err := copyFile("/usr/lib64/libamd_smi.so", filepath.Join(lib, "libamd_smi.so")); err != nil {
		log.Printf("warning: mock AMD SMI library not staged: %v", err)
	} else {
		os.Symlink("libamd_smi.so", filepath.Join(lib, "libamd_smi.so.27"))
	}
	// amd-smi is static, so it runs in any image; rocm-smi is the same program
	// under its other name.
	bin := filepath.Join(root, "driver/usr/bin")
	if err := copyFile("/usr/local/bin/amd-smi", filepath.Join(bin, "amd-smi")); err != nil {
		log.Printf("warning: amd-smi not staged: %v", err)
	} else {
		os.Symlink("amd-smi", filepath.Join(bin, "rocm-smi"))
	}
	// The HIP shim is optional: images without it run fine.
	for src, dst := range map[string]string{
		"/usr/lib64/libfakehip.so": filepath.Join(lib, "libfakehip.so"),
		"/usr/include/fakehip.h":   filepath.Join(root, "driver/usr/include/fakehip.h"),
	} {
		if err := copyFile(src, dst); err != nil && !errors.Is(err, fs.ErrNotExist) {
			log.Printf("warning: HIP shim not staged: %v", err)
		}
	}
	if cuse {
		return copyFile("/opt/fake-gpu/lib/libdrm_amdgpu.so.1", filepath.Join(lib, "libdrm_amdgpu.so.1"))
	}
	return nil
}

// copyFile replaces dst by a rename: a process that has the old library
// mapped keeps its inode, where truncating it in place means SIGBUS.
func copyFile(src, dst string) error {
	data, err := os.ReadFile(src)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(dst), ".tmp-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Chmod(0o755); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), dst)
}

// writeCDI puts the CDI spec in the root and where container runtimes look:
// /etc/cdi for amd-container-runtime, /var/run/cdi as the fallback.
func writeCDI(p *profile.Profile, root string) {
	spec := cdi.Generate(p, root)
	for _, path := range []string{filepath.Join(root, "cdi/amd.json"), "/etc/cdi/amd.json", "/var/run/cdi/amd.json"} {
		if err := spec.Write(path); err != nil {
			log.Printf("warning: CDI spec %s: %v", path, err)
		} else {
			log.Printf("CDI spec %s (%d devices)", path, len(spec.Devices))
		}
	}
}

// shareDir makes a directory every user can add files to, each deleting only
// their own.
func shareDir(path string) error {
	if err := os.MkdirAll(path, 0o755); err != nil {
		return err
	}
	return os.Chmod(path, 0o777|os.ModeSticky)
}

// wait blocks until a stop signal or a backend failure. The staged tree is
// left in place: exporters and allocators have its directories mounted, and
// the next agent reconciles it.
func wait(stop <-chan os.Signal, provider *mockdriver.Provider, apiFailed <-chan error) error {
	var failed <-chan error
	if provider != nil {
		failed = provider.Errors
	}
	select {
	case s := <-stop:
		log.Printf("received %v; keeping staged surfaces for mounted consumers", s)
		return nil
	case err := <-failed:
		return fmt.Errorf("device backend failure: %w", err)
	case err := <-apiFailed:
		return fmt.Errorf("API server failure: %w", err)
	}
}

var gpuNode = regexp.MustCompile(`^(card|renderD)\d+$`)

// stagedNodes lists the card and render nodes an earlier agent left in root.
func stagedNodes(root string) []string {
	var names []string
	entries, _ := os.ReadDir(filepath.Join(root, "dev/dri"))
	for _, e := range entries {
		if gpuNode.MatchString(e.Name()) {
			names = append(names, e.Name())
		}
	}
	return names
}

func nodeNames(p *profile.Profile) []string {
	var names []string
	if p.WSL() {
		return names
	}
	for _, d := range p.Devices {
		names = append(names, fmt.Sprintf("card%d", d.Index), fmt.Sprintf("renderD%d", d.RenderMinor))
	}
	return names
}

// deviceNodes gives p its nodes and drops those of old it does not have. kubelet mounts
// /dev/kfd and the render nodes the device plugin names, so they must exist
// on the host as well as in the root.
func deviceNodes(p *profile.Profile, old []string, root string) error {
	for _, dir := range []string{root, "/"} {
		err := switchDeviceNodes(p, old, dir)
		if errors.Is(err, errRealDevice) {
			return err
		}
		if err != nil {
			log.Printf("warning: device nodes in %s: %v", filepath.Join(dir, "dev"), err)
		}
	}
	return nil
}

func switchDeviceNodes(p *profile.Profile, old []string, root string) error {
	keep := map[string]bool{}
	for _, name := range nodeNames(p) {
		keep[name] = true
	}
	for _, name := range old {
		if path := filepath.Join(root, "dev/dri", name); !keep[name] && !realNode(path) {
			os.Remove(path)
		}
	}
	// What the other kind of node leaves behind.
	other := "dev/kfd"
	if !p.WSL() {
		other = cdi.DXGNode
	}
	if path := filepath.Join(root, other); !realNode(path) {
		os.Remove(path)
	}
	if err := dxcoreFiles(p, root); err != nil {
		log.Printf("warning: DXCore placeholders in %s: %v", filepath.Join(root, cdi.DXCoreDir), err)
	}
	return createDeviceNodes(p, root)
}

// dxcoreFiles gives a WSL profile the DXCore placeholders under root and takes
// them away from any other. HAMi's device plugin mounts them into a pod from
// /usr/lib/wsl/lib on the node, and a runtime makes a directory of a bind
// source that is missing. A file that has content is a real library and stays,
// and so does a directory that has content; an empty directory a runtime left
// is replaced.
func dxcoreFiles(p *profile.Profile, root string) error {
	var errs []error
	for _, lib := range cdi.DXCoreLibs {
		path := filepath.Join(root, cdi.DXCoreDir, lib)
		if p.WSL() {
			errs = append(errs, placeDXCore(path))
		} else {
			errs = append(errs, removeDXCore(path))
		}
	}
	return errors.Join(errs...)
}

func placeDXCore(path string) error {
	info, err := os.Lstat(path)
	switch {
	case err == nil && info.IsDir():
		if err := os.Remove(path); err != nil { // fails unless empty
			return fmt.Errorf("%s is a directory with content, left alone: %w", path, err)
		}
	case err == nil:
		return nil
	case !os.IsNotExist(err):
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if err != nil {
		return err
	}
	return f.Close()
}

// removeDXCore removes what placeDXCore makes: an empty regular file, or the
// empty directory a runtime made in its place.
func removeDXCore(path string) error {
	info, err := os.Lstat(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	if (info.Mode().IsRegular() && info.Size() == 0) || info.IsDir() {
		if err := os.Remove(path); err != nil && !errors.Is(err, unix.ENOTEMPTY) {
			return err
		}
	}
	return nil
}

// The character device of /dev/dxg. dxgkrnl registers it as a misc device
// with a dynamic minor, so 10:127 is a placeholder: opening it without the
// driver fails, and the real number is not reproduced.
const dxgMajor, dxgMinor = 10, 127

// createDeviceNodes makes /dev/kfd and the card and render nodes under
// root/dev.
func createDeviceNodes(p *profile.Profile, root string) error {
	dev := filepath.Join(root, "dev")
	if err := os.MkdirAll(filepath.Join(dev, "dri"), 0o755); err != nil {
		return err
	}
	if p.WSL() {
		return mknod(filepath.Join(dev, "dxg"), dxgMajor, dxgMinor)
	}
	if err := mknod(filepath.Join(dev, "kfd"), 234, 0); err != nil {
		return err
	}
	for _, d := range p.Devices {
		if err := mknod(filepath.Join(dev, fmt.Sprintf("dri/renderD%d", d.RenderMinor)), 226, uint32(d.RenderMinor)); err != nil {
			return err
		}
		if err := mknod(filepath.Join(dev, fmt.Sprintf("dri/card%d", d.Index)), 226, uint32(d.Index)); err != nil {
			if errors.Is(err, errRealDevice) {
				return err
			}
			log.Printf("warning: %v", err)
		}
	}
	return nil
}

// realNode reports whether path is a node on the host that belongs to a real
// device. Nodes staged under another root are always the agent's own.
var realNode = func(path string) bool {
	return strings.HasPrefix(path, "/dev/") && hasDriver(path)
}

// hasDriver reports whether path is the node of a device the kernel registered
// under that name, such as a card of this machine. In a container that may not
// open the device, as in Docker mode, the node reaches nothing and is not real.
func hasDriver(path string) bool {
	var st unix.Stat_t
	if err := unix.Lstat(path, &st); err != nil || st.Mode&unix.S_IFMT != unix.S_IFCHR {
		return false
	}
	dev := uint64(st.Rdev)
	device, err := filepath.EvalSymlinks(fmt.Sprintf("/sys/dev/char/%d:%d", unix.Major(dev), unix.Minor(dev)))
	if err != nil || filepath.Base(device) != filepath.Base(path) {
		return false
	}
	f, err := os.OpenFile(path, os.O_RDONLY|unix.O_NONBLOCK, 0)
	if err == nil {
		f.Close()
	}
	return !errors.Is(err, unix.EPERM)
}

// errRealDevice means a node the mock needs already belongs to a device of the
// machine. Offering the mock card under its numbers would hand a pod the real
// device, so the agent stops instead.
var errRealDevice = errors.New("belongs to a real device")

// keepRealNodes is the --keep-real-nodes flag.
var keepRealNodes bool

// mknod puts a character device at path. It refuses the node of a real device,
// whatever its vendor, unless --keep-real-nodes is set.
func mknod(path string, major, minor uint32) error {
	refused := fmt.Errorf("%s %w: keep the chart off nodes with a GPU, use a profile whose card and render numbers are free, or set keepRealNodes=true (--keep-real-nodes) to keep the real node and go on", path, errRealDevice)
	if realNode(path) {
		if keepRealNodes {
			log.Printf("warning: keeping %s: it belongs to a real device", path)
			return nil
		}
		return refused
	}
	os.Remove(path)
	if err := syscall.Mknod(path, syscall.S_IFCHR|0o660, int(makedev(major, minor))); err != nil {
		return fmt.Errorf("mknod %s: %w", path, err)
	}
	// The card's node was missing, but its number still reaches the card.
	if !keepRealNodes && realNode(path) {
		os.Remove(path)
		return refused
	}
	return os.Chmod(path, 0o660) // whatever the umask
}

// makedev is the Linux dev_t encoding, which keeps minors above 255 apart.
func makedev(major, minor uint32) uint64 {
	ma, mi := uint64(major), uint64(minor)
	return (ma&0xfff)<<8 | (ma&^0xfff)<<32 | mi&0xff | (mi&^0xff)<<12
}
