package message

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/arafathusayn/herdsman/internal/inbox"
)

// A signal frees the run's locks and ends the process. What it must not leave
// is a folder of a claim that never began or that is over: the courier would
// report an interrupted write until somebody looks.

// tmpFolders are the claim folders in the reader's tmp/.
func tmpFolders(c *tc) []string {
	ents, _ := os.ReadDir(c.ob("tmp"))
	var out []string
	for _, e := range ents {
		if strings.HasPrefix(e.Name(), ".claim.") || strings.HasPrefix(e.Name(), ".released.") {
			out = append(out, e.Name())
		}
	}
	return out
}

func readerEnv(t *testing.T, c *tc) *Env {
	return openEnv(t, c, map[string]string{"HERDR_PANE_ID": "receiver-pane"})
}

func TestASignalWhileClaimingLeavesNoFolder(t *testing.T) {
	for _, file := range []string{"token", "owner"} {
		t.Run(file, func(t *testing.T) {
			c := newCase(t, true)
			c.send()
			if out, code := c.courier(); code != 0 {
				t.Fatal(out)
			}
			e := readerEnv(t, c)
			var left []string
			claimed := false
			ended := make(chan struct{})
			signalled := false
			restore := inbox.SetFileOps(inbox.FileOps{Rename: func(from, to string) error {
				if !signalled && filepath.Base(to) == file && strings.HasPrefix(filepath.Base(filepath.Dir(to)), ".claim.") {
					signalled = true
					go func() {
						defer close(ended)
						e.Release()
						// The process ends here.
						left, claimed = tmpFolders(c), inbox.Exists(c.ob("claim"))
					}()
					select {
					case <-ended:
					case <-time.After(50 * time.Millisecond): // it waits for this step
					}
				}
				return os.Rename(from, to)
			}})
			defer restore()
			code := e.Read([]string{O})
			if !signalled {
				t.Fatalf("the read staged no %s: exit %d", file, code)
			}
			<-ended
			restore()
			if len(left) != 0 {
				t.Errorf("the signal left %v", left)
			}
			if claimed {
				// The signal came after the claim was published. It is whole,
				// and its token recovers it.
				if !e.ch.ClaimValid(c.ob()) {
					t.Fatal("the signal left a claim without its token or owner")
				}
				tok := inbox.CatText(c.ob("claim", "token"))
				if out := c.mustRun("receiver-pane", "read", O, tok); !strings.Contains(out, ID) {
					t.Errorf("the claimed message is lost: %s", out)
				}
				return
			}
			if inbox.Exists(c.ob("claim")) {
				t.Fatal("the read claimed the mailbox after the signal")
			}
			if out := c.mustRun("receiver-pane", "read", O); strings.Count(out, `"manifest"`) != 1 || !strings.Contains(out, ID) {
				t.Errorf("the next read does not get the message once: %s", out)
			}
		})
	}
}

func TestASignalWhileReleasingLeavesNoFolder(t *testing.T) {
	c := newCase(t, true)
	for i := range 200 {
		tok := token(c.mustRun("receiver-pane", "read", O))
		e := readerEnv(t, c)
		stop, ended := make(chan struct{}), make(chan struct{})
		var left []string
		go func() {
			defer close(ended)
			for !slices.ContainsFunc(tmpFolders(c), func(n string) bool { return strings.HasPrefix(n, ".released.") }) {
				select {
				case <-stop:
					return
				default:
				}
			}
			e.Release()
			// The process ends here.
			left = tmpFolders(c)
		}()
		code := e.Read([]string{O, tok, "--release"})
		close(stop)
		<-ended
		if len(left) != 0 {
			t.Fatalf("release %d: the signal left %v", i, left)
		}
		if code != 0 || inbox.Exists(c.ob("claim")) {
			t.Fatalf("release %d: exit %d", i, code)
		}
	}
}

// Once a signal has freed the queue lock, the run neither starts nor ends a
// claim: another process may hold the lock.
func TestADrainedRunLeavesTheClaimAlone(t *testing.T) {
	c := newCase(t, true)
	c.mustRun("receiver-pane", "read", O)
	e := readerEnv(t, c)
	e.Release()
	if err := e.dropClaim(c.ob()); err == nil || !e.ch.ClaimValid(c.ob()) {
		t.Errorf("a drained run released the claim: %v", err)
	}
}
