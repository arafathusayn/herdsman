package main

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"github.com/arafathusayn/herdsman/internal/herdr"
	"github.com/arafathusayn/herdsman/internal/settings"
	"github.com/arafathusayn/herdsman/internal/status"
	"github.com/arafathusayn/herdsman/internal/watchdog"
)

func init() {
	register(command{name: "status", summary: "Print a health snapshot of every agent in HERDSMAN_STATUS_SPECS and of the machine.", help: statusHelp, run: runStatus})
}

// herdrClient is the client of the herdr session the commands talk to;
// tests point HERDR_SOCKET_PATH at a fake server.
func herdrClient() *herdr.Client {
	sock, err := herdr.SocketPath("")
	if err != nil {
		return herdr.New("")
	}
	return herdr.New(sock)
}

// statusLimit reads LIMIT_MIN strictly (A25): unset or empty is 30; a
// whole number of minutes from 0, read as test reads it and printed as
// written; anything else is an error.
func statusLimit() (int, string, error) {
	v := os.Getenv("LIMIT_MIN")
	n, err := settings.Int("LIMIT_MIN", v, 30, 0, 1<<30)
	if v == "" {
		v = "30"
	}
	return int(n), v, err
}

// statusSnapshot writes the snapshot of HERDSMAN_STATUS_SPECS; its callers
// have checked LIMIT_MIN.
func statusSnapshot(ctx context.Context, w io.Writer, specs string) {
	limit, label, _ := statusLimit()
	status.Write(ctx, w, status.Options{Specs: status.ParseSpecs(specs), LimitMin: limit, LimitLabel: label, Client: herdrClient(), Now: now(), Machine: status.ReadMachine()})
}

// watchdogFlags reads the flags that watched commands keep. It is nil unless
// HERDSMAN_WATCHDOG is on for this command too, because the flags are a beta.
func watchdogFlags() func() []string {
	mode, err := watchdog.ParseMode(os.Getenv("HERDSMAN_WATCHDOG"))
	if err != nil || mode == watchdog.ModeOff {
		return nil
	}
	return func() []string { return watchdog.ReadFlags(watchdog.ResolveDir(os.Getenv, "")) }
}

func printWatchdogFlags(w io.Writer, flags []string) {
	if len(flags) == 0 {
		return
	}
	fmt.Fprintln(w, "== watchdog")
	for _, f := range flags {
		fmt.Fprintf(w, "   <-- %s\n", strings.TrimPrefix(f, "watchdog "))
	}
}

func runStatus(args []string, _ io.Reader, stdout, stderr io.Writer) int {
	args, asJSON := takeJSON(args)
	if len(args) == 2 && args[0] == "--route" {
		return runRouteStatus(args[1], asJSON, stdout, stderr)
	}
	if len(args) > 0 {
		fmt.Fprintln(stderr, "usage: herdsman status [--route <route>] (without --route, set HERDSMAN_STATUS_SPECS)")
		return 2
	}
	specs := os.Getenv("HERDSMAN_STATUS_SPECS")
	if specs == "" {
		fmt.Fprintf(stderr, "herdsman status: %v\n", settings.Missing("HERDSMAN_STATUS_SPECS"))
		return settings.ExitInvalid
	}
	if _, _, err := statusLimit(); err != nil {
		fmt.Fprintf(stderr, "herdsman status: %v\n", err)
		return settings.ExitInvalid
	}
	if _, ok := watchdogMode(stderr); !ok {
		return settings.ExitInvalid
	}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	var flags []string
	if read := watchdogFlags(); read != nil {
		if flags = read(); len(flags) > 0 {
			fmt.Fprintln(stderr, watchdog.Notice)
		}
	}
	if asJSON {
		var b bytes.Buffer
		statusSnapshot(ctx, &b, specs)
		_, _ = stdout.Write(statusJSON(b.String(), flags))
		return 0
	}
	statusSnapshot(ctx, stdout, specs)
	printWatchdogFlags(stdout, flags)
	return 0
}
