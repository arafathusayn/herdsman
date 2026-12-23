package sys

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"syscall"
	"testing"
)

func TestExchangeNamesAndRenameNew(t *testing.T) {
	dir := t.TempDir()
	a, b, free := filepath.Join(dir, "a"), filepath.Join(dir, "b"), filepath.Join(dir, "free")
	for _, path := range []string{a, b} {
		if err := os.WriteFile(path, []byte(filepath.Base(path)), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	want := func(path, text string) {
		t.Helper()
		if got, err := os.ReadFile(path); err != nil || string(got) != text {
			t.Errorf("%s holds %q %v, want %q", path, got, err, text)
		}
	}
	err := ExchangeNames(a, b)
	if errors.Is(err, errors.ErrUnsupported) {
		t.Skip("this filesystem cannot exchange names")
	}
	if err != nil {
		t.Fatal(err)
	}
	want(a, "b")
	want(b, "a")
	if err := ExchangeNames(a, free); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("exchanged with nothing: %v", err)
	}
	if err := RenameNew(a, b); !errors.Is(err, fs.ErrExist) {
		t.Errorf("replaced a file: %v", err)
	}
	want(a, "b")
	want(b, "a")
	if err := RenameNew(a, free); err != nil {
		t.Fatal(err)
	}
	want(free, "b")
}

func TestARenameWithoutTheFlagIsUnsupported(t *testing.T) {
	if err := renameError("rename", "a", "b", syscall.EINVAL); !errors.Is(err, errors.ErrUnsupported) {
		t.Error(err)
	}
}
