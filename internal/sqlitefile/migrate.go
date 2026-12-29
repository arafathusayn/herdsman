package sqlitefile

import (
	_ "embed" // runSQL
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"syscall"
)

// Schema is what a caller's database holds: its kind, the numbered files that
// build it, and what the program says about itself.
type Schema struct {
	// Kind is written to meta.kind; a file of another kind is refused.
	Kind string
	// Files holds the only DDL, as schema/<Kind>/<number>_<name>.sql. The
	// numbers run from 1, each one is the version that its file produces, and
	// the first file creates meta(k, v). That name and temp.migration_run belong
	// to this package.
	Files fs.FS
	// Program is the version of the program that writes the file. It is
	// written to meta.created_by and meta.migrated_by.<n>, and a program that
	// is too old for the file names it.
	Program string
	// Remedy says how a reader's user gets the file written, such as
	// "start the daemon".
	Remedy string
	// CacheKiB is how much of the file a connection keeps in memory. 0 is 512.
	CacheKiB int
	// Existing refuses, before anything is changed, a file that has no version yet.
	// Without it, a writer builds the schema in such a file and creates a missing one.
	Existing bool
	// Check looks at a file that has a version, before a writer changes anything
	// in it. The file can be of an older version. An error refuses the file. Only side
	// files can appear next to one in WAL mode that has none: it is not read without them.
	Check func(Conn) error
	// After runs after each file, in the file's transaction, for a value that
	// differs per machine. fresh says that this run creates the database.
	After func(tx Conn, file string, fresh bool) error
}

// runSQL makes temp.migration_run, which migrate fills for the files it runs.
//
//go:embed migration_run.sql
var runSQL string

// Schema refusals (design section 1.1). Each error wraps one of them.
var (
	ErrSchemaOlder   = errors.New("schema older than this herdsman")
	ErrSchemaNewer   = errors.New("schema newer than this herdsman")
	ErrSchemaCorrupt = errors.New("schema marker corrupt")
	ErrSchemaNone    = errors.New("the file has no schema yet")
	ErrMigration     = errors.New("schema migration failed")
)

var migrationName = regexp.MustCompile(`^([0-9]{4})_[a-z0-9_]+\.sql$`)

// migration is one numbered file of a kind.
type migration struct {
	version int
	name    string
	sql     string
}

// migrations reads s's files; their numbers must run 1, 2, … without a gap or
// a stray file.
func (s Schema) migrations() ([]migration, error) {
	kind := s.Kind
	dir := path.Join("schema", kind)
	ents, err := fs.ReadDir(s.Files, dir)
	if err != nil {
		return nil, fmt.Errorf("store: schema %s: %w", kind, err)
	}
	var ms []migration
	for _, e := range ents {
		m := migrationName.FindStringSubmatch(e.Name())
		if m == nil || e.IsDir() {
			return nil, fmt.Errorf("store: schema %s: stray file %s", kind, e.Name())
		}
		b, err := fs.ReadFile(s.Files, path.Join(dir, e.Name()))
		if err != nil {
			return nil, fmt.Errorf("store: schema %s: %w", kind, err)
		}
		n, _ := strconv.Atoi(m[1])
		ms = append(ms, migration{version: n, name: e.Name(), sql: string(b)})
	}
	sort.Slice(ms, func(i, j int) bool { return ms[i].version < ms[j].version })
	for i, m := range ms {
		if m.version != i+1 {
			return nil, fmt.Errorf("store: schema %s: %s, want version %d", kind, m.name, i+1)
		}
	}
	if len(ms) == 0 {
		return nil, fmt.Errorf("store: schema %s: no migration files", kind)
	}
	return ms, nil
}

// Newest is the version that s's files produce.
func (s Schema) Newest() (int, error) {
	ms, err := s.migrations()
	return len(ms), err
}

// readSchema reads user_version and meta.kind (and the newest writer's
// version) in one read; a fresh file is version 0.
func readSchema(c Conn, kind string) (version int, writtenBy string, err error) {
	read := func(c Conn) error {
		if err := c.Query("PRAGMA user_version", nil, func(r Row) error { version = int(r.Int64(0)); return nil }); err != nil {
			return err
		}
		if version <= 0 {
			return nil
		}
		got := map[string]string{}
		q := "SELECT k, v FROM meta WHERE k IN ('kind', 'created_by', 'migrated_by.' || ?)"
		if err := c.Query(q, []any{version}, func(r Row) error { got[r.Text(0)] = r.Text(1); return nil }); err != nil {
			return fmt.Errorf("%w: %v", ErrSchemaCorrupt, err)
		}
		if got["kind"] != kind {
			return fmt.Errorf("%w: user_version %d with meta.kind %q, want %q", ErrSchemaCorrupt, version, got["kind"], kind)
		}
		writtenBy = got["migrated_by."+strconv.Itoa(version)]
		if writtenBy == "" {
			writtenBy = got["created_by"]
		}
		return nil
	}
	err = c.Tx(read)
	if err != nil && !errors.Is(err, ErrSchemaCorrupt) {
		err = fmt.Errorf("store: read schema: %w", err)
	} else if err != nil {
		err = fmt.Errorf("store: %w", err)
	}
	return version, writtenBy, err
}

// checkSchema refuses a schema this connection may not use: newer for
// everyone, older for a reader (design section 1.1).
func checkSchema(c Conn, m Mode, s Schema, newest int) (int, error) {
	v, by, err := readSchema(c, s.Kind)
	switch {
	case err != nil:
		return v, err
	case v < 0:
		return v, fmt.Errorf("store: %w: user_version %d", ErrSchemaCorrupt, v)
	case v > newest:
		return v, fmt.Errorf("store: %w: schema %d is newer than this herdsman (%d); install herdsman %s or newer", ErrSchemaNewer, v, newest, by)
	case v == 0 && s.Existing:
		return v, fmt.Errorf("store: %w", ErrSchemaNone)
	case v > 0 && m == Writer && s.Check != nil:
		return v, s.Check(c)
	case v < newest && m == Reader:
		return v, fmt.Errorf("store: %w: schema %d is older than this herdsman (%d); %s to migrate it", ErrSchemaOlder, v, newest, s.Remedy)
	}
	return v, nil
}

// migrate brings the writer's database at dbPath to the newest version of
// s: a backup of a non-empty file first (VACUUM INTO, mode 600, synced
// with its folder), then each file with its user_version and meta rows in
// one transaction. A failed file rolls back and keeps the backup.
func migrate(c Conn, dbPath string, s Schema) error {
	ms, err := s.migrations()
	if err != nil {
		return err
	}
	v, err := checkSchema(c, Writer, s, len(ms))
	if err != nil || v == len(ms) {
		return err
	}
	if v > 0 {
		if err := backup(c, backupPath(dbPath, v), v); err != nil {
			return err
		}
	}
	// A migration that writes a value once reads whether this run created
	// the store (fresh = 1) or upgrades one that existed. The table lives in
	// the connection's temporary schema and is gone after the run.
	if err := migrationRun(c, v == 0); err != nil {
		return fmt.Errorf("store: %w: %s: %v", ErrMigration, s.Kind, err)
	}
	defer func() { _, _ = c.Exec("DELETE FROM temp.migration_run") }()
	for _, m := range ms[v:] {
		err := c.Tx(func(c Conn) error {
			if err := execScript(c, m.sql); err != nil {
				return err
			}
			if s.After != nil {
				if err := s.After(c, m.name, v == 0); err != nil {
					return err
				}
			}
			if m.version == 1 {
				if _, err := c.Exec("INSERT INTO meta(k, v) VALUES ('kind', ?), ('created_by', ?)", s.Kind, s.Program); err != nil {
					return err
				}
			} else if _, err := c.Exec("INSERT OR REPLACE INTO meta(k, v) VALUES ('migrated_by.' || ?, ?)", m.version, s.Program); err != nil {
				return err
			}
			_, err := c.Exec("PRAGMA user_version = " + strconv.Itoa(m.version))
			return err
		})
		if err != nil {
			return fmt.Errorf("store: %w: %s %s: %v", ErrMigration, s.Kind, m.name, err)
		}
	}
	return nil
}

// migrationRun writes temp.migration_run, the one fact a migration file may
// read about the run itself: whether the store was created by it.
func migrationRun(c Conn, fresh bool) error {
	n := 0
	if fresh {
		n = 1
	}
	return c.Tx(func(tx Conn) error {
		if err := execScript(tx, runSQL); err != nil {
			return err
		}
		_, err := tx.Exec("INSERT INTO temp.migration_run(fresh) VALUES (?)", n)
		return err
	})
}

// backupPath is the copy taken before migrating from version v.
func backupPath(dbPath string, v int) string {
	return dbPath + ".v" + strconv.Itoa(v) + ".bak"
}

// backupPart is at the end of the name of a backup that is not whole yet.
const backupPart = ".tmp"

var backupName = regexp.MustCompile(`\.db\.v[0-9]+\.bak$`)

// IsBackup reports whether name is that of a copy a migration left.
func IsBackup(name string) bool { return backupName.MatchString(name) }

// backup copies the database from version v with VACUUM INTO into a
// private temporary file (mode 600), syncs it, renames it to its final
// name and syncs the folder (F_FULLFSYNC on darwin through Go's Sync), so
// the final name only ever holds a complete copy. An existing backup is
// kept only when it is a safe, complete copy of version v (the older
// copy); anything else there is refused for the human. A temporary file
// left by an interrupted backup is rebuilt.
func backup(c Conn, to string, v int) error {
	if st, err := os.Lstat(to); err == nil {
		return checkBackup(to, st, v)
	} else if !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("store: backup %s: %w", to, err)
	}
	tmp := to + backupPart
	if st, err := os.Lstat(tmp); err == nil {
		if err := checkRegular(st, tmp); err != nil {
			return err
		}
		if err := os.Remove(tmp); err != nil {
			return fmt.Errorf("store: backup %s: %w", tmp, err)
		}
	}
	f, err := os.OpenFile(tmp, os.O_RDWR|os.O_CREATE|os.O_EXCL|syscall.O_NOFOLLOW, 0o600)
	if err != nil {
		return fmt.Errorf("store: backup %s: %w", tmp, err)
	}
	defer f.Close()
	if _, err := c.Exec("VACUUM INTO ?", tmp); err != nil {
		_ = os.Remove(tmp)
		return fmt.Errorf("store: backup %s: %w", tmp, err)
	}
	if err := f.Sync(); err != nil {
		return fmt.Errorf("store: backup %s: %w", tmp, err)
	}
	if err := os.Rename(tmp, to); err != nil {
		return fmt.Errorf("store: backup %s: %w", to, err)
	}
	return syncDir(filepath.Dir(to))
}

// checkBackup accepts an existing backup only as a regular mode 600 file
// of this user holding a SQLite database of version v.
func checkBackup(p string, st os.FileInfo, v int) error {
	if err := checkRegular(st, p); err != nil {
		return err
	}
	f, err := os.OpenFile(p, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return fmt.Errorf("store: backup %s: %w", p, err)
	}
	defer f.Close()
	h, err := readHeader(f, p)
	if err != nil || h.empty || int(h.userVersion) != v {
		return fmt.Errorf("store: %w: backup %s is not a complete copy of version %d; move it away to migrate", ErrMigration, p, v)
	}
	return nil
}

// execScript runs a file of several statements through the adapter.
func execScript(c Conn, sql string) error {
	sc, ok := c.(interface{ script(string) error })
	if !ok {
		return errors.New("store: connection cannot run a script")
	}
	return sc.script(sql)
}

func syncDir(dir string) error {
	d, err := os.Open(dir)
	if err != nil {
		return fmt.Errorf("store: sync %s: %w", dir, err)
	}
	defer d.Close()
	if err := d.Sync(); err != nil {
		return fmt.Errorf("store: sync %s: %w", dir, err)
	}
	return nil
}

// BackupFiles names every file that a migration of dbPath can leave beside it: a copy for each
// older version, and what an interrupted copy leaves.
func BackupFiles(dbPath string, s Schema) (paths []string, err error) {
	newest, err := s.Newest()
	for v := 1; v < newest; v++ {
		to := backupPath(dbPath, v)
		paths = append(paths, to, to+backupPart)
	}
	return paths, err
}

// DropBackups removes the pre-migration backups of dbPath once a start of
// the current version succeeded (design section 1.2).
func DropBackups(dbPath string, s Schema) error {
	newest, err := s.Newest()
	if err != nil {
		return err
	}
	for v := 1; v < newest; v++ {
		if err := os.Remove(backupPath(dbPath, v)); err != nil && !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("store: %w", err)
		}
	}
	return nil
}
