package project_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/arafathusayn/herdsman/internal/daemon/store"
	"github.com/arafathusayn/herdsman/internal/ops"
	"github.com/arafathusayn/herdsman/internal/project"
)

const branchEdit = "\n[branch]\nname = \"my-work\"\n"

// sharedConn lets two goroutines use one connection, as the daemon's does.
type sharedConn struct {
	store.Conn
	mu *sync.Mutex
}

func (c sharedConn) Exec(q string, args ...any) (int64, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.Conn.Exec(q, args...)
}

func (c sharedConn) Query(q string, args []any, fn func(store.Row) error) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.Conn.Query(q, args, fn)
}

func (c sharedConn) Tx(fn func(store.Conn) error) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.Conn.Tx(fn)
}

// renameWhileRecovering renames a project to "grove" while a recovery pass, as
// a daemon that has just started runs it, drives the operation. during runs
// once the folder's config is edited and before the records are written, and
// after runs when the pass is over.
func renameWhileRecovering(t *testing.T, db store.Conn, id string, during func(), after func(*ops.Engine)) error {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	entered, done := make(chan struct{}), make(chan error, 1)
	var eng *ops.Engine
	var over atomic.Bool
	eng = engine(db, func(point string) {
		if over.Load() {
			return
		}
		switch point {
		case "submit":
			go func() {
				err := eng.Recover(ctx)
				over.Store(true)
				if after != nil {
					after(eng)
				}
				done <- err
			}()
			select {
			case <-entered:
			case <-ctx.Done():
				t.Error("the recovery pass did not take the operation up")
			}
		case "step:1:intended":
			close(entered)
			// The submitter meets the busy operation before it ends.
			time.Sleep(50 * time.Millisecond)
			if during != nil {
				during()
			}
		}
	})
	_, err := project.New(db, eng).UpdateProject(id, project.ProjectPatch{Name: ptr("grove")})
	if rerr := <-done; rerr != nil {
		t.Fatal(rerr)
	}
	return err
}

func boundProject(t *testing.T) (s *project.Store, db store.Conn, p *project.Project, dir string) {
	t.Helper()
	_, conn := openStore(t)
	db = sharedConn{Conn: conn, mu: &sync.Mutex{}}
	s = project.New(db, engine(db, nil))
	p, dir = mustProject(t, s, "orchard"), folder(t)
	if _, err := s.Bind(p.ID, dir); err != nil {
		t.Fatal(err)
	}
	return s, db, p, dir
}

// takeName makes the records step of a rename to "grove" fail.
func takeName(t *testing.T, s *project.Store) {
	t.Helper()
	if _, err := s.CreateProject(project.ProjectInput{Name: "grove"}); err != nil {
		t.Error(err)
	}
}

func wantName(t *testing.T, s *project.Store, id, want string) {
	t.Helper()
	if got, err := s.GetProject(id); err != nil || got.Name != want {
		t.Errorf("%+v %v, want the name %s", got, err, want)
	}
}

func TestAChangeWaitsForTheRecoveryPassThatDrivesIt(t *testing.T) {
	s, db, p, dir := boundProject(t)
	if err := renameWhileRecovering(t, db, p.ID, nil, nil); err != nil {
		t.Fatal(err)
	}
	wantName(t, s, p.ID, "grove")
	if got := readConfig(t, dir); !strings.Contains(got, `name = "grove"`) {
		t.Errorf("config:\n%s", got)
	}
}

func TestAFailedChangeIsTakenBackWhoeverDrivesIt(t *testing.T) {
	s, db, p, dir := boundProject(t)
	before := readConfig(t, dir)
	err := renameWhileRecovering(t, db, p.ID, func() { takeName(t, s) }, nil)
	if err == nil || errors.Is(err, ops.ErrBusy) {
		t.Errorf("err = %v", err)
	}
	wantName(t, s, p.ID, "orchard")
	if got := readConfig(t, dir); got != before {
		t.Errorf("config:\n%s", got)
	}
}

// What someone saved after the change wrote a file is newer than what the
// change read, so taking the change back leaves it and says so.
func TestAFailedChangeKeepsANewerEdit(t *testing.T) {
	for _, driver := range []string{"the submitter", "the recovery pass"} {
		t.Run(driver, func(t *testing.T) {
			s, db, p, dir := boundProject(t)
			var edited string
			meanwhile := func() {
				takeName(t, s)
				edited = readConfig(t, dir) + branchEdit
				writeConfig(t, dir, edited)
			}
			var err error
			if driver == "the submitter" {
				_, err = project.New(db, engine(db, func(point string) {
					if point == "step:1:intended" {
						meanwhile()
					}
				})).UpdateProject(p.ID, project.ProjectPatch{Name: ptr("grove")})
			} else {
				err = renameWhileRecovering(t, db, p.ID, meanwhile, nil)
			}
			if got := readConfig(t, dir); got != edited {
				t.Errorf("the edit was lost:\n%s", got)
			}
			wantName(t, s, p.ID, "orchard")
			// The files are free again for the next change.
			if _, err := s.UpdateProject(p.ID, project.ProjectPatch{Name: ptr("meadow")}); err != nil {
				t.Error(err)
			}
			wantErr(t, err, project.ErrConflict, filepath.Join(dir, configName))
		})
	}
}

func TestAFailedChangeDoesNotReverseALaterUnbind(t *testing.T) {
	s, db, p, dir := boundProject(t)
	err := renameWhileRecovering(t, db, p.ID, func() { takeName(t, s) }, func(eng *ops.Engine) {
		if _, err := project.New(db, eng).Unbind(dir); err != nil {
			t.Error(err)
		}
	})
	if err == nil || errors.Is(err, ops.ErrBusy) {
		t.Errorf("err = %v", err)
	}
	if b, found, err := project.FindBinding(dir); err != nil || found {
		t.Errorf("the folder is bound again: %+v %v", b, err)
	}
	if got, err := s.GetProject(p.ID); err != nil || len(got.Folders) != 0 {
		t.Errorf("%+v %v", got, err)
	}
}

func TestARestartKeepsANewerEditAndNamesTheFile(t *testing.T) {
	s, db, p, dir := boundProject(t)
	crashAt(t, db, "step:1:intended", func(s *project.Store) {
		s.UpdateProject(p.ID, project.ProjectPatch{Name: ptr("grove")})
	})
	takeName(t, s)
	edited := readConfig(t, dir) + branchEdit
	writeConfig(t, dir, edited)
	restart(t, db)
	if got := readConfig(t, dir); got != edited {
		t.Errorf("the edit was lost:\n%s", got)
	}
	wantName(t, s, p.ID, "orchard")
	list, err := engine(db, nil).List()
	if err != nil {
		t.Fatal(err)
	}
	if op := list[0]; op.State != ops.OpFailed || !strings.Contains(op.Reason, filepath.Join(dir, configName)) {
		t.Errorf("operation: %s %s", op.State, op.Reason)
	}
}

// A statement can fail anywhere. A change that ended as failed then left the
// folders and the records as they were; one that could not tell keeps its
// locks for a person.
func TestAFailedStatementNeverLeavesHalfAChange(t *testing.T) {
	for at := 1; ; at++ {
		if at > 400 {
			t.Fatal("the rename never ran out of statements")
		}
		s, db := openStore(t)
		p := mustProject(t, s, "orchard")
		first, second := twoBound(t, s, p)
		before := [2]string{readConfig(t, first), readConfig(t, second)}
		count := 0
		conn := flaky{Conn: db, at: at, count: &count}
		_, err := project.New(conn, ops.NewEngine(db, ops.Options{Effects: project.Effects(conn)})).UpdateProject(p.ID, project.ProjectPatch{Name: ptr("grove")})
		if count < at {
			if err != nil {
				t.Fatal(err)
			}
			return
		}
		list, lerr := engine(db, nil).List()
		if lerr != nil {
			t.Fatal(lerr)
		}
		if len(list) == 0 || list[0].State != ops.OpFailed {
			continue
		}
		if got := [2]string{readConfig(t, first), readConfig(t, second)}; got != before {
			t.Errorf("statement %d: the folders kept the change: %q", at, got)
		}
		wantName(t, s, p.ID, "orchard")
	}
}

// The recovery pass takes the change back while an editor saves the file.
func TestARestartKeepsAnEditSavedDuringTheRollback(t *testing.T) {
	s, db, p, dir := boundProject(t)
	crashAt(t, db, "step:1:intended", func(s *project.Store) {
		_, _ = s.UpdateProject(p.ID, project.ProjectPatch{Name: ptr("grove")})
	})
	takeName(t, s)
	edited := readConfig(t, dir) + branchEdit
	project.SaveDuringSync(t, func() { writeConfig(t, dir, edited) })
	restart(t, db)
	if got := readConfig(t, dir); got != edited {
		t.Errorf("the edit was lost:\n%s", got)
	}
	list, err := engine(db, nil).List()
	if err != nil {
		t.Fatal(err)
	}
	if last := list[0]; last.State != ops.OpFailed || !strings.Contains(last.Reason, filepath.Join(dir, configName)) {
		t.Errorf("operation: %s %s", last.State, last.Reason)
	}
}

// Two saves during the rollback leave a file each. The change stops, with its
// locks, until a person has put them together.
func TestTwoSavesDuringTheRollbackStopTheChange(t *testing.T) {
	for _, driver := range []string{"the submitter", "a restart"} {
		t.Run(driver, func(t *testing.T) {
			s, db, p, dir := boundProject(t)
			path := filepath.Join(dir, configName)
			rename := func(s *project.Store) error {
				_, err := s.UpdateProject(p.ID, project.ProjectPatch{Name: ptr("grove")})
				return err
			}
			first, second := "", ""
			save := func() {
				takeName(t, s)
				first = readConfig(t, dir) + branchEdit
				second = first + "# again\n"
				project.SaveTwiceAtRename(t, path, first, second)
			}
			if driver == "a restart" {
				crashAt(t, db, "step:1:intended", func(s *project.Store) { _ = rename(s) })
				save()
				restart(t, db)
			} else {
				err := rename(project.New(db, engine(db, func(point string) {
					if point == "step:1:intended" {
						save()
					}
				})))
				wantErr(t, err, project.ErrConflict, path)
			}
			asides, err := filepath.Glob(filepath.Join(dir, ".herdsman-config-*"))
			if err != nil || len(asides) != 1 {
				t.Fatalf("aside: %v %v", asides, err)
			}
			kept, err := os.ReadFile(asides[0])
			if err != nil || string(kept) != first || readConfig(t, dir) != second {
				t.Errorf("aside %q %v, the path %q", kept, err, readConfig(t, dir))
			}
			eng := engine(db, nil)
			stopped := func() *ops.Operation {
				t.Helper()
				list, err := eng.List()
				if err != nil {
					t.Fatal(err)
				}
				return list[0]
			}
			op := stopped()
			if op.State != ops.OpStopped || !strings.Contains(op.Reason, path) || !strings.Contains(op.Reason, asides[0]) {
				t.Errorf("operation: %s %s", op.State, op.Reason)
			}
			var locked *ops.LockedError
			if _, err := s.Unbind(dir); !errors.As(err, &locked) {
				t.Errorf("another change went ahead: %v", err)
			}
			if err := os.Remove(asides[0]); err != nil {
				t.Fatal(err)
			}
			if err := eng.Resolve(op.ID, 1, ops.ResolveRerun); err != nil {
				t.Fatal(err)
			}
			restart(t, db)
			if op := stopped(); op.State != ops.OpFailed || readConfig(t, dir) != second {
				t.Errorf("operation: %s %s, the path %q", op.State, op.Reason, readConfig(t, dir))
			}
			wantName(t, s, p.ID, "orchard")
		})
	}
}
