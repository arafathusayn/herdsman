// Package service is the real-platform gate for the daemon as a service of the
// account: launchd on macOS, the systemd user manager on Linux.
package service

import (
	"os"
	"testing"

	"github.com/arafathusayn/herdsman/acceptance/internal/account"
	"github.com/arafathusayn/herdsman/internal/agenttest"
	"github.com/arafathusayn/herdsman/internal/daemon"
)

func TestMain(m *testing.M) { os.Exit(agenttest.Main(m)) }

// The refusal of a used account looks where the daemon really writes.
func TestTheGuardLooksWhereTheDaemonWrites(t *testing.T) {
	for _, goos := range []string{"darwin", "linux"} {
		a := account.Account{GOOS: goos, Home: "/home/x"}
		if want := (&daemon.Supervisor{Home: a.Home, GOOS: goos}).UnitPath(); a.UnitFile() != want {
			t.Errorf("%s: %s, want %s", goos, a.UnitFile(), want)
		}
		if want := daemon.AccountLockPath(a.Home); a.LockFile() != want {
			t.Errorf("%s, want %s", a.LockFile(), want)
		}
	}
}
