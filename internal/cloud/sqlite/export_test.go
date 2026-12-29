package sqlite

import (
	"testing"

	"github.com/arafathusayn/herdsman/internal/sqlitefile"
)

// Newer are the options of a program that has one more schema file than this one.
func Newer(t *testing.T, o Options) Options {
	t.Helper()
	o.schema = withFiles(t, "CREATE INDEX later ON person(email);")
	return o
}

// KillAtDropBackups kills the process when a restore has brought an older backup up to date,
// before the copy from before that is removed.
func KillAtDropBackups() {
	dropBackups = func(string, sqlitefile.Schema) error { stopHard(); return nil }
}

// Killed says whether an error is that of a process that was killed.
func Killed(err error) bool { return killed(err) }
