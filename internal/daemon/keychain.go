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
type securityKeychain struct {
	binary string // may read an item without a question; empty: none
	goos   string
	run    keyring.Run
	limit  time.Duration // of each run of the tool
}

// keychainLimit ends a tool that waits, such as for the password of a locked
// keychain that nobody types.
const keychainLimit = 10 * time.Second

func systemKeychain(binary string) securityKeychain {
	return securityKeychain{binary: binary, goos: runtime.GOOS, run: keyring.Tool(), limit: keychainLimit}
}

// itemNotFound is errSecItemNotFound, as the tool ends with it.
const itemNotFound = 44

// ask runs the tool once. The error is for a run without an answer, or with one that is
// cut off; what the tool wrote is in no error, because that could be the secret.
func (k securityKeychain) ask(stdin string, args ...string) (out string, code int, err error) {
	if k.goos != "darwin" {
		return "", 0, fmt.Errorf("the keychain option exists only on macOS")
	}
	ctx, cancel := context.WithTimeout(context.Background(), k.limit)
	defer cancel()
	out, _, code, err = k.run(ctx, stdin, keyring.Security, args...)
	switch {
	case ctx.Err() != nil:
		return "", 0, fmt.Errorf("the macOS keychain did not answer within %s: %w", k.limit, ctx.Err())
	case err != nil && !errors.Is(err, keyring.ErrCut):
		// Not wrapped: a tool that is not there is no item that is not there.
		return "", 0, fmt.Errorf("the macOS keychain's tool did not run: %v", err)
	}
	return out, code, err
}

// change is ask for a run whose output does not count, so it can be cut off.
func (k securityKeychain) change(stdin string, args ...string) (code int, err error) {
	_, code, err = k.ask(stdin, args...)
	if errors.Is(err, keyring.ErrCut) {
		err = nil
	}
	return code, err
}

// toolFailed is what an exit code other than 0 means to a person.
func toolFailed(code int) error {
	return fmt.Errorf("the macOS keychain does not work here (its tool ended with %d); when it is locked, unlock it with: security unlock-keychain", code)
}

// Store gives the secret to the tool through its standard input, because other users of the
// computer can see arguments. It reads the item again, because the tool can end with 0
// although the command in its input failed.
func (k securityKeychain) Store(service, account, secret string) error {
	line, err := keyring.AddLine(service, account, secret, k.binary)
	if err != nil {
		return err
	}
	if code, err := k.change(line, "-i"); err != nil {
		return err
	} else if code != 0 {
		return toolFailed(code)
	}
	got, err := k.Load(service, account)
	if errors.Is(err, keyring.ErrCut) {
		got, err = k.Load(service, account)
	}
	switch {
	case errors.Is(err, os.ErrNotExist) || err == nil && got != secret:
		return errors.New("the macOS keychain did not keep the credential")
	case err != nil:
		return fmt.Errorf("the credential could not be read again after it was stored: %w", err)
	}
	return nil
}

// Load returns os.ErrNotExist only when the tool says so in a whole answer. Everything else
// can pass, and the item can be there.
func (k securityKeychain) Load(service, account string) (string, error) {
	out, code, err := k.ask("", "find-generic-password", "-s", service, "-a", account, "-w")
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
	code, err := k.change("", "delete-generic-password", "-s", service, "-a", account)
	if err == nil && code != 0 && code != itemNotFound {
		return toolFailed(code)
	}
	return err
}

func (d *Daemon) keychain() Keychain {
	if d.cfg.Keychain != nil {
		return d.cfg.Keychain
	}
	return systemKeychain(d.cfg.Executable)
}

// SystemKeychain is the client's keychain reader.
func SystemKeychain() Keychain { return systemKeychain("") }
