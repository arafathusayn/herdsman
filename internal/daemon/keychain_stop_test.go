package daemon

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/arafathusayn/herdsman/internal/herdr/herdrtest"
)

// staged is a route whose approved credential for a1 is still only staged, in a keychain of
// the test, as after a daemon that ended before it could move it.
func staged(t *testing.T) (x *direct, f *fakeSecurity, creds map[string]credential) {
	t.Helper()
	x, f = newPairRoute(t), newFakeSecurity(t)
	f.items[itemService+"/a1.staged.g1"], f.items[itemService+"/a1"] = "new-3f", "old-3f"
	if err := os.MkdirAll(x.r.stagedDir("g1"), 0o700); err != nil {
		t.Fatal(err)
	}
	return x, f, map[string]credential{"a1": {Option: "keychain", SHA256: sha256Hex([]byte("new-3f"))}}
}

// Whatever leaves open which secret is active also leaves the staged one, so that the next
// try can store it again. Only a store with a clear yes takes it away.
func TestAnUncertainActivationKeepsTheStagedSecret(t *testing.T) {
	const find, active, waiting = "find-generic-password", itemService + "/a1", itemService + "/a1.staged.g1"
	for name, k := range map[string]struct {
		set   func(x *direct, f *fakeSecurity, kc *securityKeychain)
		moved bool // the active item has the new secret already
	}{
		"nobody answers about the staged one": {func(_ *direct, f *fakeSecurity, kc *securityKeychain) { f.hangs, kc.person = find, 20*time.Millisecond }, false},
		"nobody answers about the update":     {func(_ *direct, f *fakeSecurity, kc *securityKeychain) { f.hangs, kc.person = "-i", 20*time.Millisecond }, false},
		"the update is refused":               {func(_ *direct, f *fakeSecurity, _ *securityKeychain) { f.codes["-i"] = 128 }, false},
		"a stop during the update": {func(x *direct, f *fakeSecurity, _ *securityKeychain) {
			f.hangs = "-i"
			f.before = func(args []string) {
				if args[0] == "-i" {
					x.d.beginStop()
				}
			}
		}, false},
		"a stop after the update, before the look": {func(x *direct, f *fakeSecurity, _ *securityKeychain) {
			f.before = func(args []string) {
				if args[0] == find && !asksAPerson(args) {
					f.hangs = find
					x.d.beginStop()
				}
			}
		}, true},
	} {
		t.Run(name, func(t *testing.T) {
			x, f, creds := staged(t)
			kc := f.keychain("/b")
			k.set(x, f, &kc)
			x.d.cfg.Keychain = kc
			err := x.r.activate("g1", creds)
			if err == nil || errors.Is(err, errHeld) || !strings.Contains(err.Error(), `"a1"`) {
				t.Errorf("got %v", err)
			}
			if f.items[waiting] != "new-3f" || (f.items[active] == "new-3f") != k.moved || !exists(x.r.stagedDir("g1")) {
				t.Errorf("after %v it keeps %q", err, f.items)
			}

			// The next start.
			f.hangs, f.before, f.codes, f.seen = "", nil, map[string]int{}, nil
			x.d.stopping, x.d.beginOnce = make(chan struct{}), sync.Once{}
			x.d.cfg.Keychain = f.keychain("/b")
			if err := x.r.activate("g1", creds); err != nil {
				t.Fatal(err)
			}
			if _, left := f.items[waiting]; left || f.items[active] != "new-3f" || exists(x.r.stagedDir("g1")) {
				t.Errorf("the next start keeps %q", f.items)
			}
			if f.secretReads() != 1 {
				t.Errorf("it asked a person more than about the staged secret and the update: %q", f.seen)
			}
		})
	}
}

// A staged secret that the keychain did not delete in time is not forgotten: a mark in the
// folder of its generation names the party, which no other record may do.
func TestAStagedSecretThatIsNotDeletedIsFoundAgain(t *testing.T) {
	const waiting = itemService + "/a1.staged.g1"
	c := credential{Option: "keychain", SHA256: sha256Hex([]byte("new-3f"))}
	creds := map[string]credential{"a1": c, "o1": {Option: "file", SHA256: sha256Hex([]byte("o"))}}
	for name, forget := range map[string]func(x *direct) error{
		"a refused approval":    func(x *direct) error { x.r.dropStaged("g1", creds); return nil },
		"a finished activation": func(x *direct) error { return x.r.activate("g1", creds) },
	} {
		for _, older := range []bool{false, true} { // An older version left no mark.
			x, f := newPairRoute(t), newFakeSecurity(t)
			kc := f.keychain("/b")
			x.d.cfg.Keychain = kc
			if err := x.r.stageSecrets("g1", creds, map[string]string{"a1": "new-3f", "o1": "o"}); err != nil {
				t.Fatal(err)
			}
			if older {
				if err := os.Remove(filepath.Join(x.r.stagedDir("g1"), ".keychain-a1")); err != nil {
					t.Error(err)
				}
			}
			f.hangs, kc.limit = "delete-generic-password", 20*time.Millisecond
			x.d.cfg.Keychain = kc
			for _, forget := range []func(x *direct) error{forget, func(x *direct) error { return x.r.pruneSecrets() }} {
				err := forget(x)
				if err != nil || !exists(x.r.stagedDir("g1")) || f.items[waiting] == "" {
					t.Errorf("%s, older %v: it forgot the secret: %v, and the keychain has %q", name, older, err, f.items)
				}
			}
			f.hangs, f.seen = "", nil
			if err := x.r.pruneSecrets(); err != nil {
				t.Error(err)
			}
			if _, left := f.items[waiting]; left || exists(x.r.stagedDir("g1")) || len(f.seen) != 1 {
				t.Errorf("%s, older %v: it stays in %q after %q", name, older, f.items, f.seen)
			}
		}
	}

	// An older version that ended before it could delete the secret left the folder without a
	// mark. The credentials that count now name the party.
	older, tool := newPairRoute(t), newFakeSecurity(t)
	older.d.cfg.Keychain, older.r.creds, tool.items[waiting] = tool.keychain("/b"), creds, "new-3f"
	if err := os.MkdirAll(older.r.stagedDir("g1"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := older.r.pruneSecrets(); err != nil || len(tool.items) != 0 || exists(older.r.stagedDir("g1")) {
		t.Errorf("an older folder: %v, and the keychain has %q", err, tool.items)
	}

	// A generation without a keychain secret asks the keychain nothing, as on every system.
	x, f := newPairRoute(t), newFakeSecurity(t)
	x.d.cfg.Keychain = f.keychain("/b")
	if err := x.r.stageSecrets("g1", map[string]credential{"o1": {Option: "file"}}, map[string]string{"o1": "o"}); err != nil {
		t.Fatal(err)
	}
	if err := x.r.pruneSecrets(); err != nil || len(f.seen) != 0 || exists(x.r.stagedDir("g1")) {
		t.Errorf("files only: %v after %q", err, f.seen)
	}
}

// A question on the screen holds up no stop: neither that of a daemon that serves, nor that of
// one that still starts and has no socket yet. The next start goes on with what is recorded,
// and a person at the command line reads why it did not end.
func TestAStopDoesNotWaitForAPersonAtTheKeychain(t *testing.T) {
	if !slices.Contains(credentialOptions(), "keychain") {
		t.Skip("the keychain option exists only on macOS")
	}
	h := newHarness(t)
	h.stop()
	f, asked := newFakeSecurity(t), make(chan struct{}, 9)
	h.cfg.Keychain = f.keychain("/b")
	h.start()
	h.do("POST", "/v1/routes", CreateRequest{Repo: "repo", Route: "r"}, nil)
	var pending map[string]string
	for name, role := range map[string]string{"a1": "adjutant", "o1": "orchestrator"} {
		h.fx.SetAgent("p-"+name, herdrtest.Agent("p-"+name, "s-"+name))
		c := h.client()
		c.Pane = "p-" + name
		if _, err := c.Do(context.Background(), "POST", "/v1/routes/r/enroll", EnrollRequest{Name: name, Role: role}, &pending); err != nil {
			t.Fatal(err)
		}
	}

	f.hangs = "-i" // the staged item and then the active one; only the latter waits
	f.passes = 1
	f.before = func(args []string) {
		if args[0] == "-i" && f.passes == 0 {
			asked <- struct{}{}
		}
	}
	var errs bytes.Buffer
	approved := make(chan int, 1)
	client := h.client()
	go func() {
		a := &AdminEnv{Stdout: io.Discard, Stderr: &errs, Attended: true}
		approved <- a.pair(context.Background(), client, []string{"approve", "r", pending["pending_sha256"], "--credential", "a1=keychain"})
	}()
	waitAsked(t, asked)
	began := time.Now()
	h.stop()
	if took := time.Since(began); took > testWait {
		t.Errorf("the stop took %s", took)
	}
	if code := <-approved; code == 0 || !strings.Contains(errs.String(), errKeychainStopped.Error()) {
		t.Errorf("the approval ended with %d: %q", code, errs.String())
	}

	// This start asks before the daemon has a socket.
	f.hangs = "find-generic-password"
	f.before = func([]string) { asked <- struct{}{} }
	sig := make(chan os.Signal, 1)
	a := &AdminEnv{Stdout: io.Discard, Stderr: io.Discard, Version: testVersion, Signals: sig, Keychain: f.keychain("/b")}
	ended := make(chan int, 1)
	go func() { ended <- a.run(h.ph, h.home) }()
	waitAsked(t, asked)
	if exists(SocketPath(h.ph)) {
		t.Error("it has its socket already, so this is no start")
	}
	sig <- os.Interrupt
	select {
	case code := <-ended:
		if code != 0 {
			t.Errorf("exit %d", code)
		}
	case <-time.After(testWait):
		t.Fatal("the start did not end")
	}

	// Somebody is there at last.
	f.hangs, f.before = "", nil
	h.start()
	if _, e := h.d.route("r"); e != nil {
		t.Fatal(e)
	}
	secret := f.items[itemService+"/a1"]
	if c := h.d.routes["r"].creds["a1"]; secret == "" || c.SHA256 != sha256Hex([]byte(secret)) || len(f.items) != 1 {
		t.Errorf("the keychain has %q for %+v", f.items, c)
	}
}

func waitAsked(t *testing.T, asked <-chan struct{}) {
	t.Helper()
	select {
	case <-asked:
	case <-time.After(testWait):
		t.Fatal("nobody was asked")
	}
}

// Who sends a message reads why the credential is not there. Without an item, or with an
// answer, there is nothing to say.
func TestAMessageSaysThatTheCredentialWasNotRead(t *testing.T) {
	h := newHarness(t)
	_, _, dir := h.route("r")
	if err := os.WriteFile(filepath.Join(dir, "state", "credentials.json"), []byte(`{"a1":{"option":"keychain","sha256":"x"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	for name, k := range map[string]struct {
		set        func(f *fakeSecurity, kc *securityKeychain)
		credential string
		says       string
	}{
		"nobody answers": {func(f *fakeSecurity, kc *securityKeychain) {
			f.hangs, kc.person = "find-generic-password", 20*time.Millisecond
		}, "", "herdsman message: the credential of a1 was not read: macOS may have asked"},
		"no item": {func(f *fakeSecurity, _ *securityKeychain) { f.items = map[string]string{} }, "", ""},
		"an item": {func(*fakeSecurity, *securityKeychain) {}, "s3cret", ""},
	} {
		f := newFakeSecurity(t)
		f.items[itemService+"/a1"] = "s3cret"
		kc := f.keychain("")
		k.set(f, &kc)
		var errs bytes.Buffer
		e := &MessageEnv{Getenv: func(name string) string { return map[string]string{"HERDSMAN_PRIVATE_HOME": h.ph}[name] }, Stdout: io.Discard, Stderr: &errs, Version: testVersion, Keychain: kc}
		c, _, err := e.client("r", "a1")
		if err != nil {
			t.Fatal(err)
		}
		c.Close()
		if c.Credential != k.credential || !strings.HasPrefix(errs.String(), k.says) || (k.says == "") != (errs.Len() == 0) {
			t.Errorf("%s: the credential is %q, and it says %q", name, c.Credential, errs.String())
		}
	}
}
