// Package webhook checks that a report comes from a task tool. It has no address and reads
// nothing out of a report but its time: a report only causes an earlier read.
package webhook

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"sync"
	"time"

	"github.com/arafathusayn/herdsman/internal/cloud/secret"
	"github.com/arafathusayn/herdsman/internal/cloud/vault"
)

const (
	sizeLimit = 1 << 20
	// remembered is how many reports are known when they come again.
	remembered = 4096
)

// Rule says how a tool signs: HMAC-SHA256 over the whole body, in hexadecimal digits.
type Rule struct {
	// Header has the signature.
	Header string
	// Time is the field at the top of the body with the time of sending, in milliseconds
	// of Unix time. A report that is further from our time than Window is refused. With
	// "", the tool signs no time, and an old report can come again after a restart or
	// after many others.
	// With a Time, Window has to be more than nothing.
	Time   string
	Window time.Duration
}

var (
	// ErrRefused says that the report is not from the tool, or too old. It does not say
	// what was wrong, and is the same for a connection that does not exist.
	ErrRefused = errors.New("the report was refused")
	// ErrTooLong says that the report is longer than one of a tool can be.
	ErrTooLong = errors.New("the report is too long")
	// ErrUnread says that the report or the secret could not be read, so the tool should
	// send it again.
	ErrUnread = errors.New("the report could not be checked")
)

// Keys opens the secret of a place. The vault does.
type Keys interface {
	Open(context.Context, vault.Place) (secret.Text, error)
}

// Report is a report whose signature is right.
type Report struct {
	Body []byte
	// Again says that the same report came before.
	Again bool
}

type mark [sha256.Size]byte

// Checker checks reports, and remembers the last ones until the process ends.
type Checker struct {
	keys Keys
	now  func() time.Time

	mu    sync.Mutex
	known map[mark]bool
	// ring has the known ones in the order in which they came. next is the oldest.
	ring []mark
	next int
}

// New makes a Checker.
func New(keys Keys) *Checker {
	return &Checker{keys: keys, now: time.Now, known: map[mark]bool{}}
}

// Check reads a report to its end and checks it for the connection of p. The caller limits
// how long the body may take to arrive.
func (c *Checker) Check(ctx context.Context, p vault.Place, r Rule, h http.Header, body io.Reader) (Report, error) {
	p.Purpose = vault.Webhook
	raw, err := io.ReadAll(io.LimitReader(body, sizeLimit+1))
	if err != nil {
		return Report{}, ErrUnread
	}
	if len(raw) > sizeLimit {
		return Report{}, ErrTooLong
	}
	key, err := c.keys.Open(ctx, p)
	unknown := errors.Is(err, vault.ErrNone)
	if err != nil && !unknown {
		return Report{}, ErrUnread
	}
	// Without a secret it computes as well, so that the time tells nobody which
	// connections there are.
	code := hmac.New(sha256.New, secret.Reveal(key))
	code.Write(raw)
	if right := hmac.Equal(signature(h.Values(r.Header)), code.Sum(nil)); !right || unknown || !c.fresh(r, raw) {
		return Report{}, ErrRefused
	}
	return Report{Body: raw, Again: c.again(p, raw)}, nil
}

// signature gives the bytes of a single signature that is well written, or nil.
func signature(given []string) []byte {
	if len(given) != 1 || len(given[0]) != hex.EncodedLen(sha256.Size) {
		return nil
	}
	s, err := hex.DecodeString(given[0])
	if err != nil {
		return nil
	}
	return s
}

func (c *Checker) fresh(r Rule, raw []byte) bool {
	if r.Time == "" {
		return true
	}
	var fields map[string]json.RawMessage
	var at int64
	if json.Unmarshal(raw, &fields) != nil || json.Unmarshal(fields[r.Time], &at) != nil {
		return false
	}
	return r.Window > 0 && c.now().Sub(time.UnixMilli(at)).Abs() <= r.Window
}

// again remembers a report by its own bytes. A number in a header is not signed, so the
// same report could come with another one.
func (c *Checker) again(p vault.Place, raw []byte) bool {
	// The length shows where the name ends.
	h := sha256.New()
	fmt.Fprintf(h, "%d %s", len(p.Connection), p.Connection)
	h.Write(raw)
	m := mark(h.Sum(nil))
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.known[m] {
		return true
	}
	if len(c.ring) < remembered {
		c.ring = append(c.ring, m)
	} else {
		delete(c.known, c.ring[c.next])
		c.ring[c.next] = m
		c.next = (c.next + 1) % remembered
	}
	c.known[m] = true
	return false
}
