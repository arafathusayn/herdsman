package sqlite

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"runtime"
	"runtime/debug"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/arafathusayn/herdsman/internal/cloud/figures"
	"github.com/arafathusayn/herdsman/internal/cloud/guard"
	"github.com/arafathusayn/herdsman/internal/cloud/usage"
	"github.com/arafathusayn/herdsman/internal/cloud/usage/usagetest"
)

// factsRole has the number of facts that the other process makes: of reports, and a tenth of
// that of entries in projects.
const factsRole = "HERDSMAN_TEST_USAGE_FACTS"

// What a computer sends in a year, made in SQL: a tenth of it activity, a half tokens, and
// the rest readings of a weekly limit whose reset is never quite the same.
const (
	numbersSQL = `WITH RECURSIVE n(i) AS (SELECT 0 UNION ALL SELECT i + 1 FROM n WHERE i + 1 < ?1), f AS (SELECT i, format('person_%04d', i % 500) AS who, ?2 + (i / 500 % 365) * 86400000 AS day FROM n) `
	reportsSQL = `INSERT INTO usage_report(number, person, id, fact, set_aside, service, account, name, window_ns, used, resets_at, applies, complete, total, input, output) ` + numbersSQL + `
		SELECT i + 1, who, format('%032x', i), CASE WHEN i / 500 % 10 = 0 THEN 'active' WHEN i / 500 % 10 < 6 THEN 'tokens' ELSE 'limit' END, 0,
			iif(i % 3, 'claude', 'codex'), iif(i % 2, 'company', 'personal'), 'seven_day', 604800000000000, i % 100, ?2 + (i / 500 % 365 / 7 + 1) * 604800000 + 86400000 + i % 100000, 1, 1, 1000 + i % 7, 10, 20 FROM f`
	seenSQL    = `INSERT INTO usage_seen(report, person, at) ` + numbersSQL + `SELECT i + 1, who, day + i % 40000000 FROM f`
	entriesSQL = `INSERT INTO usage_entry(person, installation, session, run, service, model, day, project, membership, repository, link, account, clock, server_at, took_ms, first_at, last_at, set_aside, complete, total, input, output) ` + numbersSQL + `
		SELECT who, 'installation', format('%032x', i), '1', 'claude', 'model', day, format('project_%02d', i % 500 / 10), 1, 'repository', 1, 'company', 'clock', day, 1, day + 1000, day + 2000, 0, 1, 1000, 10, 20 FROM f`
)

// mostMemory is the most that this process had so far, in bytes.
func mostMemory(t *testing.T) int64 {
	t.Helper()
	var used syscall.Rusage
	must(t, syscall.Getrusage(syscall.RUSAGE_SELF, &used))
	if runtime.GOOS == "darwin" {
		return int64(used.Maxrss)
	}
	return int64(used.Maxrss) << 10
}

// TestOneWhoAsksAboutAYear is no test by itself. It is the other process of the next one.
func TestOneWhoAsksAboutAYear(t *testing.T) {
	facts, err := strconv.Atoi(os.Getenv(factsRole))
	if err != nil {
		t.Skip("only as another process")
	}
	site := newSignIns(t)
	w := site.world(t)
	who := w.Who(signInFirst(t, w, "admin"))
	first := usagetest.Monday.AddDate(-1, 0, 0)
	site.s.limit = 4 << 30
	if _, err := site.s.w.Exec("PRAGMA max_page_count = 1000000"); err != nil {
		t.Fatal(err)
	}
	for _, part := range []struct {
		query string
		n     int
	}{{reportsSQL, facts}, {seenSQL, facts}, {entriesSQL, facts / 10}} {
		_, err := site.s.w.Exec(part.query, part.n, first.UnixMilli())
		must(t, err)
	}
	rights, err := guard.Table()
	must(t, err)
	one := func(...any) int { return 1000 }
	f, err := figures.New(t.Context(), figures.Options{Policy: rights, Store: site.s.Figures(), SignIns: w.Service,
		Rules: func() *usage.Projects { return &usage.Projects{} },
		Measure: figures.Measure{Most: 4 << 20, Person: func(p usage.PersonUse) int { return one(p) }, Work: func(m usage.MemberUse) int { return one(m) },
			Total: func(p figures.ProjectTotal) int { return one(p) }, Uses: func(u []usage.Use) int { return one(u) }}})
	must(t, err)
	year := figures.Days{First: first.Format(time.DateOnly), Last: first.AddDate(0, 0, 364).Format(time.DateOnly)}
	debug.FreeOSMemory()
	before, begun := mostMemory(t), time.Now()
	over, waited := make(chan bool), make(chan time.Duration)
	go func() { // Everybody else asks short questions in the meantime.
		var longest time.Duration
		for n := 0; ; n++ {
			select {
			case <-over:
				if n < 10 {
					t.Errorf("%d other questions, which shows nothing", n)
				}
				waited <- longest
				return
			default:
				begun := time.Now()
				if _, err := site.s.Status(context.Background()); err != nil {
					t.Error(err)
				}
				longest = max(longest, time.Since(begun))
			}
		}
	}()
	people, err := f.People(t.Context(), who, figures.AboutPeople{Days: year}, figures.Page{})
	close(over)
	others := <-waited
	must(t, err)
	asked := time.Since(begun)
	rows, err := f.Work(t.Context(), who, figures.AboutWork{Days: year}, figures.Page{})
	must(t, err)
	if len(people.People) != 100 || people.Next == "" || len(people.Total) != 4 || len(rows.Rows) != 100 || len(rows.Totals) != 10 {
		t.Errorf("%d people, %d sums, %d rows and %d totals", len(people.People), len(people.Total), len(rows.Rows), len(rows.Totals))
	}
	fmt.Println("people took", asked.Milliseconds())
	fmt.Println("microseconds that others waited", others.Microseconds())
	fmt.Println("work took", (time.Since(begun) - asked).Milliseconds())
	fmt.Println("memory grew", mostMemory(t)-before)
}

// The memory of one page depends on the page, and not on how much there is.
func TestAPageAboutAYearNeedsLittleMemory(t *testing.T) {
	info, ok := debug.ReadBuildInfo()
	if testing.Short() || ok && slices.Contains(info.Settings, debug.BuildSetting{Key: "-race", Value: "true"}) {
		t.Skip("it measures a process, which has to be an ordinary one")
	}
	grew := func(facts int) (bytes int64) {
		cmd := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestOneWhoAsksAboutAYear$", "-test.v")
		cmd.Env = append(os.Environ(), factsRole+"="+strconv.Itoa(facts), "GOMAXPROCS=2")
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("%v\n%s", err, out)
		}
		_, after, found := strings.Cut(string(out), "memory grew ")
		line, _, _ := strings.Cut(after, "\n")
		bytes, err = strconv.ParseInt(line, 10, 64)
		if !found || err != nil {
			t.Fatalf("no number in\n%s", out)
		}
		t.Logf("%d reports: %s", facts, strings.ReplaceAll(string(out), "\n", "; "))
		return bytes
	}
	// SQLite keeps up to 32 MiB of pages for its reader, whatever is asked. Before the rows of
	// others stayed out of memory, 400,000 reports needed 370 MB.
	if most := grew(400_000); most > 80<<20 {
		t.Errorf("a page grew the process by %d MB", most>>20)
	}
}
