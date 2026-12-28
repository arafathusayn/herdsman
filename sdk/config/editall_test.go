package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestEditAllIsAllOrNothing(t *testing.T) {
	path := filepath.Join(t.TempDir(), "sub", "config.toml")
	good := []KeyValue{{"usage.orgs.a.client_id", "a"}, {"usage.orgs.a.required_claims.hd", "example.org"}, {"usage.orgs.a.services", "claude,codex"}}
	if err := EditAll(path, []string{"usage.orgs.a.required_claims"}, good); err != nil {
		t.Fatal(err)
	}
	raw, _ := os.ReadFile(path)
	before := "# mine\n" + string(raw)
	if err := os.WriteFile(path, []byte(before), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := EditAll(path, nil, []KeyValue{{"usage.orgs.a.client_id", "b"}, {"usage.orgs.a.endpoints", "http://a.example"}}); err == nil || strings.Contains(err.Error(), ".draft") {
		t.Errorf("a plain address: %v", err)
	}
	if now, _ := os.ReadFile(path); string(now) != before {
		t.Errorf("half of it was written:\n%s", now)
	}
	if err := EditAll(path, []string{"usage.orgs.a.required_claims", "usage.orgs.a.services", "usage.orgs.a.company_accounts"}, []KeyValue{{"usage.orgs.a.required_claims.org", "x"}, {"usage.orgs.b.client_id", "b"}}); err != nil {
		t.Fatal(err)
	}
	now, _ := os.ReadFile(path)
	if text := string(now); !strings.HasPrefix(text, "# mine\n") || strings.Contains(text, "hd") || strings.Contains(text, "codex") || !strings.Contains(text, "org") {
		t.Errorf("%s", text)
	}
	if left, _ := filepath.Glob(filepath.Join(filepath.Dir(path), ".draft-*")); len(left) > 0 {
		t.Error(left)
	}
	// Each kind of file can be made.
	for _, name := range []string{"config.json", "config.yaml"} {
		path := filepath.Join(t.TempDir(), name)
		if err := EditAll(path, nil, good); err != nil {
			t.Errorf("%s: %v", name, err)
		}
		if raw, _ := os.ReadFile(path); !strings.Contains(string(raw), "example.org") {
			t.Errorf("%s: %s", name, raw)
		}
	}
}
