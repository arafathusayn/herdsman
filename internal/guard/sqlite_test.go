package guard

import (
	"path/filepath"
	"slices"
	"testing"
)

const sqliteDriver = "github.com/mattn/go-sqlite3"

// internal/sqlitefile checks every open of SQLite in the process and keeps its
// locks, which holds only while no other package opens a database. The probe of
// cmd/herdsman is in no release: it needs a build tag.
var sqliteImporters = []string{"internal/sqlitefile"}

func TestOnlyOnePackageImportsTheSQLiteDriver(t *testing.T) {
	bad, err := importedOutside(repoRoot, sqliteDriver, sqliteImporters)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(bad, []string{"cmd/herdsman/cgoprobe.go"}) {
		t.Errorf("%s imported outside %v by %v", sqliteDriver, sqliteImporters, bad)
	}
}

func TestTheSQLiteRuleCatchesAPlantedImport(t *testing.T) {
	root := t.TempDir()
	source := "package p\n\nimport _ \"" + sqliteDriver + "\"\n"
	writeFile(t, filepath.Join(root, "internal", "sqlitefile", "ok.go"), source)
	writeFile(t, filepath.Join(root, "internal", "daemon", "store", "bad.go"), source)
	bad, err := importedOutside(root, sqliteDriver, sqliteImporters)
	if err != nil || !slices.Equal(bad, []string{"internal/daemon/store/bad.go"}) {
		t.Errorf("violations %v, %v", bad, err)
	}
}

// What opens a file knows nothing of whose file it is.
func TestTheSQLiteFileKnowsNoneOfItsUsers(t *testing.T) {
	importsOnly(t, "sqlitefile")
}
