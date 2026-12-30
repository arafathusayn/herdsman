package projects

import (
	"maps"
	"slices"
	"time"
)

// Session is one session of a tool, from before its start to its end.
type Session struct {
	Service      string
	NamesAccount bool // the tool says which account it uses
	Reserved     Moment
	Era          int // of the clock, when it was reserved
	// Origin is the latest origin of all moments since then. With it, no time that the tool
	// gave turns into a moment after the real one, however many small steps the clock made.
	Origin    time.Time
	Confirmed bool
	Checkout  Checkout // the folder at the start
	Checked   bool     // the last look at the folder gave the same
	Stopped   Reason   // for good; empty while it can count
	// Companies has every account that was one of an organisation at any time of the
	// session, as "service:account". None of them becomes the person's own in it.
	Companies map[string]bool

	gaps map[Account]gap
}

// note takes in how far the time of day is ahead.
func (s *Session) note(now Moment) {
	if origin := now.origin(); now.Boot != "" && origin.After(s.Origin) {
		s.Origin = origin
	}
}

func (s *Session) follow(terms Terms) {
	for _, account := range slices.Concat(terms.Accounts, terms.Others) {
		s.Companies[account] = true
	}
}

// gap says that work was lost in a run. No series until that day is complete.
type gap struct{ run, until string }

func (s *Session) lose(whose Account, g gap) {
	if before := s.gaps[whose]; before.run == g.run {
		g.until = max(g.until, before.until)
	}
	s.gaps[whose] = g
}

// whole says whether a series that begins now has all work of its day.
func (s *Session) whole(whose Account, run, date string) bool {
	g := s.gaps[whose]
	return g.run != run || date > g.until
}

// clone gives a copy that shares nothing, and has its maps also when s had none.
func (s Session) clone() Session {
	companies, gaps := map[string]bool{}, map[Account]gap{}
	maps.Copy(companies, s.Companies)
	maps.Copy(gaps, s.gaps)
	s.Checkout, s.Companies, s.gaps = s.Checkout.clone(), companies, gaps
	return s
}

// Checkout is what the folder of a session was at one moment.
type Checkout struct {
	Device, File uint64 // the folder itself, as the system numbers it
	// Remotes has all addresses of each remote, for fetching and for pushing, in the
	// Cloud's spelling. One that has no such spelling is empty.
	Remotes map[string][]string
}

func (c Checkout) clone() Checkout {
	c.Remotes = maps.Clone(c.Remotes)
	for name, addresses := range c.Remotes {
		c.Remotes[name] = slices.Compact(slices.Sorted(slices.Values(addresses)))
	}
	return c
}

func (c Checkout) same(o Checkout) bool {
	return c.Device == o.Device && c.File == o.File && maps.EqualFunc(c.clone().Remotes, o.clone().Remotes, slices.Equal[[]string])
}
