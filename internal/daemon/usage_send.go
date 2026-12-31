package daemon

import (
	"context"
	"errors"
	"time"

	"google.golang.org/protobuf/proto"

	"github.com/arafathusayn/herdsman/internal/daemon/store"
	"github.com/arafathusayn/herdsman/internal/identity"
	"github.com/arafathusayn/herdsman/internal/usage"
	"github.com/arafathusayn/herdsman/internal/usage/send"
	"github.com/arafathusayn/herdsman/internal/usage/send/otlphttp"
	"github.com/arafathusayn/herdsman/internal/usage/send/storequeue"
)

// reportPorts joins the sender of one address with the database, the sign-in and
// the network.
func (d *Daemon) reportPorts(db store.Conn) func(send.Name) (send.Ports, error) {
	return func(name send.Name) (send.Ports, error) {
		exporter, err := otlphttp.New(name.Endpoint, d.now)
		if err != nil {
			return send.Ports{}, err
		}
		return send.Ports{Queue: reportQueue{storequeue.New(db, name), d, name}, Tokens: reportTokens{d, name.Org}, Exporter: exporter}, nil
	}
}

// reportQueue is a queue that gives nothing under settings of before.
type reportQueue struct {
	*storequeue.Queue
	d    *Daemon
	name send.Name
}

func (q reportQueue) Next(limit int) (send.Batch, error) {
	if !q.d.reportsGoTo(q.name) {
		return send.Batch{}, nil
	}
	return q.Queue.Next(limit)
}

// reportsGoTo says whether the settings as they are now send reports to an
// address. It applies them first when they have changed. Those that come after the sign of a
// stop are not applied any more, so nothing goes out then.
func (d *Daemon) reportsGoTo(name send.Name) bool {
	u := &d.usage
	if read := d.followChanges(); errors.Is(read.err, errStopping) {
		u.senders.Keep(nil, nil) // The stop ends them all; this one does not have to wait for it.
		return false
	}
	u.mu.Lock()
	defer u.mu.Unlock()
	_, there := u.sending[name]
	return there
}

// followChanges applies the settings when they are others than before, and returns
// those that are in effect.
func (d *Daemon) followChanges() usageRead {
	u, read := &d.usage, d.readUsage()
	u.mu.Lock()
	same := read.err == nil && u.applied != nil && proto.Equal(read.settings, u.applied)
	if same {
		u.read = max(u.read, read.number) // An older read must not count after it.
	}
	u.mu.Unlock()
	if !same {
		return d.followUsage(read)
	}
	return read
}

// reportTokens are the tokens of an organisation's sign-in.
type reportTokens struct {
	d   *Daemon
	org string
}

// Token implements send.Tokens. An account ends a renewal properly even when nobody
// waits for it any more, as it must not lose a new grant. That can take a while, so
// it is left behind when ctx ends; stopAuth looks after it.
func (t reportTokens) Token(ctx context.Context, refused string) (send.Token, error) {
	type answer struct {
		token send.Token
		err   error
	}
	got := make(chan answer, 1)
	s, account := &t.d.auth, t.d.account(t.org)
	s.mu.Lock()
	if s.stopped {
		s.mu.Unlock()
		return send.Token{}, context.Canceled
	}
	s.renewals.Go(func() {
		who, value, err := account.Token(ctx, refused)
		if errors.Is(err, identity.ErrEnded) {
			t.d.checkUsage() // Nothing more is recorded for this sign-in.
		}
		if errors.Is(err, identity.ErrEnded) || errors.Is(err, identity.ErrSignedOut) {
			err = send.ErrNoSignIn
		}
		got <- answer{send.Token{Value: value, Person: usage.Person{Issuer: who.Issuer, Subject: who.Subject}}, err}
	})
	s.mu.Unlock()
	select {
	case a := <-got:
		return a.token, a.err
	case <-ctx.Done():
		return send.Token{}, ctx.Err()
	}
}

// stopWait is how long the daemon's end waits for a keychain that does not answer.
const stopWait = 3 * time.Second

// stopReports ends the requests that are under way. What they hold is sent again
// after the next start.
func (d *Daemon) stopReports() { d.usage.senders.Close() }
