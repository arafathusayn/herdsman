package daemon

import (
	"cmp"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/arafathusayn/herdsman/internal/daemon/store"
	"github.com/arafathusayn/herdsman/internal/statedir"
)

// Advice is what a command says about a daemon that it only asked. About one that runs, or whose
// state is not sure, it names status alone, which judges the daemon and the service. Only for one
// that is not there does the service file decide. The zero Advice names no command: it is for a
// folder that is not known.
type Advice struct {
	s   *Supervisor
	dir statedir.Dir
}

// Advice is for the daemon of the folder that option, or else the environment, names.
func (a *AdminEnv) Advice(option string) Advice {
	dir, err := statedir.Resolve(option, a.env)
	home, homeErr := os.UserHomeDir()
	if err != nil || homeErr != nil {
		return Advice{}
	}
	return Advice{a.supervisor(home, dir.Root, option), dir}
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

// SignIn is the sign-in for this folder, as a person types it.
func (a Advice) SignIn() string { return a.cloud("login --url <url>") }

// SignInAt is SignIn at this address. It comes from outside, so it is quoted for the shell.
func (a Advice) SignInAt(address string) string {
	return a.cloud("login --url " + shellWord(address))
}

// SignOut is the sign-out for this folder. In another one it would be about somebody else.
func (a Advice) SignOut() string { return a.cloud("logout") }

// cloud is a command about the sign-in at a Cloud. The sign-in can start a daemon, so a copy of it
// must not reach another folder. It has no --private-home, so a variable names the folder.
func (a Advice) cloud(rest string) string {
	command := a.Program() + " cloud " + rest
	switch {
	case a.s == nil || a.s.Plain != "" && a.Usual():
		return command
	case a.dir.Overridden:
		return statedir.Env + "=" + shellWord(a.dir.Root) + " " + command
	}
	return a.s.noState() + statedir.PrivateHomeEnv + "=" + shellWord(a.dir.Root) + " " + command
}

// Look is what, and how to look at the daemon.
func (a Advice) Look(what string) string {
	if a.s == nil {
		return what
	}
	return strings.TrimSuffix(what, ".") + ". " + a.s.lookHere()
}

// Missing is what, and the way to a daemon, for one that is not there. The command that asked
// for it can have looked at another socket than the one of this folder. warned is for a what that
// already says to make an export first.
func (a Advice) Missing(what, socket string, warned bool) string {
	if a.s == nil || socket != SocketPath(a.dir.Root) {
		return what
	}
	p := a.start()
	if warned {
		p = p.warned()
	}
	return what + ". " + a.s.say(p)
}

// NotStarted is in each text of Unasked.
const NotStarted = "and this command does not start it"

// Unasked is why a command must not start the daemon of this folder by itself, or nil when that
// surely converts nothing. A state folder has no service to start. A person can still start it by
// name, but cannot take a conversion back. Each command has a line of its own in it.
func (a Advice) Unasked() error {
	if a.s == nil {
		return nil // The start itself says what is wrong with the folder.
	}
	a.s.rows = true
	defer func() { a.s.rows = false }()
	socket := SocketPath(a.dir.Root)
	what := "the daemon is not running (socket " + socket + "), " + NotStarted
	err := convertsNothing(a.dir.Root)
	switch {
	case err == nil && !a.dir.Overridden:
		return nil
	case err == nil:
	case errors.Is(err, store.ErrSchemaNewer):
		return fmt.Errorf("%s, because the data is from a newer herdsman: %w", what, err)
	case !errors.Is(err, store.ErrSchemaOlder):
		// The reader's own hint is the very start that is not sure here.
		what += ", because it is not sure that the data is of this version: " + strings.TrimSuffix(err.Error(), " (start the daemon)")
	}
	return errors.New(a.Missing(what, socket, false))
}

// Unread is err for a person when a command without a daemon could not read the agents on record,
// and err itself in every other case. Unless the data is surely newer, a start can convert it. A
// daemon that is there, or can be, has read it, so its status says more.
func (a Advice) Unread(err error) error {
	if a.s == nil || !errors.Is(err, ErrAgentsUnread) || errors.Is(err, store.ErrSchemaNewer) {
		return err
	}
	// The reader's own hint is a start without a word about an export.
	what, socket := strings.TrimSuffix(err.Error(), " (start the daemon)"), SocketPath(a.dir.Root)
	if errors.Is(err, store.ErrSchemaOlder) {
		what = ErrAgentsUnread.Error() + ", because the data is from an earlier herdsman"
	}
	conn, down := net.DialTimeout("unix", socket, time.Second)
	if down == nil {
		conn.Close()
	}
	// Only these say that nobody listens. A socket that is silent or not ours can have a daemon.
	if !errors.Is(down, syscall.ENOENT) && !errors.Is(down, syscall.ECONNREFUSED) {
		return errors.New(a.Look(what))
	}
	return errors.New(a.Missing(what+". The daemon is not running (socket "+socket+")", socket, false))
}

// Preview is why StartUnasked would refuse, as far as a look can tell that changes nothing, or
// nil. A daemon that somebody else starts is waited for, so then the service is not judged.
func (a Advice) Preview() error {
	if err := a.Unasked(); err != nil || a.s == nil {
		return err
	}
	a.s.rows = true
	defer func() { a.s.rows = false }()
	a.s.begin()
	by, err := a.s.taken()
	if err == nil && by == "" {
		var installed bool
		if installed, err = a.s.ownUnit(); err == nil && !installed {
			err = a.s.notInstalled()
		}
	}
	if err == nil || errors.Is(err, errNewFile) {
		return nil
	}
	return fmt.Errorf("the daemon is not running (socket %s), %s: %w", SocketPath(a.dir.Root), NotStarted, err)
}

// Commands are status, the command for a daemon that is not there, and what to know before that.
func (a Advice) Commands() (status, start, note string) {
	if a.s == nil {
		return "", "", ""
	}
	p, status := a.start(), a.s.command("status")
	// The note stands before the command, so "It" has nothing to stand for yet.
	return status, cmp.Or(p.command, status), sentences(p.why, p.before, strings.Replace(p.warning, "It ", "The command ", 1))
}

func (a Advice) start() way {
	// The lock of the account says nothing about the daemon of a state folder.
	if !a.dir.Overridden {
		folder, err := otherDaemon(a.s.Home, a.dir.Root)
		switch {
		case err != nil:
			return way{why: "But " + err.Error()}
		case folder != "":
			return way{why: "But the running daemon uses " + folder, lead: "Look at it with", command: a.s.commandFor(folder, "status")}
		}
	}
	// The one service of an account is not for these folders unless it is there already.
	if _, err := os.Lstat(a.s.UnitPath()); a.dir.Overridden || !a.Usual() && errors.Is(err, os.ErrNotExist) {
		return a.s.byHand(a.s.PrivateHome, "No service runs the daemon of this folder, so it needs a terminal of its own, with the same environment", "To start it there")
	}
	if this, _ := a.s.installedUnit().runs(a.s.Binary, a.s.PrivateHome); this {
		a.s.begin()
		return a.s.loadedAdvice() // A drop-in can name another folder.
	}
	return a.s.serviceAdvice("start")
}

// Explain is the text of err for a person. Nothing else about err is different.
func (a Advice) Explain(err error) string {
	if e, ok := AsAPIError(err); ok {
		if strings.HasPrefix(e.Code, "version_") && e.Update != "client" {
			return a.Look(e.Message)
		}
		return e.Message
	}
	if down, missing := notRunning(err); missing {
		return a.Missing("the daemon is not running (socket "+down.Socket+")", down.Socket, false)
	}
	if IsDown(err) {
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
