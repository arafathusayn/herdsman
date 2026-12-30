package main

import (
	"context"
	"fmt"
	"io"
	"slices"

	daemonv1 "github.com/arafathusayn/herdsman/sdk/daemon/v1"
)

// loginEffect is what a sign-in does to the reports of an organisation, as far as the daemon
// says it. What it does not say is not known, and nothing is claimed about it.
type loginEffect struct {
	org     string
	yes     *bool                 // to reports about the own account, before this sign-in
	waiting *daemonv1.AuthReports // at the beginning
	deleted *daemonv1.AuthReports // in the end
}

func (e loginEffect) saidYes() bool { return e.yes != nil && *e.yes }

// warn says what the sign-in will delete, before there is an address to go to. Reports, and
// a yes to those about the own account, can still come while the browser is open, so also
// somebody with nothing waiting hears both rules. Only when nobody was signed in is there
// nothing to say.
func (e loginEffect) warn(ctx context.Context, service daemonv1.AuthService, w io.Writer) {
	personal, all := e.waiting.GetPersonal(), e.waiting.GetPersonal()+e.waiting.GetOther()
	nothing := !e.saidYes() && all == 0
	if nothing && nobodyWasSignedIn(ctx, service, e.org) {
		return
	}
	if nothing && e.waiting != nil && e.yes != nil {
		fmt.Fprintf(w, "When this sign-in for %s is complete, reports about your own account that wait then are deleted, and new ones need a new yes from you. If somebody else was signed in before, every report that waits then is deleted.\n\n", e.org)
		return
	}
	ownNow, allNow := "", ""
	if e.waiting != nil {
		ownNow, allNow = fmt.Sprintf(" (%d now)", personal), fmt.Sprintf(" (%d now)", all)
	}
	fmt.Fprintf(w, `This is a new sign-in for %s. When it is complete:
  - Reports about your own account need a new yes from you, and those that still wait are deleted%s.
  - If you sign in as somebody else than before, everything that waits for %s is deleted, also the reports about company accounts%s.
The sign-in deletes nothing before it is complete.

`, e.org, ownNow, e.org, allNow)
}

// nobodyWasSignedIn is true only when the daemon says so. No answer is none.
func nobodyWasSignedIn(ctx context.Context, service daemonv1.AuthService, org string) bool {
	got, err := service.Status(ctx, &daemonv1.AuthServiceStatusRequest{})
	return err == nil && slices.ContainsFunc(got.GetSignIns(), func(s *daemonv1.AuthSignIn) bool {
		return s.GetOrg() == org && s.GetState() == "signed_out"
	})
}

// tell says what a sign-in that is complete deleted, and that the yes of before is over.
func (e loginEffect) tell(w io.Writer) {
	personal, other := e.deleted.GetPersonal(), e.deleted.GetOther()
	switch n := personal + other; {
	case n == 1:
		fmt.Fprintf(w, "This sign-in deleted 1 report that waited: %d about a personal account and %d others.\n", personal, other)
	case n > 1:
		fmt.Fprintf(w, "This sign-in deleted %d reports that waited: %d about a personal account and %d others.\n", n, personal, other)
	}
	if e.saidYes() || personal > 0 {
		fmt.Fprintf(w, "Reports about your own account are off until you say yes: herdsman usage personal on <service> --org %s\n", e.org)
	}
}
