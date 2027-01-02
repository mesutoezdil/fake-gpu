// Package cdi writes the Container Device Interface spec for the mock GPUs:
// like AMD's amd-ctk (ROCm/container-toolkit), an "all" device plus one per
// GPU index, each with /dev/kfd and its render node. The single ones also set
// ROCR_VISIBLE_DEVICES. "all" does not: ROCr knows no such value and would
// hide every GPU, while an unset variable shows them all.
package cdi

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strconv"

	"github.com/mesutoezdil/fake-gpu/pkg/profile"
)

type Spec struct {
	Version string   `json:"cdiVersion"`
	Kind    string   `json:"kind"`
	Devices []Device `json:"devices"`
}

type Device struct {
	Name  string `json:"name"`
	Edits Edits  `json:"containerEdits"`
}

type Edits struct {
	Nodes  []Node   `json:"deviceNodes,omitempty"`
	Mounts []Mount  `json:"mounts,omitempty"`
	Env    []string `json:"env,omitempty"`
}

type Mount struct {
	HostPath      string   `json:"hostPath"`
	ContainerPath string   `json:"containerPath"`
	Options       []string `json:"options,omitempty"`
}

type Node struct {
	Path        string `json:"path"`
	HostPath    string `json:"hostPath"`
	Permissions string `json:"permissions,omitempty"`
}

// DXGNode is the device a WSL 2 or Hyper-V guest sees the card through.
const DXGNode = "dev/dxg"

// DXCoreDir holds the libraries dxgkrnl's user side puts under /usr/lib/wsl/lib.
const DXCoreDir = "usr/lib/wsl/lib"

// DXCoreLibs are the files the guest shows there. Here they are empty
// placeholders: they tell a discovery step that DXCore is present and nothing
// can load them.
var DXCoreLibs = []string{"libdxcore.so", "libd3d12.so", "libd3d12core.so"}

// Generate builds the spec for p with device nodes staged under root.
func Generate(p *profile.Profile, root string) *Spec {
	if root == "" {
		root = "/"
	}
	node := func(rel string) Node {
		return Node{Path: "/" + rel, HostPath: filepath.Join(root, rel), Permissions: "rw"}
	}
	if p.WSL() {
		return generateWSL(root, node)
	}
	render := func(d profile.Device) Node { return node(fmt.Sprintf("dev/dri/renderD%d", d.RenderMinor)) }
	kfd := node("dev/kfd")

	all := Device{Name: "all", Edits: Edits{Nodes: []Node{kfd}}}
	for _, d := range p.Devices {
		all.Edits.Nodes = append(all.Edits.Nodes, render(d))
	}
	spec := &Spec{Version: "0.7.0", Kind: "amd.com/gpu", Devices: []Device{all}}
	for _, d := range p.Devices {
		spec.Devices = append(spec.Devices, Device{
			Name:  strconv.Itoa(d.Index),
			Edits: Edits{Nodes: []Node{kfd, render(d)}, Env: []string{fmt.Sprintf("ROCR_VISIBLE_DEVICES=%d", d.Index)}},
		})
	}
	return spec
}

// generateWSL is the spec of a guest: /dev/dxg and the DXCore libraries, with
// no KFD, render node or ROCR_VISIBLE_DEVICES. There is one card, and "all"
// and "0" are the same.
func generateWSL(root string, node func(string) Node) *Spec {
	edits := Edits{Nodes: []Node{node(DXGNode)}}
	for _, lib := range DXCoreLibs {
		rel := DXCoreDir + "/" + lib
		edits.Mounts = append(edits.Mounts, Mount{HostPath: filepath.Join(root, rel), ContainerPath: "/" + rel, Options: []string{"ro", "nosuid", "nodev", "bind"}})
	}
	return &Spec{Version: "0.7.0", Kind: "amd.com/gpu", Devices: []Device{{Name: "all", Edits: edits}, {Name: "0", Edits: edits}}}
}

// Write stores the spec as indented JSON.
func (s *Spec) Write(path string) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	data, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		return fmt.Errorf("marshaling CDI spec: %w", err)
	}
	f, err := os.CreateTemp(filepath.Dir(path), ".cdi-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	if _, err = f.Write(data); err == nil {
		err = f.Chmod(0o644)
	}
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	return os.Rename(f.Name(), path)
}
