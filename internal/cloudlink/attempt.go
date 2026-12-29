package cloudlink

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/arafathusayn/herdsman/sdk/cloud"
)

// whole is how long a sign-in may take. The Cloud's challenge lives as long.
const whole = 5 * time.Minute

// attempt is a sign-in that is under way. What it brings counts only when Finish claims
// it, so nothing changes for a person who went away.
type attempt struct {
	login     *login
	provider  Provider
	challenge string
	// clouds is the client's secret that the Cloud gave. When it is empty, the caller is
	// asked. It never changes, so after a refusal no other secret is tried.
	clouds string

	ctx     context.Context
	cancel  context.CancelFunc
	address chan string
	wants   chan struct{} // it waits for the client's secret
	secret  chan string
	done    chan struct{} // closed when the rest is set
	proof   Proof
	err     error
	used    bool // the provider demanded the secret, and got the one of the Cloud
}

// Format keeps the secrets out of everything that fmt writes.
func (a *attempt) Format(w fmt.State, _ rune) { _, _ = io.WriteString(w, "an attempt") }

// maxSecret is the most bytes that a client's secret can have.
const maxSecret = 256

// canBeSecret looks at what a Cloud gave, which can be nothing. A Cloud can give anything, and
// this goes to the provider and to the keychain.
func canBeSecret(given string) bool {
	return len(given) <= maxSecret && !strings.ContainsFunc(given, func(r rune) bool { return r <= ' ' || r > '~' })
}

// supersede ends the sign-in that is under way, because the person asks for something else
// now. One that has not come to start yet does not begin any more.
func (l *Link) supersede() (asked uint64) {
	l.mu.Lock()
	asked, stop := l.detach()
	l.mu.Unlock()
	stop()
	return asked
}

// detach is supersede for a caller who has l.mu, and who calls stop without it.
func (l *Link) detach() (asked uint64, stop func()) {
	stop = func() {}
	if l.attempt != nil {
		stop = l.attempt.cancel
	}
	l.attempt = nil
	l.asked++
	return l.asked, stop
}

// start sends the person to the provider. clouds is the secret that the Cloud gave, or empty,
// and asked is from supersede.
func (l *Link) start(lg *login, at Provider, challenge, clouds string, asked uint64) (*attempt, error) {
	a := &attempt{login: lg, provider: at, challenge: challenge, clouds: clouds,
		address: make(chan string, 1), wants: make(chan struct{}), secret: make(chan string), done: make(chan struct{})}
	a.ctx, a.cancel = context.WithTimeout(l.ctx, whole)
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.closed || l.asked != asked {
		a.cancel()
		return nil, ErrOvertaken
	}
	l.attempt = a
	// Nothing holds the proof any more when nobody claims it in time.
	context.AfterFunc(a.ctx, func() { l.drop(a) })
	l.background.Go(func() {
		defer close(a.done)
		a.proof, a.err = l.ports.Prover.Prove(a.ctx, at, cloud.Nonce(lg.client.Address(), challenge), a)
	})
	return a, nil
}

// find gives the sign-in that is under way when it has this id, or nil.
func (l *Link) find(id string) *attempt {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.attempt != nil && l.attempt.login.id == id {
		return l.attempt
	}
	return nil
}

// drop ends a sign-in, unless it is not the one under way any more.
func (l *Link) drop(a *attempt) {
	l.mu.Lock()
	there := l.attempt == a
	if there {
		l.attempt = nil
	}
	l.mu.Unlock()
	if there {
		a.cancel()
	}
}

// Show implements Dialog.
func (a *attempt) Show(address string) { a.address <- address }

// Secret implements Dialog. The caller hears nothing of a secret that the Cloud gave.
func (a *attempt) Secret(ctx context.Context) (string, error) {
	if a.clouds != "" {
		a.used = true
		return a.clouds, nil
	}
	select {
	case a.wants <- struct{}{}:
	case <-ctx.Done():
		return "", ctx.Err()
	}
	select {
	case secret := <-a.secret:
		return secret, nil
	case <-ctx.Done():
		return "", ctx.Err()
	}
}

// failure is why the provider gave no proof.
func (a *attempt) failure() error {
	if errors.Is(a.err, context.Canceled) || errors.Is(a.err, context.DeadlineExceeded) {
		return ErrOvertaken
	}
	if a.used && errors.Is(a.err, ErrClientRefused) {
		return ErrCloudsSecret
	}
	return a.err
}

// shown waits for the address that the person has to open.
func (a *attempt) shown(ctx context.Context) (string, error) {
	select {
	case address := <-a.address:
		return address, nil
	case <-a.done:
		select {
		case address := <-a.address: // Both came at once.
			return address, nil
		default:
			return "", a.failure()
		}
	case <-ctx.Done():
		return "", ctx.Err()
	}
}

// proven waits until the person has been at the provider, or until a secret is needed.
func (a *attempt) proven(ctx context.Context, secret string) (needsSecret bool, err error) {
	if secret != "" {
		select {
		case a.secret <- secret:
		case <-a.done:
		case <-ctx.Done():
			return false, ctx.Err()
		}
	}
	select {
	case <-a.wants:
		return true, nil
	case <-a.done:
		if a.err != nil {
			return false, a.failure()
		}
		return false, nil
	case <-ctx.Done():
		return false, ctx.Err()
	}
}
