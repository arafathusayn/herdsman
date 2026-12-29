package installation

import (
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestAnExportIsANewPrivateFile(t *testing.T) {
	f, key := fresh(t)
	out := filepath.Join(t.TempDir(), "definitions.json")
	if err := f.Export(t.Context(), key, options, out); !errors.Is(err, ErrNotMade) {
		t.Errorf("without an installation: %v", err)
	}
	make1(t, f, key)
	if err := f.Export(t.Context(), key, options, out); err != nil {
		t.Fatal(err)
	}
	info, err := os.Lstat(out)
	if err != nil || info.Mode() != 0o600 {
		t.Fatalf("%v %v", info, err)
	}
	text, err := os.ReadFile(out)
	if err != nil || !json.Valid(text) {
		t.Errorf("%s %v", text, err)
	}
	opens(t, f, key) // The installation is free again and as before.
}

func TestAnExportWritesOverNothing(t *testing.T) {
	f, key := fresh(t)
	make1(t, f, key)
	dir := t.TempDir()
	file := write(t, filepath.Join(dir, "file"), "mine", 0o600)
	link, nowhere := filepath.Join(dir, "link"), filepath.Join(dir, "nowhere")
	if err := errors.Join(os.Symlink(nowhere, link), os.Mkdir(filepath.Join(dir, "folder"), 0o700)); err != nil {
		t.Fatal(err)
	}
	for _, out := range []string{file, link, filepath.Join(dir, "folder")} {
		if err := f.Export(t.Context(), key, options, out); !errors.Is(err, ErrExists) {
			t.Errorf("%s: %v", out, err)
		}
		if err := writeNew(out, func(io.Writer) error { return nil }); !errors.Is(err, ErrExists) {
			t.Errorf("%s came meanwhile: %v", out, err)
		}
	}
	if text, err := os.ReadFile(file); string(text) != "mine" {
		t.Errorf("%q %v", text, err)
	}
	if _, err := os.Lstat(nowhere); !errors.Is(err, os.ErrNotExist) {
		t.Error("it wrote through a link")
	}
	// A file there would be lost together with what it describes.
	around := filepath.Join(dir, "around")
	if err := os.Symlink(string(f), around); err != nil {
		t.Fatal(err)
	}
	for _, out := range []string{filepath.Join(string(f), "x"), filepath.Join(place(f).data(), "x"), filepath.Join(around, "x"), around + "/data/../x"} {
		if err := f.Export(t.Context(), key, options, out); !errors.Is(err, ErrOutInside) {
			t.Errorf("%s: %v", out, err)
		}
	}
}

func TestAnExportNeedsTheInstallationForItself(t *testing.T) {
	f, key := fresh(t)
	make1(t, f, key)
	_, store, err := f.Open(t.Context(), key, options)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	o, out := options, filepath.Join(t.TempDir(), "x")
	o.Wait = 50 * time.Millisecond
	if err := f.Export(t.Context(), key, o, out); !errors.Is(err, ErrServed) {
		t.Errorf("beside a server: %v", err)
	}
	if _, err := os.Lstat(out); !errors.Is(err, os.ErrNotExist) {
		t.Error("it left a file")
	}
}

// A volume can take two spellings for one folder.
func TestAnExportUnderAnotherSpelling(t *testing.T) {
	f, key := fresh(t)
	make1(t, f, key)
	other := filepath.Join(filepath.Dir(string(f)), strings.ToUpper(filepath.Base(string(f))))
	if _, err := os.Stat(other); err != nil || other == string(f) {
		t.Skip("this volume takes one spelling only")
	}
	for _, out := range []string{filepath.Join(other, "x"), filepath.Join(other, "DATA", "x")} {
		if err := f.Export(t.Context(), key, options, out); !errors.Is(err, ErrOutInside) {
			t.Errorf("%s: %v", out, err)
		}
	}
}
