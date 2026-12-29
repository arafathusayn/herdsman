package googleid

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/arafathusayn/herdsman/internal/cloud/people"
	"github.com/arafathusayn/herdsman/internal/idtoken"
)

const (
	// keysAddress is fixed. A token cannot name another one.
	keysAddress = "https://www.googleapis.com/oauth2/v3/certs"

	maxKeys      = 1 << 20
	fetchTimeout = 10 * time.Second

	// Between these two, Google says how long its keys can be kept.
	leastFresh, mostFresh = 5 * time.Minute, 24 * time.Hour
	// keptOver is how long known keys still count when Google cannot be reached.
	keptOver = 6 * time.Hour
	// A key that nobody knows is looked for this often at most, however many tokens
	// name one.
	gapAfterAnswer, gapAfterFailure = time.Minute, 10 * time.Second
)

// Fetch gets the keys and how long they stay fresh.
type Fetch func(context.Context) (idtoken.KeySet, time.Duration, error)

// Published gets the keys that Google publishes.
func Published(client http.Client) Fetch {
	client.Timeout = fetchTimeout
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return func(ctx context.Context) (idtoken.KeySet, time.Duration, error) {
		var set idtoken.KeySet
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, keysAddress, nil)
		if err != nil {
			return set, 0, err
		}
		res, err := client.Do(req)
		if err != nil {
			return set, 0, err
		}
		defer res.Body.Close()
		raw, err := io.ReadAll(io.LimitReader(res.Body, maxKeys+1))
		if err != nil || res.StatusCode != http.StatusOK || len(raw) > maxKeys || json.Unmarshal(raw, &set) != nil {
			return idtoken.KeySet{}, 0, errors.New("the keys of Google cannot be read")
		}
		return set, maxAge(res.Header.Get("Cache-Control")), nil
	}
}

func maxAge(header string) time.Duration {
	for part := range strings.SplitSeq(header, ",") {
		if value, ok := strings.CutPrefix(strings.ToLower(strings.TrimSpace(part)), "max-age="); ok {
			if seconds, err := strconv.ParseUint(value, 10, 31); err == nil {
				return time.Duration(seconds) * time.Second
			}
		}
	}
	return 0
}

// Keys keeps the keys between requests. One fetch runs at a time, and a slow one holds
// nobody whose key is known.
type Keys struct {
	fetch Fetch
	now   func() time.Time

	mu         sync.Mutex
	set        idtoken.KeySet
	freshUntil time.Time
	tried      time.Time
	failed     bool
	running    chan struct{} // Closed when the fetch that runs now is over.
}

// NewKeys makes Keys that fetch nothing before the first token comes.
func NewKeys(fetch Fetch, now func() time.Time) *Keys { return &Keys{fetch: fetch, now: now} }

// with gives a set that has this key.
func (k *Keys) with(ctx context.Context, id string) (idtoken.KeySet, error) {
	k.mu.Lock()
	now := k.now()
	known := k.set.Has(id) && now.Before(k.freshUntil.Add(keptOver))
	if known && now.Before(k.freshUntil) {
		defer k.mu.Unlock()
		return k.set, nil
	}
	if k.running == nil && k.mayTry(now) {
		k.running = make(chan struct{})
		k.tried = now
		go k.refresh(context.WithoutCancel(ctx), k.running) // The next request wants the keys too.
	}
	set, running := k.set, k.running
	k.mu.Unlock()
	if known {
		return set, nil
	}
	if running != nil {
		select {
		case <-running:
		case <-ctx.Done():
			return idtoken.KeySet{}, people.ErrUnavailable
		}
	}
	k.mu.Lock()
	defer k.mu.Unlock()
	switch now := k.now(); {
	case k.set.Has(id) && now.Before(k.freshUntil.Add(keptOver)):
		return k.set, nil
	case k.failed, running == nil: // Nobody asked Google about this one.
		return idtoken.KeySet{}, people.ErrUnavailable
	}
	return idtoken.KeySet{}, people.Refusal{Reason: people.BadProof}
}

func (k *Keys) mayTry(now time.Time) bool {
	gap := gapAfterAnswer
	if k.failed {
		gap = gapAfterFailure
	}
	since := now.Sub(k.tried)
	return since < 0 || since >= gap
}

func (k *Keys) refresh(ctx context.Context, done chan struct{}) {
	ctx, cancel := context.WithTimeout(ctx, fetchTimeout)
	defer cancel()
	set, fresh, err := k.fetch(ctx)
	k.mu.Lock()
	defer k.mu.Unlock()
	if k.failed = err != nil || set.Empty(); !k.failed {
		k.set, k.freshUntil = set, k.now().Add(min(max(fresh, leastFresh), mostFresh))
	}
	k.running = nil
	close(done)
}
