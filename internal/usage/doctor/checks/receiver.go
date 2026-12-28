package checks

import (
	"context"
	"errors"
	"strconv"

	"github.com/arafathusayn/herdsman/internal/usage/doctor"
)

// ReceiverCheck looks whether the daemon runs and has the port that the agents' tools
// send their numbers to.
type ReceiverCheck struct {
	Facts
	OS string // as GOOS
	// FreePort finds a port of this machine that nobody has.
	FreePort func() (int, error)
}

// Name implements doctor.Check.
func (ReceiverCheck) Name() string { return "receiver" }

// Look implements doctor.Check.
func (c ReceiverCheck) Look(ctx context.Context) []doctor.Finding {
	d, err := c.Daemon(ctx)
	if err != nil { // Also without settings: nobody can sign in without the daemon.
		return []doctor.Finding{c.gone(err)}
	}
	s, skip := c.settings(ctx)
	if skip != nil {
		return skip
	}
	switch {
	case !s.Enabled:
		return []doctor.Finding{skipped(s.set("usage.enabled", "true"), "its port is closed while usage reporting is off")}
	case !d.GetEnabled(), d.GetReceiverPort() != 0 && int(d.GetReceiverPort()) != s.Port:
		return []doctor.Finding{failed(restart, "the daemon has other settings than this command")}
	case d.GetPortTaken():
		free, err := c.FreePort()
		if err != nil {
			return []doctor.Finding{failed(edit(s.Path), "another program has port %d, so nothing is recorded; set usage.receiver_port to a free one", s.Port)}
		}
		return []doctor.Finding{failed(s.set("usage.receiver_port", strconv.Itoa(free)), "another program has port %d, so nothing is recorded; port %d is free", s.Port, free)}
	case d.GetProblem() != "":
		return []doctor.Finding{failed(restart, "%s", d.GetProblem())}
	case d.GetReceiverPort() == 0:
		return []doctor.Finding{skipped(logIn(s.Orgs[0].Name), "its port opens when somebody is signed in")}
	}
	return []doctor.Finding{ok("the daemon listens on 127.0.0.1:%d", s.Port)}
}

func (c ReceiverCheck) gone(err error) doctor.Finding {
	service := "systemd user unit"
	if c.OS == "darwin" {
		service = "LaunchAgent"
	}
	switch {
	case errors.Is(err, ErrDown):
		return failed(c.Start, "the daemon is not running; its %s starts it", service)
	case errors.Is(err, ErrStuck):
		return failed(restart, "the daemon does not answer")
	}
	return failed(restart, "%v", err)
}
