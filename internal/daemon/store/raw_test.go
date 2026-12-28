package store

import (
	"encoding/binary"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"testing"

	"github.com/arafathusayn/herdsman/internal/sqlitefile"
)

// rawConn lets a test work on a file at the version it has. It opens the file
// at the first use, with a schema of exactly that many files, so nothing is
// migrated, and again after migrate.
type rawConn struct {
	path string
	mode Mode
	conn Conn
}

func openDriver(path string, m Mode) (Conn, error) { return &rawConn{path: path, mode: m}, nil }

// writerAt is a writer without a schema step on a new or existing file.
func writerAt(t *testing.T, p string) Conn {
	t.Helper()
	f, err := os.OpenFile(p, os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	_ = f.Close()
	c, err := openDriver(p, Writer)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })
	return c
}

// migrate brings c's file to the newest version of fsys. dbPath is where c is.
func migrate(c Conn, dbPath string, kind Kind, fsys fs.FS) error {
	r := c.(*rawConn)
	if dbPath != "" && dbPath != r.path {
		return errors.New("migrate: not the file of this connection")
	}
	if err := r.Close(); err != nil {
		return err
	}
	conn, err := sqlitefile.Open(r.path, r.mode, schemaOfKind(kind, fsys))
	if err == nil {
		r.conn = conn
	}
	return err
}

// migrations reports whether the files of kind in fsys are in order.
func migrations(fsys fs.FS, kind Kind) (int, error) { return schemaOfKind(kind, fsys).Newest() }

// execScript runs several statements. Exec hands a text that starts with a
// PRAGMA to the driver whole.
func execScript(c Conn, sql string) error {
	_, err := c.Exec("PRAGMA foreign_keys; " + sql)
	return err
}

// firstFiles is the first n files of a folder.
type firstFiles struct {
	fs.FS
	n int
}

func (f firstFiles) ReadDir(name string) ([]fs.DirEntry, error) {
	ents, err := fs.ReadDir(f.FS, name)
	return ents[:min(f.n, len(ents))], err
}

func (r *rawConn) open() (Conn, error) {
	if r.conn != nil {
		return r.conn, nil
	}
	// The last close wrote everything back, so the header tells the version.
	b, err := os.ReadFile(r.path)
	if err != nil || len(b) < 64 {
		return nil, errors.Join(err, errors.New(filepath.Base(r.path)+" holds no schema yet"))
	}
	v := int(binary.BigEndian.Uint32(b[60:]))
	for _, kind := range []Kind{KindAccount, KindRoute} {
		if v > Newest(kind) {
			continue
		}
		if r.conn, err = sqlitefile.Open(r.path, r.mode, schemaOfKind(kind, firstFiles{schemaFS, v})); err == nil {
			return r.conn, nil
		}
		r.conn = nil
	}
	return nil, err
}

func (r *rawConn) Exec(q string, args ...any) (int64, error) {
	c, err := r.open()
	if err != nil {
		return 0, err
	}
	return c.Exec(q, args...)
}

func (r *rawConn) Query(q string, args []any, fn func(Row) error) error {
	c, err := r.open()
	if err != nil {
		return err
	}
	return c.Query(q, args, fn)
}

func (r *rawConn) Tx(fn func(Conn) error) error {
	c, err := r.open()
	if err != nil {
		return err
	}
	return c.Tx(fn)
}

func (r *rawConn) Close() error {
	if r.conn == nil {
		return nil
	}
	err := r.conn.Close()
	r.conn = nil
	return err
}
