package checks

import (
	"context"
	"time"

	"github.com/arafathusayn/herdsman/internal/usage/doctor"
	daemonv1 "github.com/arafathusayn/herdsman/sdk/daemon/v1"
)

// longest is how long a report can wait before something is in the way.
const longest = 24 * time.Hour

// QueueCheck looks whether reports wait too long, or were refused.
type QueueCheck struct {
	Facts
	Now func() time.Time
}

// Name implements doctor.Check.
func (QueueCheck) Name() string { return "queue" }

// Look implements doctor.Check.
func (c QueueCheck) Look(ctx context.Context) []doctor.Finding {
	if _, skip := c.settings(ctx); skip != nil {
		return skip
	}
	d, skip := c.answer(ctx, c.Daemon)
	if skip != nil {
		return skip
	}
	var out []doctor.Finding
	for _, o := range d.GetOrgs() {
		for _, a := range o.GetAddresses() {
			out = append(out, of(c.queue(o.GetOrg(), a), o.GetOrg(), a.GetAddress()))
		}
	}
	if len(out) == 0 {
		out = append(out, skipped(setUp, "no organisation has an address"))
	}
	return out
}

func (c QueueCheck) queue(org string, a *daemonv1.UsageAddressCheck) doctor.Finding {
	since := time.Unix(a.GetWaitingSince(), 0)
	switch {
	case a.GetWaitingSince() != 0 && c.Now().Sub(since) > longest:
		return failed(status(org), "%d reports wait, the oldest since %s", a.GetWaiting(), since.Local().Format("2006-01-02 15:04"))
	case a.GetRefused() > 0:
		return failed(status(org), "the address refused %d reports since the daemon started, and they are not sent again: %s", a.GetRefused(), a.GetLastRefusal())
	}
	return ok("%d reports wait", a.GetWaiting())
}
