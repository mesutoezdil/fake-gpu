package main

import (
	"errors"
	"io"
	"log"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mesutoezdil/fake-gpu/pkg/profile"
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
	if err := wait(nil, nil, failed); !errors.Is(err, failure) {
		t.Fatalf("API failure ignored: %v", err)
	}
}

// Running consumers have the staged library mapped across an agent restart.
func TestCopyFileKeepsTheOldInode(t *testing.T) {
	src, dst := filepath.Join(t.TempDir(), "lib.so"), filepath.Join(t.TempDir(), "staged/lib.so")
	stage := func(content string) {
		t.Helper()
		if err := os.WriteFile(src, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := copyFile(src, dst); err != nil {
			t.Fatal(err)
		}
	}
	stage("old")
	mapped, err := os.Open(dst)
	if err != nil {
		t.Fatal(err)
	}
	defer mapped.Close()
	stage("newer")
	if old, err := io.ReadAll(mapped); err != nil || string(old) != "old" {
		t.Fatalf("the open library changed to %q, %v", old, err)
	}
	if now, err := os.ReadFile(dst); err != nil || string(now) != "newer" {
		t.Fatalf("staged %q, %v", now, err)
	}
	if entries, _ := os.ReadDir(filepath.Dir(dst)); len(entries) != 1 {
		t.Fatalf("temporary files left: %v", entries)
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

func TestHIPDirectoryIsSticky(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "hip")
	if err := shareDir(dir); err != nil {
		t.Fatal(err)
	}
	if info, err := os.Stat(dir); err != nil || info.Mode() != os.ModeDir|os.ModeSticky|0o777 {
		t.Fatalf("mode %v, %v", info.Mode(), err)
	}
}

// Whatever profile runs is in the catalog once, under a slug that leads to it.
func TestRunningProfileIsInTheCatalog(t *testing.T) {
	custom, err := profile.Load("../../profiles/mi210.yaml")
	if err != nil {
		t.Fatal(err)
	}
	custom.Card.Name = "Custom Card"
	shipped, err := profile.Load("../../profiles/mi250x.yaml")
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		p          *profile.Profile
		path, slug string
		extra      int
	}{
		{custom, "/etc/fake-gpu/config.yaml", "config", 1},
		{custom, "captured.yaml", "captured", 1},
		{shipped, "/etc/fake-gpu/config.yaml", "mi250x", 0},
		{shipped, "../../profiles/mi250x.yaml", "mi250x", 0},
	} {
		f := gpus(tc.p, config{profile: tc.path, profiles: "../../profiles"})
		listed := f.Catalog()
		found := 0
		for _, s := range listed {
			if s.Name == tc.p.Card.Name && s.Slug == tc.slug {
				found++
			}
		}
		if found != 1 || len(listed) != 7+tc.extra {
			t.Errorf("%s: catalog %+v", tc.path, listed)
		}
		if p, ok := f.Profile(tc.slug); !ok || p.Card.Name != tc.p.Card.Name {
			t.Errorf("%s: slug %s does not lead to the running profile", tc.path, tc.slug)
		}
		if p, ok := f.Profile("mi300x"); !ok || p.Card.Name != "AMD Instinct MI300X" {
			t.Errorf("%s: mi300x is shadowed", tc.path)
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
		{226, 300, 226<<8 | 44 | 1<<20},
	} {
		if got := makedev(tc.major, tc.minor); got != tc.want {
			t.Errorf("makedev(%d, %d) = %#x, want %#x", tc.major, tc.minor, got, tc.want)
		}
	}
}

func TestWarnExposed(t *testing.T) {
	var logged strings.Builder
	log.SetOutput(&logged)
	defer log.SetOutput(os.Stderr)
	warnExposed(&net.TCPAddr{IP: net.ParseIP("127.0.0.1"), Port: 8080})
	if logged.Len() != 0 {
		t.Fatalf("a loopback API warned: %s", logged.String())
	}
	warnExposed(&net.TCPAddr{IP: net.IPv6unspecified, Port: 8080})
	if !strings.Contains(logged.String(), "no authentication") {
		t.Fatalf("an open API did not warn: %q", logged.String())
||||||| parent of 470c6e9 (Stop on real device nodes, mount mock SMI in HAMi's DRA driver, document it)
=======
func TestDeviceNodesStopOnRealDevice(t *testing.T) {
	p, err := profile.Load("../../profiles/mi210.yaml")
	if err != nil {
		t.Fatal(err)
	}
	defer func(f func(string) bool) { realNode = f }(realNode)
	realNode = func(string) bool { return true }
	if err := deviceNodes(p, nil, t.TempDir()); !errors.Is(err, errRealDevice) {
		t.Fatalf("deviceNodes = %v, want errRealDevice", err)
>>>>>>> 470c6e9 (Stop on real device nodes, mount mock SMI in HAMi's DRA driver, document it)
	}
}
