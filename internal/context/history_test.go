package context

import (
	stdcontext "context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

// A caller that gave up is told so, and its note is not saved behind its back.
func TestAppendStopsWaitingWhenItsCallerDoes(t *testing.T) {
	dir := newRepo(t)
	held, err := os.Open(filepath.Join(dir, EventsDir))
	if err != nil {
		t.Fatal(err)
	}
	defer held.Close()
	if err := syscall.Flock(int(held.Fd()), syscall.LOCK_EX); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := stdcontext.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() {
		_, err := Append(ctx, dir, Input{Kind: KindNote, Actor: "me", Body: "late"})
		done <- err
	}()
	select {
	case err := <-done:
		t.Fatalf("did not wait for the lock: %v", err)
	case <-time.After(100 * time.Millisecond):
	}
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, stdcontext.Canceled) {
			t.Fatalf("append said %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("still waiting after the caller gave up")
	}
	held.Close()
	if files := eventFiles(t, dir); len(files) != 0 {
		t.Fatalf("saved anyway: %v", files)
	}
	if _, err := Append(ctx, dir, Input{Kind: KindNote, Actor: "me", Body: "late"}); !errors.Is(err, stdcontext.Canceled) {
		t.Fatalf("with a free lock: %v", err)
	}
}

// A note joins only a history that can be read back.
func TestAppendRefusesAHistoryThatLogRefuses(t *testing.T) {
	dir := newRepo(t)
	id, gone := "01ARZ3NDEKTSV4RRFFQ69G5FA1", "01ARZ3NDEKTSV4RRFFQ69G5FA9"
	put(t, dir, id+eventExt, string(formatEvent(Event{ID: id, Kind: KindNote, At: ulidTime(id).Truncate(time.Second), Actor: "a", Parents: []string{gone}, Body: "x\n"})))
	var invalid *InvalidError
	if _, err := Log(dir, Query{}); !errors.As(err, &invalid) {
		t.Fatalf("log said %v", err)
	}
	if _, err := Append(t.Context(), dir, Input{Kind: KindNote, Actor: "me", Body: "n"}); !errors.As(err, &invalid) || !strings.Contains(err.Error(), gone) {
		t.Fatalf("append said %v", err)
	}
	if files := eventFiles(t, dir); len(files) != 1 {
		t.Fatalf("saved anyway: %v", files)
	}
}

// A file that appears after the check belongs to whoever made it.
func TestInitKeepsAFileThatAppearsMeanwhile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "README.md")
	replace(t, &createFile, func(name string) (*os.File, error) {
		if err := os.WriteFile(name, []byte("theirs"), 0o644); err != nil {
			t.Fatal(err)
		}
		return newFile(name)
	})
	if err := writeIfAbsent(path, "ours"); err != nil {
		t.Fatal(err)
	}
	if got, err := os.ReadFile(path); err != nil || string(got) != "theirs" {
		t.Fatalf("%q, %v", got, err)
	}
}

// Git keeps a link as a link, so an event that goes through one never reaches
// the repository, and may land in someone else's folder.
func TestALinkedEventsFolderIsRefused(t *testing.T) {
	repo, outside := t.TempDir(), t.TempDir()
	if err := os.Mkdir(filepath.Join(repo, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(repo, EventsDir)); err != nil {
		t.Fatal(err)
	}
	if err := Init(repo); !errors.Is(err, ErrNotContextRepo) {
		t.Errorf("init said %v", err)
	}
	if _, err := Append(t.Context(), repo, Input{Kind: KindNote, Actor: "me", Body: "n"}); !errors.Is(err, ErrNotContextRepo) {
		t.Errorf("append said %v", err)
	}
	if _, err := Log(repo, Query{}); !errors.Is(err, ErrNotContextRepo) {
		t.Errorf("log said %v", err)
	}
	if left, err := os.ReadDir(outside); err != nil || len(left) != 0 {
		t.Errorf("wrote outside: %v, %v", left, err)
	}
}
