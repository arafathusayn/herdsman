package message

import (
	"os"
	"path/filepath"
	"testing"
)

func TestMessageDrainedBlocksTake(t *testing.T) {
	e := &Env{Getenv: func(string) string { return "" }}
	dir := filepath.Join(t.TempDir(), "take.lock")
	e.Release()
	l, err := e.take(dir, 1, false, nil)
	if l != nil || err != nil {
		t.Fatalf("after Release take = %v, %v; want nil, nil", l, err)
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Fatalf("drained run created lock dir: %v", err)
	}
}
