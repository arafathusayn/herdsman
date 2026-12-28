package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestEditAllIsAllOrNothing(t *testing.T) {
	path := filepath.Join(t.TempDir(), "sub", "config.toml")
	good := []KeyValue{{"usage.client_id", "a"}, {"usage.required_claims.hd", "example.org"}, {"usage.services", "claude,codex"}}
	if err := EditAll(path, []string{"usage.required_claims"}, good); err != nil {
		t.Fatal(err)
	}
	raw, _ := os.ReadFile(path)
	before := "# mine\n" + string(raw)
	if err := os.WriteFile(path, []byte(before), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := EditAll(path, nil, []KeyValue{{"usage.client_id", "b"}, {"usage.endpoint", "http://a.example"}}); err == nil || strings.Contains(err.Error(), ".draft") {
		t.Errorf("a plain address: %v", err)
	}
	if now, _ := os.ReadFile(path); string(now) != before {
		t.Errorf("half of it was written:\n%s", now)
	}
	if err := EditAll(path, []string{"usage.required_claims"}, []KeyValue{{"usage.required_claims.org", "x"}}); err != nil {
		t.Fatal(err)
	}
	now, _ := os.ReadFile(path)
	if text := string(now); !strings.HasPrefix(text, "# mine\n") || strings.Contains(text, "hd") || !strings.Contains(text, "org") {
		t.Errorf("%s", text)
	}
	if left, _ := filepath.Glob(filepath.Join(filepath.Dir(path), ".draft-*")); len(left) > 0 {
		t.Error(left)
	}
}
