package main

import (
	"cmp"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/mesutoezdil/fake-gpu/pkg/smistate"
	"gopkg.in/yaml.v3"
)

// A scenario is a timed script of faults and checks, for testing whatever
// watches the GPUs: alert rules, remediation controllers, dashboards.
type scenario struct {
	Name  string `yaml:"name"`
	Steps []step `yaml:"steps"`
}

type step struct {
	At     time.Duration     `yaml:"at"` // offset from the start of the run
	GPU    *int              `yaml:"gpu"`
	Do     string            `yaml:"do"`     // an API action; empty for a pure check
	Args   map[string]string `yaml:"args"`   // action options such as util or count
	Expect map[string]string `yaml:"expect"` // field: "<op> value", e.g. temperature_c: ">= 80"
	Files  map[string]string `yaml:"files"`  // path below the state directory, {node} is the GPU's KFD node: "<op> value", "~ text" or "lines N"
	Within time.Duration     `yaml:"within"` // how long expect may take; default 30s
	number int               // place in the file, from 1
}

// loadScenario reads a scenario and refuses anything that would not run or
// check what its author wrote.
func loadScenario(path string) (sc scenario, err error) {
	file, err := os.Open(path)
	if err != nil {
		return sc, err
	}
	defer file.Close()
	d := yaml.NewDecoder(file)
	d.KnownFields(true)
	if err := d.Decode(&sc); err != nil && err != io.EOF {
		return sc, fmt.Errorf("%s: %w", path, err)
	}
	if d.Decode(new(yaml.Node)) != io.EOF {
		return sc, fmt.Errorf("%s: more than one YAML document", path)
	}
	if len(sc.Steps) == 0 {
		return sc, fmt.Errorf("%s: no steps", path)
	}
	for i := range sc.Steps {
		st := &sc.Steps[i]
		st.number = i + 1
		switch {
		case st.GPU == nil:
			return sc, fmt.Errorf("%s: step %d has no gpu", path, st.number)
		case st.Do == "" && len(st.Expect)+len(st.Files) == 0:
			return sc, fmt.Errorf("%s: step %d has no do, expect or files", path, st.number)
		case st.Do == "" && len(st.Args) > 0:
			return sc, fmt.Errorf("%s: step %d has args but no do", path, st.number)
		case st.At < 0 || st.Within < 0:
			return sc, fmt.Errorf("%s: step %d has a negative time", path, st.number)
		}
	}
	return sc, nil
}

func runScenario(client *http.Client, api, path string, out io.Writer) error {
	sc, err := loadScenario(path)
	if err != nil {
		return err
	}
	sort.SliceStable(sc.Steps, func(a, b int) bool { return sc.Steps[a].At < sc.Steps[b].At })
	fmt.Fprintf(out, "scenario: %s (%d steps)\n", sc.Name, len(sc.Steps))

	start := time.Now()
	for _, st := range sc.Steps {
		time.Sleep(time.Until(start.Add(st.At)))
		stamp := fmt.Sprintf("[%6.1fs] gpu %d", time.Since(start).Seconds(), *st.GPU)
		if st.Do != "" {
			query := url.Values{}
			for k, v := range st.Args {
				query.Set(k, v)
			}
			g, err := act(client, api, st.Do, *st.GPU, query)
			if err != nil {
				return fmt.Errorf("step %d (%s): %w", st.number, st.Do, err)
			}
			fmt.Fprintf(out, "%s %s -> %s\n", stamp, st.Do, g.Status)
		}
		if len(st.Expect)+len(st.Files) > 0 {
			if err := await(client, api, st); err != nil {
				return fmt.Errorf("step %d: %w", st.number, err)
			}
			all := map[string]string{}
			for k, v := range st.Expect {
				all[k] = v
			}
			for k, v := range st.Files {
				all[k] = v
			}
			fmt.Fprintf(out, "%s ok: %s\n", stamp, describe(all))
		}
	}
	fmt.Fprintf(out, "scenario passed in %.1fs\n", time.Since(start).Seconds())
	return nil
}

// await polls one GPU until every expectation holds or the deadline passes.
func await(client *http.Client, api string, st step) error {
	gpu, limit := *st.GPU, st.Within
	if limit == 0 {
		limit = 30 * time.Second
	}
	deadline := time.Now().Add(limit)
	var unmet string
	for {
		var state map[string]any
		if err := call(client, http.MethodGet, fmt.Sprintf("%s/api/gpus/%d", api, gpu), &state); err != nil {
			return err
		}
		unmet = ""
		for field, want := range st.Expect {
			got, known := state[field]
			if !known {
				return fmt.Errorf("gpu %d has no field %q", gpu, field)
			}
			ok, err := holds(got, want)
			if err != nil {
				return fmt.Errorf("%s: %w", field, err)
			}
			if !ok {
				unmet = fmt.Sprintf("%s is %v, want %s", field, got, want)
			}
		}
		for path, want := range st.Files {
			if problem := fileHolds(strings.ReplaceAll(path, "{node}", kfdNode(gpu)), want); problem != "" {
				unmet = problem
			}
		}
		if unmet == "" {
			return nil
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("gpu %d after %s: %s", gpu, limit, unmet)
		}
		time.Sleep(200 * time.Millisecond)
	}
}

// holds evaluates "<op> value" against a JSON value. A bare value means ==.
func holds(got any, want string) (bool, error) {
	op, value := "==", strings.TrimSpace(want)
	for _, candidate := range []string{">=", "<=", "==", "!=", ">", "<"} {
		if strings.HasPrefix(value, candidate) {
			op, value = candidate, strings.TrimSpace(value[len(candidate):])
			break
		}
	}
	if n, isNumber := got.(float64); isNumber {
		w, err := strconv.ParseFloat(value, 64)
		if err != nil {
			return false, fmt.Errorf("%q is not a number", value)
		}
		switch op {
		case ">=":
			return n >= w, nil
		case "<=":
			return n <= w, nil
		case ">":
			return n > w, nil
		case "<":
			return n < w, nil
		case "!=":
			return n != w, nil
		}
		return n == w, nil
	}
	text := fmt.Sprint(got)
	switch op {
	case "==":
		return text == value, nil
	case "!=":
		return text != value, nil
	}
	return false, fmt.Errorf("%s needs a number, got %q", op, text)
}

func stateDir() string { return cmp.Or(os.Getenv("FAKE_GPU_STATE_DIR"), "/var/lib/fake-gpu") }

// kfdNode is the number of a GPU's KFD node, which depends on how many CPU
// nodes come first. The agent gives GPU N the gpu_id N+1. Without a match the
// path stays wrong and the check says so.
func kfdNode(gpu int) string {
	const nodes = "sys/class/kfd/kfd/topology/nodes"
	found, _ := filepath.Glob(filepath.Join(stateDir(), nodes, "*"))
	for _, node := range found {
		if id, _ := smistate.ReadIn(stateDir(), filepath.Join(nodes, filepath.Base(node), "gpu_id")); strings.TrimSpace(string(id)) == strconv.Itoa(gpu+1) {
			return filepath.Base(node)
		}
	}
	return "{node}"
}

// fileHolds checks a file the agent rendered, such as a sysfs attribute. It
// only works where the state directory is visible: inside the agent container
// or one that mounts its volume. It returns what is wrong, or "".
func fileHolds(path, want string) string {
	data, err := smistate.ReadIn(stateDir(), path)
	if err != nil {
		return err.Error()
	}
	text := strings.TrimSpace(string(data))
	want = strings.TrimSpace(want)
	switch {
	case strings.HasPrefix(want, "lines "):
		lines := 0
		if text != "" {
			lines = strings.Count(text, "\n") + 1
		}
		if n, err := strconv.Atoi(strings.TrimSpace(want[6:])); err != nil || n != lines {
			return fmt.Sprintf("%s has %d lines, want %s", path, lines, want[6:])
		}
	case strings.HasPrefix(want, "~"):
		if !strings.Contains(text, strings.TrimSpace(want[1:])) {
			return fmt.Sprintf("%s does not contain %q", path, strings.TrimSpace(want[1:]))
		}
	default:
		ok, err := holds(text, want)
		if number, convErr := strconv.ParseFloat(text, 64); convErr == nil {
			ok, err = holds(number, want)
		}
		if err != nil || !ok {
			return fmt.Sprintf("%s is %q, want %s", path, text, want)
		}
	}
	return ""
}

func describe(expect map[string]string) string {
	parts := make([]string, 0, len(expect))
	for field, want := range expect {
		parts = append(parts, field+" "+want)
	}
	sort.Strings(parts)
	return strings.Join(parts, ", ")
}
