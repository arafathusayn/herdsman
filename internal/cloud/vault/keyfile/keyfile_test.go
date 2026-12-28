package keyfile_test

import (
	"bytes"
	"encoding/base64"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/arafathusayn/herdsman/internal/cloud/vault"
	"github.com/arafathusayn/herdsman/internal/cloud/vault/keyfile"
	"github.com/arafathusayn/herdsman/internal/cloud/vault/memory"
	"github.com/arafathusayn/herdsman/internal/cloud/vault/vaulttest"
)

var text = base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{1}, 32)) + "\n"

func write(t *testing.T, path string, mode os.FileMode) string {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, mode); err != nil {
		t.Fatal(err)
	}
	return path
}

// same says whether it is the key of this test, by opening data that belongs to it.
func same(t *testing.T, got vault.MasterKey) bool {
	t.Helper()
	s := new(memory.Store)
	if _, err := vault.New(t.Context(), s, "i", vaulttest.Master(t, 1)); err != nil {
		t.Fatal(err)
	}
	_, err := vault.New(t.Context(), s, "i", got)
	return err == nil
}

func TestReadTakesAPrivateFileOnly(t *testing.T) {
	dir := t.TempDir()
	data := filepath.Join(dir, "data")
	good := write(t, filepath.Join(dir, "keys", "good"), 0o600)
	write(t, filepath.Join(data, "db", "key"), 0o600)
	link := filepath.Join(dir, "link")
	toData := filepath.Join(dir, "elsewhere")
	pipe := filepath.Join(dir, "pipe")
	if err := errors.Join(os.Symlink(good, link), os.Symlink(filepath.Join(data, "db"), toData), syscall.Mkfifo(pipe, 0o600)); err != nil {
		t.Fatal(err)
	}
	for _, mode := range []os.FileMode{0o600, 0o400} {
		key, err := keyfile.Read(write(t, filepath.Join(dir, "keys", mode.String()), mode), data)
		if err != nil || !same(t, key) {
			t.Errorf("mode %v: %v", mode, err)
		}
	}
	for name, c := range map[string]struct {
		path string
		want error
	}{
		"read by the group":         {write(t, filepath.Join(dir, "group"), 0o640), keyfile.ErrNotPrivate},
		"read by all":               {write(t, filepath.Join(dir, "all"), 0o604), keyfile.ErrNotPrivate},
		"written by the group":      {write(t, filepath.Join(dir, "written"), 0o620), keyfile.ErrNotPrivate},
		"a link":                    {link, keyfile.ErrNotPrivate},
		"a named pipe":              {pipe, keyfile.ErrNotPrivate},
		"a folder":                  {dir, keyfile.ErrNotPrivate},
		"below the data":            {filepath.Join(data, "db", "key"), keyfile.ErrBesideData},
		"below the data, by a link": {filepath.Join(toData, "key"), keyfile.ErrBesideData},
		"below the data, by dots":   {filepath.Join(dir, "keys") + "/../data/db/key", keyfile.ErrBesideData},
		"not there":                 {filepath.Join(dir, "none"), keyfile.ErrUnread},
	} {
		if _, err := keyfile.Read(c.path, data); !errors.Is(err, c.want) {
			t.Errorf("%s: %v", name, err)
		} else if strings.Contains(err.Error(), dir) {
			t.Errorf("%s: the error names the file", name)
		}
	}
	if _, err := keyfile.Read(good, filepath.Join(dir, "no data")); !errors.Is(err, keyfile.ErrUnread) {
		t.Error("a folder of data that is not there was not noticed:", err)
	}
}

func TestAFileWithMoreThanTheKey(t *testing.T) {
	dir := t.TempDir()
	data := filepath.Join(dir, "data")
	if err := os.Mkdir(data, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "key")
	for name, content := range map[string]string{"another key far behind": text + strings.Repeat("\n", 256-len(text)) + text, "line ends without end": text + strings.Repeat("\n", 300)} {
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := keyfile.Read(path, data); !errors.Is(err, vault.ErrMasterKey) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestReadRelativeToTheData(t *testing.T) {
	data := t.TempDir()
	write(t, filepath.Join(data, "db", "key"), 0o600)
	t.Chdir(filepath.Join(data, "db"))
	for _, folder := range []string{".", "..", data} {
		if _, err := keyfile.Read("key", folder); !errors.Is(err, keyfile.ErrBesideData) {
			t.Errorf("in %s: %v", folder, err)
		}
	}
}

func TestReadDescriptor(t *testing.T) {
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	go func() { _, _ = io.WriteString(w, text); w.Close() }()
	// The descriptor belongs to ReadDescriptor from here on, so it gets a copy.
	fd, err := syscall.Dup(int(r.Fd()))
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	key, err := keyfile.ReadDescriptor(t.Context(), fd)
	if err != nil || !same(t, key) {
		t.Error(err)
	}
	if err := syscall.Fstat(fd, new(syscall.Stat_t)); err == nil {
		t.Error("the descriptor is still open")
	}
	for _, fd := range []int{-1, 1, 2, 1 << 20} {
		if _, err := keyfile.ReadDescriptor(t.Context(), fd); !errors.Is(err, keyfile.ErrUnread) {
			t.Errorf("descriptor %d: %v", fd, err)
		}
		if err := syscall.Fstat(fd, new(syscall.Stat_t)); (fd == 1 || fd == 2) && err != nil {
			t.Errorf("descriptor %d was closed", fd)
		}
	}
}
