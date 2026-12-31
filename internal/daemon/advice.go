package daemon

import (
	"errors"
	"os"
	"path/filepath"
	"strings"

	"github.com/arafathusayn/herdsman/internal/statedir"
	"github.com/arafathusayn/herdsman/sdk/rpc"
)

// Advice is what a command says about a daemon that it only asked. About one that runs, or whose
// state is not sure, it names status alone, which judges the daemon and the service. Only for one
// that is not there does the service file decide. The zero Advice names no command: it is for a
// folder that is not known.
type Advice struct {
	s   *Supervisor
	dir statedir.Dir
	env func(string) string
}

// Advice is for the daemon of the folder that option, or else the environment, names.
func (a *AdminEnv) Advice(option string) Advice {
	dir, err := statedir.Resolve(option, a.env)
	home, homeErr := os.UserHomeDir()
	if err != nil || homeErr != nil {
		return Advice{}
	}
	return Advice{a.supervisor(home, dir.Root), dir, a.env}
}

// Usual reports whether this is the usual folder, the only one whose daemon a sign-in starts.
func (a Advice) Usual() bool {
	return a.s != nil && !a.dir.Overridden && filepath.Clean(a.dir.Root) == filepath.Join(a.s.Home, ".herdsman-private")
}

// Program is the word that starts this herdsman in a shell.
func (a Advice) Program() string {
	if a.s == nil {
		return "herdsman"
	}
	return programWord(a.s.Binary, a.s.OnPath)
}

// Look is what, and how to look at the daemon.
func (a Advice) Look(what string) string {
	if a.s == nil {
		return what
	}
	return strings.TrimSuffix(what, ".") + ". " + a.s.lookHere()
}

// Missing is what, and the way to a daemon, for one that is not there. The command that asked
// for it can have looked at another socket than the one of this folder.
func (a Advice) Missing(what, socket string) string {
	if a.s == nil || socket != SocketPath(a.dir.Root) {
		return what
	}
	return what + ". " + a.start().String()
}

// Commands are status, the command for a daemon that is not there, and what to know before that.
func (a Advice) Commands() (status, start, note string) {
	if a.s == nil {
		return "", "", ""
	}
	p := a.start()
	note = p.why
	if p.warning != "" {
		note += ". " + p.warning
	}
	return a.s.command("status"), p.command, note
}

func (a Advice) start() way {
	other := OtherHome(func(name string) string {
		if name == "HERDSMAN_PRIVATE_HOME" {
			return a.dir.Root
		}
		return a.env(name)
	})
	if other != "" {
		return way{why: "But " + other, lead: "Look at the daemon with", command: a.s.command("status")}
	}
	// The one service of an account is not for these folders unless it is there already.
	if _, err := os.Lstat(a.s.UnitPath()); a.dir.Overridden || !a.Usual() && errors.Is(err, os.ErrNotExist) {
		return way{why: "No service runs the daemon of this folder, so it needs a terminal of its own, with the same environment", lead: "To start it there", command: a.s.command("run")}
	}
	return a.s.serviceWay("start")
}

// Explain is the text of err for a person. Nothing else about err is different.
func (a Advice) Explain(err error) string {
	if e, ok := AsAPIError(err); ok {
		if strings.HasPrefix(e.Code, "version_") && e.Update != "client" {
			return a.Look(e.Message)
		}
		return e.Message
	}
	silent, isDown := errors.AsType[*DownError](err)
	cause := err
	if isDown {
		cause = silent.Err
	}
	if down, missing := errors.AsType[*rpc.NotRunningError](cause); missing {
		return a.Missing("the daemon is not running (socket "+down.Socket+")", down.Socket)
	}
	if isDown {
		return a.Look(err.Error())
	}
	return err.Error()
}

// explained is e with the text for a person.
func (a Advice) explained(e *APIError) *APIError {
	told := *e
	told.Message = a.Explain(e)
	return &told
}
