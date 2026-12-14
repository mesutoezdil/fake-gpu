package main

import (
	"errors"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestOccupiedAPIPortDoesNotStageSurfaces(t *testing.T) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	root := filepath.Join(t.TempDir(), "state")
	err = run(config{profile: "../../profiles/mi300x.yaml", partition: "SPX", backend: "nodes", root: root, api: l.Addr().String()})
	if err == nil || !strings.Contains(err.Error(), "API listener") {
		t.Fatalf("occupied API port: %v", err)
	}
	if _, err := os.Stat(root); !os.IsNotExist(err) {
		t.Fatal("failed startup staged surfaces")
	}
}

func TestAPIFailureStopsAgent(t *testing.T) {
	failure := errors.New("listener closed")
	failed := make(chan error, 1)
	failed <- failure
	if err := wait(nil, failed); !errors.Is(err, failure) {
		t.Fatalf("API failure ignored: %v", err)
	}
}

func TestProfileSlug(t *testing.T) {
	for path, want := range map[string]string{
		"/etc/fake-gpu/profiles/mi300x.yaml": "mi300x",
		"profiles/mi250x.yaml":               "mi250x",
		"/etc/fake-gpu/config.yaml":          "mi300x",
		"captured.yml":                       "captured",
		"mi210":                              "mi210",
	} {
		if got := profileSlug(path); got != want {
			t.Errorf("profileSlug(%q) = %q, want %q", path, got, want)
		}
	}
}

func TestMakedev(t *testing.T) {
	for _, tc := range []struct {
		major, minor uint32
		want         uint64
	}{
		{234, 0, 234 << 8},
		{226, 128, 226<<8 | 128},
		{226, 7, 226<<8 | 7},
	} {
		if got := makedev(tc.major, tc.minor); got != tc.want {
			t.Errorf("makedev(%d, %d) = %#x, want %#x", tc.major, tc.minor, got, tc.want)
		}
	}
}
