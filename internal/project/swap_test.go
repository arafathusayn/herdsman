package project

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/arafathusayn/herdsman/internal/ops"
)

// SaveDuringSync runs save while the next temporary file is synced.
func SaveDuringSync(t *testing.T, save func()) {
	t.Helper()
	real := createTemp
	t.Cleanup(func() { createTemp = real })
	createTemp = func(dir, pattern string) (tempFile, error) {
		f, err := real(dir, pattern)
		if err != nil {
			return nil, err
		}
		return savingTemp{f, save}, nil
	}
}

type savingTemp struct {
	tempFile
	save func()
}

func (s savingTemp) Sync() error {
	s.save()
	return s.tempFile.Sync()
}

// atRename runs hook before and after the nth rename that a swap makes.
func atRename(t *testing.T, hook func(n int, done bool)) {
	t.Helper()
	exchange, rename := exchangeNames, renameNew
	t.Cleanup(func() { exchangeNames, renameNew = exchange, rename })
	n := 0
	around := func(call func(a, b string) error) func(a, b string) error {
		return func(a, b string) error {
			n++
			this := n
			hook(this, false)
			err := call(a, b)
			hook(this, true)
			return err
		}
	}
	exchangeNames, renameNew = around(exchange), around(rename)
}

// The three ways a config changes. ours is what the step leaves, and start is
// what it takes off the path.
var swaps = map[string]struct {
	step  configStep
	start content
}{
	"replaced": {configStep{Before: "before", Existed: true, After: "after"}, content{text: "after", exists: true}},
	"restored": {configStep{Before: "before", Existed: true, Remove: true}, content{}},
	"removed":  {configStep{After: "after"}, content{text: "after", exists: true}},
}

func stepAt(t *testing.T, step configStep, start content) configStep {
	t.Helper()
	step.Path, step.Mode = filepath.Join(t.TempDir(), "c.toml"), 0o600
	if start.exists {
		saveInPlace(t, step.Path, start.text)
	}
	return step
}

func saveInPlace(t *testing.T, path, text string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
}

func saveByRename(t *testing.T, path, text string) {
	t.Helper()
	saveInPlace(t, path+".saved", text)
	if err := os.Rename(path+".saved", path); err != nil {
		t.Fatal(err)
	}
}

func wantOnly(t *testing.T, path, text string) {
	t.Helper()
	if got, err := os.ReadFile(path); err != nil || string(got) != text {
		t.Errorf("the path holds %q %v, want %q", got, err, text)
	}
	if left, err := os.ReadDir(filepath.Dir(path)); err != nil || len(left) != 1 {
		t.Errorf("files stayed: %v %v", left, err)
	}
}

func TestTakingBackKeepsASaveMadeMeanwhile(t *testing.T) {
	for name, swap := range swaps {
		for style, save := range map[string]func(*testing.T, string, string){"in place": saveInPlace, "by rename": saveByRename} {
			for _, moment := range []string{"while the content is staged", "at the rename"} {
				if name == "removed" && moment != "at the rename" {
					continue // nothing is staged
				}
				t.Run(name+", saved "+style+" "+moment, func(t *testing.T) {
					c := stepAt(t, swap.step, swap.start)
					saved := false
					once := func() {
						if !saved {
							saved = true
							save(t, c.Path, "newer")
						}
					}
					if moment == "at the rename" {
						atRename(t, func(int, bool) { once() })
					} else {
						SaveDuringSync(t, once)
					}
					err := c.takeBack()
					if !saved || !errors.Is(err, errNewer) || !strings.Contains(err.Error(), c.Path+" "+keptNote) {
						t.Errorf("saved %v, err = %v", saved, err)
					}
					wantOnly(t, c.Path, "newer")
				})
			}
		}
	}
}

func TestAnEditKeepsASaveMadeMeanwhile(t *testing.T) {
	for name, c := range map[string]configStep{
		"replaced": {Before: "before", Existed: true, After: "after"},
		"created":  {After: "after"},
		"removed":  {Before: "before", Existed: true, Remove: true},
	} {
		t.Run(name, func(t *testing.T) {
			c := stepAt(t, c, c.before())
			atRename(t, func(n int, done bool) {
				if n == 1 && !done {
					saveByRename(t, c.Path, "newer")
				}
			})
			if err := c.write(); !errors.Is(err, errNewer) || !strings.Contains(err.Error(), c.Path) {
				t.Errorf("err = %v", err)
			}
			wantOnly(t, c.Path, "newer")
		})
	}
}

// A save while the first one goes back is the newest.
func TestTakingBackKeepsTheLastOfSeveralSaves(t *testing.T) {
	for name, swap := range swaps {
		t.Run(name, func(t *testing.T) {
			c := stepAt(t, swap.step, swap.start)
			last := ""
			atRename(t, func(n int, done bool) {
				if n < 4 && !done {
					last = strings.Repeat("newer", n)
					saveByRename(t, c.Path, last)
				}
			})
			if err := c.takeBack(); !errors.Is(err, errNewer) {
				t.Errorf("err = %v", err)
			}
			wantOnly(t, c.Path, last)
		})
	}
}

func TestTakingBackPutsAFolderInTheWayBack(t *testing.T) {
	swap := swaps["replaced"]
	c := stepAt(t, swap.step, swap.start)
	atRename(t, func(n int, done bool) {
		if n == 1 && !done {
			if err := errors.Join(os.Remove(c.Path), os.Mkdir(c.Path, 0o700)); err != nil {
				t.Fatal(err)
			}
		}
	})
	if err := c.takeBack(); err == nil {
		t.Error("a folder was taken for a config")
	}
	if info, err := os.Stat(c.Path); err != nil || !info.IsDir() {
		t.Errorf("the folder is gone: %v", err)
	}
}

func TestAFileDeletedMeanwhileStaysDeleted(t *testing.T) {
	for _, name := range []string{"replaced", "removed"} {
		swap := swaps[name]
		c := stepAt(t, swap.step, swap.start)
		atRename(t, func(n int, done bool) {
			if n == 1 && !done {
				if err := os.Remove(c.Path); err != nil {
					t.Fatal(err)
				}
			}
		})
		if err := c.takeBack(); (err != nil) != (name == "replaced") {
			t.Errorf("%s: %v", name, err)
		}
		if left, err := os.ReadDir(filepath.Dir(c.Path)); err != nil || len(left) != 0 {
			t.Errorf("%s: files stayed: %v %v", name, left, err)
		}
	}
}

type crashed struct{}

// The process may end at any rename, with or without a save just before one.
// The path keeps a file throughout, except where the step removes it, and the
// next look at the step puts a save back that was off its path.
func TestACrashDuringASwapLosesNoSave(t *testing.T) {
	for name, swap := range swaps {
		for _, saves := range []int{0, 1, 2} {
			for at := range 6 {
				t.Run(name, func(t *testing.T) {
					c := stepAt(t, swap.step, swap.start)
					last := ""
					exchange, rename := exchangeNames, renameNew
					func() {
						defer func() {
							if r := recover(); r != nil && r != (crashed{}) {
								panic(r)
							}
						}()
						atRename(t, func(n int, done bool) {
							if n <= saves && !done {
								last = strings.Repeat("newer", n)
								saveByRename(t, c.Path, last)
								when := time.Now().Add(time.Duration(n) * time.Second)
								if err := os.Chtimes(c.Path, when, when); err != nil {
									t.Fatal(err)
								}
							}
							if (n-1)*2+map[bool]int{true: 1}[done] == at {
								panic(crashed{})
							}
						})
						_ = c.takeBack()
					}()
					exchangeNames, renameNew = exchange, rename
					if name == "replaced" {
						if _, err := os.Stat(c.Path); err != nil {
							t.Errorf("saves %d, crash %d: the path has no file: %v", saves, at, err)
						}
					}
					v, _, err := c.probe()
					if err != nil {
						t.Fatal(err)
					}
					if last != "" {
						if v != ops.Different {
							t.Errorf("saves %d, crash %d: verdict %v", saves, at, v)
						}
						wantOnly(t, c.Path, last)
						return
					}
					if v != ops.Matches && v != ops.Absent {
						t.Errorf("crash %d: verdict %v", at, v)
					}
					left, err := filepath.Glob(filepath.Join(filepath.Dir(c.Path), ".herdsman-config-*"))
					if err != nil || len(left) != 0 {
						t.Errorf("crash %d: files stayed: %v %v", at, left, err)
					}
				})
			}
		}
	}
}

func TestSettleKeepsTheLaterOfTwoSaves(t *testing.T) {
	for _, later := range []string{"aside", "live"} {
		c := stepAt(t, configStep{Before: "before", Existed: true, After: "after"}, content{text: "live", exists: true})
		saveInPlace(t, c.aside(), "aside")
		old := time.Now().Add(-time.Hour)
		path := c.Path
		if later == "live" {
			path = c.aside()
		}
		if err := os.Chtimes(path, old, old); err != nil {
			t.Fatal(err)
		}
		if err := c.settle(); err != nil {
			t.Fatal(err)
		}
		wantOnly(t, c.Path, later)
	}
}

// Without the two calls the plain ones do, after the same comparison.
func TestTakingBackWithoutExchange(t *testing.T) {
	exchange, rename := exchangeNames, renameNew
	t.Cleanup(func() { exchangeNames, renameNew = exchange, rename })
	unsupported := func(string, string) error { return errors.ErrUnsupported }
	exchangeNames, renameNew = unsupported, unsupported
	for name, swap := range swaps {
		c := stepAt(t, swap.step, swap.start)
		if err := c.takeBack(); err != nil {
			t.Errorf("%s: %v", name, err)
		}
		if c.Existed {
			wantOnly(t, c.Path, "before")
		} else if left, err := os.ReadDir(filepath.Dir(c.Path)); err != nil || len(left) != 0 {
			t.Errorf("%s: files stayed: %v %v", name, left, err)
		}
	}
	c := stepAt(t, swaps["replaced"].step, swaps["replaced"].start)
	SaveDuringSync(t, func() { saveByRename(t, c.Path, "newer") })
	if err := c.takeBack(); !errors.Is(err, errNewer) {
		t.Errorf("err = %v", err)
	}
	wantOnly(t, c.Path, "newer")
}
