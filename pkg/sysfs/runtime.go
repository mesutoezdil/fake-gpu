package sysfs

import (
	"fmt"
	"os"
	"strings"
	"syscall"

	"github.com/mesutoezdil/fake-gpu/pkg/fleet"
	"github.com/mesutoezdil/fake-gpu/pkg/profile"
	"github.com/mesutoezdil/fake-gpu/pkg/smistate"
)

// MaxBadPages bounds the retired-page list of one GPU.
const MaxBadPages = 1024

// device returns the rendered device behind a GPU of the API. Entries of the
// console's virtual partition modes that are not one of the profile's own
// devices have none: they are display state and touch nothing here.
func (t *Tree) device(g *fleet.GPU) (pos int, d profile.Device, ok bool) {
	if g.Virtual() {
		return 0, profile.Device{}, false
	}
	for pos, d := range t.prof.Devices {
		if d.Index == g.Index && d.BDF == g.BDF && d.Slice == g.Slice {
			return pos, d, true
		}
	}
	return 0, profile.Device{}, false
}

// SMI writes the AMD SMI snapshot of one GPU.
func (t *Tree) SMI(g *fleet.GPU) error {
	t.mu.Lock()
	defer t.mu.Unlock()
	if _, _, ok := t.device(g); !ok {
		return nil
	}
	return smistate.Write(t.path("smi"), g)
}

// Telemetry refreshes the live sensors of one GPU. It is cheap enough for
// every simulator tick.
func (t *Tree) Telemetry(g *fleet.GPU) error {
	t.mu.Lock()
	defer t.mu.Unlock()
	_, d, ok := t.device(g)
	if !ok {
		return nil
	}
	return t.telemetry(g, d)
}

func (t *Tree) telemetry(g *fleet.GPU, d profile.Device) error {
	if d.Slice > 0 {
		return nil // the card's sensors are on its first partition
	}
	dir := t.path(home(t.prof, d))
	clocks := t.prof.Card.Clocks
	// Hotspot and memory run 6 above and 4 below edge, as in libamd_smi.so.
	for name, v := range map[string]string{
		"gpu_busy_percent":                         fmt.Sprint(g.Util),
		"mem_info_vram_used":                       fmt.Sprint(uint64(g.MemUsedMB) << 20),
		"mem_info_vis_vram_used":                   fmt.Sprint(uint64(g.MemUsedMB) << 20),
		"pp_dpm_sclk":                              dpm(clocks.GFXMin, clocks.GFXMax, uint32(g.GFXClockMHz)),
		"pp_dpm_mclk":                              dpm(clocks.MemMin, clocks.MemMax, uint32(g.MemClockMHz)),
		"hwmon/hwmon0/temp1_input":                 fmt.Sprint(g.TempC * 1000),
		"hwmon/hwmon0/temp2_input":                 fmt.Sprint(hotspot(g.TempC) * 1000),
		"hwmon/hwmon0/temp3_input":                 fmt.Sprint(max(g.TempC-4, 0) * 1000),
		"hwmon/hwmon0/" + powerSensor(t.prof.Card): fmt.Sprint(uint64(g.PowerW) * 1_000_000),
		"hwmon/hwmon0/freq1_input":                 fmt.Sprint(uint64(g.GFXClockMHz) * 1_000_000),
		"hwmon/hwmon0/freq2_input":                 fmt.Sprint(uint64(g.MemClockMHz) * 1_000_000),
	} {
		if err := writeFile(dir+"/"+name, v+"\n"); err != nil {
			return err
		}
	}
	return nil
}

func hotspot(edge int) int {
	if edge == 0 {
		return 0
	}
	return edge + 6
}

// Apply writes the state of one GPU everywhere it shows: SMI, RAS, retired
// pages, xGMI links, sensors, and for a crash the driver binding and nodes.
func (t *Tree) Apply(g *fleet.GPU) error {
	t.mu.Lock()
	defer t.mu.Unlock()
	pos, d, ok := t.device(g)
	if !ok {
		return nil
	}
	t.klog.transition(g)
	if err := smistate.Write(t.path("smi"), g); err != nil {
		return err
	}

	ras := node(pos+1) + "/ras"
	fatal := "0"
	if g.Status == fleet.Crashed || g.ECCErrors > 0 {
		fatal = "1"
	}
	if err := writeFile(t.path(ras+"/fatal_error"), fatal+"\n"); err != nil {
		return err
	}
	if err := writeFile(t.path(ras+"/ecc_uncorrectable"), fmt.Sprintf("%d\n", g.ECCErrors)); err != nil {
		return err
	}
	if d.Slice == 0 {
		if err := t.driverRAS(g, d); err != nil {
			return err
		}
	}
	if err := t.setXGMI(d, g.Status == fleet.XGMIDown || g.Status == fleet.Crashed); err != nil {
		return err
	}
	if err := t.telemetry(g, d); err != nil {
		return err
	}
	if g.Status == fleet.Crashed {
		return t.unplug(d)
	}
	return t.replug(d)
}

// driverRAS writes the driver's own error files, which rocm_smi reads. The
// ones under the KFD node are the mock's, read by its libdrm.
func (t *Tree) driverRAS(g *fleet.GPU, d profile.Device) error {
	dev := t.path(home(t.prof, d))
	if err := writeFile(dev+"/ras/umc_err_count", errCount(uint64(g.ECCErrors), t.prof.Card.ECC.Correctable)); err != nil {
		return err
	}
	// amdgpu lists retired pages as "pfn : size : flags"; R is reserved.
	var pages strings.Builder
	for i := range min(g.RetiredPages, MaxBadPages) {
		fmt.Fprintf(&pages, "0x%08x : 0x00001000 : R\n", 0x1000+i)
	}
	return writeFile(dev+"/ras/gpu_vram_bad_pages", pages.String())
}

// binding is the directory whose presence tells AMD's device plugin and DRA
// driver that amdgpu drives the device.
func (t *Tree) binding(d profile.Device) string {
	switch {
	case d.Slice > 0:
		return xcp(d.Index)
	case t.prof.Card.Partition.Compute == "DPX":
		return bound + "/" + d.BDF + "/drm" // keep the parent while its sibling lives
	}
	return bound + "/" + d.BDF
}

// attached is everything bind creates that goes away with the driver. The
// device itself stays on the bus.
func (t *Tree) attached(d profile.Device) []string {
	dev := home(t.prof, d)
	paths := []string{t.binding(d), dev + "/drm"}
	for _, name := range drmNames(d) {
		paths = append(paths, drmClass+"/"+name)
	}
	if t.prof.Card.Partition.Compute != "DPX" { // else the siblings need them
		paths = append(paths, dev+"/driver", pciDrv+"/"+d.BDF)
	}
	return paths
}

// devDirs are the /dev directories holding the card's nodes: the staged one,
// which CDI and the device plugin hand out, and the host's.
func (t *Tree) devDirs() []string {
	dirs := []string{t.path("dev")}
	if t.hostDev != "" {
		dirs = append(dirs, t.hostDev)
	}
	return dirs
}

// unplug makes a crashed device disappear from discovery and from /dev.
func (t *Tree) unplug(d profile.Device) error {
	if t.backend != nil {
		if err := t.backend.RemoveDevice(d.Index); err != nil {
			return err
		}
	} else {
		for _, dev := range t.devDirs() {
			for _, name := range drmNames(d) {
				os.Remove(dev + "/dri/" + name)
			}
		}
	}
	for _, rel := range t.attached(d) {
		if err := os.RemoveAll(t.path(rel)); err != nil {
			return err
		}
	}
	return nil
}

// replug brings a recovered device back.
func (t *Tree) replug(d profile.Device) error {
	switch {
	case t.backend != nil:
		if err := t.backend.RestoreDevice(d.Index); err != nil {
			return err
		}
	case t.hostDev != "":
		for _, dev := range t.devDirs() {
			mknod(fmt.Sprintf("%s/dri/renderD%d", dev, d.RenderMinor), d.RenderMinor)
			mknod(fmt.Sprintf("%s/dri/card%d", dev, d.Index), d.Index)
		}
	default:
		if err := placeholder(t.path(fmt.Sprintf("dev/dri/renderD%d", d.RenderMinor))); err != nil {
			return err
		}
	}
	for _, rel := range t.attached(d) {
		if _, err := os.Lstat(t.path(rel)); os.IsNotExist(err) {
			l := newLayout()
			bind(l, t.prof, d)
			return t.write(l)
		}
	}
	return nil
}

// mknod creates a DRM character device unless something is there.
func mknod(path string, minor int) {
	if _, err := os.Lstat(path); os.IsNotExist(err) {
		syscall.Mknod(path, syscall.S_IFCHR|0o660, 226<<8|minor)
	}
}

// setXGMI marks the xGMI links of a card down or up. A link is up only
// while both of its ends are, so recovering one card leaves its links to a
// faulted peer down. Partitions of one card are linked inside the package,
// which no xGMI cable fault touches.
func (t *Tree) setXGMI(card profile.Device, down bool) error {
	p := t.prof
	if p.HiveID(card) == "" || t.xgmiOff[card.Index] == down {
		return nil
	}
	t.xgmiOff[card.Index] = down
	flag := "0"
	if down {
		flag = "1"
	}
	if card.Slice == 0 {
		if err := writeFile(t.path(home(p, card)+"/xgmi_error"), flag+"\n"); err != nil {
			return err
		}
	}
	for pos, d := range p.Devices {
		for i, peer := range peers(p, d) {
			up := peer.BDF == d.BDF || !t.xgmiOff[d.Index] && !t.xgmiOff[peer.Index]
			path := fmt.Sprintf("%s/io_links/%d/properties", node(pos+1), i+1)
			if err := writeFile(t.path(path), xgmiLink(p, d, peer, up)); err != nil {
				return err
			}
		}
	}
	return nil
}
