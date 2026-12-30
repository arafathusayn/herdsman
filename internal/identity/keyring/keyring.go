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
	"os"
	"os/exec"
	"runtime"
	"slices"
	"strings"
	"time"

	"github.com/arafathusayn/herdsman/internal/identity"
)

// Security is the macOS tool. It is named in full, so that no other program of this name in
// PATH gets the secret. secret-tool has no fixed place on Linux.
const Security = "/usr/bin/security"

// Run starts a tool and returns what it wrote and its exit code. The error is for
// a tool that did not run, or ErrCut.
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
	return Store{OS: runtime.GOOS, Run: Tool(), Service: "herdsman/usage/" + hex.EncodeToString(sum[:6])}
}

// Tool is the Run of this machine.
func Tool() Run { return runWithin(time.Second) }

// AddLine is the line for the standard input of `security -i` that keeps secret as an item.
// trusted is the one program that may read the item without a question, or empty. The tool
// reads some characters as something else, also between quotes, so a word with one of them
// is an error, and so is a line that is too long. No error has any of the words.
func AddLine(service, account, secret, trusted string) (string, error) {
	line := "add-generic-password -U"
	for _, word := range []struct{ name, flag, text string }{
		{"service", "-s", service}, {"account", "-a", account}, {"secret", "-w", secret}, {"program", "-T", trusted},
	} {
		if word.flag == "-T" && word.text == "" {
			continue
		}
		if strings.ContainsFunc(word.text, misread) {
			return "", fmt.Errorf("the macOS keychain's tool cannot take the %s: it has a quote, a backslash or a control character", word.name)
		}
		line += " " + word.flag + ` "` + word.text + `"`
	}
	if line += "\n"; len(line) > longest {
		return "", fmt.Errorf("the service, the account, the secret and the program are too long together for the macOS keychain's tool, which takes %d bytes", longest)
	}
	return line, nil
}

// misread reports whether security does not take r between double quotes as it is.
func misread(r rune) bool { return r < ' ' || r == 0x7f || r == '"' || r == '\\' }

// runWithin is a Run that waits so long for the rest of the output when the tool has
// ended. A child of the tool can hold it open, and can still write to it. The output
// goes through pipes of its own, because exec.Cmd does not say that it was cut off
// when the tool ended with another code than 0.
func runWithin(drain time.Duration) Run {
	return func(ctx context.Context, stdin, name string, args ...string) (stdout, stderr string, code int, err error) {
		cmd := exec.CommandContext(ctx, name, args...)
		cmd.Stdin, cmd.WaitDelay = strings.NewReader(stdin), drain
		var texts [2]bytes.Buffer
		var readers, writers [2]*os.File
		defer func() {
			for _, f := range slices.Concat(readers[:], writers[:]) {
				_ = f.Close() // Again for some, and for none that was not opened.
			}
		}()
		for i := range readers {
			if readers[i], writers[i], err = os.Pipe(); err != nil {
				return "", "", 0, err
			}
		}
		cmd.Stdout, cmd.Stderr = writers[0], writers[1]
		if err := cmd.Start(); err != nil {
			return "", "", 0, err
		}
		read := make(chan error, len(readers))
		for i := range readers {
			_ = writers[i].Close() // Or the end of the output would never come.
			go func() {
				_, err := texts[i].ReadFrom(readers[i])
				read <- err
			}()
		}
		err = cmd.Wait()
		until := func(end time.Time) {
			for _, r := range readers {
				if r.SetReadDeadline(end) != nil {
					_ = r.Close()
				}
			}
		}
		until(time.Now().Add(drain))
		stop := context.AfterFunc(ctx, func() { until(time.Now()) })
		defer stop()
		cut := errors.Join(<-read, <-read) != nil
		if exit, ok := errors.AsType[*exec.ExitError](err); ok && exit.Exited() {
			code, err = exit.ExitCode(), nil
		}
		if err == nil && cut {
			err = ErrCut
		}
		return texts[0].String(), texts[1].String(), code, err
	}
}

// ErrCut says that the output of a tool can miss a part, beside its real exit code. It
// can work later.
var ErrCut = errors.New("the keychain's tool did not end its answer in time")

// write runs a tool that changes an item. Its output does not count, so it can be cut
// off.
func (s Store) write(ctx context.Context, stdin, tool string, args ...string) error {
	_, _, code, err := s.Run(ctx, stdin, tool, args...)
	if errors.Is(err, ErrCut) {
		err = nil
	}
	if err != nil || code != 0 {
		return s.failed(ctx, err)
	}
	return nil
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
		tool, args, missing = Security, []string{"find-generic-password", "-s", s.Service, "-a", name, "-w"}, 44
	}
	out, errs, code, err := s.Run(ctx, "", tool, args...)
	switch {
	case errors.Is(err, ErrCut) && ctx.Err() == nil:
		return nil, ErrCut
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
		line, err := AddLine(s.Service, name, text, "")
		if err != nil {
			return fmt.Errorf("the sign-in cannot be kept: %w", err)
		}
		tool, args, stdin = Security, []string{"-i"}, line
	}
	if err := s.write(ctx, stdin, tool, args...); err != nil {
		return err
	}
	got, err := s.Load(ctx, name)
	if errors.Is(err, ErrCut) {
		got, err = s.Load(ctx, name)
	}
	if err != nil || !bytes.Equal(got, secret) {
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
		tool, args = Security, []string{"delete-generic-password", "-s", s.Service, "-a", name}
	}
	return s.write(ctx, "", tool, args...)
}
