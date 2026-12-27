package web

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"fmt"
	"math/big"
	"net"
	"regexp"
	"sync"
	"time"

	"github.com/arafathusayn/herdsman/internal/weblink"
)

// Pairing: the token in the URL only lets a browser ask to pair. The server
// prints a one-time code in the terminal that runs `herdsman web`, and the
// browser must send that code back. So a leaked URL is not enough: the person
// must also see the terminal. A paired browser gets a device secret, which
// it sends as a bearer token; it is good until the server stops.

const (
	pairTTL      = 2 * time.Minute
	pairAttempts = 5
	maxPending   = 8
	maxPaired    = 64
	// Guessing is bounded across requests too: after maxFailures wrong codes
	// the link's token is replaced, so each leaked link allows that many
	// guesses in all, and the terminal prints the new link.
	maxFailures = 20
)

// PairNotice is what the terminal shows for one pairing request.
type PairNotice struct {
	Code    string
	Device  string
	Remote  string
	Expires time.Time
}

type pairing struct {
	code     string
	device   string
	expires  time.Time
	attempts int
}

type pairedDevice struct {
	name string
	used uint64
}

type devices struct {
	mu  sync.Mutex
	now func() time.Time
	// token is the link's token. It lives under the same lock as the
	// requests, so a request can never open on a token that was just
	// replaced.
	token    string
	pending  map[string]*pairing     // by sha256 of the pairing secret
	paired   map[string]pairedDevice // sha256 of the device secret -> name and last use
	failures int                     // wrong codes since the token was last replaced
	seq      uint64
}

func newDevices(token string) *devices {
	return &devices{now: time.Now, token: token, pending: map[string]*pairing{}, paired: map[string]pairedDevice{}}
}

func (d *devices) tokenOK(t string) bool {
	return t != "" && subtle.ConstantTimeCompare([]byte(t), []byte(d.token)) == 1
}

// validToken reports whether t is the current link token.
func (d *devices) validToken(t string) bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.tokenOK(t)
}

// link is the digest of the current link token.
func (d *devices) link() string {
	d.mu.Lock()
	defer d.mu.Unlock()
	return weblink.Digest(d.token)
}

// errOldToken is a link whose token was replaced, or one from another run.
var errOldToken = errors.New("old link token")

func secret() string {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}
	return hex.EncodeToString(b)
}

func digest(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

func newCode() string {
	n, err := rand.Int(rand.Reader, big.NewInt(1_000_000))
	if err != nil {
		panic(err)
	}
	return fmt.Sprintf("%06d", n.Int64())
}

// begin opens a pairing request for a link's token and returns its secret
// and code.
func (d *devices) begin(token, device string) (sec, code string, expires time.Time, err error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if !d.tokenOK(token) {
		return "", "", time.Time{}, errOldToken
	}
	now := d.now()
	for k, p := range d.pending {
		if now.After(p.expires) {
			delete(d.pending, k)
		}
	}
	if len(d.pending) >= maxPending {
		return "", "", time.Time{}, fmt.Errorf("too many open pairing requests; wait %s", pairTTL)
	}
	sec, code, expires = secret(), newCode(), now.Add(pairTTL)
	d.pending[digest(sec)] = &pairing{code: code, device: device, expires: expires}
	return sec, code, expires, nil
}

// pending reports whether a pairing secret names a live request.
func (d *devices) isPending(sec string) bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	p, ok := d.pending[digest(sec)]
	return ok && !d.now().After(p.expires)
}

// errPair explains a failed code check to the browser.
type errPair struct {
	msg  string
	left int
	gone bool
	// token is the link's new token when the wrong codes reached
	// maxFailures: the old one is replaced and every open request has ended.
	token string
}

func (e *errPair) Error() string { return e.msg }

// confirm checks a code. On success it ends the request and returns a new
// device secret; a request dies after too many wrong codes or when it expires.
func (d *devices) confirm(sec, code string) (string, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	key := digest(sec)
	p, ok := d.pending[key]
	if !ok || d.now().After(p.expires) {
		delete(d.pending, key)
		return "", &errPair{msg: "This pairing request expired. Open the URL again.", gone: true}
	}
	if subtle.ConstantTimeCompare([]byte(code), []byte(p.code)) != 1 {
		p.attempts++
		d.failures++
		if d.failures >= maxFailures {
			d.failures = 0
			clear(d.pending)
			d.token = NewToken()
			return "", &errPair{msg: "Too many wrong codes for this link. Open the new link that the terminal printed.", gone: true, token: d.token}
		}
		left := pairAttempts - p.attempts
		if left <= 0 {
			delete(d.pending, key)
			return "", &errPair{msg: "Too many wrong codes. Open the URL again for a new code.", gone: true}
		}
		return "", &errPair{msg: "That code is wrong.", left: left}
	}
	delete(d.pending, key)
	dev := secret()
	key = digest(dev)
	if _, ok := d.paired[key]; !ok && len(d.paired) >= maxPaired {
		var oldestKey string
		var oldestUsed uint64
		for k, entry := range d.paired {
			if oldestKey == "" || entry.used < oldestUsed {
				oldestKey, oldestUsed = k, entry.used
			}
		}
		delete(d.paired, oldestKey)
	}
	d.seq++
	d.paired[key] = pairedDevice{name: p.device, used: d.seq}
	return dev, nil
}

func (d *devices) isPaired(dev string) bool {
	if dev == "" {
		return false
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	key := digest(dev)
	entry, ok := d.paired[key]
	if !ok {
		return false
	}
	d.seq++
	entry.used = d.seq
	d.paired[key] = entry
	return true
}

var (
	uaOS = []struct {
		re   *regexp.Regexp
		name string
	}{
		{regexp.MustCompile(`iPhone`), "iPhone"},
		{regexp.MustCompile(`iPad`), "iPad"},
		{regexp.MustCompile(`Android`), "Android"},
		{regexp.MustCompile(`Macintosh|Mac OS X`), "macOS"},
		{regexp.MustCompile(`Windows`), "Windows"},
		{regexp.MustCompile(`CrOS`), "ChromeOS"},
		{regexp.MustCompile(`Linux`), "Linux"},
	}
	uaBrowser = []struct {
		re   *regexp.Regexp
		name string
	}{
		{regexp.MustCompile(`Edg/`), "Edge"},
		{regexp.MustCompile(`Firefox/|FxiOS/`), "Firefox"},
		{regexp.MustCompile(`Chrome/|CriOS/`), "Chrome"},
		{regexp.MustCompile(`Safari/`), "Safari"},
	}
)

// describeDevice names a browser for the terminal, e.g. "Safari on iPhone".
func describeDevice(ua string) string {
	browser, os := "A browser", "an unknown system"
	for _, b := range uaBrowser {
		if b.re.MatchString(ua) {
			browser = b.name
			break
		}
	}
	for _, o := range uaOS {
		if o.re.MatchString(ua) {
			os = o.name
			break
		}
	}
	return browser + " on " + os
}

func remoteIP(addr string) string {
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		return addr
	}
	return host
}
