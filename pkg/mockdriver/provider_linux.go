// Package mockdriver backs /dev/kfd and the DRM nodes with character devices
// that can really be opened. Each one is a CUSE device served by its own
// helper process (native/device.c), all under one major the kernel hands out.
//
// A device appears in two places: staged under root/dev, where allocators and
// CDI find it, and in the host's /dev. Everything needed to clean up after a
// killed agent is read back from the kernel and from root/device-major, which
// native/drm.c also reads to recognise our devices.
package mockdriver

import (
	"crypto/rand"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/mesutoezdil/fake-gpu/pkg/profile"
	"golang.org/x/sys/unix"
)

const (
	drmMajor    = 226
	firstRender = 128 // DRM's first render minor
	maxGPUs     = 64  // DRM card minors end at 63
	kfdMinor    = 255 // clear of both DRM ranges
)

// placeholderKFD is what the default backend creates as /dev/kfd. It has no
// driver, but the number may belong to an unrelated one.
var placeholderKFD = unix.Mkdev(234, 0)

var gpuNode = regexp.MustCompile(`^(card|renderD)\d+$`)

// endpoint is one CUSE device and the helper process serving it.
type endpoint struct {
	minor    uint32
	path     string // below /dev
	cmd      *exec.Cmd
	done     chan struct{} // closed when the helper has exited
	stopping atomic.Bool
	// alive is the write end of a pipe the helper reads: when the agent dies,
	// even by SIGKILL, the kernel closes it and the helper exits.
	alive *os.File
}

// stopTimeout bounds the wait for a killed helper. A process stuck in the
// kernel cannot be reaped; the agent must not hang behind it.
var stopTimeout = 10 * time.Second

// stop ends the helper. The kernel unregisters the device with it.
func (e *endpoint) stop() {
	e.stopping.Store(true)
	_ = e.cmd.Process.Kill()
	select {
	case <-e.done:
	case <-time.After(stopTimeout):
		log.Printf("warning: CUSE helper for %s (pid %d) did not exit after SIGKILL", e.path, e.cmd.Process.Pid)
	}
	if e.alive != nil {
		_ = e.alive.Close()
		e.alive = nil
	}
}

// Provider owns the devices of one node.
type Provider struct {
	root, hostDev string
	helper        string
	prefix        string // of the CUSE device names, unique per provider

	mu        sync.Mutex
	classDir  string // where the kernel lists CUSE devices
	closed    bool
	hidden    map[uint32]bool // minors whose host node RemoveDevice took away
	major     uint32          // 0 until the first device is registered
	previous  uint32          // major of the agent before this one, 0 if it shut down cleanly
	endpoints map[uint32]*endpoint

	// Errors reports a helper that exited on its own.
	Errors chan error
}

// New checks that this node can run the backend. hostDev is where the host's
// /dev is mounted, helper the name of the mock-device program.
func New(root, hostDev, helper string) (*Provider, error) {
	if _, err := os.Stat("/sys/module/amdgpu"); err == nil {
		return nil, errors.New("this node runs the real amdgpu driver; the CUSE backend needs a node without it")
	}
	if _, err := os.Stat("/dev/cuse"); err != nil {
		return nil, fmt.Errorf("the CUSE backend needs the cuse kernel module on the host: %w", err)
	}
	program, err := exec.LookPath(helper)
	if err != nil {
		return nil, fmt.Errorf("the CUSE backend needs the driver image: %w", err)
	}
	p := &Provider{
		root:      root,
		hostDev:   hostDev,
		helper:    program,
		prefix:    "fake-gpu-" + strings.ToLower(rand.Text()[:12]),
		endpoints: map[uint32]*endpoint{},
		hidden:    map[uint32]bool{},
		classDir:  "/sys/class/cuse",
		Errors:    make(chan error, 1),
	}
	if data, err := os.ReadFile(p.majorFile()); err == nil {
		major, err := strconv.ParseUint(strings.TrimSpace(string(data)), 10, 32)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", p.majorFile(), err)
		}
		p.previous = uint32(major)
	}
	return p, nil
}

// Reconcile makes the devices match the profile: it starts what is missing,
// stops what is gone, and restores every node.
func (p *Provider) Reconcile(prof *profile.Profile) error {
	want := map[uint32]string{kfdMinor: "kfd"}
	for i, d := range prof.Devices {
		if d.Index != i || d.RenderMinor != firstRender+i || i >= maxGPUs {
			return fmt.Errorf("GPU %d with render minor %d: the CUSE backend needs contiguous GPUs, index 0 at render minor %d, and at most %d",
				d.Index, d.RenderMinor, firstRender, maxGPUs)
		}
		want[uint32(i)] = fmt.Sprintf("dri/card%d", i)
		want[uint32(firstRender+i)] = fmt.Sprintf("dri/renderD%d", firstRender+i)
	}

	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed {
		return errors.New("CUSE backend is closed")
	}
	for minor, e := range p.endpoints {
		if want[minor] == "" {
			e.stop()
			delete(p.endpoints, minor)
			delete(p.hidden, minor)
			// Now, not at the end: a later failure must not leave nodes
			// that lead to a dead device.
			if err := p.remove(e.path); err != nil {
				return err
			}
		}
	}
	for _, minor := range slices.Sorted(maps.Keys(want)) {
		if p.endpoints[minor] == nil {
			if err := p.start(minor, want[minor]); err != nil {
				return err
			}
		}
	}
	if err := p.writeMajor(); err != nil {
		return err
	}
	for _, e := range p.endpoints {
		if err := p.nodes(e); err != nil {
			return err
		}
	}
	if err := p.sweep(); err != nil {
		return err
	}
	log.Printf("CUSE backend: %d devices on major %d", len(p.endpoints), p.major)
	return nil
}

// RemoveDevice takes a crashed GPU out of the host's /dev. The staged nodes
// stay, and so does a node that covers a real one: uncovering that would hand
// workloads the wrong device.
func (p *Provider) RemoveDevice(index int) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	gpu, err := p.gpu(index)
	if err != nil {
		return err
	}
	for _, e := range gpu {
		p.hidden[e.minor] = true
		if path := filepath.Join(p.hostDev, e.path); !isMountpoint(path) {
			if _, err := p.clear(path); err != nil {
				return err
			}
		}
	}
	return nil
}

// RestoreDevice undoes RemoveDevice.
func (p *Provider) RestoreDevice(index int) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	gpu, err := p.gpu(index)
	if err != nil {
		return err
	}
	for _, e := range gpu {
		delete(p.hidden, e.minor)
		if err := p.nodes(e); err != nil {
			return err
		}
	}
	return nil
}

// Close stops every device and removes its nodes.
func (p *Provider) Close() {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.closed = true
	clean := true
	for minor, e := range p.endpoints {
		e.stop()
		delete(p.endpoints, minor)
		if err := p.remove(e.path); err != nil {
			clean = false
			log.Printf("warning: CUSE backend: %v", err)
		}
	}
	if clean {
		os.Remove(p.majorFile())
	}
}

// gpu returns the card and render endpoints of a GPU.
func (p *Provider) gpu(index int) ([]*endpoint, error) {
	if index >= 0 && index < maxGPUs {
		card, render := p.endpoints[uint32(index)], p.endpoints[uint32(firstRender+index)]
		if card != nil && render != nil {
			return []*endpoint{card, render}, nil
		}
	}
	return nil, fmt.Errorf("no CUSE endpoint for GPU %d", index)
}

// start runs a helper and waits until the kernel lists its device. The first
// one gets a major from the kernel; the others join it.
func (p *Provider) start(minor uint32, path string) error {
	name := fmt.Sprintf("%s-%d", p.prefix, minor)
	cmd := exec.Command(p.helper, name, strconv.FormatUint(uint64(p.major), 10), strconv.FormatUint(uint64(minor), 10))
	cmd.Stdout, cmd.Stderr = os.Stderr, os.Stderr
	theirs, alive, err := os.Pipe()
	if err != nil {
		return err
	}
	cmd.ExtraFiles = []*os.File{theirs}
	err = cmd.Start()
	_ = theirs.Close()
	if err != nil {
		_ = alive.Close()
		return err
	}
	e := &endpoint{minor: minor, path: path, cmd: cmd, done: make(chan struct{}), alive: alive}
	go func() {
		err := cmd.Wait()
		close(e.done)
		if !e.stopping.Load() {
			select {
			case p.Errors <- fmt.Errorf("CUSE helper for %s exited: %v", path, err):
			default: // one report is enough to end the agent
			}
		}
	}()

	deadline := time.After(10 * time.Second)
	for {
		if data, err := os.ReadFile(filepath.Join(p.classDir, name, "dev")); err == nil {
			maj, min, valid := strings.Cut(strings.TrimSpace(string(data)), ":")
			gotMajor, majorErr := strconv.ParseUint(maj, 10, 32)
			gotMinor, minorErr := strconv.ParseUint(min, 10, 32)
			if !valid || majorErr != nil || minorErr != nil || gotMajor == 0 || gotMinor != uint64(minor) ||
				p.major != 0 && gotMajor != uint64(p.major) {
				e.stop()
				return fmt.Errorf("unexpected CUSE device number %q for requested %d:%d", data, p.major, minor)
			}
			p.major = uint32(gotMajor)
			p.endpoints[minor] = e
			// Recorded at once: an agent killed before the end of Reconcile
			// must still let its successor recognise these nodes.
			return p.writeMajor()
		}
		select {
		case <-e.done:
			_ = alive.Close()
			return fmt.Errorf("CUSE helper for %s could not register the device", path)
		case <-deadline:
			e.stop()
			return fmt.Errorf("the kernel did not register the CUSE device for %s", path)
		case <-time.After(5 * time.Millisecond):
		}
	}
}

func (p *Provider) majorFile() string { return filepath.Join(p.root, "device-major") }

func (p *Provider) writeMajor() error {
	tmp := p.majorFile() + ".tmp"
	if err := os.WriteFile(tmp, []byte(fmt.Sprintf("%d\n", p.major)), 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, p.majorFile())
}

// nodes puts both nodes of an endpoint in place. On the host, a live DRM node
// (the virtual display of a VM, say) is covered with a bind mount rather than
// replaced; any other live device is left alone and is an error.
func (p *Provider) nodes(e *endpoint) error {
	dev := unix.Mkdev(p.major, e.minor)
	staged, host := filepath.Join(p.root, "dev", e.path), filepath.Join(p.hostDev, e.path)
	if current, ok := charDev(staged); !ok || current != dev {
		if err := removeFile(staged); err != nil {
			return err
		}
		if err := mknod(staged, dev); err != nil {
			return err
		}
	}
	if p.hidden[e.minor] {
		return nil
	}
	if current, ok := charDev(host); ok && current == dev {
		return nil
	}
	foreign, err := p.clear(host)
	switch {
	case err != nil:
		return err
	case foreign == 0:
		return mknod(host, dev)
	case unix.Major(foreign) != drmMajor:
		return fmt.Errorf("refusing to replace %s: device %d:%d has a driver", host, unix.Major(foreign), unix.Minor(foreign))
	}
	if err := unix.Mount(staged, host, "", unix.MS_BIND, ""); err != nil {
		return fmt.Errorf("covering %s: %w", host, err)
	}
	return nil
}

// sweep removes GPU nodes no endpoint stands behind. An agent that was killed
// leaves them, and the next profile may have fewer GPUs.
func (p *Provider) sweep() error {
	keep := map[string]bool{}
	for _, e := range p.endpoints {
		keep[e.path] = true
	}
	for _, dev := range []string{filepath.Join(p.root, "dev"), p.hostDev} {
		entries, err := os.ReadDir(filepath.Join(dev, "dri"))
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
		for _, entry := range entries {
			if path := "dri/" + entry.Name(); gpuNode.MatchString(entry.Name()) && !keep[path] {
				if err := p.remove(path); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

// remove deletes the staged node, and the host node if it is ours.
func (p *Provider) remove(path string) error {
	_, err := p.clear(filepath.Join(p.hostDev, path))
	return errors.Join(removeFile(filepath.Join(p.root, "dev", path)), err)
}

// clear frees a path in the host's /dev of whatever this backend, an earlier
// agent or the default backend left there. If a live device of another driver
// remains, clear returns its number.
func (p *Provider) clear(path string) (foreign uint64, err error) {
	for {
		var st unix.Stat_t
		if err := unix.Lstat(path, &st); err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				return 0, nil
			}
			return 0, err
		}
		switch st.Mode & unix.S_IFMT {
		case unix.S_IFCHR:
			if dev := uint64(st.Rdev); !p.disposable(dev) {
				return dev, nil
			}
		case unix.S_IFREG:
			if st.Size == 0 && !isMountpoint(path) {
				return 0, removeFile(path)
			}
		}
		if st.Mode&unix.S_IFMT != unix.S_IFCHR {
			return 0, fmt.Errorf("refusing to remove non-device path %s", path)
		}
		if !isMountpoint(path) {
			return 0, removeFile(path)
		}
		// Detached, because a workload may still hold the device open.
		if err := unix.Unmount(path, unix.MNT_DETACH); err != nil {
			return 0, fmt.Errorf("uncovering %s: %w", path, err)
		}
	}
}

// disposable reports whether a node with this number is ours or dead.
func (p *Provider) disposable(dev uint64) bool {
	major := unix.Major(dev)
	if major == p.major || major == p.previous || dev == placeholderKFD {
		return true
	}
	_, err := os.Stat(fmt.Sprintf("/sys/dev/char/%d:%d", major, unix.Minor(dev)))
	return errors.Is(err, fs.ErrNotExist)
}

func charDev(path string) (uint64, bool) {
	var st unix.Stat_t
	if err := unix.Lstat(path, &st); err != nil || st.Mode&unix.S_IFMT != unix.S_IFCHR {
		return 0, false
	}
	return uint64(st.Rdev), true
}

func mknod(path string, dev uint64) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	if err := unix.Mknod(path, unix.S_IFCHR|0o660, int(dev)); err != nil {
		return fmt.Errorf("mknod %s: %w", path, err)
	}
	return nil
}

func removeFile(path string) error {
	if err := os.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return nil
}

func isMountpoint(path string) bool {
	var st unix.Statx_t
	err := unix.Statx(unix.AT_FDCWD, path, unix.AT_SYMLINK_NOFOLLOW, 0, &st)
	if err == nil && st.Attributes_mask&unix.STATX_ATTR_MOUNT_ROOT != 0 {
		return st.Attributes&unix.STATX_ATTR_MOUNT_ROOT != 0
	}
	// Before Linux 5.8 statx does not say; read the mount table instead.
	data, err := os.ReadFile("/proc/self/mountinfo")
	if err != nil {
		return false
	}
	return mountedAt(string(data), path)
}

// mountedAt reports whether a mountinfo table has a mount at path.
func mountedAt(table, path string) bool {
	for line := range strings.SplitSeq(table, "\n") {
		fields := strings.Fields(line)
		if len(fields) > 4 && unescapeMount(fields[4]) == path {
			return true
		}
	}
	return false
}

func unescapeMount(s string) string {
	return strings.NewReplacer(`\040`, " ", `\011`, "\t", `\012`, "\n", `\134`, `\`).Replace(s)
}
