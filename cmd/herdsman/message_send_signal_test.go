package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/arafathusayn/herdsman/internal/herdr/herdrtest"
	"github.com/arafathusayn/herdsman/internal/inbox"
	"github.com/arafathusayn/herdsman/internal/inbox/inboxtest"
)

// A child run that holds a send stops just before the staged .send file moves
// into the recipient's new/ folder, using the channel's test file hook.
func init() {
	if os.Getenv("HERDSMAN_TEST_HOLD_SEND") != "1" {
		return
	}
	inbox.SetFileOps(inbox.FileOps{Rename: func(oldpath, newpath string) error {
		if strings.HasPrefix(filepath.Base(oldpath), ".send.") && filepath.Base(filepath.Dir(newpath)) == "new" {
			for {
				time.Sleep(time.Hour)
			}
		}
		return os.Rename(oldpath, newpath)
	}})
}

// A real `message send` held while its .send file is staged that gets SIGTERM
// leaves no staged file and no queued message, and exits 128+SIGTERM.
func TestMessageSendSIGTERMRemovesStagedFile(t *testing.T) {
	srv := herdrtest.Start(t)
	fx := herdrtest.Serve(srv)
	c := inboxtest.New(t)
	c.Enroll("sender-pane", "sender-session", "receiver-pane", "receiver-session")
	for _, a := range []map[string]any{
		herdrtest.Agent("sender-pane", "sender-session"),
		herdrtest.Agent("receiver-pane", "receiver-session"),
	} {
		fx.SetAgent(a["pane_id"].(string), a)
	}
	body := filepath.Join(c.Base, "body.txt")
	c.Write(body, "full brief\n")
	cmd := exec.Command(os.Args[0], "message", "send", inboxtest.Orchestrator, body, "brief")
	cmd.Env = append(append(os.Environ(), c.Env()...), "HERDSMAN_TEST_MAIN=1", "HERDSMAN_TEST_HOLD_SEND=1",
		"HERDR_SOCKET_PATH="+srv.Socket, "HERDR_PANE_ID=sender-pane", "HERDSMAN_NAME="+inboxtest.Adjutant, "WATCH_REQUIRED=0")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		if cmd.ProcessState == nil {
			_ = cmd.Process.Kill()
			_ = cmd.Wait()
		}
	}()
	box := filepath.Join(c.Dir, inboxtest.Orchestrator)
	deadline := time.Now().Add(10 * time.Second)
	for {
		staged, _ := filepath.Glob(filepath.Join(box, "tmp", ".send.*"))
		if len(staged) > 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the send never staged a .send.* file")
		}
		time.Sleep(10 * time.Millisecond)
	}
	if err := cmd.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	err := waitSignalled(t, cmd)
	if code := cmd.ProcessState.ExitCode(); code != 128+int(syscall.SIGTERM) {
		t.Errorf("exit %d (%v), want %d", code, err, 128+int(syscall.SIGTERM))
	}
	if left, _ := filepath.Glob(filepath.Join(box, "tmp", ".send.*")); len(left) != 0 {
		t.Errorf("the signal left staged files: %v", left)
	}
	for _, d := range []string{"new", "ready", "cur", "quarantine"} {
		if ms, _ := filepath.Glob(filepath.Join(box, d, "*.md")); len(ms) != 0 {
			t.Errorf("the signalled send queued %v", ms)
		}
	}
}
