// Package console serves the node agent's HTTP API, its Prometheus text
// metrics and the web console. Every action changes the fleet first and
// then writes the GPU's new state into the rendered tree.
package console

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/mesutoezdil/fake-gpu/pkg/fleet"
	"github.com/mesutoezdil/fake-gpu/pkg/profile"
	"github.com/mesutoezdil/fake-gpu/pkg/sysfs"
)

// Server is the API of one node. Its tree may be nil, then only the fleet
// changes.
type Server struct {
	fleet     *fleet.Fleet
	tree      *sysfs.Tree
	mux       *http.ServeMux
	workloads map[int]map[string][2]int
	OnProfile func(*profile.Profile) error
}

// New wires the routes.
func New(f *fleet.Fleet, t *sysfs.Tree) *Server {
	s := &Server{fleet: f, tree: t, mux: http.NewServeMux(), workloads: map[int]map[string][2]int{}}
	routes := map[string]http.HandlerFunc{
		"/api/gpus":                 s.gpus,
		"/api/gpus/":                s.gpu,
		"/api/system":               s.system,
		"/api/actions/crash":        s.act(func(i int, _ query) (fleet.GPU, error) { return f.Crash(i) }),
		"/api/actions/recover":      s.act(func(i int, _ query) (fleet.GPU, error) { return f.Recover(i) }),
		"/api/actions/idle":         s.act(func(i int, _ query) (fleet.GPU, error) { return f.Recover(i) }),
		"/api/actions/busy":         s.act(func(i int, q query) (fleet.GPU, error) { return f.Busy(i, q.percent("util", 85), q.percent("mem", 70)) }),
		"/api/actions/overheat":     s.act(func(i int, q query) (fleet.GPU, error) { return f.Overheat(i, q.int("temp", 105)) }),
		"/api/actions/ecc-error":    s.act(func(i int, q query) (fleet.GPU, error) { return f.ECC(i, q.count(1<<62)) }),
		"/api/actions/throttle":     s.act(func(i int, _ query) (fleet.GPU, error) { return f.Throttle(i) }),
		"/api/actions/retire-page":  s.act(func(i int, q query) (fleet.GPU, error) { return f.RetirePages(i, q.count(sysfs.MaxBadPages)) }),
		"/api/actions/xgmi-down":    s.act(func(i int, _ query) (fleet.GPU, error) { return f.XGMIDown(i) }),
		"/api/workloads/start":      s.workload,
		"/api/workloads/idle":       s.workload,
		"/api/profiles":             s.profiles,
		"/api/profiles/switch":      s.fixed(s.switchProfile),
		"/api/profiles/switch-tray": s.fixed(s.switchTray),
		"/api/trays":                s.trays,
		"/api/trays/layout":         s.trayLayout,
		"/api/partitions":           s.partitions,
		"/api/partitions/set":       s.fixed(s.setPartition),
		"/metrics":                  s.metrics,
		"/":                         s.console,
	}
	for pattern, h := range routes {
		s.mux.HandleFunc(pattern, h)
	}
	return s
}

func (s *Server) workload(w http.ResponseWriter, r *http.Request) {
	i, ok := index(r)
	id := r.URL.Query().Get("lease")
	if r.Method != http.MethodPost || !ok || id == "" {
		http.Error(w, "POST with gpu and lease required", http.StatusBadRequest)
		return
	}
	loads := s.workloads[i]
	if loads == nil {
		loads = map[string][2]int{}
	}
	if strings.HasSuffix(r.URL.Path, "/start") {
		loads[id] = [2]int{query{r}.percent("util", 85), query{r}.percent("mem", 70)}
	} else {
		if _, present := loads[id]; !present {
			// A recovery, crash or switch already ended this workload,
			// perhaps along with its GPU.
			if g, ok := s.fleet.Get(i); ok {
				writeJSON(w, g)
			} else {
				writeJSON(w, struct{}{})
			}
			return
		}
		delete(loads, id)
	}
	util, mem := 0, 0
	for _, load := range loads {
		util, mem = max(util, load[0]), max(mem, load[1])
	}
	g, err := s.fleet.Get(i)
	if !err {
		fail(w, fleet.ErrNotFound)
		return
	}
	var updateErr error
	if g.Status != fleet.Crashed {
		if len(loads) == 0 {
			g, updateErr = s.fleet.Unload(i)
		} else {
			g, updateErr = s.fleet.Busy(i, util, mem)
		}
	} else if strings.HasSuffix(r.URL.Path, "/start") {
		updateErr = fleet.ErrCrashed
	}
	if updateErr != nil {
		delete(loads, id)
		fail(w, updateErr)
		return
	}
	s.workloads[i] = loads
	if err := s.apply(&g); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	writeJSON(w, g)
}

// ServeHTTP runs requests one at a time under the lock the simulator ticks
// with. The client is read before and written to after, so a slow one holds
// up nobody else.
func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path == "/healthz" {
		s.healthz(w, r)
		return
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 1<<20))
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	r.Body = io.NopCloser(bytes.NewReader(body))
	held := &heldResponse{ResponseWriter: w, code: http.StatusOK}
	s.fleet.Serialize(func() { s.mux.ServeHTTP(held, r) })
	w.WriteHeader(held.code)
	w.Write(held.body.Bytes())
}

// heldResponse keeps a reply in memory until the lock is released.
type heldResponse struct {
	http.ResponseWriter
	code int
	body bytes.Buffer
}

func (h *heldResponse) WriteHeader(code int)        { h.code = code }
func (h *heldResponse) Write(b []byte) (int, error) { return h.body.Write(b) }

// ListenAndServe serves on addr until it fails.
func (s *Server) ListenAndServe(addr string) error {
	log.Printf("API server listening on %s", addr)
	server := &http.Server{Addr: addr, Handler: s, ReadHeaderTimeout: 5 * time.Second}
	return server.ListenAndServe()
}

// query reads the optional parameters of an action, with a default for
// anything missing or out of range.
type query struct{ r *http.Request }

func (q query) int(key string, def int) int {
	if v, err := strconv.Atoi(q.r.URL.Query().Get(key)); err == nil {
		return v
	}
	return def
}

func (q query) percent(key string, def int) int {
	if v := q.int(key, -1); v >= 0 && v <= 100 {
		return v
	}
	return def
}

// count is the "count" parameter, 1 unless it is between 1 and most.
func (q query) count(most int) int {
	if v := q.int("count", 0); v > 0 && v <= most {
		return v
	}
	return 1
}

// index is the ?gpu=N every action needs.
func index(r *http.Request) (int, bool) {
	i, err := strconv.Atoi(r.URL.Query().Get("gpu"))
	return i, err == nil && i >= 0
}

// act serves an action on one GPU and writes the result through.
func (s *Server) act(do func(int, query) (fleet.GPU, error)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		i, ok := index(r)
		if !ok {
			http.Error(w, "?gpu=N required", http.StatusBadRequest)
			return
		}
		g, err := do(i, query{r})
		if err != nil {
			fail(w, err)
			return
		}
		// Crashing or idling the GPU also ended its workloads, whether or
		// not their commands live to release them.
		if g.Status == fleet.Crashed || g.Status == fleet.Healthy && r.URL.Path != "/api/actions/busy" {
			delete(s.workloads, i)
		}
		log.Printf("GPU %d %s via %s", i, g.Status, r.URL.Path)
		if err := s.apply(&g); err != nil {
			http.Error(w, "state sync failed: "+err.Error(), http.StatusInternalServerError)
			return
		}
		writeJSON(w, g)
	}
}

func fail(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, fleet.ErrNotFound):
		http.Error(w, err.Error(), http.StatusNotFound)
	case errors.Is(err, fleet.ErrCrashed):
		http.Error(w, err.Error(), http.StatusConflict)
	default:
		http.Error(w, err.Error(), http.StatusBadRequest)
	}
}

// apply writes a GPU's state into the tree so file consumers see it.
func (s *Server) apply(g *fleet.GPU) error {
	if s.tree == nil {
		return nil
	}
	return s.tree.Apply(g)
}

// fixed refuses topology changes while the node runs fixed DPX/NPS2
// partitions: allocations hold those devices until a restart.
func (s *Server) fixed(h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if s.tree != nil && s.tree.Profile().Card.Partition.Compute == "DPX" {
			http.Error(w, "fixed DPX/NPS2 topology: drain claims and restart with a new startup configuration", http.StatusConflict)
			return
		}
		h(w, r)
	}
}

func (s *Server) gpus(w http.ResponseWriter, _ *http.Request) {
	gpus, sys := s.fleet.All()
	writeJSON(w, map[string]any{"gpus": gpus, "system": sys, "trays": s.fleet.Trays()})
}

func (s *Server) gpu(w http.ResponseWriter, r *http.Request) {
	i, err := strconv.Atoi(strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/api/gpus/"), "/"))
	if err != nil || i < 0 {
		http.Error(w, "invalid gpu index", http.StatusBadRequest)
		return
	}
	if r.Method != http.MethodPatch && r.Method != http.MethodPut {
		g, ok := s.fleet.Get(i)
		if !ok {
			fail(w, fleet.ErrNotFound)
			return
		}
		writeJSON(w, g)
		return
	}
	var patch json.RawMessage
	if err := json.NewDecoder(r.Body).Decode(&patch); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	g, err := s.fleet.Patch(i, patch)
	if err != nil {
		fail(w, err)
		return
	}
	if g.Status == fleet.Crashed {
		delete(s.workloads, i)
	}
	log.Printf("GPU %d updated via API", i)
	if err := s.apply(&g); err != nil {
		http.Error(w, "state sync failed: "+err.Error(), http.StatusInternalServerError)
		return
	}
	writeJSON(w, g)
}

func (s *Server) system(w http.ResponseWriter, _ *http.Request) {
	_, sys := s.fleet.All()
	writeJSON(w, sys)
}

func (s *Server) profiles(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, s.fleet.Catalog())
}

func (s *Server) switchProfile(w http.ResponseWriter, r *http.Request) {
	slug := r.URL.Query().Get("profile")
	if slug == "" {
		http.Error(w, "?profile=<slug> required", http.StatusBadRequest)
		return
	}
	gpus, p, ok := s.fleet.Switch(slug)
	if !ok {
		http.Error(w, "profile not found: "+slug, http.StatusNotFound)
		return
	}
	clear(s.workloads)
	if s.tree != nil {
		if err := s.tree.Switch(p); err != nil {
			http.Error(w, "profile sync failed: "+err.Error(), http.StatusInternalServerError)
			return
		}
	}
	if s.OnProfile != nil {
		if err := s.OnProfile(p); err != nil {
			http.Error(w, "CDI sync failed: "+err.Error(), http.StatusInternalServerError)
			return
		}
	}
	log.Printf("fleet switched to profile %s", slug)
	writeJSON(w, gpus)
}

func (s *Server) switchTray(w http.ResponseWriter, r *http.Request) {
	i, ok := index(r)
	slug := r.URL.Query().Get("profile")
	if !ok || slug == "" {
		http.Error(w, "?gpu=N&profile=<slug> required", http.StatusBadRequest)
		return
	}
	gpus, ok := s.fleet.SwitchTray(i, slug)
	if !ok {
		http.Error(w, "gpu or profile not found", http.StatusNotFound)
		return
	}
	for _, g := range gpus {
		delete(s.workloads, g.Index)
	}
	log.Printf("tray of GPUs %d-%d switched to profile %s", gpus[0].Index, gpus[len(gpus)-1].Index, slug)
	writeJSON(w, gpus)
}

func (s *Server) trays(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, s.fleet.Trays())
}

func (s *Server) trayLayout(w http.ResponseWriter, _ *http.Request) {
	gpus, _ := s.fleet.All()
	model := ""
	if len(gpus) > 0 {
		model = gpus[0].Name
	}
	writeJSON(w, map[string]any{
		"tray_size": fleet.TraySize(len(gpus)),
		"can_split": fleet.Splittable(model),
		"gpu_count": len(gpus),
		"profile":   model,
	})
}

func (s *Server) partitions(w http.ResponseWriter, _ *http.Request) {
	gpus, _ := s.fleet.All()
	current := "SPX"
	if len(gpus) > 0 {
		current = gpus[0].Partition
	}
	writeJSON(w, map[string]any{"current": current, "available": fleet.Modes})
}

func (s *Server) setPartition(w http.ResponseWriter, r *http.Request) {
	name := r.URL.Query().Get("mode")
	if name == "" {
		http.Error(w, "?mode=SPX|DPX|QPX|CPX required", http.StatusBadRequest)
		return
	}
	m, ok := fleet.LookupMode(name)
	if !ok {
		http.Error(w, "invalid mode: "+name, http.StatusBadRequest)
		return
	}
	s.fleet.SetMode(m)
	clear(s.workloads)
	log.Printf("compute partition set to %s (%d per GPU)", m.Name, m.Slices)
	gpus, sys := s.fleet.All()
	writeJSON(w, map[string]any{"mode": m.Name, "partitions": m.Slices, "total_gpus": len(gpus), "system": sys})
}

// metrics is the agent's own Prometheus text, for fault state AMD's exporter
// has no metric for.
func (s *Server) metrics(w http.ResponseWriter, _ *http.Request) {
	gpus, _ := s.fleet.All()
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	var b strings.Builder
	for _, g := range gpus {
		linksUp := g.Status != fleet.XGMIDown && g.Status != fleet.Crashed
		for _, peer := range gpus {
			if peer.Index != g.Index && (peer.Status == fleet.XGMIDown || peer.Status == fleet.Crashed) {
				linksUp = false
			}
		}
		card := fmt.Sprintf(`gpu_id="%d",card_model="%s"`, g.Index, metricLabel(g.Name))
		pci := card + fmt.Sprintf(`,pci_bdf="%s"`, metricLabel(g.BDF))
		for _, m := range []struct {
			name, labels string
			value        int
		}{
			{"gpu_temperature", pci, g.TempC},
			{"gpu_power", pci, g.PowerW},
			{"gpu_gfx_activity", pci, g.Util},
			{"gpu_used_vram", pci, g.MemUsedMB << 20},
			{"gpu_total_vram", pci, g.MemTotalMB << 20},
			{"gpu_clock", card + `,clock_type="gfx"`, g.GFXClockMHz},
			{"gpu_clock", card + `,clock_type="mem"`, g.MemClockMHz},
			{"gpu_ecc_uncorrectable", card, g.ECCErrors},
			{"gpu_power_cap", card, g.PowerCapW},
			{"gpu_retired_pages", card, g.RetiredPages},
			{"gpu_throttled", card, bit(g.Throttled)},
			{"gpu_xgmi_link_up", card, bit(linksUp)},
		} {
			fmt.Fprintf(&b, "%s{%s} %d\n", m.name, m.labels, m.value)
		}
	}
	w.Write([]byte(b.String()))
}

func bit(b bool) int {
	if b {
		return 1
	}
	return 0
}

func metricLabel(s string) string {
	return strings.NewReplacer(`\`, `\\`, "\n", `\n`, `"`, `\"`).Replace(s)
}

func (s *Server) healthz(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Write([]byte("ok"))
}

func (s *Server) console(w http.ResponseWriter, r *http.Request) {
	if strings.HasPrefix(r.URL.Path, "/api/") {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Write([]byte(page))
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Access-Control-Allow-Origin", "*")
	json.NewEncoder(w).Encode(v)
}
