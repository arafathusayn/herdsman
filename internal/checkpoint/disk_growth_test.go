package checkpoint

import (
	"bufio"
	"context"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/arafathusayn/herdsman/internal/herdr"
)

func checkpointLogStats(t *testing.T, dir, logPath string) ([]string, int, int64) {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	names := make([]string, 0, len(entries))
	for _, ent := range entries {
		names = append(names, ent.Name())
	}
	f, err := os.Open(logPath)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 4<<10), 1<<20)
	lines := 0
	for sc.Scan() {
		lines++
	}
	if err := sc.Err(); err != nil {
		t.Fatal(err)
	}
	info, err := f.Stat()
	if err != nil {
		t.Fatal(err)
	}
	return names, lines, info.Size()
}

func TestCheckpointerLogGrowsFixedLinesPerCycle(t *testing.T) {
	r := newRig(t)
	r.agent("w9:p9", "claude", "id", "fake")
	home := filepath.Join(r.dir, "home")
	transcript := filepath.Join(home, ".claude/projects/p/fake.jsonl")
	usage(t, transcript, 10)
	logDir := filepath.Join(r.dir, "logs")
	if err := os.MkdirAll(logDir, 0o700); err != nil {
		t.Fatal(err)
	}
	logPath := filepath.Join(logDir, "checkpointer.log")
	cfg := r.config(home, map[string]string{"LOG": logPath, "LIMIT": "250000"})
	now := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	cp := &Checkpointer{Config: cfg, Client: herdr.New(r.srv.Socket), Stdout: io.Discard, Stderr: io.Discard,
		Now:   func() time.Time { return now },
		Sleep: func(time.Duration) {},
		Wait: func(_ context.Context, _ string, want []herdr.Status, _ time.Duration) (herdr.Status, error) {
			return want[0], nil
		},
		Prompt: func(context.Context, string, string) error { return nil }}
	ctx := context.Background()
	cycle := func(i int) int {
		t.Helper()
		if code := cp.Cycle(ctx, transcript); code != 0 {
			t.Fatalf("cycle %d exit %d", i, code)
		}
		return 0
	}
	cycle(0)
	names, lines, bytes := checkpointLogStats(t, logDir, logPath)
	if lines != 2 {
		b, _ := os.ReadFile(logPath)
		t.Fatalf("first cycle wrote %d log lines, want 2: %q", lines, b)
	}
	if len(names) != 1 || names[0] != "checkpointer.log" {
		t.Fatalf("log dir files after first cycle: %v", names)
	}
	firstBytes := bytes
	content, _ := os.ReadFile(logPath)
	if !strings.Contains(string(content), "03:04:05 sending memory checkpoint\n") ||
		!strings.Contains(string(content), "03:04:05 memory checkpoint done; context=10\n") {
		t.Fatalf("unexpected first cycle log: %q", content)
	}
	prevLines, prevBytes := lines, bytes
	for i := 1; i < 1000; i++ {
		cycle(i)
		names, lines, bytes = checkpointLogStats(t, logDir, logPath)
		if len(names) != 1 || names[0] != "checkpointer.log" {
			t.Fatalf("cycle %d log dir files: %v", i, names)
		}
		if lines-prevLines != 2 {
			t.Fatalf("cycle %d added %d log lines, want 2", i, lines-prevLines)
		}
		if bytes-prevBytes != firstBytes {
			t.Fatalf("cycle %d added %d log bytes, want %d", i, bytes-prevBytes, firstBytes)
		}
		prevLines, prevBytes = lines, bytes
	}
	if prevLines != 2000 || prevBytes != 1000*firstBytes {
		t.Fatalf("log totals: %d lines, %d bytes, want 2000 and %d", prevLines, prevBytes, 1000*firstBytes)
	}
	t.Logf("checkpointer log totals: %d files, %d lines, %d bytes over 1000 cycles", len(names), prevLines, prevBytes)
}
