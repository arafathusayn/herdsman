// Package message is the adjutant message channel's commands (`herdsman
// message ...`), ported from the skill's former message scripts: the public
// grammar of the old message front (status, wait, read, release, ack, send, hold,
// unhold) and the commands it does not front (register, courier,
// card-watch, resume-goal, authority, leak-gate). Each keeps its script's
// arguments, environment variables and defaults, output lines, exit codes
// and file effects; the inbox rules live in internal/inbox.
//
// No command runs bash, jq, nc or herdr as a program: herdr is reached
// through its socket (internal/herdr), events through a subscription.
package message

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strconv"
	"sync"
	"time"

	"github.com/arafathusayn/herdsman/internal/herdr"
	"github.com/arafathusayn/herdsman/internal/inbox"
	"github.com/arafathusayn/herdsman/internal/settings"
)

// Env is one command run: its environment, output and herdr.
type Env struct {
	// Getenv reads the environment (os.Getenv in the binary).
	Getenv func(string) string
	Stdout io.Writer
	Stderr io.Writer
	Client *herdr.Client
	// Now and Sleep are the clock (nil: the real one).
	Now   func() time.Time
	Sleep func(time.Duration)
	// Events opens event subscriptions (nil: herdr's, through Client).
	Events Events
	// Executable is the running herdsman binary, for the binary setup proof.
	Executable string
	// JSON prints machine output (--json): one object per status or event.
	JSON bool
	// Ctx bounds herdr calls (nil: background).
	Ctx context.Context
	// Verifier checks a caller's or a peer's live identity (nil: the Herdr
	// TUI's, through Client). Every identity check goes through it.
	Verifier inbox.Verifier
	// Generation is the generation that a route's own step enrolls a name in.
	// Zero, for a command, is the one the name has: only a route that starts
	// its agents again begins another.
	Generation int
	// Stopping, once closed, ends wait, courier and card-watch at their next
	// step (nil: never). A call to herdr that runs then is not cut off: a
	// check that fails for it would hold or refuse a good message.
	Stopping <-chan struct{}

	ch      *inbox.Channel
	own     *owner // lock ownership, shared with sub-runs (owner.go)
	ownOnce sync.Once

	// Parsed common settings (commonSettings).
	settingsDone          bool
	healthAfter, lockWait string
	eventReadMax          int
}

// verifier is the one identity check of the channel commands.
func (e *Env) verifier() inbox.Verifier {
	if e.Verifier != nil {
		return e.Verifier
	}
	return inbox.VerifierFor(e.Client)
}

func (e *Env) ctx() context.Context {
	if e.Ctx == nil {
		return context.Background()
	}
	return e.Ctx
}

func (e *Env) env(k string) string {
	if e.Getenv == nil {
		return os.Getenv(k)
	}
	return e.Getenv(k)
}

// envDefault is ${K:-def}.
func (e *Env) envDefault(k, def string) string {
	if v := e.env(k); v != "" {
		return v
	}
	return def
}

func (e *Env) now() time.Time {
	if e.Now == nil {
		return time.Now()
	}
	return e.Now()
}

func (e *Env) unix() int64 { return e.now().Unix() }

func (e *Env) sleep(d time.Duration) {
	switch {
	case e.Sleep != nil:
		e.Sleep(d)
	case e.Stopping != nil:
		t := time.NewTimer(d)
		defer t.Stop()
		select {
		case <-t.C:
		case <-e.Stopping:
		}
	default:
		time.Sleep(d)
	}
}

func (e *Env) stopping() bool {
	select {
	case <-e.Stopping:
		return true
	default:
		return false
	}
}

// sleeper is the sleep that the inbox waits with.
func (e *Env) sleeper() func(time.Duration) {
	if e.Stopping == nil {
		return e.Sleep
	}
	return e.sleep
}

// exitErr ends a command with a code; msg, when set, goes to stderr.
type exitErr struct {
	code int
	msg  string
}

func (x *exitErr) Error() string { return x.msg }

// die is the scripts' die: the message on stderr, exit 2.
func die(format string, a ...any) error {
	return &inbox.Fatal{Msg: fmt.Sprintf(format, a...)}
}

// exitWith ends the command with code and nothing more on stderr.
func exitWith(code int) error { return &exitErr{code: code} }

// finish turns a command's error into its exit code, printing a die
// message, and frees every lock the run still holds, as the scripts' exit
// trap does.
func (e *Env) finish(err error) int {
	e.releaseAll()
	if err == nil {
		return 0
	}
	if msg, ok := inbox.IsFatal(err); ok {
		fmt.Fprintln(e.Stderr, msg)
		return 2
	}
	if x, ok := errors.AsType[*exitErr](err); ok {
		if x.msg != "" {
			fmt.Fprintln(e.Stderr, x.msg)
		}
		return x.code
	}
	fmt.Fprintln(e.Stderr, err)
	return 2
}

// options are the inbox settings of the environment.
func (e *Env) options(readOnly bool) inbox.Options {
	return inbox.Options{
		Dir: e.env("HERDSMAN_INBOX"), Preflight: e.env("HERDSMAN_PREFLIGHT"),
		HealthAfter: e.healthAfter, LockWait: e.lockWait, ReadOnly: readOnly, Now: e.Now, Sleep: e.sleeper(),
	}
}

// open is root_init. An unset or empty HERDSMAN_INBOX is a missing
// required setting: the shared line, exit 2 (A25).
func (e *Env) open(readOnly bool) error {
	if !e.settingsDone {
		if err := e.commonSettings(); err != nil {
			return err
		}
	}
	if e.env("HERDSMAN_INBOX") == "" {
		return settingError(settings.Missing("HERDSMAN_INBOX"))
	}
	// A file-mode writer refuses an inbox the daemon owns (design 12.1).
	if !readOnly && inbox.DaemonOwned(e.env("HERDSMAN_INBOX")) {
		return die("%s", inbox.DaemonOwnedLine)
	}
	ch, err := inbox.OpenChannel(e.options(readOnly), e.Executable)
	if err != nil {
		return err
	}
	ch.Owner = e.owner().ownedBy
	e.ch = ch
	return nil
}

func (e *Env) path(names ...string) string { return e.ch.Path(names...) }

// pane is $HERDR_PANE_ID.
func (e *Env) pane() string { return e.env("HERDR_PANE_ID") }

// lockChannel is lock: the queue lock or die.
func (e *Env) lockChannel() (*inbox.Lock, error) {
	l, err := e.take(e.path(inbox.ChannelLock), e.ch.LockWait, false, nil)
	if err != nil {
		return nil, err
	}
	if l == nil {
		return nil, die("channel lock busy; retry with backoff, never auto-remove")
	}
	return l, nil
}

// tryChannel is try_lock: the queue lock, or nil when busy.
func (e *Env) tryChannel() *inbox.Lock {
	l, _ := e.take(e.path(inbox.ChannelLock), e.ch.LockWait, false, nil)
	return l
}

// tryMutation is mutation_lock: the shared input lock, or nil when busy.
func (e *Env) tryMutation() (*inbox.Lock, error) { return e.takeMutation(e.ch.LockWait) }

// takeMutation takes the shared input lock (tries attempts); as its new
// owner the process first publishes any waiting exposure (e93bcc1), under
// the ownership mutex, so a signal frees the lock only before the fold or
// after it is listed. A publication failure frees the lock and refuses the
// mutation; nil without an error means the lock stayed busy or the run is
// draining (nothing is folded then).
func (e *Env) takeMutation(tries int) (*inbox.Lock, error) {
	return e.take(e.path(inbox.MutationLock), tries, true, e.ch.FoldExposure)
}

// errDisplayBusy is a display call that did not get the input lock.
var errDisplayBusy = errors.New("display lock busy")

// display is display_call: a display metadata report or a notification,
// under the shared input lock taken briefly (six tries).
func (e *Env) display(call func(ctx context.Context) error) error {
	l, err := e.takeMutation(6)
	if err != nil {
		return err
	}
	if l == nil {
		return errDisplayBusy
	}
	err = call(e.ctx())
	if rerr := e.release(l); rerr != nil {
		return die("cannot release display owner")
	}
	return err
}

// reportMetadata is `pane report-metadata <pane> --source <source>` with a
// token set or cleared (value nil) and a time to live (0: none).
func (e *Env) reportMetadata(pane, source, token string, value *string, ttlMS int) error {
	return e.display(func(ctx context.Context) error {
		params := map[string]any{"pane_id": pane, "source": source, "tokens": map[string]*string{token: value}}
		if ttlMS > 0 {
			params["ttl_ms"] = ttlMS
		}
		return e.Client.Call(ctx, "pane.report_metadata", params, nil)
	})
}

// showNotification is `notification show <title> --body <body> --sound
// request`; true when herdr showed it.
func (e *Env) showNotification(title, body string) bool {
	shown := false
	err := e.display(func(ctx context.Context) error {
		var err error
		shown, err = e.Client.ShowNotification(ctx, herdr.Notification{Title: title, Body: body, Sound: "request"})
		return err
	})
	return err == nil && shown
}

// kv is a JSON object that keeps its key order, as jq builds one.
type kv []struct {
	K string
	V any
}

func obj(pairs ...any) kv {
	var o kv
	for i := 0; i+1 < len(pairs); i += 2 {
		o = append(o, struct {
			K string
			V any
		}{pairs[i].(string), pairs[i+1]})
	}
	return o
}

func (o kv) MarshalJSON() ([]byte, error) {
	var b bytes.Buffer
	b.WriteByte('{')
	for i, p := range o {
		if i > 0 {
			b.WriteByte(',')
		}
		k, _ := compact(p.K)
		b.Write(k)
		b.WriteByte(':')
		v, err := compact(p.V)
		if err != nil {
			return nil, err
		}
		b.Write(v)
	}
	b.WriteByte('}')
	return b.Bytes(), nil
}

// compact is jq -c: one line, no HTML escapes, no newline.
func compact(v any) ([]byte, error) {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	return bytes.TrimRight(b.Bytes(), "\n"), nil
}

// pretty is jq's default output: two-space indent, a final newline.
func pretty(v any) []byte {
	c, _ := compact(v)
	var b bytes.Buffer
	_ = json.Indent(&b, c, "", "  ")
	b.WriteByte('\n')
	return b.Bytes()
}

// line is jq -c output: one line with a newline.
func line(v any) []byte {
	c, _ := compact(v)
	return append(c, '\n')
}

// raw prints a decoded value as jq -r does.
func raw(v any) string {
	switch x := v.(type) {
	case nil:
		return "null"
	case string:
		return x
	case json.Number:
		return x.String()
	case bool:
		return strconv.FormatBool(x)
	}
	c, _ := compact(v)
	return string(c)
}

// sortedCompact is jq -Sc: keys sorted at every depth, one line.
func sortedCompact(v any) string {
	c, _ := compact(v) // maps marshal with sorted keys
	return string(c)
}

// decodeFile reads and decodes a JSON file (no checks; callers check).
func decodeFile(p string) (any, error) {
	b, err := inbox.ReadFile(p)
	if err != nil {
		return nil, err
	}
	return inbox.Decode(b)
}

// toAny turns a value into decoded JSON (maps, json.Number), for Equal.
func toAny(v any) any {
	b, _ := json.Marshal(v)
	out, _ := inbox.Decode(b)
	return out
}
