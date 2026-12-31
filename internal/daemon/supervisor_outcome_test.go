package daemon

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// starts are the orders that start the service.
func (c *ensureCase) starts() (n int) {
	for _, call := range c.f.calls {
		if strings.Contains(call, "launchctl bootstrap") || strings.Contains(call, "enable --now") {
			n++
		}
	}
	return n
}

// The same service file can appear while the person is told, and nobody starts it. The
// command looks again, says nothing for a second time, and starts what is there once.
func TestEnsureSaysItOnceWhenTheFileAppears(t *testing.T) {
	onBoth(t, func(t *testing.T, c *ensureCase) {
		var made os.FileInfo
		err := c.ensureWith(context.Background(), func(Ensured) {
			if made != nil {
				return
			}
			text, err := c.s.UnitText()
			if err != nil {
				t.Fatal(err)
			}
			writeUnit(t, c.s, text)
			made, _ = os.Lstat(c.s.UnitPath())
		})
		if err != nil {
			t.Fatalf("%v (calls %v)", err, c.f.calls)
		}
		c.wantAnnounced(Installs)
		if n := c.starts(); n != 1 {
			t.Errorf("it started the service %d times: %v", n, c.f.calls)
		}
		c.neverStopped()
		if after, err := os.Lstat(c.s.UnitPath()); err != nil || !os.SameFile(made, after) || !made.ModTime().Equal(after.ModTime()) || len(c.staged()) != 0 {
			t.Errorf("the file was replaced (%v), and %v is beside it", err, c.staged())
		}
		// The way back that was announced would take away the file of somebody else.
		c.wantDid(EnsureOutcome{Announced: Installs, Enabled: FactYes, Started: FactYes},
			"somebody else made the service file FILE meanwhile. The service manager accepted this command's request to enable and start the service. To stop it, run herdsman daemon stop")
	})
}

// launchd takes two orders, and each one can fail by itself.
func TestEnsureKnowsWhatLaunchdWasAskedFor(t *testing.T) {
	const made = "this command made the service file FILE, which stays. It "
	no := errors.New("launchctl said no")
	for name, k := range map[string]struct {
		run  func(c *ensureCase, cancel func(), args []string) error
		good bool
		want EnsureOutcome
		says string
	}{
		"enable fails": {func(_ *ensureCase, _ func(), args []string) error {
			if args[0] == "enable" {
				return no
			}
			t.Errorf("it went on with %q", args)
			return nil
		}, false, EnsureOutcome{Enabled: FactUnknown}, "may have enabled the service, and did not start it. Look at it with: herdsman daemon status"},
		"stopped between the two": {func(_ *ensureCase, cancel func(), args []string) error {
			if args[0] != "enable" {
				t.Errorf("it went on with %q", args)
			}
			cancel()
			return nil
		}, false, EnsureOutcome{Enabled: FactYes}, "enabled the service, and did not start it"},
		"bootstrap fails": {func(_ *ensureCase, _ func(), args []string) error {
			if args[0] == "bootstrap" {
				return no
			}
			return nil
		}, false, EnsureOutcome{Enabled: FactYes, Started: FactUnknown}, "enabled the service, and may have started it. Look at it with: herdsman daemon status"},
	} {
		t.Run(name, func(t *testing.T) {
			c := newEnsureCase(t, "darwin")
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			c.s.Run = func(_ string, args ...string) error { return k.run(c, cancel, args) }
			if err := c.ensureWith(ctx, func(Ensured) {}); (err == nil) != k.good {
				t.Errorf("got %v", err)
			}
			k.want.Announced, k.want.Made = Installs, true
			c.wantDid(k.want, made+k.says)
		})
	}
}

// Somebody else can load the service after the last look. Then it is enabled, but the start
// was not this command's.
func TestEnsureDoesNotClaimTheStartOfALoadedService(t *testing.T) {
	c := newEnsureCase(t, "darwin")
	query := c.f.query
	c.s.Query = func(name string, args ...string) (string, error) {
		if c.s.Installed() && !c.f.loaded { // The look of the start itself.
			c.f.loaded = true
			c.start()
		}
		return query(name, args...)
	}
	if err := c.ensure(); err != nil {
		t.Fatal(err)
	}
	if c.starts() != 0 {
		t.Errorf("it started the service: %v", c.f.calls)
	}
	c.wantDid(EnsureOutcome{Announced: Installs, Made: true, Enabled: FactYes},
		"this command made the service file FILE, which stays. It enabled the service, which somebody else had started")
}

// When the start is refused before anything was asked for, a daemon that answers is not of
// this command.
func TestEnsureNamesTheOtherDaemonAfterARefusedStart(t *testing.T) {
	for _, installed := range []bool{false, true} {
		c := newEnsureCase(t, "linux")
		want, words := EnsureOutcome{Announced: Installs, Made: true, Another: true}, "this command made the service file FILE, which stays. It did not enable or start the service. Somebody else started the daemon"
		if installed {
			c.stopped()
			want, words = EnsureOutcome{Announced: Starts, Another: true}, "somebody else started the daemon meanwhile, so "+didNothing
		}
		c.s.Run = func(_ string, args ...string) error {
			if !slices.Contains(args, "daemon-reload") {
				t.Errorf("it went on with %q", args)
			}
			c.f.loaded = true
			c.start()
			return errors.New("the reload failed")
		}
		if err := c.ensure(); err != nil {
			t.Fatal(err)
		}
		c.wantDid(want, words)
	}
}

// blocked makes a folder in which nothing can be made or removed.
func blocked(t *testing.T, dir string) {
	t.Helper()
	if err := os.Chmod(dir, 0o555); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o755) })
}

// A temporary file that stays is named, once, whatever comes after it: another try, a good
// end or an error. It is no reason to stop.
func TestEnsureNamesATemporaryFileThatStays(t *testing.T) {
	if os.Getuid() == 0 {
		t.Skip("root removes every file")
	}
	for name, k := range map[string]struct {
		link func(c *ensureCase, from, to string) error
		made bool
		ends string // "": it is good
	}{
		"after the file was made": {func(c *ensureCase, from, to string) error { return os.Link(from, to) }, true, ""},
		"before another try": {func(c *ensureCase, from, to string) error {
			text, _ := c.s.UnitText()
			writeUnit(c.t, c.s, text)
			return os.Link(from, to)
		}, false, ""},
		"with an error":   {func(*ensureCase, string, string) error { return errors.New("no link") }, false, "no link"},
		"another's file":  {func(c *ensureCase, from, to string) error { writeUnit(c.t, c.s, "my own"); return os.Link(from, to) }, false, "was left alone"},
		"and it is stuck": {func(c *ensureCase, from, to string) error { return os.Link(from, to) }, true, "manager refused"},
	} {
		t.Run(name, func(t *testing.T) {
			onBoth(t, func(t *testing.T, c *ensureCase) {
				old := link
				t.Cleanup(func() { link = old })
				link = func(from, to string) error {
					err := k.link(c, from, to)
					blocked(t, filepath.Dir(to))
					return err
				}
				if k.ends == "manager refused" {
					c.s.Run = func(string, ...string) error { return errors.New(k.ends) }
				}
				err := c.ensure()
				if (err == nil) != (k.ends == "") || err != nil && !strings.Contains(err.Error(), k.ends) {
					t.Errorf("got %v", err)
				}
				left := c.staged()
				if len(left) != 1 || c.did.Made != k.made || len(c.did.Leftovers) != 1 || !errors.Is(c.did.Leftovers[0], os.ErrPermission) {
					t.Fatalf("%v stays, and the outcome is %+v", left, c.did)
				}
				if strings.Count(c.said, left[0]) != 1 || !strings.Contains(c.said, "a temporary file was not removed") {
					t.Errorf("it says %q", c.said)
				}
				if err != nil && strings.Contains(err.Error(), left[0]) {
					t.Errorf("the error says it too: %v", err)
				}
			})
		})
	}
}

// Each try can leave one.
func TestEnsureNamesTheTemporaryFilesOfEveryTry(t *testing.T) {
	if os.Getuid() == 0 {
		t.Skip("root removes every file")
	}
	onBoth(t, func(t *testing.T, c *ensureCase) {
		old, dir, tries := link, filepath.Dir(c.s.UnitPath()), 0
		t.Cleanup(func() { link = old })
		link = func(from, to string) error {
			if tries++; tries == 1 {
				text, _ := c.s.UnitText()
				writeUnit(t, c.s, text)
			}
			err := os.Link(from, to)
			blocked(t, dir)
			return err
		}
		query := c.f.query
		c.s.Query = func(name string, args ...string) (string, error) {
			if tries == 1 && c.s.Installed() { // The file goes away again before the next try.
				if err := errors.Join(os.Chmod(dir, 0o755), os.Remove(c.s.UnitPath())); err != nil {
					t.Fatal(err)
				}
			}
			return query(name, args...)
		}
		if err := c.ensure(); err != nil {
			t.Fatal(err)
		}
		left := c.staged()
		if tries != 2 || len(left) != 2 || len(c.did.Leftovers) != 2 || !strings.Contains(c.said, left[0]) || !strings.Contains(c.said, left[1]) {
			t.Errorf("after %d tries %v stays, and it says %q", tries, left, c.said)
		}
		c.wantAnnounced(Installs)
	})
}

// A temporary file that somebody else removed is no failure.
func TestEnsureIsSilentAboutATemporaryFileThatIsGone(t *testing.T) {
	onBoth(t, func(t *testing.T, c *ensureCase) {
		old := link
		t.Cleanup(func() { link = old })
		link = func(from, to string) error { return os.Rename(from, to) }
		if err := c.ensure(); err != nil {
			t.Fatal(err)
		}
		c.wantDid(EnsureOutcome{Announced: Installs, Made: true, Enabled: FactYes, Started: FactYes}, "")
	})
}

// The write of the temporary file can fail, and then its removal too.
func TestEnsureNamesAnUnfinishedFileThatStays(t *testing.T) {
	if os.Getuid() == 0 {
		t.Skip("root removes every file")
	}
	onBoth(t, func(t *testing.T, c *ensureCase) {
		old := fsync
		t.Cleanup(func() { fsync = old })
		fsync = func(f *os.File) error {
			blocked(t, filepath.Dir(f.Name()))
			return errors.New("the disk is full")
		}
		err := c.ensure()
		if err == nil || err.Error() != "the disk is full" {
			t.Errorf("got %v", err)
		}
		left := c.staged()
		if len(left) != 1 || len(c.did.Leftovers) != 1 || strings.Count(c.said, left[0]) != 1 || !strings.HasPrefix(c.said, didNothing+"\n") {
			t.Errorf("%v stays, and it says %q", left, c.said)
		}
		c.wantAnnounced()
		c.onlyLooked()
	})
}

// Every other write says both in one error, which is still the one that made it fail.
func TestAFailedWriteNamesTheFileThatStays(t *testing.T) {
	if os.Getuid() == 0 {
		t.Skip("root removes every file")
	}
	old := fsync
	t.Cleanup(func() { fsync = old })
	full, dir := errors.New("the disk is full"), t.TempDir()
	fsync = func(*os.File) error { return full }
	if err := writeDurable(filepath.Join(dir, "a"), nil, 0o600); err == nil || err.Error() != full.Error() {
		t.Errorf("nothing stays: %v", err)
	}
	fsync = func(*os.File) error { blocked(t, dir); return full }
	err := writeDurable(filepath.Join(dir, "a"), nil, 0o600)
	left, _ := filepath.Glob(filepath.Join(dir, ".daemon.*"))
	if len(left) != 1 || !errors.Is(err, full) || !strings.Contains(err.Error(), left[0]) {
		t.Errorf("%v stays: %v", left, err)
	}
}
