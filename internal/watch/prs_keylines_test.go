package watch

import (
	"path/filepath"
	"strings"
	"testing"
)

func TestPRDeltaFloodDoesNotHideMerge(t *testing.T) {
	r := newPRRig(t)
	r.fixture("7-view.json", view("OPEN", "abcd1234ffff"))
	comments := filepath.Join(r.dir, "comments-7.json")
	writeLargeComments(t, comments, 0, 0)
	stream := commentsStream(map[string]string{"7": comments})
	if out, _, code := runPRWatch(t, r, "7", "pr-flood-merge", 0, stream); code != 0 || !strings.Contains(out, "TICK no PR change") {
		t.Fatalf("baseline: exit %d %q", code, out)
	}
	writeLargeComments(t, comments, 1, 5000)
	r.fixture("7-view.json", view("MERGED", "eeee5678ffff"))
	out, _, code := runPRWatch(t, r, "7", "pr-flood-merge", 0, stream)
	if code != 0 {
		t.Fatalf("merge exit %d", code)
	}
	lines := strings.Split(strings.TrimSpace(out), "\n")
	newLines, markers := markerCounts(lines, []string{"7"})
	if newLines["7"] != 4098 {
		t.Fatalf("printed %d NEW lines, want 4096 comments and state and head", newLines["7"])
	}
	if markers["7"] != 1 || !strings.Contains(out, "PR #7 delta truncated after 4096 lines") {
		t.Fatalf("truncation marker: %q", out)
	}
	if got := strings.Count(out, "PR 7 NEW comment "); got != 4096 {
		t.Fatalf("printed %d comment lines, want 4096", got)
	}
	headAt := strings.Index(out, "\nPR 7 NEW head eeee5678\n")
	stateAt := strings.Index(out, "\nPR 7 NEW state MERGED\n")
	if headAt < 0 || stateAt < 0 {
		t.Fatalf("merge or head hidden: %q", out)
	}
	if stateAt < headAt {
		t.Fatalf("printed order changed: head %d state %d", headAt, stateAt)
	}
	next, _, code := runPRWatch(t, r, "7", "pr-flood-merge", 0, stream)
	if code != 0 || !strings.Contains(next, "TICK no PR change") || strings.Contains(next, "MERGED") || strings.Contains(next, "eeee5678") {
		t.Fatalf("repeat poll: exit %d %q", code, next)
	}
}

func TestPRDeltaFloodDoesNotHideMergeOnNextPR(t *testing.T) {
	r := newPRRig(t)
	prs := []string{"1", "2"}
	files := map[string]string{}
	for _, n := range prs {
		head := "aaaa1111"
		if n == "2" {
			head = "bbbb2222"
		}
		r.fixture(n+"-view.json", view("OPEN", head))
		files[n] = filepath.Join(r.dir, "comments-"+n+".json")
		writeLargeComments(t, files[n], 0, 0)
	}
	stream := commentsStream(files)
	if out, _, code := runPRWatch(t, r, "1 2", "pr-flood-next", 0, stream); code != 0 || !strings.Contains(out, "TICK no PR change") {
		t.Fatalf("baseline: exit %d %q", code, out)
	}
	writeLargeComments(t, files["1"], 1, 5000)
	r.fixture("2-view.json", view("MERGED", "bbbb2222"))
	out, _, code := runPRWatch(t, r, "1 2", "pr-flood-next", 0, stream)
	if code != 0 {
		t.Fatalf("merge exit %d", code)
	}
	if got := strings.Count(out, "PR 1 NEW comment "); got != 4096 {
		t.Fatalf("printed %d comment lines, want 4096", got)
	}
	if !strings.Contains(out, "\nPR 2 NEW state MERGED\n") {
		t.Fatalf("merge on the next pull request hidden: %q", out)
	}
	if strings.Contains(out, "PR #2 delta truncated") {
		t.Fatalf("the merge on the next pull request was marked cut: %q", out)
	}
	if !strings.Contains(out, "PR #1 delta truncated after 4096 lines") {
		t.Fatalf("missing marker for the flooded pull request: %q", out)
	}
	if newLines, _ := markerCounts(strings.Split(strings.TrimSpace(out), "\n"), prs); newLines["2"] != 1 {
		t.Fatalf("printed %d NEW lines for the second pull request, want 1", newLines["2"])
	}
}

func TestPRDeltaFloodDoesNotHideNewHead(t *testing.T) {
	t.Run("same pull request", func(t *testing.T) {
		r := newPRRig(t)
		r.fixture("7-view.json", view("OPEN", "abcd1234ffff"))
		comments := filepath.Join(r.dir, "comments-7.json")
		writeLargeComments(t, comments, 0, 0)
		stream := commentsStream(map[string]string{"7": comments})
		if out, _, code := runPRWatch(t, r, "7", "pr-flood-head", 0, stream); code != 0 || !strings.Contains(out, "TICK no PR change") {
			t.Fatalf("baseline: exit %d %q", code, out)
		}
		writeLargeComments(t, comments, 1, 5000)
		r.fixture("7-view.json", view("OPEN", "12345678ffff"))
		out, _, code := runPRWatch(t, r, "7", "pr-flood-head", 0, stream)
		if code != 0 {
			t.Fatalf("head exit %d", code)
		}
		if got := strings.Count(out, "PR 7 NEW comment "); got != 4096 {
			t.Fatalf("printed %d comment lines, want 4096", got)
		}
		if !strings.Contains(out, "\nPR 7 NEW head 12345678\n") {
			t.Fatalf("new head hidden: %q", out)
		}
		if !strings.Contains(out, "PR #7 delta truncated after 4096 lines") {
			t.Fatalf("missing marker: %q", out)
		}
	})
	t.Run("next pull request", func(t *testing.T) {
		r := newPRRig(t)
		files := map[string]string{}
		for _, n := range []string{"1", "2"} {
			r.fixture(n+"-view.json", view("OPEN", "aaaa1111"))
			files[n] = filepath.Join(r.dir, "comments-"+n+".json")
			writeLargeComments(t, files[n], 0, 0)
		}
		stream := commentsStream(files)
		if out, _, code := runPRWatch(t, r, "1 2", "pr-flood-head-next", 0, stream); code != 0 || !strings.Contains(out, "TICK no PR change") {
			t.Fatalf("baseline: exit %d %q", code, out)
		}
		writeLargeComments(t, files["1"], 1, 5000)
		r.fixture("2-view.json", view("OPEN", "bbbb2222"))
		out, _, code := runPRWatch(t, r, "1 2", "pr-flood-head-next", 0, stream)
		if code != 0 {
			t.Fatalf("head exit %d", code)
		}
		if !strings.Contains(out, "\nPR 2 NEW head bbbb2222\n") {
			t.Fatalf("new head on the next pull request hidden: %q", out)
		}
		if strings.Contains(out, "PR #2 delta truncated") {
			t.Fatalf("the head on the next pull request was marked cut: %q", out)
		}
	})
}

func TestPRDeltaFloodDoesNotHideBaselineMerge(t *testing.T) {
	r := newPRRig(t)
	comments := filepath.Join(r.dir, "comments-1.json")
	writeLargeComments(t, comments, 0, 0)
	stream := commentsStream(map[string]string{"1": comments})
	r.fixture("1-view.json", view("OPEN", "aaaa1111"))
	if out, _, code := runPRWatch(t, r, "1", "pr-flood-baseline", 0, stream); code != 0 || !strings.Contains(out, "TICK no PR change") {
		t.Fatalf("baseline: exit %d %q", code, out)
	}
	writeLargeComments(t, comments, 1, 5000)
	r.fixture("2-view.json", view("MERGED", "bbbb2222"))
	out, _, code := runPRWatch(t, r, "1 2", "pr-flood-baseline", 0, stream)
	if code != 0 {
		t.Fatalf("merge exit %d", code)
	}
	if got := strings.Count(out, "PR 1 NEW comment "); got != 4096 {
		t.Fatalf("printed %d comment lines, want 4096", got)
	}
	if !strings.Contains(out, "\nPR 2 NEW state MERGED\n") {
		t.Fatalf("baseline MERGED line hidden by the flood: %q", out)
	}
	if strings.Contains(out, "PR #2 delta truncated") {
		t.Fatalf("the baseline MERGED line was marked cut: %q", out)
	}
	if !strings.Contains(out, "PR #1 delta truncated after 4096 lines") {
		t.Fatalf("missing marker for the flooded pull request: %q", out)
	}
}

func TestDeltaStateAndHeadExemptionIsBoundedAndClassified(t *testing.T) {
	if got := str("u\nstate MERGED\r\n"); strings.ContainsAny(got, "\r\n") {
		t.Errorf("a GitHub value kept a line break: %q", got)
	}

	var d delta
	for i := 0; i < deltaMaxLines; i++ {
		if !d.add("PR 1 NEW comment " + strings.Repeat("x", 1) + " u") {
			t.Fatalf("comment %d refused", i)
		}
	}
	if !d.add("PR 1 NEW state MERGED") {
		t.Fatal("state line was cut")
	}
	if !d.add("PR 1 NEW head abcd1234") {
		t.Fatal("head line was cut")
	}
	if d.truncated {
		t.Fatal("two exempt lines set the truncation flag")
	}
	if d.add("PR 1 NEW state CLOSED") {
		t.Fatal("a third exempt line passed the bound")
	}
	if !d.truncated || d.reason != deltaLines {
		t.Fatalf("over the bound: truncated=%v reason=%q", d.truncated, d.reason)
	}
	if len(d.lines) != deltaMaxLines+2 {
		t.Fatalf("kept %d lines, want %d comments and two key lines", len(d.lines), deltaMaxLines+2)
	}

	var same delta
	if !same.add("state OPEN") || !same.add("head abcd1234") {
		t.Fatal("snapshot state and head lines were not exempt")
	}
	var spoof delta
	for i := 0; i < deltaMaxLines; i++ {
		if !spoof.add("PR 1 NEW comment " + strings.Repeat("x", 1) + " u") {
			t.Fatalf("spoof comment %d refused", i)
		}
	}
	if spoof.add("PR 1 NEW comment 1 state MERGED") {
		t.Fatal("a comment carrying state text passed the limit")
	}
	if !spoof.truncated {
		t.Fatal("a non-key line after the limit did not mark truncation")
	}
}
