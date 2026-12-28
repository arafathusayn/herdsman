package webhook

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"testing/iotest"
	"time"

	"github.com/arafathusayn/herdsman/internal/cloud/vault"
	"github.com/arafathusayn/herdsman/internal/cloud/vault/memory"
	"github.com/arafathusayn/herdsman/internal/cloud/vault/vaulttest"
)

var (
	now     = time.UnixMilli(1_760_000_000_000)
	timed   = Rule{Header: "X-Signature", Time: "sentAt", Window: time.Minute}
	untimed = Rule{Header: "X-Signature"}
)

func sign(key, body string) string {
	h := hmac.New(sha256.New, []byte(key))
	io.WriteString(h, body)
	return hex.EncodeToString(h.Sum(nil))
}

func start(t *testing.T) *Checker {
	t.Helper()
	v, err := vault.New(t.Context(), new(memory.Store), "installation", vaulttest.Master(t, 1))
	if err != nil {
		t.Fatal(err)
	}
	for n := range 2 {
		if err := v.Put(t.Context(), vaulttest.Place(n, vault.Webhook), fmt.Appendf(nil, "secret-%d", n)); err != nil {
			t.Fatal(err)
		}
	}
	// The key for calls of the same connection signs nothing.
	if err := v.Put(t.Context(), vaulttest.Place(0, vault.API), []byte("api-0")); err != nil {
		t.Fatal(err)
	}
	c := New(v)
	c.now = func() time.Time { return now }
	return c
}

func (c *Checker) check(connection int, r Rule, body string, signatures ...string) (Report, error) {
	h := http.Header{}
	for _, s := range signatures {
		h.Add("X-Signature", s)
	}
	return c.Check(context.Background(), vaulttest.Place(connection, vault.Webhook), r, h, strings.NewReader(body))
}

func at(d time.Duration) string { return fmt.Sprintf(`{"sentAt":%d}`, now.Add(d).UnixMilli()) }

func TestOnlyASignedReportIsTaken(t *testing.T) {
	c, body := start(t), `{"a": 1}`
	good := sign("secret-0", body)
	if r, err := c.check(0, untimed, body, good); err != nil || string(r.Body) != body || r.Again {
		t.Fatal(r, err)
	}
	for name, signatures := range map[string][]string{
		"none": nil, "empty": {""}, "no hexadecimal": {"zz"}, "short": {good[:62]}, "longer": {good + "00"}, "with a letter after it": {good + "z"}, "with half a byte after it": {good + "0"}, "with a word before it": {"sha256=" + good},
		"two": {good, good}, "of another connection": {sign("secret-1", body)}, "of the key for calls": {sign("api-0", body)}, "without a key": {sign("", body)},
		"of another body": {sign("secret-0", `{"a":1}`)}, "one bit": {string(good[0]^1) + good[1:]},
	} {
		if _, err := c.check(0, untimed, body, signatures...); !errors.Is(err, ErrRefused) {
			t.Errorf("a signature %s: %v", name, err)
		}
	}
	if _, err := c.check(5, untimed, body, sign("", body)); !errors.Is(err, ErrRefused) {
		t.Error("a connection that does not exist:", err)
	}
	old := vaulttest.Place(0, vault.Webhook)
	old.Version = 2
	if _, err := c.Check(t.Context(), old, untimed, http.Header{"X-Signature": {good}}, strings.NewReader(body)); !errors.Is(err, ErrRefused) {
		t.Error("the secret of an earlier connection:", err)
	}
	if r, err := c.Check(t.Context(), vaulttest.Place(0, vault.API), untimed, http.Header{"X-Signature": {sign("api-0", body)}}, strings.NewReader(body)); !errors.Is(err, ErrRefused) {
		t.Error("the key for calls was taken as a secret:", r, err)
	}
}

func TestAnOldReportIsRefused(t *testing.T) {
	c := start(t)
	for name, body := range map[string]string{"now": at(0), "a minute ago": at(-time.Minute), "in a minute": at(time.Minute)} {
		if _, err := c.check(0, timed, body, sign("secret-0", body)); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
	for name, body := range map[string]string{
		"older": at(-time.Minute - 1e6), "later": at(time.Minute + 1e6), "no time": "{}", "a time as text": `{"sentAt":"1760000000000"}`, "null": `{"sentAt":null}`, "zero": `{"sentAt":0}`,
		"in seconds": `{"sentAt":1760000000}`, "too large": `{"sentAt":9223372036854775807}`, "too small": `{"sentAt":-9223372036854775808}`, "deeper": `{"a":` + at(0) + `}`, "no JSON": "x", "a list": "[]",
	} {
		if _, err := c.check(0, timed, body, sign("secret-0", body)); !errors.Is(err, ErrRefused) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestARuleWithATimeNeedsAWindow(t *testing.T) {
	c, body := start(t), at(0)
	for _, window := range []time.Duration{0, -time.Minute} {
		if _, err := c.check(0, Rule{Header: "X-Signature", Time: "sentAt", Window: window}, body, sign("secret-0", body)); !errors.Is(err, ErrRefused) {
			t.Errorf("a window of %v: %v", window, err)
		}
	}
}

func TestTheNameOfAConnectionEndsSomewhere(t *testing.T) {
	c := start(t)
	one, two := vaulttest.Place(0, vault.Webhook), vaulttest.Place(0, vault.Webhook)
	one.Connection, two.Connection = "a", "a\nb"
	if c.again(one, []byte("b\nc")) || c.again(two, []byte("c")) {
		t.Error("two connections have the same report")
	}
	two.Connection = "ab"
	if c.again(one, []byte("bcd")) || c.again(two, []byte("cd")) {
		t.Error("two connections have the same report")
	}
}

func TestTheSameReportIsKnown(t *testing.T) {
	c := start(t)
	again := func(connection int, body string) bool {
		t.Helper()
		r, err := c.check(connection, untimed, body, sign(fmt.Sprint("secret-", connection), body))
		if err != nil {
			t.Fatal(err)
		}
		return r.Again
	}
	if _, err := c.check(0, untimed, "a", "00"); !errors.Is(err, ErrRefused) {
		t.Fatal(err)
	}
	if again(0, "a") {
		t.Error("a forged report made the real one look like a second one")
	}
	if !again(0, "a") || again(1, "a") {
		t.Error("a report is not known for its own connection only")
	}
	for n := range remembered - 2 {
		again(0, fmt.Sprint("filling ", n))
	}
	if !again(0, "a") {
		t.Error("the oldest was forgotten too early")
	}
	again(0, "one more")
	if again(0, "a") || len(c.known) != remembered || len(c.ring) != remembered {
		t.Errorf("%d reports are kept in %d places, want %d", len(c.known), len(c.ring), remembered)
	}
}

func TestTheSizeOfAReportIsLimited(t *testing.T) {
	c := start(t)
	longest := strings.Repeat("a", sizeLimit)
	if _, err := c.check(0, untimed, longest, sign("secret-0", longest)); err != nil {
		t.Error("the longest one:", err)
	}
	endless := &counting{}
	if _, err := c.Check(t.Context(), vaulttest.Place(0, vault.Webhook), untimed, nil, endless); !errors.Is(err, ErrTooLong) || endless.n > 2*sizeLimit {
		t.Errorf("%v after %d bytes", err, endless.n)
	}
}

type counting struct{ n int }

func (c *counting) Read(p []byte) (int, error) { c.n += len(p); return len(p), nil }

func TestWhatCannotBeCheckedMayComeAgain(t *testing.T) {
	c := start(t)
	body := iotest.TimeoutReader(iotest.OneByteReader(bytes.NewReader([]byte("ab"))))
	if _, err := c.Check(t.Context(), vaulttest.Place(0, vault.Webhook), untimed, nil, body); !errors.Is(err, ErrUnread) {
		t.Error("a body that breaks off:", err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := c.Check(ctx, vaulttest.Place(0, vault.Webhook), untimed, http.Header{"X-Signature": {sign("secret-0", "a")}}, strings.NewReader("a")); !errors.Is(err, ErrUnread) {
		t.Error("a store that does not answer:", err)
	}
}
