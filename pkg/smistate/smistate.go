// Package smistate is the file format between the agent and the AMD SMI
// mock (pkg/mocksmi) and amd-smi CLI: a count file and one small text file
// per GPU, replaced atomically so a reader never sees a torn snapshot.
//
//	<temp C> <power W> <cap W> <util %> <used MiB> <total MiB> <ecc> <gfx MHz> <mem MHz>
//	<name>
//	<uuid>
//	<pci bdf>
//	<status> <throttled 0|1> <retired pages>
//
// An optional sixth row holds device ID, CUs, GFX target, render minor and
// maximum graphics and memory clocks. Older four/five-row snapshots still load.
//
// After those come "key value" lines with what only the library reports, in
// any order; a value the profile leaves empty has no line:
//
//	slice, compute, memory           partition index and modes
//	card_cus, card_vram, card_xcc    CUs, MiB and XCCs of the whole card, what
//	                                 libdrm and the partition profiles report
//	                                 on every partition
//	gfx_min, mem_min                 MHz
//	pcie_gen, pcie_max_gen           PCIe generation
//	pcie_width, pcie_max_width       lanes
//	visible_vram, gtt                bytes; a snapshot without visible_vram
//	                                 has all VRAM visible
//	vram_bit_width                   memory bus width of the card, bits
//	gpu_counter_freq                 kHz
//	l2_cache_kb                      KiB of L2 cache HIP reports
//	vram_type, driver                text without spaces
//	subsystem <vendor> <device>      hex
//	unique_id                        16 hex digits
//	hive                             xGMI hive ID; equal ones are linked
//	other_vram                       MiB in use that no HIP client holds
package smistate

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	"github.com/mesutoezdil/fake-gpu/pkg/fleet"
)

func cleanLine(s, fallback string) string {
	s = strings.TrimSpace(strings.NewReplacer("\r", " ", "\n", " ").Replace(s))
	if s == "" {
		return fallback
	}
	return s
}

func cleanToken(s, fallback string) string {
	fields := strings.Fields(s)
	if len(fields) == 0 {
		return fallback
	}
	return strings.Join(fields, "_")
}

// Write replaces the snapshot of one GPU.
func Write(dir string, g *fleet.GPU) error {
	if g.Index < 0 {
		return fmt.Errorf("negative GPU index: %d", g.Index)
	}
	throttled := 0
	if g.Throttled {
		throttled = 1
	}
	name := cleanLine(g.Name, "unknown")
	bdf := cleanToken(g.BDF, "0000:00:00.0")
	status := cleanToken(string(g.Status), string(fleet.Healthy))
	text := fmt.Sprintf("%d %d %d %d %d %d %d %d %d\n%s\n%s\n%s\n%s %d %d\n",
		g.TempC, g.PowerW, g.PowerCapW, g.Util, g.MemUsedMB, g.MemTotalMB, g.ECCErrors, g.GFXClockMHz, g.MemClockMHz,
		name, UUID(g.UUID), bdf, status, throttled, g.RetiredPages)
	text += fmt.Sprintf("%d %d %d %d %d %d\n", g.DeviceID, g.ComputeUnits, g.GFXTarget, g.RenderMinor, g.GFXMaxMHz, g.MemMaxMHz)
	text += fmt.Sprintf("slice %d\ngfx_min %d\nmem_min %d\nsubsystem %x %x\nother_vram %d\n",
		g.Slice, g.GFXMinMHz, g.MemMinMHz, g.SubsystemVendor, g.SubsystemDevice, g.MemOutsideHIP())
	for _, kv := range [][2]string{
		{"card_cus", number("%d", uint64(g.CardCUs))},
		{"card_vram", number("%d", uint64(max(g.CardVRAMMB, 0)))},
		{"card_xcc", number("%d", uint64(g.CardXCCs))},
		{"pcie_gen", number("%d", uint64(g.PCIeGen))},
		{"pcie_max_gen", number("%d", uint64(g.PCIeMaxGen))},
		{"pcie_width", number("%d", uint64(g.PCIeWidth))},
		{"pcie_max_width", number("%d", uint64(g.PCIeMaxWidth))},
		{"compute", cleanToken(g.Partition, "")},
		{"memory", cleanToken(g.MemoryPartition, "")},
		{"visible_vram", number("%d", g.VisibleVRAM)},
		{"gtt", number("%d", g.GTT)},
		{"vram_bit_width", number("%d", uint64(g.VRAMBitWidth))},
		{"gpu_counter_freq", number("%d", uint64(g.CounterKHz))},
		{"l2_cache_kb", number("%d", uint64(g.L2KiB))},
		{"unique_id", number("%016x", g.UniqueID)},
		{"vram_type", cleanToken(g.VRAMType, "")},
		{"driver", cleanToken(g.Driver, "")},
		{"hive", cleanToken(g.Hive, "")},
	} {
		if kv[1] != "" {
			text += kv[0] + " " + kv[1] + "\n"
		}
	}
	return replace(dir, fmt.Sprintf("gpu%d", g.Index), text)
}

// number formats v, or nothing when the profile does not state it.
func number(format string, v uint64) string {
	if v == 0 {
		return ""
	}
	return fmt.Sprintf(format, v)
}

// Sync makes dir hold exactly gpus. The directory itself is kept: collectors
// have it bind-mounted, and a new inode would strand them.
func Sync(dir string, gpus []fleet.GPU) error {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	for i := range gpus {
		if err := Write(dir, &gpus[i]); err != nil {
			return err
		}
	}
	if err := replace(dir, "count", fmt.Sprintf("%d\n", len(gpus))); err != nil {
		return err
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	for _, e := range entries {
		n, ok := strings.CutPrefix(e.Name(), "gpu")
		if i, err := strconv.Atoi(n); ok && err == nil && i >= len(gpus) {
			if err := os.Remove(filepath.Join(dir, e.Name())); err != nil {
				return err
			}
		}
	}
	return nil
}

// Read loads the snapshots of every GPU dir counts. Of the key lines it takes
// only vram_type, the one the CLI prints.
func Read(dir string) ([]fleet.GPU, error) {
	gpus, bad, err := ReadEach(dir)
	if err != nil {
		return nil, err
	}
	for i, err := range bad {
		if err != nil {
			return nil, fmt.Errorf("gpu%d: %w", i, err)
		}
	}
	return gpus, nil
}

// ReadEach is Read for a reader that can work with the GPUs whose snapshot is
// good. bad[i] says what is wrong with the file of GPU i, which then has
// nothing but its index.
func ReadEach(dir string) (gpus []fleet.GPU, bad []error, err error) {
	raw, err := ReadIn(dir, "count")
	if err != nil {
		return nil, nil, err
	}
	count, err := strconv.Atoi(strings.TrimSpace(string(raw)))
	if err != nil {
		return nil, nil, fmt.Errorf("smi count: %w", err)
	}
	if count < 0 || count > 64 {
		return nil, nil, fmt.Errorf("smi count out of range: %d", count)
	}
	gpus, bad = make([]fleet.GPU, count), make([]error, count)
	for i := range gpus {
		if bad[i] = parse(dir, i, &gpus[i]); bad[i] != nil {
			gpus[i] = fleet.GPU{Index: i}
		}
	}
	return gpus, bad, nil
}

// MaxFileSize bounds what ReadIn loads: a snapshot is under a kilobyte, and
// the attributes of the tree are smaller still.
const MaxFileSize = 1 << 20

// ReadIn reads the regular file rel below root. It refuses an absolute or ".."
// path, a symlink that leads out of root, anything but a regular file, and a
// file over MaxFileSize.
func ReadIn(root, rel string) ([]byte, error) {
	if filepath.IsAbs(rel) || !filepath.IsLocal(rel) {
		return nil, fmt.Errorf("%q is outside %s", rel, root)
	}
	base, err := filepath.EvalSymlinks(root)
	if err != nil {
		return nil, err
	}
	path, err := filepath.EvalSymlinks(filepath.Join(root, rel))
	if err != nil {
		return nil, err
	}
	if inside, err := filepath.Rel(base, path); err != nil || !filepath.IsLocal(inside) {
		return nil, fmt.Errorf("%q leads outside %s", rel, root)
	}
	if info, err := os.Stat(path); err != nil {
		return nil, err
	} else if !info.Mode().IsRegular() { // before opening: a FIFO would block
		return nil, fmt.Errorf("%s is not a regular file", rel)
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, MaxFileSize+1))
	if err != nil {
		return nil, err
	}
	if len(data) > MaxFileSize {
		return nil, errors.New(rel + " is over " + strconv.Itoa(MaxFileSize) + " bytes")
	}
	return data, nil
}

func parse(dir string, i int, g *fleet.GPU) error {
	data, err := ReadIn(dir, fmt.Sprintf("gpu%d", i))
	if err != nil {
		return err
	}
	rows := strings.Split(strings.TrimSpace(string(data)), "\n")
	if len(rows) < 4 {
		return fmt.Errorf("truncated snapshot")
	}
	*g = fleet.GPU{Index: i, Name: rows[1], UUID: rows[2], BDF: rows[3], Status: fleet.Healthy}
	if _, err := fmt.Sscan(rows[0], &g.TempC, &g.PowerW, &g.PowerCapW, &g.Util, &g.MemUsedMB, &g.MemTotalMB, &g.ECCErrors, &g.GFXClockMHz, &g.MemClockMHz); err != nil {
		return err
	}
	if len(rows) > 4 {
		var throttled int
		if _, err := fmt.Sscan(rows[4], &g.Status, &throttled, &g.RetiredPages); err != nil {
			return err
		}
		g.Throttled = throttled == 1
	}
	if len(rows) > 5 {
		if _, err := fmt.Sscan(rows[5], &g.DeviceID, &g.ComputeUnits, &g.GFXTarget, &g.RenderMinor, &g.GFXMaxMHz, &g.MemMaxMHz); err != nil {
			return err
		}
	}
	for _, row := range rows[min(6, len(rows)):] { // of these only the CLI's
		if v, ok := strings.CutPrefix(row, "vram_type "); ok {
			g.VRAMType = v
		}
		if v, ok := strings.CutPrefix(row, "card_xcc "); ok {
			n, _ := strconv.ParseUint(v, 10, 32)
			g.CardXCCs = uint32(n)
		}
	}
	return nil
}

var uuidV8 = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-8[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$`)

// UUID turns a profile's readable device ID into the canonical hexadecimal
// UUID AMD GPU Agent expects from the vendor API, stably.
func UUID(id string) string {
	if uuidV8.MatchString(id) {
		return id
	}
	h := sha256.Sum256([]byte(id))
	h[6] = h[6]&0x0f | 0x80
	h[8] = h[8]&0x3f | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", h[:4], h[4:6], h[6:8], h[8:10], h[10:16])
}

// replace writes name in dir through a temporary file and a rename.
func replace(dir, name, text string) error {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, "."+name+"-")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	_, err = tmp.WriteString(text)
	if err == nil {
		err = tmp.Chmod(0o644)
	}
	if cerr := tmp.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return err
	}
	return os.Rename(tmp.Name(), filepath.Join(dir, name))
}
