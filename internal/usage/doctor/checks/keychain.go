package checks

import (
	"context"
	"errors"
	"time"

	"github.com/arafathusayn/herdsman/internal/usage/doctor"
)

// Why a keychain does not work. Any other error is one that nobody foresaw.
var (
	ErrLocked    = errors.New("the keychain is locked")
	ErrNoTool    = errors.New("secret-tool is missing")
	ErrNoSession = errors.New("there is no session bus")
	ErrUnknown   = errors.New("nobody can tell whether the keychain is locked")
	ErrNoKeyring = errors.New("no keyring answers on the session bus")
)

// keychainWait is how long a keychain has for its answer. One that asks the person for
// a password does not answer.
const keychainWait = 10 * time.Second

// KeychainCheck looks whether the system's keychain can keep the sign-in.
type KeychainCheck struct {
	OS string // as GOOS
	// Probe tries the keychain, and looks at no item in it.
	Probe    func(ctx context.Context) error
	Packages Packages
}

// Name implements doctor.Check.
func (KeychainCheck) Name() string { return "keychain" }

// Look implements doctor.Check.
func (c KeychainCheck) Look(ctx context.Context) []doctor.Finding {
	_, err := Once(keychainWait, func(ctx context.Context) (struct{}, error) { return struct{}{}, c.Probe(ctx) })(ctx)
	if errors.Is(err, ErrStuck) {
		err = ErrLocked // It waits for somebody.
	}
	return []doctor.Finding{c.finding(err)}
}

func (c KeychainCheck) finding(err error) doctor.Finding {
	mac := c.OS == "darwin"
	switch {
	case err == nil:
		return ok("it is open")
	case mac && errors.Is(err, ErrLocked):
		return failed("security unlock-keychain", "the macOS keychain is locked")
	case mac:
		return failed("security default-keychain", "the macOS keychain does not work here; the command says which one is in use")
	case errors.Is(err, ErrLocked):
		return failed("seahorse", "the keyring is locked; unlock the one for the login there")
	case errors.Is(err, ErrUnknown):
		return skipped("seahorse", "the keyring answers, but not whether it is locked; look there whether the one for the login is open")
	case errors.Is(err, ErrNoTool):
		return failed(c.Packages.Install("secret-tool"), "secret-tool is missing, which keeps the sign-in in the keyring")
	case errors.Is(err, ErrNoSession):
		return failed("systemctl --user start dbus.socket", "there is no session bus, as in a login over SSH; without a desktop, sign in at the desktop of this machine")
	case errors.Is(err, ErrNoKeyring):
		return failed(c.Packages.Install("gnome-keyring"), "no keyring answers on the session bus")
	}
	return failed("busctl --user status org.freedesktop.secrets", "the keyring does not work here; the command says what runs")
}
