package watch

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func seenStateStats(t *testing.T, dir string) (int, int64) {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		if os.IsNotExist(err) {
			return 0, 0
		}
		t.Fatal(err)
	}
	count, bytes := 0, int64(0)
	for _, ent := range entries {
		if !ent.Type().IsRegular() || !strings.HasPrefix(ent.Name(), "seen-") {
			continue
		}
		info, err := ent.Info()
		if err != nil {
			t.Fatal(err)
		}
		count++
		bytes += info.Size()
	}
	return count, bytes
}

func TestSeenStateGrowsOneFilePerReview(t *testing.T) {
	const cycles = 50
	t.Run("reviewer", func(t *testing.T) {
		h := newHarness(t)
		reports := h.env["HERDSMAN_REPORTS"]
		state := filepath.Join(h.dir, "state-reviewer")
		h.screen("w9:p3", "· Incubating… (10s · thinking with xhigh effort)\n")
		h.file(filepath.Join(reports, "review-000.md"), "VERDICT: pass\n")
		clock := time.Now()
		prevFiles, prevBytes := 0, int64(0)
		pass := 0
		d := Deps{Client: h.client, Now: func() time.Time { return clock }, Stdout: io.Discard, Stderr: io.Discard,
			Sleep: func(dd time.Duration) bool {
				clock = clock.Add(dd)
				files, bytes := seenStateStats(t, state)
				if grew := files - prevFiles; grew > 1 {
					t.Errorf("reviewer pass %d grew seen files by %d, want <= 1", pass, grew)
				}
				if grew := bytes - prevBytes; grew != 0 {
					t.Errorf("reviewer pass %d grew seen bytes by %d, want 0", pass, grew)
				}
				prevFiles, prevBytes = files, bytes
				pass++
				if pass > cycles {
					return false
				}
				h.file(filepath.Join(reports, fmt.Sprintf("review-%03d.md", pass)), "VERDICT: pass\n")
				return true
			}}
		env := func(k string) (string, bool) {
			if k == "HERDSMAN_STATE" {
				return state, true
			}
			v, ok := h.env[k]
			return v, ok
		}
		if code := Reviewer(context.Background(), env, d); code != 0 {
			t.Fatalf("reviewer exit %d", code)
		}
		files, bytes := seenStateStats(t, state)
		if files != cycles+1 {
			t.Fatalf("reviewer seen files = %d, want %d", files, cycles+1)
		}
		t.Logf("reviewer totals: %d seen files, %d bytes over %d cycles", files, bytes, cycles)
	})
	t.Run("wait", func(t *testing.T) {
		h := newHarness(t)
		reports := h.env["HERDSMAN_REPORTS"]
		state := filepath.Join(h.dir, "state-wait")
		prevFiles, prevBytes := 0, int64(0)
		for i := range cycles {
			h.file(filepath.Join(reports, fmt.Sprintf("review-w-%03d.md", i)), "VERDICT: pass\n")
			out, code := h.run(Wait, "DEADLINE", "0", "POLL", "1", "HERDSMAN_STATE", state,
				"HERDSMAN_IMPLEMENTERS", "", "HERDSMAN_REVIEWERS", "rv-1:w2:pR")
			if code != 0 {
				t.Fatalf("wait cycle %d exit %d %q", i, code, out)
			}
			files, bytes := seenStateStats(t, state)
			if grew := files - prevFiles; grew > 1 || grew < 0 {
				t.Fatalf("wait cycle %d grew seen files by %d, want <= 1", i, grew)
			}
			if grew := bytes - prevBytes; grew != 0 {
				t.Fatalf("wait cycle %d grew seen bytes by %d, want 0", i, grew)
			}
			prevFiles, prevBytes = files, bytes
		}
		files, bytes := seenStateStats(t, state)
		if files != cycles {
			t.Fatalf("wait seen files = %d, want %d", files, cycles)
		}
		t.Logf("wait totals: %d seen files, %d bytes over %d cycles", files, bytes, cycles)
	})
}
