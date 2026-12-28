package checks

import (
	"cmp"
	"context"
	"errors"
	"net"
	"net/http"
	"net/url"

	"github.com/arafathusayn/herdsman/internal/usage/doctor"
)

// ErrCertificate is an address that is not who it says.
var ErrCertificate = errors.New("its certificate is not good")

// CollectorCheck looks whether each address answers, and whether it took the last
// reports. The question has no token and no report.
type CollectorCheck struct {
	Facts
	// Ask returns the status of the answer to an empty request. Its error does not name
	// the address.
	Ask func(ctx context.Context, address string) (status int, err error)
}

// Name implements doctor.Check.
func (CollectorCheck) Name() string { return "collector" }

// Look implements doctor.Check.
func (c CollectorCheck) Look(ctx context.Context) []doctor.Finding {
	s, skip := c.settings(ctx)
	switch {
	case skip != nil:
		return skip
	case !s.Enabled:
		return []doctor.Finding{skipped(s.set("usage.enabled", "true"), "usage reporting is switched off")}
	}
	d, unknown := c.daemon(ctx, s) // Without it, the address can still be asked.
	return s.eachAddress(func(a address) doctor.Finding {
		f := c.ask(ctx, s, a)
		if f.State == doctor.OK && unknown == nil {
			switch a.status(d).GetFix() {
			case "access", "sign_in":
				f = failed(logIn(a.org), "it answers, but the last reports were not accepted with this sign-in; when a new one does not help, ask whoever runs the address")
			case "address":
				where, next := s.entry(Org{Name: a.org}.key("endpoints"), a.place)
				f = failed(next, "it answers, but not as one that takes reports, so they are stopped; correct %s", where)
			}
		}
		return f
	})
}

func (c CollectorCheck) ask(ctx context.Context, s Settings, a address) doctor.Finding {
	status, err := c.Ask(ctx, a.whole)
	switch {
	case errors.Is(err, ErrCertificate):
		return failed(certificate(a.whole), "it cannot be trusted, because its certificate is not good; the command shows it")
	case err != nil:
		return failed(doctor.Command("curl", "-sSv", origin(a.whole)), "%v; the command shows where it ends", err)
	case status >= 200 && status <= 299, status == http.StatusUnauthorized, status == http.StatusForbidden:
		return ok("it answers")
	case status >= 500, status == http.StatusTooManyRequests, status == http.StatusRequestTimeout:
		return failed(doctor.Again, "it cannot take reports now (status %d); look again in a few minutes", status)
	}
	where, next := s.entry(Org{Name: a.org}.key("endpoints"), a.place)
	return failed(next, "it is not one that takes reports (status %d); correct %s", status, where)
}

// certificate is the command that shows the certificate of an address.
func certificate(address string) string {
	u, err := url.Parse(address)
	if err != nil {
		return doctor.Again
	}
	return doctor.Command("openssl", "s_client", "-connect", net.JoinHostPort(u.Hostname(), cmp.Or(u.Port(), "443")), "-servername", u.Hostname()) + " </dev/null"
}
