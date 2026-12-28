package checks

import (
	"context"
	"maps"
	"slices"
	"strings"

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
	d, skip := c.answer(ctx, c.Daemon)
	if skip != nil {
		return skip
	}
	var out []doctor.Finding
	for _, o := range d.GetOrgs() {
		out = append(out, of(signIn(o, s.org(o.GetOrg()).demands()), o.GetOrg()))
	}
	if len(out) == 0 {
		out = append(out, skipped(restart, "the daemon knows no organisation of the settings"))
	}
	return out
}

func signIn(o *daemonv1.UsageOrgCheck, account string) doctor.Finding {
	again := logIn(o.GetOrg())
	switch {
	case o.GetSignIn() == "not_set_up":
		return skipped(logOut(o.GetOrg()), "somebody is still signed in, and the settings do not have this organisation any more")
	case o.GetSignIn() == "signed_out":
		return failed(again, "nobody is signed in")
	case o.GetOtherSettings():
		return failed(again, "the sign-in is for another provider, client or domain than the settings have; sign in with an account of %s", account)
	case o.GetSignIn() != "signed_in":
		return failed(again, "the sign-in has ended")
	case o.GetUnchecked():
		return failed(restart, "the daemon could not compare the sign-in with the keychain, so nothing is recorded; open the keychain first when it is locked")
	}
	return ok("somebody is signed in with an account of %s", account)
}

// demands is what an account needs, such as example.org. An email in it is not shown.
func (o Org) demands() string {
	values := slices.DeleteFunc(slices.Sorted(maps.Values(o.Claims)), func(value string) bool { return strings.Contains(value, "@") })
	if len(values) == 0 {
		return o.Name
	}
	return strings.Join(values, ", ")
}
