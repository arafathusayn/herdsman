package sqlite

import (
	"bufio"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/arafathusayn/herdsman/internal/cloud/receipt"
	"github.com/arafathusayn/herdsman/internal/sqlitefile"
)

// child runs one of the cases of TestChild in a process of its own.
func child(t *testing.T, what, path string) *exec.Cmd {
	t.Helper()
	c := exec.Command(os.Args[0], "-test.run=^TestChild$", "-test.v")
	c.Env = append(os.Environ(), "HERDSMAN_CHILD="+what, "HERDSMAN_CHILD_FOLDER="+path)
	return c
}

func stopHard() { _ = syscall.Kill(os.Getpid(), syscall.SIGKILL); select {} }

func TestChild(t *testing.T) {
	what, path := os.Getenv("HERDSMAN_CHILD"), os.Getenv("HERDSMAN_CHILD_FOLDER")
	o := options(t)
	switch what {
	case "":
		t.Skip("only other tests run it")
	case "write":
		s := openAt(t, path, o)
		for n := 0; ; n++ {
			action, ids := "link.add", []string{"link", fmt.Sprint("k", n), "kind", "includes", "from", "orchard", "to", "api"}
			if n%2 == 1 {
				action, ids = "link.end", ids[2:]
			}
			fmt.Println("number", do(t, s, action, int64(3+n), ids...).Number)
		}
	}
	o.schema.After = func(_ sqlitefile.Conn, file string, _ bool) error {
		if strings.HasSuffix(file, "_team.sql") {
			stopHard()
		}
		return nil
	}
	_, err := Init(t.Context(), path, o, FromArchive, at(1))
	t.Fatal("it was not stopped", err)
}

func killed(err error) bool {
	var exit *exec.ExitError
	if !errors.As(err, &exit) {
		return false
	}
	status, ok := exit.Sys().(syscall.WaitStatus)
	return ok && status.Signal() == syscall.SIGKILL
}

func TestAKilledInitCanBeRepeated(t *testing.T) {
	path := t.TempDir()
	if out, err := child(t, "init", path).CombinedOutput(); !killed(err) {
		t.Fatalf("%v\n%s", err, out)
	}
	names := func() (all []string) {
		for _, dir := range []string{path, filepath.Join(path, "db")} {
			entries, _ := os.ReadDir(dir)
			for _, e := range entries {
				all = append(all, e.Name())
			}
		}
		return all
	}
	left := names()
	if !slices.Contains(left, "cloud.db") || !slices.Contains(left, "unfinished") {
		t.Fatalf("only %v are left, so this shows nothing", left)
	}
	if _, err := Open(t.Context(), path, options(t)); !errors.Is(err, ErrNoInstallation) {
		t.Errorf("half an installation opens: %v", err)
	}
	// A name that looks like ours can be the only copy that somebody has.
	for _, name := range []string{"cloud.db.saved", "cloud.db.v1.bak", "cloud.db-wal.old", "notes.txt"} {
		mine := filepath.Join(path, "db", name)
		must(t, os.WriteFile(mine, []byte("mine"), 0o600))
		before := names()
		if _, err := Init(t.Context(), path, options(t), FromArchive, at(1)); !errors.Is(err, ErrNotEmpty) {
			t.Errorf("beside %s: %v", name, err)
		}
		if after := names(); !slices.Equal(after, before) {
			t.Errorf("beside %s: %v, and before %v", name, after, before)
		}
		must(t, os.Remove(mine))
	}
	_, err := Init(t.Context(), path, options(t), FromArchive, at(1))
	must(t, err)
	members(t, openAt(t, path, options(t)))
	if slices.Contains(names(), "unfinished") {
		t.Error("the note stays")
	}
}

// The process ends right behind the marker: the installation is whole, and its note is old.
func TestAnOldNoteRemovesNoInstallation(t *testing.T) {
	s := team(t)
	path := string(s.folder)
	must(t, s.Close())
	must(t, os.WriteFile(folder(path).note(), nil, 0o600))
	if _, err := Init(t.Context(), path, options(t), FromArchive, at(3)); !errors.Is(err, ErrNotEmpty) {
		t.Errorf("Init: %v", err)
	}
	s = openAt(t, path, options(t))
	if got := who(t, s, time.Time{}); got != "ada1 bob1" {
		t.Errorf("in the project: %s", got)
	}
	if _, err := os.Lstat(folder(path).note()); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the note stays: %v", err)
	}
}

func TestAKilledProcessLosesNoChange(t *testing.T) {
	for _, after := range []int{1, 8, 25} {
		s := team(t)
		path := string(s.folder)
		must(t, s.Close())
		c := child(t, "write", path)
		out, err := c.StdoutPipe()
		must(t, err)
		must(t, c.Start())
		last, seen := int64(0), 0
		for lines := bufio.NewScanner(out); lines.Scan(); {
			if n, ok := strings.CutPrefix(lines.Text(), "number "); ok {
				last, err = strconv.ParseInt(n, 10, 64)
				must(t, err)
				if seen++; seen == after {
					must(t, c.Process.Kill())
				}
			}
		}
		if err := c.Wait(); !killed(err) || seen < after {
			t.Fatalf("%d changes, %v", seen, err)
		}
		s = openAt(t, path, options(t))
		rs, err := s.Ledger().Waiting(t.Context())
		must(t, err)
		if _, err := receipt.Check(receiptKey, s.installation, receipt.Head{}, rs); err != nil || int64(len(rs)) < last {
			t.Errorf("%d receipts, and %d were answered (%v)", len(rs), last, err)
		}
		// The rows fit the last receipt: links and audit entries of all, and no more.
		var links, notes int64
		must(t, s.w.Query("SELECT (SELECT count(*) FROM link), (SELECT count(*) FROM audit)", nil, func(r sqlitefile.Row) error {
			links, notes = r.Int64(0), r.Int64(1)
			return nil
		}))
		if n := int64(len(rs)); notes != n-1 || links != 2+(n-3+1)/2 {
			t.Errorf("%d receipts, %d links, %d audit entries", n, links, notes)
		}
	}
}
