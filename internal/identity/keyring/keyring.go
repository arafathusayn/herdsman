// Package keyring keeps secrets in the system's keychain: with security on macOS
// and with secret-tool on Linux. A secret goes to the tool through its standard
// input, because other programs can see its arguments.
package keyring

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"os/exec"
	"runtime"
	"strings"
	"time"

	"github.com/arafathusayn/herdsman/internal/identity"
)

// security is named in full, so that no other program of this name in PATH gets the
// secret. secret-tool has no fixed place on Linux.
const security = "/usr/bin/security"

// Run starts a tool and returns what it wrote and its exit code. The error is for
// a tool that did not run, or exec.ErrWaitDelay for one that did well while its output
// can be cut off.
type Run func(ctx context.Context, stdin string, name string, args ...string) (stdout, stderr string, code int, err error)

// longest is a little less than the 4096 bytes that security reads as one line. It
// would take the rest of a longer line as a command of its own.
const longest = 4000

// Store is the keychain of one system.
type Store struct {
	OS  string // as GOOS
	Run Run
	// Service keeps the items of two installations apart.
	Service string
}

// System is the keychain of this machine, for the installation with this home.
func System(home string) Store {
	sum := sha256.Sum256([]byte(home))
	return Store{OS: runtime.GOOS, Run: run, Service: "herdsman/usage/" + hex.EncodeToString(sum[:6])}
}

func run(ctx context.Context, stdin, name string, args ...string) (string, string, int, error) {
	cmd := exec.CommandContext(ctx, name, args...)
	var out, errs bytes.Buffer
	cmd.Stdin, cmd.Stdout, cmd.Stderr = strings.NewReader(stdin), &out, &errs
	cmd.WaitDelay = time.Second // A child of the tool can hold its output open.
	err := cmd.Run()
	if exit, ok := errors.AsType[*exec.ExitError](err); ok && exit.Exited() {
		return out.String(), errs.String(), exit.ExitCode(), nil
	}
	return out.String(), errs.String(), 0, err
}

// errCut is a read that may have only a part of the item. It can work later.
var errCut = errors.New("the keychain's tool did not end its answer in time")

// do runs a tool whose output does not count, so it can be cut off.
func (s Store) do(ctx context.Context, stdin, tool string, args ...string) (errs string, code int, err error) {
	_, errs, code, err = s.Run(ctx, stdin, tool, args...)
	if errors.Is(err, exec.ErrWaitDelay) {
		err = nil
	}
	return errs, code, err
}

// The error does not have the tool's own words, which could have the secret.
func (s Store) failed(ctx context.Context, err error) error {
	switch {
	case ctx.Err() != nil:
		return ctx.Err()
	case s.OS == "darwin":
		return errors.New("the macOS keychain does not work here; unlock it with: security unlock-keychain")
	case errors.Is(err, exec.ErrNotFound):
		return errors.New("secret-tool is missing; on Debian and Ubuntu it is in the package libsecret-tools")
	}
	return errors.New("the keyring does not work here; it needs a desktop session with an unlocked keyring")
}

// Load implements identity.Secrets.
func (s Store) Load(ctx context.Context, name string) ([]byte, error) {
	tool, args, missing := "secret-tool", []string{"lookup", "service", s.Service, "account", name}, 1
	if s.OS == "darwin" {
		tool, args, missing = security, []string{"find-generic-password", "-s", s.Service, "-a", name, "-w"}, 44
	}
	out, errs, code, err := s.Run(ctx, "", tool, args...)
	switch {
	case errors.Is(err, exec.ErrWaitDelay):
		return nil, errCut
	case err != nil:
		return nil, s.failed(ctx, err)
	// secret-tool has one exit code for no item and for no keyring. It says
	// something only about the second.
	case code == missing && (s.OS == "darwin" || strings.TrimSpace(errs) == ""):
		return nil, identity.ErrNoSecret
	case code != 0:
		return nil, s.failed(ctx, nil)
	}
	raw, err := base64.RawURLEncoding.DecodeString(strings.TrimSpace(out))
	if err != nil {
		return nil, errors.New("the keychain has an item of herdsman that herdsman did not write")
	}
	return raw, nil
}

// Save implements identity.Secrets. It reads the item again, because the tools do
// not always say that they failed.
func (s Store) Save(ctx context.Context, name string, secret []byte) error {
	// This text has no character that a tool reads as something else.
	text := base64.RawURLEncoding.EncodeToString(secret)
	tool, args, stdin := "secret-tool", []string{"store", "--label=herdsman sign-in", "service", s.Service, "account", name}, text
	if s.OS == "darwin" {
		tool, args = security, []string{"-i"}
		stdin = fmt.Sprintf("add-generic-password -U -s %q -a %q -w %q\n", s.Service, name, text)
	}
	if s.OS == "darwin" && len(stdin) > longest {
		return errors.New("the provider's refresh token is too long for the macOS keychain's tool")
	}
	if _, code, err := s.do(ctx, stdin, tool, args...); err != nil || code != 0 {
		return s.failed(ctx, err)
	}
	if got, err := s.Load(ctx, name); !errors.Is(err, errCut) && (err != nil || !bytes.Equal(got, secret)) {
		return errors.New("the keychain did not keep the sign-in")
	}
	return nil
}

// Delete implements identity.Secrets.
func (s Store) Delete(ctx context.Context, name string) error {
	if _, err := s.Load(ctx, name); errors.Is(err, identity.ErrNoSecret) {
		return nil
	}
	tool, args := "secret-tool", []string{"clear", "service", s.Service, "account", name}
	if s.OS == "darwin" {
		tool, args = security, []string{"delete-generic-password", "-s", s.Service, "-a", name}
	}
	if _, code, err := s.do(ctx, "", tool, args...); err != nil || code != 0 {
		return s.failed(ctx, err)
	}
	return nil
}
