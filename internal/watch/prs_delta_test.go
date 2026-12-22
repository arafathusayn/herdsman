package watch

import (
	"bufio"
	"bytes"
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func writeLargeComments(t *testing.T, path string, start, count int) {
	t.Helper()
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	w := bufio.NewWriterSize(f, 1<<16)
	if _, err := w.WriteString("["); err != nil {
		t.Fatal(err)
	}
	for i := range count {
		if i > 0 {
			if err := w.WriteByte(','); err != nil {
				t.Fatal(err)
			}
		}
		if _, err := fmt.Fprintf(w, `{"id":%d,"user":{"login":"u%d"}}`, start+i, (start+i)%97); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := w.WriteString("]"); err != nil {
		t.Fatal(err)
	}
	if err := w.Flush(); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
}

func commentsStream(files map[string]string) func(context.Context, []string, func(io.Reader) error, ...string) error {
	return func(_ context.Context, _ []string, read func(io.Reader) error, args ...string) error {
		if len(args) >= 2 && strings.HasPrefix(args[1], "repos/org/repo/issues/") {
			parts := strings.Split(args[1], "/")
			if len(parts) > 4 {
				if path := files[parts[4]]; path != "" {
					f, err := os.Open(path)
					if err != nil {
						return err
					}
					defer f.Close()
					return read(f)
				}
			}
		}
		return read(strings.NewReader("[]"))
	}
}

func runPRWatch(t *testing.T, r *prRig, prs, stateDir string, deadline int, stream func(context.Context, []string, func(io.Reader) error, ...string) error) (string, string, int) {
	t.Helper()
	var stdout, stderr bytes.Buffer
	env := map[string]string{"HERDSMAN_PRS": prs, "HERDSMAN_REPO": "org/repo", "HERDSMAN_PR_STATE": filepath.Join(r.dir, stateDir),
		"HERDSMAN_PR_DEADLINE": fmt.Sprint(deadline), "HERDSMAN_PR_INTERVAL": "1"}
	r.gh.err = &stderr
	now := time.Now()
	d := Deps{Stdout: &stdout, Stderr: &stderr, Gh: r.gh.run, GhStream: stream, Now: func() time.Time { return now },
		Sleep: func(dd time.Duration) bool { now = now.Add(dd); return true }}
	code := PRs(context.Background(), func(k string) (string, bool) { v, ok := env[k]; return v, ok }, d)
	return stdout.String(), stderr.String(), code
}

func watchLiveHeap() uint64 {
	runtime.GC()
	runtime.GC()
	var m runtime.MemStats
	runtime.ReadMemStats(&m)
	return m.HeapAlloc
}

func countFileLines(t *testing.T, path string) int {
	t.Helper()
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 4<<10), 1<<20)
	n := 0
	for sc.Scan() {
		n++
	}
	if err := sc.Err(); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestAddedSinceCapsLinesAndBytes(t *testing.T) {
	dir := t.TempDir()
	write := func(name, s string) string {
		t.Helper()
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte(s), 0o644); err != nil {
			t.Fatal(err)
		}
		return p
	}
	old := write("old-lines.txt", "a\n")
	next := filepath.Join(dir, "next-lines.txt")
	f, err := os.Create(next)
	if err != nil {
		t.Fatal(err)
	}
	w := bufio.NewWriterSize(f, 1<<16)
	if _, err := w.WriteString("a\n"); err != nil {
		t.Fatal(err)
	}
	for i := 1; i <= 100000; i++ {
		if _, err := fmt.Fprintf(w, "comment %06d u1\n", i); err != nil {
			t.Fatal(err)
		}
	}
	if err := w.Flush(); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	got, err := addedSince(old, next)
	if err != nil {
		t.Fatal(err)
	}
	if len(got.lines) != 4096 || !got.truncated || got.reason != "4096 lines" {
		t.Fatalf("100k added lines: %d lines, truncated=%v reason=%q", len(got.lines), got.truncated, got.reason)
	}
	if got.lines[0] != "comment 000001 u1" || got.lines[4095] != "comment 004096 u1" {
		t.Fatalf("kept lines %q .. %q", got.lines[0], got.lines[4095])
	}

	oldBytes := write("old-bytes.txt", "a\n")
	nextBytes := filepath.Join(dir, "next-bytes.txt")
	f, err = os.Create(nextBytes)
	if err != nil {
		t.Fatal(err)
	}
	w = bufio.NewWriterSize(f, 1<<16)
	if _, err := w.WriteString("a\n"); err != nil {
		t.Fatal(err)
	}
	pad := strings.Repeat("x", 900000-20)
	for i := range 5 {
		if _, err := fmt.Fprintf(w, "comment %d %s\n", i, pad); err != nil {
			t.Fatal(err)
		}
	}
	if err := w.Flush(); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	gotBytes, err := addedSince(oldBytes, nextBytes)
	if err != nil {
		t.Fatal(err)
	}
	if len(gotBytes.lines) != 4 || !gotBytes.truncated || gotBytes.reason != "4 MiB" {
		t.Fatalf("byte cap: %d lines, truncated=%v reason=%q", len(gotBytes.lines), gotBytes.truncated, gotBytes.reason)
	}

	oldSame := write("old-same.txt", "comment 1 u\ncomment 2 u\n")
	nextSame := write("next-same.txt", "comment 1 u\ncomment 2 u\n")
	same, err := addedSince(oldSame, nextSame)
	if err != nil || len(same.lines) != 0 || same.truncated {
		t.Fatalf("unchanged: %+v %v", same, err)
	}

	oldUnsorted := write("old-unsorted.txt", "b\na\n")
	nextSorted := write("next-sorted.txt", "a\nb\nc\n")
	unsorted, err := addedSince(oldUnsorted, nextSorted)
	if err != nil || len(unsorted.lines) != 1 || unsorted.lines[0] != "c" || unsorted.truncated {
		t.Fatalf("unsorted fallback: %+v %v", unsorted, err)
	}
	if readAll(oldUnsorted) != "a\nb\n" {
		t.Fatalf("unsorted snapshot after fallback: %q", readAll(oldUnsorted))
	}
}

func markerCounts(lines []string, prs []string) (map[string]int, map[string]int) {
	newLines := map[string]int{}
	markers := map[string]int{}
	for _, l := range lines {
		for _, n := range prs {
			if strings.HasPrefix(l, "PR "+n+" NEW ") {
				newLines[n]++
			}
			if strings.HasPrefix(l, "PR #"+n+" delta truncated after ") {
				markers[n]++
			}
		}
	}
	return newLines, markers
}

func TestPRDeltaCapOutputAndBaseline(t *testing.T) {
	r := newPRRig(t)
	r.fixture("7-view.json", view("OPEN", "abcd1234ffff"))
	comments := filepath.Join(r.dir, "comments-7.json")
	writeLargeComments(t, comments, 0, 0)
	stream := commentsStream(map[string]string{"7": comments})
	out, _, code := runPRWatch(t, r, "7", "pr-delta", 0, stream)
	if code != 0 || !strings.Contains(out, "TICK no PR change") {
		t.Fatalf("baseline: exit %d %q", code, out)
	}

	writeLargeComments(t, comments, 1, 100000)
	r.gh.calls = nil
	heapBefore := watchLiveHeap()
	out, _, code = runPRWatch(t, r, "7", "pr-delta", 0, stream)
	heapAfter := watchLiveHeap()
	if code != 0 {
		t.Fatalf("large delta exit %d", code)
	}
	lines := strings.Split(strings.TrimSpace(out), "\n")
	newLines, markers := markerCounts(lines, []string{"7"})
	if newLines["7"] != 4096 {
		t.Fatalf("printed %d NEW lines, want 4096", newLines["7"])
	}
	if markers["7"] != 1 {
		t.Fatalf("printed %d truncation markers, want 1: %q", markers["7"], out)
	}
	if !strings.Contains(out, "\nPR #7 delta truncated after 4096 lines\n") {
		t.Fatalf("missing truncation line: %q", out[len(out)-100:])
	}
	if strings.Contains(out, "TICK") {
		t.Fatalf("large delta also printed TICK: %q", out[len(out)-100:])
	}
	saved := filepath.Join(r.dir, "pr-delta", "pr-7.txt")
	if got := countFileLines(t, saved); got != 100002 {
		t.Fatalf("saved baseline has %d lines, want 100002", got)
	}
	if grown := int64(heapAfter) - int64(heapBefore); grown > 2<<20 {
		t.Fatalf("live heap grew %d bytes over the large delta", grown)
	}

	out = ""
	r.gh.calls = nil
	flatBefore := watchLiveHeap()
	next, _, code := runPRWatch(t, r, "7", "pr-delta", 0, stream)
	flatAfter := watchLiveHeap()
	if code != 0 || !strings.Contains(next, "TICK no PR change") || strings.Contains(next, "delta truncated") || strings.Contains(next, "PR 7 NEW") {
		t.Fatalf("repeat poll: exit %d %q", code, next)
	}
	if grown := int64(flatAfter) - int64(flatBefore); grown > 2<<20 {
		t.Fatalf("live heap grew %d bytes on the repeat poll", grown)
	}
}

func TestPRDeltaMarkerOnErrorExit(t *testing.T) {
	r := newPRRig(t)
	r.fixture("1-view.json", view("OPEN", "abcd1234ffff"))
	r.touch("2-fail")
	comments := filepath.Join(r.dir, "comments-1.json")
	writeLargeComments(t, comments, 0, 0)
	stream := commentsStream(map[string]string{"1": comments})
	var stdout, stderr bytes.Buffer
	env := map[string]string{"HERDSMAN_PRS": "1 2", "HERDSMAN_REPO": "org/repo", "HERDSMAN_PR_STATE": filepath.Join(r.dir, "pr-error"),
		"HERDSMAN_PR_DEADLINE": "10", "HERDSMAN_PR_INTERVAL": "1"}
	r.gh.err = &stderr
	now := time.Now()
	sleeps := 0
	d := Deps{Stdout: &stdout, Stderr: &stderr, Gh: r.gh.run, GhStream: stream, Now: func() time.Time { return now },
		Sleep: func(dd time.Duration) bool {
			now = now.Add(dd)
			sleeps++
			if sleeps == 2 {
				writeLargeComments(t, comments, 1, 5000)
			}
			return true
		}}
	code := PRs(context.Background(), func(k string) (string, bool) { v, ok := env[k]; return v, ok }, d)
	out := stdout.String()
	if code != 1 {
		t.Fatalf("exit %d, want 1: %q", code, out)
	}
	marker := "PR #1 delta truncated after 4096 lines"
	markerAt := strings.Index(out, marker)
	errorAt := strings.Index(out, "PR-WATCH-ERROR PR 2 could not be read")
	if markerAt < 0 {
		t.Fatalf("missing truncation marker on error exit: %q", out)
	}
	if errorAt < 0 {
		t.Fatalf("missing PR-WATCH-ERROR line: %q", out)
	}
	if markerAt > errorAt {
		t.Fatalf("truncation marker printed after PR-WATCH-ERROR: marker %d error %d", markerAt, errorAt)
	}
	if strings.Count(out, marker) != 1 {
		t.Fatalf("printed %d truncation markers, want 1", strings.Count(out, marker))
	}
}

func TestPRDeltaEventsCapAcrossPRs(t *testing.T) {
	r := newPRRig(t)
	prs := []string{"1", "2", "3"}
	files := map[string]string{}
	for i, n := range prs {
		r.fixture(n+"-view.json", view("OPEN", fmt.Sprintf("aaaaaaaa%d", i)))
		p := filepath.Join(r.dir, "comments-"+n+".json")
		files[n] = p
		writeLargeComments(t, p, 0, 0)
	}
	stream := commentsStream(files)
	out, _, code := runPRWatch(t, r, strings.Join(prs, " "), "pr-multi", 0, stream)
	if code != 0 || !strings.Contains(out, "TICK no PR change") {
		t.Fatalf("baseline: exit %d %q", code, out)
	}
	for i, n := range prs {
		writeLargeComments(t, files[n], (i+1)*1000000, 2000)
	}
	out, _, code = runPRWatch(t, r, strings.Join(prs, " "), "pr-multi", 0, stream)
	if code != 0 {
		t.Fatalf("multi exit %d", code)
	}
	newLines, markers := markerCounts(strings.Split(strings.TrimSpace(out), "\n"), prs)
	if newLines["1"] != 2000 || newLines["2"] != 2000 || newLines["3"] != 96 {
		t.Fatalf("NEW lines by PR: %v", newLines)
	}
	if markers["1"] != 0 || markers["2"] != 0 || markers["3"] != 1 {
		t.Fatalf("markers by PR: %v", markers)
	}
	if strings.Count(out, "PR #3 delta truncated after 4096 lines") != 1 {
		t.Fatalf("marker line: %q", out)
	}
	for _, n := range prs {
		if got := countFileLines(t, filepath.Join(r.dir, "pr-multi", "pr-"+n+".txt")); got != 2002 {
			t.Fatalf("baseline %s has %d lines, want 2002", n, got)
		}
	}

	r2 := newPRRig(t)
	two := []string{"4", "5"}
	twoFiles := map[string]string{}
	for i, n := range two {
		r2.fixture(n+"-view.json", view("OPEN", fmt.Sprintf("bbbbbbbb%d", i)))
		p := filepath.Join(r2.dir, "comments-"+n+".json")
		twoFiles[n] = p
		writeLargeComments(t, p, 0, 0)
	}
	stream2 := commentsStream(twoFiles)
	if out, _, code := runPRWatch(t, r2, strings.Join(two, " "), "pr-dup", 0, stream2); code != 0 {
		t.Fatalf("baseline2: exit %d %q", code, out)
	}
	writeLargeComments(t, twoFiles["4"], 4000000, 4000)
	writeLargeComments(t, twoFiles["5"], 5000000, 5000)
	out, _, code = runPRWatch(t, r2, strings.Join(two, " "), "pr-dup", 0, stream2)
	if code != 0 {
		t.Fatalf("dup exit %d", code)
	}
	newLines2, markers2 := markerCounts(strings.Split(strings.TrimSpace(out), "\n"), two)
	if newLines2["4"] != 4000 || newLines2["5"] != 96 {
		t.Fatalf("NEW lines by PR: %v", newLines2)
	}
	if markers2["4"] != 0 || markers2["5"] != 1 {
		t.Fatalf("markers by PR: %v", markers2)
	}
	for _, n := range two {
		want := 4002
		if n == "5" {
			want = 5002
		}
		if got := countFileLines(t, filepath.Join(r2.dir, "pr-dup", "pr-"+n+".txt")); got != want {
			t.Fatalf("baseline %s has %d lines, want %d", n, got, want)
		}
	}
}
