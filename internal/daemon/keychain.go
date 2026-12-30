package daemon

import (
	"context"
	"errors"
	"fmt"
	"os"
	"runtime"
	"strings"
	"time"

	"github.com/arafathusayn/herdsman/internal/identity/keyring"
)

// Keychain stores and deletes the keychain option's credentials (7.5):
// service herdsman/<route>, account <name>.
type Keychain interface {
	Store(service, account, secret string) error
	Load(service, account string) (string, error)
	Delete(service, account string) error
}

// securityKeychain is the macOS login Keychain through the security tool,
// with access limited to the herdsman binary. An item is the plain secret, so
// that older and newer versions of herdsman read what the other one wrote.
//
// macOS compares the program that asks with those that an item is for, and here
// that is the tool, not herdsman. So it asks a person about each read of a
// secret and each change of an item, but not about a look without the secret.
type securityKeychain struct {
	binary   string // the one program that an item is for; empty: none is named
	goos     string
	run      keyring.Run
	limit    time.Duration   // of a run that asks no person
	person   time.Duration   // of a run for which macOS can ask a person
	stopping <-chan struct{} // closed when the daemon stops, which ends each run; nil: never
	notice   time.Duration   // after which a run seems to wait for a person
	waits    func(string)    // told once about such a run; nil: nobody
}

// The limits end a tool that waits: for its keychain, or for a person, who
// first has to see the question.
const (
	keychainLimit = 10 * time.Second
	personLimit   = 2 * time.Minute
	personNotice  = 3 * time.Second // longer than a run takes that asks nobody
)

func systemKeychain(binary string) securityKeychain {
	return securityKeychain{binary: binary, goos: runtime.GOOS, run: keyring.Tool(), limit: keychainLimit, person: personLimit, notice: personNotice}
}

var errKeychainStopped = errors.New("the daemon is stopping, so it did not wait for the macOS keychain; the next start goes on")

// unanswered reports whether err leaves open what the keychain has.
func unanswered(err error) bool {
	return errors.Is(err, errKeychainStopped) || errors.Is(err, context.DeadlineExceeded)
}

// itemNotFound is errSecItemNotFound, as the tool ends with it.
const itemNotFound = 44

// ask runs the tool once, within limit. The error is for a run without an answer, or with
// one that is cut off; what the tool wrote is in no error, because that could be the secret.
func (k securityKeychain) ask(limit time.Duration, stdin string, args ...string) (out string, code int, err error) {
	if k.goos != "darwin" {
		return "", 0, fmt.Errorf("the keychain option exists only on macOS")
	}
	ctx, end := k.bounded(limit)
	defer end()
	if ctx.Err() == nil {
		out, _, code, err = k.run(ctx, stdin, keyring.Security, args...)
	}
	switch {
	case errors.Is(context.Cause(ctx), errKeychainStopped):
		return "", 0, errKeychainStopped
	case ctx.Err() != nil && limit == k.person:
		return "", 0, fmt.Errorf("macOS may have asked whether the program security may use the keychain, and nobody answered within %s: %w", limit, ctx.Err())
	case ctx.Err() != nil:
		return "", 0, fmt.Errorf("the macOS keychain did not answer within %s: %w", limit, ctx.Err())
	case err != nil && !errors.Is(err, keyring.ErrCut):
		// Not wrapped: a tool that is not there is no item that is not there.
		return "", 0, fmt.Errorf("the macOS keychain's tool did not run: %v", err)
	}
	return out, code, err
}

// bounded is a context that ends with the limit, and at once when the daemon stops.
func (k securityKeychain) bounded(limit time.Duration) (ctx context.Context, end func()) {
	ctx, cancel := context.WithTimeout(context.Background(), limit)
	ctx, stop := context.WithCancelCause(ctx)
	select {
	case <-k.stopping:
		stop(errKeychainStopped)
	default:
	}
	go func() {
		seems := time.NewTimer(k.notice)
		defer seems.Stop()
		for {
			select {
			case <-k.stopping:
				stop(errKeychainStopped)
				return
			case <-ctx.Done():
				return
			case <-seems.C:
				if k.waits != nil && limit == k.person {
					k.waits(fmt.Sprintf("macOS may be asking a person whether the program security may use the keychain; the daemon waits for the answer for up to %s", limit))
				}
			}
		}
	}()
	return ctx, func() { stop(nil); cancel() }
}

// change is ask for a run whose output does not count, so it can be cut off.
func (k securityKeychain) change(limit time.Duration, stdin string, args ...string) (code int, err error) {
	_, code, err = k.ask(limit, stdin, args...)
	if errors.Is(err, keyring.ErrCut) {
		err = nil
	}
	return code, err
}

// toolFailed is what an exit code other than 0 means to a person.
func toolFailed(code int) error {
	return fmt.Errorf("the macOS keychain refused (its tool ended with %d): it can be locked, or a person said no to the question of macOS. Unlock it with: security unlock-keychain", code)
}

// Store gives the secret to the tool through its standard input, because other users of the
// computer can see arguments. The tool ends with the code of the command in its input. Then
// a look without the secret, for which macOS asks nobody, shows whether there is an item at
// all. It can be the old one, so an error leaves open which secret it has.
func (k securityKeychain) Store(service, account, secret string) error {
	line, err := keyring.AddLine(service, account, secret, k.binary)
	if err != nil {
		return err
	}
	if code, err := k.change(k.person, line, "-i"); err != nil {
		return err
	} else if code != 0 {
		return toolFailed(code)
	}
	code, err := k.change(k.limit, "", "find-generic-password", "-s", service, "-a", account)
	switch {
	case err != nil:
		return fmt.Errorf("the credential was stored, but not looked at: %w", err)
	case code == itemNotFound:
		return errors.New("the macOS keychain did not keep the credential")
	case code != 0:
		return toolFailed(code)
	}
	return nil
}

// Load returns os.ErrNotExist only when the tool says so in a whole answer. Everything else
// can pass, and the item can be there.
func (k securityKeychain) Load(service, account string) (string, error) {
	out, code, err := k.ask(k.person, "", "find-generic-password", "-s", service, "-a", account, "-w")
	switch {
	case err != nil:
		return "", err
	case code == itemNotFound:
		return "", os.ErrNotExist
	case code != 0:
		return "", toolFailed(code)
	}
	return strings.TrimSpace(out), nil
}

// Delete is done when there is no such item.
func (k securityKeychain) Delete(service, account string) error {
	code, err := k.change(k.limit, "", "delete-generic-password", "-s", service, "-a", account)
	if err == nil && code != 0 && code != itemNotFound {
		return toolFailed(code)
	}
	return err
}

func (d *Daemon) keychain() Keychain {
	k, tool := d.cfg.Keychain.(securityKeychain)
	switch {
	case d.cfg.Keychain == nil:
		k = systemKeychain(d.cfg.Executable)
	case !tool:
		return d.cfg.Keychain
	}
	k.stopping = d.stopping
	k.waits = func(s string) { d.logf("%s", s) }
	return k
}

// SystemKeychain is the client's keychain reader.
func SystemKeychain() Keychain { return systemKeychain("") }
