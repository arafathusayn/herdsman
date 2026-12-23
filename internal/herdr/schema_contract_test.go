package herdr_test

import (
	"os"
	"testing"

	"github.com/arafathusayn/herdsman/internal/herdr"
	"github.com/arafathusayn/herdsman/internal/herdr/apischema"
	"github.com/arafathusayn/herdsman/internal/herdr/herdrpin"
)

func TestSchemaGoldenMatchesPin(t *testing.T) {
	if herdrpin.Version() != "0.9.5" {
		t.Fatalf("pinned herdr version = %q, want 0.9.5", herdrpin.Version())
	}
	if herdrpin.Protocol() != 22 || herdr.Protocol != herdrpin.Protocol() {
		t.Fatalf("pin protocol=%d herdr.Protocol=%d, want both 22", herdrpin.Protocol(), herdr.Protocol)
	}
	data, err := os.ReadFile("testdata/herdr-schema.golden.json")
	if err != nil {
		t.Fatal(err)
	}
	s, err := apischema.Load(data)
	if err != nil {
		t.Fatalf("golden schema: %v", err)
	}
	if s.Protocol() != herdrpin.Protocol() {
		t.Fatalf("golden protocol=%d, pin=%d", s.Protocol(), herdrpin.Protocol())
	}
	if s.SchemaVersion() != 1 {
		t.Fatalf("golden schema_version=%d, want 1", s.SchemaVersion())
	}
	for _, name := range []string{"request", "success_response", "error_response", "event", "subscription_event"} {
		if !s.Has(name) {
			t.Fatalf("golden schema lacks %s", name)
		}
	}
}
