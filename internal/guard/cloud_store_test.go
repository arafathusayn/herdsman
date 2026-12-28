package guard

import (
	"slices"
	"strings"
	"testing"
)

// The packages of the Cloud's stored things own their ports. The store and the archive
// meet them, and know neither each other nor the daemon.
func TestTheCloudsStoreIsAnAdapter(t *testing.T) {
	importsOnly(t, "cloud/id")
	for _, core := range []string{"graph", "audit", "operation", "receipt"} {
		importsOnly(t, "cloud/"+core, "internal/cloud/id")
	}
	domains := []string{"internal/cloud/id", "internal/cloud/graph", "internal/cloud/audit", "internal/cloud/operation", "internal/cloud/receipt"}
	importsOnly(t, "cloud/change", domains...)
	importsOnly(t, "cloud/internal/receiptfile", "internal/cloud/receipt")
	importsOnly(t, "cloud/receipt/filearchive", "internal/cloud/internal/receiptfile")
	importsOnly(t, "cloud/sqlite", append(domains, "internal/cloud/change", "internal/sqlitefile")...)
}

// receiptfile takes any two folders. A program has to go through filearchive, which wants
// them on volumes of their own.
func TestOnlyTheFileArchiveTakesTheRawOne(t *testing.T) {
	const raw = rootModule + "/internal/cloud/internal/receiptfile"
	bad, err := importedOutside(repoRoot, raw, []string{"internal/cloud/receipt/filearchive"})
	if err != nil {
		t.Fatal(err)
	}
	bad = slices.DeleteFunc(bad, func(file string) bool {
		return strings.HasPrefix(file, "internal/cloud/sqlite/") && strings.HasSuffix(file, "_test.go")
	})
	if len(bad) != 0 {
		t.Errorf("%s is imported by %v", raw, bad)
	}
}
