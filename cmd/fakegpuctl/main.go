// fakegpuctl drives the fake-gpu control API from a shell.
package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"text/tabwriter"
	"time"
)

const usage = `usage: fakegpuctl [-api URL] list
       fakegpuctl [-api URL] <action> -gpu N [key=value ...]
       fakegpuctl [-api URL] run scenario.yaml
       fakegpuctl [-api URL] exec -gpu N [-heartbeat 10s] [util=90 mem=70] -- command [args ...]

actions: crash recover busy idle overheat ecc-error throttle retire-page xgmi-down
options: busy util=95 mem=70, overheat temp=105, ecc-error count=2, retire-page count=2
Repeating a fault changes nothing; set=0 toggles it like the dashboard does.
The API address defaults to $FAKE_GPU_API or http://localhost:8080.`

func main() { os.Exit(run(os.Args[1:], os.Stdout, os.Stderr)) }

func run(args []string, out, errOut io.Writer) int {
	def := os.Getenv("FAKE_GPU_API")
	if def == "" {
		def = "http://localhost:8080"
	}
	global := flag.NewFlagSet("fakegpuctl", flag.ContinueOnError)
	global.SetOutput(errOut)
	global.Usage = func() { fmt.Fprintln(errOut, usage) }
	api := global.String("api", def, "control API address")
	if err := global.Parse(args); err != nil || global.NArg() == 0 {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		if err == nil {
			global.Usage()
		}
		return 2
	}
	client := &http.Client{Timeout: 10 * time.Second}
	cmd, rest := global.Arg(0), global.Args()[1:]

	if cmd == "run" {
		if len(rest) != 1 {
			fmt.Fprintln(errOut, "fakegpuctl: run needs one scenario file")
			return 2
		}
		if err := runScenario(client, *api, rest[0], out); err != nil {
			fmt.Fprintln(errOut, "fakegpuctl:", err)
			return 1
		}
		return 0
	}

	if cmd == "list" {
		if len(rest) != 0 {
			fmt.Fprintln(errOut, "fakegpuctl: list takes no arguments")
			return 2
		}
		var body struct {
			GPUs []gpu `json:"gpus"`
		}
		if err := call(client, http.MethodGet, *api+"/api/gpus", &body); err != nil {
			fmt.Fprintln(errOut, "fakegpuctl:", err)
			return 1
		}
		w := tabwriter.NewWriter(out, 0, 0, 2, ' ', 0)
		fmt.Fprintln(w, "GPU\tNAME\tSTATUS\tTEMP\tPOWER\tUTIL\tECC\tRETIRED")
		for _, g := range body.GPUs {
			fmt.Fprintf(w, "%d\t%s\t%s\t%d C\t%d W\t%d %%\t%d\t%d\n", g.Index, g.Name, g.Status, g.TemperatureC, g.PowerW, g.UtilizationPct, g.ECCErrors, g.RetiredPages)
		}
		w.Flush()
		return 0
	}

	// For exec, everything after "--" is the command. Cut it off first: the
	// flag package would otherwise swallow the separator.
	var command []string
	if cmd == "exec" {
		for i, arg := range rest {
			if arg == "--" {
				rest, command = rest[:i], rest[i+1:]
				break
			}
		}
	}
	sub := flag.NewFlagSet(cmd, flag.ContinueOnError)
	sub.SetOutput(errOut)
	index := sub.Int("gpu", -1, "GPU index")
	heartbeat := sub.Duration("heartbeat", 10*time.Second, "exec: how often to renew the lease; the agent frees the card after its -lease-ttl without one")
	if err := sub.Parse(rest); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	if cmd == "exec" {
		opts := sub.Args()
		if *index < 0 || len(command) == 0 {
			fmt.Fprintln(errOut, "fakegpuctl: exec needs -gpu N and a command after --")
			return 2
		}
		return runExec(client, *api, *index, *heartbeat, opts, command, errOut)
	}
	query := url.Values{}
	for _, kv := range sub.Args() {
		k, v, ok := strings.Cut(kv, "=")
		if !ok {
			fmt.Fprintf(errOut, "fakegpuctl: %q is not key=value\n", kv)
			return 2
		}
		query.Set(k, v)
	}
	if *index < 0 {
		fmt.Fprintln(errOut, "fakegpuctl: -gpu N is required")
		return 2
	}
	g, err := act(client, *api, cmd, *index, query)
	if err != nil {
		fmt.Fprintln(errOut, "fakegpuctl:", err)
		return 1
	}
	fmt.Fprintf(out, "GPU %d: %s (%d C, %d W, %d %%)\n", g.Index, g.Status, g.TemperatureC, g.PowerW, g.UtilizationPct)
	return 0
}

// faults are the actions the API toggles unless told to set them.
var faults = map[string]bool{"crash": true, "overheat": true, "ecc-error": true, "throttle": true, "retire-page": true, "xgmi-down": true}

// act posts an action. A fault is set, not toggled, unless query says so: the
// result must not depend on what an earlier command left behind.
func act(client *http.Client, api, action string, index int, query url.Values) (g gpu, err error) {
	query.Set("gpu", fmt.Sprint(index))
	if faults[action] && !query.Has("set") {
		query.Set("set", "1")
	}
	err = call(client, http.MethodPost, api+"/api/actions/"+url.PathEscape(action)+"?"+query.Encode(), &g)
	return g, err
}

type gpu struct {
	Index          int    `json:"index"`
	Name           string `json:"name"`
	Status         string `json:"status"`
	TemperatureC   int    `json:"temperature_c"`
	PowerW         int    `json:"power_w"`
	UtilizationPct int    `json:"utilization_pct"`
	ECCErrors      int    `json:"ecc_errors"`
	RetiredPages   int    `json:"retired_pages"`
}

func call(client *http.Client, method, target string, into any) error {
	req, err := http.NewRequest(method, target, nil)
	if err != nil {
		return err
	}
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return fmt.Errorf("reading API response: %w", err)
	}
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("%s: %s", resp.Status, strings.TrimSpace(string(body)))
	}
	return json.Unmarshal(body, into)
}
