package daemon

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/arafathusayn/herdsman/internal/daemon/store"
	"github.com/arafathusayn/herdsman/internal/statedir"
	"github.com/arafathusayn/herdsman/sdk/rpc"
)

func (c *ensureCase) account() string { return accountIn(c.ph) }

// clear takes the account database away, and all that is beside it.
func (c *ensureCase) clear() {
	c.t.Helper()
	if err := os.MkdirAll(filepath.Dir(c.account()), 0o700); err != nil {
		c.t.Fatal(err)
	}
	c.dropSides("", "-wal", "-shm", "-journal")
}

func (c *ensureCase) dropSides(sides ...string) {
	c.t.Helper()
	for _, side := range sides {
		if err := os.Remove(c.account() + side); err != nil && !errors.Is(err, os.ErrNotExist) {
			c.t.Fatal(err)
		}
	}
}

// olderData is a database of the version before this one.
func olderData(c *ensureCase) {
	c.t.Helper()
	c.clear()
	accountOf(store.Newest(store.KindAccount)-1, true)(c.t.(*testing.T), c.account())
}

// elsewhere goes on in another folder, without data. The service stays for the first one.
func (c *ensureCase) elsewhere() {
	c.t.Helper()
	c.ph = filepath.Join(c.dir, "b")
	if err := os.Mkdir(c.ph, 0o700); err != nil {
		c.t.Fatal(err)
	}
	c.s.PrivateHome = c.ph
}

// files is what is in the folder of the database, to compare it. The -shm is not data: each
// reader notes in it how far it reads, so of that one only the size counts.
func (c *ensureCase) files() map[string]string {
	c.t.Helper()
	all := map[string]string{}
	found, err := filepath.Glob(filepath.Join(filepath.Dir(c.account()), "*"))
	if err != nil {
		c.t.Fatal(err)
	}
	for _, path := range found {
		text, err := os.ReadFile(path)
		if err != nil {
			text = []byte(err.Error())
		}
		if strings.HasSuffix(path, "-shm") {
			text = fmt.Append(nil, len(text))
		}
		all[filepath.Base(path)] = string(text)
	}
	return all
}

// A command starts the daemon by itself only when that surely converts nothing. The look at the
// data changes no file and makes none.
func TestOnlySurelyHarmlessDataIsStartedUnasked(t *testing.T) {
	newest := store.Newest(store.KindAccount)
	write := func(name, text string, mode os.FileMode) func(*ensureCase) {
		return func(c *ensureCase) {
			if err := os.WriteFile(c.account()+name, []byte(text), 0o600); err != nil {
				c.t.Fatal(err)
			}
			if err := os.Chmod(c.account()+name, mode); err != nil {
				c.t.Fatal(err)
			}
		}
	}
	made := func(version int, without ...string) func(*ensureCase) {
		return func(c *ensureCase) {
			accountOf(version, true)(c.t.(*testing.T), c.account())
			c.dropSides(without...)
		}
	}
	const older, unsure = "would convert it for good", "it is not sure that the data is of this version"
	for name, k := range map[string]struct {
		make func(*ensureCase)
		says string // "" when the daemon is started.
	}{
		"no folder": {func(c *ensureCase) {
			if err := os.RemoveAll(filepath.Dir(c.account())); err != nil {
				c.t.Fatal(err)
			}
		}, ""},
		"no database":                      {func(*ensureCase) {}, ""},
		"empty":                            {write("", "", 0o600), ""},
		"this version":                     {made(newest), ""},
		"older":                            {made(newest - 1), older},
		"older without its -shm":           {made(newest-1, "-shm"), unsure},
		"older without -wal and -shm":      {made(newest-1, "-wal", "-shm"), unsure},
		"this version without its -shm":    {made(newest, "-shm"), unsure},
		"newer":                            {made(newest + 1), "the data is from a newer herdsman"},
		"a -wal without its database":      {write("-wal", "x", 0o600), "is there without its database"},
		"empty beside a -wal":              {func(c *ensureCase) { write("", "", 0o600)(c); write("-wal", "x", 0o600)(c) }, unsure},
		"a -journal without a database":    {write("-journal", "x", 0o600), unsure},
		"no database, but another file":    {write("", strings.Repeat("x", 4096), 0o600), unsure},
		"older, not readable":              {func(c *ensureCase) { made(newest - 1)(c); _ = os.Chmod(c.account(), 0) }, unsure},
		"a folder in the database's place": {func(c *ensureCase) { _ = os.Mkdir(c.account(), 0o700) }, unsure},
	} {
		t.Run(name, func(t *testing.T) {
			onBoth(t, func(t *testing.T, c *ensureCase) {
				c.stopped()
				c.clear()
				k.make(c)
				had := c.files()
				err := c.advice().Unasked()
				if now := c.files(); !maps.Equal(had, now) {
					t.Errorf("the look changed %q to %q", slices.Sorted(maps.Keys(had)), slices.Sorted(maps.Keys(now)))
				}
				c.onlyLooked()
				if k.says == "" {
					if err != nil {
						t.Error(err)
					}
					return
				}
				if err == nil {
					t.Fatal("it would be started")
				}
				onlyRefuses(t, err, c.advice().Preview())
				says(t, err.Error(), "the daemon is not running (socket "+SocketPath(c.ph)+")", k.says, "not", "start the daemon")
				if name == "newer" {
					says(t, err.Error(), "install", "not", "export", "herdsman daemon")
					return
				}
				before, command, found := strings.Cut(err.Error(), "To start it with the service file that is there:\n  ")
				if !found || command != "herdsman daemon start" || strings.Count(before, "make an export") != 1 || k.says == unsure && !strings.Contains(before, exportFirst) {
					t.Errorf("got %v", err)
				}
			})
		})
	}
}

// The command is the one for the folder that is meant. A command that only looks needs no export.
func TestTheWayToStartOlderDataIsForItsFolder(t *testing.T) {
	const export = "is from an earlier herdsman, and starting this version would convert it for good. For a way back, first start that one again and make an export with it:\n  herdsman export <new folder>\n"
	for name, k := range map[string]struct {
		before func(*ensureCase)
		env    string
		ends   string
		export bool
	}{
		"no service":     {func(*ensureCase) {}, "", "To install and start it:\n  herdsman daemon --private-home FOLDER install", true},
		"a state folder": {(*ensureCase).stopped, statedir.Env, "To start it there:\n  HERDSMAN_STATE_DIR=FOLDER herdsman daemon run", true},
		"the service of another folder": {func(c *ensureCase) { c.stopped(); c.elsewhere() }, statedir.PrivateHomeEnv,
			"is for the private home " + "FIRST. Look at that daemon with:\n  herdsman daemon --private-home FIRST status", false},
	} {
		t.Run(name, func(t *testing.T) {
			onBoth(t, func(t *testing.T, c *ensureCase) {
				first := c.ph
				k.before(c)
				olderData(c)
				folder := c.ph
				a := &AdminEnv{Getenv: func(name string) string {
					if name == k.env {
						return folder
					}
					return c.environ(name)
				}, Supervisor: c.s}
				if k.env == "" {
					a.Getenv = c.environ
				}
				err := a.Advice("").Unasked()
				if err == nil {
					t.Fatal("it would be started")
				}
				onlyRefuses(t, err, a.Advice("").Preview())
				ends := strings.NewReplacer("FOLDER", folder, "FIRST", first).Replace(k.ends)
				if !strings.HasSuffix(err.Error(), ends) || strings.Contains(err.Error(), "The data in "+folder+" "+export) != k.export || strings.Count(err.Error(), "make an export") > 1 {
					t.Errorf("got %v\nwant %s", err, ends)
				}
			})
		})
	}
}

// A start in another folder judges the service by the data of its own folder.
func TestTheServiceOfAnotherFolderIsJudgedByItsOwnData(t *testing.T) {
	onBoth(t, func(t *testing.T, c *ensureCase) {
		c.stopped()
		first := c.ph
		start := ". For that service: " + c.s.commandFor(first, "start") + ". "
		c.elsewhere()
		olderData(c) // That of the folder that is asked for says nothing about the service.
		if err := c.s.Start(); err == nil || !strings.Contains(err.Error(), "so nothing was changed"+start) {
			t.Errorf("data of this version: %v", err)
		}
		second := c.ph
		c.ph = first
		olderData(c)
		c.ph = second
		if err := c.s.Start(); err == nil || !strings.Contains(err.Error(), "so nothing was changed. The data in "+first+" is from an earlier herdsman") || !strings.Contains(err.Error(), "make an export with it: herdsman export <new folder>"+start) {
			t.Errorf("older data: %v", err)
		}
		c.s.Binary = "/opt/another/herdsman"
		if err := c.s.Start(); err == nil || !strings.Contains(err.Error(), "so nothing was changed. For that service: "+c.s.commandFor(first, "status")) {
			t.Errorf("another program: %v", err)
		}
	})
}

// onlyRefuses wants the words by which the form of up knows a refusal, and not those of a daemon
// that is only down.
func onlyRefuses(t *testing.T, refusals ...error) {
	t.Helper()
	for _, err := range refusals {
		if err != nil && (!strings.HasPrefix(err.Error(), "the daemon is not running (socket ") || !strings.Contains(err.Error(), NotStarted) || strings.Contains(err.Error(), rpc.NotRunning)) {
			t.Errorf("the form of up does not know this as a refusal: %v", err)
		}
	}
}

// unasked is the start for a command that found no daemon in this folder.
func (c *ensureCase) unasked() error { return c.admin().StartUnasked(context.Background()) }

func (c *ensureCase) admin() *AdminEnv {
	return &AdminEnv{Getenv: func(name string) string {
		if name == statedir.PrivateHomeEnv && c.ph != filepath.Join(c.home, ".herdsman-private") {
			return c.ph
		}
		return c.environ(name)
	}, Supervisor: c.s}
}

// A command starts by itself only a service that surely runs this program in this folder. The data
// of another folder was not looked at, and the start could convert it.
func TestOnlyTheServiceOfThisFolderIsStartedUnasked(t *testing.T) {
	const lookAtIt = "Look at the daemon with:\n  "
	// Without these words the folder of a service file cannot be read.
	unclear := func(c *ensureCase, folder string) {
		text := strings.Replace(c.unit(), `"`+folder+`"`, folder, 1)
		if c.s.goos() == "darwin" {
			text = strings.Replace(c.unit(), "<string>--private-home</string>", "<string>--private-home</string><!-- mine -->", 1)
		}
		if text == c.unit() {
			c.t.Fatal("the service file is as it was")
		}
		writeUnit(c.t, c.s, text)
	}
	for name, k := range map[string]struct {
		make  func(*ensureCase)
		says  string // "" when it is started
		linux bool   // launchd knows no drop-ins
	}{
		"this folder":                 {func(*ensureCase) {}, "", false},
		"this folder, an empty file":  {func(c *ensureCase) { c.clear(); c.emptyAccount() }, "", false},
		"this folder, no data at all": {(*ensureCase).clear, "", false},
		"a file without a clear folder": {func(c *ensureCase) {
			first := c.ph
			c.elsewhere()
			unclear(c, first)
		}, lookAtIt, false},
		"another folder": {(*ensureCase).elsewhere, "so it was left alone", false},
		"a drop-in for another folder": {func(c *ensureCase) {
			c.systemdSays(aDropIn(c.t.(*testing.T), c.dir, "herdsman-daemon.service.d", "[Service]\nExecStart=\nExecStart=\"/usr/local/bin/herdsman\" daemon run --private-home \"/srv/a\"\n"), false)
		}, lookAtIt, true},
		"the same, seen after a reload": {func(c *ensureCase) {
			c.systemdSays(aDropIn(c.t.(*testing.T), c.dir, "herdsman-daemon.service.d", "[Service]\nExecStart=\nExecStart=\"/usr/local/bin/herdsman\" daemon run --private-home \"/srv/a\"\n"), true)
		}, lookAtIt, true},
		"another program": {func(c *ensureCase) { c.s.Binary = "/opt/another/herdsman" }, "To have a service for this one:\n  ", false},
		"no service": {func(c *ensureCase) {
			if err := os.Remove(c.s.UnitPath()); err != nil {
				c.t.Fatal(err)
			}
		}, "not installed", false},
	} {
		t.Run(name, func(t *testing.T) {
			onBoth(t, func(t *testing.T, c *ensureCase) {
				if k.linux && c.s.goos() == "darwin" {
					t.Skip("launchd has only the file")
				}
				c.stopped()
				k.make(c)
				had, _ := os.ReadFile(c.s.UnitPath())
				// The preview says the same before, and changes nothing. It cannot see what only a
				// reload brings.
				late := strings.Contains(name, "after a reload")
				files := c.files()
				seen := c.admin().Advice("").Preview()
				if (seen != nil) != (k.says != "" && !late) || seen != nil && (!strings.Contains(seen.Error(), k.says) || !strings.Contains(seen.Error(), NotStarted)) {
					t.Errorf("the preview is %v", seen)
				}
				if !maps.Equal(files, c.files()) {
					t.Error("the preview changed the data")
				}
				c.onlyLooked()
				onlyRefuses(t, seen)
				err := c.unasked()
				if now, _ := os.ReadFile(c.s.UnitPath()); string(now) != string(had) {
					t.Errorf("the service file is now %q", now)
				}
				if k.says == "" {
					if err != nil || c.starts() != 1 {
						t.Errorf("got %v after %v", err, c.f.calls)
					}
					return
				}
				if err == nil || !strings.Contains(err.Error(), k.says) || c.starts() != 0 {
					t.Errorf("got %v after %v", err, c.f.calls)
				}
				if k.says == lookAtIt && (!strings.HasSuffix(err.Error(), " status") || strings.Contains(err.Error(), " start")) {
					t.Errorf("it names more than a look: %v", err)
				}
			})
		})
	}
}

// A person copies each command of a refusal from a line of its own. It arrives there as it was
// built, whatever is in the paths, and a shell reads those paths in it.
func TestEachCommandOfARefusalArrivesWhole(t *testing.T) {
	for _, k := range []struct{ folder, inShell, program, programInShell string }{
		{"work", "DIR/work", "herdsman", "DIR/herdsman"},
		{"work.", "DIR/work.", "hs", "DIR/hs"},
		{"O'Brien", `'DIR/O'\''Brien'`, "O'Brien. Smith's/herdsman", `'DIR/O'\''Brien. Smith'\''s/herdsman'`},
		{"O'Brien. Smith", `'DIR/O'\''Brien. Smith'`, "a run b/hs", `'DIR/a run b/hs'`},
	} {
		t.Run(k.folder, func(t *testing.T) {
			onBoth(t, func(t *testing.T, c *ensureCase) {
				c.ph = filepath.Join(c.dir, k.folder)
				c.s.PrivateHome, c.s.Binary = c.ph, filepath.Join(c.dir, k.program)
				olderData(c)
				in := func(word string) string { return strings.ReplaceAll(word, "DIR", c.dir) }
				program := in(k.programInShell) + " daemon --private-home "
				const export = "herdsman export <new folder>"
				check := func(what string, err error, want ...string) {
					t.Helper()
					if err == nil {
						t.Fatalf("%s: no refusal", what)
					}
					var got []string
					for line := range strings.SplitSeq(err.Error(), "\n") {
						if command, ok := strings.CutPrefix(line, "  "); ok {
							got = append(got, command)
						} else if strings.Contains(line, " daemon --private-home ") || strings.Contains(line, "herdsman export") || line == "" || strings.HasPrefix(line, ".") {
							t.Errorf("%s: a command or a lost full stop in the text: %q", what, line)
						}
					}
					if !slices.Equal(got, want) {
						t.Errorf("%s: got %q, want %q", what, got, want)
					}
				}
				own := program + in(k.inShell)
				words, err := exec.Command("sh", "-c", `printf '%s\n' `+own).Output()
				if want := c.s.Binary + "\ndaemon\n--private-home\n" + c.ph + "\n"; err != nil || string(words) != want {
					t.Errorf("a shell reads %q, %v", words, err)
				}
				check("older data", c.advice().Unasked(), export, own+" run")
				check("the preview", c.advice().Preview(), export, own+" run")
				check("the start", c.admin().StartUnasked(context.Background()), export, own+" run")
				if strings.Contains(c.advice().Missing("x", SocketPath(c.ph), false), "\n") {
					t.Error("another caller gets more than one line")
				}
				// The service of another program, with data of this version.
				c.clear()
				binary := c.s.Binary
				c.s.Binary = "/opt/old/herdsman"
				text, err := c.s.UnitText()
				if err != nil {
					t.Fatal(err)
				}
				writeUnit(t, c.s, text)
				c.s.Binary = binary
				check("the service of another program", c.advice().Preview(), own+" install")
				if err := c.s.Start(); err != nil && strings.Contains(err.Error(), "\n") {
					t.Errorf("a start by name has more than one line: %v", err)
				}
			})
		})
	}
}

// The service never runs in the folder of HERDSMAN_STATE_DIR, so no start is tried, whatever the
// data is.
func TestAStateFolderIsNotStartedUnasked(t *testing.T) {
	onBoth(t, func(t *testing.T, c *ensureCase) {
		c.stopped()
		folder := filepath.Join(c.dir, "state")
		c.s.PrivateHome = folder // As without a supervisor of a test.
		a := &AdminEnv{Getenv: func(name string) string { return map[string]string{statedir.Env: folder}[name] }, Supervisor: c.s}
		if err := a.Advice("").Unasked(); err == nil || !strings.HasSuffix(err.Error(), "To start it there:\n  HERDSMAN_STATE_DIR="+folder+" herdsman daemon run") || strings.Contains(err.Error(), "export") {
			t.Errorf("got %v", err)
		}
		onlyRefuses(t, a.Advice("").Unasked(), a.Advice("").Preview())
		if err := a.StartUnasked(context.Background()); err == nil {
			t.Error("it was started")
		}
		c.onlyLooked()
	})
}

// The advice names a start only for what systemd would really run.
func TestADropInTakesTheStartOutOfTheAdvice(t *testing.T) {
	c := newEnsureCase(t, "linux")
	c.stopped()
	const start = "herdsman daemon start"
	if got := c.advice().Missing("x", SocketPath(c.ph), false); !strings.HasSuffix(got, start) {
		t.Errorf("without one: %s", got)
	}
	c.systemdSays(aDropIn(t, c.dir, "herdsman-daemon.service.d", "[Service]\nExecStart=\nExecStart=/bin/other\n"), false)
	if got := c.advice().Missing("x", SocketPath(c.ph), false); !strings.HasSuffix(got, "Look at the daemon with: herdsman daemon status") || strings.Contains(got, start) {
		t.Errorf("with one: %s", got)
	}
	c.onlyLooked()
	// The same for the service of another folder, for which a start by name gives the advice.
	first := c.ph
	c.elsewhere()
	if err := c.s.Start(); err == nil || !strings.Contains(err.Error(), "For that service: "+c.s.commandFor(first, "status")) {
		t.Errorf("another folder: %v", err)
	}
	c.onlyLooked()
}

func (c *ensureCase) emptyAccount() {
	c.t.Helper()
	if err := os.WriteFile(c.account(), nil, 0o600); err != nil {
		c.t.Fatal(err)
	}
}

// A command within a sentence stays there for a caller with one line. For the others it is alone
// in its line, and nothing is behind it.
func TestACommandWithinASentence(t *testing.T) {
	const forever, session = "systemctl --user unmask herdsman-daemon.service", "systemctl --user unmask --runtime herdsman-daemon.service"
	for name, k := range map[string]struct {
		err       func(t *testing.T, c *ensureCase) error
		line, own string // the end of the text
	}{
		"a mask in the file's place": {func(t *testing.T, c *ensureCase) error {
			if err := os.MkdirAll(filepath.Dir(c.s.UnitPath()), 0o755); err != nil {
				t.Fatal(err)
			}
			linkTo(t, os.DevNull, c.s.UnitPath())
			return c.ensure()
		}, "to undo that: " + forever, "to undo that:\n  " + forever},
		"a mask of an unknown kind": {func(_ *testing.T, c *ensureCase) error {
			return c.s.notOurs(loadedUnit{state: "masked"})
		}, "restart of the computer, run " + forever + ". For one that does not, run " + session + ". When neither helps, the mask is for every user, so ask the administrator of this computer",
			"restart of the computer, run:\n  " + forever + "\nFor one that does not, run:\n  " + session + "\nWhen neither helps, the mask is for every user, so ask the administrator of this computer"},
		"a late hello": {func(_ *testing.T, c *ensureCase) error {
			c.s.Run = func(string, ...string) error { return nil }
			c.slowClock(nil)
			return c.ensure()
		}, "Look at it with herdsman daemon status and in LOG", "Look at it with:\n  herdsman daemon status\nand in LOG"},
		"older data found late": {func(_ *testing.T, c *ensureCase) error {
			c.stopped()
			olderData(c)
			return c.s.checkAccount()
		}, "because only that one can: herdsman export <new folder>. To start it with the service file that is there: herdsman daemon start",
			"because only that one can:\n  herdsman export <new folder>\nTo start it with the service file that is there:\n  herdsman daemon start"},
		"the service of another folder": {func(_ *testing.T, c *ensureCase) error {
			c.stopped()
			c.elsewhere()
			return c.s.otherFolder("start")
		}, "For that service: herdsman daemon start. To have a service for this folder in its place: herdsman daemon --private-home THIS install. It replaces the service file FILE, also your own changes in it, and ends what that service does now",
			"For that service:\n  herdsman daemon start\nTo have a service for this folder in its place:\n  herdsman daemon --private-home THIS install\nIt replaces the service file FILE, also your own changes in it, and ends what that service does now"},
	} {
		for _, rows := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s, rows %v", name, rows), func(t *testing.T) {
				c := newEnsureCase(t, "linux")
				c.s.rows = rows
				err := k.err(t, c)
				if err == nil {
					t.Fatal("no error")
				}
				want := k.line
				if rows {
					want = k.own
				}
				want = strings.NewReplacer("LOG", c.s.logPath(), "THIS", c.ph, "FILE", c.s.UnitPath()).Replace(want)
				if got := err.Error(); !strings.HasSuffix(got, want) || !rows && strings.Contains(got, "\n") {
					t.Errorf("got\n%s\nwant at its end\n%s", got, want)
				}
			})
		}
	}
}
