package guard

import (
	"bytes"
	"context"
	"errors"
	"maps"
	"net/http"
	"strconv"
	"time"

	"github.com/arafathusayn/herdsman/internal/cloud/people"
)

// answer keeps what a handler writes. Nothing of it goes out before the handler is done and
// the guard has looked at the sign-in once more, and a handler cannot reach the connection.
type answer struct {
	header  http.Header
	status  int
	body    bytes.Buffer
	tooLong bool
}

// maxAnswer is the most that a client of the contract reads.
const maxAnswer = 4 << 20

var errTooLong = errors.New("guard: the answer is too long")

func newAnswer() *answer {
	return &answer{header: http.Header{"Cache-Control": {"no-store"}, "X-Content-Type-Options": {"nosniff"}}}
}

func (a *answer) Header() http.Header { return a.header }

func (a *answer) WriteHeader(status int) {
	if a.status == 0 && status >= 200 {
		a.status = status
	}
}

func (a *answer) Write(b []byte) (int, error) {
	a.WriteHeader(http.StatusOK)
	if a.tooLong = a.tooLong || a.body.Len()+len(b) > maxAnswer; a.tooLong {
		return 0, errTooLong
	}
	return a.body.Write(b)
}

// done says that something was done, and not only asked for.
func (a *answer) done() bool { return a.status < 300 }

// call is one request while it is answered.
type call struct {
	who SignIns
	ctx context.Context // of the request
	// signIn is the one that the answer is for. It is followed until the answer is out.
	signIn *people.Answer
	// changes says that the call makes a change. Whoever made one hears that it is made,
	// also when it was the end of their own access.
	changes bool
	// spent says that what the caller sent cannot be used again.
	spent bool
}

type callKey struct{}

// Spent says that a call has used up what the caller sent, such as a challenge. From then on
// each refusal says to sign in again, and none that the same request can work later.
func Spent(ctx context.Context) {
	if c, ok := ctx.Value(callKey{}).(*call); ok {
		c.spent = true
	}
}

// AnswerFor says in an open call whom its answer is about, as soon as that is known. The
// answer goes out only while that sign-in counts. With SignedIn the guard does this itself.
func AnswerFor(ctx context.Context, who people.Subject) error {
	c, ok := ctx.Value(callKey{}).(*call)
	if !ok {
		return errors.New("guard: this is no call that it let through")
	}
	return c.follow(who)
}

func (c *call) follow(who people.Subject) error {
	if c.signIn != nil {
		return errors.New("guard: the answer is for somebody already")
	}
	signIn, err := c.who.Follow(c.ctx, who)
	if err == nil {
		c.signIn = signIn
	}
	return err
}

// context is that of the handler. What only reads stops when the sign-in ends.
func (c *call) context() context.Context {
	ctx := c.ctx
	if c.signIn != nil && !c.changes {
		ctx = c.signIn.Context
	}
	return context.WithValue(ctx, callKey{}, c)
}

func (c *call) close() {
	if c.signIn != nil {
		c.signIn.Close()
	}
}

// held says whether an answer needs a sign-in that still counts.
func (c *call) held(a *answer) bool { return c.signIn != nil && !(c.changes && a.done()) }

// refusal is what a trouble means to this caller.
func (c *call) refusal(err error) error {
	if c.spent {
		return people.ErrNotSignedIn
	}
	return err
}

// may asks directly before an answer goes out.
func (c *call) may(a *answer) error {
	if !c.held(a) {
		return nil
	}
	return c.signIn.May()
}

// send writes an answer, and says whether it is out as a whole. When the sign-in ends while
// the caller has not taken all of it, the rest stays here.
func (c *call) send(w http.ResponseWriter, a *answer, held bool) bool {
	a.WriteHeader(http.StatusOK) // For a handler that wrote nothing.
	maps.Copy(w.Header(), a.header)
	w.Header().Set("Content-Length", strconv.Itoa(a.body.Len()))
	on, stopped, stop := http.NewResponseController(w), make(chan struct{}), func() bool { return true }
	if held {
		stop = context.AfterFunc(c.signIn.Context, func() {
			defer close(stopped)
			_ = on.SetWriteDeadline(time.Unix(1, 0))
		})
	}
	w.WriteHeader(a.status)
	_, _ = w.Write(a.body.Bytes()) // Whoever has left needs nothing.
	_ = on.Flush()
	if stop() {
		return true
	}
	<-stopped // It must not touch the next answer of this connection.
	return false
}
