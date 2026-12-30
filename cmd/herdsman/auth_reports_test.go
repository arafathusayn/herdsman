package main

import (
	"errors"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	daemonv1 "github.com/arafathusayn/herdsman/sdk/daemon/v1"
)

func reports(personal, other int64) *daemonv1.AuthReports {
	return &daemonv1.AuthReports{Personal: personal, Other: other}
}

// shortWarning has both rules, because a yes can still come while the browser is open.
const shortWarning = "When this sign-in for acme is complete, reports about your own account that wait then are deleted, and new ones need a new yes from you. If somebody else was signed in before, every report that waits then is deleted.\n"

// Everything about the reports is said before the address is shown and the browser opens.
func TestALoginSaysWhatItDeletesBeforeTheBrowserOpens(t *testing.T) {
	yes, no := true, false
	short := []string{shortWarning}
	for name, c := range map[string]struct {
		waiting *daemonv1.AuthReports
		yes     *bool
		state   string // of the sign-in; empty when the daemon does not name the organisation
		says    []string
	}{
		"both kinds wait":            {reports(3, 2), &yes, "signed_in", []string{"acme", "new yes", "(3 now)", "somebody else", "everything", "(5 now)", "deletes nothing before it is complete"}},
		"only others wait":           {reports(0, 2), &no, "signed_in", []string{"acme", "new yes", "(0 now)", "somebody else", "(2 now)"}},
		"a yes and nothing waits":    {reports(0, 0), &yes, "ended", []string{"acme", "new yes", "(0 now)", "somebody else"}},
		"never a yes":                {reports(0, 0), &no, "signed_in", short},
		"never a yes, ended":         {reports(0, 0), &no, "ended", short},
		"never a yes, not known":     {reports(0, 0), &no, "", short},
		"never a yes, no answer":     {reports(0, 0), &no, "lost", short},
		"something waits for no one": {reports(0, 1), &no, "signed_out", []string{"acme", "(1 now)"}},
		"the first sign-in":          {reports(0, 0), &no, "signed_out", nil},
		"an older daemon":            {nil, nil, "signed_in", []string{"acme", "new yes", "those that still wait", "somebody else"}},
		"an older daemon, ended":     {nil, nil, "ended", []string{"acme", "new yes", "somebody else"}},
		"an older daemon, no one":    {nil, nil, "signed_out", nil},
		"half of an answer":          {reports(1, 0), nil, "signed_in", []string{"acme", "(1 now)"}},
		"an older daemon, no state":  {nil, nil, "", []string{"acme", "new yes", "those that still wait", "somebody else"}},
		"no answer at all":           {nil, nil, "lost", []string{"acme", "new yes", "those that still wait", "somebody else"}},
	} {
		d := &authDaemon{waiting: c.waiting, personalOn: c.yes, state: c.state, org: "acme"}
		if c.state == "lost" {
			d.lost = errors.New("no answer")
		}
		_, out, errs := runAuth(t, d, "", "login")
		before := out[:strings.Index(out, "Sign in in your browser")]
		if errs != "" || (before == "") != (c.says == nil) {
			t.Errorf("%s: %q, %s", name, before, errs)
		}
		for _, want := range c.says {
			if !strings.Contains(before, want) {
				t.Errorf("%s: no %q in:\n%s", name, want, before)
			}
		}
		if len(c.says) == 1 && strings.Count(before, "\n") != 2 {
			t.Errorf("%s: more than one sentence:\n%s", name, before)
		}
		if c.waiting == nil && strings.Contains(before, " now)") {
			t.Errorf("%s: a number that nobody gave:\n%s", name, before)
		}
		if strings.Contains(before, "Ctrl") {
			t.Errorf("%s: a promise about an interrupt:\n%s", name, before)
		}
		if seen := d.shownAtBrowse; !strings.Contains(seen, before) || !strings.HasPrefix(seen, before) {
			t.Errorf("%s: the browser opened first: %q", name, seen)
		}
	}
	// It is the same in a setup.
	line := []string{"setup", "--domain", "example.org", "--client-id", "c1", "--endpoint", "https://reports.example.org", "--company-accounts", "none"}
	d := &authDaemon{waiting: reports(3, 0), personalOn: &yes, org: "example-org"}
	if code, out, _ := runAuth(t, d, filepath.Join(t.TempDir(), "config.toml"), line...); code != 0 || !strings.Contains(d.shownAtBrowse, "(3 now)") || !strings.Contains(out, "personal on <service> --org example-org") {
		t.Errorf("setup: %d, %s", code, out)
	}
}

// Afterwards only what the daemon counted is said.
func TestALoginSaysWhatItDeleted(t *testing.T) {
	yes, no := true, false
	const deleted, newYes = "This sign-in deleted", "herdsman usage personal on <service> --org acme"
	for name, c := range map[string]struct {
		before, after *daemonv1.AuthReports
		yes           *bool
		says          []string
		not           []string
	}{
		"both kinds":                      {reports(3, 2), reports(4, 2), &yes, []string{"6 reports", "4 about a personal account", "2 others", newYes}, nil},
		"one that came in the meantime":   {reports(0, 0), reports(1, 0), &no, []string{"1 report that waited", "1 about a personal account", "0 others", newYes}, nil},
		"only others":                     {reports(0, 2), reports(0, 2), &no, []string{"2 reports", "0 about a personal account", "2 others"}, []string{newYes}},
		"nothing, with a yes":             {reports(0, 0), reports(0, 0), &yes, []string{newYes}, []string{deleted}},
		"nothing":                         {reports(0, 0), reports(0, 0), &no, nil, []string{deleted, newYes}},
		"a daemon that does not count it": {nil, nil, nil, nil, []string{deleted, newYes}},
		"half of an answer":               {reports(3, 0), nil, &yes, []string{newYes}, []string{deleted}},
	} {
		d := &authDaemon{needs: "PLANTED", waiting: c.before, deleted: c.after, personalOn: c.yes, org: "acme"}
		code, out, errs := runAuth(t, d, "", "login")
		_, after, found := strings.Cut(out, "Signed in as ada@example.org.\n")
		if code != 0 || !found || errs != "" {
			t.Fatalf("%s: %d, %s, %s", name, code, out, errs)
		}
		for _, want := range c.says {
			if !strings.Contains(after, want) {
				t.Errorf("%s: no %q in %q", name, want, after)
			}
		}
		for _, bad := range c.not {
			if strings.Contains(after, bad) {
				t.Errorf("%s: %q in %q", name, bad, after)
			}
		}
	}
	// A sign-in that did not work says nothing about a deletion.
	d := &authDaemon{needs: "PLANTED", broken: errors.New("the disk is full"), waiting: reports(1, 1), deleted: reports(1, 1), personalOn: &yes, org: "acme"}
	if code, out, _ := runAuth(t, d, "", "login"); code != 1 || strings.Contains(out, deleted) || !slices.Contains(d.calls, "cancel") {
		t.Errorf("%d, %s, %v", code, out, d.calls)
	}
}
