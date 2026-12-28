package cloudlink

import (
	"context"
	"crypto/rand"
	"errors"
	"time"

	"github.com/arafathusayn/herdsman/sdk/cloud"
)

// whole is how long a sign-in may take. The Cloud's challenge lives as long.
const whole = 5 * time.Minute

// attempt is a sign-in that is under way. What it brings counts only when Finish claims
// it, so nothing changes for a person who went away.
type attempt struct {
	id        string
	client    *cloud.Client
	slot      *slot
	provider  Provider
	challenge string

	ctx     context.Context
	cancel  context.CancelFunc
	address chan string
	wants   chan struct{} // it waits for the client's secret
	secret  chan string
	done    chan struct{} // closed when proof and err are set
	proof   Proof
	err     error
}

// start sends the person to the provider.
func (l *Link) start(client *cloud.Client, kept *slot, at Provider, challenge string) (*attempt, error) {
	a := &attempt{id: rand.Text(), client: client, slot: kept, provider: at, challenge: challenge,
		address: make(chan string, 1), wants: make(chan struct{}), secret: make(chan string), done: make(chan struct{})}
	a.ctx, a.cancel = context.WithTimeout(l.ctx, whole)
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.closed {
		a.cancel()
		return nil, ErrOvertaken
	}
	if l.attempt != nil {
		l.attempt.cancel()
	}
	l.attempt = a
	// Nothing holds the proof any more when nobody claims it in time.
	context.AfterFunc(a.ctx, func() { l.drop(a) })
	l.background.Go(func() {
		defer close(a.done)
		a.proof, a.err = l.ports.Prover.Prove(a.ctx, at, cloud.Nonce(client.Address(), challenge), a)
	})
	return a, nil
}

// find gives the sign-in that is under way when it has this id, or nil.
func (l *Link) find(id string) *attempt {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.attempt != nil && l.attempt.id == id {
		return l.attempt
	}
	return nil
}

// drop ends a sign-in, or with nil the one that is under way. It says whether that was
// still there.
func (l *Link) drop(a *attempt) bool {
	l.mu.Lock()
	now := l.attempt
	there := now != nil && (a == nil || a == now)
	if there {
		l.attempt = nil
	}
	l.mu.Unlock()
	if there {
		now.cancel()
	}
	return there
}

// Show implements Dialog.
func (a *attempt) Show(address string) { a.address <- address }

// Secret implements Dialog.
func (a *attempt) Secret(ctx context.Context) (string, error) {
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
