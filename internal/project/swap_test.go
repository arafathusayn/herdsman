package project

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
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

// saves notes the contents that an editor saved and did not itself replace.
// Each of them has to be in a file whatever happens.
type saves map[string]bool

func (s saves) add(t *testing.T, path, text string) {
	t.Helper()
	if old, err := readContent(path); err == nil {
		delete(s, old.text)
	}
	s[text] = true
	saveByRename(t, path, text)
}

// check reads the folder after err was reported: with none, a save has to be at
// the path and nothing aside; otherwise the error names the files.
func (s saves) check(t *testing.T, c configStep, err error) {
	t.Helper()
	found := map[string]bool{}
	left, rerr := filepath.Glob(filepath.Join(filepath.Dir(c.Path), "*"))
	hidden, herr := filepath.Glob(filepath.Join(filepath.Dir(c.Path), ".*"))
	if rerr != nil || herr != nil {
		t.Fatal(rerr, herr)
	}
	for _, path := range append(left, hidden...) {
		got, err := readContent(path)
		if err != nil {
			t.Fatal(err)
		}
		found[got.text] = true
	}
	for text := range s {
		if !found[text] {
			t.Errorf("the save %q is lost; %v is left, err = %v", text, found, err)
		}
	}
	live, lerr := readContent(c.Path)
	aside, aerr := readContent(c.aside())
	if lerr != nil || aerr != nil {
		t.Fatal(lerr, aerr)
	}
	switch {
	case !aside.exists && len(s) > 0 && !s[live.text]:
		t.Errorf("the path holds %q, want a save", live.text)
	case aside.exists && !c.own(aside) && (err == nil || !strings.Contains(err.Error(), c.Path+": "+asideNote+" "+c.aside())):
		t.Errorf("a save is aside and the error is %v", err)
	}
}

func TestTakingBackKeepsBothOfTwoSaves(t *testing.T) {
	for name, swap := range swaps {
		if name == "restored" {
			continue // the first save takes the free path
		}
		for count := 2; count <= 3; count++ {
			t.Run(name, func(t *testing.T) {
				c, made := stepAt(t, swap.step, swap.start), saves{}
				atRename(t, func(n int, done bool) {
					if n <= count && !done {
						made.add(t, c.Path, strings.Repeat("newer", n))
					}
				})
				err := c.takeBack()
				made.check(t, c, err)
				if !errors.Is(err, errTwoSaves) || len(made) < 2 {
					t.Errorf("saves %v, err = %v", made, err)
				}
				if count == 2 {
					if got, _ := readContent(c.Path); got.text != "newernewer" {
						t.Errorf("the path holds %q, want the later save", got.text)
					}
				}
				// The step stays with a person until one of the files is gone.
				if v, _, err := c.probe(); v != ops.Unknown || !errors.Is(err, errTwoSaves) {
					t.Errorf("verdict %v %v", v, err)
				}
				made.check(t, c, err)
				if err := os.Remove(c.aside()); err != nil {
					t.Fatal(err)
				}
				if v, _, err := c.probe(); v != ops.Different || err != nil {
					t.Errorf("after one is gone: verdict %v %v", v, err)
				}
			})
		}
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

// crashAtRename takes the step back, saves before each of the first renames,
// and ends the process at a point: before or after each rename in turn.
func crashAtRename(t *testing.T, c configStep, count, at int) (made saves) {
	t.Helper()
	made = saves{} // a named result, to survive the panic
	exchange, rename := exchangeNames, renameNew
	defer func() {
		exchangeNames, renameNew = exchange, rename
		if r := recover(); r != nil && r != (crashed{}) {
			panic(r)
		}
	}()
	atRename(t, func(n int, done bool) {
		if n <= count && !done {
			made.add(t, c.Path, strings.Repeat("newer", n))
		}
		if (n-1)*2+map[bool]int{true: 1}[done] == at {
			panic(crashed{})
		}
	})
	_ = c.takeBack()
	return made
}

// The path keeps a file at whatever point the process ends, except where the
// step removes it, and the next look at the step loses no save either.
func TestACrashDuringASwapLosesNoSave(t *testing.T) {
	for name, swap := range swaps {
		for count := range 4 {
			for at := range 8 {
				t.Run(fmt.Sprintf("%s, %d saves, crash %d", name, count, at), func(t *testing.T) {
					c := stepAt(t, swap.step, swap.start)
					made := crashAtRename(t, c, count, at)
					if count > 0 && len(made) == 0 {
						t.Fatal("no save was made")
					}
					if name == "replaced" {
						if _, err := os.Stat(c.Path); err != nil {
							t.Errorf("the path has no file: %v", err)
						}
					}
					v, _, err := c.probe()
					made.check(t, c, err)
					switch {
					case err != nil && !errors.Is(err, errTwoSaves):
						t.Error(err)
					case err == nil && len(made) > 0 && v != ops.Different:
						t.Errorf("verdict %v", v)
					case len(made) == 0 && v != ops.Matches && v != ops.Absent:
						t.Errorf("verdict %v %v", v, err)
					}
				})
			}
		}
	}
}

// Every rename can fail, when a change is taken back and when a restart settles
// what a crash left.
func TestAFailedRenameLosesNoSave(t *testing.T) {
	failures := []error{
		syscall.EIO, syscall.ENOENT, syscall.EEXIST, syscall.EACCES, syscall.ENOTSUP,
		fmt.Errorf("%w: %w", errors.ErrUnsupported, syscall.EINVAL), // as package sys reports it
	}
	failing := func(t *testing.T, at int, failure error, before func(n int)) {
		t.Helper()
		exchange, rename := exchangeNames, renameNew
		t.Cleanup(func() { exchangeNames, renameNew = exchange, rename })
		n := 0
		around := func(call func(a, b string) error) func(a, b string) error {
			return func(a, b string) error {
				n++
				before(n)
				if n == at {
					return &os.LinkError{Op: "rename", Old: a, New: b, Err: failure}
				}
				return call(a, b)
			}
		}
		exchangeNames, renameNew = around(exchange), around(rename)
	}
	for name, swap := range swaps {
		for _, failure := range failures {
			for at := 1; at <= 4; at++ {
				for count := range 4 {
					t.Run(fmt.Sprintf("%s, %v at rename %d, %d saves", name, failure, at, count), func(t *testing.T) {
						if at == 1 && count > 0 && errors.Is(failure, errors.ErrUnsupported) {
							t.Skip("the plain calls cannot see a save made after the comparison")
						}
						c, made := stepAt(t, swap.step, swap.start), saves{}
						failing(t, at, failure, func(n int) {
							if n <= count {
								made.add(t, c.Path, strings.Repeat("newer", n))
							}
						})
						made.check(t, c, c.takeBack())
					})
					// A crash left a save aside; more saves come while it is settled.
					t.Run(fmt.Sprintf("%s, restart, %v at rename %d, %d saves", name, failure, at, count), func(t *testing.T) {
						c := stepAt(t, swap.step, swap.start)
						made := crashAtRename(t, c, 1, 1)
						if !made["newer"] {
							t.Fatal("no save was made")
						}
						failing(t, at, failure, func(n int) {
							if n <= count {
								made.add(t, c.Path, strings.Repeat("later", n))
							}
						})
						made.check(t, c, c.settle())
					})
				}
			}
		}
	}
}

// Times on the files do not tell which save is the later one.
func TestSettleKeepsBothOfTwoSaves(t *testing.T) {
	stamp := time.Unix(1700000000, 0)
	for name, age := range map[string]time.Duration{"older": -time.Second, "as old": 0, "newer": time.Second} {
		t.Run(name, func(t *testing.T) {
			c, made := stepAt(t, swaps["replaced"].step, content{}), saves{"live": true, "aside": true}
			saveInPlace(t, c.Path, "live")
			saveInPlace(t, c.aside(), "aside")
			if err := errors.Join(os.Chtimes(c.Path, stamp.Add(age), stamp.Add(age)), os.Chtimes(c.aside(), stamp, stamp)); err != nil {
				t.Fatal(err)
			}
			err := c.settle()
			made.check(t, c, err)
			if !errors.Is(err, errTwoSaves) {
				t.Errorf("err = %v", err)
			}
			if err := c.write(); !errors.Is(err, errTwoSaves) {
				t.Errorf("a change went over the kept save: %v", err)
			}
			made.check(t, c, err)
			// The same text twice is one save.
			saveInPlace(t, c.Path, "aside")
			if err := c.settle(); err != nil {
				t.Error(err)
			}
			wantOnly(t, c.Path, "aside")
		})
	}
}

func TestSettleKeepsWhatItCannotRead(t *testing.T) {
	c := stepAt(t, swaps["replaced"].step, swaps["replaced"].start)
	if err := os.Mkdir(c.aside(), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := c.settle(); err == nil || !strings.Contains(err.Error(), c.aside()) {
		t.Errorf("err = %v", err)
	}
	if _, err := os.Stat(c.aside()); err != nil {
		t.Error(err)
	}
}

// SaveTwiceAtRename saves the file before the first two renames that follow.
func SaveTwiceAtRename(t *testing.T, path, first, second string) {
	t.Helper()
	atRename(t, func(n int, done bool) {
		if n <= 2 && !done {
			saveByRename(t, path, []string{first, second}[n-1])
		}
	})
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
