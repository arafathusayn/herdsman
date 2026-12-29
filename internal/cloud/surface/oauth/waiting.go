package oauth

import (
	"bytes"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"maps"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/arafathusayn/herdsman/internal/cloud/guard"
)

const (
	// waitingCookie has the request of a tool until its person has said yes or no. See
	// guard.SessionCookie for the prefix.
	waitingCookie = "__Host-herdsman-tool"
	waitingLife   = 10 * time.Minute
	// askedCookie names the sign-in that began from the page of any tool, so that its person
	// hears it when nothing waits any more.
	askedCookie = "__Host-herdsman-tool-asked"
)

// request is what a tool asked for, after all of it was found right.
type request struct {
	ID        string `json:"i"`
	At        int64  `json:"t"` // in milliseconds
	Client    string `json:"c"`
	Redirect  string `json:"r"`
	State     string `json:"s,omitempty"`
	Challenge string `json:"p"`
	// Attempt is the sign-in that began from it, as a hash.
	Attempt string `json:"a,omitempty"`
}

// Waiting is the requests of tools that wait in the browsers of their people. A browser keeps
// its own, sealed with a key of this process, so a stranger can fill nothing here. Only those
// that were answered are remembered, until they are too old anyway.
//
// It implements web.Waiting.
type Waiting struct {
	key []byte
	now func() time.Time

	mu       sync.Mutex
	answered map[string]time.Time // when it is too old, by the id
}

// NewWaiting makes one. The time is that of the server.
func NewWaiting(now func() time.Time) *Waiting {
	key := make([]byte, 32)
	_, _ = rand.Read(key) // It never fails.
	return &Waiting{key: key, now: now, answered: map[string]time.Time{}}
}

func (w *Waiting) code(use string, text []byte) string {
	h := hmac.New(sha256.New, w.key)
	h.Write([]byte(use + "\n"))
	h.Write(text)
	return base64.RawURLEncoding.EncodeToString(h.Sum(nil))
}

func (w *Waiting) seal(a request) string {
	var text bytes.Buffer
	e := json.NewEncoder(&text)
	e.SetEscapeHTML(false) // It would make a cookie of six letters out of one.
	_ = e.Encode(a)        // A struct of texts and a number always has a JSON.
	return base64.RawURLEncoding.EncodeToString(text.Bytes()) + "." + w.code("waiting", text.Bytes())
}

// begin starts the time of a request.
func (w *Waiting) begin(a request) (string, request) {
	a.ID, a.At = rand.Text(), w.now().UnixMilli()
	return w.seal(a), a
}

// of gives the request that waits in a browser, unless it was changed, is too old, or is there
// twice. An answered one is there too: see answer.
func (w *Waiting) of(r *http.Request) (a request, ok bool) {
	sealed, ok := guard.Cookie(r, waitingCookie)
	if !ok {
		return request{}, false
	}
	body, code, _ := strings.Cut(sealed, ".")
	text, err := base64.RawURLEncoding.Strict().DecodeString(body)
	if err != nil || !hmac.Equal([]byte(code), []byte(w.code("waiting", text))) || json.Unmarshal(text, &a) != nil {
		return request{}, false
	}
	age := w.now().Sub(time.UnixMilli(a.At))
	return a, age >= 0 && age < waitingLife
}

// shown is the mark that a form carries: which request its page was about, and for whom. An
// answer counts only for both.
func (w *Waiting) shown(a request, person string) string {
	return w.code("shown", []byte(a.ID+"\n"+person))
}

// answer says whether this is the first answer to a request. Afterwards there is no other one.
func (w *Waiting) answer(a request) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	now := w.now()
	maps.DeleteFunc(w.answered, func(_ string, over time.Time) bool { return !now.Before(over) })
	if _, twice := w.answered[a.ID]; twice {
		return false
	}
	w.answered[a.ID] = time.UnixMilli(a.At).Add(waitingLife)
	return true
}

// unanswered takes an answer back that led to nothing, so that the person can try again.
func (w *Waiting) unanswered(a request) {
	w.mu.Lock()
	defer w.mu.Unlock()
	delete(w.answered, a.ID)
}

// Began implements web.Waiting.
func (w *Waiting) Began(rw http.ResponseWriter, r *http.Request, shown, attempt string) {
	if shown != "" {
		guard.SetCookie(rw, askedCookie, w.code("asked", []byte(attempt)), waitingLife)
	}
	a, ok := w.of(r)
	if !ok || !hmac.Equal([]byte(shown), []byte(w.shown(a, ""))) {
		return // The sign-in is for nothing that waits here, and Finished will see that.
	}
	a.Attempt = w.code("attempt", []byte(attempt))
	guard.SetCookie(rw, waitingCookie, w.seal(a), time.UnixMilli(a.At).Add(waitingLife).Sub(w.now()))
}

// Finished implements web.Waiting. A request that another site planted here does not lead
// anybody to its question who only wanted to sign in. Whoever came from the page of a tool and
// has no request any more goes to the address of the questions too: there it says to start again.
func (w *Waiting) Finished(rw http.ResponseWriter, r *http.Request, attempt string) string {
	if a, ok := w.of(r); ok && a.Attempt != "" && hmac.Equal([]byte(a.Attempt), []byte(w.code("attempt", []byte(attempt)))) {
		guard.SetCookie(rw, askedCookie, "", 0)
		return consent
	}
	w.Over(rw)
	if asked, ok := guard.Cookie(r, askedCookie); ok && hmac.Equal([]byte(asked), []byte(w.code("asked", []byte(attempt)))) {
		return consent
	}
	return ""
}

// Over implements web.Waiting.
func (w *Waiting) Over(rw http.ResponseWriter) {
	guard.SetCookie(rw, waitingCookie, "", 0)
	guard.SetCookie(rw, askedCookie, "", 0)
}
