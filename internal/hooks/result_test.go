package hooks

import (
	"io"
	"os"
	"path/filepath"
	"testing"
)

// Whoever has a result open keeps the one that was there, whole, and no reader
// meets a file that is being written.
func TestAResultIsWrittenInOneStep(t *testing.T) {
	result := &Result{Hook: "pre-start", File: filepath.Join(t.TempDir(), "result.json")}
	if err := os.WriteFile(result.File, []byte("before"), 0o600); err != nil {
		t.Fatal(err)
	}
	open, err := os.Open(result.File)
	if err != nil {
		t.Fatal(err)
	}
	defer open.Close()
	if err := writeResult(result); err != nil {
		t.Fatal(err)
	}
	if held, err := io.ReadAll(open); err != nil || string(held) != "before" {
		t.Errorf("the file was written in place: %q, %v", held, err)
	}
	entries, err := os.ReadDir(filepath.Dir(result.File))
	if err != nil || len(entries) != 1 {
		t.Errorf("%v, %v", entries, err)
	}
	if info, err := os.Stat(result.File); err != nil || info.Mode().Perm() != 0o600 {
		t.Errorf("%v, %v", info, err)
	}
}
