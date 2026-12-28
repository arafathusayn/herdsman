package daemon

import (
	"cmp"
	"crypto/sha256"
	"slices"
	"strings"
	"sync"

	"github.com/arafathusayn/herdsman/internal/usage"
	"github.com/arafathusayn/herdsman/internal/usage/attach"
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

// uncounted remembers why sessions that run now are not counted, for the status. It
// is in memory only.
type uncounted struct {
	mu      sync.Mutex
	reasons map[string]*daemonv1.UsageUncounted // by the id of the start
	silent  map[[sha256.Size]byte]string        // the starts of which nothing came yet, by their secret
}

const (
	maxUncounted = 256
	maxReason    = 400
)

// noteOnce keeps a reason that is there.
func (n *uncounted) noteOnce(id, service, agent, why string) {
	n.mu.Lock()
	_, there := n.reasons[id]
	n.mu.Unlock()
	if !there {
		n.note(id, service, agent, why)
	}
}

func (n *uncounted) note(id, service, agent, why string) {
	why = strings.Join(strings.Fields(strings.ToValidUTF8(why, "")), " ")
	if len(why) > maxReason {
		why = strings.ToValidUTF8(why[:maxReason], "") + "..."
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.reasons == nil {
		n.reasons = map[string]*daemonv1.UsageUncounted{}
	}
	if _, there := n.reasons[id]; there || len(n.reasons) < maxUncounted {
		n.reasons[id] = &daemonv1.UsageUncounted{Service: service, Agent: agent, Reason: why}
	}
}

// awaits notes a session of which nobody knows yet whether its messages arrive.
func (n *uncounted) awaits(id, secret, service, agent, why string) {
	n.note(id, service, agent, why)
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.silent == nil {
		n.silent = map[[sha256.Size]byte]string{}
	}
	n.silent[sha256.Sum256([]byte(secret))] = id
}

// heard is for a message that arrived.
func (n *uncounted) heard(secret string) {
	n.mu.Lock()
	defer n.mu.Unlock()
	if len(n.silent) == 0 {
		return
	}
	key := sha256.Sum256([]byte(secret))
	if id, there := n.silent[key]; there {
		delete(n.silent, key)
		delete(n.reasons, id)
	}
}

func (n *uncounted) forget(id string) {
	n.mu.Lock()
	defer n.mu.Unlock()
	delete(n.reasons, id)
	for key, one := range n.silent {
		if one == id {
			delete(n.silent, key)
		}
	}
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

// silence says what is known of a session in a container before its first message.
func silence(container string) string {
	why := "it runs in a container, and nothing has come from it yet"
	if container != attach.SandboxProgram {
		why += "; " + container + " has to pass its arguments to the tool, and the variable " + attach.ContainerVariable + " into the container"
	}
	return why
}

// usageSink is the sessions as the receiver sees them. It notes that a session was
// heard. It must not ask for usage.mu, because whoever closes the receiver has it.
type usageSink struct {
	*usage.Group
	uncounted *uncounted
}

func (s usageSink) Line(secret string, raw []byte) error {
	return s.took(secret, s.Group.Line(secret, raw))
}

func (s usageSink) Metrics(secret string, raw []byte) error {
	return s.took(secret, s.Group.Metrics(secret, raw))
}

func (s usageSink) took(secret string, err error) error {
	if err == nil {
		s.uncounted.heard(secret)
	}
	return err
}
