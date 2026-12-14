package main

import (
	"context"
	"flag"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/containerd/nri/pkg/api"
	"github.com/containerd/nri/pkg/stub"
)

const (
	pluginName  = "fake-gpu"
	pluginIndex = "10"
)

type plugin struct {
	stub stub.Stub

	overlayHostPath  string
	overlayMountPath string
	excludedNS       map[string]bool
	optOutAnnotation string
	deviceAnnotation string
}

func main() {
	overlayHost := flag.String("overlay-host", "/var/lib/fake-gpu", "host path of the staged mock overlay")
	overlayMount := flag.String("overlay-mount", "/opt/fake-gpu", "path to mount the overlay inside containers")
	excludeNS := flag.String("excluded-namespaces", "kube-system", "comma-separated namespaces to skip")
	releaseNS := flag.String("release-namespace", "amd-mock", "the release namespace (always excluded)")
	flag.Parse()

	excluded := excludedNamespaces(*excludeNS, *releaseNS)
	p := newPlugin(*overlayHost, *overlayMount, excluded)

	var err error
	p.stub, err = stub.New(p,
		stub.WithPluginName(pluginName),
		stub.WithPluginIdx(pluginIndex),
	)
	if err != nil {
		log.Fatalf("failed to create NRI stub: %v", err)
	}

	log.Printf("fake-gpu NRI plugin starting (overlay: %s → %s)", *overlayHost, *overlayMount)
	log.Printf("excluded namespaces: %v", excluded)

	ctx := context.Background()
	if err := p.stub.Run(ctx); err != nil {
		log.Fatalf("NRI plugin exited: %v", err)
	}
}

func newPlugin(overlayHost, overlayMount string, excluded map[string]bool) *plugin {
	return &plugin{
		overlayHostPath:  overlayHost,
		overlayMountPath: overlayMount,
		excludedNS:       excluded,
		optOutAnnotation: "fake-gpu.amd.com/inject",
		deviceAnnotation: "fake-gpu.amd.com/devices",
	}
}

// excludedNamespaces parses the comma-separated list and always adds the
// release namespace, so the mock never injects into its own pods.
func excludedNamespaces(list, release string) map[string]bool {
	excluded := map[string]bool{release: true}
	for _, ns := range strings.Split(list, ",") {
		if ns = strings.TrimSpace(ns); ns != "" {
			excluded[ns] = true
		}
	}
	return excluded
}

func (p *plugin) CreateContainer(_ context.Context, pod *api.PodSandbox, ctr *api.Container) (*api.ContainerAdjustment, []*api.ContainerUpdate, error) {
	ns := pod.GetNamespace()

	// Skip excluded namespaces.
	if p.excludedNS[ns] {
		return nil, nil, nil
	}

	// Skip if pod has opt-out annotation.
	if v, ok := pod.GetAnnotations()[p.optOutAnnotation]; ok && v == "false" {
		return nil, nil, nil
	}

	// Only inject if the pod has the device annotation or holds a GPU allocation.
	annotations := pod.GetAnnotations()
	hasDeviceAnnotation := annotations[p.deviceAnnotation] == "true"
	hasGPUAllocation := containerHasGPU(ctr)

	if !hasDeviceAnnotation && !hasGPUAllocation {
		return nil, nil, nil
	}

	log.Printf("injecting AMD GPU mock into %s/%s container %s", ns, pod.GetName(), ctr.GetName())

	adj := &api.ContainerAdjustment{}

	// Mount the overlay read-only.
	adj.AddMount(&api.Mount{
		Source:      p.overlayHostPath,
		Destination: p.overlayMountPath,
		Type:        "bind",
		Options:     []string{"rbind", "ro"},
	})

	// Mount KFD sysfs for GPU discovery.
	adj.AddMount(&api.Mount{
		Source:      p.overlayHostPath + "/sys/class/kfd",
		Destination: "/sys/class/kfd",
		Type:        "bind",
		Options:     []string{"rbind", "ro"},
	})

	// Mount driver module sysfs.
	adj.AddMount(&api.Mount{
		Source:      p.overlayHostPath + "/sys/module/amdgpu",
		Destination: "/sys/module/amdgpu",
		Type:        "bind",
		Options:     []string{"rbind", "ro"},
	})

	// Set environment for the mock library and ROCm.
	libraries := p.overlayMountPath + "/driver/usr/lib64"
	for _, value := range ctr.GetEnv() {
		if old, ok := strings.CutPrefix(value, "LD_LIBRARY_PATH="); ok && old != "" {
			libraries += ":" + old
		}
	}
	adj.AddEnv("LD_LIBRARY_PATH", libraries)
	adj.AddEnv("MOCK_AMDSMI_STATE_DIR", p.overlayMountPath+"/smi")
	adj.AddEnv("FAKE_GPU_STATE_DIR", p.overlayMountPath)
	adj.AddEnv("FAKE_GPU", "1")

	// Inject device nodes if the annotation requests them.
	if hasDeviceAnnotation {
		paths, err := filepath.Glob(filepath.Join(p.overlayHostPath, "dev/dri/renderD*"))
		if err != nil || len(paths) == 0 {
			return nil, nil, fmt.Errorf("mock render inventory unavailable: %s", p.overlayHostPath)
		}
		adj.AddEnv("ROCR_VISIBLE_DEVICES", "all")
		adj.AddDevice(&api.LinuxDevice{
			Path:     "/dev/kfd",
			Type:     "c",
			Major:    234,
			Minor:    0,
			FileMode: api.FileMode(os.FileMode(0o660)),
		})

		for _, path := range paths {
			minor, err := strconv.Atoi(strings.TrimPrefix(filepath.Base(path), "renderD"))
			if err != nil {
				return nil, nil, err
			}
			adj.AddDevice(&api.LinuxDevice{
				Path:     "/dev/dri/" + filepath.Base(path),
				Type:     "c",
				Major:    226,
				Minor:    int64(minor),
				FileMode: api.FileMode(os.FileMode(0o660)),
			})
		}
	}

	return adj, nil, nil
}

func containerHasGPU(ctr *api.Container) bool {
	if ctr.GetLinux() == nil {
		return false
	}
	for _, dev := range ctr.GetLinux().GetDevices() {
		if strings.Contains(dev.GetPath(), "/dev/kfd") ||
			strings.Contains(dev.GetPath(), "/dev/dri/renderD") {
			return true
		}
	}
	return false
}
