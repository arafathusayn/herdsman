package routesfile

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The limit counts the final newline: a file of exactly that many bytes is
// written, and one byte more is not.
func TestEncodeCountsTheNewline(t *testing.T) {
	room := MaxWrite - len(`{"a":""}`) - 1
	b, err := Encode(map[string]string{"a": strings.Repeat("x", room)}, MaxWrite)
	if err != nil || len(b) != MaxWrite || b[len(b)-1] != '\n' {
		t.Fatalf("%d bytes, %v", len(b), err)
	}
	_, err = Encode(map[string]string{"a": strings.Repeat("x", room+1)}, MaxWrite)
	var long *TooLongError
	if !errors.As(err, &long) || long.Size != MaxWrite+1 || long.Limit != MaxWrite {
		t.Fatalf("one byte more: %v", err)
	}
}

func TestEncodeIsCompactAndEscapesNoHTML(t *testing.T) {
	b, err := Encode(map[string]string{"a": "<&>"}, MaxWrite)
	if err != nil || string(b) != "{\"a\":\"<&>\"}\n" {
		t.Fatalf("%q %v", b, err)
	}
}

func TestReadIsBounded(t *testing.T) {
	p := filepath.Join(t.TempDir(), "routes.json")
	if _, err := Read(p); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("no file: %v", err)
	}
	for size, ok := range map[int]bool{MaxWrite + 1: true, MaxRead: true, MaxRead + 1: false} {
		if err := os.WriteFile(p, make([]byte, size), 0o600); err != nil {
			t.Fatal(err)
		}
		if b, err := Read(p); (err == nil) != ok || (ok && len(b) != size) {
			t.Errorf("%d bytes: %d read, %v", size, len(b), err)
		}
	}
}
