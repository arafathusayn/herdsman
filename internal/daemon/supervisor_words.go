package daemon

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"time"
)

// managerError is systemd's user manager that cannot be asked, with the reason for a person.
type managerError struct {
	why   string
	cause error
}

func (e *managerError) Error() string { return fmt.Sprintf("%s (%v)", e.why, e.cause) }
func (e *managerError) Unwrap() error { return e.cause }

// asManagerError is err as a managerError when it says that no manager answered, or nil.
func asManagerError(err error) error {
	text := err.Error()
	switch {
	case errors.Is(err, exec.ErrNotFound) || strings.Contains(text, exec.ErrNotFound.Error()):
		return &managerError{"systemctl was not found, and without it herdsman cannot look after the service", err}
	case !strings.Contains(text, "Failed to connect to"):
		return nil
	case os.Getenv("XDG_RUNTIME_DIR") == "":
		return &managerError{"the systemd user manager could not be reached. XDG_RUNTIME_DIR is not set, as after sudo -u or in cron. Log in as this user and try again", err}
	}
	return &managerError{"the systemd user manager could not be reached. Log in as this user and try again", err}
}

// runItYourself adds the way without a service manager. It is only for a command that wants a
// daemon to run, and only where nothing says that a service or another daemon is there.
func (s *Supervisor) runItYourself(err error) error {
	return fmt.Errorf("%w. When no other daemon runs or starts, you can run it yourself in the foreground: %s. If an earlier herdsman ran here, first make an export with that one, because a start can convert its data for good", err, s.command("run"))
}

// answers asks for the hello once, and shortly.
func (s *Supervisor) answers() (version string, ok bool) {
	c := NewClient(SocketPath(s.PrivateHome), s.Version)
	defer c.Close()
	ctx, cancel := context.WithTimeout(s.context(), time.Second)
	defer cancel()
	h, err := c.Hello(ctx)
	return h.DaemonVersion, err == nil
}

// startedWords say what start saw: the version that answered before it, when one did, whether
// the service manager had the service loaded already, and the version that answers now.
func startedWords(before string, answered bool, now string, loaded bool) string {
	name := func(v string) string {
		if v == "" {
			return "a herdsman that does not say its version"
		}
		return "herdsman " + v
	}
	switch {
	case answered && before == now:
		return name(now) + " was running already"
	case answered:
		return name(before) + " answered before this command, and " + name(now) + " answers now"
	case loaded:
		return name(now) + " answers now; the service manager had its service loaded already"
	}
	return "started " + name(now)
}

// otherVersion says what a person can do when the daemon that answers is of the version v and
// this herdsman is of another one, or "". It never advises a change to an older one, and names
// the same command as status. It looks once, within the time that start has left.
func (s *Supervisor) otherVersion(v string) string {
	look := " Look at it with: " + s.command("status")
	if v == "" {
		return "The daemon does not say its version." + look
	}
	if v == s.Version {
		return ""
	}
	text := fmt.Sprintf("This is herdsman %s, and the daemon is ", s.Version)
	daemon, err1 := ParseVersion(v)
	own, err2 := ParseVersion(s.Version)
	order := compareVersions(own, daemon)
	switch {
	case err1 != nil || err2 != nil || daemon.Devel || own.Devel || order == 0:
		return text + "herdsman " + v + "." + look
	case order < 0:
		return fmt.Sprintf("%sthe newer herdsman %s. To use it, install herdsman %s on PATH.", text, v, v)
	}
	text += "the older herdsman " + v + "."
	found, err := s.look()
	next := s.changeOver(found)
	if err != nil || next == "" {
		return text + look
	}
	return text + " To change to this one, first let running work finish and make an export with the herdsman that runs now, because this one can convert the data for good. Then run: " + next
}

// stillEnabled looks once more after a stop: another command can have enabled the service
// meanwhile. It returns the state in which the service is down and enabled, or "", also when
// there is no answer.
func (s *Supervisor) stillEnabled() string {
	if s.goos() == "darwin" {
		return ""
	}
	out, err := s.query("systemctl", "--user", "show", "-p", "ActiveState", "-p", "UnitFileState", systemdUnit)
	if err != nil {
		return ""
	}
	state, _ := fieldText(out, "ActiveState=")
	enabled, _ := fieldText(out, "UnitFileState=")
	if enabled != "enabled" || state != "inactive" && state != "failed" {
		return ""
	}
	return state
}
