package checks

import (
	"context"
	"errors"
	"slices"
	"strconv"

	"github.com/arafathusayn/herdsman/internal/usage/doctor"
	daemonv1 "github.com/arafathusayn/herdsman/sdk/daemon/v1"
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
	if errors.Is(err, ErrDown) || errors.Is(err, ErrNotInstalled) { // Also without settings: nobody can sign in without the daemon.
		service := "systemd user unit"
		if c.OS == "darwin" {
			service = "LaunchAgent"
		}
		return []doctor.Finding{failed(wake(err), "%v; its %s starts it", err, service)}
	}
	s, skip := c.settings(ctx) // The daemon gives an error for those that are broken.
	if skip != nil {
		return skip
	}
	return []doctor.Finding{c.finding(s, d, err)}
}

func (c ReceiverCheck) finding(s Settings, d *daemonv1.UsageServiceStatusResponse, err error) doctor.Finding {
	switch {
	case errors.Is(err, ErrStuck):
		return failed(wake(err), "the daemon does not answer")
	case errors.Is(err, ErrOtherVersion):
		return failed(wake(err), "%v", err)
	case err != nil: // Its text can be from anywhere.
		return failed("herdsman usage status", "the daemon cannot say how the reports do; the command shows why")
	case d.GetInspecting():
		return failed(restart, "this daemon only inspects, so it records and sends nothing; the command starts a normal one")
	case d.GetSettingsDigest() != s.Digest:
		return failed(s.align(), "the daemon has other usage settings than this command")
	case !s.Enabled:
		return skipped(s.set("usage.enabled", "true"), "its port is closed while usage reporting is off")
	case d.GetPortTaken():
		free, err := c.FreePort()
		if err != nil {
			return failed(s.edit("usage.receiver_port"), "another program has port %d, so nothing is recorded, and agents that still run may send it their numbers. Stop those agents, change the port, and start them again when this check passes", s.Port)
		}
		return failed(s.set("usage.receiver_port", strconv.Itoa(free)), "another program has port %d, so nothing is recorded, and agents that still run may send it their numbers. Stop those agents, change the port, and start them again when this check passes; port %d is free", s.Port, free)
	case d.GetProblem() != "":
		return failed(restart, "%s", known(d.GetProblem(), "something is in its way; herdsman usage status shows what"))
	case d.GetReceiverPort() == 0 && slices.ContainsFunc(d.GetOrgs(), (*daemonv1.UsageOrgStatus).GetUnchecked):
		return skipped(restart, "its port opens when the daemon has compared the sign-in with the keychain; open the keychain first when it is locked")
	case d.GetReceiverPort() == 0:
		org := s.Orgs[0].Name
		return costly(skipped(logIn(org), "its port opens when somebody is signed in"), address{org: org}.signIn(d))
	case int(d.GetReceiverPort()) != s.Port:
		return failed(doctor.Again, "the daemon listens on port %d, and the settings have port %d; they may have changed just now", d.GetReceiverPort(), s.Port)
	}
	return ok("the daemon listens on 127.0.0.1:%d", s.Port)
}
