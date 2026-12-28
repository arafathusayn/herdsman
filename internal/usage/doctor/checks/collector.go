package checks

import (
	"cmp"
	"context"
	"net"
	"net/url"

	"github.com/arafathusayn/herdsman/internal/usage/doctor"
	daemonv1 "github.com/arafathusayn/herdsman/sdk/daemon/v1"
)

// CollectorCheck looks whether each address takes the reports of the person who is
// signed in. The daemon asks, because only it has the token.
type CollectorCheck struct{ Facts }

// Name implements doctor.Check.
func (CollectorCheck) Name() string { return "collector" }

// Look implements doctor.Check.
func (c CollectorCheck) Look(ctx context.Context) []doctor.Finding {
	s, skip := c.settings(ctx)
	if skip != nil {
		return skip
	}
	d, skip := c.answer(ctx, c.Tested)
	if skip != nil {
		return skip
	}
	var out []doctor.Finding
	for _, o := range d.GetOrgs() {
		for _, a := range o.GetAddresses() {
			out = append(out, of(tested(s, o, a), o.GetOrg(), a.GetAddress()))
		}
	}
	if len(out) == 0 {
		out = append(out, skipped(setUp, "no organisation has an address"))
	}
	return out
}

func tested(s Settings, o *daemonv1.UsageOrgCheck, a *daemonv1.UsageAddressCheck) doctor.Finding {
	org := o.GetOrg()
	switch a.GetResult() {
	case "ok":
		return ok("it takes the reports")
	case "not_agreed":
		return skipped(doctor.Command("herdsman", "usage", "personal", "on", a.GetService(), "--org", org),
			"%s; the command asks for a yes that names it, or take it out of usage.orgs.%s.endpoints", a.GetDetail(), org)
	case "sign_in":
		return failed(logIn(org), "%s", a.GetDetail())
	case "access":
		return failed(logIn(org), "%s; when a new sign-in does not help, ask whoever runs the address", a.GetDetail())
	case "address":
		return failed(edit(s.Path), "%s; correct it in usage.orgs.%s.endpoints", a.GetDetail(), org)
	case "certificate":
		return failed(certificate(a.GetAddress()), "%s; the command shows it, for whoever runs the address", a.GetDetail())
	case "connection":
		return failed(doctor.Command("curl", "-sSv", a.GetAddress()), "%s; the command shows where it ends", a.GetDetail())
	case "later":
		return failed(doctor.Again, "%s; look again in a few minutes", a.GetDetail())
	}
	next := doctor.Again
	switch {
	case !s.Enabled:
		next = s.set("usage.enabled", "true")
	case o.GetSignIn() == "not_set_up":
		next = logOut(org)
	case o.GetSignIn() != "signed_in":
		next = logIn(org)
	case o.GetUnchecked():
		next = restart
	}
	return skipped(next, "it is not tested, because no reports go there now")
}

// certificate is the command that shows the certificate of an address.
func certificate(address string) string {
	u, err := url.Parse(address)
	if err != nil {
		return doctor.Command("curl", "-sSv", address)
	}
	return doctor.Command("openssl", "s_client", "-connect", net.JoinHostPort(u.Hostname(), cmp.Or(u.Port(), "443")), "-servername", u.Hostname()) + " </dev/null"
}
