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

var fullSetup = []string{"--domain", "example.org", "--client-id", "123.apps.example", "--endpoint", "https://otel.example.org"}

func TestAuthSetupInOneLine(t *testing.T) {
	s, asked, err := parseAuthSetup(fullSetup, func() (io.ReadWriteCloser, error) {
		t.Error("it opened the terminal")
		return nil, io.EOF
	})
	if err != nil || asked || s.issuer != defaultIssuer || len(s.services) != 3 {
		t.Fatalf("%+v, %v, %v", s, asked, err)
	}
	if got, want := s.line(), "herdsman auth setup "+strings.Join(fullSetup, " "); got != want {
		t.Errorf("%s", got)
	}
}

func TestAuthSetupAsksOnlyForWhatIsMissing(t *testing.T) {
	tty := &setupTTY{Reader: strings.NewReader("\nhttp://otel.example.org\nhttps://otel.example.org\n")}
	s, asked, err := parseAuthSetup(slices.Concat(fullSetup[:4], []string{"--services", "codex", "--company-accounts", "claude:a1"}), func() (io.ReadWriteCloser, error) { return tty, nil })
	if err != nil || !asked || s.endpoint != "https://otel.example.org" {
		t.Fatalf("%+v, %v, %v", s, asked, err)
	}
	if shown := tty.String(); strings.Contains(shown, "domain") || strings.Contains(shown, "Client id") || !strings.Contains(shown, "is not https") || strings.Count(shown, "Address that") != 3 {
		t.Errorf("%q", shown)
	}
	// The line that it prints does the same.
	words := strings.Fields(strings.TrimPrefix(s.line(), "herdsman auth setup"))
	again, asked, err := parseAuthSetup(words, noTTY)
	if err != nil || asked || again.line() != s.line() {
		t.Errorf("%q, %v", again.line(), err)
	}
}

func TestAuthSetupWithoutATerminal(t *testing.T) {
	_, _, err := parseAuthSetup(fullSetup[:2], noTTY)
	if _, ok := errors.AsType[missingOptions](err); !ok || !strings.Contains(err.Error(), "herdsman auth setup --domain example.org --client-id <client-id> --endpoint <endpoint>") {
		t.Errorf("%v", err)
	}
}

func TestAuthSetupRefusesBeforeItAsks(t *testing.T) {
	for name, args := range map[string][]string{
		"a plain address":  {"--endpoint", "http://otel.example.org"},
		"another tool":     {"--services", "gemini"},
		"no tool":          {"--services", ","},
		"another account":  {"--company-accounts", "codex:1"},
		"a word alone":     {"example.org"},
		"a secret":         {"--client-secret", "hunter2"},
		"an issuer's http": {"--issuer", "http://id.example.org"},
	} {
		_, _, err := parseAuthSetup(args, func() (io.ReadWriteCloser, error) { t.Errorf("%s: it asks", name); return nil, io.EOF })
		if err == nil || strings.Contains(err.Error(), "hunter2") {
			t.Errorf("%s: %v", name, err)
		}
	}
	tty := &setupTTY{Reader: strings.NewReader("")}
	if _, _, err := parseAuthSetup(nil, func() (io.ReadWriteCloser, error) { return tty, nil }); err == nil || !strings.Contains(err.Error(), "nothing was changed") {
		t.Errorf("%v", err)
	}
}
