package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func writeUsage(t *testing.T, body string) string {
	t.Helper()
	dir := t.TempDir()
	t.Setenv("HERDSMAN_STATE_DIR", dir)
	if body != "" {
		if err := os.WriteFile(filepath.Join(dir, "usage.jsonl"), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func runCostArgs(args ...string) (int, string, string) {
	var out, errOut bytes.Buffer
	code := runCost(args, strings.NewReader(""), &out, &errOut)
	return code, out.String(), errOut.String()
}

const usageFixture = `{"schema":"1.0.0","project":"p1","task":"b","route":"r1","tokens":10,"cost_micros":1500000}
{"schema":"1.0.0","project":"p1","task":"a","route":"r1","tokens":5,"cost_micros":250000}
{"schema":"1.0.0","project":"p2","task":"a","route":"r2","tokens":1,"cost_micros":1}
`

func TestCostSumsByTaskByDefault(t *testing.T) {
	writeUsage(t, usageFixture)
	code, out, _ := runCostArgs()
	if code != 0 {
		t.Fatalf("exit %d", code)
	}
	lines := strings.Split(strings.TrimSpace(out), "\n")
	if len(lines) != 4 {
		t.Fatalf("lines %q", lines)
	}
	if f := strings.Fields(lines[1]); strings.Join(f, " ") != "a 6 $0.250001 may mix routes" {
		t.Fatalf("row %q", lines[1])
	}
	if f := strings.Fields(lines[2]); strings.Join(f, " ") != "b 10 $1.50 may mix routes" {
		t.Fatalf("row %q", lines[2])
	}
	if f := strings.Fields(lines[3]); strings.Join(f, " ") != "total 16 $1.750001" {
		t.Fatalf("total %q", lines[3])
	}
}

func TestCostGroupsByTheFlagGiven(t *testing.T) {
	writeUsage(t, usageFixture)
	for flag, first := range map[string]string{"--project": "p1", "--route": "r1", "--task": "a"} {
		code, out, _ := runCostArgs(flag)
		lines := strings.Split(out, "\n")
		if code != 0 || !strings.HasPrefix(lines[1], first) {
			t.Fatalf("%s: exit %d out %q", flag, code, out)
		}
	}
}

func TestCostJSON(t *testing.T) {
	writeUsage(t, usageFixture)
	code, out, _ := runCostArgs("--route", "--json")
	var got costReport
	if err := json.Unmarshal([]byte(out), &got); err != nil || code != 0 {
		t.Fatalf("exit %d err %v: %s", code, err, out)
	}
	if got.Group != "route" || len(got.Rows) != 2 || got.Rows[0].Name != "r1" || got.Rows[0].Tokens != 15 || got.Total.CostMicros != 1750001 || got.Schema.Version == "" {
		t.Fatalf("%+v", got)
	}
}

// Two projects can have a route of the same name. Its folder tells them apart,
// and a line without one can only be told by the name.
func TestCostKeepsRoutesOfTheSameNameApart(t *testing.T) {
	base := t.TempDir()
	one, linked := filepath.Join(base, "one"), filepath.Join(base, "link")
	if err := os.Mkdir(one, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(one, linked); err != nil {
		t.Fatal(err)
	}
	writeUsage(t, `{"route":"same","route_folder":"`+one+`","task":"t","tokens":1}
{"route":"same","route_folder":"`+linked+`","task":"t","tokens":2}
{"route":"same","route_folder":"/gone/two","task":"t","tokens":10}
{"route":"same","route_folder":"/gone/two","task":"alone","tokens":20}
{"route":"same","task":"t","tokens":100}
{"route":"same","route_folder":"not/absolute","task":"old","tokens":200}
`)
	one, err := filepath.EvalSymlinks(one)
	if err != nil {
		t.Fatal(err)
	}
	for group, want := range map[string]string{
		"--route":   "same  true 300; same /gone/two false 30; same " + one + " false 3",
		"--task":    "alone  false 20; old  true 200; t  true 113",
		"--project": "(none)  false 333",
	} {
		_, out, _ := runCostArgs(group, "--json")
		var got costReport
		if err := json.Unmarshal([]byte(out), &got); err != nil {
			t.Fatal(err)
		}
		var rows []string
		for _, row := range got.Rows {
			rows = append(rows, fmt.Sprintf("%s %s %t %d", row.Name, row.RouteFolder, row.MayMixRoutes, row.Tokens))
		}
		slices.Sort(rows)
		if strings.Join(rows, "; ") != want || got.Total.Tokens != 333 || got.Skipped != 0 {
			t.Errorf("%s: %q, want %q, total %d", group, rows, want, got.Total.Tokens)
		}
	}
	_, out, _ := runCostArgs("--route")
	if !strings.Contains(out, "300  -  may mix routes\n") || !strings.Contains(out, "30  -  /gone/two\n") {
		t.Errorf("text %q", out)
	}
}

// Only what a line reports is measured, and a reported zero is.
func TestCostCountsOnlyWhatWasMeasured(t *testing.T) {
	const zero = `{"task":"zero","tokens":0,"cost_micros":0}` + "\n"
	const empty = "{}\n" + `{"task":"nothing"}` + "\n" + `{"task":"null","tokens":null}` + "\n"
	writeUsage(t, empty)
	if _, out, errOut := runCostArgs(); out != "no measured usage yet\n" || strings.Contains(errOut, "skipped") {
		t.Errorf("nothing measured: %q %q", out, errOut)
	}
	writeUsage(t, empty+zero+`{"task":"tokens","tokens":3}`+"\n")
	_, out, _ := runCostArgs("--json")
	var got costReport
	if err := json.Unmarshal([]byte(out), &got); err != nil || len(got.Rows) != 2 {
		t.Fatalf("%v: %s", err, out)
	}
	if row := got.Rows[0]; row.Name != "tokens" || !row.TokensMeasured || row.CostMeasured {
		t.Errorf("tokens alone: %+v", row)
	}
	if row := got.Rows[1]; row.Name != "zero" || !row.TokensMeasured || !row.CostMeasured {
		t.Errorf("a measured zero: %+v", row)
	}
	if !got.Total.TokensMeasured || !got.Total.CostMeasured {
		t.Errorf("total %+v", got.Total)
	}
	_, out, _ = runCostArgs()
	if lines := strings.Split(out, "\n"); !strings.HasSuffix(lines[1], "3  -  may mix routes") || !strings.HasSuffix(lines[2], "0  $0.00  may mix routes") {
		t.Errorf("text %q", out)
	}
}

func TestCostNamesRecordsWithoutTheGroupField(t *testing.T) {
	writeUsage(t, `{"tokens":3}`+"\n")
	_, out, _ := runCostArgs()
	if !strings.Contains(out, "(none)") {
		t.Fatalf("out %q", out)
	}
}

func TestCostSaysSoWhenNothingWasMeasured(t *testing.T) {
	writeUsage(t, "")
	const unrecorded = "does not record usage yet"
	code, out, errOut := runCostArgs()
	if code != 0 || !strings.Contains(out, "no measured usage") || strings.Count(errOut, unrecorded) != 1 {
		t.Fatalf("exit %d out %q err %q", code, out, errOut)
	}
	code, out, errOut = runCostArgs("--json")
	var got costReport
	if err := json.Unmarshal([]byte(out), &got); err != nil || code != 0 || len(got.Rows) != 0 || got.Rows == nil {
		t.Fatalf("exit %d err %v out %s", code, err, out)
	}
	if strings.Count(errOut, unrecorded) != 1 {
		t.Fatalf("err %q", errOut)
	}
	writeUsage(t, usageFixture)
	if _, _, errOut := runCostArgs(); errOut != "" {
		t.Fatalf("a measured report warns: %q", errOut)
	}
}

func TestCostJSONCarriesTheWarnings(t *testing.T) {
	const unrecorded = "herdsman does not record usage yet"
	for name, test := range map[string]struct {
		usage string
		want  []string
	}{
		"nothing measured":   {"", []string{unrecorded}},
		"some lines bad":     {usageFixture + "not json\n", []string{"skipped 1 unreadable lines"}},
		"only bad lines":     {"not json\n", []string{"skipped 1 unreadable lines", unrecorded}},
		"everything is read": {usageFixture, nil},
	} {
		t.Run(name, func(t *testing.T) {
			writeUsage(t, test.usage)
			code, out, errOut := runCostArgs("--json")
			var got struct {
				Warnings []string `json:"warnings"`
			}
			if err := json.Unmarshal([]byte(out), &got); err != nil || code != 0 || got.Warnings == nil || len(got.Warnings) != len(test.want) {
				t.Fatalf("exit %d err %v out %s", code, err, out)
			}
			for i, want := range test.want {
				if !strings.HasPrefix(got.Warnings[i], want) || strings.Count(errOut, "cost: "+got.Warnings[i]+"\n") != 1 {
					t.Errorf("warnings %q err %q", got.Warnings, errOut)
				}
			}
		})
	}
}

func TestCostCountsAndWarnsAboutBadLines(t *testing.T) {
	writeUsage(t, `{"task":"a","tokens":2}`+"\nnot json\n"+`{"task":"a","tokens":-4}`+"\n"+`{"task":"a","cost_micros":-1}`+"\n\n")
	code, out, errOut := runCostArgs()
	if code != 0 || !strings.Contains(errOut, "skipped 3") {
		t.Fatalf("exit %d stderr %q", code, errOut)
	}
	if !strings.Contains(out, "total") || !strings.Contains(out, " 2 ") {
		t.Fatalf("out %q", out)
	}
}

func TestCostRefusesBadUsage(t *testing.T) {
	writeUsage(t, "")
	for _, args := range [][]string{{"--project", "--route"}, {"--nope"}, {"stray"}} {
		if code, _, errOut := runCostArgs(args...); code != 2 || errOut == "" {
			t.Errorf("%v: exit %d stderr %q", args, code, errOut)
		}
	}
}

func TestCostFailsWhenTheLogCannotBeRead(t *testing.T) {
	dir := writeUsage(t, "")
	if err := os.Mkdir(filepath.Join(dir, "usage.jsonl"), 0o700); err != nil {
		t.Fatal(err)
	}
	if code, _, errOut := runCostArgs(); code != 1 || errOut == "" {
		t.Fatalf("exit %d stderr %q", code, errOut)
	}
}

func TestCostFindsTheLogUnderHomeByDefault(t *testing.T) {
	t.Setenv("HERDSMAN_STATE_DIR", "")
	home := t.TempDir()
	t.Setenv("HOME", home)
	if err := os.Mkdir(filepath.Join(home, ".herdsman"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, ".herdsman", "usage.jsonl"), []byte(`{"task":"z","tokens":1}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, out, _ := runCostArgs(); !strings.Contains(out, "z") {
		t.Fatalf("out %q", out)
	}
}

func TestCostFailsWithoutAHome(t *testing.T) {
	t.Setenv("HERDSMAN_STATE_DIR", "")
	t.Setenv("HOME", "")
	if code, _, _ := runCostArgs(); code != 1 {
		t.Fatalf("exit %d", code)
	}
}

func TestCostIsRegistered(t *testing.T) {
	if _, ok := commands["cost"]; !ok {
		t.Fatal("cost is not registered")
	}
}

func TestCostFailsWhenTheStateDirIsAFile(t *testing.T) {
	file := filepath.Join(t.TempDir(), "state")
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HERDSMAN_STATE_DIR", file)
	if code, _, errOut := runCostArgs(); code != 1 || errOut == "" {
		t.Fatalf("exit %d stderr %q", code, errOut)
	}
}
