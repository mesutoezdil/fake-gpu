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
	"net/url"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"time"

	"github.com/mesutoezdil/fake-gpu/pkg/fleet"
	"github.com/mesutoezdil/fake-gpu/pkg/profile"
	"github.com/mesutoezdil/fake-gpu/pkg/smistate"
	"github.com/mesutoezdil/fake-gpu/pkg/sysfs"
)

const (
	// DefaultLeaseTTL is how long a workload lease lives without a renewal.
	DefaultLeaseTTL = 30 * time.Second
	// MaxLeaseID is the longest lease ID the API takes.
	MaxLeaseID = 128
	// MaxLeasesPerGPU bounds the workloads one card holds at once.
	MaxLeasesPerGPU = 64
)

type lease struct {
	util, mem int
	expires   time.Time
}

// Server is the API of one node. Its tree may be nil, then only the fleet
// changes.
type Server struct {
	fleet     *fleet.Fleet
	tree      *sysfs.Tree
	mux       *http.ServeMux
	workloads map[int]map[string]*lease
	now       func() time.Time
	// LeaseTTL is how long a workload lasts without a renewal. A client that
	// dies without ending its lease frees the card after this long.
	LeaseTTL  time.Duration
	OnProfile func(*profile.Profile) error
}

// New wires the routes.
func New(f *fleet.Fleet, t *sysfs.Tree) *Server {
	s := &Server{fleet: f, tree: t, mux: http.NewServeMux(), workloads: map[int]map[string]*lease{}, now: time.Now, LeaseTTL: DefaultLeaseTTL}
	reads := map[string]http.HandlerFunc{
		"/api/gpus":         s.gpus,
		"/api/gpus/":        s.gpu,
		"/api/system":       s.system,
		"/api/profiles":     s.profiles,
		"/api/trays":        s.trays,
		"/api/trays/layout": s.trayLayout,
		"/api/partitions":   s.partitions,
		"/metrics":          s.metrics,
		"/":                 s.console,
	}
	// A fault action toggles, as the dashboard's buttons do. With set=1 the GPU
	// ends up in the fault whatever it was in.
	fault := func(status fleet.Status, toggle func(int, args) (fleet.GPU, error), options ...option) http.HandlerFunc {
		return s.act(func(i int, a args) (fleet.GPU, error) {
			if a["set"] == 1 {
				return f.Set(i, status, a["temp"]+a["count"]) // a fault has one of them at most
			}
			return toggle(i, a)
		}, append(options, option{"set", 0, 0, 1})...)
	}
	changes := map[string]http.HandlerFunc{
		"/api/actions/crash":        fault(fleet.Crashed, func(i int, _ args) (fleet.GPU, error) { return f.Crash(i) }),
		"/api/actions/recover":      s.act(func(i int, _ args) (fleet.GPU, error) { return f.Recover(i) }),
		"/api/actions/idle":         s.act(func(i int, _ args) (fleet.GPU, error) { return f.Recover(i) }),
		"/api/actions/busy":         s.act(func(i int, a args) (fleet.GPU, error) { return f.Busy(i, a["util"], a["mem"]) }, util, mem),
		"/api/actions/overheat":     fault(fleet.Overheating, func(i int, a args) (fleet.GPU, error) { return f.Overheat(i, a["temp"]) }, option{"temp", 105, 0, 200}),
		"/api/actions/ecc-error":    fault(fleet.ECCError, func(i int, a args) (fleet.GPU, error) { return f.ECC(i, a["count"]) }, option{"count", 1, 1, 1 << 30}),
		"/api/actions/throttle":     fault(fleet.Throttling, func(i int, _ args) (fleet.GPU, error) { return f.Throttle(i) }),
		"/api/actions/retire-page":  fault(fleet.PageRetired, func(i int, a args) (fleet.GPU, error) { return f.RetirePages(i, a["count"]) }, option{"count", 1, 1, sysfs.MaxBadPages}),
		"/api/actions/xgmi-down":    fault(fleet.XGMIDown, func(i int, _ args) (fleet.GPU, error) { return f.XGMIDown(i) }),
		"/api/workloads/start":      s.workload,
		"/api/workloads/idle":       s.workload,
		"/api/workloads/renew":      s.workload,
		"/api/profiles/switch":      s.fixed(s.switchProfile),
		"/api/profiles/switch-tray": s.fixed(s.switchTray),
		"/api/partitions/set":       s.fixed(s.setPartition),
	}
	for pattern, h := range reads {
		s.mux.HandleFunc(pattern, h)
	}
	for pattern, h := range changes {
		s.mux.HandleFunc(pattern, postOnly(h))
	}
	return s
}

func (s *Server) workload(w http.ResponseWriter, r *http.Request) {
	i, ok := index(r)
	id := r.URL.Query().Get("lease")
	if !ok || id == "" {
		http.Error(w, "?gpu=N&lease=ID required", http.StatusBadRequest)
		return
	}
	if len(id) > MaxLeaseID {
		http.Error(w, fmt.Sprintf("lease must be at most %d bytes", MaxLeaseID), http.StatusBadRequest)
		return
	}
	if strings.HasSuffix(r.URL.Path, "/renew") {
		l := s.workloads[i][id]
		if l == nil {
			http.Error(w, "no such lease; it ended or expired", http.StatusNotFound)
			return
		}
		l.expires = s.now().Add(s.LeaseTTL)
		g, _ := s.fleet.Get(i)
		writeJSON(w, g)
		return
	}
	loads := s.workloads[i]
	if loads == nil {
		loads = map[string]*lease{}
	}
	if strings.HasSuffix(r.URL.Path, "/start") {
		a, err := parse(r, util, mem)
		if err != nil {
			fail(w, err)
			return
		}
		if _, renewal := loads[id]; !renewal && len(loads) >= MaxLeasesPerGPU {
			http.Error(w, fmt.Sprintf("GPU %d already holds %d workloads", i, MaxLeasesPerGPU), http.StatusTooManyRequests)
			return
		}
		loads[id] = &lease{a["util"], a["mem"], s.now().Add(s.LeaseTTL)}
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
		util, mem = max(util, load.util), max(mem, load.mem)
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

// sameOrigin refuses changes another site's page asks for. Programs send none of
// the headers it looks at.
var sameOrigin = http.NewCrossOriginProtection()

// ServeHTTP runs requests one at a time under the lock the simulator ticks
// with. The client is read before and written to after, so a slow one holds
// up nobody else.
func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path == "/healthz" {
		s.healthz(w, r)
		return
	}
	if err := sameOrigin.Check(r); err != nil {
		http.Error(w, err.Error(), http.StatusForbidden)
		return
	}
	s.fleet.Serialize(s.expire)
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

// postOnly keeps links, images and prefetches from changing state.
func postOnly(h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			w.Header().Set("Allow", http.MethodPost)
			http.Error(w, "POST required", http.StatusMethodNotAllowed)
			return
		}
		h(w, r)
	}
}

// heldResponse keeps a reply in memory until the lock is released.
type heldResponse struct {
	http.ResponseWriter
	code int
	body bytes.Buffer
}

func (h *heldResponse) WriteHeader(code int)        { h.code = code }
func (h *heldResponse) Write(b []byte) (int, error) { return h.body.Write(b) }

// option is an integer parameter an action or workload takes besides its GPU.
type option struct {
	name          string
	def, min, max int
}

var (
	util = option{"util", 85, 0, 100}
	mem  = option{"mem", 70, 0, 100}
)

type args map[string]int

// parse reads the options of a request. One that is missing takes its
// default. A value out of range or a name nobody reads is an error: a typo
// must not test something else than its author meant.
func parse(r *http.Request, options ...option) (args, error) {
	query, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil {
		return nil, err
	}
	delete(query, "gpu")
	delete(query, "lease")
	a := args{}
	for _, o := range options {
		a[o.name] = o.def
		if text, present := query[o.name]; present {
			v, err := strconv.Atoi(text[0])
			if err != nil || v < o.min || v > o.max {
				return nil, fmt.Errorf("%s must be a whole number from %d to %d, not %q", o.name, o.min, o.max, text[0])
			}
			a[o.name] = v
		}
		delete(query, o.name)
	}
	for name := range query {
		return nil, fmt.Errorf("unknown parameter %q", name)
	}
	return a, nil
}

// index is the ?gpu=N every action needs.
func index(r *http.Request) (int, bool) {
	i, err := strconv.Atoi(r.URL.Query().Get("gpu"))
	return i, err == nil && i >= 0
}

// act serves an action on one GPU and writes the result through.
func (s *Server) act(do func(int, args) (fleet.GPU, error), options ...option) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		i, ok := index(r)
		if !ok {
			http.Error(w, "the query needs a GPU, as in ?gpu=0", http.StatusBadRequest)
			return
		}
		a, err := parse(r, options...)
		if err != nil {
			fail(w, err)
			return
		}
		g, err := do(i, a)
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
	if g.Virtual() {
		// A partition is display state for the tree, but the tools show it.
		return smistate.Write(filepath.Join(s.tree.Root(), "smi"), g)
	}
	return s.tree.Apply(g)
}

// fixed refuses topology changes while the node runs fixed DPX/NPS2
// partitions: allocations hold those devices until a restart.
func (s *Server) fixed(h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if s.tree != nil && s.tree.Profile().Card.Partition.Compute == "DPX" {
			http.Error(w, "the agent was started in DPX, which it keeps: change gpu.partition or gpu.profile in the chart instead", http.StatusConflict)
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
		http.Error(w, "a GPU is a number, as in /api/gpus/0", http.StatusBadRequest)
		return
	}
	switch r.Method {
	case http.MethodGet, http.MethodHead, http.MethodPost:
		g, ok := s.fleet.Get(i)
		if !ok {
			fail(w, fleet.ErrNotFound)
			return
		}
		writeJSON(w, g)
		return
	case http.MethodPatch, http.MethodPut:
	default:
		w.Header().Set("Allow", "GET, HEAD, POST, PUT, PATCH")
		http.Error(w, r.Method+" is not allowed on a GPU", http.StatusMethodNotAllowed)
		return
	}
	var patch json.RawMessage
	dec := json.NewDecoder(r.Body)
	if err := dec.Decode(&patch); err != nil {
		fail(w, fmt.Errorf("the body is not JSON: %w", err))
		return
	}
	if _, err := dec.Token(); err != io.EOF {
		fail(w, errors.New("the body has data after the JSON object"))
		return
	}
	current, ok := s.fleet.Get(i)
	if !ok {
		fail(w, fleet.ErrNotFound)
		return
	}
	patch, err = checkPatch(current, patch)
	if err != nil {
		fail(w, err)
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

// patchable lists the JSON names of a GPU.
var patchable = func() map[string]bool {
	names := map[string]bool{}
	t := reflect.TypeFor[fleet.GPU]()
	for i := range t.NumField() {
		if name, _, _ := strings.Cut(t.Field(i).Tag.Get("json"), ","); name != "" && name != "-" {
			names[name] = true
		}
	}
	return names
}()

// checkPatch refuses what fleet.Patch would take without complaint: a name
// it does not know, a null, a rename, a status change that skips the fault
// actions, and a change to a crashed GPU.
func checkPatch(current fleet.GPU, patch json.RawMessage) (json.RawMessage, error) {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(patch, &fields); err != nil || fields == nil {
		return nil, errors.New("the body must be a JSON object such as {\"temperature_c\": 70}")
	}
	for name, value := range fields {
		switch {
		case !patchable[name]:
			return nil, fmt.Errorf("unknown field %q", name)
		case string(value) == "null":
			return nil, fmt.Errorf("%s cannot be null", name)
		}
	}
	if raw, ok := fields["name"]; ok && !sameValue(raw, current.Name) {
		return nil, errors.New("name is read-only, like the other identity fields")
	}
	if raw, ok := fields["status"]; ok && !sameValue(raw, string(current.Status)) {
		return nil, errors.New("status changes through /api/actions/ACTION?gpu=N, not through a patch")
	}
	if current.Status == fleet.Crashed && len(fields) > 0 {
		return nil, fleet.ErrCrashed
	}
	// The UUID the API shows is the tools' form of the fleet's own.
	if raw, ok := fields["uuid"]; ok && sameValue(raw, smistate.UUID(current.UUID)) {
		delete(fields, "uuid")
		return json.Marshal(fields)
	}
	return patch, nil
}

func sameValue(raw json.RawMessage, current string) bool {
	var v string
	return json.Unmarshal(raw, &v) == nil && v == current
}

func (s *Server) system(w http.ResponseWriter, _ *http.Request) {
	_, sys := s.fleet.All()
	writeJSON(w, sys)
}

func (s *Server) profiles(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, s.fleet.Catalog())
}

// slugs names the profiles for an error message.
func (s *Server) slugs() string {
	var names []string
	for _, p := range s.fleet.Catalog() {
		names = append(names, p.Slug)
	}
	return strings.Join(names, ", ")
}

func (s *Server) switchProfile(w http.ResponseWriter, r *http.Request) {
	slug := r.URL.Query().Get("profile")
	if slug == "" {
		http.Error(w, "the query needs a profile: "+s.slugs(), http.StatusBadRequest)
		return
	}
	gpus, p, ok := s.fleet.Switch(slug)
	if !ok {
		http.Error(w, "no profile "+strconv.Quote(slug)+", there are: "+s.slugs(), http.StatusNotFound)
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
		http.Error(w, "the query needs a GPU and a profile: "+s.slugs(), http.StatusBadRequest)
		return
	}
	gpus, ok := s.fleet.SwitchTray(i, slug)
	if !ok {
		http.Error(w, "no such GPU, or no such profile; there are: "+s.slugs(), http.StatusNotFound)
		return
	}
	for _, g := range gpus {
		delete(s.workloads, g.Index)
	}
	if s.tree != nil {
		cards := fleet.FromProfile(s.tree.Profile(), "")
		for _, g := range gpus {
			if g.Index >= 0 && g.Index < len(cards) {
				if err := s.tree.Apply(&cards[g.Index]); err != nil {
					http.Error(w, "state sync failed: "+err.Error(), http.StatusInternalServerError)
					return
				}
			}
		}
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
	writeJSON(w, map[string]any{"current": current, "available": s.fleet.Modes()})
}

func (s *Server) setPartition(w http.ResponseWriter, r *http.Request) {
	m, ok := s.fleet.SetMode(r.URL.Query().Get("mode"))
	if !ok {
		var names []string
		for _, m := range s.fleet.Modes() {
			names = append(names, m.Name)
		}
		http.Error(w, "?mode= must be one of "+strings.Join(names, ", "), http.StatusBadRequest)
		return
	}
	clear(s.workloads)
	if s.tree != nil {
		cards := fleet.FromProfile(s.tree.Profile(), "")
		for i := range cards {
			if err := s.tree.Apply(&cards[i]); err != nil {
				http.Error(w, "state sync failed: "+err.Error(), http.StatusInternalServerError)
				return
			}
		}
		// The tools read the partitions as the API lists them.
		shown, _ := s.fleet.All()
		if err := smistate.Sync(filepath.Join(s.tree.Root(), "smi"), shown); err != nil {
			http.Error(w, "state sync failed: "+err.Error(), http.StatusInternalServerError)
			return
		}
		if s.OnProfile != nil {
			split, err := profile.Split(s.tree.Profile(), m.Name, m.Slices)
			if err == nil {
				err = s.OnProfile(split)
			}
			if err != nil {
				http.Error(w, "CDI sync failed: "+err.Error(), http.StatusInternalServerError)
				return
			}
		}
	}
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
			if peer.Index != g.Index && peer.Hive != "" && peer.Hive == g.Hive && (peer.Status == fleet.XGMIDown || peer.Status == fleet.Crashed) {
				linksUp = false
			}
		}
		card := fmt.Sprintf(`gpu_id="%d",card_model="%s"`, g.Index, metricLabel(g.Name))
		pci := card + fmt.Sprintf(`,pci_bdf="%s"`, metricLabel(g.BDF))
		for _, m := range []struct {
			name, labels string
			value        int64
		}{
			{"gpu_temperature", pci, int64(g.TempC)},
			{"gpu_power", pci, int64(g.PowerW)},
			{"gpu_gfx_activity", pci, int64(g.Util)},
			{"gpu_used_vram", pci, int64(g.MemUsedMB) << 20},
			{"gpu_total_vram", pci, int64(g.MemTotalMB) << 20},
			{"gpu_clock", card + `,clock_type="gfx"`, int64(g.GFXClockMHz)},
			{"gpu_clock", card + `,clock_type="mem"`, int64(g.MemClockMHz)},
			{"gpu_ecc_uncorrectable", card, int64(g.ECCErrors)},
			{"gpu_power_cap", card, int64(g.PowerCapW)},
			{"gpu_retired_pages", card, int64(g.RetiredPages)},
			{"gpu_throttled", card, int64(bit(g.Throttled))},
			{"gpu_xgmi_link_up", card, int64(bit(linksUp))},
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

// canonical gives a GPU the UUID the SMI library and amd-smi report for it,
// so the API and the tools name a card alike.
func canonical(g *fleet.GPU) { g.UUID = smistate.UUID(g.UUID) }

func writeJSON(w http.ResponseWriter, v any) {
	switch x := v.(type) {
	case fleet.GPU:
		canonical(&x)
		v = x
	case []fleet.GPU:
		x = append([]fleet.GPU(nil), x...)
		for i := range x {
			canonical(&x[i])
		}
		v = x
	case map[string]any:
		if gpus, ok := x["gpus"].([]fleet.GPU); ok {
			x["gpus"] = append([]fleet.GPU(nil), gpus...)
			for i := range x["gpus"].([]fleet.GPU) {
				canonical(&x["gpus"].([]fleet.GPU)[i])
			}
		}
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(v)
}

// Expire ends the leases nobody renewed, and idles their cards. The agent
// calls it on a timer; every request calls it too.
func (s *Server) Expire() { s.fleet.Serialize(s.expire) }

func (s *Server) expire() {
	now := s.now()
	for i, loads := range s.workloads {
		var ended bool
		for id, l := range loads {
			if !now.Before(l.expires) {
				delete(loads, id)
				ended = true
			}
		}
		if !ended {
			continue
		}
		g, ok := s.fleet.Get(i)
		if !ok || g.Status == fleet.Crashed {
			delete(s.workloads, i)
			continue
		}
		var err error
		if len(loads) == 0 {
			delete(s.workloads, i)
			g, err = s.fleet.Unload(i)
		} else {
			util, mem := 0, 0
			for _, l := range loads {
				util, mem = max(util, l.util), max(mem, l.mem)
			}
			g, err = s.fleet.Busy(i, util, mem)
		}
		if err == nil {
			err = s.apply(&g)
		}
		if err != nil {
			log.Printf("warning: expiring a workload of GPU %d: %v", i, err)
		}
	}
}
