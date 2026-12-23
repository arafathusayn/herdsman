package store

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

func storeFileStats(t *testing.T, dbPath string) (map[string]int64, int64) {
	t.Helper()
	dir := filepath.Dir(dbPath)
	base := filepath.Base(dbPath)
	allowed := map[string]bool{base: true, base + "-wal": true, base + "-shm": true}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	files := map[string]int64{}
	var total int64
	for _, ent := range entries {
		name := ent.Name()
		if !allowed[name] {
			t.Fatalf("unexpected file in notice DB folder: %q", name)
		}
		if !ent.Type().IsRegular() {
			t.Fatalf("notice DB side file %q is not regular", name)
		}
		info, err := ent.Info()
		if err != nil {
			t.Fatal(err)
		}
		files[name] = info.Size()
		total += info.Size()
	}
	if _, ok := files[base]; !ok {
		t.Fatalf("notice DB %q is missing; files: %v", base, files)
	}
	return files, total
}

func TestNoticeRowsGrowOnePerNewNotice(t *testing.T) {
	dbPath := filepath.Join(dir(t), "notices.db")
	c, err := Open(dbPath, Writer, KindAccount)
	if err != nil {
		t.Fatal(err)
	}
	closed := false
	t.Cleanup(func() {
		if !closed {
			_ = c.Close()
		}
	})
	stats := func() (int64, int64) {
		t.Helper()
		var rows, docBytes int64
		if err := c.Query("SELECT count(*), coalesce(sum(length(doc)),0) FROM notices", nil, func(r Row) error {
			rows, docBytes = r.Int64(0), r.Int64(1)
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		return rows, docBytes
	}
	const cycles = 100
	prevRows, prevDoc := stats()
	for i := range cycles {
		id := fmt.Sprintf("n%012d", i+1)
		doc := fmt.Sprintf("{\"schema_version\":1,\"id\":%q,\"content\":\"payload\"}", id)
		row := NoticeRow{ID: id, Key: "k-" + id, Execution: "exec-1", Repo: "/r", Route: "r",
			Seq: int64(i + 1), Kind: "brief", State: "issued", Doc: doc}
		if err := PutNotice(c, row); err != nil {
			t.Fatal(err)
		}
		rows, docBytes := stats()
		if grew := rows - prevRows; grew != 1 {
			t.Fatalf("cycle %d grew notice rows by %d, want 1", i, grew)
		}
		if grew := docBytes - prevDoc; grew != int64(len(doc)) {
			t.Fatalf("cycle %d grew notice doc bytes by %d, want %d", i, grew, len(doc))
		}
		if _, total := storeFileStats(t, dbPath); total <= 0 {
			t.Fatalf("cycle %d notice DB/WAL files are empty", i)
		}
		prevRows, prevDoc = rows, docBytes
	}
	first := NoticeRow{ID: "n000000000001", Key: "k-n000000000001", Execution: "exec-1", Repo: "/r", Route: "r",
		Seq: 1, Kind: "brief", State: "issued", Doc: "{\"schema_version\":1,\"id\":\"n000000000001\",\"content\":\"payload\"}"}
	if err := PutNotice(c, first); err != nil {
		t.Fatal(err)
	}
	rows, docBytes := stats()
	if rows != prevRows || docBytes != prevDoc || rows != cycles {
		t.Fatalf("repeat notice changed rows/doc bytes: %d/%d, want %d/%d", rows, docBytes, cycles, prevDoc)
	}
	filesBefore, totalBefore := storeFileStats(t, dbPath)
	if err := c.Close(); err != nil {
		t.Fatal(err)
	}
	closed = true
	filesFinal, totalFinal := storeFileStats(t, dbPath)
	t.Logf("notice totals: %d rows, %d doc bytes, %d DB/WAL bytes open (%v), %d after close (%v)",
		rows, docBytes, totalBefore, filesBefore, totalFinal, filesFinal)
}
