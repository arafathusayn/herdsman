package main

import (
	"context"
	"fmt"
	"io"

	daemonv1 "github.com/arafathusayn/herdsman/sdk/daemon/v1"
)

// loginEffect is what a sign-in does to the reports of an organisation, as far as the daemon
// says it. What it does not say is not known, and nothing is claimed about it.
type loginEffect struct {
	org     string
	yes     bool                  // to reports about the own account, before this sign-in
	waiting *daemonv1.AuthReports // at the beginning
	deleted *daemonv1.AuthReports // in the end
}

// warn says what the sign-in will delete, before there is an address to go to. Whoever signs
// in for the first time, or has nothing waiting and never said yes, reads nothing.
func (e loginEffect) warn(ctx context.Context, service daemonv1.AuthService, w io.Writer) {
	own, all := "", ""
	switch n := e.waiting; {
	case n == nil && !e.yes:
		if !wasSignedIn(ctx, service, e.org) {
			return
		}
	case n != nil && !e.yes && n.GetPersonal()+n.GetOther() == 0:
		return
	case n != nil:
		own, all = fmt.Sprintf(" (%d now)", n.GetPersonal()), fmt.Sprintf(" (%d now)", n.GetPersonal()+n.GetOther())
	}
	fmt.Fprintf(w, `This is a new sign-in for %s. When it is complete:
  - Reports about your own account need a new yes from you, and those that still wait are deleted%s.
  - If you sign in as somebody else than before, everything that waits for %s is deleted, also the reports about company accounts%s.
The sign-in deletes nothing before it is complete.

`, e.org, own, e.org, all)
}

// wasSignedIn says whether somebody is signed in, or was until the sign-in ended. It is for
// a daemon that does not count what waits, and no answer is a no.
func wasSignedIn(ctx context.Context, service daemonv1.AuthService, org string) bool {
	got, err := service.Status(ctx, &daemonv1.AuthServiceStatusRequest{})
	if err != nil {
		return false
	}
	for _, s := range got.GetSignIns() {
		if s.GetOrg() == org {
			return s.GetState() == "signed_in" || s.GetState() == "ended"
		}
	}
	return false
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
	if e.yes || personal > 0 {
		fmt.Fprintf(w, "Reports about your own account are off until you say yes: herdsman usage personal on <service> --org %s\n", e.org)
	}
}
