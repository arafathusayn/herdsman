package keyring

import (
	"context"
	"errors"
	"os/exec"
	"strings"
)

// Why a keychain cannot be used. Each needs another step of the person.
var (
	ErrLocked    = errors.New("the keychain is locked")
	ErrNoTool    = errors.New("secret-tool is missing")
	ErrNoSession = errors.New("there is no session bus, as in a login without a desktop")
	ErrUnknown   = errors.New("nobody can tell whether the keychain is locked")
	ErrNoKeyring = errors.New("no keyring answers on the session bus")
)

// secretsName is what every keyring for secret-tool is called on the session bus.
const secretsName = "org.freedesktop.secrets"

// Probe says whether the keychain can be used, without a look at any item that
// herdsman or somebody else keeps there. A locked one can show the person its own
// question; the end of ctx takes that away.
func (s Store) Probe(ctx context.Context) error {
	if s.OS == "darwin" {
		_, _, code, err := s.Run(ctx, "", security, "show-keychain-info")
		switch {
		case ctx.Err() != nil || err == nil && code != 0:
			return ErrLocked // It waits for the password, or may not ask for it.
		case err != nil:
			return s.failed(ctx, err)
		}
		return nil
	}
	// Nothing has this name, so the answer is that nothing was found.
	_, errs, code, err := s.Run(ctx, "", "secret-tool", "lookup", "service", s.Service, "account", "probe")
	switch {
	case errors.Is(err, exec.ErrNotFound):
		return ErrNoTool
	case ctx.Err() != nil:
		return ErrLocked
	case err != nil:
		return s.failed(ctx, err)
	case code != 0 && strings.Contains(errs, secretsName):
		return ErrNoKeyring
	case code != 0 && strings.TrimSpace(errs) != "":
		return ErrNoSession
	}
	// secret-tool does not say that a keyring is locked, only the bus does.
	out, _, code, err := s.Run(ctx, "", "busctl", "--user", "get-property", secretsName, "/org/freedesktop/secrets/aliases/default", "org.freedesktop.Secret.Collection", "Locked")
	switch answer := strings.TrimSpace(out); {
	case err != nil || code != 0:
	case answer == "b true":
		return ErrLocked
	case answer == "b false":
		return nil
	}
	return ErrUnknown
}
