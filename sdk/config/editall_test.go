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
	if err := EditAll(path, nil, []string{"usage.orgs.a.required_claims"}, good); err != nil {
		t.Fatal(err)
	}
	raw, _ := os.ReadFile(path)
	before := "# mine\n" + string(raw)
	if err := os.WriteFile(path, []byte(before), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := EditAll(path, nil, nil, []KeyValue{{"usage.orgs.a.client_id", "b"}, {"usage.orgs.a.endpoints", "http://a.example"}}); err == nil || strings.Contains(err.Error(), ".draft") {
		t.Errorf("a plain address: %v", err)
	}
	if now, _ := os.ReadFile(path); string(now) != before {
		t.Errorf("half of it was written:\n%s", now)
	}
	if err := EditAll(path, nil, []string{"usage.orgs.a.required_claims", "usage.orgs.a.services", "usage.orgs.a.company_accounts"}, []KeyValue{{"usage.orgs.a.required_claims.org", "x"}, {"usage.orgs.b.client_id", "b"}}); err != nil {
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
		if err := EditAll(path, nil, nil, good); err != nil {
			t.Errorf("%s: %v", name, err)
		}
		if raw, _ := os.ReadFile(path); !strings.Contains(string(raw), "example.org") {
			t.Errorf("%s: %s", name, raw)
		}
	}
}

// Another writer that comes while a file is being replaced waits, or is told that
// it did not write. Its edit is never taken for written and then lost.
func TestAWriterCannotComeBetweenReadingAndReplacing(t *testing.T) {
	for name, write := range map[string]func(path string) error{
		"EditAll": func(path string) error { return EditAll(path, nil, nil, []KeyValue{{"merge.land", "push"}}) },
		"SetFile": func(path string) error { return SetFile(path, "merge.land", "push") },
		"UnsetFile": func(path string) error {
			_, err := UnsetFile(path, "merge.land")
			return err
		},
		"UpdateFile": UpdateFile,
	} {
		t.Run(name, func(t *testing.T) {
			path := configFile(t, "[schema]\nversion = \"0.0.1\"\n[merge]\nland = \"pr\"\n")
			real, wait := createTemp, lockWait
			t.Cleanup(func() { createTemp, lockWait = real, wait })
			lockWait = 0 // The other writer gives up at once.
			var other error
			tried := false
			drafts := 0
			if name == "EditAll" {
				drafts = 1 // Its one edit of the draft comes before the file.
			}
			createTemp = func(dir, pattern string) (writableFile, error) {
				if drafts--; drafts >= 0 {
					return real(dir, pattern)
				}
				createTemp, tried = real, true
				other = SetFile(path, "branch.name", "theirs")
				return real(dir, pattern)
			}
			if err := write(path); err != nil || !tried {
				t.Fatalf("%v, %v", err, tried)
			}
			now, _ := os.ReadFile(path)
			if other == nil && !strings.Contains(string(now), "theirs") {
				t.Errorf("an edit was lost:\n%s", now)
			}
			if err := SetFile(path, "branch.name", "theirs"); err != nil {
				t.Errorf("the lock stays: %v", err)
			}
			if entries, _ := os.ReadDir(filepath.Dir(path)); len(entries) != 1 {
				t.Errorf("it left something behind: %v", entries)
			}
		})
	}
}

func TestWritersAtTheSameTimeLoseNothing(t *testing.T) {
	path := configFile(t, "# mine\n")
	const writers = 8
	failed := make(chan error, 2*writers)
	for i := range writers {
		name := string(rune('a' + i))
		go func() {
			failed <- EditAll(path, nil, nil, []KeyValue{{"usage.orgs." + name + ".client_id", "all-" + name}})
		}()
		go func() { failed <- SetFile(path, "aliases."+name, "one-"+name) }()
	}
	for range 2 * writers {
		if err := <-failed; err != nil {
			t.Error(err)
		}
	}
	now, _ := os.ReadFile(path)
	for i := range writers {
		for _, kind := range []string{"all-", "one-"} {
			if want := kind + string(rune('a'+i)); !strings.Contains(string(now), want) {
				t.Errorf("%s was lost", want)
			}
		}
	}
}

// Without the lock an edit of somebody else could be lost.
func TestAFolderThatCannotBeLocked(t *testing.T) {
	if os.Getuid() == 0 {
		t.Skip("root can open every folder")
	}
	folder := t.TempDir()
	path := filepath.Join(folder, "config.toml")
	if err := os.WriteFile(path, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(folder, 0o300); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(folder, 0o700) })
	if err := SetFile(path, "teardown.grace", "5"); err == nil || !strings.Contains(err.Error(), "nothing was written") {
		t.Error(err)
	}
	if raw, _ := os.ReadFile(path); len(raw) != 0 {
		t.Errorf("%s", raw)
	}
}
