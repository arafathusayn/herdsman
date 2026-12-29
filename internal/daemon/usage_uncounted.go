package daemon

import (
	"cmp"
	"slices"
	"strings"
	"sync"
	"unicode"

	daemonv1 "github.com/arafathusayn/herdsman/sdk/daemon/v1"
)

// neverCounted are the sessions that herdsman starts and cannot make report, by
// their service. Each reason goes on from "Not counted: <service>".
var neverCounted = map[string]string{
	"claude": "in the herdr app: the app starts it through your shell, where herdsman cannot see " +
		"whether you switched its telemetry off, and cannot give it a secret that nothing else reads",
	"codex": "in the herdr app: the app starts it through your shell, where herdsman cannot see " +
		"whether you switched its telemetry off, and cannot give it a secret that nothing else reads",
	"antigravity": "when the web page starts it",
}

const (
	containerReason = "sessions in a container are not counted"
	maxUncounted    = 256
)

// uncounted remembers why sessions that run now are not counted, for the status. It
// is in memory only.
type uncounted struct {
	mu      sync.Mutex
	reasons map[string]*daemonv1.UsageUncounted // by the id of the start
}

// note keeps the first reason of a start. why is one of a few fixed texts, never an
// error of the system, which can have a path in it.
func (n *uncounted) note(id, service, agent, why string) {
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.reasons == nil {
		n.reasons = map[string]*daemonv1.UsageUncounted{}
	}
	if n.reasons[id] == nil && len(n.reasons) < maxUncounted {
		n.reasons[id] = &daemonv1.UsageUncounted{Service: service, Agent: printable(agent), Reason: why}
	}
}

func printable(name string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsPrint(r) {
			return r
		}
		return -1
	}, strings.ToValidUTF8(name, ""))
}

// silent lists the sessions that count for any of these organisations, and whose tool
// has sent nothing yet. The caller holds u.mu.
func (u *usageReceiver) silent(orgs []string) (out []*daemonv1.UsageSilent) {
	for _, one := range u.sessions {
		if one.begun && slices.ContainsFunc(orgs, func(org string) bool { return u.group.Silent(one.secret, one.service, org) }) {
			out = append(out, &daemonv1.UsageSilent{Service: one.service, Agent: printable(one.agent)})
		}
	}
	slices.SortFunc(out, func(a, b *daemonv1.UsageSilent) int {
		return cmp.Or(cmp.Compare(a.Service, b.Service), cmp.Compare(a.Agent, b.Agent))
	})
	return out
}

func (n *uncounted) forget(id string) {
	n.mu.Lock()
	defer n.mu.Unlock()
	delete(n.reasons, id)
}

// of lists what is not counted of these services: first what never is.
func (n *uncounted) of(services []string) []*daemonv1.UsageUncounted {
	var never, out []*daemonv1.UsageUncounted
	for _, service := range services {
		if why := neverCounted[service]; why != "" {
			never = append(never, &daemonv1.UsageUncounted{Service: service, Reason: why})
		}
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	for _, one := range n.reasons {
		if slices.Contains(services, one.Service) {
			out = append(out, one)
		}
	}
	slices.SortFunc(out, func(a, b *daemonv1.UsageUncounted) int {
		return cmp.Or(cmp.Compare(a.Service, b.Service), cmp.Compare(a.Agent, b.Agent), cmp.Compare(a.Reason, b.Reason))
	})
	return append(never, out...)
}
