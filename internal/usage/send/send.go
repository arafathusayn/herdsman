// Package send brings the usage events that wait to the addresses of their
// organisations. It has the rules and owns the ports: the queue, the sign-in, the
// way to an address and the clock are adapters around it.
//
// An event goes out at least once. When herdsman stops between an answer and the
// note of it, the event is sent again with the same event.id, by which the
// receiving side counts it once.
package send

import (
	"context"
	"errors"
	"time"

	"github.com/arafathusayn/herdsman/internal/usage"
)

// ErrNoSignIn says that no token can be had until the person signs in again.
var ErrNoSignIn = errors.New("nobody is signed in, or the sign-in has ended")

// ErrCertificate is an Exporter's error for an address that is not who it says.
var ErrCertificate = errors.New("the address cannot be trusted: its certificate is not good")

// Name is one address of an organisation. Each has a queue and a sender of its own.
type Name struct{ Org, Endpoint string }

// Item is an event that waits. Seq and Digest are the queue's own, for Mark.
type Item struct {
	Event  usage.Event
	Seq    int64
	Digest string
}

// Batch is what waits first in a queue, and whose it is.
type Batch struct {
	Person usage.Person
	Items  []Item
}

// Queue has the events that wait for one address.
type Queue interface {
	// Next returns the oldest events, at most limit. The person and the events are
	// read in one step, so that they belong together.
	Next(limit int) (Batch, error)
	// Mark notes the answer to events, which then wait no more. An event that has
	// changed since Next goes on waiting.
	Mark(items []Item, refused bool) error
	// Waiting counts the events that wait.
	Waiting() (int, error)
}

// Token is an ID token and the person that it is for.
type Token struct {
	Value  string
	Person usage.Person
}

// Tokens gives the tokens of one organisation's sign-in.
type Tokens interface {
	// Token returns a token that is still good. refused is one that an address did
	// not accept, or empty: the answer is then another one, and a new one when that
	// was the last. The error is ErrNoSignIn when only the person can help. No error
	// holds a token.
	Token(ctx context.Context, refused string) (Token, error)
}

// Answer is what an address said, as OTLP over HTTP has it.
type Answer struct {
	Status     int
	Rejected   int64         // how many events a success left out
	Unclear    bool          // a success that cannot be read, so that Rejected is not known
	RetryAfter time.Duration // 0 when not given
}

// Exporter sends events to one address. An error means that no answer came. It
// names neither the address nor the token.
type Exporter interface {
	Export(ctx context.Context, token string, events []usage.Event) (Answer, error)
}

// Ports are what one sender works with.
type Ports struct {
	Queue    Queue
	Tokens   Tokens
	Exporter Exporter
}

// Clock tells the time and waits.
type Clock interface {
	Now() time.Time
	After(d time.Duration) <-chan time.Time
}

// SystemClock is the clock of this machine.
type SystemClock struct{}

// Now implements Clock.
func (SystemClock) Now() time.Time { return time.Now() }

// After implements Clock.
func (SystemClock) After(d time.Duration) <-chan time.Time { return time.After(d) }

// Fix is what a person can do about a problem. Without one it goes away by itself.
type Fix string

const (
	FixSignIn  Fix = "sign in"
	FixAccess  Fix = "let the address accept the person"
	FixAddress Fix = "correct the address"
	// Those that follow are only for Test.
	FixCertificate Fix = "give the address a good certificate"
	FixConnection  Fix = "make the address reachable"
	FixLater       Fix = "try again later"
)

// State is how the reports to one address go.
type State struct {
	Name
	History
	Problem string // what is in the way now; empty when nothing is
	Fix     Fix
	Stopped bool // it tries only once an hour until Resume
	Waiting int
}

// History is what an address did with the reports of one person, since this daemon
// started and since they signed in, whichever is later.
type History struct {
	LastSuccess time.Time // zero when there was none
	Refused     int       // how many events the address turned down
	LastRefusal string    // why, the last time
}
