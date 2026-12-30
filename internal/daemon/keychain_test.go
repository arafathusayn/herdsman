package daemon

import (
	"context"
	"errors"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/arafathusayn/herdsman/internal/identity/keyring"
)

const itemService = "herdsman/r"

// fakeSecurity stands for the macOS tool: it keeps items, and reads a line of `security -i`
// into words as the tool does. No test asks the real one.
type fakeSecurity struct {
	t       *testing.T
	items   map[string]string
	trusted map[string]string
	seen    []string // the arguments of each call
	lines   []string // what came through standard input

	noise  string              // goes to both outputs of every call
	codes  map[string]int      // by the first argument
	errs   map[string]error    // by the first argument
	hangs  string              // the first argument of a call that never ends by itself
	passes int                 // so many of those calls end all the same, before it hangs
	before func(args []string) // called before each run does anything
}

// asksAPerson reports whether macOS can ask a person about such a run: it gives a secret, or
// changes an item.
func asksAPerson(args []string) bool { return args[0] == "-i" || slices.Contains(args, "-w") }

// secretReads counts the reads that give the secret.
func (f *fakeSecurity) secretReads() (n int) {
	for _, call := range f.seen {
		if strings.HasSuffix(call, " -w") {
			n++
		}
	}
	return n
}

func newFakeSecurity(t *testing.T) *fakeSecurity {
	return &fakeSecurity{t: t, items: map[string]string{}, trusted: map[string]string{}, codes: map[string]int{}, errs: map[string]error{}}
}

func (f *fakeSecurity) keychain(binary string) securityKeychain {
	return securityKeychain{binary: binary, goos: "darwin", run: f.run, limit: keychainLimit, person: personLimit, notice: time.Hour}
}

// words splits a line as the tool does: a quote holds blanks together, and a backslash takes
// the next character as it is.
func words(line string) (out []string) {
	var word strings.Builder
	in, quote, escaped := false, rune(0), false
	for _, r := range line {
		switch {
		case escaped:
			word.WriteRune(r)
			escaped = false
		case r == '\\':
			in, escaped = true, true
		case quote != 0 && r == quote:
			quote = 0
		case quote == 0 && (r == '"' || r == '\''):
			in, quote = true, r
		case quote == 0 && (r == ' ' || r == '\n' || r == '\t'):
			if in {
				out = append(out, word.String())
			}
			in = false
			word.Reset()
		default:
			in = true
			word.WriteRune(r)
		}
	}
	return out
}

func (f *fakeSecurity) run(ctx context.Context, stdin, name string, args ...string) (string, string, int, error) {
	f.seen = append(f.seen, name+" "+strings.Join(args, " "))
	if name != "/usr/bin/security" {
		f.t.Errorf("it called %q", name)
	}
	limit := 10 * time.Second
	if asksAPerson(args) {
		limit = 2 * time.Minute
	}
	if end, bounded := ctx.Deadline(); !bounded || time.Until(end) > limit || limit > time.Minute && f.hangs == "" && time.Until(end) < time.Minute {
		f.t.Errorf("%q ends in %s", args, time.Until(end))
	}
	if f.before != nil {
		f.before(args)
	}
	if f.hangs == args[0] && f.passes > 0 {
		f.passes--
	} else if f.hangs == args[0] {
		<-ctx.Done()
		return f.noise, f.noise, 0, ctx.Err()
	}
	if err := f.errs[args[0]]; err != nil {
		return f.noise, f.noise, f.codes[args[0]], err
	}
	if code := f.codes[args[0]]; code != 0 {
		return f.noise, f.noise, code, nil
	}
	option := func(from []string, flag string) string {
		if i := slices.Index(from, flag); i >= 0 && i+1 < len(from) {
			return from[i+1]
		}
		return ""
	}
	item := option(args, "-s") + "/" + option(args, "-a")
	switch args[0] {
	case "-i":
		f.lines = append(f.lines, stdin)
		got := words(stdin)
		if strings.Count(stdin, "\n") != 1 || len(got) < 8 || got[0] != "add-generic-password" || got[1] != "-U" {
			f.t.Errorf("the tool got %q", got)
			return "", "", 0, nil
		}
		secret := option(got, "-w")
		item = option(got, "-s") + "/" + option(got, "-a")
		f.items[item], f.trusted[item] = secret, option(got, "-T")
	case "find-generic-password":
		secret, there := f.items[item]
		if !there {
			return "", "The specified item could not be found in the keychain.\n", 44, nil
		}
		if !asksAPerson(args) {
			return "keychain: \"login.keychain-db\"\nclass: \"genp\"\n", "", 0, nil
		}
		return secret + "\n", "", 0, nil
	case "delete-generic-password":
		if _, there := f.items[item]; !there {
			return "", "The specified item could not be found in the keychain.\n", 44, nil
		}
		delete(f.items, item)
	default:
		f.t.Errorf("the tool got %q", args)
	}
	return f.noise, "", 0, nil
}

// The item is the plain secret, as every version since 0.8.0 writes and reads it, and no
// argument of the tool has it.
func TestTheKeychainKeepsAPlainSecret(t *testing.T) {
	for name, k := range map[string]struct{ account, secret, binary string }{
		"a token":                    {"a1", strings.Repeat("0123456789abcdef", 4), "/opt/homebrew/bin/herdsman"},
		"a staging name":             {"a1.staged.3f", "s3cret-3f", "/opt/homebrew/bin/herdsman"},
		"no program":                 {"a1", "s3cret-3f", ""},
		"a program with blanks":      {"a1", "s3cret-3f", "/Applications/My Tools/it's herdsman"},
		"what Go would write as \\u": {"a1", "s3cret-3f", "/Users/zoë\u00a0b/herdsman"},
		"signs of a shell":           {"a1", "$HOME `id` 'x' #;|&", "/bin/herdsman"},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFakeSecurity(t)
			kc := f.keychain(k.binary)
			if err := kc.Store(itemService, k.account, k.secret); err != nil {
				t.Fatal(err)
			}
			item := itemService + "/" + k.account
			if f.items[item] != k.secret || f.trusted[item] != k.binary || len(f.items) != 1 {
				t.Errorf("it keeps %q for the programs %q", f.items, f.trusted)
			}
			if len(f.lines) == 0 {
				t.Fatal("it wrote no line to the tool")
			}
			if f.secretReads() != 0 {
				t.Errorf("it read the secret, about which macOS asks a person: %q", f.seen)
			}
			if strings.Contains(f.lines[0], "-T") != (k.binary != "") {
				t.Errorf("the line is %q", f.lines[0])
			}
			if got, err := kc.Load(itemService, k.account); err != nil || got != k.secret {
				t.Errorf("it gives back %q, %v", got, err)
			}
			if err := kc.Delete(itemService, k.account); err != nil || len(f.items) != 0 {
				t.Errorf("%v, and %q is left", err, f.items)
			}
			if all := strings.Join(f.seen, "\n"); strings.Contains(all, k.secret) {
				t.Errorf("the secret is in an argument: %s", all)
			}
		})
	}
}

// A character that the tool reads as something else is refused before it runs, in each word.
func TestTheKeychainRefusesWhatTheToolWouldMisread(t *testing.T) {
	const good = "s3cret"
	for name, bad := range map[string]string{
		"a quote": `a"b`, "a backslash": `a\b`, "a line break": "a\nb", "a return": "a\rb", "a tab": "a\tb",
		"a zero": "a\x00b", "an escape": "a\x1bb", "a delete": "a\x7fb",
	} {
		for at, args := range map[string][4]string{
			"service": {bad, "a1", good, "/b"}, "account": {itemService, bad, good, "/b"},
			"secret": {itemService, "a1", bad, "/b"}, "program": {itemService, "a1", good, bad},
		} {
			f := newFakeSecurity(t)
			err := f.keychain(args[3]).Store(args[0], args[1], args[2])
			if err == nil || len(f.seen) != 0 {
				t.Errorf("%s in the %s: %v after %q", name, at, err, f.seen)
				continue
			}
			if !strings.Contains(err.Error(), at) || strings.Contains(err.Error(), bad) || strings.Contains(err.Error(), args[2]) {
				t.Errorf("%s in the %s: it says %q", name, at, err)
			}
		}
	}
}

// The tool would take what is over its limit as a command of its own. The whole line counts,
// not only the secret.
func TestTheKeychainRefusesALineThatIsTooLong(t *testing.T) {
	f := newFakeSecurity(t)
	if err := f.keychain("/b").Store(itemService, "a1", "x"); err != nil {
		t.Fatal(err)
	}
	room := 4000 - len(f.lines[0])
	long := strings.Repeat("x", room)
	for name, args := range map[string][4]string{
		"service": {itemService + long, "a1", "x", "/b"}, "account": {itemService, "a1" + long, "x", "/b"},
		"secret": {itemService, "a1", "x" + long, "/b"}, "program": {itemService, "a1", "x", "/b" + long},
	} {
		f := newFakeSecurity(t)
		if err := f.keychain(args[3]).Store(args[0], args[1], args[2]); err != nil || len(f.lines) != 1 || len(f.lines[0]) != 4000 {
			t.Errorf("the longest %s: %v", name, err)
		}
		f = newFakeSecurity(t)
		if err := f.keychain(args[3]).Store(args[0], args[1], args[2]+"x"); err == nil || len(f.seen) != 0 || strings.Contains(err.Error(), "xx") {
			t.Errorf("one byte more than the longest %s: %v after %d calls", name, err, len(f.seen))
		}
	}
}

// A store counts when the tool ends with 0 and there is an item. The look asks nobody: it
// does not want the secret.
func TestTheKeychainLooksWhetherTheItemIsThere(t *testing.T) {
	const find = "find-generic-password"
	for name, k := range map[string]struct {
		set   func(*fakeSecurity)
		says  string // "": it is stored
		looks int
	}{
		"there":              {func(*fakeSecurity) {}, "", 1},
		"not there":          {func(f *fakeSecurity) { f.codes[find] = 44 }, "did not keep the credential", 1},
		"a look that fails":  {func(f *fakeSecurity) { f.codes[find] = 36 }, "ended with 36", 1},
		"a look that is cut": {func(f *fakeSecurity) { f.errs[find] = keyring.ErrCut }, "", 1},
		"cut, and not there": {func(f *fakeSecurity) { f.errs[find], f.codes[find] = keyring.ErrCut, 44 }, "did not keep the credential", 1},
		"no tool to look":    {func(f *fakeSecurity) { f.errs[find] = os.ErrNotExist }, "was stored, but not looked at", 1},
		"a write that fails": {func(f *fakeSecurity) { f.codes["-i"] = 1 }, "ended with 1", 0},
		"no tool":            {func(f *fakeSecurity) { f.errs["-i"] = os.ErrNotExist }, "did not run", 0},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFakeSecurity(t)
			f.noise = "s3cret-3f"
			k.set(f)
			err := f.keychain("/b").Store(itemService, "a1", "s3cret-3f")
			if (err == nil) != (k.says == "") || err != nil && !strings.Contains(err.Error(), k.says) {
				t.Errorf("got %v", err)
			}
			if err != nil && (strings.Contains(err.Error(), "3f") || errors.Is(err, os.ErrNotExist)) {
				t.Errorf("it says %q", err)
			}
			if looks := len(f.seen) - 1; looks != k.looks || f.secretReads() != 0 {
				t.Errorf("it ran %q", f.seen)
			}
		})
	}
}

// A person gets two minutes, everything else ten seconds, and only the first error speaks of
// a person. A stop ends each run at once and says so; after it, nothing runs.
func TestARunOfTheKeychainEnds(t *testing.T) {
	const asked, slow, stopped = "macOS may have asked", "did not answer within", "the daemon is stopping"
	runs := map[string]struct {
		call   func(securityKeychain) error
		hangs  string
		person bool
	}{
		"a read":     {func(k securityKeychain) error { _, err := k.Load(itemService, "a1"); return err }, "find-generic-password", true},
		"a store":    {func(k securityKeychain) error { return k.Store(itemService, "a1", "s3cret") }, "-i", true},
		"a look":     {func(k securityKeychain) error { return k.Store(itemService, "a1", "s3cret") }, "find-generic-password", false},
		"a deletion": {func(k securityKeychain) error { return k.Delete(itemService, "a1") }, "delete-generic-password", false},
	}
	for name, k := range runs {
		t.Run(name, func(t *testing.T) {
			f := newFakeSecurity(t)
			f.items[itemService+"/a1"], f.hangs = "s3cret", k.hangs
			kc := f.keychain("/b")
			kc.limit, kc.person = 30*time.Millisecond, time.Minute
			want := slow
			if k.person {
				kc.limit, kc.person, want = time.Second, 30*time.Millisecond, asked
			}
			err := k.call(kc)
			if !errors.Is(err, context.DeadlineExceeded) || !strings.Contains(err.Error(), want) || strings.Contains(err.Error(), asked) != k.person || !unanswered(err) {
				t.Errorf("out of time: %v", err)
			}

			stop := make(chan struct{})
			kc.limit, kc.person, kc.stopping = 9*time.Second, time.Minute, stop
			f.before = func(args []string) {
				if args[0] == k.hangs {
					close(stop)
				}
			}
			began := time.Now()
			err = k.call(kc)
			if !errors.Is(err, errKeychainStopped) || !strings.Contains(err.Error(), stopped) || strings.Contains(err.Error(), asked) || !unanswered(err) || time.Since(began) > 5*time.Second {
				t.Errorf("stopped: %v after %s", err, time.Since(began))
			}

			f.before, f.seen = nil, nil
			if err := k.call(kc); !errors.Is(err, errKeychainStopped) || len(f.seen) != 0 {
				t.Errorf("after the stop: %v, and it ran %q", err, f.seen)
			}
		})
	}
}

// The log says why nothing goes on, when a person seems to be asked, and only then.
func TestTheLogSaysThatAPersonMayBeAsked(t *testing.T) {
	for hangs, want := range map[string]int{"-i": 1, "find-generic-password": 1, "delete-generic-password": 0} {
		f := newFakeSecurity(t)
		f.items[itemService+"/a1"], f.hangs = "s3cret", hangs
		said := make(chan string, 9)
		kc := f.keychain("/b")
		kc.limit, kc.person, kc.notice, kc.waits = 200*time.Millisecond, 201*time.Millisecond, 10*time.Millisecond, func(s string) { said <- s }
		switch hangs {
		case "-i":
			_ = kc.Store(itemService, "a1", "s3cret")
		case "find-generic-password":
			_, _ = kc.Load(itemService, "a1")
		default:
			_ = kc.Delete(itemService, "a1")
		}
		if len(said) != want {
			t.Errorf("%s: it said %d lines", hangs, len(said))
		} else if want == 1 {
			if line := <-said; !strings.Contains(line, "may be asking a person") || strings.Contains(line, "s3cret") {
				t.Errorf("%s: %q", hangs, line)
			}
		}
	}
	f := newFakeSecurity(t)
	kc := f.keychain("/b")
	kc.waits = func(s string) { t.Errorf("a quick run: %q", s) }
	if err := kc.Store(itemService, "a1", "s3cret"); err != nil {
		t.Error(err)
	}
}

// What the write says does not count, so it can be cut off. Its exit code still does.
func TestTheKeychainTakesAWriteThatIsCutOff(t *testing.T) {
	for _, code := range []int{0, 1} {
		f := newFakeSecurity(t)
		kc := f.keychain("/b")
		run := kc.run
		kc.run = func(ctx context.Context, stdin, name string, args ...string) (string, string, int, error) {
			out, errs, _, err := run(ctx, stdin, name, args...)
			if args[0] == "-i" || args[0] == "delete-generic-password" {
				return out, errs, code, keyring.ErrCut
			}
			return out, errs, 0, err
		}
		if err := kc.Store(itemService, "a1", "s3cret"); (err == nil) != (code == 0) {
			t.Errorf("a write with the code %d: %v", code, err)
		}
		if err := kc.Delete(itemService, "a1"); (err == nil) != (code == 0) {
			t.Errorf("a deletion with the code %d: %v", code, err)
		}
	}
}

// Only the tool's own answer says that an item is not there. Any other failure would make a
// credential count as lost, and no error has what the tool wrote.
func TestOnlyTheToolSaysThatAnItemIsNotThere(t *testing.T) {
	f := newFakeSecurity(t)
	kc := f.keychain("/b")
	if _, err := kc.Load(itemService, "a1"); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("no item: %v", err)
	}
	if err := kc.Delete(itemService, "a1"); err != nil {
		t.Errorf("no item to delete: %v", err)
	}
	const find, remove = "find-generic-password", "delete-generic-password"
	for name, set := range map[string]func(*fakeSecurity, *securityKeychain){
		"a locked keychain":     func(f *fakeSecurity, _ *securityKeychain) { f.codes[find], f.codes[remove] = 36, 36 },
		"a tool that hangs":     func(f *fakeSecurity, kc *securityKeychain) { kc.person = 20 * time.Millisecond; f.hangs = find },
		"a deletion that hangs": func(f *fakeSecurity, kc *securityKeychain) { kc.limit = 20 * time.Millisecond; f.hangs = remove },
		"no tool": func(f *fakeSecurity, _ *securityKeychain) {
			f.errs[find], f.errs[remove] = os.ErrNotExist, os.ErrNotExist
		},
		"a cut answer":            func(f *fakeSecurity, _ *securityKeychain) { f.errs[find] = keyring.ErrCut },
		"a cut answer with a 44":  func(f *fakeSecurity, _ *securityKeychain) { f.errs[find], f.codes[find] = keyring.ErrCut, 44 },
		"another system than mac": func(_ *fakeSecurity, kc *securityKeychain) { kc.goos = "linux" },
	} {
		t.Run(name, func(t *testing.T) {
			f := newFakeSecurity(t)
			f.noise, f.items[itemService+"/a1"] = "PLANTED", "s3cret"
			kc := f.keychain("/b")
			set(f, &kc)
			got, loadErr := kc.Load(itemService, "a1")
			deleteErr := kc.Delete(itemService, "a1")
			if loadErr == nil && deleteErr == nil || got != "" && loadErr != nil {
				t.Errorf("%q, %v, %v", got, loadErr, deleteErr)
			}
			if f.hangs != "" && !errors.Is(errors.Join(loadErr, deleteErr), context.DeadlineExceeded) {
				t.Errorf("the deadline: %v, %v", loadErr, deleteErr)
			}
			for _, err := range []error{loadErr, deleteErr} {
				if err != nil && (errors.Is(err, os.ErrNotExist) || strings.Contains(err.Error(), "PLANTED") || strings.Contains(err.Error(), "s3cret")) {
					t.Errorf("it says %q", err)
				}
			}
		})
	}
}

// The daemon and its clients ask the system's keychain with a limit, and the item is for the
// daemon's program.
func TestTheSystemsKeychainHasALimit(t *testing.T) {
	var log []string
	d := New(Config{PrivateHome: t.TempDir(), Executable: "/opt/herdsman", Log: func(s string) { log = append(log, s) }})
	kc, _ := d.keychain().(securityKeychain)
	reader, _ := SystemKeychain().(securityKeychain)
	if kc.binary != "/opt/herdsman" || reader.binary != "" {
		t.Errorf("the programs are %q and %q", kc.binary, reader.binary)
	}
	for _, k := range []securityKeychain{kc, reader} {
		if k.limit != 10*time.Second || k.person != 2*time.Minute || k.notice != 3*time.Second || k.run == nil || k.goos == "" {
			t.Errorf("%+v", k)
		}
	}
	d.beginStop()
	select {
	case <-kc.stopping:
	default:
		t.Error("the stop of the daemon does not end a run")
	}
	if kc.waits("100% sure"); !slices.Equal(log, []string{"100% sure"}) {
		t.Errorf("the log has %q", log)
	}
}

// lateKeychain fails the reads of one account.
type lateKeychain struct {
	*failingKeychain
	account string
	err     error
	changes []string
}

func (k *lateKeychain) Load(service, account string) (string, error) {
	if k.err != nil && account == k.account {
		return "", k.err
	}
	return k.failingKeychain.Load(service, account)
}

func (k *lateKeychain) Store(service, account, secret string) error {
	k.changes = append(k.changes, "store "+account)
	return k.failingKeychain.Store(service, account, secret)
}

func (k *lateKeychain) Delete(service, account string) error {
	k.changes = append(k.changes, "delete "+account)
	return k.failingKeychain.Delete(service, account)
}

// When the staged secret has moved and the keychain does not answer about the active one,
// nobody knows whether it is there. That passes, so the route is not held and nothing
// changes; the next try finds the credential.
func TestAKeychainThatDoesNotAnswerLosesNoCredential(t *testing.T) {
	x := newPairRoute(t)
	kc := &lateKeychain{failingKeychain: &failingKeychain{m: map[string]string{itemService + "/a1": "s3cret"}}, account: "a1", err: context.DeadlineExceeded}
	x.d.cfg.Keychain = kc
	creds := map[string]credential{"a1": {Option: "keychain", SHA256: sha256Hex([]byte("s3cret"))}}
	err := x.r.activate("g1", creds)
	if !errors.Is(err, context.DeadlineExceeded) || errors.Is(err, errHeld) || strings.Contains(err.Error(), "neither staged nor active") {
		t.Errorf("no answer: %v", err)
	}
	if len(kc.changes) != 0 || kc.m[itemService+"/a1"] != "s3cret" {
		t.Errorf("it changed the keychain: %q", kc.changes)
	}
	kc.err = nil
	if err := x.r.activate("g1", creds); err != nil {
		t.Errorf("the next try: %v", err)
	}
	for name, active := range map[string]string{"another secret": "other", "no secret": ""} {
		kc.m = map[string]string{}
		if active != "" {
			kc.m[itemService+"/a1"] = active
		}
		if err := x.r.activate("g1", creds); !errors.Is(err, errHeld) || !strings.Contains(err.Error(), "neither staged nor active") {
			t.Errorf("%s: %v", name, err)
		}
	}
	if len(kc.changes) != 0 {
		t.Errorf("it changed the keychain: %q", kc.changes)
	}
}
