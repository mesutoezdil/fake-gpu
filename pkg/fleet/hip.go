package fleet

import (
	"bufio"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
)

// ReadHIPUsage returns the device memory live libfakehip clients hold, in
// bytes by GPU index. A client keeps its usage file locked while it runs, so
// a file that can be locked here is left over by a process that died; it is
// removed and not counted. The directory is writable by every client, so
// nothing here waits for one: ok is false while a client holds the lock.
func ReadHIPUsage(root string) (_ map[int]uint64, ok bool) {
	usage := map[int]uint64{}
	dir := filepath.Join(root, "hip")
	lock, err := openRegular(filepath.Join(dir, ".lock"))
	if err == nil {
		defer lock.Close()
		if syscall.Flock(int(lock.Fd()), syscall.LOCK_SH|syscall.LOCK_NB) != nil {
			return nil, false
		}
		defer syscall.Flock(int(lock.Fd()), syscall.LOCK_UN)
	}
	entries, _ := os.ReadDir(dir)
	for _, e := range entries {
		if e.IsDir() || strings.HasPrefix(e.Name(), ".") {
			continue
		}
		readClient(filepath.Join(dir, e.Name()), usage)
	}
	return usage, true
}

// openRegular opens a file without following links or waiting on a FIFO.
func openRegular(path string) (*os.File, error) {
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return nil, err
	}
	if info, err := f.Stat(); err != nil || !info.Mode().IsRegular() {
		f.Close()
		return nil, errors.New("not a regular file: " + path)
	}
	return f, nil
}

func readClient(path string, usage map[int]uint64) {
	f, err := openRegular(path)
	if err != nil {
		return
	}
	defer f.Close()
	if syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB) == nil {
		os.Remove(path)
		return
	}
	lines := bufio.NewScanner(f)
	for lines.Scan() {
		var gpu int
		var bytes uint64
		if n, _ := fmt.Sscan(lines.Text(), &gpu, &bytes); n == 2 && gpu >= 0 {
			usage[gpu] += bytes
		}
	}
}
