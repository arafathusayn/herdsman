package main

import (
	"bufio"
	"cmp"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
)

const costHelp = `usage: herdsman cost [--project|--task|--route] [--json]

Reports what harnesses measured: tokens and cost per task, or per project or
route with the flag. Only usage a harness reported is counted, so a harness
that reports nothing adds nothing here, and an amount nobody measured shows
as "-".

Routes in different projects can share a name. A usage line that names its
route_folder counts for that route alone. A task or route total "may mix
routes" when its lines do not all name the same folder.

No part of herdsman records usage yet, so the report is empty unless another
program writes the usage log, usage.jsonl in ~/.herdsman or in
$HERDSMAN_STATE_DIR.

exit codes:
  0  reported, including when nothing has been measured yet
  1  the usage log could not be read
  2  bad usage
`

// A line of the usage log can reach this size before the read fails.
const costMaxLine = 1 << 20

func init() {
	register(command{name: "cost", summary: "Report measured tokens and cost per task, project or route.", help: costHelp, run: runCost})
}

type costRecord struct {
	Project string `json:"project"`
	Task    string `json:"task"`
	Route   string `json:"route"`
	// An absolute path; a line without it is known by the route's name alone.
	RouteFolder string `json:"route_folder"`
	Tokens      *int64 `json:"tokens"`
	CostMicros  *int64 `json:"cost_micros"`
}

type costRow struct {
	Name       string `json:"name"`
	Tokens     int64  `json:"tokens"`
	CostMicros int64  `json:"cost_micros"`
	// An amount that no line reported is 0 and not measured.
	TokensMeasured bool `json:"tokens_measured"`
	CostMeasured   bool `json:"cost_measured"`
	// RouteFolder tells routes of the same name apart, when grouped by route.
	RouteFolder string `json:"route_folder,omitempty"`
	// MayMixRoutes is set on a task or route unless each of its lines names
	// one and the same route folder.
	MayMixRoutes bool `json:"may_mix_routes,omitempty"`
}

// add counts what the record measured.
func (row *costRow) add(record costRecord) {
	if record.Tokens != nil {
		row.Tokens += *record.Tokens
		row.TokensMeasured = true
	}
	if record.CostMicros != nil {
		row.CostMicros += *record.CostMicros
		row.CostMeasured = true
	}
}

type costSchema struct {
	Version string `json:"version"`
}

type costReport struct {
	Schema  costSchema `json:"schema"`
	Group   string     `json:"group"`
	Rows    []costRow  `json:"rows"`
	Total   costRow    `json:"total"`
	Skipped int        `json:"skipped"`
	// Warnings are on stderr too; they are a list even when empty.
	Warnings []string `json:"warnings"`
}

func runCost(args []string, _ io.Reader, stdout, stderr io.Writer) int {
	flags := flag.NewFlagSet("cost", flag.ContinueOnError)
	flags.SetOutput(stderr)
	project := flags.Bool("project", false, "group by project")
	task := flags.Bool("task", false, "group by task (the default)")
	route := flags.Bool("route", false, "group by route")
	asJSON := flags.Bool("json", false, "print JSON")
	if err := flags.Parse(args); err != nil {
		return 2
	}
	if flags.NArg() > 0 {
		fmt.Fprintf(stderr, "cost: unexpected argument %q\n", flags.Arg(0))
		return 2
	}
	picked := 0
	group := "task"
	for _, choice := range []struct {
		set  bool
		name string
	}{{*project, "project"}, {*task, "task"}, {*route, "route"}} {
		if choice.set {
			picked++
			group = choice.name
		}
	}
	if picked > 1 {
		fmt.Fprintln(stderr, "cost: use one of --project, --task, --route")
		return 2
	}
	file, err := usageLogPath()
	if err != nil {
		fmt.Fprintf(stderr, "cost: %v\n", err)
		return 1
	}
	report, measured, err := readCostReport(file, group)
	if err != nil {
		fmt.Fprintf(stderr, "cost: %v\n", err)
		return 1
	}
	if report.Skipped > 0 {
		report.Warnings = append(report.Warnings, fmt.Sprintf("skipped %d unreadable lines in %s; totals leave them out", report.Skipped, file))
	}
	if !measured {
		report.Warnings = append(report.Warnings, "herdsman does not record usage yet, so an empty report does not mean that nothing was spent")
	}
	for _, warning := range report.Warnings {
		fmt.Fprintf(stderr, "cost: %s\n", warning)
	}
	if *asJSON {
		encoder := json.NewEncoder(stdout)
		encoder.SetIndent("", "  ")
		// The report holds only strings and integers.
		_ = encoder.Encode(report)
		return 0
	}
	if !measured {
		fmt.Fprintln(stdout, "no measured usage yet")
		return 0
	}
	printCost(stdout, report)
	return 0
}

func usageLogPath() (string, error) {
	if dir := os.Getenv("HERDSMAN_STATE_DIR"); dir != "" {
		return filepath.Join(dir, "usage.jsonl"), nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, ".herdsman", "usage.jsonl"), nil
}

func readCostReport(file, group string) (costReport, bool, error) {
	report := costReport{Schema: costSchema{Version: "1.2.0"}, Group: group, Rows: []costRow{}, Total: costRow{Name: "total"}, Warnings: []string{}}
	handle, err := os.Open(file)
	if errors.Is(err, fs.ErrNotExist) {
		return report, false, nil
	}
	if err != nil {
		return report, false, err
	}
	defer handle.Close()

	type key struct{ name, folder string }
	sums := map[key]*costRow{}
	routeOf := map[*costRow]string{} // the route folder of the row's first line
	folders := map[string]string{}
	scanner := bufio.NewScanner(handle)
	scanner.Buffer(nil, costMaxLine)
	measured := false
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		var record costRecord
		if json.Unmarshal([]byte(line), &record) != nil || negative(record.Tokens) || negative(record.CostMicros) {
			report.Skipped++
			continue
		}
		if record.Tokens == nil && record.CostMicros == nil {
			continue
		}
		measured = true
		name := map[string]string{"project": record.Project, "task": record.Task, "route": record.Route}[group]
		if name == "" {
			name = "(none)"
		}
		folder, known := folders[record.RouteFolder]
		if !known {
			folder = realFolder(record.RouteFolder)
			folders[record.RouteFolder] = folder
		}
		id := key{name: name}
		if group == "route" {
			id.folder = folder
		}
		row := sums[id]
		if row == nil {
			row = &costRow{Name: name, RouteFolder: id.folder}
			sums[id], routeOf[row] = row, folder
		}
		if group != "project" && (folder == "" || folder != routeOf[row]) {
			row.MayMixRoutes = true
		}
		row.add(record)
		report.Total.add(record)
	}
	if err := scanner.Err(); err != nil {
		return report, false, fmt.Errorf("read %s: %w", file, err)
	}
	for _, row := range sums {
		report.Rows = append(report.Rows, *row)
	}
	slices.SortFunc(report.Rows, func(a, b costRow) int {
		return cmp.Or(strings.Compare(a.Name, b.Name), strings.Compare(a.RouteFolder, b.RouteFolder))
	})
	return report, measured, nil
}

func negative(amount *int64) bool { return amount != nil && *amount < 0 }

// realFolder is one spelling for a route folder, which may be gone by now; ""
// for a path that names no folder on its own.
func realFolder(path string) string {
	if !filepath.IsAbs(path) {
		return ""
	}
	if resolved, err := filepath.EvalSymlinks(path); err == nil {
		return resolved
	}
	return filepath.Clean(path)
}

func printCost(out io.Writer, report costReport) {
	width := len("total")
	for _, row := range report.Rows {
		width = max(width, len(row.Name))
	}
	fmt.Fprintf(out, "%-*s  %12s  %s\n", width, report.Group, "tokens", "cost")
	for _, row := range append(slices.Clone(report.Rows), report.Total) {
		tokens, cost, note := "-", "-", row.RouteFolder
		if row.TokensMeasured {
			tokens = strconv.FormatInt(row.Tokens, 10)
		}
		if row.CostMeasured {
			cost = costAmount(row.CostMicros)
		}
		if row.MayMixRoutes {
			note = "may mix routes"
		}
		line := fmt.Sprintf("%-*s  %12s  %s  %s", width, row.Name, tokens, cost, note)
		fmt.Fprintln(out, strings.TrimRight(line, " "))
	}
}

func costAmount(micros int64) string {
	text := fmt.Sprintf("%d.%06d", micros/1_000_000, micros%1_000_000)
	for strings.HasSuffix(text, "0") && len(text)-strings.IndexByte(text, '.') > 3 {
		text = text[:len(text)-1]
	}
	return "$" + text
}
