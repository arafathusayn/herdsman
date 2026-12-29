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

func newAnswer(rule Rule) *answer {
	a := &answer{header: http.Header{"Cache-Control": {"no-store"}, "X-Content-Type-Options": {"nosniff"}}}
	if rule.inBrowser() {
		maps.Copy(a.header, pageHeaders())
	}
	return a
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

// done says that something was done, and not only asked for. A browser hears it by being sent
// to another page.
func (a *answer) done() bool { return a.status < 400 }

// call is one request while it is answered.
type call struct {
	who SignIns
	ctx context.Context // of the request
	// signIn is the one that the answer is for. It is followed until the answer is out.
	signIn *people.Answer
	// changes says that the call makes a change. Whoever made one hears that it is made,
	// also when it was the end of their own access.
	changes bool
	// undo takes back what the call has made for a caller who does not hear of it. When it is
	// there, what the caller sent cannot be used again.
	undo func(context.Context)
	// inBrowser says that the answer is for a browser.
	inBrowser bool
	// ifHeard says that what the call made is worth something only when the answer arrives, so
	// it is taken back also when the connection breaks. A browser has a session only then.
	ifHeard bool
}

type callKey struct{}

// Made says that a call has made something, such as a session, and used up what the caller
// sent for it. From then on each refusal says to sign in again, and none that the same
// request can work later. When no answer that says it is done goes out, whatever the reason,
// undo runs once. Its context does not end with the call. On a route for a browser it also
// runs when the connection fails while the answer goes out.
func Made(ctx context.Context, undo func(context.Context)) {
	if c, ok := ctx.Value(callKey{}).(*call); ok {
		c.undo = undo
	}
}

// MadeIfHeard is Made for what is worth nothing to a program that missed the answer. As on a
// route for a browser, undo also runs when the connection fails while the answer goes out.
func MadeIfHeard(ctx context.Context, undo func(context.Context)) {
	Made(ctx, undo)
	if c, ok := ctx.Value(callKey{}).(*call); ok {
		c.ifHeard = true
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

// about changes whom the answer is for. Nil is nobody.
func (c *call) about(signIn *people.Answer) {
	if c.signIn != nil {
		c.signIn.Close()
	}
	c.signIn = signIn
}

// held says whether an answer needs a sign-in that still counts.
func (c *call) held(a *answer) bool { return c.signIn != nil && !(c.changes && a.done()) }

// refusal is what a trouble means to this caller.
func (c *call) refusal(err error) error {
	if c.undo != nil {
		return people.ErrNotSignedIn
	}
	return err
}

// may asks directly before an answer goes out.
func (c *call) may(a *answer) error {
	switch {
	case c.held(a):
		return c.signIn.May()
	case c.undo != nil:
		return c.ctx.Err() // Whoever has left does not hear of it.
	}
	return nil
}

// release says whether an answer may go to the connection now. If not, or when it does not
// say that something was done, what the call has made is taken back.
func (c *call) release(a *answer) bool {
	free := a != aborted && c.may(a) == nil
	if c.undo != nil && !(free && a.done()) {
		c.takeBack() // What still goes out is a refusal.
	}
	return free
}

// takeBack runs undo, once. The answer is for nobody then, because undo ends the sign-in that
// it followed.
func (c *call) takeBack() {
	if undo := c.undo; undo != nil {
		c.undo = nil
		c.about(nil)
		undo(context.WithoutCancel(c.ctx))
	}
}

// send writes an answer, and says whether it is out as a whole.
func (c *call) send(w http.ResponseWriter, a *answer) bool {
	whole := c.write(w, a)
	if !whole && c.ifHeard {
		c.takeBack()
	}
	return whole
}

// write writes an answer that is released. When the sign-in ends while the caller has not
// taken all of it, the rest stays here.
func (c *call) write(w http.ResponseWriter, a *answer) bool {
	maps.Copy(w.Header(), a.header)
	w.Header().Set("Content-Length", strconv.Itoa(a.body.Len()))
	on, stopped, stop := http.NewResponseController(w), make(chan struct{}), func() bool { return true }
	if !c.release(a) {
		return false
	}
	if c.held(a) {
		stop = context.AfterFunc(c.signIn.Context, func() {
			defer close(stopped)
			_ = on.SetWriteDeadline(time.Unix(1, 0))
		})
	}
	w.WriteHeader(a.status)
	_, err := w.Write(a.body.Bytes())
	if err == nil {
		err = on.Flush()
	}
	if stop() {
		return err == nil || errors.Is(err, errors.ErrUnsupported)
	}
	<-stopped // It must not touch the next answer of this connection.
	return false
}
