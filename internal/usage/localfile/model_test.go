package localfile

import (
	"encoding/json"
	"errors"
	"fmt"
	mathrand "math/rand/v2"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/arafathusayn/herdsman/internal/daemon/store"
	"github.com/arafathusayn/herdsman/internal/sqlitefile"
	"github.com/arafathusayn/herdsman/internal/usage"
	"github.com/arafathusayn/herdsman/internal/usage/outbox"
	"github.com/arafathusayn/herdsman/internal/usage/usagetest"
)

const (
	// moving is what one token of the account that moves counts as. The person's other
	// account has the digits below it, so that a sum says whose it is.
	moving = 1000
	later  = "https://b.example"
)

// modelled is one session, as its tool knows it.
type modelled struct {
	service string
	id      usage.SessionKey
	known   bool // the tracker has it
	total   int64
	started time.Time
	// percent is the reading of a limit whose account nobody named yet, and read is when it came.
	percent float64
	read    time.Time
	yes     int     // the yes that it knows
	doubted bool    // the next name comes after another account, so it is not sure for what was read before
	named   float64 // the last limit that got an account, and when
	at      time.Time
	left    int64 // what was left out on the day leftOn, and no later number of that day says so yet
	leftOn  string
	since   time.Time // what it uses before that can be from before another yes
}

// under is what the person had said yes to at a moment.
type under struct {
	yes       int
	addresses []string
}

// model does by chance what can happen to a daemon, and knows what was used.
type model struct {
	*rig
	random   *mathrand.Rand
	sessions []*modelled
	with     *usage.Tracker // the one that the sessions are of
	before   usage.Rules
	out      bool // the account belongs to another organisation now
	// used is what each service used, and moved what the account that moves used since it
	// was another's. Neither may be less than what is reported.
	used, moved map[string]int64
	// unheard is what the account used before it was another's, until that is applied.
	unheard map[string]int64
	// owed is what each day of a service has to show, unless something says that numbers
	// are missing.
	owed map[string]int64
	// history has all settings, also those that could not be applied. A removed
	// organisation has none. born is the last one when an event, with its content, came up.
	history []usage.Rules
	born    map[string]int
	applied int // so many of them could be applied
	percent float64
	// readings has the last settings when each limit was read, and labelled those of them
	// whose account was named in time.
	readings map[float64]int
	labelled map[float64]bool
	unsure   map[float64]bool // those whose account came into doubt before they were handed over
	yes      int              // how often the person said one
	agreed   []string         // the addresses of the last one
	reach    map[string]under // when a personal event came up
	spent    map[string]int64 // what each service used under each yes
	early    map[string]int64 // the part of owed that can be from before another yes
	starts   bool             // a session starts, so the activity of its day is a new one
	log      []string
}

func (m *model) chance(percent int) bool { return m.random.IntN(100) < percent }

func (m *model) note(format string, args ...any) { m.log = append(m.log, fmt.Sprintf(format, args...)) }

func (m *model) came(e usage.Event) {
	raw, err := json.Marshal(outbox.Body{Name: e.Name, Time: e.Time.UTC(), Attributes: e.Attributes})
	m.must(err)
	if e.Name == usage.EventLimit {
		return // It came up when it was read.
	}
	key := e.ID + string(raw)
	if _, there := m.reach[key]; e.Personal && !there {
		m.reach[key] = under{m.yes, m.agreed}
	}
	if _, there := m.born[key]; !there || m.starts && e.Name == usage.EventActive {
		m.born[key] = len(m.history) - 1
	}
}

// sync forgets the sessions that another tracker had.
func (m *model) sync() {
	if m.tracker == m.with {
		return
	}
	m.with = m.tracker
	for _, s := range m.sessions {
		s.percent = 0
		if s.known = false; m.ram {
			m.over(s)
			*s = modelled{service: s.service}
		}
	}
}

// ready starts a session, or takes it up again after a start of the daemon.
func (m *model) ready(s *modelled) bool {
	switch {
	case s.known && m.tracker.Known(s.id):
		return true
	case s.known, s.id == usage.SessionKey{}: // It ended with its service.
		m.over(s)
		*s = modelled{service: s.service, started: m.now, yes: m.yes}
		secret, err := m.tracker.Reserve(s.service)
		if err != nil {
			return false
		}
		m.starts = true
		defer func() { m.starts = false }()
		if m.tracker.Confirm(usage.KeyOf(secret), m.now) != nil {
			return false
		}
		s.id, s.known = usage.KeyOf(secret), true
		return true
	}
	err := m.tracker.Resume(s.id)
	if s.known = err == nil; errors.Is(err, usage.ErrUnknown) || errors.Is(err, usage.ErrOff) {
		s.id = usage.SessionKey{}
	}
	if s.known && s.yes != m.yes {
		s.since, s.yes = m.now.Add(time.Second), m.yes
	}
	return s.known
}

func (m *model) message() {
	s := m.sessions[m.random.IntN(len(m.sessions))]
	m.pass(time.Second)
	if m.tracker == nil || !m.ready(s) {
		return
	}
	if !m.present() {
		m.t.Errorf("%s: a session goes on in a pause", s.service)
	}
	m.pass(time.Second)
	count := 1 + m.random.Int64N(5)
	var err error
	switch point := (usagetest.Point{Session: "c", Kind: "input", Start: m.now.Add(-time.Second), End: m.now}); {
	case s.service == "codex":
		s.total += count
		err = m.tracker.Metrics(s.id, usagetest.Codex(2, usagetest.Point{Session: "c", Kind: "total", Count: s.total, Start: s.started, End: m.now}))
	case m.chance(35): // A limit of the company, whose account is named later.
		m.percent += 0.25
		m.readings[m.percent] = len(m.history) - 1
		err = m.tracker.Line(s.id, usagetest.ClaudeLine("the company's", m.percent, m.now.Add(time.Hour)))
		if s.percent, s.read = m.percent, m.now; errors.Is(err, usage.ErrUnknown) {
			s.percent = 0
		}
		m.note("claude reads %v: %v", m.percent, err)
		return
	case s.named > 0 && !s.at.Before(s.since) && m.chance(40):
		m.doubt(s)
		return
	case m.chance(50):
		if count = 0; m.rules.Accounts == nil {
			m.used[s.service]++ // A session that began after that takes it for the person's.
			m.spent[fmt.Sprint(m.yes, s.service)]++
		}
		point.Session, point.Account, point.Count = "the company's", "the-company", 1
		err = m.tracker.Metrics(s.id, usagetest.Claude(point))
		if s.percent > 0 && !errors.Is(err, usage.ErrUnknown) {
			m.labelled[s.percent] = !s.doubted && m.now.Sub(s.read) < 10*time.Minute
			s.named, s.at = s.percent, m.now
		}
		s.doubted = s.doubted && err != nil
		m.note("the account of %v is named: %v", s.percent, err)
		s.percent = 0
		if err != nil && s.named > 0 && !s.at.Before(s.since) && m.chance(50) {
			if m.chance(50) {
				m.failing()
			}
			m.doubt(s)
		}
		return
	default:
		if point.Account = "stays"; m.chance(40) {
			point.Account, count = "moves", count*moving
		}
		point.Count = count
		err = m.tracker.Metrics(s.id, usagetest.Claude(point))
	}
	m.note("%s uses %d: %v", s.service, count, err)
	if errors.Is(err, usage.ErrUnknown) {
		return
	}
	if m.first() == "" {
		return // The person did not say yes to any address of now.
	}
	m.spent[fmt.Sprint(m.yes, s.service)] += count % moving
	m.used[s.service] += count % moving
	day := s.service + m.now.Format(" 2006-01-02")
	if m.now.Add(-time.Second).Before(s.since) {
		m.early[day] += count % moving
		s.left, s.leftOn = s.left+count%moving, day
	} else if s.leftOn == day {
		s.left = 0
	}
	if m.owed[s.service+m.now.Format(" 2006-01-02")] += count % moving; !m.out {
		m.moved[s.service] += count / moving
	}
}

// over is for a session that is over. What it left out last has no report that could say so,
// and that of another session does not speak for it.
func (m *model) over(s *modelled) {
	if s.left > 0 {
		m.owed[s.leftOn] -= s.left
		m.early[s.leftOn] -= s.left
	}
	s.left = 0
}

// messages are enough for each session to be heard.
func (m *model) messages() {
	for range 6 {
		m.message()
	}
}

// doubt brings a late number that names another account at the moment that gave the last
// limit its own.
func (m *model) doubt(s *modelled) {
	if !slices.Contains(m.percents(), s.named) {
		m.unsure[s.named] = true
		delete(m.labelled, s.named)
	}
	if m.first() != "" {
		m.used[s.service]++
		m.spent[fmt.Sprint(m.yes, s.service)]++
	}
	m.session = s.id
	err := m.names("the company's", "stays", s.at)
	m.note("the account of %v is in doubt: %v", s.named, err)
	if errors.Is(err, usage.ErrUnknown) {
		delete(m.unsure, s.named) // Nobody heard it.
	}
	s.named, s.doubted = 0, true
}

// first is the first address of the settings that the person said yes to.
func (m *model) first() string {
	for _, to := range m.rules.Endpoints {
		if slices.Contains(m.agreed, to) {
			return to
		}
	}
	return ""
}

// change goes to other settings, or back. The owner takes reports back with it, so nothing
// of before has to be there any more.
func (m *model) change() {
	now, how := m.before, ""
	m.out = false
	if m.random.IntN(2) == 0 {
		switch m.random.IntN(7) {
		case 0:
			now.Services = []string{"codex"}
		case 1:
			now.Endpoints = []string{later}
		case 2:
			now.Endpoints = []string{address, later}
		case 3:
			now.Others = []string{"codex:nobody"}
		case 4:
			now.Accounts = nil
		case 5:
			how = "removed"
		default:
			now.Others, m.out = []string{"claude:moves"}, true
			m.hand(m.moved, m.unheard)
		}
	}
	same := slices.Equal(now.Endpoints, m.rules.Endpoints) && slices.Equal(now.Services, m.rules.Services)
	if !same || m.out || m.rules.Accounts == nil && now.Accounts != nil || how == "removed" {
		m.forgive()
	}
	m.how = how
	m.apart(how == "removed")
	if how == "" {
		m.history = append(m.history, now)
	}
	m.note("settings %q %v: %v", how, now, m.done(m.use(now)))
	m.sync()
}

// apart says that nothing of before may be there any more.
func (m *model) apart(really bool) {
	if really {
		m.history = append(m.history, usage.Rules{})
		m.forgive()
	}
}

// pause switches reporting off, or takes the settings file away, and the other way round.
// It takes nothing back, so all that was used is still owed.
func (m *model) pause() {
	if m.how == "removed" {
		return
	}
	if m.how != "" {
		m.how = ""
	} else {
		m.how = []string{"off", "missing", "client"}[m.random.IntN(3)]
	}
	m.note("a pause %q: %v", m.how, m.done(m.use(m.rules)))
	m.sync()
}

// people changes who is signed in, or what they said yes to.
func (m *model) people() {
	m.failing()
	what := m.random.IntN(8)
	if m.person == "" || m.ended {
		what = 4
	}
	switch what {
	case 0:
		m.signOut()
		m.apart(true)
	case 1, 2:
		m.must(store.EndUsage(m.account, org))
		m.ended = true
	case 3:
		m.agreeToAll(true)
		m.forgive()
	case 5: // The yes is taken back.
		m.agreeTo(true)
		m.forgive()
	case 6: // It is for one address less.
		m.agreeTo(true, []string{address, later}[m.random.IntN(2)])
		m.forgive()
	case 7: // The same person signs in again, and did not sign out.
		m.signInAs(m.person)
		if m.agreeTo(false); m.chance(50) {
			m.agreeToAll(false)
		}
		m.forgive()
	default:
		who := "ada"
		if m.chance(30) {
			who = "bob"
		}
		m.apart(who != m.person)
		m.signInAs(who)
		m.agreeToAll(false)
		m.forgive() // The yes to it was given in another sign-in.
	}
	if last := m.history[len(m.history)-1]; m.how != "removed" && m.person != "" && len(last.Endpoints) == 0 {
		m.history = append(m.history, m.rules)
	}
	m.note("signed in: %q, ended: %v, step %d: %v", m.person, m.ended, what, m.done(m.apply()))
	m.sync()
	if what == 5 && m.chance(50) { // The sessions go on without a yes, and then under the next one.
		m.messages()
		m.agreeToAll(false)
		m.forgive()
		m.note("another yes: %v", m.done(m.apply()))
		m.messages()
		return
	}
	if m.chance(40) {
		m.start() // It meets the other yes only when it takes the session up.
	}
}

// agreeToAll says yes for both addresses.
func (m *model) agreeToAll(again bool) { m.agreeTo(again, address, later) }

func (m *model) agreeTo(again bool, addresses ...string) {
	m.yes++
	m.agreed = addresses
	now := m.rules
	defer func() { m.rules = now }()
	m.rules.Endpoints = addresses
	for _, service := range []string{"claude", "codex"} {
		if again {
			m.must(m.box.Withdraw(service))
		}
		if len(addresses) > 0 {
			m.agree(service)
		}
	}
}

// forgive is for what does not have to be there any more.
func (m *model) forgive() {
	clear(m.owed)
	clear(m.early)
	for _, s := range m.sessions {
		s.left = 0
	}
}

// hand empties one count into another.
func (m *model) hand(from, to map[string]int64) {
	for service, n := range from {
		to[service] += n
	}
	clear(from)
}

func (m *model) done(err error) error {
	if err == nil {
		m.applied = len(m.history)
		clear(m.unheard)
	}
	return err
}

func (m *model) start() {
	// What could not be written dies with the daemon, and it says so until then.
	held := m.ram || m.tracker != nil && m.tracker.Held()
	if held {
		m.forgive()
		clear(m.labelled)
		clear(m.unsure)
	}
	m.note("a start, held: %v", held)
	m.failing()
	m.pass(time.Second)
	m.openFile()
	m.hurry(m.file.db)
	// A daemon that starts knows only the last settings. What an earlier one could not apply
	// before them is a known gap.
	if m.applied < len(m.history) {
		if !m.out {
			m.hand(m.unheard, m.moved)
		}
		if m.history = m.history[:m.applied]; m.how == "" {
			m.history = append(m.history, m.rules)
		} else if m.how == "removed" {
			m.history = append(m.history, usage.Rules{})
		}
		for key, born := range m.born {
			m.born[key] = min(born, len(m.history)-1)
		}
		for percent, born := range m.readings {
			m.readings[percent] = min(born, len(m.history)-1)
		}
	}
	m.must(m.done(m.use(m.rules)))
	m.sync()
}

// hurry leaves out the wait for the disk. No power goes away here.
func (m *model) hurry(db store.Conn) {
	_, err := db.Exec("PRAGMA synchronous = OFF")
	m.must(err)
}

// failing makes these steps fail, and no other.
func (m *model) failing(steps ...string) {
	clear(m.fail)
	for _, step := range steps {
		m.fail[step] = errFull
	}
	m.refuse("DELETE", m.fail["queue"] != nil)
	m.refuse("INSERT", m.fail["insert"] != nil)
	m.note("failing: %v", steps)
}

func (m *model) step() {
	if m.dead {
		m.start()
	}
	steps := []string{"binding", "deliver", "queue", "insert", "save", "clear", "end"}
	if m.ram {
		steps = steps[:4]
	}
	switch n := m.random.IntN(100); {
	case n < 42:
		m.message()
	case n < 48: // One of them by itself.
		m.failing(steps[m.random.IntN(len(steps))])
	case n < 54:
		m.failing(slices.DeleteFunc(steps, func(string) bool { return !m.chance(30) })...)
	case n < 60:
		m.failing()
	case n < 68:
		m.change()
	case n < 73:
		m.pause()
	case n < 76:
		m.people()
	case n < 80:
		s := m.sessions[m.random.IntN(len(m.sessions))]
		if m.tracker != nil {
			m.tracker.End(s.id)
			m.note("the end of %s", s.service)
			m.over(s)
			*s = modelled{service: s.service}
		}
	case n < 83:
		m.start()
	case n < 85:
		m.dieAfter = []string{"binding", "save", "deliver", "clear", "end"}[m.random.IntN(5)]
		m.note("dies after %s", m.dieAfter)
	case n < 92:
		m.pass(time.Duration(1+m.random.IntN(20)) * time.Hour)
		m.note("it is %v", m.now)
	default:
		m.note("a heartbeat: %v", m.beat())
	}
}

// beat does nothing more after settings that could not be applied, as the daemon.
func (m *model) beat() error {
	err := m.done(m.apply())
	m.sync()
	if err != nil || m.tracker == nil {
		return err
	}
	return m.tracker.Flush()
}

// check lets every write pass, and compares what is reported with what was used.
func (m *model) check() {
	m.t.Helper()
	if m.dieAfter = ""; m.dead {
		m.start()
	}
	m.failing()
	m.must(m.beat())
	m.must(m.beat())
	if m.present() {
		if m.tracker.Held() {
			m.t.Error("still held")
		}
		m.waits("with every write", 0)
	}
	shown := map[string]map[float64]bool{address: {}, later: {}}
	got, moved, days, open := map[string]int64{}, map[string]int64{}, map[string]int64{}, map[string]bool{}
	m.must(m.account.Query("SELECT endpoint, event_id, body, about, service FROM usage_outbox WHERE org = ?", []any{org}, func(r sqlitefile.Row) error {
		endpoint, raw := r.Text(0), r.Text(2)
		var body outbox.Body
		m.must(json.Unmarshal([]byte(raw), &body))
		born, seen := m.born[r.Text(1)+raw]
		if body.Name == usage.EventLimit {
			percent := body.Attributes["limit.used_percent"].(float64)
			born, seen = m.readings[percent]
			if m.unsure[percent] {
				m.t.Errorf("the limit of %v waits, and its account is in doubt", percent)
			}
			shown[endpoint][percent] = true
		}
		if !seen {
			m.t.Errorf("nobody made %s", raw)
		}
		for _, rules := range m.history[born:] {
			if !slices.Contains(rules.Endpoints, endpoint) || !rules.Allow(strings.Fields(r.Text(3))) || !rules.Keeps(r.Text(4)) {
				m.t.Errorf("%s waits for %s, and did not fit %v while it waited", raw, endpoint, rules)
				break
			}
		}
		reach, personal := m.reach[r.Text(1)+raw]
		if personal && (reach.yes != m.yes || !slices.Contains(reach.addresses, endpoint)) {
			m.t.Errorf("%s waits for %s, and came up under yes %d for %v, not %d", raw, endpoint, reach.yes, reach.addresses, m.yes)
		}
		if body.Name != usage.EventTokens {
			return nil
		}
		if n, most := int64(body.Attributes["tokens.total"].(float64))%moving, m.spent[fmt.Sprint(reach.yes, body.Attributes["service"])]; n > most {
			m.t.Errorf("%s: %d were used under that yes", raw, most)
		}
		if endpoint != m.first() {
			return nil // Each address has its own copy.
		}
		service := body.Attributes["service"].(string)
		day := service + " " + body.Attributes["day"].(string)
		tokens := int64(body.Attributes["tokens.total"].(float64))
		got[service] += tokens % moving
		moved[service] += tokens / moving
		days[day] += tokens % moving
		open[day] = open[day] || !body.Attributes["tokens.complete"].(bool)
		return nil
	}))
	for service, n := range got {
		if n > m.used[service] {
			m.t.Errorf("%s: %d are reported of %d", service, n, m.used[service])
		}
	}
	for service, n := range moved {
		if n > m.moved[service] {
			m.t.Errorf("%s: %d are reported of the account that moved, and %d are allowed", service, n, m.moved[service])
		}
	}
	lost := m.foundLoss()
	for percent, named := range m.labelled {
		for endpoint, there := range shown {
			fits := !slices.ContainsFunc(m.history[m.readings[percent]:], func(r usage.Rules) bool {
				return !slices.Contains(r.Endpoints, endpoint) || !slices.Contains(r.Accounts, "claude:the-company") || !r.Keeps("claude")
			})
			if m.present() && named && fits && !there[percent] && !lost {
				m.t.Errorf("the limit of %v is not there for %s, and nothing says so", percent, endpoint)
			}
		}
	}
	for day, n := range m.owed {
		_, there := days[day]
		if !there && n == m.early[day] {
			continue // The next number of the day says that it is not complete.
		}
		if there && m.early[day] > 0 && !open[day] {
			m.t.Errorf("%s: %d were left out, and the day says that it is complete", day, m.early[day])
		}
		if m.present() && days[day] < n && !open[day] && !lost {
			m.t.Errorf("%s: %d are reported of %d, and nothing says so", day, days[day], n)
		}
	}
	if lost {
		clear(m.labelled)
		m.forgive()
	}
	m.note("checked, a note of a loss: %v", lost)
}

// lives are the seeds of a test by chance: HERDSMAN_USAGE_SEEDS is how many there are, and
// HERDSMAN_USAGE_SEED is the first one.
func lives() (first, seeds uint64) {
	first, _ = strconv.ParseUint(os.Getenv("HERDSMAN_USAGE_SEED"), 10, 64)
	seeds, err := strconv.ParseUint(os.Getenv("HERDSMAN_USAGE_SEEDS"), 10, 64)
	if err != nil {
		seeds = 120
	}
	return first, seeds
}

// Each seed is one life of a daemon, with the file and without it in turns.
func TestWhateverHappensNothingIsWrongWithoutASign(t *testing.T) {
	first, seeds := lives()
	for seed := first; seed < first+seeds; seed++ {
		t.Run(fmt.Sprint(seed), func(t *testing.T) {
			r := newRig(t, "claude")
			m := &model{rig: r, random: mathrand.New(mathrand.NewPCG(seed, 2)), used: map[string]int64{}, moved: map[string]int64{}, unheard: map[string]int64{}, owed: map[string]int64{}, early: map[string]int64{}, agreed: []string{address, later}, reach: map[string]under{}, spent: map[string]int64{}, born: map[string]int{}, readings: map[float64]int{}, labelled: map[float64]bool{}, unsure: map[float64]bool{},
				sessions: []*modelled{{service: "claude"}, {service: "codex"}}}
			one := r.rules.Endpoints
			r.rules.Endpoints = []string{address, later} // The person said yes to both.
			r.another("claude")
			r.agree("codex")
			r.tracker.End(r.session) // It began under the other yes.
			if seed%4 < 2 {
				r.rules.Endpoints = one
			}
			_, err := r.account.Exec("DELETE FROM usage_outbox")
			r.must(err)
			m.before, m.history, m.applied, r.ram, r.see = r.rules, []usage.Rules{r.rules}, 1, seed%2 == 1, m.came
			m.hurry(r.account)
			m.start()
			defer func() {
				if p := recover(); p != nil {
					t.Errorf("a panic: %v", p)
				}
				if t.Failed() {
					t.Log(strings.Join(m.log, "\n"))
				}
			}()
			for n := 1; n <= 90 && !t.Failed(); n++ {
				if m.step(); n%15 == 0 {
					m.check()
				}
			}
		})
	}
}
