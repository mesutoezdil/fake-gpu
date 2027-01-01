package main

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/containerd/nri/pkg/api"
)

func testPlugin() *plugin {
	return newPlugin("/var/lib/fake-gpu", "/opt/fake-gpu", excludedNamespaces("kube-system", "fake-gpu"))
}

func gpuContainer() *api.Container {
	return &api.Container{Name: "app", Linux: &api.LinuxContainer{Devices: []*api.LinuxDevice{{Path: "/dev/dri/renderD128"}}}}
}

func TestExcludedNamespaces(t *testing.T) {
	got := excludedNamespaces(" kube-system, ,monitoring ,", "fake-gpu")
	want := map[string]bool{"fake-gpu": true, "kube-system": true, "monitoring": true}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("excludedNamespaces = %v, want %v", got, want)
	}
	if got := excludedNamespaces("", "fake-gpu"); !reflect.DeepEqual(got, map[string]bool{"fake-gpu": true}) {
		t.Fatalf("empty list must still exclude the release namespace, got %v", got)
	}
}

func TestCreateContainerSkips(t *testing.T) {
	p := testPlugin()
	for _, tc := range []struct {
		name string
		pod  *api.PodSandbox
		ctr  *api.Container
	}{
		{"release namespace", &api.PodSandbox{Namespace: "fake-gpu"}, gpuContainer()},
		{"excluded namespace", &api.PodSandbox{Namespace: "kube-system"}, gpuContainer()},
		{"opt-out annotation", &api.PodSandbox{Namespace: "default", Annotations: map[string]string{"fake-gpu.amd.com/inject": "false"}}, gpuContainer()},
		{"no GPU and no annotation", &api.PodSandbox{Namespace: "default"}, &api.Container{Name: "app"}},
		{"unrelated device", &api.PodSandbox{Namespace: "default"}, &api.Container{Name: "app", Linux: &api.LinuxContainer{Devices: []*api.LinuxDevice{{Path: "/dev/null"}}}}},
		{"device annotation not true", &api.PodSandbox{Namespace: "default", Annotations: map[string]string{"fake-gpu.amd.com/devices": "yes"}}, &api.Container{Name: "app"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			adj, updates, err := p.CreateContainer(context.Background(), tc.pod, tc.ctr)
			if err != nil || adj != nil || updates != nil {
				t.Fatalf("CreateContainer = %v, %v, %v; want no adjustment", adj, updates, err)
			}
		})
	}
}

// mounts maps each destination to "source mode". Nothing may be mounted below
// /sys: a node without amdgpu lacks the directories and the runtime cannot
// create them there, so the container would not start.
func mounts(t *testing.T, adj *api.ContainerAdjustment) map[string]string {
	t.Helper()
	m := map[string]string{}
	for _, mount := range adj.Mounts {
		if mount.Type != "bind" || len(mount.Options) != 2 || mount.Options[0] != "rbind" {
			t.Fatalf("mount %v is not a bind", mount)
		}
		if strings.HasPrefix(mount.Destination, "/sys/") {
			t.Errorf("mount over %s keeps the container from starting", mount.Destination)
		}
		m[mount.Destination] = mount.Source + " " + mount.Options[1]
	}
	return m
}

func env(adj *api.ContainerAdjustment) map[string]string {
	e := map[string]string{}
	for _, kv := range adj.Env {
		e[kv.Key] = kv.Value
	}
	return e
}

func TestCreateContainerInjectsOverlayForAllocatedGPU(t *testing.T) {
	// An opt-out annotation other than "false" does not opt out.
	pod := &api.PodSandbox{Namespace: "default", Name: "p", Annotations: map[string]string{"fake-gpu.amd.com/inject": "true"}}
	for _, path := range []string{"/dev/kfd", "/dev/dri/renderD129"} {
		ctr := &api.Container{Name: "app", Linux: &api.LinuxContainer{Devices: []*api.LinuxDevice{{Path: path}}}}
		adj, _, err := testPlugin().CreateContainer(context.Background(), pod, ctr)
		if err != nil || adj == nil {
			t.Fatalf("%s: CreateContainer = %v, %v; want an adjustment", path, adj, err)
		}
		wantMounts := map[string]string{"/opt/fake-gpu": "/var/lib/fake-gpu ro"}
		if got := mounts(t, adj); !reflect.DeepEqual(got, wantMounts) {
			t.Errorf("%s: mounts = %v, want %v", path, got, wantMounts)
		}
		wantEnv := map[string]string{
			"LD_LIBRARY_PATH":    "/opt/fake-gpu/driver/usr/lib64",
			"PATH":               "/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin:/opt/fake-gpu/driver/usr/bin",
			"FAKE_GPU_STATE_DIR": "/opt/fake-gpu",
			"FAKE_GPU":           "1",
		}
		if got := env(adj); !reflect.DeepEqual(got, wantEnv) {
			t.Errorf("%s: env = %v, want %v", path, got, wantEnv)
		}
		// The allocator already gave the container its devices.
		if adj.Linux != nil && len(adj.Linux.Devices) != 0 {
			t.Errorf("%s: injected devices %v into an allocated container", path, adj.Linux.Devices)
		}
	}
}

func TestCreateContainerInjectsDevicesForAnnotation(t *testing.T) {
	pod := &api.PodSandbox{Namespace: "default", Annotations: map[string]string{"fake-gpu.amd.com/devices": "true"}}
	p := testPlugin()
	p.overlayHostPath = t.TempDir()
	if err := os.MkdirAll(filepath.Join(p.overlayHostPath, "dev/dri"), 0o755); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 16; i++ {
		if err := os.WriteFile(filepath.Join(p.overlayHostPath, fmt.Sprintf("dev/dri/renderD%d", 133+i)), nil, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	adj, _, err := p.CreateContainer(context.Background(), pod, &api.Container{Name: "app"})
	if err != nil || adj == nil || adj.Linux == nil {
		t.Fatalf("CreateContainer = %v, %v; want devices", adj, err)
	}
	devices := adj.Linux.Devices
	if len(devices) != 17 {
		t.Fatalf("got %d devices, want /dev/kfd and 16 render nodes", len(devices))
	}
	if d := devices[0]; d.Path != "/dev/kfd" || d.Type != "c" || d.Major != 234 || d.Minor != 0 || d.FileMode.GetValue() != 0o660 {
		t.Errorf("kfd device = %v", d)
	}
	for i, d := range devices[1:] {
		want := fmt.Sprintf("/dev/dri/renderD%d", 133+i)
		if d.Path != want || d.Type != "c" || d.Major != 226 || d.Minor != int64(133+i) || d.FileMode.GetValue() != 0o660 {
			t.Errorf("device %d = %v, want %s", i, d, want)
		}
	}
	if got := mounts(t, adj); !reflect.DeepEqual(got, map[string]string{"/opt/fake-gpu": p.overlayHostPath + " ro"}) {
		t.Errorf("annotated container has mounts %v", got)
	}
	// ROCr reads any value that is not a list of indexes as "no GPU".
	if v, set := env(adj)["ROCR_VISIBLE_DEVICES"]; set {
		t.Errorf("ROCR_VISIBLE_DEVICES = %q hides the GPUs", v)
	}
}

// HIP clients write their usage below hip/; the rest stays read-only.
func TestOnlyHIPDirectoryIsWritable(t *testing.T) {
	p := testPlugin()
	p.overlayHostPath = t.TempDir()
	if err := os.Mkdir(filepath.Join(p.overlayHostPath, "hip"), 0o755); err != nil {
		t.Fatal(err)
	}
	adj, _, err := p.CreateContainer(context.Background(), &api.PodSandbox{Namespace: "default"}, gpuContainer())
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{
		"/opt/fake-gpu":     p.overlayHostPath + " ro",
		"/opt/fake-gpu/hip": p.overlayHostPath + "/hip rw",
	}
	if got := mounts(t, adj); !reflect.DeepEqual(got, want) {
		t.Errorf("mounts = %v, want %v", got, want)
	}
	// The overlay covers its own hip directory unless it is mounted first.
	if adj.Mounts[0].Destination != "/opt/fake-gpu" {
		t.Errorf("mount order %v", adj.Mounts)
	}
}

func TestContainerHasGPU(t *testing.T) {
	for _, tc := range []struct {
		ctr  *api.Container
		want bool
	}{
		{&api.Container{}, false},
		{&api.Container{Linux: &api.LinuxContainer{}}, false},
		{&api.Container{Linux: &api.LinuxContainer{Devices: []*api.LinuxDevice{{Path: "/dev/dri/card0"}}}}, false},
		{&api.Container{Linux: &api.LinuxContainer{Devices: []*api.LinuxDevice{{Path: "/dev/kfd"}}}}, true},
		{&api.Container{Linux: &api.LinuxContainer{Devices: []*api.LinuxDevice{{Path: "/dev/null"}, {Path: "/dev/dri/renderD130"}}}}, true},
		{&api.Container{Linux: &api.LinuxContainer{
			Devices:   []*api.LinuxDevice{{Path: "/dev/kfd"}, {Path: "/dev/dri/renderD128"}},
			Resources: &api.LinuxResources{Devices: []*api.LinuxDeviceCgroup{{Allow: true, Access: "rwm"}}},
		}}, false},
		{&api.Container{Linux: &api.LinuxContainer{
			Devices:   []*api.LinuxDevice{{Path: "/dev/kfd"}},
			Resources: &api.LinuxResources{Devices: []*api.LinuxDeviceCgroup{{Access: "rwm"}, {Allow: true, Type: "c", Major: api.Int64(234), Access: "rw"}}},
		}}, true},
		{&api.Container{Linux: &api.LinuxContainer{Devices: []*api.LinuxDevice{{Path: "/dev/dri/renderDjunk"}, {Path: "/dev/kfd-backup"}}}}, false},
	} {
		if got := containerHasGPU(tc.ctr); got != tc.want {
			t.Errorf("containerHasGPU(%v) = %v, want %v", tc.ctr.GetLinux().GetDevices(), got, tc.want)
		}
	}
}

func TestAllocatedEnvironmentIsPreserved(t *testing.T) {
	ctr := gpuContainer()
	ctr.Env = []string{"LD_LIBRARY_PATH=/custom/lib", "PATH=/image/bin:/usr/bin", "ROCR_VISIBLE_DEVICES=3"}
	adj, _, err := testPlugin().CreateContainer(context.Background(), &api.PodSandbox{Namespace: "default"}, ctr)
	if err != nil {
		t.Fatal(err)
	}
	values := env(adj)
	if values["LD_LIBRARY_PATH"] != "/opt/fake-gpu/driver/usr/lib64:/custom/lib" {
		t.Fatal(values)
	}
	if values["PATH"] != "/image/bin:/usr/bin:/opt/fake-gpu/driver/usr/bin" {
		t.Fatal(values)
	}
	if _, overwritten := values["ROCR_VISIBLE_DEVICES"]; overwritten {
		t.Fatal("allocator visibility was overwritten")
	}
}
