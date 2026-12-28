// Package usage turns what the agents' tools say about their use into the events
// that the machine's owner may report. It keeps what it holds in memory only.
// It owns the types and the interfaces that the packages around it meet: tools
// reads the messages, receiver takes them in, and outbox stores the events.
package usage

import (
	"errors"
	"slices"
	"time"
)

// Person is who is signed in.
type Person struct{ Issuer, Subject string }

// Event is one fact to report. An event with the ID of an earlier one takes its
// place.
type Event struct {
	ID, Name   string
	Time       time.Time
	Attributes map[string]any
}

const (
	// EventActive says that a person started a session on a day.
	EventActive = "herdsman.usage.active"
	// EventLimit is a reading of one limit of a company account.
	EventLimit = "herdsman.usage.limit"
	// EventTokens is what one session of a personal account used on a day.
	EventTokens = "herdsman.usage.tokens"
)

// Outbox is where events wait to be sent.
type Outbox interface {
	// Deliver calls build with who is signed in and whether that person switched
	// the tracking of their own account at the service on, and queues the events
	// that build returns. All of it is one step: nobody signs out in between. It
	// calls build once, or not at all when nobody is signed in.
	Deliver(service string, build func(who Person, personal bool) []Event) error
}

// Rules are the owner's settings at one moment.
type Rules struct {
	Services []string // whose use is reported
	Accounts []string // the organisation's, as "service:account"
	// Others are the accounts of other organisations. Nothing of them is reported
	// here, not even as personal.
	Others []string
}

func (r Rules) reports(service string) bool { return slices.Contains(r.Services, service) }

func (r Rules) company(service, account string) bool {
	return slices.Contains(r.Accounts, service+":"+account)
}

func (r Rules) others(service, account string) bool {
	return slices.Contains(r.Others, service+":"+account)
}

// Tool reads the messages of one service. It keeps nothing between two of them.
type Tool interface {
	// NamesAccount says whether its metrics name the organisation. The account
	// of any other tool cannot be known.
	NamesAccount() bool
	// Line reads the input of the status line.
	Line(raw []byte, now time.Time) (Report, error)
	// Metrics reads an OTLP metrics request in JSON.
	Metrics(raw []byte, now time.Time) (Report, error)
}

// Report is what one message of a tool says.
type Report struct {
	Session string // the tool's own id of the session that Limits and Call are of
	Limits  []Limit
	Numbers []Number
	Call    *Call // nil when the message shows none
}

// Limit is a reading of one limit.
type Limit struct {
	Name     string // empty when the tool showed no limit at all
	Plan     string
	State    string
	Window   time.Duration // 0 when the length is not given
	Used     *float64      // percentage; nil when not given
	ResetsAt *time.Time    // nil when not given
	Observed time.Time
}

// Kind is what a number of tokens counts. The kinds are the tool's own and can
// overlap: Codex's input holds its cached part. KindTotal is the number that
// the tool itself calls its use.
type Kind string

const (
	KindInput      Kind = "input"
	KindOutput     Kind = "output"
	KindCacheRead  Kind = "cache_read"
	KindCacheWrite Kind = "cache_write"
	KindTotal      Kind = "total"
)

// Number is one point of a counter of tokens.
type Number struct {
	Session string // the tool's own id of the session; empty when not given
	Account string // the id of the organisation; empty when not given
	Plan    string
	Kind    Kind
	Count   int64
	// Counter names the counter that the number is of.
	Counter    string
	Start, End time.Time
	// Running says that Count is the counter's total since Start. Otherwise it is
	// what came in from Start to End.
	Running bool
}

// Call is the last call that a tool shows of a conversation, which is the
// report's session.
type Call struct {
	Plan string
	// Output is the output of the whole conversation, so that a call that was
	// not seen is noticed.
	Output int64
	// Last has the counts of the last call; it is nil before the first one.
	Last map[Kind]int64
}

var (
	// ErrUnknown is an address that belongs to no session.
	ErrUnknown = errors.New("usage: no such session")
	// ErrOff is a session that is not tracked: nobody is signed in, or the
	// service is not one that is reported.
	ErrOff = errors.New("usage: nothing is reported for this session")
)

// BadMessageError is a message that cannot be read. Nothing of it counts.
type BadMessageError struct{ Err error }

func (e *BadMessageError) Error() string { return "usage: " + e.Err.Error() }
func (e *BadMessageError) Unwrap() error { return e.Err }
