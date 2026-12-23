package daemon

import (
	"errors"
	"os"
	"strings"
	"testing"

	"github.com/arafathusayn/herdsman/internal/route"
	"github.com/arafathusayn/herdsman/internal/sys"
)

// An ancestor that cannot be read may be a coding agent, so the caller does
// not count as a person.
func TestAnUnreadableAncestorIsNoPerson(t *testing.T) {
	rows := func(last procFacts, err error) func(int) (procFacts, error) {
		return func(pid int) (procFacts, error) {
			if pid == 10 {
				return procFacts{ppid: 9, tty: "ttys1"}, nil
			}
			return last, err
		}
	}
	self, err := sys.Identify(os.Getpid())
	if err != nil {
		t.Fatal(err)
	}
	verify := func(inspect func(int) (procFacts, error)) error {
		facts := inspectCaller(10, inspect)
		return route.VerifyPerson(route.Caller{
			PID: os.Getpid(), Started: self.Start, TTY: facts.tty,
			HarnessAncestor: facts.harness, CoreCommand: facts.coreCommand, Unread: facts.unread,
		})
	}
	if err := verify(rows(procFacts{ppid: 1, tty: "ttys1"}, nil)); err != nil {
		t.Fatalf("a shell: %v", err)
	}
	if err := verify(rows(procFacts{}, errors.New("exit status 1"))); err == nil || !strings.Contains(err.Error(), "process 9") {
		t.Fatalf("an ancestor ps cannot read: %v", err)
	}
	// A chain that never reaches the first process was not read to its end.
	if err := verify(rows(procFacts{ppid: 9, tty: "ttys1"}, nil)); err == nil {
		t.Fatal("an endless chain passed")
	}
}
