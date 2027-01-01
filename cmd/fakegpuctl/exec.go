package main

import (
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// runExec runs a command and keeps one card busy for exactly as long as it
// runs, so work that really happens on the CPU (a HIP-CPU build of a kernel,
// a stand-in for a training job) shows up as GPU load. It returns the
// command's exit code.
func runExec(client *http.Client, api string, index int, heartbeat time.Duration, opts, command []string, errOut io.Writer) (code int) {
	query := url.Values{"gpu": {strconv.Itoa(index)}}
	lease := make([]byte, 16)
	if _, err := rand.Read(lease); err != nil {
		fmt.Fprintln(errOut, "fakegpuctl:", err)
		return 1
	}
	query.Set("lease", fmt.Sprintf("%x", lease))
	for _, kv := range opts {
		k, v, ok := strings.Cut(kv, "=")
		if !ok || (k != "util" && k != "mem") {
			fmt.Fprintf(errOut, "fakegpuctl: %q must be util=N or mem=N\n", kv)
			return 2
		}
		query.Set(k, v)
	}
	// Catch every signal that would end this process and leave the card busy.
	signals := make(chan os.Signal, 1)
	signal.Notify(signals, syscall.SIGINT, syscall.SIGTERM, syscall.SIGHUP, syscall.SIGQUIT)
	defer signal.Stop(signals)
	var g gpu
	if err := call(client, http.MethodPost, api+"/api/workloads/start?"+query.Encode(), &g); err != nil {
		fmt.Fprintln(errOut, "fakegpuctl:", err)
		return 1
	}
	// Whatever happens to the command, its load ends with it.
	defer func() {
		if err := call(client, http.MethodPost, api+"/api/workloads/idle?"+query.Encode(), &g); err != nil {
			fmt.Fprintln(errOut, "fakegpuctl: restoring idle:", err)
			if code == 0 {
				code = 1
			}
		}
	}()

	select {
	case s := <-signals: // before there was a command to pass it to
		return 128 + int(s.(syscall.Signal))
	default:
	}
	cmd := exec.Command(command[0], command[1:]...)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	if err := cmd.Start(); err != nil {
		fmt.Fprintln(errOut, "fakegpuctl:", err)
		if errors.Is(err, os.ErrPermission) {
			return 126 // as a shell does
		}
		return 127
	}
	done := make(chan struct{})
	defer close(done)
	if heartbeat > 0 {
		// The agent frees the card when the renewals stop, as when this
		// process is killed and cannot end its lease.
		go func() {
			tick := time.NewTicker(heartbeat)
			defer tick.Stop()
			for {
				select {
				case <-tick.C:
					var g gpu
					call(client, http.MethodPost, api+"/api/workloads/renew?"+query.Encode(), &g)
				case <-done:
					return
				}
			}
		}()
	}
	go func() {
		for {
			select {
			case s := <-signals:
				// A terminal sends Ctrl-C and Ctrl-\ to the command itself.
				if s != syscall.SIGINT && s != syscall.SIGQUIT || !onTerminal() {
					cmd.Process.Signal(s)
				}
			case <-done:
				return
			}
		}
	}()

	err := cmd.Wait()
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		if code := exit.ExitCode(); code >= 0 {
			return code
		}
		return 128 + int(exit.Sys().(syscall.WaitStatus).Signal()) // killed by a signal
	}
	if err != nil {
		fmt.Fprintln(errOut, "fakegpuctl:", err)
		return 1
	}
	return 0
}

// onTerminal reports whether this process has a controlling terminal.
func onTerminal() bool {
	tty, err := os.Open("/dev/tty")
	if err != nil {
		return false
	}
	tty.Close()
	return true
}
