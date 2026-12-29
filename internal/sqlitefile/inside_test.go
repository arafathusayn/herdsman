package sqlitefile

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"testing"
	"testing/fstest"
)

// TestPragmaListIsTheDesign: the settings Open applies and reads back are
// design section 2's, value for value. synchronous=FULL is also the
// current driver's default, so only this list (not a read-back) shows it
// is asked for; a driver whose WAL default is NORMAL would otherwise lose
// durability silently.
func TestPragmaListIsTheDesign(t *testing.T) {
	want := map[Mode]map[string]string{
		Writer: {"journal_mode": "WAL", "synchronous": "FULL", "foreign_keys": "ON", "busy_timeout": "0",
			"trusted_schema": "OFF", "cell_size_check": "ON", "cache_size": "-512", "mmap_size": "0",
			"temp_store": "MEMORY", "wal_autocheckpoint": "1000"},
		Reader: {"busy_timeout": "5000", "foreign_keys": "ON", "trusted_schema": "OFF", "cell_size_check": "ON",
			"cache_size": "-512", "mmap_size": "0", "temp_store": "MEMORY", "query_only": "ON"},
	}
	if runtime.GOOS == "darwin" {
		for _, m := range []Mode{Writer, Reader} {
			want[m]["fullfsync"], want[m]["checkpoint_fullfsync"] = "ON", "ON"
		}
	}
	for m, w := range want {
		got := map[string]string{}
		for _, p := range pragmas(m) {
			got[p.name] = p.set
		}
		for k, v := range w {
			if got[k] != v {
				t.Errorf("%v: pragma %s set to %q, want %q", m, k, got[k], v)
			}
		}
		if len(got) != len(w) {
			t.Errorf("%v: %d pragmas, want %d", m, len(got), len(w))
		}
	}
}

// TestPragmaReadBackRefusesMismatch (S1-1 F5): the read-back refuses a
// connection on which any one setting of its mode differs.
func TestPragmaReadBackRefusesMismatch(t *testing.T) {
	other := map[string]string{"journal_mode": "DELETE", "synchronous": "NORMAL", "foreign_keys": "OFF",
		"busy_timeout": "7", "trusted_schema": "ON", "cell_size_check": "OFF", "cache_size": "-100",
		"mmap_size": "65536", "temp_store": "FILE", "wal_autocheckpoint": "50", "query_only": "OFF",
		"fullfsync": "OFF", "checkpoint_fullfsync": "OFF"}
	for _, m := range []Mode{Writer, Reader} {
		p := filepath.Join(dir(t), "r.db")
		if c, err := Open(p, Writer, notes); err != nil {
			t.Fatal(err)
		} else {
			_ = c.Close()
		}
		for _, pr := range pragmas(m) {
			t.Run(m.String()+"/"+pr.name, func(t *testing.T) {
				c := open(t, p, m)
				if err := checkPragmas(c, m); err != nil {
					t.Fatalf("fresh connection: %v", err)
				}
				if _, err := c.Exec("PRAGMA " + pr.name + " = " + other[pr.name]); err != nil {
					t.Fatal(err)
				}
				if readPragma(t, c, pr.name) == pr.want {
					t.Fatalf("%s did not change", pr.name)
				}
				if err := checkPragmas(c, m); err == nil || !strings.Contains(err.Error(), "pragma "+pr.name+" ") {
					t.Fatalf("mismatched %s accepted: %v", pr.name, err)
				}
			})
		}
	}
}

// TestMigrationsNumbered: a gap, a stray file or no file is refused.
func TestMigrationsNumbered(t *testing.T) {
	for name, files := range map[string]map[string]*fstest.MapFile{
		"gap":   {"0001_init.sql": v1, "0003_more.sql": v2},
		"stray": {"0001_init.sql": v1, "notes.txt": v2},
		"none":  {},
	} {
		if _, err := schemaOf(files).migrations(); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	ms, err := schemaOf(map[string]*fstest.MapFile{"0002_b.sql": v2, "0001_init.sql": v1}).migrations()
	if err != nil || len(ms) != 2 || ms[0].version != 1 || ms[1].version != 2 {
		t.Fatalf("ordered: %v %v", ms, err)
	}
}

// TestBackupInterruptedNotAccepted (S2S3-1): an empty or foreign file at
// the backup name (an interrupted backup) stops the migration, and the
// database stays at its version; a temporary file left by an interrupted
// backup is rebuilt into a complete, published copy.
func TestBackupInterruptedNotAccepted(t *testing.T) {
	two := schemaOf(map[string]*fstest.MapFile{"0001_init.sql": v1, "0002_b.sql": v2})
	one := schemaOf(map[string]*fstest.MapFile{"0001_init.sql": v1})
	p := filepath.Join(dir(t), "r.db")
	c := writerAt(t, p)
	if err := migrate(c, p, one); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p+".v1.bak", nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := migrate(c, p, two); !errors.Is(err, ErrMigration) {
		t.Fatalf("migration over an empty backup: %v", err)
	}
	if userVersion(t, c) != 1 {
		t.Fatalf("user_version %d", userVersion(t, c))
	}
	if err := os.Remove(p + ".v1.bak"); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p+".v1.bak.tmp", []byte("partial"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := migrate(c, p, two); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(p + ".v1.bak.tmp"); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("temporary file left: %v", err)
	}
	f, err := os.Open(p + ".v1.bak")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if h, err := readHeader(f, p+".v1.bak"); err != nil || h.userVersion != 1 {
		t.Fatalf("published backup: %+v %v", h, err)
	}
}

// TestOpenRegularRefusals: openRegular refuses a missing file without
// create, and a FIFO without blocking on it.
func TestOpenRegularRefusals(t *testing.T) {
	d := dir(t)
	if _, err := openRegular(filepath.Join(d, "missing.db"), false); err == nil {
		t.Error("openRegular of a missing file without create succeeded")
	}
	fifo := filepath.Join(d, "f.db")
	if err := syscall.Mkfifo(fifo, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := openRegular(fifo, false); err == nil {
		t.Error("openRegular of a FIFO succeeded")
	}
}
