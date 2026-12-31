package localfile

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/arafathusayn/herdsman/internal/sqlitefile"
	"github.com/arafathusayn/herdsman/internal/usage"
	"github.com/arafathusayn/herdsman/internal/usage/tools"
)

// foreign is what somebody else can put into the file.
type foreign struct {
	org, reporter, member      string // of the sessions, the reports and the links
	session, from, tool, owner []byte
	state, event               string
}

func valid(t testing.TB) foreign {
	t.Helper()
	of := full().Orgs["digest"]
	state, err := json.Marshal(of.States[0])
	if err != nil {
		t.Fatal(err)
	}
	of.Waiting[0].Events[0].To = nil
	event, err := json.Marshal(of.Waiting[0].Events[0])
	if err != nil {
		t.Fatal(err)
	}
	own, tool := of.States[0].Key, usage.KeyOf("tool")
	return foreign{"digest", "digest", "digest", own[:], own[:], tool[:], own[:], string(state), string(event)}
}

// put writes it with a digest that fits, and without the checks of the schema.
func (f foreign) put(t testing.TB, path string) {
	t.Helper()
	raw, err := whole()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	db, err := sqlitefile.Open(path, sqlitefile.Writer, schema("test"))
	if err != nil {
		t.Fatal(err)
	}
	do := func(sql string, args ...any) {
		t.Helper()
		if _, err := db.Exec(sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	do("PRAGMA synchronous = OFF") // Many of them are made.
	do("PRAGMA foreign_keys = OFF")
	do("PRAGMA ignore_check_constraints = ON")
	do("UPDATE session SET org = ?, session = ?, state = ?", f.org, f.session, f.state)
	do("UPDATE report SET org = ?, session = ?, event = ?", f.reporter, f.from, f.event)
	do("UPDATE link SET tool = ?", f.tool)
	do("UPDATE member SET tool = ?, org = ?, session = ?", f.tool, f.member, f.owner)
	all, err := digest(db)
	if err != nil {
		t.Fatal(err)
	}
	do("UPDATE meta SET v = ? WHERE k = 'digest'", all)
	if err := errors.Join(alone(db), db.Close()); err != nil {
		t.Fatal(err)
	}
}

// whole is a file as this program writes it.
var whole = sync.OnceValues(func() ([]byte, error) {
	dir, err := os.MkdirTemp("", "usage")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(dir)
	path := Path(dir, "11111111-1111-4111-8111-111111111111")
	if err := Write(path, "test", full(), wanted); err != nil {
		return nil, err
	}
	return os.ReadFile(path)
})

func TestAFileOfSomebodyElse(t *testing.T) {
	short, long := make([]byte, 5), make([]byte, 33)
	for name, change := range map[string]func(f *foreign){
		"as it was":                    func(*foreign) {},
		"a short session":              func(f *foreign) { f.session = short },
		"a long session":               func(f *foreign) { f.session = long },
		"another session than it says": func(f *foreign) { f.session = make([]byte, 32) },
		"a report of a short session":  func(f *foreign) { f.from = short },
		"a report of a long session":   func(f *foreign) { f.from = long },
		"a short tool":                 func(f *foreign) { f.tool = short },
		"a long tool":                  func(f *foreign) { f.tool = long },
		"a tool without a name":        func(f *foreign) { f.tool = []byte{} },
		"a short member":               func(f *foreign) { f.owner = short },
		"a long member":                func(f *foreign) { f.owner = long },
		"an unknown organisation":      func(f *foreign) { f.org = "nobody" },
		"a report of nobody":           func(f *foreign) { f.reporter = "nobody" },
		"a member of nobody":           func(f *foreign) { f.member = "nobody" },
		"a day that is nothing":        func(f *foreign) { f.state = `{"Days":{"2026-12-27":null}}`; f.session = make([]byte, 32) },
	} {
		t.Run(name, func(t *testing.T) {
			f, path := valid(t), place(t)
			change(&f)
			f.put(t, path)
			if _, err := Read(path, "test"); (err == nil) != (name == "as it was") {
				t.Error(err)
			}
		})
	}
}

// The file is not in its place while it is read, and Remove finds it in both.
func TestAFileIsReadAside(t *testing.T) {
	path := place(t)
	if Aside(path) != path {
		t.Error("there is nothing to move")
	}
	if err := Write(path, "test", full(), wanted); err != nil {
		t.Fatal(err)
	}
	mode := func(m os.FileMode) {
		if err := os.Chmod(filepath.Dir(path), m); err != nil {
			t.Fatal(err)
		}
	}
	mode(0o500)
	stays := Aside(path)
	mode(0o700)
	if s, err := Read(stays, "test"); stays != path || err != nil || s.Run != "the run" {
		t.Errorf("one that cannot be moved: %s, %+v, %v", stays, s, err)
	}
	aside := Aside(path)
	if _, err := os.Lstat(path); !os.IsNotExist(err) || aside == path {
		t.Errorf("%s, %v", aside, err)
	}
	if s, err := Read(aside, "test"); err != nil || s.Run != "the run" {
		t.Errorf("%+v, %v", s, err)
	}
	if err := Remove(filepath.Dir(path), "", ""); err != nil {
		t.Fatal(err)
	}
	if left, err := os.ReadDir(filepath.Dir(path)); err != nil || len(left) != 0 {
		t.Errorf("%v, %v", left, err)
	}
	if err := os.Mkdir(path, 0o700); err != nil {
		t.Fatal(err)
	}
	if Aside(path) != path {
		t.Error("it moves a folder")
	}
}

// Whatever is in the file, the start goes on: with an error, or with sessions that it can take up.
func FuzzRead(f *testing.F) {
	v := valid(f)
	f.Add(v.org, v.reporter, v.member, v.session, v.from, v.tool, v.owner, v.state, v.event, []byte{}, uint(0))
	f.Add(v.org, v.reporter, v.member, []byte{}, v.from, []byte{1}, v.owner, v.state, v.event, []byte{0xff}, uint(5000))
	f.Add("nobody", "digest", "other", v.session, []byte("x"), v.tool, []byte{}, `{"Days":{"2026-12-27":null}}`, `null`, []byte("SQLite"), uint(20))
	f.Add(v.org, v.reporter, v.member, v.session, v.from, v.tool, v.owner, `{"Service":"codex","Boot":"b","Days":{"":{}},"Intervals":{"":"9999-12-31T23:59:59Z"}}`, `{"About":[""],"Attributes":null}`, []byte{}, uint(0))
	f.Fuzz(func(t *testing.T, org, reporter, member string, session, from, tool, owner []byte, state, event string, raw []byte, at uint) {
		dir := t.TempDir()
		if err := os.Chmod(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		path := Path(dir, "11111111-1111-4111-8111-111111111111")
		foreign{org, reporter, member, session, from, tool, owner, state, event}.put(t, path)
		if len(raw) > 0 { // The pages can be anything too.
			file, err := os.OpenFile(path, os.O_WRONLY, 0)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := file.WriteAt(raw, int64(at%40960)); err != nil {
				t.Fatal(err)
			}
			if err := file.Close(); err != nil {
				t.Fatal(err)
			}
		}
		defer time.AfterFunc(5*time.Second, func() { panic("it does not end") }).Stop()
		s, err := Read(path, "test")
		if err != nil {
			return
		}
		now := func() time.Time { return time.Date(2026, 12, 28, 0, 0, 0, 0, time.UTC) }
		for _, org := range s.Orgs {
			tracker := usage.New(everybody{}, usage.Left(org.Part), tools.All(), usage.Rules{Services: []string{"codex", "claude"}, Endpoints: []string{address}}, now)
			tracker.Elapsed = func() (string, time.Duration, error) { return "b", time.Hour, nil }
			for _, one := range org.States {
				_ = tracker.Resume(one.Key)
			}
			_, _ = tracker.Leave()
		}
	})
}

// everybody is an outbox that takes everything.
type everybody struct{}

func (everybody) Binding(usage.Rules, string) (usage.Binding, error) {
	return usage.Binding{Person: usage.Person{Issuer: "i", Subject: "s", SignIn: "n"}, Series: "z"}, nil
}

func (everybody) Deliver(usage.Rules, usage.Handover) (bool, error) { return true, nil }
