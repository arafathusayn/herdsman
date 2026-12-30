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

	noise    string              // goes to both outputs of every call
	codes    map[string]int      // by the first argument
	errs     map[string]error    // by the first argument
	cutReads int                 // so many reads come back cut off
	keeps    func(string) string // what it keeps in place of a secret; nil: the secret
	hangs    string              // the first argument of a call that never ends by itself
}

func newFakeSecurity(t *testing.T) *fakeSecurity {
	return &fakeSecurity{t: t, items: map[string]string{}, trusted: map[string]string{}, codes: map[string]int{}, errs: map[string]error{}}
}

func (f *fakeSecurity) keychain(binary string) securityKeychain {
	return securityKeychain{binary: binary, goos: "darwin", run: f.run, limit: time.Minute}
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
	if end, bounded := ctx.Deadline(); !bounded || time.Until(end) > time.Minute {
		f.t.Errorf("%q has no deadline", args)
	}
	if f.hangs == args[0] {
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
		if f.keeps != nil {
			secret = f.keeps(secret)
		}
		item = option(got, "-s") + "/" + option(got, "-a")
		f.items[item], f.trusted[item] = secret, option(got, "-T")
	case "find-generic-password":
		secret, there := f.items[item]
		if !there {
			return "", "The specified item could not be found in the keychain.\n", 44, nil
		}
		if f.cutReads > 0 {
			f.cutReads--
			return secret[:1], "", 0, keyring.ErrCut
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

// The tool can end with 0 and not have kept the secret.
func TestTheKeychainReadsBackWhatItStored(t *testing.T) {
	const secret = "s3cret-3f"
	for name, k := range map[string]struct {
		set   func(*fakeSecurity)
		good  bool
		reads int
	}{
		"kept":                 {func(*fakeSecurity) {}, true, 1},
		"another text":         {func(f *fakeSecurity) { f.keeps = func(string) string { return "other-3f" } }, false, 1},
		"only a part":          {func(f *fakeSecurity) { f.keeps = func(s string) string { return s[:4] } }, false, 1},
		"nothing":              {func(f *fakeSecurity) { f.codes["find-generic-password"] = 44 }, false, 1},
		"a read that fails":    {func(f *fakeSecurity) { f.codes["find-generic-password"] = 36 }, false, 1},
		"a write that fails":   {func(f *fakeSecurity) { f.codes["-i"] = 1 }, false, 0},
		"no tool":              {func(f *fakeSecurity) { f.errs["-i"] = os.ErrNotExist }, false, 0},
		"a read that is cut":   {func(f *fakeSecurity) { f.cutReads = 1 }, true, 2},
		"two reads are cut":    {func(f *fakeSecurity) { f.cutReads = 2 }, false, 2},
		"another text and cut": {func(f *fakeSecurity) { f.cutReads, f.keeps = 1, func(string) string { return "other-3f" } }, false, 2},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFakeSecurity(t)
			f.noise = secret
			k.set(f)
			err := f.keychain("/b").Store(itemService, "a1", secret)
			if (err == nil) != k.good {
				t.Errorf("got %v", err)
			}
			if err != nil && (strings.Contains(err.Error(), "3f") || k.reads > 0 && errors.Is(err, os.ErrNotExist)) {
				t.Errorf("it says %q", err)
			}
			reads := 0
			for _, call := range f.seen {
				if strings.Contains(call, "find-generic-password") {
					reads++
				}
			}
			if reads != k.reads {
				t.Errorf("it read %d times", reads)
			}
		})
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
		"a tool that hangs":     func(f *fakeSecurity, kc *securityKeychain) { kc.limit = 20 * time.Millisecond; f.hangs = find },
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
	kc, _ := (&Daemon{cfg: Config{Executable: "/opt/herdsman"}}).keychain().(securityKeychain)
	reader, _ := SystemKeychain().(securityKeychain)
	if kc.binary != "/opt/herdsman" || reader.binary != "" {
		t.Errorf("the programs are %q and %q", kc.binary, reader.binary)
	}
	for _, k := range []securityKeychain{kc, reader} {
		if k.limit != 10*time.Second || k.run == nil || k.goos == "" {
			t.Errorf("%+v", k)
		}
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
