// Package keyring keeps secrets in the system's keychain: with security on macOS
// and with secret-tool on Linux. A secret goes to the tool through its standard
// input, because other programs can see its arguments.
package keyring

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"os/exec"
	"runtime"
	"strings"

	"github.com/arafathusayn/herdsman/internal/identity"
)

// service is the name of all items of herdsman's sign-in.
const service = "herdsman/usage"

// Run starts a tool and returns what it wrote and its exit code. The error is for
// a tool that did not run.
type Run func(ctx context.Context, stdin string, name string, args ...string) (stdout, stderr string, code int, err error)

// Store is the keychain of one system.
type Store struct {
	OS  string // as GOOS
	Run Run
}

// System is the keychain of this machine.
func System() Store { return Store{OS: runtime.GOOS, Run: run} }

func run(ctx context.Context, stdin, name string, args ...string) (string, string, int, error) {
	cmd := exec.CommandContext(ctx, name, args...)
	var out, errs bytes.Buffer
	cmd.Stdin, cmd.Stdout, cmd.Stderr = strings.NewReader(stdin), &out, &errs
	err := cmd.Run()
	if exit, ok := errors.AsType[*exec.ExitError](err); ok && exit.Exited() {
		return out.String(), errs.String(), exit.ExitCode(), nil
	}
	return out.String(), errs.String(), 0, err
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
	tool, args, missing := "secret-tool", []string{"lookup", "service", service, "account", name}, 1
	if s.OS == "darwin" {
		tool, args, missing = "security", []string{"find-generic-password", "-s", service, "-a", name, "-w"}, 44
	}
	out, errs, code, err := s.Run(ctx, "", tool, args...)
	switch {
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
	tool, args, stdin := "secret-tool", []string{"store", "--label=herdsman sign-in", "service", service, "account", name}, text
	if s.OS == "darwin" {
		tool, args = "security", []string{"-i"}
		stdin = fmt.Sprintf("add-generic-password -U -s %q -a %q -w %q\n", service, name, text)
	}
	if _, _, code, err := s.Run(ctx, stdin, tool, args...); err != nil || code != 0 {
		return s.failed(ctx, err)
	}
	if got, err := s.Load(ctx, name); err != nil || !bytes.Equal(got, secret) {
		return errors.New("the keychain did not keep the sign-in")
	}
	return nil
}

// Delete implements identity.Secrets.
func (s Store) Delete(ctx context.Context, name string) error {
	if _, err := s.Load(ctx, name); errors.Is(err, identity.ErrNoSecret) {
		return nil
	}
	tool, args := "secret-tool", []string{"clear", "service", service, "account", name}
	if s.OS == "darwin" {
		tool, args = "security", []string{"delete-generic-password", "-s", service, "-a", name}
	}
	if _, _, code, err := s.Run(ctx, "", tool, args...); err != nil || code != 0 {
		return s.failed(ctx, err)
	}
	return nil
}
