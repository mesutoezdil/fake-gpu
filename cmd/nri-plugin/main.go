// nri-plugin gives containers the mock driver files while the runtime creates
// them. A container that was allocated a GPU gets the state directory and the
// environment pointing at it. A pod that asks through an annotation gets every
// GPU device as well, without an allocation.
//
// The mock sysfs is only below the overlay. /sys/class/kfd cannot be offered:
// a node without amdgpu has no such directory, and sysfs refuses to create
// the mount point.
package main

import (
	"context"
	"flag"
	"log"
	"os"
	"os/signal"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"

	"github.com/containerd/nri/pkg/api"
	"github.com/containerd/nri/pkg/stub"
	"golang.org/x/sys/unix"
)

const (
	injectAnnotation  = "fake-gpu.amd.com/inject"  // "false" leaves the pod alone
	devicesAnnotation = "fake-gpu.amd.com/devices" // "true" adds all devices
)

type plugin struct {
	overlayHostPath  string
	overlayMountPath string
	excluded         map[string]bool
}

func newPlugin(hostPath, mountPath string, excluded map[string]bool) *plugin {
	return &plugin{overlayHostPath: hostPath, overlayMountPath: mountPath, excluded: excluded}
}

func main() {
	host := flag.String("overlay-host", "/var/lib/fake-gpu", "state directory of the node agent, on the host and in this container")
	mount := flag.String("overlay-mount", "/opt/fake-gpu", "where workload containers see the state directory")
	release := flag.String("release-namespace", "fake-gpu", "namespace of this release, never touched")
	excluded := flag.String("excluded-namespaces", "kube-system", "comma-separated namespaces to leave alone as well")
	flag.Parse()

	ctx, cancel := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer cancel()
	s, err := stub.New(newPlugin(*host, *mount, excludedNamespaces(*excluded, *release)),
		stub.WithPluginName("fake-gpu"), stub.WithPluginIdx("10"))
	if err != nil {
		log.Fatal(err)
	}
	// Run returns when the runtime goes away; the kubelet then restarts us.
	if err := s.Run(ctx); err != nil && ctx.Err() == nil {
		log.Fatal(err)
	}
}

func excludedNamespaces(list, release string) map[string]bool {
	set := map[string]bool{release: true}
	for _, name := range strings.Split(list, ",") {
		if name = strings.TrimSpace(name); name != "" {
			set[name] = true
		}
	}
	return set
}

// CreateContainer implements the NRI hook of the same name.
func (p *plugin) CreateContainer(_ context.Context, pod *api.PodSandbox, ctr *api.Container) (*api.ContainerAdjustment, []*api.ContainerUpdate, error) {
	annotated := pod.GetAnnotations()[devicesAnnotation] == "true"
	if p.excluded[pod.GetNamespace()] || pod.GetAnnotations()[injectAnnotation] == "false" ||
		!annotated && !containerHasGPU(ctr) {
		return nil, nil, nil
	}

	adj := &api.ContainerAdjustment{}
	p.addOverlay(adj, ctr)
	if annotated {
		p.addDevices(adj)
	}
	log.Printf("%s/%s %s: overlay added, devices added: %t", pod.GetNamespace(), pod.GetName(), ctr.GetName(), annotated)
	return adj, nil, nil
}

func (p *plugin) addOverlay(adj *api.ContainerAdjustment, ctr *api.Container) {
	bind := func(rel, mode string) {
		adj.AddMount(&api.Mount{
			Source:      filepath.Join(p.overlayHostPath, rel),
			Destination: filepath.Join(p.overlayMountPath, rel),
			Type:        "bind",
			Options:     []string{"rbind", mode},
		})
	}
	bind("", "ro")
	// HIP clients publish their memory use here, and only here. A missing
	// source would keep the container from starting.
	if info, err := os.Stat(filepath.Join(p.overlayHostPath, "hip")); err == nil && info.IsDir() {
		bind("hip", "rw")
	}

	libraries := filepath.Join(p.overlayMountPath, "driver/usr/lib64")
	for _, kv := range ctr.GetEnv() {
		if own, ok := strings.CutPrefix(kv, "LD_LIBRARY_PATH="); ok && own != "" {
			libraries += ":" + own
		}
	}
	adj.AddEnv("LD_LIBRARY_PATH", libraries)
	// Last, so that a tool of the image itself wins.
	path := "/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin"
	for _, kv := range ctr.GetEnv() {
		if own, ok := strings.CutPrefix(kv, "PATH="); ok && own != "" {
			path = own
		}
	}
	adj.AddEnv("PATH", path+":"+filepath.Join(p.overlayMountPath, "driver/usr/bin"))
	adj.AddEnv("FAKE_GPU_STATE_DIR", p.overlayMountPath)
	adj.AddEnv("FAKE_GPU", "1")
}

// addDevices adds /dev/kfd and every staged render node. ROCR_VISIBLE_DEVICES
// stays unset, which is how ROCr spells "all GPUs".
func (p *plugin) addDevices(adj *api.ContainerAdjustment) {
	adj.AddDevice(p.device("dev/kfd", 234, 0))
	nodes, _ := filepath.Glob(filepath.Join(p.overlayHostPath, "dev/dri/renderD*"))
	for _, node := range nodes {
		name := filepath.Base(node)
		minor, err := strconv.ParseInt(strings.TrimPrefix(name, "renderD"), 10, 64)
		if err != nil {
			continue
		}
		adj.AddDevice(p.device("dev/dri/"+name, 226, minor))
	}
}

// device describes a staged node. The CUSE backend has a dynamic major, so a
// real node's own numbers win; the given ones are for a plain placeholder.
func (p *plugin) device(rel string, major, minor int64) *api.LinuxDevice {
	var st unix.Stat_t
	if err := unix.Lstat(filepath.Join(p.overlayHostPath, rel), &st); err == nil && st.Mode&unix.S_IFMT == unix.S_IFCHR {
		major, minor = int64(unix.Major(uint64(st.Rdev))), int64(unix.Minor(uint64(st.Rdev)))
	}
	return &api.LinuxDevice{Path: "/" + rel, Type: "c", Major: major, Minor: minor, FileMode: api.FileMode(os.FileMode(0o660))}
}

// containerHasGPU tells an allocated GPU from a privileged container, whose
// spec lists every host device and allows them all.
func containerHasGPU(ctr *api.Container) bool {
	if allowsAllDevices(ctr) {
		return false
	}
	return slices.ContainsFunc(ctr.GetLinux().GetDevices(), func(d *api.LinuxDevice) bool {
		return d.GetPath() == "/dev/kfd" || isRenderNode(d.GetPath())
	})
}

func allowsAllDevices(ctr *api.Container) bool {
	return slices.ContainsFunc(ctr.GetLinux().GetResources().GetDevices(), func(r *api.LinuxDeviceCgroup) bool {
		return r.GetAllow() && (r.GetType() == "" || r.GetType() == "a") && r.GetMajor() == nil && r.GetMinor() == nil
	})
}

func isRenderNode(path string) bool {
	n, ok := strings.CutPrefix(path, "/dev/dri/renderD")
	if !ok || n == "" {
		return false
	}
	_, err := strconv.ParseUint(n, 10, 32)
	return err == nil && n[0] != '+'
}
