package checks

import (
	"context"
	"regexp"

	"github.com/arafathusayn/herdsman/internal/usage/doctor"
	daemonv1 "github.com/arafathusayn/herdsman/sdk/daemon/v1"
)

// SignInCheck looks whether somebody is signed in for each organisation.
type SignInCheck struct{ Facts }

// Name implements doctor.Check.
func (SignInCheck) Name() string { return "sign-in" }

// Look implements doctor.Check.
func (c SignInCheck) Look(ctx context.Context) []doctor.Finding {
	s, skip := c.settings(ctx)
	if skip != nil {
		return skip
	}
	d, skip := c.daemon(ctx, s)
	if skip != nil {
		return skip
	}
	var out []doctor.Finding
	for _, o := range d.GetOrgs() {
		out = append(out, of(c.signIn(o, s.org(o.GetOrg()).demands()), o.GetOrg()))
	}
	if len(out) == 0 {
		out = append(out, skipped(c.Status, "the daemon knows no organisation of the settings; restart it, so that it reads them"))
	}
	return out
}

func (c SignInCheck) signIn(o *daemonv1.UsageOrgStatus, account string) doctor.Finding {
	again := logIn(o.GetOrg())
	switch {
	case o.GetSignIn() == "not_set_up":
		return skipped(logOut(o.GetOrg()), "somebody is still signed in, and the settings do not have this organisation any more")
	case o.GetSignIn() == "signed_out":
		return failed(again, "nobody is signed in")
	case o.GetOtherSettings():
		return costly(failed(again, "the sign-in does not match the provider, client or required claims, such as the domain, in the settings; sign in with an account of %s", account), o)
	case o.GetSignIn() != "signed_in":
		return costly(failed(again, "the sign-in has ended"), o)
	case o.GetUnchecked():
		return failed(c.Status, "the daemon could not compare the sign-in with the keychain, so nothing is recorded; open the keychain when it is locked, and then restart the daemon")
	}
	return ok("somebody is signed in with an account of %s", account)
}

// domainClaim is Google's claim for the domain of an account.
const domainClaim = "hd"

var domain = regexp.MustCompile(`^[A-Za-z0-9-]+(\.[A-Za-z0-9-]+)+$`)

// demands is the domain that an account needs, such as example.org. Another claim can
// be about one person, so it is not shown.
func (o Org) demands() string {
	if value := o.Claims[domainClaim]; domain.MatchString(value) {
		return value
	}
	return o.Name
}
