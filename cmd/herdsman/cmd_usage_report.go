package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"os"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/arafathusayn/herdsman/internal/usage/report"
	"github.com/arafathusayn/herdsman/internal/usage/report/collectorfile"
	"github.com/arafathusayn/herdsman/internal/usage/report/staffcsv"
)

const usageReportHelp = `usage: herdsman usage report --events <file> --staff <file.csv> --week <yyyy-Www>
           [--near <percent>] [--low <percent>] [--json]

For the organisation: says who used herdsman in a week, who came close to a
limit, and who barely used a company account. It reads the file that the file
exporter of your OpenTelemetry Collector wrote, and a staff list. It connects to
nothing, and needs no sign-in and no daemon.

People can change their own numbers before they are sent, so the report is no
proof about a person. Nobody can report under the name of somebody else as long
as the Collector checks each sign-in: a person is the verified.email that the
Collector adds. Any other name in a report is ignored. When it also adds the
verified.subject, that tells people with the same address apart, and their rows say
that the address is used by more than one account. In a week in which some
reports have it, those without it are left out and counted.

  --events <file>      the Collector's file, in JSON with one object on each line
  --staff <file.csv>   the staff list, with a column named email
  --week <yyyy-Www>    the week as ISO 8601 counts it, in UTC, such as 2026-W52
  --near <percent>     how much of a limit is close to it (default 80)
  --low <percent>      less than this of a weekly limit is barely used (default 10)
  --json               prints one JSON object; a number that is not known is null

Limits are known only for Claude, because no other tool says which account it
uses. People who use Codex or Antigravity appear with their days, and with tokens
only for people who switched personal reports on. So somebody who is missing from
the lists about limits need not be a light user.

What is said about limits is about company accounts only. An account counts as
barely used when its highest number in this week is below --low and one number is
from the last 24 hours before its weekly limit began anew. Without such a number
there is not enough data to tell. What was used after the week is not in it.
The reports do not name an account. Two of one person are told apart only by when
their limits begin anew. They count as one when that is within two minutes, or
within half the length of a limit that is shorter than four minutes.
Personal accounts have a list of their own, with tokens and nothing else.

A number that no tool gave is "not reported", which is not 0. What cannot be read
is left out, and the report says how much that was.

exit codes:
  0  the report is printed, also when something was left out
  1  a file cannot be read, or the staff list cannot be used
  2  bad usage
`

func runUsageReport(args []string, stdout, stderr io.Writer) int {
	fail := func(code int, text string) int {
		fmt.Fprintf(stderr, "herdsman usage report: %s\n", text)
		return code
	}
	flags := flag.NewFlagSet("usage report", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	eventsFile, staffFile := flags.String("events", "", ""), flags.String("staff", "", "")
	weekText, asJSON := flags.String("week", "", ""), flags.Bool("json", false, "")
	nearText, lowText := flags.String("near", "80", ""), flags.String("low", "10", "")
	// What was typed can be somebody's name, so no message repeats it.
	if err := flags.Parse(args); err != nil || flags.NArg() > 0 {
		return fail(2, "it does not take that; see herdsman usage report --help")
	}
	if *eventsFile == "" || *staffFile == "" || *weekText == "" {
		return fail(2, "it needs --events, --staff and --week; see herdsman usage report --help")
	}
	week, err := report.ParseWeek(*weekText)
	if err != nil {
		return fail(2, "--week: "+err.Error())
	}
	var bounds report.Bounds
	for _, b := range []struct {
		name, text string
		to         *float64
	}{{"--near", *nearText, &bounds.Near}, {"--low", *lowText, &bounds.Low}} {
		if *b.to, err = strconv.ParseFloat(b.text, 64); err != nil || !(*b.to >= 0 && *b.to <= 100) {
			return fail(2, b.name+": it is a number from 0 to 100")
		}
	}
	events, err := os.Open(*eventsFile)
	if err != nil {
		return fail(1, "the file of --events cannot be read: "+withoutPath(err))
	}
	defer events.Close()
	staff, err := os.Open(*staffFile)
	if err != nil {
		return fail(1, "the file of --staff cannot be read: "+withoutPath(err))
	}
	defer staff.Close()
	got, err := report.Make(eventsOf{collectorfile.New(events)}, staffOf{staffcsv.New(staff)}, week, bounds)
	if err != nil {
		return fail(1, err.Error())
	}
	if *asJSON {
		err = writeUsageReportJSON(stdout, got)
	} else {
		err = writeUsageReport(stdout, got)
	}
	if err != nil {
		return fail(1, "the report cannot be written: "+withoutPath(err))
	}
	return 0
}

// eventsOf and staffOf say which of the two files an error is about.
type (
	eventsOf struct{ report.Events }
	staffOf  struct{ report.Staff }
)

func (e eventsOf) Each(take func(report.Event)) (report.Skipped, error) {
	skipped, err := e.Events.Each(take)
	if err != nil {
		err = errors.New("the file of --events cannot be read: " + withoutPath(err))
	}
	return skipped, err
}

func (s staffOf) Emails() ([]string, error) {
	emails, err := s.Staff.Emails()
	if err != nil {
		err = errors.New("the staff list cannot be used: " + withoutPath(err))
	}
	return emails, err
}

// withoutPath is what went wrong without the path, which can hold a person's name.
func withoutPath(err error) string {
	if failed, ok := errors.AsType[*fs.PathError](err); ok {
		err = failed.Err
	}
	return err.Error()
}

const notReported = "not reported"

func writeUsageReport(stdout io.Writer, r report.Report) error {
	var b strings.Builder
	date := func(at time.Time) string { return at.Format("Monday 2006-01-02") }
	fmt.Fprintf(&b, "Use of herdsman in week %s, from %s to %s, in UTC\n", r.Week, date(r.Week.Start()), date(r.Week.End().AddDate(0, 0, -1)))
	b.WriteString("People can change their own numbers, so this is no proof about a person.\n")

	fmt.Fprintf(&b, "\nSeen: %s\n", counted(len(r.Seen), "person", "people"))
	var rows [][]string
	for _, p := range r.Seen {
		var onStaff string
		if !p.OnStaff {
			onStaff = "not on the staff list"
		}
		rows = append(rows, noted([]string{p.Email, strconv.Itoa(p.Days)}, onStaff, p.Shared))
	}
	writeTable(&b, "PERSON DAYS", rows)

	fmt.Fprintf(&b, "\nNot seen: %d of the %s on the staff list\n", len(r.NotSeen), counted(r.Staff, "person", "people"))
	if len(r.NotSeen) > 0 {
		b.WriteString("This can mean that they did not use herdsman, were signed out, had reporting\nswitched off, or have a computer with a wrong clock.\n")
	}
	for _, email := range r.NotSeen {
		fmt.Fprintf(&b, "  %s\n", printable(email))
	}

	if len(r.Seen) > 0 { // No day says which tool was used.
		b.WriteString("\nLimits are known only for Claude, so somebody who is missing from the lists about limits need not be a light user.\n")
	}
	near, low := exact(r.Bounds.Near)+"%", exact(r.Bounds.Low)+"%"
	fmt.Fprintf(&b, "\nClose to a limit: company accounts that reached %s or more\n", near)
	rows = nil
	for _, l := range r.Close {
		rows = append(rows, noted([]string{l.Email, l.Service, given(l.Name), window(l.Window), percent(l.Used, r.Bounds.Near), reset(l.ResetsAt)}, "", l.Shared))
	}
	writeTable(&b, "PERSON SERVICE LIMIT WINDOW USED RESET", rows)

	fmt.Fprintf(&b, "\nBarely used: company accounts with under %s of a weekly limit\n", low)
	if len(r.Barely) > 0 {
		b.WriteString("That is the highest number in this week, with one from the last 24 hours before the reset.\n")
	}
	writeWeekly(&b, r.Barely, r.Bounds.Low)
	fmt.Fprintf(&b, "\nNot enough data: under %s or no number, and none from the last 24 hours before the reset\n", low)
	writeWeekly(&b, r.Unclear, r.Bounds.Low)

	b.WriteString("\nPersonal accounts: tokens in sessions that herdsman started\n")
	if len(r.Personal) > 0 {
		b.WriteString("Each service counts in its own way, and one kind can be a part of another.\n")
	}
	rows = nil
	for _, u := range r.Personal {
		row := []string{u.Email, u.Service}
		for _, kind := range report.Kinds {
			text := notReported
			if n, ok := u.Counts[kind]; ok {
				text = strconv.FormatInt(n, 10)
			}
			row = append(row, text)
		}
		var missing string
		if !u.Complete {
			missing = "may be incomplete"
		}
		rows = append(rows, noted(row, missing, u.Shared))
	}
	writeTable(&b, "PERSON SERVICE TOTAL INPUT OUTPUT CACHE_READ CACHE_WRITE", rows)

	var left []string
	for _, l := range []struct {
		n         int
		one, many string
	}{
		{r.Unverified, "report whose sender the Collector did not verify", "reports whose sender the Collector did not verify"},
		{r.Skipped.Lines, "line that cannot be read", "lines that cannot be read"},
		{r.Skipped.Reports, "report that cannot be read", "reports that cannot be read"},
		{r.Contradictory, "report that came again with other facts", "reports that came again with other facts"},
		{r.Unidentified, "report without the account's identifier that others of this week have", "reports without the account's identifier that others of this week have"},
		{r.Skipped.Others, "log record of another program", "log records of other programs"},
	} {
		if l.n > 0 {
			left = append(left, "  "+counted(l.n, l.one, l.many)+"\n")
		}
	}
	if len(left) > 0 {
		b.WriteString("\nNot counted:\n" + strings.Join(left, ""))
	}
	_, err := io.WriteString(stdout, b.String())
	return err
}

func writeWeekly(b *strings.Builder, list []report.Reading, low float64) {
	var rows [][]string
	for _, l := range list {
		rows = append(rows, noted([]string{l.Email, l.Service, given(l.Name), percent(l.Used, low), reset(l.ResetsAt)}, "", l.Shared))
	}
	writeTable(b, "PERSON SERVICE LIMIT USED RESET", rows)
}

// noted adds what is to say about a row at its end. Of two people with one address
// nobody can say which one the staff list means.
func noted(row []string, note string, shared bool) []string {
	if shared {
		note = strings.TrimPrefix(note+"; address used by more than one account", "; ")
	}
	if note == "" {
		return row
	}
	return append(row, note)
}

// writeTable writes the rows below their heads, or that there is nobody. The heads
// are apart by spaces and have an underscore for a space of their own.
func writeTable(b *strings.Builder, heads string, rows [][]string) {
	if len(rows) == 0 {
		b.WriteString("  nobody\n")
		return
	}
	// Each cell ends in a tab, or the last one of a row would not count for the width
	// of its column. That leaves spaces at the end of the lines.
	var padded strings.Builder
	table := tabwriter.NewWriter(&padded, 0, 0, 2, ' ', 0)
	fmt.Fprintf(table, "  %s\t\n", strings.ReplaceAll(strings.Join(strings.Fields(heads), "\t"), "_", " "))
	for _, row := range rows {
		cells := make([]string, len(row))
		for i, cell := range row {
			cells[i] = printable(cell)
		}
		fmt.Fprintf(table, "  %s\t\n", strings.Join(cells, "\t"))
	}
	_ = table.Flush() // A strings.Builder takes everything.
	for line := range strings.Lines(padded.String()) {
		b.WriteString(strings.TrimRight(line, " \n") + "\n")
	}
}

func counted(n int, one, many string) string {
	if n == 1 {
		return "1 " + one
	}
	return fmt.Sprintf("%d %s", n, many)
}

// printable quotes a text that holds what a terminal would act on or not show. It
// is always one line.
func printable(text string) string {
	if !utf8.ValidString(text) || strings.ContainsFunc(text, func(r rune) bool { return !unicode.IsPrint(r) }) {
		return strconv.Quote(text)
	}
	return text
}

func given(text string) string {
	if text == "" {
		return notReported
	}
	return text
}

// exact is a percentage with all its digits.
func exact(n float64) string { return strconv.FormatFloat(n, 'f', -1, 64) }

// percent is cut to two digits after the point and not rounded. It keeps all digits
// when the shorter number would be on the other side of the bound.
func percent(n *float64, bound float64) string {
	if n == nil {
		return notReported
	}
	text := exact(*n)
	if point := strings.IndexByte(text, '.'); point >= 0 && len(text) > point+3 {
		cut := strings.TrimRight(strings.TrimRight(text[:point+3], "0"), ".")
		if shown, err := strconv.ParseFloat(cut, 64); err == nil && (shown >= bound) == (*n >= bound) {
			text = cut
		}
	}
	return text + "%"
}

func window(d time.Duration) string {
	const day = 24 * time.Hour
	switch {
	case d == 0:
		return notReported
	case d%day == 0:
		return counted(int(d/day), "day", "days")
	case d%time.Hour == 0:
		return counted(int(d/time.Hour), "hour", "hours")
	}
	return d.String()
}

func reset(at time.Time) string {
	if at.IsZero() {
		return notReported
	}
	if at.Truncate(time.Minute).Equal(at) {
		return at.Format("2006-01-02 15:04")
	}
	return at.Format("2006-01-02 15:04:05.999999999") // Another reset can be in the same minute.
}

type (
	usageReportJSON struct {
		Schema     costSchema             `json:"schema"`
		Week       string                 `json:"week"`
		From       time.Time              `json:"from"`
		To         time.Time              `json:"to"` // the first moment after the week
		Near       float64                `json:"near_percent"`
		Low        float64                `json:"low_percent"`
		Staff      int                    `json:"staff"`
		Seen       []usagePersonJSON      `json:"seen"`
		NotSeen    []string               `json:"not_seen"`
		Close      []usageReadingJSON     `json:"close_to_limit"`
		Barely     []usageReadingJSON     `json:"barely_used"`
		Unclear    []usageReadingJSON     `json:"not_enough_data"`
		Personal   []usageTokensJSON      `json:"personal_tokens"`
		NotCounted usageReportSkippedJSON `json:"not_counted"`
	}
	usagePersonJSON struct {
		Email   string `json:"email"`
		Shared  bool   `json:"shared_address"` // used by more than one account
		Days    int    `json:"days"`
		OnStaff bool   `json:"on_staff_list"`
	}
	// usageReadingJSON has null for what is not reported.
	usageReadingJSON struct {
		Email         string     `json:"email"`
		Shared        bool       `json:"shared_address"`
		Service       string     `json:"service"`
		Limit         *string    `json:"limit"`
		WindowSeconds *int64     `json:"window_seconds"`
		UsedPercent   *float64   `json:"used_percent"`
		ResetsAt      *time.Time `json:"resets_at"`
	}
	usageTokensJSON struct {
		Email      string `json:"email"`
		Shared     bool   `json:"shared_address"`
		Service    string `json:"service"`
		Total      *int64 `json:"total"`
		Input      *int64 `json:"input"`
		Output     *int64 `json:"output"`
		CacheRead  *int64 `json:"cache_read"`
		CacheWrite *int64 `json:"cache_write"`
		Complete   bool   `json:"complete"`
	}
	usageReportSkippedJSON struct {
		Unverified int `json:"unverified"`
		Lines      int `json:"unreadable_lines"`
		Reports    int `json:"unreadable_reports"`
		Contradict int `json:"contradictory_reports"`
		NoSubject  int `json:"reports_without_subject"`
		Others     int `json:"other_records"`
	}
)

func writeUsageReportJSON(stdout io.Writer, r report.Report) error {
	out := usageReportJSON{
		Schema: costSchema{Version: "1.0.0"}, Week: r.Week.String(), From: r.Week.Start(), To: r.Week.End(),
		Near: r.Bounds.Near, Low: r.Bounds.Low, Staff: r.Staff, Seen: []usagePersonJSON{}, NotSeen: append([]string{}, r.NotSeen...),
		Close: readingsJSON(r.Close), Barely: readingsJSON(r.Barely), Unclear: readingsJSON(r.Unclear), Personal: []usageTokensJSON{},
		NotCounted: usageReportSkippedJSON{r.Unverified, r.Skipped.Lines, r.Skipped.Reports, r.Contradictory, r.Unidentified, r.Skipped.Others},
	}
	for _, p := range r.Seen {
		out.Seen = append(out.Seen, usagePersonJSON{p.Email, p.Shared, p.Days, p.OnStaff})
	}
	for _, u := range r.Personal {
		n := func(kind report.Kind) *int64 {
			if count, ok := u.Counts[kind]; ok {
				return &count
			}
			return nil
		}
		out.Personal = append(out.Personal, usageTokensJSON{u.Email, u.Shared, u.Service, n(report.Total), n(report.Input), n(report.Output), n(report.CacheRead), n(report.CacheWrite), u.Complete})
	}
	text, err := json.MarshalIndent(out, "", "  ")
	if err != nil {
		return err
	}
	_, err = io.WriteString(stdout, escapedJSON(string(text))+"\n")
	return err
}

func readingsJSON(list []report.Reading) []usageReadingJSON {
	out := []usageReadingJSON{}
	for _, l := range list {
		r := usageReadingJSON{Email: l.Email, Shared: l.Shared, Service: l.Service, UsedPercent: l.Used}
		if l.Name != "" {
			r.Limit = &l.Name
		}
		if seconds := int64(l.Window / time.Second); seconds > 0 {
			r.WindowSeconds = &seconds
		}
		if !l.ResetsAt.IsZero() {
			r.ResetsAt = &l.ResetsAt
		}
		out = append(out, r)
	}
	return out
}

// escapedJSON writes what a terminal would act on or not show as \u escapes, which
// mean the same in JSON. encoding/json does that only below U+0020.
func escapedJSON(text string) string {
	var b strings.Builder
	for _, r := range text {
		switch {
		case r == '\n' || unicode.IsPrint(r):
			b.WriteRune(r)
		case r > 0xffff:
			high, low := (r-0x10000)>>10+0xd800, (r-0x10000)&0x3ff+0xdc00
			fmt.Fprintf(&b, `\u%04x\u%04x`, high, low)
		default:
			fmt.Fprintf(&b, `\u%04x`, r)
		}
	}
	return b.String()
}
