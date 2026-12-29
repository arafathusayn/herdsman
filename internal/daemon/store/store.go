// Package store is the daemon's SQLite storage layer (design delta
// sqlite-storage.md): its two kinds of database, their schema files and the
// records in them. The files themselves are internal/sqlitefile's.
package store

import (
	"embed"
	"fmt"
	"io/fs"
	"runtime"

	"github.com/arafathusayn/herdsman/internal/sqlitefile"
	"github.com/arafathusayn/herdsman/sdk/config"
)

// A connection, a row and a connection's role, as internal/sqlitefile has them.
type (
	Conn = sqlitefile.Conn
	Row  = sqlitefile.Row
	Mode = sqlitefile.Mode
)

const (
	Writer = sqlitefile.Writer
	Reader = sqlitefile.Reader
)

// Schema refusals (design section 1.1). Each error wraps one of them.
var (
	ErrSchemaOlder   = sqlitefile.ErrSchemaOlder
	ErrSchemaNewer   = sqlitefile.ErrSchemaNewer
	ErrSchemaCorrupt = sqlitefile.ErrSchemaCorrupt
	ErrMigration     = sqlitefile.ErrMigration
)

// Kind is a database's schema kind (design section 1.1).
type Kind string

const (
	KindAccount Kind = "account"
	KindRoute   Kind = "route"
)

// The numbered migration files are the only DDL in the program (design
// section 1.1); each file's number is the schema version it produces.
//
//go:embed schema/account/*.sql schema/route/*.sql
var schemaFS embed.FS

// BuildVersion is the herdsman version written to meta.created_by and
// meta.migrated_by.<n>; the daemon sets it before its first Open.
var BuildVersion = "dev"

// NewBackend is the installation default a new account store records: the
// backend this machine supports. Tests replace it.
var NewBackend = config.NewBackend(runtime.GOOS, runtime.GOARCH)

// installationMigration is the account migration that writes the default.
const installationMigration = "0005_runtime.sql"

// schemaOfKind is kind's schema with the files of fsys.
func schemaOfKind(kind Kind, fsys fs.FS) sqlitefile.Schema {
	s := sqlitefile.Schema{Kind: string(kind), Files: fsys, Program: BuildVersion, Remedy: "start the daemon"}
	if kind == KindAccount {
		s.After = chooseBackend
	}
	return s
}

// chooseBackend records this machine's backend in a new account store. The
// migration is the same on every machine and writes herdr-core; the choice for
// this one is made beside it.
func chooseBackend(tx Conn, file string, fresh bool) error {
	if file != installationMigration || !fresh {
		return nil
	}
	_, err := tx.Exec("UPDATE installation SET v = ? WHERE source = ?", NewBackend, DefaultFromNewStore)
	return err
}

// Open opens the database of kind at path, as sqlitefile.Open says: the
// writer creates and migrates it, a reader changes nothing.
func Open(path string, m Mode, kind Kind) (Conn, error) {
	if kind != KindAccount && kind != KindRoute {
		return nil, fmt.Errorf("store: unknown kind %q", kind)
	}
	return sqlitefile.Open(path, m, schemaOfKind(kind, schemaFS))
}

// Newest is the schema version this binary writes for kind.
func Newest(kind Kind) int {
	n, err := schemaOfKind(kind, schemaFS).Newest()
	if err != nil {
		panic(err) // the embedded files are checked by TestEmbeddedSchemas
	}
	return n
}

// DropBackups removes the pre-migration backups of dbPath once a start of
// the current version succeeded (design section 1.2).
func DropBackups(dbPath string, kind Kind) error {
	return sqlitefile.DropBackups(dbPath, schemaOfKind(kind, schemaFS))
}

// IsBackup reports whether name is that of a copy a migration left.
func IsBackup(name string) bool { return sqlitefile.IsBackup(name) }

// IsDatabase reports whether the file at path is a SQLite database. Never open
// the file to find out: that could drop the locks of an open connection.
func IsDatabase(path string) (bool, error) { return sqlitefile.IsDatabase(path) }
