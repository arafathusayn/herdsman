// Package memory keeps the Cloud's usage in memory, for tests and as the smallest
// example of the two stores.
package memory

import (
	"context"
	"maps"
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
}

// SetMembership notes when a person was in a project.
func (s *Store) SetMembership(project, person string, generation int64, i usage.Interval) {
	set(s, &s.memberships, linkKey{project, person, generation}, i)
}

// SetLink notes when a repository was linked to a project.
func (s *Store) SetLink(project, repository string, generation int64, i usage.Interval) {
	set(s, &s.links, linkKey{project, repository, generation}, i)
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
}

func (s *Store) write(ctx context.Context, do func(*change) error) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	c := &change{s, map[reportKey]usage.Kept{}, map[entryKey]usage.Entry{}}
	if err := do(c); err != nil {
		return err
	}
	if s.reports == nil {
		s.reports, s.entries = map[reportKey]usage.Kept{}, map[entryKey]usage.Entry{}
	}
	maps.Copy(s.reports, c.reports)
	maps.Copy(s.entries, c.entries)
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
		return k, true, nil
	}
	k, found := c.store.reports[key]
	return k, found, nil
}

func (c *change) PutReport(k usage.Kept) error {
	c.reports[reportKey{k.Person, k.ID}] = k
	return nil
}

// plain makes equal days equal keys.
func plain(from usage.Source, series usage.Series) entryKey {
	series.Day = time.Unix(series.Day.Unix(), 0).UTC()
	return entryKey{from, series}
}

func (c *change) Entry(from usage.Source, series usage.Series) (usage.Entry, bool, error) {
	key := plain(from, series)
	if e, found := c.entries[key]; found {
		return e, true, nil
	}
	e, found := c.store.entries[key]
	return e, found, nil
}

func (c *change) PutEntry(e usage.Entry) error {
	c.entries[plain(e.Source, e.Series)] = e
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

// EachReport implements usage.ReportStore.
func (s *Store) EachReport(ctx context.Context, q usage.Question, take func(usage.Kept)) error {
	s.mu.RLock()
	defer s.mu.RUnlock()
	for _, k := range s.reports {
		if q.LetsReport(k) {
			take(k)
		}
	}
	return ctx.Err()
}

// EachEntry implements usage.ProjectStore.
func (s *Store) EachEntry(ctx context.Context, project string, q usage.Question, take func(usage.Entry)) error {
	s.mu.RLock()
	defer s.mu.RUnlock()
	for _, e := range s.entries {
		if q.LetsEntry(project, e) {
			take(e)
		}
	}
	return ctx.Err()
}
