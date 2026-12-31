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
func runItYourself(err error) error {
	return fmt.Errorf("%w. When no other daemon runs or starts, you can run it yourself in the foreground: herdsman daemon run. If an earlier herdsman ran here, first make an export with that one, because a start can convert its data for good", err)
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
// the service manager had the service already, and the version that answers now.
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
		return name(now) + " answers now; its service was running or starting already"
	}
	return "started " + name(now)
}

// otherVersion says what a person can do when the daemon that answers is of the version v and
// this herdsman is of another one, or "". It never advises a change to an older one, and names
// the same command as status.
func (s *Supervisor) otherVersion(v string) string {
	const look = " Look at it with: herdsman daemon status"
	if v == "" {
		return "The daemon does not say its version." + look
	}
	if v == s.Version {
		return ""
	}
	daemon, err1 := ParseVersion(v)
	own, err2 := ParseVersion(s.Version)
	if err1 != nil || err2 != nil || daemon.Devel || own.Devel {
		return fmt.Sprintf("This is herdsman %s, and the daemon is herdsman %s.%s", s.Version, v, look)
	}
	if compareVersions(own, daemon) < 0 {
		return fmt.Sprintf("This is herdsman %s, and the daemon is the newer herdsman %s. To use it, install herdsman %s on PATH.", s.Version, v, v)
	}
	text := fmt.Sprintf("This is herdsman %s, and the daemon is the older herdsman %s.", s.Version, v)
	found, err := s.look()
	if err != nil || !found.held || found.manual() || s.restartRefusal() != nil {
		return text + look
	}
	text += " To change to this one, first let running work finish and make an export with the herdsman that runs now, because this one can convert the data for good. Then run: herdsman daemon "
	if s.startsAnother() {
		return text + fmt.Sprintf("install. It replaces the service file %s, also your own changes in it, and restarts the daemon", s.UnitPath())
	}
	return text + "restart"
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
