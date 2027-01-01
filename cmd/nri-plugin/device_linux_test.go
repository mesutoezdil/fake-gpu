package main

import (
	"path/filepath"
	"testing"

	"github.com/mesutoezdil/fake-gpu/internal/needroot"
	"golang.org/x/sys/unix"
)

// The CUSE backend registers a dynamic major, so an injected device has to
// carry the numbers of the staged node.
func TestDeviceTakesNumbersOfStagedNode(t *testing.T) {
	needroot.Require(t)
	p := testPlugin()
	p.overlayHostPath = t.TempDir()
	if err := unix.Mknod(filepath.Join(p.overlayHostPath, "renderD130"), unix.S_IFCHR|0o600, int(unix.Mkdev(511, 130))); err != nil {
		t.Fatal(err)
	}
	if d := p.device("renderD130", 226, 1); d.Major != 511 || d.Minor != 130 {
		t.Fatalf("device %d:%d, want 511:130", d.Major, d.Minor)
	}
}
