package message

import (
	"os"
	"sync"
	"testing"

	"github.com/arafathusayn/herdsman/internal/inbox"
)

func TestReleaseWhileSendStagedLeavesNoStagedFile(t *testing.T) {
	c := newCase(t, true)
	e := openEnv(t, c, map[string]string{"HERDR_PANE_ID": "sender-pane", "WATCH_REQUIRED": "0"})
	staged := make(chan struct{})
	proceed := make(chan struct{})
	var once sync.Once
	restore := inbox.SetFileOps(inbox.FileOps{Rename: func(oldpath, newpath string) error {
		if newpath == c.in("ids", ID, "envelope") {
			once.Do(func() {
				close(staged)
				<-proceed
			})
		}
		return os.Rename(oldpath, newpath)
	}})
	defer restore()
	done := make(chan int, 1)
	go func() {
		done <- e.Send([]string{A, O, c.base("body.txt"), "brief"})
	}()
	<-staged
	before := nfiles(c.ob("tmp"), ".send.*")
	e.Release()
	after := nfiles(c.ob("tmp"), ".send.*")
	close(proceed)
	code := <-done
	if before != 1 {
		t.Fatalf("staged .send.* files before Release: %d, want 1", before)
	}
	if after != 0 {
		t.Fatalf("Release left %d staged .send.* files", after)
	}
	if n := nfiles(c.ob("tmp"), ".send.*"); n != 0 {
		t.Fatalf("staged .send.* files after send returned: %d", n)
	}
	if n := nfiles(c.ob("new"), "*.md"); n != 0 {
		t.Fatalf("a send signalled before the move queued %d messages (exit %d)", n, code)
	}
}

func TestReleaseAfterMoveKeepsQueuedMessage(t *testing.T) {
	c := newCase(t, true)
	e := openEnv(t, c, map[string]string{"HERDR_PANE_ID": "sender-pane", "WATCH_REQUIRED": "0"})
	released := false
	restore := inbox.SetFileOps(inbox.FileOps{Rename: func(oldpath, newpath string) error {
		err := os.Rename(oldpath, newpath)
		if err == nil && newpath == c.ob("new", ID+".md") && !released {
			released = true
			e.Release()
		}
		return err
	}})
	defer restore()
	code := e.Send([]string{A, O, c.base("body.txt"), "brief"})
	if !released {
		t.Fatal("the send never moved the message")
	}
	e.Release()
	if !inbox.Exists(c.ob("new", ID+".md")) {
		t.Fatalf("Release after the move removed the queued message (exit %d)", code)
	}
	if n := nfiles(c.ob("tmp"), ".send.*"); n != 0 {
		t.Fatalf("staged .send.* files after send: %d", n)
	}
	if n := nfiles(c.ob("new"), "*.md"); n != 1 {
		t.Fatalf("queued messages %d, want 1", n)
	}
}

// Once the message is queued, the staged name is free for another sender: the
// rest of the send removes nothing under it.
func TestSendLeavesTheStagedNameAloneAfterTheMove(t *testing.T) {
	c := newCase(t, true)
	e := openEnv(t, c, map[string]string{"HERDR_PANE_ID": "sender-pane", "WATCH_REQUIRED": "0"})
	staged := ""
	defer inbox.SetFileOps(inbox.FileOps{Rename: func(oldpath, newpath string) error {
		if newpath == c.ob("new", ID+".md") {
			staged = oldpath
		}
		return os.Rename(oldpath, newpath)
	}})()
	reported := false
	c.srv.Handle("pane.report_metadata", func(map[string]any) (any, string) {
		if staged != "" && !reported {
			reported = true
			c.write(staged, "another sender's\n")
		}
		return map[string]any{"type": "ok"}, ""
	})
	if code := e.Send([]string{A, O, c.base("body.txt"), "brief"}); code != 0 || !reported {
		t.Fatalf("exit %d, reported %v", code, reported)
	}
	if !inbox.Exists(staged) {
		t.Fatal("the send removed a file that is not its own")
	}
}

func TestSubRunReleaseDoesNotTouchAnotherEnvsStagedFile(t *testing.T) {
	c := newCase(t, true)
	e := openEnv(t, c, map[string]string{"HERDR_PANE_ID": "sender-pane", "WATCH_REQUIRED": "0"})
	staged := make(chan struct{})
	proceed := make(chan struct{})
	var once sync.Once
	restore := inbox.SetFileOps(inbox.FileOps{Rename: func(oldpath, newpath string) error {
		if newpath == c.in("ids", ID, "envelope") {
			once.Do(func() {
				close(staged)
				<-proceed
			})
		}
		return os.Rename(oldpath, newpath)
	}})
	defer restore()
	done := make(chan int, 1)
	go func() {
		done <- e.Send([]string{A, O, c.base("body.txt"), "brief"})
	}()
	<-staged
	before := nfiles(c.ob("tmp"), ".send.*")
	e.sub(nil, nil, nil).releaseAll()
	after := nfiles(c.ob("tmp"), ".send.*")
	close(proceed)
	<-done
	if before != 1 || after != 1 {
		t.Fatalf("another Env's releaseAll touched the staged file: before %d after %d", before, after)
	}
	if n := nfiles(c.ob("tmp"), ".send.*"); n != 0 {
		t.Fatalf("staged .send.* files after send returned: %d", n)
	}
}

func TestDrainedRunStagesNothing(t *testing.T) {
	c := newCase(t, true)
	e := openEnv(t, c, map[string]string{"HERDR_PANE_ID": "sender-pane", "WATCH_REQUIRED": "0"})
	released := false
	restore := inbox.SetFileOps(inbox.FileOps{Rename: func(oldpath, newpath string) error {
		if err := os.Rename(oldpath, newpath); err != nil {
			return err
		}
		if newpath == c.in("state", "sequence") && !released {
			released = true
			e.Release()
		}
		return nil
	}})
	defer restore()
	code := e.Send([]string{A, O, c.base("body.txt"), "brief"})
	if !released {
		t.Fatal("the send never wrote the sequence")
	}
	if code == 0 {
		t.Fatal("a drained run still queued a message")
	}
	if n := nfiles(c.ob("tmp"), ".send.*"); n != 0 {
		t.Fatalf("a drained run left %d .send.* files", n)
	}
	if inbox.Exists(c.in("ids", ID, "envelope")) {
		t.Fatal("a drained run wrote an allocation copy")
	}
	if n := nfiles(c.ob("new"), "*.md"); n != 0 {
		t.Fatalf("a drained run queued %d messages", n)
	}
}
