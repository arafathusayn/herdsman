package message

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func diskStats(t *testing.T, dir string, keep func(string) bool) (int, int64) {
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
		if !keep(ent.Name()) {
			continue
		}
		if ent.IsDir() {
			err := filepath.WalkDir(filepath.Join(dir, ent.Name()), func(p string, d os.DirEntry, err error) error {
				if err != nil {
					return err
				}
				if d.Type().IsRegular() {
					info, err := d.Info()
					if err != nil {
						return err
					}
					bytes += info.Size()
				}
				return nil
			})
			if err != nil {
				t.Fatal(err)
			}
			count++
			continue
		}
		if !ent.Type().IsRegular() {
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

func TestAlertResolvedGrowsOnePerIncident(t *testing.T) {
	c := newCase(t, true)
	e := openEnv(t, c, nil)
	alertsDir := e.path("alerts")
	if err := os.MkdirAll(alertsDir, 0o700); err != nil {
		t.Fatal(err)
	}
	const cycles = 100
	prevFiles, prevBytes := 0, int64(0)
	kept := func(name string) bool { return strings.HasSuffix(name, ".resolved") }
	for i := range cycles {
		key := fmt.Sprintf("incident-%03d", i)
		payload := fmt.Sprintf("{\"key\":%q,\"detail\":\"stuck\"}\n", key)
		c.write(e.alert(key, ".pending"), payload)
		if err := e.resolveAlert(key); err != nil {
			t.Fatal(err)
		}
		files, bytes := diskStats(t, alertsDir, kept)
		if grew := files - prevFiles; grew > 1 || grew < 0 {
			t.Fatalf("cycle %d grew resolved files by %d, want <= 1", i, grew)
		}
		if grew := bytes - prevBytes; grew != int64(len(payload)) {
			t.Fatalf("cycle %d grew resolved bytes by %d, want %d", i, grew, len(payload))
		}
		prevFiles, prevBytes = files, bytes
	}
	if err := e.resolveAlert("incident-000"); err != nil {
		t.Fatal(err)
	}
	files, bytes := diskStats(t, alertsDir, kept)
	if files != prevFiles || bytes != prevBytes || files != cycles {
		t.Fatalf("repeated resolve changed resolved history: %d files %d bytes, want %d/%d", files, bytes, cycles, prevBytes)
	}
	entries, err := os.ReadDir(alertsDir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != cycles {
		t.Fatalf("alerts dir has %d entries, want %d: %v", len(entries), cycles, entries)
	}
	t.Logf("alert totals: %d resolved files, %d bytes over %d incidents", files, bytes, cycles)
}

func TestCardEventsGrowOnePerNewCard(t *testing.T) {
	c := newCase(t, true)
	panes := make([]string, 8)
	sessions := make([]string, 8)
	args := []string{"sender-pane", "sender-session", "receiver-pane", "receiver-session"}
	for i := range panes {
		panes[i] = fmt.Sprintf("card-pane-%d", i)
		sessions[i] = fmt.Sprintf("card-session-%d", i)
		args = append(args, panes[i], sessions[i])
	}
	c.setAgents(args...)
	c.relayBoundary()
	const cycles = 40
	firstBytes := int64(-1)
	prevFiles, prevBytes := 0, int64(0)
	for i := range cycles {
		pane := panes[i%len(panes)]
		session := sessions[i%len(panes)]
		c.ic.WriteJSON(c.in("watch-targets.json"), []any{map[string]any{
			"pane": pane, "session": map[string]any{"source": "hook", "agent": "claude", "kind": "id", "value": session},
		}})
		c.fx.SetScreen(pane, fmt.Sprintf("✦ Heads up · card-%02d\n", i))
		out, code := c.watch()
		if code != 0 {
			t.Fatalf("cycle %d watch exit %d: %s", i, code, out)
		}
		files, bytes := diskStats(t, c.in("card-events"), func(n string) bool { return strings.HasSuffix(n, ".json") })
		if grew := files - prevFiles; grew != 1 {
			t.Fatalf("cycle %d grew card-events files by %d, want 1", i, grew)
		}
		grew := bytes - prevBytes
		if firstBytes < 0 {
			firstBytes = grew
			if firstBytes <= 0 {
				t.Fatalf("first card event wrote %d bytes", firstBytes)
			}
		}
		if grew > firstBytes+16 || grew < firstBytes-16 {
			t.Fatalf("cycle %d grew card-events bytes by %d, want one record near %d", i, grew, firstBytes)
		}
		prevFiles, prevBytes = files, bytes
	}
	t.Logf("card-events totals: %d files, %d bytes over %d cycles", prevFiles, prevBytes, cycles)
}

func TestCardVisibleMarkersBounded(t *testing.T) {
	c := watchedCase(t)
	c.fx.SetScreen("receiver-pane", "✦ Heads up · a\n✦ Heads up · b\n✦ Heads up · c\n✦ Heads up · d\n")
	if out, code := c.watch(); code != 0 {
		t.Fatalf("initial watch exit %d: %s", code, out)
	}
	markers := func() (int, int64) {
		return diskStats(t, c.in("state"), func(n string) bool { return strings.HasPrefix(n, "card-visible-") })
	}
	files, bytes := markers()
	if files > 4 {
		t.Fatalf("four visible cards left %d markers", files)
	}
	for _, f := range globT(c.in("card-events"), "*.json") {
		if err := os.Remove(f); err != nil {
			t.Fatal(err)
		}
	}
	const cycles = 20
	for i := range cycles {
		card := fmt.Sprintf("✦ Heads up · one-%02d", i)
		c.fx.SetScreen("receiver-pane", card+"\n")
		if out, code := c.watch(); code != 0 {
			t.Fatalf("cycle %d watch exit %d: %s", i, code, out)
		}
		for _, f := range globT(c.in("card-events"), "*.json") {
			if err := os.Remove(f); err != nil {
				t.Fatal(err)
			}
		}
		files, bytes = markers()
		if files > 1 {
			t.Fatalf("cycle %d left %d card-visible markers for one visible card", i, files)
		}
		if bytes > int64(len(card)+1) || (files == 1 && bytes != int64(len(card)+1)) {
			t.Fatalf("cycle %d marker bytes = %d, card bytes = %d", i, bytes, len(card)+1)
		}
	}
	t.Logf("card-visible marker totals: %d file, %d bytes after %d cycles", files, bytes, cycles)
}

func TestIdsHistoryGrowsOneDirPerSend(t *testing.T) {
	c := newCase(t, true)
	const cycles = 100
	prevDirs, prevBytes := diskStats(t, c.in("ids"), func(n string) bool { return strings.HasPrefix(n, "m") })
	expected := int64(-1)
	for i := range cycles {
		c.mustRun("sender-pane", "send", A, O, c.base("body.txt"), "brief")
		dirs, bytes := diskStats(t, c.in("ids"), func(n string) bool { return strings.HasPrefix(n, "m") })
		if grew := dirs - prevDirs; grew != 1 {
			t.Fatalf("send %d grew ids history by %d dirs, want 1", i, grew)
		}
		grew := bytes - prevBytes
		if expected < 0 {
			expected = grew
		}
		if grew != expected {
			t.Fatalf("send %d grew ids bytes by %d, want one envelope size %d", i, grew, expected)
		}
		prevDirs, prevBytes = dirs, bytes
	}
	if prevDirs != cycles {
		t.Fatalf("ids history has %d dirs, want %d", prevDirs, cycles)
	}
	t.Logf("ids history totals: %d dirs, %d bytes over %d sends", prevDirs, prevBytes, cycles)
}

func TestAllocationMarksBounded(t *testing.T) {
	c := newCase(t, true)
	e := openEnv(t, c, nil)
	marks := func() (int, int64) {
		return diskStats(t, c.in("state", "allocations"), func(string) bool { return true })
	}
	const sentinel = "m999999999999"
	if err := e.markAllocation(sentinel); err != nil {
		t.Fatal(err)
	}
	cw := &courier{Env: e}
	const cycles = 100
	for i := range cycles {
		id := fmt.Sprintf("m%012d", i+1)
		if err := e.markAllocation(id); err != nil {
			t.Fatal(err)
		}
		c.write(c.in("ids", id, "terminal.json"), fmt.Sprintf("{\"id\":%q,\"state\":\"handled\"}\n", id))
		if err := cw.retireAbandoned(); err != nil {
			t.Fatal(err)
		}
		files, bytes := marks()
		if files != 1 || bytes != 0 {
			t.Fatalf("cycle %d allocation marks = %d files, %d bytes, want sentinel only", i, files, bytes)
		}
		if !inboxExists(c.in("state", "allocations", sentinel)) {
			t.Fatalf("cycle %d dropped the active sentinel mark", i)
		}
	}
	files, bytes := marks()
	t.Logf("allocation mark totals: %d active mark, %d bytes over %d cycles", files, bytes, cycles)
}

func TestRingMarkersBounded(t *testing.T) {
	c := newCase(t, true)
	e := openEnv(t, c, nil)
	cw := &courier{Env: e}
	stateDir := c.in("state")
	fresh := filepath.Join(stateDir, "ring-fresh")
	c.write(fresh, "m000000000001")
	now := c.now
	if err := os.Chtimes(fresh, now, now); err != nil {
		t.Fatal(err)
	}
	rings := func() (int, int64) {
		return diskStats(t, stateDir, func(n string) bool { return strings.HasPrefix(n, "ring-") })
	}
	const cycles = 100
	for i := range cycles {
		p := filepath.Join(stateDir, fmt.Sprintf("ring-old-%03d", i))
		c.write(p, "m000000000002")
		past := now.Add(-2 * time.Hour)
		if err := os.Chtimes(p, past, past); err != nil {
			t.Fatal(err)
		}
		if err := cw.pruneRings(); err != nil {
			t.Fatal(err)
		}
		files, bytes := rings()
		if files != 1 || bytes != int64(len("m000000000001")) {
			t.Fatalf("cycle %d ring markers = %d files, %d bytes, want the fresh sentinel only", i, files, bytes)
		}
	}
	files, bytes := rings()
	t.Logf("ring marker totals: %d bounded marker, %d bytes after pruning %d aged markers", files, bytes, cycles)
}

func inboxExists(p string) bool {
	info, err := os.Lstat(p)
	return err == nil && info.Mode().IsRegular()
}
