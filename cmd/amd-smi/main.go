// amd-smi answers the read commands of AMD's CLI from the files the agent
// renders, so scripts written for the real tool run against the mock. Flags,
// JSON keys and tables follow amdsmi_cli of ROCm 7.0. A value the mock does
// not have is N/A, as the real tool prints it. Under the name rocm-smi it
// answers that tool's show flags.
package main

import (
	"cmp"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
)

func main() { os.Exit(run(os.Args, os.Stdout, os.Stderr)) }

// failure is an error with the code amd-smi reports for it.
type failure struct {
	code int
	text string
}

func (f failure) Error() string { return f.text }

func failf(code int, format string, args ...any) error {
	return failure{code, fmt.Sprintf(format, args...)}
}

func run(args []string, out, errOut io.Writer) int {
	dir := filepath.Join(cmp.Or(os.Getenv("FAKE_GPU_STATE_DIR"), "/var/lib/fake-gpu"), "smi")
	if filepath.Base(args[0]) == "rocm-smi" {
		if err := rocmSMI(dir, args[1:], out); err != nil {
			fmt.Fprintln(errOut, "rocm-smi: error:", err)
			return 2
		}
		return 0
	}
	format := ""
	for _, a := range args[1:] {
		if a = strings.ToLower(a); a == "--json" || a == "--csv" {
			if format != "" && format != a[2:] {
				format = "" // the error about both is plain text
				break
			}
			format = a[2:]
		}
	}
	err := amdSMI(dir, args[1:], out, errOut)
	if err == nil {
		return 0
	}
	f, coded := err.(failure)
	switch {
	case coded && format == "json":
		_ = render(errOut, format, page{json: obj{{"error", f.text}, {"code", f.code}}})
	case coded && format == "csv":
		fmt.Fprintf(errOut, "error,code\n%s, %d\n", f.text, f.code)
	case coded:
		fmt.Fprintf(errOut, "%s Error code: %d\n", f.text, f.code)
	default:
		fmt.Fprintln(errOut, "amd-smi:", err)
	}
	return 1
}

// noGPUs is what the real tool says when it finds no device.
const noGPUs = "Unable to detect any GPU devices, check amdgpu version and module status (sudo modprobe amdgpu)"

// driDir is where the render nodes of the container are.
var driDir = "/dev/dri"

// reachable drops the GPUs whose render node the container was not given, as
// libfakehip does. FAKE_GPU marks a container the NRI plugin prepared;
// elsewhere, on the agent for one, /dev/dri holds every card or none.
func reachable(cards []*card) []*card {
	if os.Getenv("FAKE_GPU") == "" {
		return cards
	}
	return slices.DeleteFunc(slices.Clone(cards), func(c *card) bool {
		_, err := os.Stat(filepath.Join(driDir, fmt.Sprintf("renderD%d", c.RenderMinor)))
		return err != nil
	})
}

// command is one amd-smi subcommand.
type command struct {
	name, alias string
	help        string
	watch       bool
	opts        []opt
	page        func(*request) (page, error)
}

// request is a parsed command line and the GPUs it is about.
type request struct {
	set    map[string][]string
	format string  // json, csv or empty
	cards  []*card // selected
	node   []*card // every one of the node
	stamp  int64   // time of a --watch round, 0 without
}

func (r *request) has(name string) bool { _, ok := r.set[name]; return ok }

// wants reports whether a part of the output is asked for. Naming none of
// them means all.
func (r *request) wants(name string, all []opt) bool {
	return r.has(name) || !slices.ContainsFunc(all, func(o opt) bool { return r.has(o.key()) })
}

// row starts the record of a GPU.
func (r *request) row(c *card, rest ...obj) obj {
	o := obj{{"gpu", c.Index}}
	if r.stamp != 0 {
		o = append(o, pair{"timestamp", r.stamp})
	}
	return append(o, slices.Concat(rest...)...)
}

var modifiers = []opt{
	{name: "json", help: "Print JSON"},
	{name: "csv", help: "Print CSV"},
	{name: "file", args: one, help: "Append the output to this file, or to a new one in this directory"},
	{name: "loglevel", args: one, help: "Accepted and ignored"},
	{name: "help", short: 'h', help: "Show this help"},
}

var gpuOption = opt{name: "gpu", short: 'g', args: many, help: "GPUs by index, BDF or UUID, or all"}

var watchOptions = []opt{
	{name: "watch", short: 'w', args: one, help: "Repeat every so many seconds"},
	{name: "watch_time", short: 'W', args: one, help: "Stop repeating after so many seconds"},
	{name: "iterations", short: 'i', args: one, help: "Stop after so many rounds"},
}

// writes are commands of the real tool that change or follow the driver.
var writes = []string{"set", "reset", "event", "profile", "ras"}

// commandFirst moves the options that may come before the command, as
// "amd-smi --json static" has them, behind it.
func commandFirst(args []string) []string {
	var before []string
	i := 0
	for ; i < len(args); i++ {
		name, _, glued := strings.Cut(strings.ToLower(args[i]), "=")
		if name != "--json" && name != "--csv" && name != "--file" && name != "--loglevel" {
			break
		}
		before = append(before, args[i])
		if (name == "--file" || name == "--loglevel") && !glued && i+1 < len(args) {
			i++
			before = append(before, args[i])
		}
	}
	if i < len(args) && !strings.HasPrefix(args[i], "-") {
		return slices.Concat(args[i:i+1], before, args[i+1:])
	}
	return slices.Concat(before, args[i:])
}

func amdSMI(dir string, args []string, out, errOut io.Writer) error {
	name := "default"
	args = commandFirst(args)
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") || len(args) > 0 && slices.Contains([]string{"-h", "--help", "-V", "--version"}, args[0]) {
		name, args = args[0], args[1:]
		if !strings.HasPrefix(name, "-") {
			name = strings.ToLower(name)
		}
	}
	switch name {
	case "-h", "--help":
		return usage(out)
	case "-V", "--version":
		name = "version"
	}
	if slices.Contains(writes, name) {
		return failf(-7, "Command '%s' is not supported on the system. Run '--help' for more info.", name)
	}
	i := slices.IndexFunc(commands, func(c command) bool { return name == c.name || name == c.alias })
	if i < 0 {
		return failf(-10, "AMD-SMI Command '%s' is invalid. Must receive valid AMD-SMI Command first. Run 'amd-smi -h' for more info.", name)
	}
	cmd := commands[i]
	opts := slices.Concat(cmd.opts, modifiers)
	if cmd.name != "version" && cmd.name != "default" {
		opts = append(opts, gpuOption)
	}
	if cmd.watch {
		opts = append(opts, watchOptions...)
	}
	set, err := parse("amd-smi "+name, opts, args)
	if err != nil {
		return err
	}
	r := &request{set: set}
	if r.has("help") {
		fmt.Fprintf(out, "usage: amd-smi %s [options]\n\n%s\n\n", name, cmd.help)
		return describe(out, opts)
	}
	switch {
	case r.has("json") && r.has("csv"):
		return failf(-2, "Parameter '--csv' is invalid. Run 'amd-smi %s -h' for more info.", name)
	case r.has("json"):
		r.format = "json"
	case r.has("csv"):
		r.format = "csv"
	}
	wait, rounds, end, err := watching(r, name)
	if err != nil {
		return err
	}
	refresh := func() error {
		// The version is worth printing without a running agent.
		if r.node, err = load(dir); cmd.name == "version" {
			r.cards = r.node
			return nil
		} else if err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				return failf(-1, "%s", noGPUs)
			}
			return failf(-1, "Unable to read the mock GPU state in %s: %v", dir, err)
		}
		r.node = reachable(r.node)
		if len(r.node) == 0 {
			return failf(-1, "%s", noGPUs)
		}
		if r.cards, err = pick(r.node, set["gpu"], name); err != nil {
			return err
		}
		if cmd.name == "list" || cmd.name == "default" {
			return unusable(r.cards, false)
		}
		return unusable(r.cards, len(set["gpu"]) > 0)
	}
	if err := refresh(); err != nil {
		return err
	}
	if r.has("file") {
		f, err := output(set["file"][0], r.format)
		if err != nil {
			return failf(-4, "Path '%s' cannot be found.", set["file"][0])
		}
		defer f.Close()
		out = f
	}
	if wait > 0 {
		fmt.Fprintln(errOut, "'CTRL' + 'C' to stop watching output:")
	}
	for n := 1; ; n++ {
		if wait > 0 {
			r.stamp = time.Now().Unix()
		}
		p, err := cmd.page(r)
		if err != nil {
			return err
		}
		if err := render(out, r.format, p); err != nil {
			return err
		}
		if n == rounds || !end.IsZero() && !time.Now().Add(wait).Before(end) {
			return nil
		}
		time.Sleep(wait)
		if err := refresh(); err != nil {
			return err
		}
	}
}

// output opens the file of --file. A directory gets a new file.
func output(path, format string) (*os.File, error) {
	if info, err := os.Stat(path); err == nil && info.IsDir() {
		ext := format
		if ext == "" {
			ext = "txt"
		}
		path = filepath.Join(path, fmt.Sprintf("%d-amdsmi-output.%s", time.Now().Unix(), ext))
	}
	return os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
}

// maxWatchSeconds keeps -w and -W, in seconds, from overflowing a Duration.
const maxWatchSeconds = math.MaxInt32

// watching reads -w, -W and -i. Without -w there is one round.
func watching(r *request, command string) (wait time.Duration, rounds int, end time.Time, err error) {
	var n [3]int
	for i, o := range watchOptions {
		v, ok := r.set[o.name]
		if !ok {
			continue
		}
		if n[i], err = strconv.Atoi(v[0]); err != nil || n[i] <= 0 || i < 2 && n[i] > maxWatchSeconds {
			return 0, 0, end, failf(-5, "Value '%s' is not of valid type or format. Run 'amd-smi %s -h' for more info.", v[0], command)
		}
		if n[0] == 0 {
			return 0, 0, end, failf(-2, "Parameter '--%s' is invalid without --watch. Run 'amd-smi %s -h' for more info.", o.name, command)
		}
	}
	if n[0] == 0 {
		return 0, 1, end, nil
	}
	if n[1] > 0 {
		end = time.Now().Add(time.Duration(n[1]) * time.Second)
	}
	return time.Duration(n[0]) * time.Second, n[2], end, nil
}

func usage(out io.Writer) error {
	fmt.Fprint(out, "usage: amd-smi [command] [options]\n\nReads the GPUs that fake-gpu mocks.\n\n")
	for _, c := range commands {
		if c.name != "default" {
			fmt.Fprintf(out, "    %-12s %s\n", c.name, c.help)
		}
	}
	_, err := fmt.Fprintln(out, "\nOptions of a command: amd-smi [command] -h")
	return err
}
