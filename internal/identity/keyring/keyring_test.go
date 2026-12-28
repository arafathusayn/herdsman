package keyring_test

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"regexp"
	"runtime"
	"strings"
	"testing"

	"github.com/arafathusayn/herdsman/internal/identity"
	"github.com/arafathusayn/herdsman/internal/identity/keyring"
)

// tool behaves as security or secret-tool do.
type tool struct {
	t     *testing.T
	item  string
	fault string // what it says on standard error, when it does not work
	lost  bool   // it says that it saved, and did not
	seen  []string
}

var added = regexp.MustCompile(`^add-generic-password -U -s "herdsman/usage" -a "sign-in" -w "([A-Za-z0-9_-]+)"\n$`)

func (f *tool) run(_ context.Context, stdin, name string, args ...string) (string, string, int, error) {
	f.seen = append(f.seen, name+" "+strings.Join(args, " "))
	mac := name == "/usr/bin/security"
	missing := map[bool]int{true: 44, false: 1}[mac]
	if f.fault != "" {
		return "", f.fault, 1, nil
	}
	switch args[0] {
	case "find-generic-password", "lookup":
		if f.item == "" {
			return "", map[bool]string{true: "The specified item could not be found in the keychain.\n"}[mac], missing, nil
		}
		return f.item + map[bool]string{true: "\n"}[mac], "", 0, nil
	case "-i":
		got := added.FindStringSubmatch(stdin)
		if got == nil {
			f.t.Errorf("security got %q", stdin)
			return "", "", 0, nil
		}
		stdin = got[1]
		fallthrough
	case "store":
		if !f.lost {
			f.item = stdin
		}
		return "", "", 0, nil
	case "delete-generic-password", "clear":
		f.item = ""
		return "", "", 0, nil
	}
	f.t.Errorf("%s %q", name, args)
	return "", "", 2, nil
}

func TestAnItem(t *testing.T) {
	secret := "{\"refresh\":\"1//a'b\\\"c $HOME\"}\n"
	for _, os := range []string{"darwin", "linux"} {
		f := &tool{t: t}
		s := keyring.Store{OS: os, Run: f.run, Service: "herdsman/usage"}
		if _, err := s.Load(t.Context(), "sign-in"); !errors.Is(err, identity.ErrNoSecret) {
			t.Errorf("%s: %v", os, err)
		}
		if err := s.Delete(t.Context(), "sign-in"); err != nil {
			t.Errorf("%s: %v", os, err)
		}
		if err := s.Save(t.Context(), "sign-in", []byte(secret)); err != nil {
			t.Errorf("%s: %v", os, err)
		}
		if got, err := s.Load(t.Context(), "sign-in"); err != nil || string(got) != secret {
			t.Errorf("%s: %q, %v", os, got, err)
		}
		if strings.Contains(strings.Join(f.seen, "\n"), f.item) {
			t.Errorf("%s: the secret is in an argument: %q", os, f.seen)
		}
		if err := s.Delete(t.Context(), "sign-in"); err != nil || f.item != "" {
			t.Errorf("%s: %v", os, err)
		}
		f.lost = true
		if err := s.Save(t.Context(), "sign-in", []byte(secret)); err == nil {
			t.Errorf("%s: it was not kept, and nobody said so", os)
		}
	}
}

// A keychain that does not work is not one without the item.
func TestAKeychainThatDoesNotWork(t *testing.T) {
	for _, os := range []string{"darwin", "linux"} {
		f := &tool{t: t, fault: "Cannot autolaunch D-Bus without X11 PLANTED"}
		s := keyring.Store{OS: os, Run: f.run, Service: "herdsman/usage"}
		_, loadErr := s.Load(t.Context(), "sign-in")
		for _, err := range []error{loadErr, s.Save(t.Context(), "sign-in", []byte("x")), s.Delete(t.Context(), "sign-in")} {
			if err == nil || errors.Is(err, identity.ErrNoSecret) || strings.Contains(err.Error(), "PLANTED") {
				t.Errorf("%s: %v", os, err)
			}
		}
	}
	s := keyring.Store{OS: "linux", Run: func(context.Context, string, string, ...string) (string, string, int, error) {
		return "", "", 0, exec.ErrNotFound
	}}
	if _, err := s.Load(t.Context(), "sign-in"); err == nil || !strings.Contains(err.Error(), "libsecret-tools") {
		t.Error(err)
	}
}

func TestTwoInstallationsDoNotShareAnItem(t *testing.T) {
	a, b := keyring.System("/a/.herdsman-private"), keyring.System("/b/.herdsman-private")
	if a.Service == b.Service || a.Service != keyring.System("/a/.herdsman-private").Service {
		t.Errorf("%q, %q", a.Service, b.Service)
	}
}

func TestATokenThatIsTooLongIsNotCut(t *testing.T) {
	f := &tool{t: t}
	s := keyring.Store{OS: "darwin", Run: f.run, Service: "herdsman/usage"}
	if err := s.Save(t.Context(), "sign-in", make([]byte, 4000)); err == nil || len(f.seen) != 0 {
		t.Errorf("%v, %q", err, f.seen)
	}
}

// The real tool, on a machine of GitHub only: a test never touches the keychain
// of a person.
func TestTheRealMacOSKeychain(t *testing.T) {
	if runtime.GOOS != "darwin" || os.Getenv("GITHUB_ACTIONS") != "true" || os.Getenv("RUNNER_ENVIRONMENT") != "github-hosted" {
		t.Skip("only on a hosted runner with macOS")
	}
	s := keyring.System(t.TempDir())
	t.Cleanup(func() { _ = s.Delete(context.Background(), "sign-in") })
	if _, err := s.Load(t.Context(), "sign-in"); !errors.Is(err, identity.ErrNoSecret) {
		t.Fatal(err)
	}
	for _, size := range []int{200, 2800} { // The second replaces the first.
		secret := bytes.Repeat([]byte("a'\"$\n"), size/5)
		if err := s.Save(t.Context(), "sign-in", secret); err != nil {
			t.Fatalf("%d bytes: %v", size, err)
		}
		if got, err := s.Load(t.Context(), "sign-in"); err != nil || !bytes.Equal(got, secret) {
			t.Fatalf("%d bytes came back as %d: %v", size, len(got), err)
		}
	}
	if err := s.Delete(t.Context(), "sign-in"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Load(t.Context(), "sign-in"); !errors.Is(err, identity.ErrNoSecret) {
		t.Error(err)
	}
}
