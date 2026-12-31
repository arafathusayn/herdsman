package checks

import (
	"cmp"
	"context"
	"errors"
	"net"
	"net/http"
	"net/url"
	"time"

	"github.com/arafathusayn/herdsman/internal/usage/doctor"
	daemonv1 "github.com/arafathusayn/herdsman/sdk/daemon/v1"
)

// ErrCertificate is an address that is not who it says.
var ErrCertificate = errors.New("its certificate is not good")

// CollectorCheck looks whether each address answers, and what became of the last reports.
// The question to the address has no token and no report. Whether it accepts the person is
// what the daemon knows from the real reports.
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
		switch {
		case f.State != doctor.OK:
			return f
		case unknown != nil:
			return skipped(unknown[0].Next, "it answers, but only the daemon knows whether it takes your reports, and there is no answer from the daemon about these settings")
		}
		return c.taken(s, a, d)
	})
}

// taken says what became of the person's own reports at an address that answers. An
// address answers the empty request alike whether it would take them or not.
func (c CollectorCheck) taken(s Settings, a address, d *daemonv1.UsageServiceStatusResponse) doctor.Finding {
	o, at := a.signIn(d), a.status(d)
	last := time.Unix(at.GetLastSuccess(), 0).Local().Format("2006-01-02 15:04")
	switch before := at.GetLastSuccess() != 0; {
	case o.GetSignIn() == "signed_out":
		return failed(logIn(a.org), "it answers, but nobody is signed in, so it gets no reports")
	case o.GetOtherSettings():
		return costly(failed(logIn(a.org), "it answers, but the sign-in does not match the provider, client or required claims, such as the domain, in the settings, so it gets no reports"), o)
	case o.GetSignIn() == "ended":
		return costly(failed(logIn(a.org), "it answers, but the sign-in has ended, so it gets no reports"), o)
	case o.GetUnchecked():
		return skipped(c.Status, "it answers, but it gets no reports before the daemon has compared the sign-in with the keychain; restart the daemon for that")
	case at.GetFix() == "sign_in": // The sign-in is still good, so the next try can go well.
		return costly(failed(status(a.org), "it answers, but the last try found no sign-in. "+doctor.TriesAgain+"; look at the command after that. If there still is none then, sign in again"), o)
	case at.GetFix() == "access":
		took := ""
		if before {
			took = " It last took a report at " + last + "."
		}
		return costly(failed(status(a.org), "it answers, but it did not accept your sign-in.%s "+doctor.TriesAgain+"; look at the command after that. If it still refuses you then, first ask whoever runs it to let you report. Only if that does not help, sign in again", took), o)
	case at.GetFix() == "address":
		where, next := s.entry(Org{Name: a.org}.key("endpoints"), a.place)
		return failed(next, "it answers, but not as one that takes reports, so they are stopped; correct %s", where)
	case at.GetProblem() != "" && (before || at.GetRefused() > 0 || at.GetWaiting() > 0):
		return unclean(a, at.GetProblem(), before, last)
	case before && at.GetRefused() > 0:
		return ok("it answers. The daemon knows of reports of this account that it took, the last one at %s, and of %d that it refused", last, at.GetRefused())
	case before:
		return ok("it answers, and took a report of yours at %s", last)
	case at.GetRefused() > 0:
		return failed(status(a.org), "it answers, but the daemon knows of no report of this account that it took, and of %d that it refused: %s", at.GetRefused(), refusal(at))
	}
	return skipped(status(a.org), "it answers, but the daemon knows of no report of this account that it took or refused, so it is not known whether it accepts you; %d reports wait", at.GetWaiting())
}

// unclean is the finding for a send that went wrong in a way that can pass. The reports can
// have arrived all the same: a failure to note the answer is one of them too.
func unclean(a address, problem string, before bool, last string) doctor.Finding {
	next, why := doctor.Again, known(problem, "")
	if why == "" {
		next, why = status(a.org), "for a reason that the command shows"
	}
	took := ""
	if before {
		took = ". It last took a report at " + last
	}
	return failed(next, "it answers, but the last send did not finish cleanly: %s; herdsman tries again by itself%s", why, took)
}

// refusal is why an address refused a report the last time.
func refusal(at *daemonv1.UsageAddressStatus) string {
	return known(at.GetLastRefusal(), "the command shows why")
}

func (c CollectorCheck) ask(ctx context.Context, s Settings, a address) doctor.Finding {
	status, err := c.Ask(ctx, a.whole)
	switch {
	case errors.Is(err, ErrCertificate):
		return failed(certificate(a.whole), "it cannot be trusted, because its certificate is not good; the command shows it")
	case err != nil:
		return failed(doctor.Command("curl", "-sSv", origin(a.whole)), "%s; the command shows where it ends", known(err.Error(), "it gave no answer"))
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
