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
	if code != 0 || errs != "" || strings.Count(out, "  nobody\n") != 5 || !strings.Contains(out, "Not seen: 1 of the 1 person on the staff list") || strings.Contains(out, "Not counted") {
		t.Errorf("%d, %s\n%s", code, errs, out)
	}
	out, _, _ = call(t, append(args, "--json")...)
	if strings.Count(out, "[]") != 5 || strings.Contains(out, "null") {
		t.Error(out)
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

func TestAPercentageIsCutAndNotRounded(t *testing.T) {
	for n, want := range map[float64]string{0: "0%", 9.999: "9.99%", 79.996: "79.99%", 0.29: "0.29%", 2.0627: "2.06%", 100: "100%", 150: "150%", 84.9: "84.9%"} {
		if got := percent(&n); got != want {
			t.Errorf("%v is %s", n, got)
		}
	}
}
