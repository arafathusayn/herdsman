package usage

import "time"

// Memory keeps the sessions of one organisation, and what is on its way to the outbox.
// Nothing is published that it could not keep.
type Memory interface {
	// Save keeps records, before the outbox gets anything of them. It is all or nothing. An
	// event takes the place of the one with its ID and its origin that waits for the same
	// address, as Event.over says. The handovers of before that keep refuses are forgotten;
	// nil refuses none. It is asked before any record is read. Save holds on to nothing of a
	// state.
	Save(records []Record, keep func(Handover) bool) error
	// Clear forgets a handover that the outbox took or refused, and nothing that was
	// saved in its place since then.
	Clear(h Handover) error
	// Sessions names the sessions that have a state.
	Sessions() ([]SessionKey, error)
	// Load returns the state of a session; false is none.
	Load(session SessionKey) (State, bool, error)
	// End forgets a session. What waits for the outbox stays.
	End(session SessionKey) error
	// Pending returns what no Clear was for, at most limit of it, the oldest first. It
	// begins after a place, and also returns the last place that it gives.
	Pending(after int64, limit int) (waiting []Handover, last int64, err error)
	// Lost says since when counts can be missing: too many reports waited, or numbers came
	// that nobody could count. It is the zero time when nothing is lost.
	Lost() (time.Time, error)
}

// Record is what is written of one session: its whole state, and with it every report
// that the outbox does not have yet. A state without those would say that they are counted.
type Record struct {
	State *State // nil for a session that is not confirmed yet
	Handover
	// Lost says that numbers came that nobody can count any more.
	Lost bool
}

// NoMemory keeps nothing, and never fails.
type NoMemory struct{}

// Save implements Memory.
func (NoMemory) Save([]Record, func(Handover) bool) error { return nil }

// Clear implements Memory.
func (NoMemory) Clear(Handover) error { return nil }

// Sessions implements Memory.
func (NoMemory) Sessions() ([]SessionKey, error) { return nil, nil }

// Load implements Memory.
func (NoMemory) Load(SessionKey) (State, bool, error) { return State{}, false, nil }

// End implements Memory.
func (NoMemory) End(SessionKey) error { return nil }

// Pending implements Memory.
func (NoMemory) Pending(int64, int) ([]Handover, int64, error) { return nil, 0, nil }

// Lost implements Memory.
func (NoMemory) Lost() (time.Time, error) { return time.Time{}, nil }

// State is what a session has to know to count on from where it was. It names the tool's
// conversations and accounts only by digests, and no secret is in it. It is in the file of
// localfile, whose version goes up when a field here changes.
type State struct {
	Key     SessionKey
	Service string
	Person  Person
	ID      string // a digest of the secret, for the ids of events
	Started time.Time
	Written time.Time // when it was given to the memory last
	// Boot names the boot of the computer that it runs in, and Origin is the latest time
	// of day at which that can have begun, by all looks at the clock since Started.
	// Boot is empty when the clock could not be read.
	Boot   string
	Origin time.Time

	// The tool can open more than one session of its own, one after another.
	Accounts  map[string]Account   // the account of each, as last reported
	Counters  map[string]Counter   // the last number of each running total
	Intervals map[string]time.Time // the end of each interval that was counted
	Horizon   time.Time            // intervals up to here are no longer all remembered
	Outputs   map[string]Output    // of each conversation that shows its calls

	// Companies has every account that was an organisation's at any time of this
	// session. None of them becomes personal in it.
	Companies map[string]bool

	Series string // of the consent that the days are under; empty for none
	// Since is after all work from before the session met another consent than the one it
	// was stored under. Use that is dated before it does not count, and the calls of a
	// conversation, which have no date, do not count at all from then on.
	Since  time.Time
	Days   map[string]*Day
	Part   int             // goes up when days are forgotten, for the ids of events
	Again  map[string]int  // the same for one date
	Missed map[string]bool // the dates of which some use did not reach the days
}

// Account is the account that a conversation used last.
type Account struct {
	ID string    // empty when numbers of one moment named two
	At time.Time // the end of the newest number that named it
	// From is the first one since another account was in use. A limit that another account
	// gave its name to was named before that.
	From time.Time
}

// Counter is the highest total that a counter gave.
type Counter struct {
	Start, End time.Time
	Count      int64
}

// Output is what a conversation had put out at a moment.
type Output struct {
	Tokens int64
	At     time.Time
}

// Day is what was used on one day.
type Day struct {
	Counts  map[Kind]int64
	About   map[string]bool // the accounts in the counts
	Plan    string
	Last    time.Time
	Missed  bool
	Waiting bool // not in the outbox yet
	// To are the addresses of the settings when the last number came, without those that
	// were taken out since then.
	To []string
}

// fill makes the maps that are not there.
func (s *State) fill() {
	put(&s.Accounts)
	put(&s.Counters)
	put(&s.Intervals)
	put(&s.Outputs)
	put(&s.Companies)
	put(&s.Days)
	put(&s.Again)
	put(&s.Missed)
}

func put[V any](m *map[string]V) {
	if *m == nil {
		*m = map[string]V{}
	}
}
