package sqlite

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/arafathusayn/herdsman/internal/cloud/people"
	"github.com/arafathusayn/herdsman/internal/cloud/people/peopletest"
	"github.com/arafathusayn/herdsman/internal/cloud/usage"
	"github.com/arafathusayn/herdsman/internal/sqlitefile"
	"github.com/arafathusayn/herdsman/sdk/cloud"
)

// elapsing is a clock on which no time passes.
type elapsing struct{ Clock }

func (elapsing) Elapsed() time.Duration                     { return time.Hour }
func (elapsing) AfterFunc(time.Duration, func()) (_ func()) { return func() {} }

const years = time.Duration(3650*day) * time.Millisecond

// dates are the start of the epoch, the last date, and the end of the last run of the clock.
func (o *office) dates(t *testing.T) (epoch, last, run time.Time) {
	t.Helper()
	must(t, o.s.r.Query("SELECT epoch_at, latest_at, (SELECT MAX(end_at) FROM clock_run) FROM installation", nil, func(r sqlitefile.Row) error {
		epoch, last, run = time.UnixMilli(r.Int64(0)).UTC(), time.UnixMilli(r.Int64(1)).UTC(), time.UnixMilli(r.Int64(2)).UTC()
		return nil
	}))
	return epoch, last, run
}

// sample asks for the time of the Cloud as a server does that begins now.
func (o *office) sample(t *testing.T) error {
	t.Helper()
	now := people.StartTime(o.Clock)
	p, err := usage.StartProjects(t.Context(), o.s.Usage(), func() (time.Time, error) { return now.Now(), now.Right() }, usage.ClockReading{Wall: now.Now(), Elapsed: o.Clock.Elapsed()})
	must(t, err)
	_, err = p.Sample(t.Context())
	return err
}

// The clock of a Cloud was ten years ahead for a while. A backup from after that comes back
// when a person says what time it is.
func TestARestoreWithDatesThatHaveNotCome(t *testing.T) {
	path, ctx := t.TempDir(), t.Context()
	_, err := Init(ctx, path, officeOptions(&siteClock{func() time.Time { return at(1) }}))
	must(t, err)
	o := openOffice(t, path)
	admin := o.Who(signInFirst(t, o.World, "first"))
	ann, bob := o.Who(o.SignIn("ann")).Person(), o.Who(o.SignIn("bob")).Person()
	project, err := o.Create(ctx, admin, cloud.NewOperation(), "Early")
	must(t, err)
	must(t, o.s.Close())

	o = openOfficeAt(t, path, years)
	admin = o.Who(signInFirst(t, o.World, "first"))
	must(t, o.AddMember(ctx, admin, cloud.NewOperation(), project.ID, ann))
	must(t, o.Appoint(ctx, admin, cloud.NewOperation(), project.ID, ann))
	must(t, second(o.Service.EndAccess(ctx, order("end bob"), bob)))
	o.Clock.Add(time.Second)
	must(t, o.sample(t)) // A run of the clock begins there.
	must(t, o.s.Close())

	o = openOfficeAt(t, path, time.Hour)
	st, err := o.s.Status(ctx)
	must(t, err)
	_, saved, _ := o.dates(t)
	made := copyOf(t, path, officeOptions(o.Clock))
	must(t, o.s.Close())
	o.Clock.Add(time.Second)

	to := t.TempDir()
	_, err = Restore(ctx, to, st.Installation, bytes.NewReader(made), officeOptions(o.Clock))
	if !errors.Is(err, ErrClockBehind) || !strings.Contains(err.Error(), saved.Format(time.DateTime+" UTC")) || !strings.Contains(err.Error(), "--time") {
		t.Errorf("without a time: %v", err)
	}
	if left, err := os.ReadDir(to); err != nil || len(left) > 1 || len(left) == 1 && left[0].Name() != "lock" {
		t.Errorf("it leaves %v (%v)", left, err)
	}
	options := officeOptions(o.Clock)
	options.Written, err = CheckWritten(o.Clock, o.Clock.Now())
	must(t, err)
	r, err := Restore(ctx, to, st.Installation, bytes.NewReader(made), options)
	must(t, err)
	now := o.Clock.Now().Truncate(time.Millisecond)

	n := openOfficeAt(t, to, time.Hour+2*time.Minute)
	epoch, last, run := n.dates(t)
	if !epoch.Equal(now) || !last.Equal(saved.Add(time.Millisecond)) || !run.Equal(saved) {
		t.Errorf("the epoch is from %v, the last date %v, the old run ends %v; want %v, 1 ms after %v, and that", epoch, last, run, now, saved)
	}
	if !r.LastChange.Equal(saved) || !r.PausedUntil.Equal(last) {
		t.Errorf("%+v", r)
	}
	proof := n.Proof("ann", "")
	proof.Issued = now
	_, err = n.AuthenticateUsage(ctx, n.Google.Token(proof))
	n.Refused(err, people.OlderEpoch)
	_, err = n.AuthenticateUsage(ctx, n.Google.Token(n.Proof("ann", "")))
	n.OK(err)

	admin = n.Who(signInFirst(t, n.World, "first"))
	must(t, n.Dismiss(ctx, admin, cloud.NewOperation(), project.ID, ann))
	must(t, n.RemoveMember(ctx, admin, cloud.NewOperation(), project.ID, ann))
	if _, after, _ := n.dates(t); !after.After(last) {
		t.Errorf("the last date is %v, after %v", after, last)
	}
	if err := n.sample(t); !errors.Is(err, usage.ErrClock) {
		t.Errorf("the Cloud says that it knows the time: %v", err)
	}
	enter := func(who string) error {
		challenge := n.Challenge()
		return second(n.Exchange(ctx, challenge, n.Google.Token(n.Proof(who, n.Home.Nonce(challenge)))))
	}
	n.Refused(enter("bob"), people.AccessEnded)
	must(t, second(n.Service.Remove(ctx, order("remove bob"), bob)))
	must(t, second(n.Service.TakeBack(ctx, order("take bob back"), bob)))
	n.Clock.Add(time.Second)
	n.OK(enter("bob"))

	made = copyOf(t, to, officeOptions(n.Clock))
	if _, err = Restore(ctx, t.TempDir(), st.Installation, bytes.NewReader(made), officeOptions(n.Clock)); !errors.Is(err, ErrClockBehind) {
		t.Errorf("a copy of the new one, without a time: %v", err)
	}
	options = officeOptions(n.Clock)
	options.Written, err = CheckWritten(n.Clock, n.Clock.Now())
	must(t, err)
	_, err = Restore(ctx, t.TempDir(), st.Installation, bytes.NewReader(made), options)
	must(t, err)
}

func order(id string) people.Order {
	o := (&peopletest.World{}).Order()
	o.ID = strings.ReplaceAll(id, " ", "-")
	return o
}

// Both bounds count as right.
func TestAWrittenTimeHasToBeTheTime(t *testing.T) {
	for ahead, want := range map[time.Duration]error{
		0: nil, time.Minute: nil, time.Minute + time.Millisecond: ErrWrittenAhead, years: ErrWrittenAhead,
		-5 * time.Minute: nil, -5*time.Minute - time.Millisecond: ErrWrittenOld, -years: ErrWrittenOld,
	} {
		clock := elapsing{&siteClock{func() time.Time { return at(50) }}}
		if _, err := CheckWritten(clock, at(50).Add(ahead)); !errors.Is(err, want) {
			t.Errorf("%v ahead: %v, want %v", ahead, err, want)
		}
	}
}

// A backup that no restore takes is not made.
func TestABackupAndARestoreHaveTheSameLastDate(t *testing.T) {
	path, ctx := t.TempDir(), t.Context()
	_, err := Init(ctx, path, officeOptions(&siteClock{func() time.Time { return at(1) }}))
	must(t, err)
	o := openOffice(t, path)
	signInFirst(t, o.World, "first")
	st, err := o.s.Status(ctx)
	must(t, err)
	made := copyOf(t, path, officeOptions(o.Clock))
	must(t, o.s.Close())
	for last, want := range map[time.Time]error{noDate.Add(-time.Millisecond): nil, noDate: ErrDamaged} {
		options := officeOptions(o.Clock)
		far := editedAs(t, options, made, "UPDATE installation SET latest_at = "+strconv.FormatInt(last.UnixMilli(), 10))
		file := filepath.Join(private(t), "far.db")
		must(t, os.WriteFile(file, far, 0o600))
		for _, side := range []string{"-wal", "-shm"} { // Copy leaves them too.
			must(t, os.WriteFile(file+side, nil, 0o600))
		}
		if got, err := CanComeBack(ctx, file, withoutTheKey(options)); !errors.Is(err, want) || err == nil && !got.Equal(last) {
			t.Errorf("a backup with %v: %v %v", last, got, err)
		}
		options.Written, err = CheckWritten(o.Clock, o.Clock.Now())
		must(t, err)
		if r, err := Restore(ctx, t.TempDir(), st.Installation, bytes.NewReader(far), options); !errors.Is(err, want) || err == nil && !r.LastChange.Equal(last) {
			t.Errorf("a restore with %v: %v %v", last, r.LastChange, err)
		}
	}
}

// readings gives one reading after the other, and then the last one again.
type readings struct {
	elapsing
	next *[]time.Time
}

func (r readings) Now() time.Time {
	now := (*r.next)[0]
	if len(*r.next) > 1 {
		*r.next = (*r.next)[1:]
	}
	return now
}

// Somebody sets a clock right between two readings. The one that counts was wrong.
func TestTheReadingThatIsUsedIsTheOneThatIsChecked(t *testing.T) {
	s := team(t)
	far := edited(t, copyOf(t, string(s.folder), options(t)), "UPDATE installation SET latest_at = 9000000000000")
	for _, wrong := range []time.Duration{3 * time.Hour, -3 * time.Hour} {
		o := options(t)
		clock := readings{next: &[]time.Time{at(50), at(50).Add(wrong), at(50)}}
		o.Clock = clock
		var err error
		o.Written, err = CheckWritten(clock, at(50))
		must(t, err)
		if _, err := Restore(t.Context(), t.TempDir(), s.installation, bytes.NewReader(far), o); !errors.Is(err, ErrClockMoved) {
			t.Errorf("a reading that is off by %v: %v", wrong, err)
		}
	}
}

func TestTheEpochBeginsAtTheLaterTime(t *testing.T) {
	s := team(t)
	made := copyOf(t, string(s.folder), options(t))
	far := edited(t, made, "UPDATE installation SET latest_at = 9000000000000")
	near := func(d time.Duration) []byte {
		return edited(t, made, "UPDATE installation SET latest_at = "+strconv.FormatInt(at(50).Add(d).UnixMilli(), 10))
	}
	for name, c := range map[string]struct {
		copy           []byte
		written        time.Duration // after the clock
		works, set     time.Duration
		epoch, last    time.Duration // after the clock at the start, for last only with a near copy
		want           error
		without, pause bool
	}{
		"the clock is later":                {copy: far, written: -5 * time.Minute, epoch: 0, pause: true},
		"the written time is later":         {copy: far, written: time.Minute, epoch: time.Minute, pause: true},
		"six minutes of work":               {copy: far, written: time.Minute, works: 6 * time.Minute, epoch: 7 * time.Minute, pause: true},
		"set by a minute meanwhile":         {copy: far, works: time.Minute, set: time.Minute, epoch: 2 * time.Minute, pause: true},
		"set by more":                       {copy: far, set: time.Minute + time.Millisecond, want: ErrClockMoved},
		"set back by more":                  {copy: far, set: -time.Minute - time.Millisecond, want: ErrClockMoved},
		"a sound copy, and set by more":     {copy: made, set: time.Hour, want: ErrClockMoved},
		"a sound copy":                      {copy: made, written: time.Minute, epoch: 0},
		"a last date a minute ahead":        {copy: near(time.Minute), written: time.Minute, epoch: time.Minute + time.Millisecond, last: time.Minute + time.Millisecond},
		"the same without a time":           {copy: near(time.Minute), without: true, epoch: time.Minute + time.Millisecond, last: time.Minute + time.Millisecond},
		"a bit more":                        {copy: near(time.Minute + time.Millisecond), epoch: 0, last: time.Minute + 2*time.Millisecond, pause: true},
		"a bit more, without a time":        {copy: near(time.Minute + time.Millisecond), without: true, want: ErrClockBehind},
		"the epoch is after the saved date": {copy: near(time.Second), written: time.Minute, set: -time.Minute, epoch: time.Minute, last: time.Minute, pause: true},
	} {
		clock := &peopletest.Clock{}
		for !clock.Now().Equal(at(50)) { // From the year 1 one step is not enough.
			clock.Correct(at(50).Sub(clock.Now()))
		}
		o := options(t)
		o.Clock = clock
		var err error
		if !c.without {
			o.Written, err = CheckWritten(clock, at(50).Add(c.written))
			must(t, err)
		}
		clock.Add(c.works)
		clock.Correct(c.set)
		path := t.TempDir()
		r, err := Restore(t.Context(), path, s.installation, bytes.NewReader(c.copy), o)
		if !errors.Is(err, c.want) {
			t.Errorf("%s: %v, want %v", name, err, c.want)
		}
		if err != nil || c.want != nil {
			continue
		}
		n := openAt(t, path, o)
		var epoch, last time.Time
		must(t, n.w.Query("SELECT epoch_at, latest_at FROM installation", nil, func(r sqlitefile.Row) error {
			epoch, last = time.UnixMilli(r.Int64(0)).UTC(), time.UnixMilli(r.Int64(1)).UTC()
			return nil
		}))
		if want := at(50).Add(c.epoch); !epoch.Equal(want) {
			t.Errorf("%s: the epoch is from %v, want %v", name, epoch, want)
		}
		if want := at(50).Add(c.last); c.last != 0 && !last.Equal(want) || last.Before(epoch) || !c.pause && !last.Equal(epoch) {
			t.Errorf("%s: the last date is %v, want %v; the epoch is from %v", name, last, want, epoch)
		}
		if c.pause != !r.PausedUntil.IsZero() || c.pause && !r.PausedUntil.Equal(last) {
			t.Errorf("%s: %+v", name, r)
		}
	}
}
