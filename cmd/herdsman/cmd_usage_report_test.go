package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

const usageReportData = "testdata/usage_report"

// The answers are written by hand from the events, and not by the command.
func TestUsageReportAnswersTheThreeQuestions(t *testing.T) {
	args := []string{"usage", "report", "--events", usageReportData + "/events.jsonl", "--staff", usageReportData + "/staff.csv", "--week", "2026-W52"}
	want, err := os.ReadFile(usageReportData + "/report.txt")
	if err != nil {
		t.Fatal(err)
	}
	out, errs, code := call(t, args...)
	if code != 0 || errs != "" || out != string(want) {
		t.Errorf("%d, %s\ngot\n%s\nwant\n%s", code, errs, out, want)
	}
	if want, err = os.ReadFile(usageReportData + "/report.json"); err != nil {
		t.Fatal(err)
	}
	var got, wanted map[string]any
	out, errs, code = call(t, append(args, "--json")...)
	if err := json.Unmarshal([]byte(out), &got); err != nil || code != 0 || errs != "" {
		t.Fatalf("%d, %s, %v", code, errs, err)
	}
	if err := json.Unmarshal(want, &wanted); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, wanted) {
		t.Errorf("got\n%s\nwant\n%s", out, want)
	}
}

// usageReportFiles writes the two files into a new folder.
func usageReportFiles(t *testing.T, events, staff string) []string {
	t.Helper()
	dir := t.TempDir()
	e, s := filepath.Join(dir, "mallory.jsonl"), filepath.Join(dir, "mallory.csv")
	for path, text := range map[string]string{e: events, s: staff} {
		if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return []string{"usage", "report", "--events", e, "--staff", s, "--week", "2026-W52"}
}

func TestUsageReportWithNothingToSay(t *testing.T) {
	args := usageReportFiles(t, "", "email\nada@example.org\n")
	out, errs, code := call(t, args...)
	if code != 0 || errs != "" || strings.Count(out, "  nobody\n") != 5 || !strings.Contains(out, "Not seen: 1 of the 1 person on the staff list") || strings.Contains(out, "Not counted") || strings.Contains(out, "only for Claude") {
		t.Errorf("%d, %s\n%s", code, errs, out)
	}
	out, _, _ = call(t, append(args, "--json")...)
	if strings.Count(out, "[]") != 5 || strings.Contains(out, "null") {
		t.Error(out)
	}
}

// A day does not say which tool it was, so the lists about limits can miss anybody.
func TestUsageReportSaysWhoseLimitsAreKnown(t *testing.T) {
	const active = `{"resourceLogs":[{"scopeLogs":[{"logRecords":[{"timeUnixNano":"1798070400000000000","eventName":"herdsman.usage.active","attributes":[{"key":"event.id","value":{"stringValue":"1"}},{"key":"verified.email","value":{"stringValue":"ada@example.org"}}]}]}]}]}`
	out, errs, code := call(t, usageReportFiles(t, active, "email\nada@example.org\n")...)
	if code != 0 || !strings.Contains(out, "Seen: 1 person\n") || strings.Count(out, "\nLimits are known only for Claude, so somebody who is missing from the lists about limits need not be a light user.\n") != 1 {
		t.Errorf("%d, %s\n%s", code, errs, out)
	}
	help, _, _ := call(t, "usage", "report", "--help")
	help = strings.Join(strings.Fields(help), " ")
	for _, want := range []string{"Limits are known only for Claude, because no other tool says which account it uses.", "with tokens only for people who switched personal reports on", "need not be a light user"} {
		if !strings.Contains(help, want) {
			t.Errorf("the help does not say %q", want)
		}
	}
}

func TestUsageReportTakesOtherBounds(t *testing.T) {
	args := []string{"usage", "report", "--events", usageReportData + "/events.jsonl", "--staff", usageReportData + "/staff.csv", "--week", "2026-W52", "--near", "90", "--low", "4.5"}
	out, _, code := call(t, args...)
	if code != 0 || !strings.Contains(out, "reached 90% or more") || !strings.Contains(out, "under 4.5% of") || strings.Contains(out, "85%") || strings.Contains(out, "2026-12-27 09:00") {
		t.Errorf("%d\n%s", code, out)
	}
}

// Whoever sends a report chooses what is in it, so none of it may act on the
// terminal, begin a line of its own or pass for another column.
func TestUsageReportShowsNoTerminalCommands(t *testing.T) {
	const nasty = `\u001b]0;x\u0007\u009b31m\u202e\nbo@example.org  9\tx\u007f\udb40\udc41`
	events := `{"resourceLogs":[{"scopeLogs":[{"logRecords":[{"timeUnixNano":"1798070400000000000","eventName":"herdsman.usage.limit","attributes":[
		{"key":"event.id","value":{"stringValue":"1"}},{"key":"verified.email","value":{"stringValue":"NASTY"}},{"key":"service","value":{"stringValue":"NASTY"}},
		{"key":"account.kind","value":{"stringValue":"company"}},{"key":"limit.name","value":{"stringValue":"NASTY"}},{"key":"limit.used_percent","value":{"doubleValue":85}}]}]}]}]}`
	events = strings.ReplaceAll(strings.ReplaceAll(events, "\n", ""), "NASTY", nasty)
	args := usageReportFiles(t, events, "email,name\n\"\x1b[31mcy\x9b\",\x1b\n")
	for _, more := range [][]string{nil, {"--json"}} {
		out, errs, code := call(t, append(args, more...)...)
		if code != 0 || errs != "" || !strings.Contains(out, "85") {
			t.Fatalf("%d, %s\n%s", code, errs, out)
		}
		if strings.ContainsAny(out, "\x1b\x07\u009b\u202e\t\x7f\U000e0041") || strings.Contains(out, "\x9b") || strings.Contains(out, "\nbo@") {
			t.Errorf("%q", out)
		}
		if len(more) > 0 {
			var got usageReportJSON
			if err := json.Unmarshal([]byte(out), &got); err != nil || got.Close[0].Service != "\x1b]0;x\a\u009b31m\u202e\nbo@example.org  9\tx\x7f\U000e0041" {
				t.Errorf("%v, %+v", err, got.Close)
			}
		}
	}
}

func TestUsageReportNamesNobodyInAnError(t *testing.T) {
	good := usageReportFiles(t, "", "email\nada@example.org\n")
	set := func(flag, value string) []string {
		args := append([]string{}, good...)
		for i := range args {
			if args[i] == flag {
				args[i+1] = value
			}
		}
		return args
	}
	for name, c := range map[string]struct {
		args []string
		code int
		says string
	}{
		"nothing":            {[]string{"usage", "report"}, 2, "it needs --events"},
		"no week":            {good[:6], 2, "it needs"},
		"another word":       {append(set("", ""), "mallory"), 2, "--help"},
		"another option":     {append(set("", ""), "--mallory"), 2, "--help"},
		"a wrong week":       {set("--week", "mallory"), 2, "--week"},
		"no such week":       {set("--week", "2025-W53"), 2, "does not have this week"},
		"a wrong near":       {append(set("", ""), "--near", "mallory"), 2, "--near"},
		"a near above":       {append(set("", ""), "--near", "101"), 2, "--near"},
		"a low that is none": {append(set("", ""), "--low", "NaN"), 2, "--low"},
		"no events":          {set("--events", "/mallory"), 1, "--events cannot be read: no such file"},
		"a folder":           {set("--events", filepath.Dir(good[3])), 1, "--events cannot be read"},
		"no staff":           {set("--staff", "/mallory"), 1, "--staff cannot be read: no such file"},
		"a wrong list":       {usageReportFiles(t, "", "name\nmallory\n"), 1, "staff list cannot be used: its first line"},
	} {
		out, errs, code := call(t, c.args...)
		if code != c.code || out != "" || !strings.Contains(errs, c.says) || strings.Contains(errs, "mallory") || strings.Contains(errs, filepath.Dir(good[3])) {
			t.Errorf("%s: %d, %q, %q", name, code, out, errs)
		}
	}
}

// A number that is shown is on the same side of its bound as the number itself.
func TestAPercentageIsCutAndNotRounded(t *testing.T) {
	for _, c := range []struct {
		n, bound float64
		want     string
	}{
		{0, 10, "0%"}, {0.29, 10, "0.29%"}, {2.0627000000000004, 10, "2.06%"}, {9.999, 10, "9.99%"}, {9.999999999, 10, "9.99%"}, {10.001, 10.005, "10%"},
		{79.996, 80, "79.99%"}, {80.009, 80.005, "80.009%"}, {80.009, 80, "80%"}, {84.9, 80, "84.9%"}, {100, 80, "100%"}, {150, 80, "150%"}, {1e6, 80, "1000000%"},
	} {
		if got := percent(&c.n, c.bound); got != c.want {
			t.Errorf("%v at %v is %s, not %s", c.n, c.bound, got, c.want)
		}
	}
}

func TestUsageReportShowsBoundsAsTheyAre(t *testing.T) {
	events := `{"resourceLogs":[{"scopeLogs":[{"logRecords":[{"timeUnixNano":"1798070400000000000","eventName":"herdsman.usage.limit","attributes":[
		{"key":"event.id","value":{"stringValue":"1"}},{"key":"verified.email","value":{"stringValue":"ada@example.org"}},{"key":"verified.subject","value":{"stringValue":"sub-1"}},{"key":"service","value":{"stringValue":"claude"}},
		{"key":"account.kind","value":{"stringValue":"company"}},{"key":"limit.window_seconds","value":{"intValue":"604800"}},{"key":"limit.used_percent","value":{"doubleValue":9.999999999}},{"key":"limit.resets_at","value":{"stringValue":"RESET"}}]}]}]}]}`
	events = strings.ReplaceAll(events, "\n", "") + "\n"
	soon, never := strings.ReplaceAll(events, "RESET", "2026-12-24T03:00:01Z"), strings.ReplaceAll(events, "RESET", "9999-12-31T23:59:59-01:00")
	args := usageReportFiles(t, soon+never, "email\nada@example.org\n")
	out, _, code := call(t, args...)
	if code != 0 || !strings.Contains(out, "9.99%  2026-12-24 03:00:01\n") || strings.Count(out, "10%") != 2 || !strings.Contains(out, "1 report that cannot be read") || strings.Contains(out, "sub-1") {
		t.Errorf("%d\n%s", code, out)
	}
	if out, errs, code := call(t, append(args, "--json")...); code != 0 || !json.Valid([]byte(out)) || strings.Contains(out, "sub-1") {
		t.Errorf("%d, %s\n%s", code, errs, out)
	}
	if out, _, _ := call(t, append(args, "--low", "10.005", "--near", "9.9999")...); strings.Count(out, "10.005%") != 2 || !strings.Contains(out, "reached 9.9999% or more") || !strings.Contains(out, "9.999999999%") {
		t.Error(out)
	}
}

func TestUsageReportCountsAContradiction(t *testing.T) {
	lines, err := os.ReadFile(usageReportData + "/events.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	list := strings.Split(string(lines), "\n")
	other := strings.Replace(list[7], `"codex"`, `"claude"`, 1)
	args := usageReportFiles(t, list[7]+"\n"+other+"\n", "email\nada@example.org\n")
	if out, _, code := call(t, args...); code != 0 || !strings.Contains(out, "1 report that came again with other facts") || !strings.Contains(out, "Seen: 0 people") {
		t.Errorf("%d\n%s", code, out)
	}
	if out, _, _ := call(t, append(args, "--json")...); !strings.Contains(out, `"contradictory_reports": 1`) {
		t.Error(out)
	}
}

func TestUsageReportMarksAnAddressOfTwoPeople(t *testing.T) {
	lines, err := os.ReadFile(usageReportData + "/events.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	var events string
	for _, line := range strings.SplitAfter(string(lines), "\n")[:11] { // ada's
		events += line + strings.ReplaceAll(line, "sub-ada", "sub-two")
	}
	args := usageReportFiles(t, events, "email\nada@example.org\n")
	out, _, code := call(t, args...)
	// Two rows each in the lists of who is seen, close, barely and personal.
	if code != 0 || strings.Count(out, "address used by more than one account") != 8 || strings.Contains(out, "sub-") || !strings.Contains(out, "may be incomplete; address used") {
		t.Errorf("%d\n%s", code, out)
	}
	if out, _, _ := call(t, append(args, "--json")...); strings.Count(out, `"shared_address": true`) != 8 || strings.Contains(out, "sub-") {
		t.Error(out)
	}
}

func TestUsageReportCountsWhatHasNoSubject(t *testing.T) {
	lines, err := os.ReadFile(usageReportData + "/events.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	list := strings.SplitAfter(string(lines), "\n")
	bare := strings.ReplaceAll(list[2], `{"key":"verified.subject","value":{"stringValue":"sub-ada"}}`, `{"key":"x","value":{"stringValue":"y"}}`)
	args := usageReportFiles(t, bare+list[7], "email\nada@example.org\n")
	if out, _, code := call(t, args...); code != 0 || !strings.Contains(out, "  1 report without the account's identifier that others of this week have\n") || strings.Contains(out, "85%") {
		t.Errorf("%d\n%s", code, out)
	}
	if out, _, _ := call(t, append(args, "--json")...); !strings.Contains(out, `"reports_without_subject": 1`) {
		t.Error(out)
	}
}
