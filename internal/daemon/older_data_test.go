package daemon

import (
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/arafathusayn/herdsman/internal/daemon/store"
	"github.com/arafathusayn/herdsman/internal/statedir"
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
				says(t, err.Error(), "the daemon is not running (socket "+SocketPath(c.ph)+")", k.says, "not", "start the daemon")
				if name == "newer" {
					says(t, err.Error(), "install", "not", "export", "herdsman daemon")
					return
				}
				before, command, found := strings.Cut(err.Error(), "To start it with the service file that is there: ")
				if !found || command != "herdsman daemon start" || strings.Count(before, "make an export") != 1 || k.says == unsure && !strings.Contains(before, exportFirst) {
					t.Errorf("got %v", err)
				}
			})
		})
	}
}

// The command is the one for the folder that is meant. A command that only looks needs no export.
func TestTheWayToStartOlderDataIsForItsFolder(t *testing.T) {
	const export = "is from an earlier herdsman, and starting this version would convert it for good. For a way back, first start that one again and make an export with it"
	for name, k := range map[string]struct {
		before func(*ensureCase)
		env    string
		ends   string
		export bool
	}{
		"no service":     {func(*ensureCase) {}, "", "To install and start it: herdsman daemon --private-home FOLDER install", true},
		"a state folder": {(*ensureCase).stopped, statedir.Env, "To start it there: HERDSMAN_STATE_DIR=FOLDER herdsman daemon run", true},
		"the service of another folder": {func(c *ensureCase) { c.stopped(); c.elsewhere() }, statedir.PrivateHomeEnv,
			"is for the private home " + "FIRST. Look at that daemon with: herdsman daemon --private-home FIRST status", false},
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
		if err := c.s.Start(); err == nil || !strings.Contains(err.Error(), "so nothing was changed. The data in "+first+" is from an earlier herdsman") || !strings.Contains(err.Error(), "make an export with it"+start) {
			t.Errorf("older data: %v", err)
		}
		c.s.Binary = "/opt/another/herdsman"
		if err := c.s.Start(); err == nil || !strings.Contains(err.Error(), "so nothing was changed. For that service: "+c.s.commandFor(first, "status")) {
			t.Errorf("another program: %v", err)
		}
	})
}
