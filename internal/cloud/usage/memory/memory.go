// Package memory keeps the Cloud's usage in memory, for tests and as the smallest
// example of the two stores.
package memory

import (
	"context"
	"maps"
	"slices"
	"sync"
	"time"

	"github.com/arafathusayn/herdsman/internal/cloud/usage"
)

type reportKey struct{ person, id string }

type entryKey struct {
	usage.Source
	usage.Series
}

type linkKey struct {
	project, other string
	generation     int64
}

// Store is a usage.ReportStore and a usage.ProjectStore. Its zero value is empty.
type Store struct {
	mu          sync.RWMutex
	reports     map[reportKey]usage.Kept
	entries     map[entryKey]usage.Entry
	memberships map[linkKey]usage.Interval
	links       map[linkKey]usage.Interval
	clocks      map[string]time.Time // the end of each run of the Cloud's clock
	run         usage.ClockRun       // the one that goes on
	latest      time.Time            // the latest date that the Cloud has written
	used        map[string]int64     // the bytes of each person
}

// Again gives another store with what this one keeps, as after a restart.
func (s *Store) Again() *Store {
	s.mu.Lock()
	defer s.mu.Unlock()
	again := &Store{
		reports: maps.Clone(s.reports), entries: maps.Clone(s.entries), memberships: maps.Clone(s.memberships),
		links: maps.Clone(s.links), clocks: maps.Clone(s.clocks), run: s.run, latest: s.latest,
		used: maps.Clone(s.used),
	}
	for key, k := range again.reports {
		again.reports[key] = ownKept(k)
	}
	for key, e := range again.entries {
		again.entries[key] = ownEntry(e)
	}
	return again
}

// SetMembership notes when a person was in a project.
func (s *Store) SetMembership(project, person string, generation int64, i usage.Interval) {
	set(s, &s.memberships, linkKey{project, person, generation}, i)
}

// SetLink notes when a repository was linked to a project.
func (s *Store) SetLink(project, repository string, generation int64, i usage.Interval) {
	set(s, &s.links, linkKey{project, repository, generation}, i)
}

// Date gives the date of what happens when the Cloud's clock shows now: the start or the
// end of a membership, a link or a term. It is always after the latest date so far.
func (s *Store) Date(now time.Time) time.Time {
	s.mu.Lock()
	defer s.mu.Unlock()
	if now = now.UTC().Truncate(time.Millisecond); !now.After(s.latest) {
		now = s.latest.Add(time.Millisecond)
	}
	s.latest = now
	return now
}

func set(s *Store, in *map[linkKey]usage.Interval, key linkKey, i usage.Interval) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if *in == nil {
		*in = map[linkKey]usage.Interval{}
	}
	(*in)[key] = i
}

// change is a usage.ReportTx and a usage.ProjectTx. What it wrote reaches the store
// only at the end.
type change struct {
	store   *Store
	reports map[reportKey]usage.Kept
	entries map[entryKey]usage.Entry
	latest  time.Time
	run     usage.ClockRun
	ends    map[string]time.Time
	used    map[string]int64
}

func (s *Store) write(ctx context.Context, do func(*change) error) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	c := &change{s, map[reportKey]usage.Kept{}, map[entryKey]usage.Entry{}, s.latest, s.run, maps.Clone(s.clocks), maps.Clone(s.used)}
	if err := do(c); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err // It ended before the change or while it ran.
	}
	if s.reports == nil {
		s.reports, s.entries = map[reportKey]usage.Kept{}, map[entryKey]usage.Entry{}
	}
	maps.Copy(s.reports, c.reports)
	maps.Copy(s.entries, c.entries)
	s.latest, s.run, s.clocks, s.used = c.latest, c.run, c.ends, c.used
	return nil
}

// WriteReports implements usage.ReportStore.
func (s *Store) WriteReports(ctx context.Context, do func(usage.ReportTx) error) error {
	return s.write(ctx, func(c *change) error { return do(c) })
}

// WriteProjects implements usage.ProjectStore.
func (s *Store) WriteProjects(ctx context.Context, do func(usage.ProjectTx) error) error {
	return s.write(ctx, func(c *change) error { return do(c) })
}

func (c *change) Report(person, id string) (usage.Kept, bool, error) {
	key := reportKey{person, id}
	if k, found := c.reports[key]; found {
		return ownKept(k), true, nil
	}
	k, found := c.store.reports[key]
	return ownKept(k), found, nil
}

// Used implements usage.RoomTx.
func (c *change) Used(person string) (int64, error) { return c.used[person], nil }

func (c *change) use(person string, bytes int64) {
	if c.used == nil {
		c.used = map[string]int64{}
	}
	c.used[person] += bytes
}

func (c *change) PutReport(k usage.Kept) error {
	size := k.Size()
	if old, found, _ := c.Report(k.Person, k.ID); found {
		size -= old.Size()
	}
	c.use(k.Person, size)
	c.reports[reportKey{k.Person, k.ID}] = ownKept(k)
	return nil
}

// ownKept and ownEntry copy everything that a row points to. Without them, somebody who
// changes what they read would change the store without a write.
func ownKept(k usage.Kept) usage.Kept {
	k.Seen = slices.Clone(k.Seen)
	switch f := k.Fact.(type) {
	case usage.Limit:
		if f.Used != nil {
			used := *f.Used
			f.Used = &used
		}
		k.Fact = f
	case usage.Tokens:
		f.Tally = ownTally(f.Tally)
		k.Fact = f
	}
	return k
}

func ownEntry(e usage.Entry) usage.Entry {
	e.Tally = ownTally(e.Tally)
	return e
}

func ownTally(t usage.Tally) usage.Tally {
	t.Counts, t.Tops = maps.Clone(t.Counts), maps.Clone(t.Tops)
	return t
}

// plain makes equal days equal keys.
func plain(from usage.Source, series usage.Series) entryKey {
	series.Day = time.Unix(series.Day.Unix(), 0).UTC()
	return entryKey{from, series}
}

func (c *change) Entry(from usage.Source, series usage.Series) (usage.Entry, bool, error) {
	key := plain(from, series)
	if e, found := c.entries[key]; found {
		return ownEntry(e), true, nil
	}
	e, found := c.store.entries[key]
	return ownEntry(e), found, nil
}

func (c *change) PutEntry(e usage.Entry) error {
	size := e.Size()
	if old, found, _ := c.Entry(e.Source, e.Series); found {
		size -= old.Size()
	}
	c.use(e.Person, size)
	c.entries[plain(e.Source, e.Series)] = ownEntry(e)
	return nil
}

func (c *change) Membership(project, person string, generation int64) (usage.Interval, bool, error) {
	i, found := c.store.memberships[linkKey{project, person, generation}]
	return i, found, nil
}

func (c *change) Link(project, repository string, generation int64) (usage.Interval, bool, error) {
	i, found := c.store.links[linkKey{project, repository, generation}]
	return i, found, nil
}

func (c *change) Clock(run string) (time.Time, bool, error) {
	end, found := c.ends[run]
	return end, found, nil
}

func (c *change) Run() (usage.ClockRun, error) { return c.run, nil }

func (c *change) BeginRun(run usage.ClockRun) error {
	if c.ends == nil {
		c.ends = map[string]time.Time{}
	}
	if c.run.Name != "" {
		c.ends[c.run.Name] = c.latest
	}
	c.run, c.ends[run.Name] = run, time.Time{}
	return nil
}

func (c *change) Latest() (time.Time, error) { return c.latest, nil }

func (c *change) SetLatest(at time.Time) error {
	if at.After(c.latest) {
		c.latest = at
	}
	return nil
}

// EachReport implements usage.ReportStore.
func (s *Store) EachReport(ctx context.Context, q usage.Question, take func(usage.Kept) error) error {
	s.mu.RLock()
	defer s.mu.RUnlock()
	for _, k := range s.reports {
		if q.LetsReport(k) {
			if err := take(ownKept(k)); err != nil {
				return err
			}
		}
	}
	return ctx.Err()
}

// NextPerson implements usage.ReportStore.
func (s *Store) NextPerson(ctx context.Context, q usage.Question, after string) (person string, found bool, err error) {
	err = s.EachReport(ctx, q, func(k usage.Kept) error {
		if k.Person > after && (!found || k.Person < person) {
			person, found = k.Person, true
		}
		return nil
	})
	return person, found, err
}

// EachTokens implements usage.ReportStore.
func (s *Store) EachTokens(ctx context.Context, q usage.Question, take func(usage.Use) error) error {
	return s.EachReport(ctx, q, func(k usage.Kept) error {
		if t, is := k.Fact.(usage.Tokens); is && !k.SetAside {
			return take(usage.Use{Service: t.Service, Account: t.Account, Counts: t.Counts, Complete: t.Whole()})
		}
		return nil
	})
}

// EachRoom implements usage.ReportStore.
func (s *Store) EachRoom(ctx context.Context, may usage.Filter, take func(string, int64)) error {
	s.mu.RLock()
	defer s.mu.RUnlock()
	for person, used := range s.used {
		if may.Person(person) {
			take(person, used)
		}
	}
	return ctx.Err()
}

// EachEntry implements usage.ProjectStore.
func (s *Store) EachEntry(ctx context.Context, project string, q usage.Question, take func(usage.Entry) error) error {
	s.mu.RLock()
	defer s.mu.RUnlock()
	for _, e := range s.entries {
		if q.LetsEntry(project, e) {
			if err := take(ownEntry(e)); err != nil {
				return err
			}
		}
	}
	return ctx.Err()
}

// NextWork implements usage.ProjectStore.
func (s *Store) NextWork(ctx context.Context, project string, q usage.Question, after usage.Place) (next usage.Place, found bool, err error) {
	err = s.EachEntry(ctx, project, q, func(e usage.Entry) error {
		place := usage.Place{Project: e.Project, Person: e.Person}
		if place.Compare(after) > 0 && (!found || place.Compare(next) < 0) {
			next, found = place, true
		}
		return nil
	})
	return next, found, err
}

// EachWork implements usage.ProjectStore.
func (s *Store) EachWork(ctx context.Context, project string, q usage.Question, take func(usage.Use, time.Time) error) error {
	q.May.Owner = "" // Their own work is in no sum by itself.
	return s.EachEntry(ctx, project, q, func(e usage.Entry) error {
		if !e.SetAside {
			return take(usage.Use{Service: e.Service, Account: e.Account, Counts: e.Counts, Complete: e.Whole()}, e.First)
		}
		return nil
	})
}
