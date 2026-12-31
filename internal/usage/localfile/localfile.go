// Package localfile keeps the usage sessions that run, and the reports that the outbox does
// not have, from a clean stop of the daemon to its next start. The file is apart from the
// account database because an older herdsman does not start with a newer schema there, and
// does not look at this file.
package localfile

import (
	"bytes"
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/arafathusayn/herdsman/internal/sqlitefile"
	"github.com/arafathusayn/herdsman/internal/usage"
)

//go:embed schema/usage/*.sql
var schemaFS embed.FS

// Snapshot is what one daemon leaves to the next one.
type Snapshot struct {
	Run   string // names the daemon that wrote it
	Orgs  map[string]Org
	Links []Link
}

// Org is what is left of one organisation, and the sign-in that it is of.
type Org struct {
	SignIn string
	usage.Part
}

// Link says which tool the sessions of the organisations are of.
type Link struct {
	Tool      usage.SessionKey // the digest of the secret that the tool has
	Execution string
	Service   string
	Address   string // of the receiver that the tool sends to
	Over      bool   // it goes on nowhere, and its members do not know it yet
	Members   map[string]usage.SessionKey
}

// ErrUnwanted comes from a Write that nobody waits for any more.
var ErrUnwanted = errors.New("the usage sessions are not wanted any more")

// temporary begins the names of the folders in which a file is made or read. A number follows.
const temporary = ".usage-"

// snapshots are the names of the files, one for each run, and of what SQLite keeps beside them.
var snapshots = regexp.MustCompile(`^usage-[0-9a-f-]{36}\.db(-wal|-shm|-journal)?$`)

// Path is the place of the snapshot of one run. No other run has it, so whoever writes late
// takes the place of nobody.
func Path(dir, run string) string { return filepath.Join(dir, "usage-"+run+".db") }

// Any says whether the snapshot of any run is there, or can be.
func Any(dir string) bool {
	all, err := readDir(dir)
	return err != nil || slices.ContainsFunc(all, func(one os.DirEntry) bool { return snapshots.MatchString(one.Name()) })
}

// tables are all of them with their columns, each in the order of the first two.
var tables = [][]string{
	{"meta", "k", "v"},
	{"org", "org", "sign_in", "lost"},
	{"session", "org", "session", "state"},
	{"report", "seq", "org", "endpoint", "service", "issuer", "subject", "sign_in", "series", "event", "session", "conversation", "named", "replaced"},
	{"link", "tool", "execution", "service", "address", "over"},
	{"member", "tool", "org", "session"},
}

// digest is over every value of every row, and says that nothing is missing, changed or new.
func digest(tx sqlitefile.Conn) (string, error) {
	sum := sha256.New()
	for _, table := range tables {
		var values []string
		for _, column := range table[1:] {
			values = append(values, "typeof("+column+") || hex("+column+")")
		}
		fmt.Fprintln(sum, table[0])
		query := "SELECT " + strings.Join(values, " || ' ' || ") + " FROM " + table[0]
		if table[0] == "meta" {
			query += " WHERE k != 'digest'"
		}
		query += " ORDER BY " + table[1] + ", " + table[2]
		if err := tx.Query(query, nil, func(r sqlitefile.Row) error {
			_, err := fmt.Fprintln(sum, r.Text(0))
			return err
		}); err != nil {
			return "", err
		}
	}
	return hex.EncodeToString(sum.Sum(nil)), nil
}

func schema(program string) sqlitefile.Schema {
	return sqlitefile.Schema{Kind: "usage", Files: schemaFS, Program: program, Remedy: "start the daemon"}
}

// Write puts a snapshot in the place of the file at path. The file is whole and on the disk
// before it gets that name. wanted is asked once, before anything at path changes. The folder has mode 700.
// program is the version of herdsman that writes.
func Write(path, program string, s Snapshot, wanted func() bool) (err error) {
	dir, err := os.MkdirTemp(filepath.Dir(path), temporary)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, os.RemoveAll(dir)) }()
	made := filepath.Join(dir, filepath.Base(path))
	db, err := sqlitefile.Open(made, sqlitefile.Writer, schema(program))
	if err != nil {
		return err
	}
	err = db.Tx(func(tx sqlitefile.Conn) error { return s.write(tx) })
	if err == nil {
		err = alone(db)
	}
	if err := errors.Join(err, db.Close()); err != nil {
		return err
	}
	if err := syncPath(made); err != nil {
		return err
	}
	if !wanted() {
		return ErrUnwanted
	}
	// One of an older file would be taken for a part of this one.
	if err := removeFiles(beside(path)); err != nil {
		return err
	}
	if err := os.Rename(made, path); err != nil {
		return err
	}
	return syncPath(filepath.Dir(path))
}

// alone brings everything into the one file. What SQLite leaves beside it is of no use then.
func alone(db sqlitefile.Conn) error {
	mode := ""
	err := db.Query("PRAGMA journal_mode = DELETE", nil, func(r sqlitefile.Row) error { mode = r.Text(0); return nil })
	if err == nil && mode != "delete" {
		err = fmt.Errorf("the file of the usage sessions stays in the mode %s", mode)
	}
	return err
}

// They are variables for the tests.
var fsync, readDir = (*os.File).Sync, os.ReadDir

// syncPath is for a file or a folder. Here a folder that cannot be synced is an error: whoever
// needs a deletion cannot count on it.
func syncPath(path string) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	return errors.Join(fsync(f), f.Close())
}

func (s Snapshot) write(tx sqlitefile.Conn) error {
	add := func(table, values string, args ...any) error {
		_, err := tx.Exec("INSERT INTO "+table+" VALUES "+values, args...)
		return err
	}
	for name, org := range s.Orgs {
		var lost any
		if !org.Lost.IsZero() {
			lost = org.Lost.Unix()
		}
		if err := add("org", "(?, ?, ?)", name, org.SignIn, lost); err != nil {
			return err
		}
		for _, state := range org.States {
			body, err := json.Marshal(state)
			if err != nil {
				return err
			}
			if err := add("session", "(?, ?, ?)", name, state.Key[:], string(body)); err != nil {
				return err
			}
		}
		for _, h := range org.Waiting {
			for _, e := range h.Events {
				to := e.To
				e.To = nil // Each row has one of them.
				body, err := json.Marshal(e)
				if err != nil {
					return err
				}
				by, from := h.Binding, e.Origin
				for _, endpoint := range to {
					if err := add("report", "(NULL, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)", name, endpoint, h.Service, by.Person.Issuer, by.Person.Subject, by.Person.SignIn, by.Series, string(body), from.Session[:], from.Conversation, from.By, from.Replaced); err != nil {
						return err
					}
				}
			}
		}
	}
	for _, l := range s.Links {
		if err := add("link", "(?, ?, ?, ?, ?)", l.Tool[:], l.Execution, l.Service, l.Address, l.Over); err != nil {
			return err
		}
		for org, own := range l.Members {
			if err := add("member", "(?, ?, ?)", l.Tool[:], org, own[:]); err != nil {
				return err
			}
		}
	}
	if err := add("meta", "('run', ?)", s.Run); err != nil {
		return err
	}
	all, err := digest(tx)
	if err != nil {
		return err
	}
	return add("meta", "('digest', ?)", all)
}

// Aside moves the file at path into a folder of its own, and returns where it is now. A file that
// ends or stops its reader is then not there for the next one. It stays where it is when it cannot
// be moved. Remove deletes it in both places.
func Aside(path string) string {
	if st, err := os.Lstat(path); err != nil || !st.Mode().IsRegular() {
		return path
	}
	dir, err := os.MkdirTemp(filepath.Dir(path), temporary)
	if err != nil {
		return path
	}
	aside := filepath.Join(dir, filepath.Base(path))
	if os.Rename(path, aside) != nil {
		_ = os.Remove(dir)
		return path
	}
	return aside
}

// Read returns the snapshot in the file at path, and leaves the file as it is. An error says
// that all of it is of no use, also when only one value is. It is os.ErrNotExist when there is
// no file.
func Read(path, program string) (s Snapshot, err error) {
	db, err := sqlitefile.Open(path, sqlitefile.Reader, schema(program))
	if err != nil {
		return Snapshot{}, err
	}
	if err := errors.Join(s.read(db), db.Close()); err != nil {
		return Snapshot{}, fmt.Errorf("the usage sessions cannot be read: %w", err)
	}
	return s, nil
}

func (s *Snapshot) read(tx sqlitefile.Conn) error {
	about := map[string]string{}
	if err := tx.Query("SELECT k, v FROM meta", nil, func(r sqlitefile.Row) error { about[r.Text(0)] = r.Text(1); return nil }); err != nil {
		return err
	}
	if all, err := digest(tx); err != nil {
		return err
	} else if about["digest"] != all {
		return errors.New("they are not as they were written")
	}
	s.Run = about["run"]
	s.Orgs = map[string]Org{}
	if err := tx.Query("SELECT org, sign_in, lost FROM org", nil, func(r sqlitefile.Row) error {
		one := Org{SignIn: r.Text(1)}
		if !r.Null(2) {
			one.Lost = time.Unix(r.Int64(2), 0).UTC()
		}
		s.Orgs[r.Text(0)] = one
		return nil
	}); err != nil {
		return err
	}
	if err := tx.Query("SELECT org, state, session FROM session ORDER BY org, session", nil, func(r sqlitefile.Row) error {
		var state usage.State
		if err := decode(r.Bytes(1), &state); err != nil {
			return err
		}
		own, err := sessionKey(r.Bytes(2))
		one, there := s.Orgs[r.Text(0)]
		if err != nil || !there || own != state.Key || slices.Contains(slices.Collect(maps.Values(state.Days)), nil) {
			return errValue
		}
		one.States = append(one.States, state)
		s.Orgs[r.Text(0)] = one
		return nil
	}); err != nil {
		return err
	}
	if err := tx.Query("SELECT org, endpoint, service, issuer, subject, sign_in, series, event, session, conversation, named, replaced FROM report ORDER BY seq", nil, func(r sqlitefile.Row) error {
		var e usage.Event
		if err := decode(r.Bytes(7), &e); err != nil {
			return err
		}
		from, err := sessionKey(r.Bytes(8))
		one, there := s.Orgs[r.Text(0)]
		if err != nil || !there {
			return errValue
		}
		e.To = []string{r.Text(1)}
		e.Origin = usage.Origin{Session: from, Conversation: r.Text(9), By: r.Int64(10), Replaced: r.Int64(11) == 1}
		one.Waiting = append(one.Waiting, usage.Handover{Service: r.Text(2), Events: []usage.Event{e},
			Binding: usage.Binding{Person: usage.Person{Issuer: r.Text(3), Subject: r.Text(4), SignIn: r.Text(5)}, Series: r.Text(6)}})
		s.Orgs[r.Text(0)] = one
		return nil
	}); err != nil {
		return err
	}
	links := map[usage.SessionKey]Link{}
	if err := tx.Query("SELECT link.tool, execution, service, address, org, session, over FROM link JOIN member USING (tool)", nil, func(r sqlitefile.Row) error {
		tool, err := sessionKey(r.Bytes(0))
		own, failed := sessionKey(r.Bytes(5))
		if _, there := s.Orgs[r.Text(4)]; !there || err != nil || failed != nil {
			return errValue
		}
		l, there := links[tool]
		if !there {
			l = Link{Tool: tool, Execution: r.Text(1), Service: r.Text(2), Address: r.Text(3), Over: r.Int64(6) != 0, Members: map[string]usage.SessionKey{}}
		}
		l.Members[r.Text(4)] = own
		links[tool] = l
		return nil
	}); err != nil {
		return err
	}
	s.Links = slices.Collect(maps.Values(links))
	return nil
}

// errValue quotes nothing of the file.
var errValue = errors.New("a value is not what it should be")

func sessionKey(raw []byte) (key usage.SessionKey, err error) {
	if len(raw) != len(key) {
		return key, errValue
	}
	return usage.SessionKey(raw), nil
}

// decode takes one value, and no field that this version does not know. A number in a report
// stays as it is, or it would be another report.
func decode(raw []byte, v any) error {
	d := json.NewDecoder(bytes.NewReader(raw))
	d.UseNumber()
	d.DisallowUnknownFields()
	if d.Decode(v) != nil {
		return errValue // The error of the decoder quotes it.
	}
	if _, err := d.Token(); !errors.Is(err, io.EOF) {
		return errors.New("there is more than one value")
	}
	return nil
}

// Remove deletes the snapshots of all runs but the one of now, and the folders of a Write or an
// Aside that did not end. The run before can still be at its Write, so its file goes by its name
// and after the folders. After an error one can still be there, also after a power cut.
func Remove(dir, before, now string) error {
	all, err := readDir(dir)
	for _, one := range all {
		switch path := filepath.Join(dir, one.Name()); {
		case one.IsDir() && own(one.Name()):
			err = errors.Join(err, os.RemoveAll(path))
		case snapshots.MatchString(one.Name()) && !strings.HasPrefix(path, Path(dir, now)):
			err = errors.Join(err, removeFiles([]string{path}))
		}
	}
	return errors.Join(err, Clear(dir, before))
}

// Clear deletes the snapshot of one run, and says so only when that outlives a power cut.
func Clear(dir, run string) error {
	var err error
	if path := Path(dir, run); run != "" {
		err = removeFiles(append(beside(path), path))
	}
	return errors.Join(err, syncPath(dir))
}

// own says whether a folder has a name that os.MkdirTemp made for this package.
func own(name string) bool {
	number, ours := strings.CutPrefix(name, temporary)
	return ours && number != "" && strings.Trim(number, "0123456789") == ""
}

// beside are the files that SQLite can keep for the one at path.
func beside(path string) []string {
	return []string{path + "-wal", path + "-shm", path + "-journal"}
}

// removeFiles deletes no folder that has something in it.
func removeFiles(paths []string) (err error) {
	for _, path := range paths {
		if gone := os.Remove(path); !errors.Is(gone, os.ErrNotExist) {
			err = errors.Join(err, gone)
		}
	}
	return err
}
