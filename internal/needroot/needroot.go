// Package needroot gives tests that create device nodes one way to skip
// loudly, or to fail when the run is meant to have root.
package needroot

import (
	"os"
	"testing"
)

// Require skips the test unless it runs as root. With FAKE_GPU_REQUIRE_ROOT=1,
// as CI sets it for the runs under sudo, it fails instead, so a missing root
// cannot pass as a skip.
func Require(t *testing.T) {
	t.Helper()
	if os.Getuid() == 0 {
		return
	}
	const why = "NOT RUN, needs root for mknod: sudo \"$(command -v go)\" test ./cmd/node-agent ./cmd/nri-plugin ./pkg/mockdriver ./pkg/sysfs"
	if os.Getenv("FAKE_GPU_REQUIRE_ROOT") == "1" {
		t.Fatal(why + " (FAKE_GPU_REQUIRE_ROOT=1)")
	}
	t.Skip(why)
}
