// Package usagetest writes what the agents' tools send, for tests.
package usagetest

import (
	"encoding/json"
	"fmt"
	"slices"
	"time"

	"github.com/arafathusayn/herdsman/internal/usage"
)

// Begin begins a session whose tool starts at a moment.
func Begin(to interface {
	Reserve(service string) (secret string, err error)
	Confirm(id usage.SessionKey, at time.Time) error
}, service string, at time.Time) (usage.SessionKey, error) {
	secret, err := to.Reserve(service)
	if err != nil {
		return usage.SessionKey{}, err
	}
	return usage.KeyOf(secret), to.Confirm(usage.KeyOf(secret), at)
}

// Queue gives events to an outbox as a session of now would.
func Queue(to usage.Outbox, rules usage.Rules, service string, events ...usage.Event) error {
	by, err := to.Binding(rules, service)
	if err != nil {
		return err
	}
	events = slices.Clone(events)
	for i := range events {
		events[i].To = rules.Endpoints
	}
	_, err = to.Deliver(rules, usage.Handover{Service: service, Binding: by, Events: events})
	return err
}

// Point is one number of a metrics request.
type Point struct {
	Session, Account, Kind string
	Count                  int64
	Start, End             time.Time
	Extra                  map[string]string // more attributes
}

// Claude is a request of Claude Code. Its numbers are what came in since the
// last request.
func Claude(points ...Point) []byte {
	return request("claude_code.token.usage", "sum", "type", 1, points)
}

// Codex is a request of Codex, with 1 for a delta and 2 for a running total.
func Codex(temporality int, points ...Point) []byte {
	return request("codex.turn.token_usage", "histogram", "token_type", temporality, points)
}

func request(metric, form, kindKey string, temporality int, points []Point) []byte {
	type object = map[string]any
	text := func(key, value string) object {
		return object{"key": key, "value": object{"stringValue": value}}
	}
	var data []object
	for _, p := range points {
		attributes := []object{text(kindKey, p.Kind)}
		if p.Session != "" {
			attributes = append(attributes, text("session.id", p.Session))
		}
		if p.Account != "" {
			attributes = append(attributes, text("organization.id", p.Account))
		}
		for key, value := range p.Extra {
			attributes = append(attributes, text(key, value))
		}
		point := object{"attributes": attributes, "startTimeUnixNano": fmt.Sprint(p.Start.UnixNano()), "timeUnixNano": fmt.Sprint(p.End.UnixNano())}
		if form == "sum" {
			point["asDouble"] = p.Count
		} else {
			point["count"], point["sum"] = 1, float64(p.Count)
		}
		data = append(data, point)
	}
	return must(object{"resourceMetrics": []object{{"scopeMetrics": []object{{"metrics": []object{
		{"name": metric, form: object{"aggregationTemporality": temporality, "dataPoints": data}},
	}}}}}})
}

// Antigravity is a status line of Antigravity. in and out are its last call, and
// total is the output of the conversation; no call has out 0.
func Antigravity(session string, total, in, out int64) []byte {
	context := map[string]any{"total_input_tokens": 9 * total, "total_output_tokens": total, "current_usage": nil}
	if out > 0 {
		context["current_usage"] = map[string]any{"input_tokens": in, "output_tokens": out, "cache_read_input_tokens": 10, "cache_creation_input_tokens": 0}
	}
	return must(map[string]any{"session_id": session, "plan_tier": "Pro", "context_window": context})
}

// ClaudeLine is a status line of Claude Code with the use of its five hours.
func ClaudeLine(session string, percent float64, reset time.Time) []byte {
	return must(map[string]any{"session_id": session, "rate_limits": map[string]any{"five_hour": map[string]any{"used_percentage": percent, "resets_at": reset.Unix()}}})
}

func must(v any) []byte {
	raw, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	return raw
}
