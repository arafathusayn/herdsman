package sqlite

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math"
	"slices"
	"strconv"
	"time"

	"github.com/arafathusayn/herdsman/internal/cloud/usage"
	"github.com/arafathusayn/herdsman/internal/sqlitefile"
)

// Usage is the store of what was used. The memberships and the links that it looks up are
// those of the graph.
func (s *Store) Usage() interface {
	usage.ReportStore
	usage.ProjectStore
} {
	return usageStore{s}
}

type usageStore struct{ s *Store }

// The kinds of links that the past of a record is made of.
const (
	memberOf = "member_of" // from a person to a project
	includes = "includes"  // from a project to a repository
)

// keepRuns is how long a run of the clock stays behind its end: work can be dated by a
// sample for 31 days, and come 7 days late.
const keepRuns = 38 * 24 * time.Hour

// tallyColumns are the columns of a usage.Tally, in the order of usage.Kinds, twice.
const tallyColumns = "total, input, output, cache_read, cache_write, top_total, top_input, top_output, top_cache_read, top_cache_write"

const (
	qReport = `SELECT r.person, r.id, r.fact, r.set_aside, r.service, r.account, r.name, r.window_ns, r.used, r.resets_at, r.applies,
		(SELECT json_group_array(s.at) FROM usage_seen s WHERE s.report = r.number), r.complete, ` + tallyColumns + ` FROM usage_report r `
	qReportByID     = qReport + `WHERE r.person = ? AND r.id = ?`
	qReportsByDay   = qReport + `WHERE r.number IN (SELECT report FROM usage_seen WHERE at >= ? AND at < ?)`
	qReportsOf      = qReport + `WHERE r.number IN (SELECT report FROM usage_seen WHERE at >= ? AND at < ? AND person = ?)`
	qNumberOfReport = `SELECT number FROM usage_report WHERE person = ? AND id = ?`

	qSaveReport = `INSERT INTO usage_report(person, id, fact, set_aside, service, account, name, window_ns, used, resets_at, applies, complete, ` + tallyColumns + `)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(person, id) DO UPDATE SET fact = excluded.fact, set_aside = excluded.set_aside, service = excluded.service, account = excluded.account,
			name = excluded.name, window_ns = excluded.window_ns, used = excluded.used, resets_at = excluded.resets_at, applies = excluded.applies,
			` + newTally
	// These two leave the days alone that stay as they are.
	qForgetSeen = `DELETE FROM usage_seen WHERE report = ? AND at NOT IN (SELECT value FROM json_each(?))`
	qSaveSeen   = `INSERT INTO usage_seen(report, person, at) SELECT ?, ?, value FROM json_each(?) WHERE true ON CONFLICT DO NOTHING`

	newTally = `complete = excluded.complete,
			total = excluded.total, input = excluded.input, output = excluded.output, cache_read = excluded.cache_read, cache_write = excluded.cache_write,
			top_total = excluded.top_total, top_input = excluded.top_input, top_output = excluded.top_output,
			top_cache_read = excluded.top_cache_read, top_cache_write = excluded.top_cache_write`

	seriesColumns = `person, installation, session, run, service, model, day, project, membership, repository, link`

	qEntry = `SELECT ` + seriesColumns + `, account, clock, server_at, took_ms, first_at, last_at, set_aside, complete, ` + tallyColumns + ` FROM usage_entry `
	// A question goes by one of four indexes. The other conditions are the same: ?1 to ?2
	// is the period, ?3 a person and ?4 a project unless they are empty, ?5 the time after
	// which the work began, and ?6 a person whose work is not wanted.
	entryRest = ` AND (?3 = '' OR person = ?3) AND (?4 = '' OR project = ?4) AND first_at > ?5 AND person <> ?6`

	qEntryOf          = qEntry + `WHERE person = ? AND installation = ? AND session = ? AND run = ? AND service = ? AND model = ? AND day = ? AND project = ? AND membership = ? AND repository = ? AND link = ?`
	qEntriesByDay     = qEntry + `INDEXED BY usage_entry_day WHERE day >= ?1 AND day < ?2` + entryRest
	qEntriesByPerson  = qEntry + `INDEXED BY usage_entry_person WHERE person = ?3 AND day >= ?1 AND day < ?2` + entryRest
	qEntriesByBoth    = qEntry + `INDEXED BY usage_entry_series WHERE person = ?3 AND project = ?4 AND day >= ?1 AND day < ?2` + entryRest
	qEntriesByProject = qEntry + `INDEXED BY usage_entry_project WHERE project = ?4 AND day >= ?1 AND day < ?2` + entryRest

	qSaveEntry = `INSERT INTO usage_entry(` + seriesColumns + `, account, clock, server_at, took_ms, first_at, last_at, set_aside, complete, ` + tallyColumns + `)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(` + seriesColumns + `) DO UPDATE SET account = excluded.account, clock = excluded.clock, server_at = excluded.server_at, took_ms = excluded.took_ms,
			first_at = excluded.first_at, last_at = excluded.last_at, set_aside = excluded.set_aside, ` + newTally

	qRoomOf   = `SELECT bytes FROM usage_room WHERE person = ?`
	qRooms    = `SELECT person, bytes FROM usage_room`
	qMoreRoom = `INSERT INTO usage_room(person, bytes) VALUES (?, ?) ON CONFLICT(person) DO UPDATE SET bytes = bytes + excluded.bytes`

	qInterval = `SELECT from_at, to_at FROM link WHERE kind = ? AND src = ? AND dst = ? AND generation = ?`

	qLatest    = `SELECT latest_at FROM installation WHERE one = 1`
	qSetLatest = `UPDATE installation SET latest_at = ?1 WHERE one = 1 AND latest_at < ?1`
	qClock     = `SELECT end_at FROM clock_run WHERE name = ?`
	qRun       = `SELECT name, boot, wall_at, elapsed_ms FROM clock_run WHERE end_at IS NULL`
	// The last run ended at the latest date too, so no date was written in this one.
	qDropRun    = `DELETE FROM clock_run WHERE end_at IS NULL AND EXISTS (SELECT 1 FROM clock_run WHERE end_at = (SELECT latest_at FROM installation WHERE one = 1))`
	qEndRun     = `UPDATE clock_run SET end_at = (SELECT latest_at FROM installation WHERE one = 1) WHERE end_at IS NULL`
	qForgetRuns = `DELETE FROM clock_run WHERE end_at < (SELECT latest_at FROM installation WHERE one = 1) - ?`
	qBeginRun   = `INSERT INTO clock_run(name, boot, wall_at, elapsed_ms) VALUES (?, ?, ?, ?)`
)

// WriteReports implements usage.ReportStore.
func (u usageStore) WriteReports(ctx context.Context, change func(usage.ReportTx) error) error {
	return u.write(ctx, func(tx *usageTx) error { return change(tx) })
}

// WriteProjects implements usage.ProjectStore.
func (u usageStore) WriteProjects(ctx context.Context, change func(usage.ProjectTx) error) error {
	return u.write(ctx, func(tx *usageTx) error { return change(tx) })
}

// write gives the change no date: see usage.ProjectTx.Latest. One that only begins a run
// of the clock may use the reserve: without a later date it adds no row for good. The Cloud begins one at each boot before all else, and
// without it nobody could remove anything to make room.
func (u usageStore) write(ctx context.Context, change func(*usageTx) error) error {
	tx := &usageTx{}
	return u.s.transact(ctx, job{
		reserve: func() bool { return tx.begins && !tx.keeps },
		do: func(c sqlitefile.Conn) error {
			tx = &usageTx{View: View{c: c, s: u.s}}
			if err := change(tx); err != nil {
				return err
			}
			return ctx.Err()
		},
	})
}

// usageTx implements usage.ReportTx and usage.ProjectTx.
type usageTx struct {
	View
	begins bool // a run of the clock
	keeps  bool // work, a report or a later date
}

func (t *usageTx) run(query string, args ...any) error {
	_, err := t.c.Exec(query, args...)
	return err
}

// tallyArgs gives the values of complete and of the tallyColumns. Tops that are not there
// and tops without a number are the same.
func tallyArgs(t usage.Tally) ([]any, error) {
	args, kinds := []any{t.Complete}, usage.Kinds()
	for _, counts := range []usage.Counts{t.Counts, t.Tops} {
		for kind := range counts {
			if !slices.Contains(kinds[:], kind) {
				return nil, fmt.Errorf("no column for tokens of the kind %q", kind)
			}
		}
		for _, kind := range kinds {
			if n, given := counts[kind]; given {
				args = append(args, n)
			} else {
				args = append(args, nil)
			}
		}
	}
	return args, nil
}

func tallyOf(r sqlitefile.Row, column int) usage.Tally {
	t := usage.Tally{Complete: r.Int64(column) == 1, Counts: usage.Counts{}, Tops: usage.Counts{}}
	kinds := usage.Kinds()
	for i, kind := range kinds {
		if at := column + 1 + i; !r.Null(at) {
			t.Counts[kind] = r.Int64(at)
		}
		if at := column + 1 + len(kinds) + i; !r.Null(at) {
			t.Tops[kind] = r.Int64(at)
		}
	}
	if len(t.Tops) == 0 {
		t.Tops = nil
	}
	return t
}

func reportOf(r sqlitefile.Row) (usage.Kept, error) {
	k := usage.Kept{Person: r.Text(0), ID: r.Text(1), SetAside: r.Int64(3) == 1}
	switch fact := r.Text(2); fact {
	case "active":
		k.Fact = usage.Active{}
	case "limit":
		l := usage.Limit{
			Service: r.Text(4), Account: usage.Account(r.Text(5)), Name: r.Text(6), Window: time.Duration(r.Int64(7)),
			ResetsAt: timeOf(r, 9), Applies: r.Int64(10) == 1,
		}
		if !r.Null(8) {
			// The text of a number has all of it.
			used, err := strconv.ParseFloat(r.Text(8), 64)
			if err != nil {
				return k, err
			}
			l.Used = &used
		}
		k.Fact = l
	case "tokens":
		k.Fact = usage.Tokens{Service: r.Text(4), Account: usage.Account(r.Text(5)), Tally: tallyOf(r, 12)}
	default:
		return k, fmt.Errorf("a report of the kind %q", fact)
	}
	var seen []int64
	if err := json.Unmarshal(r.Bytes(11), &seen); err != nil {
		return k, err
	}
	slices.Sort(seen)
	for _, at := range seen {
		k.Seen = append(k.Seen, time.UnixMilli(at).UTC())
	}
	return k, nil
}

// Report implements usage.ReportTx.
func (t *usageTx) Report(person, id string) (k usage.Kept, found bool, err error) {
	err = t.c.Query(qReportByID, []any{person, id}, func(r sqlitefile.Row) (err error) {
		found = true
		k, err = reportOf(r)
		return err
	})
	return k, found, err
}

// Used implements usage.RoomTx.
func (t *usageTx) Used(person string) (bytes int64, err error) {
	_, err = t.one(qRoomOf, []any{person}, func(r sqlitefile.Row) { bytes = r.Int64(0) })
	return bytes, err
}

// EachRoom implements usage.ReportStore.
func (u usageStore) EachRoom(ctx context.Context, may usage.Filter, take func(string, int64)) error {
	return u.s.Read(ctx, func(v View) error { return v.eachRoom(ctx, may, take) })
}

func (v View) eachRoom(ctx context.Context, may usage.Filter, take func(string, int64)) error {
	query, args := qRooms, []any(nil)
	if !may.All {
		query, args = qRooms+` WHERE person = ?`, []any{may.Owner}
	}
	return v.c.Query(query, args, func(r sqlitefile.Row) error {
		take(r.Text(0), r.Int64(1))
		return ctx.Err()
	})
}

// PutReport implements usage.ReportTx.
func (t *usageTx) PutReport(k usage.Kept) error {
	t.keeps = true
	old, found, err := t.Report(k.Person, k.ID)
	if err != nil {
		return err
	}
	more := k.Size()
	if found {
		more -= old.Size()
	}
	if err := t.run(qMoreRoom, k.Person, more); err != nil {
		return err
	}
	args := []any{k.Person, k.ID, "active", k.SetAside, nil, nil, nil, nil, nil, nil, nil}
	var tally [11]any // NULL for what is not about tokens
	switch f := k.Fact.(type) {
	case usage.Active:
	case usage.Limit:
		var used any
		if f.Used != nil {
			used = *f.Used
		}
		args = append(args[:2], "limit", k.SetAside, f.Service, string(f.Account), f.Name, int64(f.Window), used, when(f.ResetsAt), f.Applies)
	case usage.Tokens:
		args = append(args[:2], "tokens", k.SetAside, f.Service, string(f.Account), nil, nil, nil, nil, nil)
		values, err := tallyArgs(f.Tally)
		if err != nil {
			return err
		}
		copy(tally[:], values)
	default:
		return fmt.Errorf("no columns for a report about a %T", f)
	}
	seen := make([]int64, len(k.Seen))
	for i, at := range k.Seen {
		seen[i] = at.UnixMilli()
	}
	list, err := json.Marshal(seen)
	if err != nil {
		return err
	}
	if err := t.run(qSaveReport, append(args, tally[:]...)...); err != nil {
		return err
	}
	var number int64
	if _, err := t.one(qNumberOfReport, []any{k.Person, k.ID}, func(r sqlitefile.Row) { number = r.Int64(0) }); err != nil {
		return err
	}
	if err := t.run(qForgetSeen, number, string(list)); err != nil {
		return err
	}
	return t.run(qSaveSeen, number, k.Person, string(list))
}

// EachReport implements usage.ReportStore.
func (u usageStore) EachReport(ctx context.Context, q usage.Question, take func(usage.Kept)) error {
	return u.s.Read(ctx, func(v View) error { return v.eachReport(ctx, q, take) })
}

func (v View) eachReport(ctx context.Context, q usage.Question, take func(usage.Kept)) error {
	query, args := qReportsByDay, []any{q.In.From.UnixMilli(), q.In.To.UnixMilli()}
	person := q.Person
	if !q.May.All {
		if q.May.Owner == "" || person != "" && person != q.May.Owner {
			return ctx.Err()
		}
		person = q.May.Owner
	}
	if person != "" {
		query, args = qReportsOf, append(args, person)
	}
	return v.c.Query(query, args, func(r sqlitefile.Row) error {
		k, err := reportOf(r)
		if err = errors.Join(err, ctx.Err()); err == nil {
			take(k)
		}
		return err
	})
}

func seriesArgs(from usage.Source, s usage.Series) []any {
	return []any{from.Person, from.Installation, s.Session, s.Run, s.Service, s.Model, s.Day.UnixMilli(), s.Project, s.Membership, s.Repository, s.Link}
}

func entryOf(r sqlitefile.Row) usage.Entry {
	return usage.Entry{
		Source: usage.Source{Person: r.Text(0), Installation: r.Text(1)},
		Series: usage.Series{
			Session: r.Text(2), Run: r.Text(3), Service: r.Text(4), Model: r.Text(5), Day: timeOf(r, 6),
			Project: r.Text(7), Membership: r.Int64(8), Repository: r.Text(9), Link: r.Int64(10),
		},
		Account: usage.Account(r.Text(11)),
		Sample:  usage.Sample{Clock: r.Text(12), Server: timeOf(r, 13), Took: time.Duration(r.Int64(14)) * time.Millisecond},
		First:   timeOf(r, 15), Last: timeOf(r, 16), SetAside: r.Int64(17) == 1,
		Tally: tallyOf(r, 18),
	}
}

// Entry implements usage.ProjectTx.
func (t *usageTx) Entry(from usage.Source, series usage.Series) (e usage.Entry, found bool, err error) {
	found, err = t.one(qEntryOf, seriesArgs(from, series), func(r sqlitefile.Row) { e = entryOf(r) })
	return e, found, err
}

// PutEntry implements usage.ProjectTx.
func (t *usageTx) PutEntry(e usage.Entry) error {
	t.keeps = true
	old, found, err := t.Entry(e.Source, e.Series)
	if err != nil {
		return err
	}
	more := e.Size()
	if found {
		more -= old.Size()
	}
	if err := t.run(qMoreRoom, e.Person, more); err != nil {
		return err
	}
	tally, err := tallyArgs(e.Tally)
	if err != nil {
		return err
	}
	args := append(seriesArgs(e.Source, e.Series), string(e.Account), e.Sample.Clock, e.Sample.Server.UnixMilli(), e.Sample.Took.Milliseconds(),
		e.First.UnixMilli(), e.Last.UnixMilli(), e.SetAside)
	return t.run(qSaveEntry, append(args, tally...)...)
}

// part is one of the queries that a question about projects is made of.
type part struct {
	query string
	args  []any
}

// parts gives the queries for a question. No entry is in two of them.
func parts(project string, q usage.Question) (all []part) {
	add := func(person, project string, since int64, except string) {
		query := qEntriesByDay
		switch {
		case person != "" && project != "":
			query = qEntriesByBoth
		case person != "":
			query = qEntriesByPerson
		case project != "":
			query = qEntriesByProject
		}
		all = append(all, part{query, []any{q.In.From.UnixMilli(), q.In.To.UnixMilli(), person, project, since, except}})
	}
	const ever = math.MinInt64
	if q.May.All {
		add(q.Person, project, ever, "")
		return all
	}
	owner := q.May.Owner
	if owner != "" && (q.Person == "" || q.Person == owner) {
		add(owner, project, ever, "")
	}
	for _, id := range slices.Sorted(maps.Keys(q.May.Projects)) {
		if id != "" && (project == "" || project == id) {
			add(q.Person, id, q.May.Projects[id].UnixMilli(), owner)
		}
	}
	return all
}

// EachEntry implements usage.ProjectStore. All parts see one state of the data.
func (u usageStore) EachEntry(ctx context.Context, project string, q usage.Question, take func(usage.Entry)) error {
	return u.s.Read(ctx, func(v View) error { return v.eachEntry(ctx, project, q, take) })
}

func (v View) eachEntry(ctx context.Context, project string, q usage.Question, take func(usage.Entry)) error {
	for _, part := range parts(project, q) {
		if err := v.c.Query(part.query, part.args, func(r sqlitefile.Row) error {
			if err := ctx.Err(); err != nil {
				return err
			}
			take(entryOf(r))
			return nil
		}); err != nil {
			return err
		}
	}
	return nil
}

// Membership implements usage.Past.
func (t *usageTx) Membership(project, person string, generation int64) (usage.Interval, bool, error) {
	return t.interval(memberOf, person, project, generation)
}

// Link implements usage.Past.
func (t *usageTx) Link(project, repository string, generation int64) (usage.Interval, bool, error) {
	return t.interval(includes, project, repository, generation)
}

func (t *usageTx) interval(kind, from, to string, generation int64) (i usage.Interval, found bool, err error) {
	found, err = t.one(qInterval, []any{kind, from, to, generation}, func(r sqlitefile.Row) {
		i = usage.Interval{From: timeOf(r, 0), To: timeOf(r, 1)}
	})
	return i, found, err
}

// Latest implements usage.ProjectTx.
func (t *usageTx) Latest() (at time.Time, err error) {
	_, err = t.one(qLatest, nil, func(r sqlitefile.Row) { at = timeOf(r, 0) })
	return at, err
}

// SetLatest implements usage.ProjectTx.
func (t *usageTx) SetLatest(at time.Time) error {
	n, err := t.c.Exec(qSetLatest, at.UnixMilli())
	t.keeps = t.keeps || n > 0
	return err
}

// Clock implements usage.Past.
func (t *usageTx) Clock(run string) (end time.Time, found bool, err error) {
	found, err = t.one(qClock, []any{run}, func(r sqlitefile.Row) { end = timeOf(r, 0) })
	return end, found, err
}

// Run implements usage.ProjectTx.
func (t *usageTx) Run() (run usage.ClockRun, err error) {
	_, err = t.one(qRun, nil, func(r sqlitefile.Row) {
		run = usage.ClockRun{Name: r.Text(0), Begun: usage.ClockReading{Boot: r.Text(1), Wall: timeOf(r, 2), Elapsed: time.Duration(r.Int64(3)) * time.Millisecond}}
	})
	return run, err
}

// BeginRun implements usage.ProjectTx. It also removes the runs that no work can need: the
// old ones, and the one that ends when no date was written in it. So a server that starts
// again and again keeps at most one row for each date that was written.
func (t *usageTx) BeginRun(run usage.ClockRun) error {
	t.begins = true
	if err := t.run(qDropRun); err != nil {
		return err
	}
	if err := t.run(qEndRun); err != nil {
		return err
	}
	if err := t.run(qForgetRuns, keepRuns.Milliseconds()); err != nil {
		return err
	}
	return t.run(qBeginRun, run.Name, run.Begun.Boot, run.Begun.Wall.UnixMilli(), run.Begun.Elapsed.Milliseconds())
}
