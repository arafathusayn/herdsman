package daemon

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/arafathusayn/herdsman/internal/daemon/store"
)

// ensureCase is an account with a fake service manager and no daemon.
type ensureCase struct {
	*harness
	f         *fakeSupervisor
	s         *Supervisor
	announced []Ensured
	did       *EnsureOutcome
	limit     time.Duration // of status
	said      string        // the outcome in words
}

// didNothing is what a command says that ends without a trace.
const didNothing = "this command installed and started nothing"

func newEnsureCase(t *testing.T, goos string) *ensureCase {
	t.Helper()
	h, f, s := newSup(t, goos)
	h.stop()
	return &ensureCase{harness: h, f: f, s: s}
}

func (c *ensureCase) ensure() error {
	return c.ensureWith(context.Background(), func(Ensured) {})
}

// ensureWith is ensure, and meanwhile happens while the person is told.
func (c *ensureCase) ensureWith(ctx context.Context, meanwhile func(Ensured)) error {
	did, err := c.s.Ensure(ctx, func(what Ensured) {
		c.announced = append(c.announced, what)
		meanwhile(what)
	})
	c.did, c.said = did, strings.Join(did.Words(err, c.s.command), "\n")
	return err
}

// wantDid compares the facts. The words have to be about this service file.
func (c *ensureCase) wantDid(want EnsureOutcome, words string) {
	c.t.Helper()
	want.File = c.s.UnitPath()
	if !reflect.DeepEqual(*c.did, want) {
		c.t.Errorf("the outcome is\n%+v, want\n%+v", *c.did, want)
	}
	if words = strings.ReplaceAll(words, "FILE", want.File); c.said != words {
		c.t.Errorf("it says\n%q, want\n%q", c.said, words)
	}
}

// stopped installs the service and stops it.
func (c *ensureCase) stopped() {
	c.t.Helper()
	if _, err := c.s.Install(); err != nil {
		c.t.Fatal(err)
	}
	if err := c.s.Stop(); err != nil {
		c.t.Fatal(err)
	}
	c.f.calls = nil
}

// slowClock makes the time pass only in the supervisor's sleep. during runs in each one.
func (c *ensureCase) slowClock(during func(n int)) {
	at, n := time.Unix(1_800_000_000, 0), 0
	c.s.Now = func() time.Time { return at }
	c.s.Sleep = func(d time.Duration) {
		at = at.Add(d)
		if n++; during != nil {
			during(n)
		}
	}
}

func isQuery(call string) bool {
	return strings.Contains(call, "launchctl print") || strings.Contains(call, "--user show")
}

// onlyLooked fails when the service manager was told to do something.
func (c *ensureCase) onlyLooked() {
	c.t.Helper()
	for _, call := range c.f.calls {
		if !isQuery(call) {
			c.t.Errorf("it changed something: %s", call)
		}
	}
}

// neverStopped fails when a daemon was stopped, restarted or taken out.
func (c *ensureCase) neverStopped() {
	c.t.Helper()
	for _, call := range c.f.calls {
		for _, no := range []string{"bootout", "kickstart", "restart", "disable", " stop "} {
			if strings.Contains(call, no) {
				c.t.Errorf("it called %s", call)
			}
		}
	}
}

func (c *ensureCase) unit() string {
	c.t.Helper()
	text, err := os.ReadFile(c.s.UnitPath())
	if err != nil {
		c.t.Fatal(err)
	}
	return string(text)
}

func (c *ensureCase) wantAnnounced(want ...Ensured) {
	c.t.Helper()
	if !slices.Equal(c.announced, want) {
		c.t.Errorf("announced %v, want %v", c.announced, want)
	}
}

func onBoth(t *testing.T, test func(*testing.T, *ensureCase)) {
	for _, goos := range []string{"darwin", "linux"} {
		t.Run(goos, func(t *testing.T) { test(t, newEnsureCase(t, goos)) })
	}
}

func writeUnit(t testing.TB, s *Supervisor, text string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(s.UnitPath()), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(s.UnitPath(), []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
}

// Without a service the file is written and the service started, with an account of this
// version and in a home that does not exist yet.
func TestEnsureInstalls(t *testing.T) {
	for _, fresh := range []bool{false, true} {
		t.Run(fmt.Sprintf("fresh %v", fresh), func(t *testing.T) {
			onBoth(t, func(t *testing.T, c *ensureCase) {
				if fresh {
					if err := os.RemoveAll(c.ph); err != nil {
						t.Fatal(err)
					}
				}
				run := c.f.run
				c.s.Run = func(name string, args ...string) error {
					if len(c.announced) != 1 {
						t.Errorf("%s %v before it was announced", name, args)
					}
					return run(name, args...)
				}
				if err := c.ensure(); err != nil {
					t.Fatalf("%v (calls %v)", err, c.f.calls)
				}
				c.wantAnnounced(Installs)
				c.wantDid(EnsureOutcome{Announced: Installs, Made: true, Enabled: FactYes, Started: FactYes}, "")
				c.neverStopped()
				if want, _ := c.s.UnitText(); c.unit() != want {
					t.Errorf("the service file:\n%s", c.unit())
				}
				files, _ := os.ReadDir(filepath.Dir(c.s.UnitPath()))
				st, err := os.Stat(c.s.UnitPath())
				if err != nil || st.Mode().Perm() != 0o644 || len(files) != 1 {
					t.Errorf("%v %v, %d files", st, err, len(files))
				}
				if _, err := c.client().Hello(context.Background()); err != nil {
					t.Error(err)
				}
			})
		})
	}
}

// A stopped service is started. Its file stays, also when it names this program by a link.
func TestEnsureStarts(t *testing.T) {
	onBoth(t, func(t *testing.T, c *ensureCase) {
		real := filepath.Join(c.dir, `v1 & "x" 5%$`)
		link := filepath.Join(c.dir, `herdsman & "x" 5%$`)
		if err := os.WriteFile(real, nil, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(real, link); err != nil {
			t.Fatal(err)
		}
		c.s.Binary = link
		c.stopped()
		c.s.Binary = real
		before := c.unit()
		if err := c.ensure(); err != nil {
			t.Fatalf("%v (calls %v)", err, c.f.calls)
		}
		c.wantAnnounced(Starts)
		c.wantDid(EnsureOutcome{Announced: Starts, Enabled: FactYes, Started: FactYes}, "")
		c.neverStopped()
		if c.unit() != before {
			t.Errorf("the service file is another one:\n%s", c.unit())
		}
	})
}

func TestEnsureLeavesAFileThatItWouldNotWrite(t *testing.T) {
	change := func(old, new string) func(*testing.T, *ensureCase, string) {
		return func(t *testing.T, c *ensureCase, text string) {
			if !strings.Contains(text, old) {
				t.Skip("only for the other system")
			}
			writeUnit(t, c.s, strings.Replace(text, old, new, 1))
		}
	}
	for name, put := range map[string]func(*testing.T, *ensureCase, string){
		"another program":    change("/usr/local/bin/herdsman", "/opt/old/herdsman"),
		"a relative program": change("/usr/local/bin/herdsman", "herdsman"),
		"one argument more":  change("<string>run</string>", "<string>run</string>\n\t\t<string>--inspect</string>"),
		"another flag":       change(" daemon run ", " daemon run --inspect "),
		"another folder": func(t *testing.T, c *ensureCase, text string) {
			writeUnit(t, c.s, strings.ReplaceAll(text, c.ph, "/srv/other"))
		},
		"something at the end": func(t *testing.T, c *ensureCase, text string) { writeUnit(t, c.s, text+"\n") },
		"empty":                func(t *testing.T, c *ensureCase, _ string) { writeUnit(t, c.s, "") },
		"a link to a good one": func(t *testing.T, c *ensureCase, text string) {
			writeUnit(t, c.s, text)
			if err := os.Rename(c.s.UnitPath(), c.s.UnitPath()+".own"); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(c.s.UnitPath()+".own", c.s.UnitPath()); err != nil {
				t.Fatal(err)
			}
		},
		"a folder": func(t *testing.T, c *ensureCase, _ string) {
			if err := os.MkdirAll(c.s.UnitPath(), 0o755); err != nil {
				t.Fatal(err)
			}
		},
		"unreadable": func(t *testing.T, c *ensureCase, text string) {
			if os.Getuid() == 0 {
				t.Skip("root reads every file")
			}
			writeUnit(t, c.s, text)
			if err := os.Chmod(c.s.UnitPath(), 0); err != nil {
				t.Fatal(err)
			}
		},
		"in a folder that cannot be read": func(t *testing.T, c *ensureCase, text string) {
			if os.Getuid() == 0 {
				t.Skip("root reads every folder")
			}
			writeUnit(t, c.s, text)
			dir := filepath.Dir(c.s.UnitPath())
			if err := os.Chmod(dir, 0); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = os.Chmod(dir, 0o755) })
		},
	} {
		t.Run(name, func(t *testing.T) {
			onBoth(t, func(t *testing.T, c *ensureCase) {
				text, err := c.s.UnitText()
				if err != nil {
					t.Fatal(err)
				}
				put(t, c, text)
				before, _ := os.Lstat(c.s.UnitPath())
				err = c.ensure()
				// An install puts the service into this folder, so it is no advice for another one.
				advice := "To start it with the service file that is there: herdsman daemon start"
				switch name {
				case "another program":
					advice = "for another program, /opt/old/herdsman. " + exportFirst + ". To have a service for this one: herdsman daemon --private-home " + c.ph + " install. It replaces the service file"
				case "a relative program":
					advice = "Look at the daemon with: herdsman daemon status"
				case "another folder":
					advice = "is for the private home /srv/other. Look at that daemon with: herdsman daemon --private-home /srv/other status"
				case "empty", "unreadable", "in a folder that cannot be read":
					advice = "Look at the daemon with: herdsman daemon status"
				case "a folder", "a link to a good one":
					advice = ""
				}
				if err == nil || !strings.Contains(err.Error(), c.s.UnitPath()) || !strings.Contains(err.Error(), advice) ||
					!strings.Contains(advice, "install") && strings.Contains(err.Error(), " install. It replaces") {
					t.Errorf("got %v", err)
				}
				after, _ := os.Lstat(c.s.UnitPath())
				if before != nil && (after == nil || !os.SameFile(before, after) || !after.ModTime().Equal(before.ModTime())) {
					t.Error("the file was touched")
				}
				c.onlyLooked()
				c.wantAnnounced()
			})
		})
	}
}

// systemd reads units from folders that herdsman does not write to.
func TestEnsureAsksSystemdForOtherFiles(t *testing.T) {
	const other = "/etc/systemd/user/herdsman-daemon.service"
	for name, answer := range map[string]string{
		"in another folder": "LoadState=loaded\nFragmentPath=" + other + "\nDropInPaths=\nNeedDaemonReload=no\n",
		"masked":            "LoadState=masked\nFragmentPath=/dev/null\nDropInPaths=\nNeedDaemonReload=no\n",
		"a drop-in":         "LoadState=not-found\nFragmentPath=\nDropInPaths=/etc/systemd/user/herdsman-daemon.service.d/a.conf\nNeedDaemonReload=no\n",
		"half an answer":    "LoadState=not-found\nFragmentPath=\nNeedDaemonReload=no\n",
		"no answer":         "",
	} {
		for _, installed := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s, installed %v", name, installed), func(t *testing.T) {
				c := newEnsureCase(t, "linux")
				if installed {
					c.stopped()
				}
				query := c.f.query
				c.s.Query = func(name string, args ...string) (string, error) {
					if out, err := query(name, args...); !slices.Contains(args, "LoadState") {
						return out, err
					}
					return answer, nil
				}
				if err := c.ensure(); err == nil || c.said != didNothing {
					t.Errorf("got %v", err)
				}
				if exists(c.s.UnitPath()) != installed {
					t.Error("the service file changed")
				}
				c.onlyLooked()
				c.wantAnnounced()
			})
		}
	}
}

// A service that is loaded is only waited for, also when its file is gone, when the data
// cannot be read, and when the daemon answers late.
func TestEnsureWaitsForALoadedService(t *testing.T) {
	onBoth(t, func(t *testing.T, c *ensureCase) {
		c.f.loaded = true
		account := filepath.Join(c.ph, "daemon", "account.db")
		if err := os.Rename(account, account+".own"); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(account, []byte("no database"), 0o600); err != nil {
			t.Fatal(err)
		}
		c.slowClock(func(n int) {
			if n == 3 {
				if err := os.Rename(account+".own", account); err != nil {
					t.Fatal(err)
				}
				c.start()
			}
		})
		if err := c.ensure(); err != nil {
			t.Fatal(err)
		}
		if exists(c.s.UnitPath()) {
			t.Error("it wrote a service file")
		}
		c.onlyLooked()
		c.wantAnnounced()
	})
}

func holdLock(t *testing.T, path, record string) (release func()) {
	t.Helper()
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR|os.O_TRUNC, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString(record); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = f.Close() })
	return func() { _ = f.Close() }
}

// A daemon holds its locks before it has a socket. Then it is waited for, and when it does
// not answer in time the message says what holds which lock.
func TestEnsureWaitsForAHeldLock(t *testing.T) {
	record := func(c *ensureCase, home string) string {
		return fmt.Sprintf(`{"pid":4242,"version":"0.9.0","start":1,"private_home":%q,"socket":%q}`, home, SocketPath(home))
	}
	for name, hold := range map[string]func(*testing.T, *ensureCase) (string, func()){
		"the account's": func(t *testing.T, c *ensureCase) (string, func()) {
			return "pid 4242 (version 0.9.0", holdLock(t, AccountLockPath(c.home), record(c, c.ph))
		},
		"the account's without a record": func(t *testing.T, c *ensureCase) (string, func()) {
			return AccountLockPath(c.home), holdLock(t, AccountLockPath(c.home), "")
		},
		"the folder's": func(t *testing.T, c *ensureCase) (string, func()) {
			path := filepath.Join(c.ph, stateLockName)
			return path, holdLock(t, path, record(c, c.ph))
		},
	} {
		for _, answers := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s, answers %v", name, answers), func(t *testing.T) {
				onBoth(t, func(t *testing.T, c *ensureCase) {
					text, release := hold(t, c)
					c.slowClock(func(n int) {
						if answers && n == 3 {
							release()
							c.start()
						}
					})
					err := c.ensure()
					if answers && err != nil {
						t.Error(err)
					}
					if !answers && (err == nil || !strings.Contains(err.Error(), "no hello from the daemon within 3s") || !strings.Contains(err.Error(), text)) {
						t.Errorf("got %v", err)
					}
					if exists(c.s.UnitPath()) {
						t.Error("it wrote a service file")
					}
					c.onlyLooked()
					c.wantAnnounced()
				})
			})
		}
	}
}

// A daemon that somebody started for another folder never answers here.
func TestEnsureNamesADaemonOfAnotherFolderAtOnce(t *testing.T) {
	onBoth(t, func(t *testing.T, c *ensureCase) {
		holdLock(t, AccountLockPath(c.home), `{"pid":4242,"version":"0.9.0","start":1,"private_home":"/srv/p","socket":"/srv/p/run/daemon.sock"}`)
		c.slowClock(func(int) { t.Fatal("it waited") })
		var running *ErrRunning
		if err := c.ensure(); !errors.As(err, &running) || running.Holder.PID != 4242 {
			t.Errorf("got %v", err)
		}
		c.onlyLooked()
		c.wantAnnounced()
	})
}

// before lets something happen after the last look of a login that saw no service, directly
// before it makes the file.
func before(t *testing.T, happens func()) {
	t.Helper()
	old := link
	t.Cleanup(func() { link = old })
	link = func(from, to string) error {
		link = old
		happens()
		return old(from, to)
	}
}

// Of two logins that both saw no service, the later one only waits.
func TestEnsureTwiceAtTheSameTime(t *testing.T) {
	onBoth(t, func(t *testing.T, c *ensureCase) {
		first := &ensureCase{harness: c.harness, f: c.f}
		sup := *c.s
		first.s = &sup
		var file os.FileInfo
		var calls int
		var winner *Daemon
		before(t, func() {
			if err := first.ensure(); err != nil {
				t.Fatal(err)
			}
			first.wantAnnounced(Installs)
			winner = c.d
			file, _ = os.Lstat(c.s.UnitPath())
			calls = len(c.f.calls)
		})
		if err := c.ensure(); err != nil {
			t.Fatal(err)
		}
		c.wantAnnounced(Installs) // It says so first, and only then sees the other one.
		c.wantDid(EnsureOutcome{Announced: Installs, Another: true}, "somebody else started the daemon meanwhile, so "+didNothing)
		c.f.calls = c.f.calls[calls:]
		c.onlyLooked()
		after, err := os.Lstat(c.s.UnitPath())
		if err != nil || !os.SameFile(file, after) {
			t.Errorf("the file was replaced: %v", err)
		}
		if winner == nil || winner != c.d || c.cancel == nil {
			t.Error("the daemon of the first login is gone")
		}
	})
}

func TestEnsureLeavesAFileThatAppears(t *testing.T) {
	onBoth(t, func(t *testing.T, c *ensureCase) {
		before(t, func() { writeUnit(t, c.s, "my own") })
		if err := c.ensure(); err == nil || !strings.Contains(err.Error(), "was left alone") || c.said != didNothing {
			t.Errorf("got %v", err)
		}
		if c.unit() != "my own" || len(c.staged()) != 0 {
			t.Errorf("%v beside the file, which is now:\n%s", c.staged(), c.unit())
		}
		c.onlyLooked()
		c.wantAnnounced(Installs)
	})
}

// When the manager says no because another command was faster, the daemon is waited for.
// When it says no by itself, that is the error.
func TestEnsureWhenTheManagerSaysNo(t *testing.T) {
	for _, faster := range []bool{false, true} {
		t.Run(fmt.Sprintf("another was faster %v", faster), func(t *testing.T) {
			onBoth(t, func(t *testing.T, c *ensureCase) {
				c.s.Run = func(_ string, args ...string) error {
					if !slices.Contains(args, "bootstrap") && !slices.Contains(args, "--now") {
						return nil
					}
					if faster {
						c.f.loaded = true
						c.start()
					}
					return errors.New("manager refused")
				}
				err := c.ensure()
				if faster && err != nil || !faster && (err == nil || !strings.Contains(err.Error(), "manager refused")) {
					t.Errorf("got %v", err)
				}
				c.wantAnnounced(Installs)
				// launchd is asked twice, and only the second answer was no. systemd is asked once.
				want, does := EnsureOutcome{Announced: Installs, Made: true, Enabled: FactUnknown, Started: FactUnknown}, "may have enabled and started the service"
				if c.s.goos() == "darwin" {
					want.Enabled, does = FactYes, "enabled the service, and may have started it"
				}
				words := "this command made the service file FILE, which stays. It " + does
				if !faster {
					words += ". Look at it with: herdsman daemon status"
				}
				c.wantDid(want, words)
			})
		})
	}
}

// A daemon that does not answer in time stays installed, and the outcome says so.
func TestEnsureWithALateHello(t *testing.T) {
	onBoth(t, func(t *testing.T, c *ensureCase) {
		c.s.Run = func(string, ...string) error { return nil }
		c.slowClock(nil)
		if err := c.ensure(); err == nil || !strings.Contains(err.Error(), "no hello") {
			t.Errorf("got %v", err)
		}
		if !c.s.Installed() {
			t.Error("the service file is gone")
		}
		c.wantDid(EnsureOutcome{Announced: Installs, Made: true, Enabled: FactYes, Started: FactYes}, "this command made the service file FILE, which stays. The service manager accepted this command's request to enable and start the service")
	})
}

func TestEnsureStopsWhenItIsCancelled(t *testing.T) {
	onBoth(t, func(t *testing.T, c *ensureCase) {
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		if _, err := c.s.Ensure(ctx, func(Ensured) { t.Error("announced") }); !errors.Is(err, context.Canceled) {
			t.Errorf("cancelled before: %v", err)
		}
		if exists(c.s.UnitPath()) || len(c.f.calls) != 0 {
			t.Errorf("it did something: %v", c.f.calls)
		}

		// After the last question to the manager and before the file.
		ctx, cancel = context.WithCancel(context.Background())
		query := c.f.query
		c.s.Query = func(name string, args ...string) (string, error) {
			out, err := query(name, args...)
			if c.s.goos() == "darwin" || slices.Contains(args, "LoadState") {
				cancel()
			}
			return out, err
		}
		if _, err := c.s.Ensure(ctx, func(Ensured) { t.Error("announced") }); !errors.Is(err, context.Canceled) {
			t.Errorf("cancelled before the file: %v", err)
		}
		if exists(c.s.UnitPath()) {
			t.Error("it wrote the file")
		}
		c.onlyLooked()
		c.s.Query = query

		// While the daemon starts.
		ctx, cancel = context.WithCancel(context.Background())
		c.s.Run = func(string, ...string) error { return nil }
		slept := 0
		c.s.Sleep = func(time.Duration) { slept++; cancel() }
		if _, err := c.s.Ensure(ctx, func(Ensured) {}); !errors.Is(err, context.Canceled) || slept != 1 {
			t.Errorf("cancelled while it waits: %v after %d", err, slept)
		}
	})
}

// A manager that hangs is ended with the command, and not only at the deadline.
func TestEnsureCancelsAManagerThatHangs(t *testing.T) {
	bin := t.TempDir()
	mark := filepath.Join(bin, "asked")
	for _, name := range []string{"launchctl", "systemctl"} {
		if err := os.WriteFile(filepath.Join(bin, name), []byte("#!/bin/sh\n: > '"+mark+"'\nexec /bin/sleep 60\n"), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", bin)
	onBoth(t, func(t *testing.T, c *ensureCase) {
		_ = os.Remove(mark)
		c.s.Run, c.s.Query, c.s.Wait = nil, nil, time.Minute
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		go func() {
			for !exists(mark) && ctx.Err() == nil {
				time.Sleep(10 * time.Millisecond)
			}
			cancel()
		}()
		start := time.Now()
		_, err := c.s.Ensure(ctx, func(Ensured) { t.Error("announced") })
		if !errors.Is(err, context.Canceled) || time.Since(start) > 40*time.Second {
			t.Errorf("%v after %v", err, time.Since(start))
		}
	})
}

// accountOf makes an account database of the schema n, with or without its side files.
func accountOf(n int, sides bool) func(*testing.T, string) {
	return func(t *testing.T, path string) {
		db, err := store.Open(path, store.Writer, store.KindAccount)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := db.Exec(fmt.Sprintf("PRAGMA user_version = %d", n)); err != nil {
			t.Fatal(err)
		}
		if err := db.Query("PRAGMA wal_checkpoint(TRUNCATE)", nil, func(store.Row) error { return nil }); err != nil {
			t.Fatal(err)
		}
		if err := db.Close(); err != nil {
			t.Fatal(err)
		}
		for _, side := range []string{"-wal", "-shm"} {
			if !exists(path + side) {
				t.Fatalf("no %s to begin with", side)
			}
			if !sides {
				if err := os.Remove(path + side); err != nil {
					t.Fatal(err)
				}
			}
		}
	}
}

// Data that is not surely fine starts nothing, whether the service is installed or not. The
// databases are real ones, and the reader is the daemon's own.
func TestEnsureStartsNothingWithDataThatIsNotSurelyFine(t *testing.T) {
	content := func(text string, mode os.FileMode) func(*testing.T, string) {
		return func(t *testing.T, path string) {
			for _, side := range []string{"", "-wal", "-shm"} {
				_ = os.Remove(path + side)
			}
			if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := os.Chmod(path, mode); err != nil {
				t.Fatal(err)
			}
		}
	}
	newest := store.Newest(store.KindAccount)
	const older, newer, unclear = "converts it for good", "is from a newer herdsman", "cannot be checked"
	for name, k := range map[string]struct {
		make func(*testing.T, string)
		says string
	}{
		"older":                    {accountOf(newest-1, true), older},
		"empty":                    {content("", 0o600), older},
		"newer":                    {accountOf(newest+1, true), newer},
		"older without side files": {accountOf(newest-1, false), unclear},
		"newer without side files": {accountOf(newest+1, false), unclear},
		"current without its side": {accountOf(newest, false), unclear},
		"no database":              {content(strings.Repeat("x", 4096), 0o600), unclear},
		"open to others":           {content("", 0o644), unclear},
		"unreadable":               {content("", 0), unclear},
		"a folder": {func(t *testing.T, path string) {
			content("", 0o600)(t, path)
			if err := os.Remove(path); err != nil {
				t.Fatal(err)
			}
			if err := os.Mkdir(path, 0o700); err != nil {
				t.Fatal(err)
			}
		}, unclear},
	} {
		for _, installed := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s, installed %v", name, installed), func(t *testing.T) {
				onBoth(t, func(t *testing.T, c *ensureCase) {
					explicit := "herdsman daemon --private-home " + c.ph + " install"
					if installed {
						c.stopped()
						explicit = "herdsman daemon start"
					}
					path := filepath.Join(c.ph, "daemon", "account.db")
					k.make(t, path)
					had, _ := os.ReadFile(path)
					err := c.ensure()
					if err == nil || c.said != didNothing || !strings.Contains(err.Error(), k.says) || !strings.Contains(err.Error(), path) && k.says != newer {
						t.Errorf("got %v", err)
					}
					if k.says != newer && err != nil && !strings.Contains(err.Error(), explicit) {
						t.Errorf("it does not name %s: %v", explicit, err)
					}
					if has, _ := os.ReadFile(path); !bytes.Equal(had, has) {
						t.Error("the data changed")
					}
					if exists(c.s.UnitPath()) != installed {
						t.Error("the service file changed")
					}
					c.onlyLooked()
					c.wantAnnounced()
				})
			})
		}
	}
}

// staged are the files that are not finished beside the service file.
func (c *ensureCase) staged() []string {
	c.t.Helper()
	left, err := filepath.Glob(filepath.Join(filepath.Dir(c.s.UnitPath()), ".daemon.*"))
	if err != nil {
		c.t.Fatal(err)
	}
	return left
}

// What changes while the person is told counts: everything is looked at again, and nothing
// is installed, enabled or started on the ground of the first look.
func TestEnsureLooksAgainAfterItSaysSo(t *testing.T) {
	account := func(c *ensureCase) string { return filepath.Join(c.ph, "daemon", "account.db") }
	for name, k := range map[string]struct {
		happens func(*testing.T, *ensureCase)
		says    string // "": the daemon that won is waited for
		unit    string // the service file afterwards, when it is another one
	}{
		"an older account": {happens: func(t *testing.T, c *ensureCase) {
			accountOf(store.Newest(store.KindAccount)-1, true)(t, account(c))
		}, says: "converts it for good"},
		"a side file without its database": {happens: func(t *testing.T, c *ensureCase) {
			for _, side := range []string{"", "-shm"} {
				if err := os.Remove(account(c) + side); err != nil {
					t.Fatal(err)
				}
			}
		}, says: "account.db-wal"},
		"a broken registry": {happens: func(t *testing.T, c *ensureCase) {
			if err := os.WriteFile(filepath.Join(c.ph, "daemon", "routes.json"), []byte("{"), 0o600); err != nil {
				t.Fatal(err)
			}
		}, says: "routes.json"},
		"a manual daemon": {happens: func(_ *testing.T, c *ensureCase) { c.start() }},
		"a manual daemon with an account that is not fine": {happens: func(t *testing.T, c *ensureCase) {
			holdLock(t, AccountLockPath(c.home), "")
			holdLock(t, filepath.Join(c.ph, stateLockName), "")
			accountOf(store.Newest(store.KindAccount)-1, true)(t, account(c))
			c.slowClock(nil)
		}, says: "It was left alone"},
		"another service file": {happens: func(t *testing.T, c *ensureCase) { writeUnit(t, c.s, "my own") }, says: "was left alone", unit: "my own"},
	} {
		for _, installed := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s, installed %v", name, installed), func(t *testing.T) {
				onBoth(t, func(t *testing.T, c *ensureCase) {
					want, says := k.unit, Installs
					if installed {
						c.stopped()
						says = Starts
						if want == "" {
							want = c.unit()
						}
					}
					err := c.ensureWith(context.Background(), func(Ensured) { k.happens(t, c) })
					switch {
					case k.says == "" && err != nil:
						t.Error(err)
					case k.says != "" && (err == nil || !strings.Contains(err.Error(), k.says)):
						t.Errorf("got %v", err)
					case k.says != "" && c.said != didNothing || k.says == "" && c.said != "somebody else started the daemon meanwhile, so "+didNothing:
						t.Errorf("what it says about itself: %q", c.said)
					case err != nil && strings.Contains(err.Error(), "uninstall"):
						t.Errorf("it would take away what somebody else did: %v", err)
					}
					if exists(c.s.UnitPath()) != (want != "") || want != "" && c.unit() != want {
						t.Error("the service file is another one")
					}
					if left := c.staged(); len(left) != 0 {
						t.Errorf("it left %v", left)
					}
					c.onlyLooked()
					c.wantAnnounced(says)
				})
			})
		}
	}
}

// Who takes the service away meanwhile does not want it, so it is not made again.
func TestEnsureDoesNotBringBackARemovedService(t *testing.T) {
	onBoth(t, func(t *testing.T, c *ensureCase) {
		c.stopped()
		err := c.ensureWith(context.Background(), func(Ensured) {
			if err := os.Remove(c.s.UnitPath()); err != nil {
				t.Fatal(err)
			}
		})
		if err == nil || c.said != didNothing || !strings.Contains(err.Error(), "was removed") || exists(c.s.UnitPath()) {
			t.Errorf("got %v", err)
		}
		c.onlyLooked()
	})
}

// Directly before the file is made, the command can have been stopped or have no time left.
func TestEnsureMakesNoFileWithoutTime(t *testing.T) {
	for _, stopped := range []bool{false, true} {
		t.Run(fmt.Sprintf("stopped %v", stopped), func(t *testing.T) {
			onBoth(t, func(t *testing.T, c *ensureCase) {
				ctx, cancel := context.WithCancel(context.Background())
				defer cancel()
				at := time.Unix(1_800_000_000, 0)
				c.s.Now = func() time.Time { return at }
				told := false
				c.s.Query = func(name string, args ...string) (string, error) {
					out, err := c.f.query(name, args...)
					if told && !slices.Contains(args, "LoadState") { // The last look.
						if stopped {
							cancel()
						} else {
							at = at.Add(c.s.Wait)
						}
					}
					return out, err
				}
				err := c.ensureWith(ctx, func(Ensured) { told = true })
				if stopped && !errors.Is(err, context.Canceled) || !stopped && (err == nil || !strings.Contains(err.Error(), "within 3s")) || c.said != didNothing {
					t.Errorf("got %v", err)
				}
				if exists(c.s.UnitPath()) || len(c.staged()) != 0 {
					t.Error("it made a file")
				}
				c.onlyLooked()
			})
		})
	}
}

// The file is there after a failed sync of its folder, and the message does not deny it.
func TestEnsureSaysThatTheFileStaysAfterAFailedSync(t *testing.T) {
	onBoth(t, func(t *testing.T, c *ensureCase) {
		oldLink, oldSync := link, fsync
		t.Cleanup(func() { link, fsync = oldLink, oldSync })
		link = func(from, to string) error {
			fsync = func(*os.File) error { return errors.New("the disk is gone") }
			return oldLink(from, to)
		}
		err := c.ensure()
		if err == nil || !strings.Contains(err.Error(), "the disk is gone") {
			t.Errorf("got %v", err)
		}
		c.wantDid(EnsureOutcome{Announced: Installs, Made: true}, "this command made the service file FILE, which stays. It did not enable or start the service")
		if want, _ := c.s.UnitText(); c.unit() != want || len(c.staged()) != 0 {
			t.Errorf("the service file:\n%s", c.unit())
		}
		c.onlyLooked()
		c.wantAnnounced(Installs)
	})
}

// What systemd has loaded can be more than the file, and only its own answer after the
// reload tells. Without the whole answer nothing is enabled.
func TestEnsureChecksWhatSystemdHasLoaded(t *testing.T) {
	const dropIn = "/etc/systemd/user/herdsman-daemon.service.d/home.conf"
	for name, k := range map[string]struct {
		key, value string // what systemd answers after the reload; no value: the key is missing
		text       string // what the file is after the reload
	}{
		"a drop-in":            {key: "DropInPaths=", value: dropIn},
		"another file":         {key: "FragmentPath=", value: "/etc/systemd/user/herdsman-daemon.service"},
		"a file that is bad":   {key: "LoadState=", value: "bad-setting"},
		"a file that is newer": {key: "NeedDaemonReload=", value: "yes"},
		"no drop-ins key":      {key: "DropInPaths="},
		"no file key":          {key: "FragmentPath="},
		"no state key":         {key: "LoadState="},
		"no reload key":        {key: "NeedDaemonReload="},
		"another text":         {text: "[Service]\nExecStart=/bin/other\n"},
	} {
		for _, installed := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s, installed %v", name, installed), func(t *testing.T) {
				c := newEnsureCase(t, "linux")
				if installed {
					c.stopped()
				}
				reloaded := false
				c.s.Run = func(name string, args ...string) error {
					if slices.Contains(args, "daemon-reload") {
						reloaded = true
						if k.text != "" {
							writeUnit(t, c.s, k.text)
						}
					}
					return c.f.run(name, args...)
				}
				c.s.Query = func(name string, args ...string) (string, error) {
					out, err := c.f.query(name, args...)
					if !reloaded || k.key == "" {
						return out, err
					}
					var kept strings.Builder
					for line := range strings.Lines(out) {
						switch {
						case !strings.HasPrefix(line, k.key):
							kept.WriteString(line)
						case k.value != "":
							kept.WriteString(k.key + k.value + "\n")
						}
					}
					return kept.String(), err
				}
				err := c.ensure()
				next := "To start it with the service file that is there: herdsman daemon start"
				if strings.HasPrefix(k.value, "/etc/") || k.value == "yes" { // Another file, a drop-in that cannot be read, or not all is loaded.
					next = "Look at the daemon with: herdsman daemon status"
				}
				if err == nil || k.value != "" && !strings.Contains(err.Error(), "systemctl --user cat herdsman-daemon.service. "+next) {
					t.Errorf("got %v", err)
				}
				if installed {
					c.wantDid(EnsureOutcome{Announced: Starts}, didNothing)
				} else {
					c.wantDid(EnsureOutcome{Announced: Installs, Made: true}, "this command made the service file FILE, which stays. It did not enable or start the service")
				}
				want, _ := c.s.UnitText()
				if k.text != "" {
					want = k.text
				}
				if c.unit() != want {
					t.Errorf("the service file:\n%s", c.unit())
				}
				if !reloaded || c.f.index("enable") >= 0 {
					t.Errorf("reloaded %v, calls %v", reloaded, c.f.calls)
				}
			})
		}
	}
}

// Without a database its side files must not be there either, and the routes must be
// readable. Otherwise the daemon ends at every start, and the manager starts it for ever.
func TestEnsureStartsNothingWithHalfOfTheData(t *testing.T) {
	for file, text := range map[string]string{
		"account.db-wal": "", "account.db-shm": "", "account.db-journal": "", "routes.json": "{",
	} {
		for _, installed := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s, installed %v", file, installed), func(t *testing.T) {
				onBoth(t, func(t *testing.T, c *ensureCase) {
					if installed {
						c.stopped()
					}
					dir := filepath.Join(c.ph, "daemon")
					if file != "routes.json" {
						for _, side := range []string{"", "-wal", "-shm", "-journal"} {
							_ = os.Remove(filepath.Join(dir, "account.db"+side))
						}
					}
					path := filepath.Join(dir, file)
					if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
						t.Fatal(err)
					}
					if err := os.Chmod(path, 0o644); err != nil {
						t.Fatal(err)
					}
					if err := c.ensure(); err == nil || c.said != didNothing || !strings.Contains(err.Error(), path) {
						t.Errorf("got %v", err)
					}
					if has, err := os.ReadFile(path); err != nil || string(has) != text || file != "routes.json" && exists(filepath.Join(dir, "account.db")) {
						t.Errorf("the data changed: %q %v", has, err)
					}
					if exists(c.s.UnitPath()) != installed {
						t.Error("the service file changed")
					}
					c.onlyLooked()
					c.wantAnnounced()
				})
			})
		}
	}
}

// The daemon refuses a home that others can read, so the manager would try for ever.
func TestEnsureStartsNothingInAHomeThatTheDaemonRefuses(t *testing.T) {
	onBoth(t, func(t *testing.T, c *ensureCase) {
		if err := os.Chmod(c.ph, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := c.ensure(); err == nil || !strings.Contains(err.Error(), "mode 700") || exists(c.s.UnitPath()) {
			t.Errorf("got %v", err)
		}
		c.onlyLooked()
		c.wantAnnounced()
	})
}

func TestEnsureWithoutASystemdSession(t *testing.T) {
	c := newEnsureCase(t, "linux")
	c.s.Query = func(string, ...string) (string, error) {
		return "", errors.New("systemctl --user: exit status 1: Failed to connect to bus: No medium found")
	}
	if err := c.ensure(); err == nil || !strings.Contains(err.Error(), "herdsman daemon --private-home "+c.ph+" run") || exists(c.s.UnitPath()) {
		t.Errorf("got %v", err)
	}
	c.wantAnnounced()
}

// ensureRunning is a login's call, with an environment and a home of the test.
func (c *ensureCase) ensureRunning(env map[string]string) (string, error) {
	c.t.Helper()
	var out, errs bytes.Buffer
	a := &AdminEnv{Getenv: func(k string) string { return env[k] }, Stdout: &out, Stderr: &errs, Version: testVersion, Executable: c.cfg.Executable, Supervisor: c.s}
	err := a.EnsureRunning(context.Background())
	if out.Len() != 0 {
		c.t.Errorf("stdout has %q", out.String())
	}
	return errs.String(), err
}

func TestEnsureRunningOnlyForTheUsualFolder(t *testing.T) {
	c := newEnsureCase(t, "linux")
	user := filepath.Join(c.dir, "u")
	t.Setenv("HOME", user)
	usual := filepath.Join(user, ".herdsman-private")
	for _, env := range []map[string]string{
		{"HERDSMAN_STATE_DIR": "/srv/x"}, {"HERDSMAN_PRIVATE_HOME": "/srv/x"}, {"HERDSMAN_STATE_DIR": usual},
		{"HERDSMAN_STATE_DIR": "relative"}, {"HERDSMAN_PRIVATE_HOME": "relative"},
	} {
		said, err := c.ensureRunning(env)
		if err == nil || said != "" || env["HERDSMAN_STATE_DIR"] != "relative" && !strings.HasSuffix(err.Error(), " run") {
			t.Errorf("%v: %q, %v", env, said, err)
		}
	}
	// Only the data of the folder that was asked decides about the export.
	old := filepath.Join(c.dir, "old")
	oldAccount(t, old)
	for _, name := range []string{"HERDSMAN_PRIVATE_HOME", "HERDSMAN_STATE_DIR"} {
		_, err := c.ensureRunning(map[string]string{name: old})
		if before, _, found := strings.Cut(err.Error(), "with the same environment: "); !found || strings.Count(before, exportFirst) != 1 {
			t.Errorf("%s: no export before the command: %v", name, err)
		}
		if _, err = c.ensureRunning(map[string]string{name: "/srv/x"}); strings.Contains(err.Error(), "export") {
			t.Errorf("%s: an export from an empty folder: %v", name, err)
		}
	}
	if len(c.f.calls) != 0 || exists(c.s.UnitPath()) || exists(user) {
		t.Errorf("it did something: %v", c.f.calls)
	}
}

// It says what it does in two lines, then which routes wait, and nothing when it only waited.
func TestEnsureRunningSaysWhatItDoes(t *testing.T) {
	user := shortDir(t) // A socket's path has to be short.
	t.Setenv("HOME", user)
	h := newAccountHarnessWith(t, func(_ string, cfg *Config) {
		cfg.Home, cfg.PrivateHome = user, filepath.Join(user, ".herdsman-private")
	})
	h.home, h.ph = h.cfg.Home, h.cfg.PrivateHome
	h.setDefaultBackend("herdr-tui")
	f := &fakeSupervisor{h: h}
	c := &ensureCase{harness: h, f: f, s: &Supervisor{Home: h.home, PrivateHome: h.ph, Binary: "/usr/local/bin/herdsman", OnPath: "/usr/local/bin/herdsman", Version: testVersion, GOOS: "linux", Run: f.run, Query: f.query, Wait: 3 * time.Second}}
	f.unit = c.s.UnitPath()
	h.route("a")
	h.stop()
	says := func(env map[string]string, undo string, stale bool) {
		t.Helper()
		said, err := c.ensureRunning(env)
		if err != nil {
			t.Fatal(err)
		}
		lines := strings.Split(strings.TrimSuffix(said, "\n"), "\n")
		if len(lines) < 2 || !strings.Contains(lines[0], "recorded work") || !strings.Contains(lines[0], "at each login from now on") || !strings.HasSuffix(lines[1], undo) {
			t.Errorf("it says %q", said)
		}
		if want := map[bool]int{false: 2, true: 3}[stale]; len(lines) != want || stale && !strings.HasPrefix(lines[2], "route a: setup proof stale") {
			t.Errorf("stale %v: it says %q", stale, said)
		}
	}
	says(nil, "if this command installs it, undo that with: herdsman daemon uninstall", false)
	if said, err := c.ensureRunning(nil); err != nil || said != "" {
		t.Errorf("a daemon that runs: %q, %v", said, err)
	}
	if err := c.s.Stop(); err != nil {
		t.Fatal(err)
	}
	newVersion(t, h)
	says(map[string]string{"HERDSMAN_PRIVATE_HOME": h.ph + "/"}, "if this command starts it, stop it again with: herdsman daemon --private-home "+h.ph+" stop", true)
}
