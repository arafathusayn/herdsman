package checks

import (
	"context"
	"time"

	"github.com/arafathusayn/herdsman/internal/usage/doctor"
	daemonv1 "github.com/arafathusayn/herdsman/sdk/daemon/v1"
)

// longest is how long a report can wait before something is in the way.
const longest = 24 * time.Hour

// QueueCheck looks whether reports wait too long, have no room any more, or were refused.
type QueueCheck struct {
	Facts
	Now func() time.Time
}

// Name implements doctor.Check.
func (QueueCheck) Name() string { return "queue" }

// Look implements doctor.Check.
func (c QueueCheck) Look(ctx context.Context) []doctor.Finding {
	s, skip := c.settings(ctx)
	if skip != nil {
		return skip
	}
	d, skip := c.daemon(ctx, s)
	if skip != nil {
		return skip
	}
	return s.eachAddress(func(a address) doctor.Finding { return c.queue(a.org, a.status(d)) })
}

func (c QueueCheck) queue(org string, a *daemonv1.UsageAddressStatus) doctor.Finding {
	since := time.Unix(a.GetWaitingSince(), 0)
	switch {
	case a.GetFull():
		return failed(status(org), "%d reports wait. %s", a.GetWaiting(), doctor.QueueFull)
	case a.GetWaitingSince() != 0 && c.Now().Sub(since) > longest:
		return failed(status(org), "%d reports wait, the oldest since %s", a.GetWaiting(), since.Local().Format("2006-01-02 15:04"))
	case a.GetRefused() > 0:
		return failed(status(org), "the daemon knows of %d reports of this account that the address refused, and they are not sent again: %s", a.GetRefused(), refusal(a))
	}
	return ok("%d reports wait", a.GetWaiting())
}
