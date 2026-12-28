package main

import (
	"context"
	"errors"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"sync"
	"syscall"

	"github.com/arafathusayn/herdsman/internal/daemon"
	"github.com/arafathusayn/herdsman/internal/inbox"
	"github.com/arafathusayn/herdsman/internal/message"
	"github.com/arafathusayn/herdsman/internal/routedb"
	"github.com/arafathusayn/herdsman/internal/secrets"
	"github.com/arafathusayn/herdsman/internal/sys"
	"github.com/arafathusayn/herdsman/internal/watchdog"
)

func init() {
	register(command{name: "message", summary: "The adjutant message channel: message status|wait|read|release|ack|send|hold|unhold, and enroll|register|courier|card-watch|resume-goal|authority|leak-gate.", help: message.Help, ownHelp: true, subHelp: messageSubHelp(), run: runMessage})
}

// executable is the running binary, links resolved, for the binary setup proof.
func executable() string {
	p, err := os.Executable()
	if err != nil {
		return ""
	}
	if r, err := filepath.EvalSymlinks(p); err == nil {
		return r
	}
	return p
}

// fileOnly are the message commands that stay file-mode programs: the
// script services and the local leak check (6.2).
var fileOnly = map[string]bool{"register": true, "courier": true, "card-watch": true, "resume-goal": true, "leak-gate": true}

// daemonPath picks the daemon path of a message command (design 12.1):
// the daemon serves the action and the route's inbox is owned by the
// daemon (its state/owner.json says so, or is present and refused). The inbox is the route's entry
// in routes.json (the route from --route or HERDSMAN_ROUTE), else
// HERDSMAN_INBOX, whose route is then found in routes.json. enroll always
// takes the daemon path. It returns the arguments without --route and
// --json.
func daemonPath(args []string, getenv func(string) string) (route string, rest []string, json, ok bool) {
	for i := 0; i < len(args); i++ {
		switch {
		case args[i] == "--json":
			json = true
		case args[i] == "--route" && i+1 < len(args):
			route = args[i+1]
			i++
		default:
			rest = append(rest, args[i])
		}
	}
	if route == "" {
		route = getenv("HERDSMAN_ROUTE")
	}
	if len(rest) > 0 && rest[0] == "enroll" {
		return route, rest, json, true
	}
	// resume-goal stays a file-mode program on a file inbox; on a
	// daemon-owned inbox (every herdr-core route's) the daemon serves it.
	if len(rest) > 0 && fileOnly[rest[0]] && rest[0] != "resume-goal" {
		return route, rest, json, false
	}
	var routes daemon.RoutesFile
	if ph, err := routedb.PrivateHome("", getenv); err == nil {
		routes, _ = daemon.ReadRoutes(ph)
	}
	// A route missing from this private home's registry may be served by
	// a daemon of another private home: its daemon-owned HERDSMAN_INBOX
	// still selects the daemon path, whose discovery names that home (3.6).
	dir := routes.Routes[route].Inbox
	if dir == "" {
		dir = getenv("HERDSMAN_INBOX")
		for name, e := range routes.Routes {
			if route == "" && dir != "" && e.Inbox == dir {
				route = name
			}
		}
	}
	if route != "" && dir == "" {
		// No inbox to judge by: a live daemon of another private home
		// takes the daemon path, whose discovery names that home (3.6,
		// 6.2: parties need no HERDSMAN_INBOX).
		return route, rest, json, daemon.OtherHome(getenv) != ""
	}
	return route, rest, json, route != "" && (inbox.DaemonOwned(dir) || ownerRecordPresent(dir))
}

// ownerRecordPresent reports an inbox with any entry at state/owner.json.
// Only an absent record means file mode: a record that is present but
// malformed, has a duplicate key or names no daemon takes the daemon
// path, whose reader refuses it (owner-refused) and reads nothing, so the
// file reader never shows that inbox.
func ownerRecordPresent(dir string) bool {
	_, err := os.Lstat(filepath.Join(dir, "state", "owner.json"))
	return !errors.Is(err, os.ErrNotExist)
}

// messageSubHelp is each action's `herdsman message <action> --help`.
func messageSubHelp() map[string]string {
	h := map[string]string{"enroll": daemon.EnrollHelp}
	for _, a := range []string{"status", "wait", "read", "release", "ack", "send", "hold", "unhold", "register", "courier", "card-watch", "resume-goal", "authority", "leak-gate"} {
		h[a] = message.SubHelp(a)
	}
	return h
}

func messageWatchdogKey(rest []string, daemon bool) (string, bool) {
	if len(rest) == 0 {
		return "", false
	}
	switch rest[0] {
	case "wait":
		if daemon {
			return "message wait daemon", true
		}
		return "message wait", true
	case "courier":
		return "message courier", true
	case "card-watch":
		return "message card-watch", true
	}
	return "", false
}

func messageSignalExit(s os.Signal, release, stop func()) int {
	release()
	if stop != nil {
		stop()
	}
	return 128 + int(s.(syscall.Signal))
}

func runMessage(args []string, _ io.Reader, stdout, stderr io.Writer) int {
	route, rest, asJSON, ok := daemonPath(args, os.Getenv)
	key, monitored := messageWatchdogKey(rest, ok)
	monitored = monitored && !hasHelpArg(args)
	if ok {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		if monitored {
			wd, code := startWatchdog(ctx, key, "idle", "", os.Getenv, stderr, func() <-chan struct{} { cancel(); return nil }, false)
			if code != 0 {
				return code
			}
			defer wd.Finish()
		}
		return daemon.RunMessage(&daemon.MessageEnv{Getenv: os.Getenv, Stdout: stdout, Stderr: stderr,
			Version: daemonVersion(), JSON: asJSON, Route: route, Ctx: ctx}, rest)
	}
	e := &message.Env{Getenv: os.Getenv, Stdout: stdout, Stderr: stderr, Client: herdrClient(), Executable: executable()}
	var wd *watchdog.Handle
	releaseDone := make(chan struct{})
	var releaseOnce sync.Once
	release := func() {
		e.Release()
		releaseOnce.Do(func() { close(releaseDone) })
	}
	if monitored {
		h, code := startWatchdog(context.Background(), key, "idle", "", os.Getenv, stderr, func() <-chan struct{} {
			release()
			return releaseDone
		}, false)
		if code != 0 {
			return code
		}
		wd = h
		defer wd.Finish()
	}
	// As the scripts' traps: an interrupted command frees its locks, removes
	// what it staged and exits 130, 143 or 129. A second signal ends it at
	// once. During a watchdog exit the watchdog owns the exit and code 76.
	sigs := make(chan os.Signal, 1)
	sys.Notify(sigs, os.Interrupt, syscall.SIGTERM, syscall.SIGHUP)
	defer close(sigs)
	defer signal.Stop(sigs)
	interrupted := make(chan struct{})
	go func() {
		s, ok := <-sigs
		if !ok {
			return
		}
		if wd != nil && wd.ExitRequested() {
			release()
			return
		}
		signal.Stop(sigs)
		close(interrupted)
		var stop func()
		if wd != nil {
			stop = wd.Finish
		}
		code := messageSignalExit(s, release, stop)
		secrets.CloseForExit(nil, stdout, stderr)
		os.Exit(code)
	}()
	code := e.Main(args)
	select {
	case <-interrupted:
		select {} // the signal's exit code, not that of the command it cut off
	default:
		return code
	}
}
