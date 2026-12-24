package watch

import (
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// The limit of a delta cuts comments only. A merge, a new head, a failed check
// and a named check that passed are printed however many comments came with
// them, on that pull request or on one read before it: the snapshot is saved,
// so they never come again.
func TestPRDeltaNeverCutsWhatDecides(t *testing.T) {
	r := newPRRig(t)
	files := map[string]string{}
	for _, n := range []string{"1", "2", "3"} {
		r.fixture(n+"-view.json", view("OPEN", "aaaa1111ffff", statusCtx("build", "PENDING"), statusCtx("test", "PENDING")))
		files[n] = filepath.Join(r.dir, "comments-"+n+".json")
		writeLargeComments(t, files[n], 0, 2)
	}
	stream := commentsStream(files)
	if out, _, code := runPRWatch(t, r, "1 2", "pr-flood", 0, stream); code != 0 || !strings.Contains(out, "TICK no PR change") {
		t.Fatalf("baseline: exit %d %q", code, out)
	}
	writeLargeComments(t, files["1"], 0, 5002)
	r.fixture("1-view.json", view("MERGED", "bbbb2222ffff", statusCtx("build", "FAILURE"), statusCtx("test", "SUCCESS")))
	r.fixture("2-view.json", view("CLOSED", "cccc3333ffff", statusCtx("build", "ERROR"), statusCtx("test", "SUCCESS")))
	// The third is watched from now on, and merged already.
	r.fixture("3-view.json", view("MERGED", "dddd4444ffff"))
	out, _, code := runPRWatch(t, r, "1 2 3", "pr-flood", 0, stream)
	if code != 0 {
		t.Fatalf("exit %d", code)
	}
	lines := strings.Split(strings.TrimSpace(out), "\n")
	if want := []string{"PR 1 NEW state MERGED", "PR 1 NEW head bbbb2222"}; !slices.Equal(lines[:2], want) {
		t.Errorf("first lines %q, want %q", lines[:2], want)
	}
	for _, want := range []string{
		"PR 1 NEW check build=FAILURE", "PR 1 NEW check test=SUCCESS",
		"PR 2 NEW state CLOSED", "PR 2 NEW head cccc3333", "PR 2 NEW check build=ERROR", "PR 2 NEW check test=SUCCESS",
		"PR 3 NEW state MERGED",
	} {
		if !slices.Contains(lines, want) {
			t.Errorf("no line %q", want)
		}
	}
	_, markers := markerCounts(lines, []string{"1", "2", "3"})
	if markers["1"] != 1 || markers["2"] != 0 || markers["3"] != 0 {
		t.Errorf("markers by pull request: %v", markers)
	}
	if n := strings.Count(out, "PR 1 NEW comment "); n != deltaMaxLines {
		t.Errorf("%d comments, want %d", n, deltaMaxLines)
	}
	if out, _, _ := runPRWatch(t, r, "1 2 3", "pr-flood", 0, stream); !strings.Contains(out, "TICK no PR change") {
		t.Errorf("the next poll reports again: %q", out[:min(len(out), 200)])
	}
}
