package main

import (
	"errors"
	"io"
	"slices"
	"strings"
	"testing"
)

type setupTTY struct {
	io.Reader
	strings.Builder
}

func (f *setupTTY) Close() error { return nil }

func noTTY() (io.ReadWriteCloser, error) { return nil, errors.New("no terminal") }

var fullSetup = []string{"--domain", "example.org", "--client-id", "123.apps.example", "--endpoint", "https://otel.example.org", "--company-accounts", "claude:a1"}

func noClaude() (claudeAccount, bool) { return claudeAccount{}, false }

func TestAuthSetupInOneLine(t *testing.T) {
	s, asked, err := parseAuthSetup(fullSetup, func() (io.ReadWriteCloser, error) {
		t.Error("it opened the terminal")
		return nil, io.EOF
	}, noClaude)
	if err != nil || asked || s.issuer != defaultIssuer || len(s.services) != 3 {
		t.Fatalf("%+v, %v, %v", s, asked, err)
	}
	if got, want := s.line(), "herdsman auth setup "+strings.Join(fullSetup, " "); got != want {
		t.Errorf("%s", got)
	}
}

func TestAuthSetupAsksOnlyForWhatIsMissing(t *testing.T) {
	tty := &setupTTY{Reader: strings.NewReader("\nhttp://otel.example.org\nhttps://otel.example.org\n")}
	s, asked, err := parseAuthSetup(slices.Concat(fullSetup[:4], []string{"--services", "codex", "--company-accounts", "claude:a1"}), func() (io.ReadWriteCloser, error) { return tty, nil }, noClaude)
	if err != nil || !asked || s.endpoints != "https://otel.example.org" {
		t.Fatalf("%+v, %v, %v", s, asked, err)
	}
	if shown := tty.String(); strings.Contains(shown, "domain") || strings.Contains(shown, "Client id") || !strings.Contains(shown, "is not https") || strings.Count(shown, "Address that") != 3 {
		t.Errorf("%q", shown)
	}
	// The line that it prints does the same.
	words := strings.Fields(strings.TrimPrefix(s.line(), "herdsman auth setup"))
	again, asked, err := parseAuthSetup(words, noTTY, noClaude)
	if err != nil || asked || again.line() != s.line() {
		t.Errorf("%q, %v", again.line(), err)
	}
}

func TestAuthSetupWithoutATerminal(t *testing.T) {
	_, _, err := parseAuthSetup(fullSetup[:2], noTTY, noClaude)
	if _, ok := errors.AsType[missingOptions](err); !ok || !strings.Contains(err.Error(), "herdsman auth setup --domain example.org --client-id <client-id> --endpoint <endpoint> --company-accounts <claude:organisation-id or none>") {
		t.Errorf("%v", err)
	}
}

func TestAuthSetupRefusesBeforeItAsks(t *testing.T) {
	for name, args := range map[string][]string{
		"a plain address":  {"--endpoint", "http://otel.example.org"},
		"another tool":     {"--services", "gemini"},
		"no tool":          {"--services", ","},
		"no address":       {"--endpoint", ","},
		"one plain of two": {"--endpoint", "https://a.example", "--endpoint", "http://b.example"},
		"some and none":    {"--company-accounts", "claude:a1,none"},
		"a name to quote":  {"--org", "Example Org"},
		"another account":  {"--company-accounts", "codex:1"},
		"a word alone":     {"hunter2"},
		"a secret":         {"--client-secret", "hunter2"},
		"no issuer":        {"--issuer="},
		"another provider": {"--issuer", "https://id.example.org"},
		"a path as claim":  {"--issuer", "https://id.example.org", "--domain-claim", "a.b"},
		"an issuer's http": {"--issuer", "http://id.example.org", "--domain-claim", "org"},
	} {
		_, _, err := parseAuthSetup(args, func() (io.ReadWriteCloser, error) { t.Errorf("%s: it asks", name); return nil, io.EOF }, noClaude)
		if err == nil || strings.Contains(err.Error(), "hunter2") {
			t.Errorf("%s: %v", name, err)
		}
	}
	tty := &setupTTY{Reader: strings.NewReader("")}
	if _, _, err := parseAuthSetup(nil, func() (io.ReadWriteCloser, error) { return tty, nil }, noClaude); err == nil || !strings.Contains(err.Error(), "nothing was changed") {
		t.Errorf("%v", err)
	}
}

// A domain can have nothing that a name can be made of.
func TestAuthSetupWantsANameThatTheDomainDoesNotGive(t *testing.T) {
	given := []string{"--issuer", "https://id.example.org", "--domain-claim", "tenant", "--client-id", "c1", "--endpoint", "https://e.example.org", "--company-accounts", "none"}
	tty := &setupTTY{Reader: strings.NewReader("---\n")}
	for name, args := range map[string][]string{"given": append([]string{"--domain", "---"}, given...), "typed": given} {
		_, _, err := parseAuthSetup(args, func() (io.ReadWriteCloser, error) { return tty, nil }, noClaude)
		if err == nil || !strings.Contains(err.Error(), "--org <name>") || strings.Contains(err.Error(), "unnamed") {
			t.Errorf("%s: %v", name, err)
		}
	}
	s, _, err := parseAuthSetup(append([]string{"--domain", "---", "--org", "acme"}, given...), noTTY, noClaude)
	if err != nil || s.org != "acme" || !strings.Contains(s.line(), "--org acme") {
		t.Errorf("%s, %v", s.line(), err)
	}
}

// Without an account the reports have no limits, so a person has to say so. The
// account in use can be their own, so it is never taken without a yes.
func TestAuthSetupAsksWhoseAccountItIs(t *testing.T) {
	here := func() (claudeAccount, bool) { return claudeAccount{id: "a1", name: "Example"}, true }
	for typed, want := range map[string]string{
		"y\n":                        "--company-accounts claude:a1",
		"\nnone\n":                   "--company-accounts none",
		"n\ncodex:1\n,\nclaude:b2\n": "--company-accounts claude:b2",
	} {
		tty := &setupTTY{Reader: strings.NewReader(typed)}
		s, asked, err := parseAuthSetup(fullSetup[:6], func() (io.ReadWriteCloser, error) { return tty, nil }, here)
		if err != nil || !asked || !strings.HasSuffix(s.line(), want) {
			t.Errorf("%q: %s, %v", typed, s.line(), err)
		}
	}
	if s, asked, err := parseAuthSetup(append(slices.Clone(fullSetup[:6]), "--company-accounts", "none"), noTTY, here); err != nil || asked || len(s.accounts) != 0 {
		t.Errorf("%+v, %v", s, err)
	}
}

func TestAuthSetupTakesLists(t *testing.T) {
	args := []string{"--domain", "Example.org", "--client-id", "c", "--endpoint", "https://a.example, https://b.example", "--endpoint", "https://c.example",
		"--company-accounts", "claude:a1,claude:b2", "--company-accounts", "claude:c3", "--services", "claude", "--services", "codex"}
	s, _, err := parseAuthSetup(args, noTTY, noClaude)
	want := "herdsman auth setup --domain example.org --client-id c --endpoint https://a.example,https://b.example,https://c.example --company-accounts claude:a1,claude:b2,claude:c3 --services claude,codex"
	if err != nil || s.org != "example-org" || s.line() != want {
		t.Errorf("%s, %s, %v", s.org, s.line(), err)
	}
	// What is not the usual is in the line too.
	s, _, err = parseAuthSetup(append(slices.Clone(fullSetup), "--org", "work", "--domain-claim", "org"), noTTY, noClaude)
	if err != nil || !strings.HasSuffix(s.line(), "--org work --domain-claim org") {
		t.Errorf("%s, %v", s.line(), err)
	}
}
