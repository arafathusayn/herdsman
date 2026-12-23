package inbox

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
)

// A party's name outlives the agent behind it: a stopped route comes back with
// new agents under the same names. Each agent's enrollment is a generation of
// the name, with a record of its own under enrolled/ that is never changed. The
// first is <name>.json, as before generations existed, and the later ones are
// <name>.g<n>.json. A message stays addressed to the generation it was sent to.

// Enrollment is one generation of a name.
type Enrollment struct {
	Generation int
	Role       string
	Identity   Identity
}

// EnrollmentFile is the file name of a generation's record under enrolled/.
func EnrollmentFile(name string, generation int) string {
	if generation <= 1 {
		return name + ".json"
	}
	return name + ".g" + strconv.Itoa(generation) + ".json"
}

// Enrollments lists the generations of a name, the newest last. A record that
// does not read as one is an error, so that no generation is overlooked.
func (r *Root) Enrollments(name string) ([]Enrollment, error) {
	ents, err := os.ReadDir(r.Path("enrolled"))
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out []Enrollment
	for _, e := range ents {
		generation := 1
		if e.Name() != EnrollmentFile(name, 1) {
			n, ok := strings.CutPrefix(e.Name(), name+".g")
			n, json := strings.CutSuffix(n, ".json")
			if !ok || !json {
				continue
			}
			if generation, err = strconv.Atoi(n); err != nil || generation < 2 || EnrollmentFile(name, generation) != e.Name() {
				continue
			}
		}
		b, ok := ReadStrict(r.Dir, r.Path("enrolled", e.Name()))
		var rec struct {
			Role     string          `json:"role"`
			Identity json.RawMessage `json:"identity"`
		}
		if !ok || !KeysExactly(b, "identity", "role") || json.Unmarshal(b, &rec) != nil || !IdentityOK(rec.Identity) {
			return nil, fmt.Errorf("enrolled/%s is not an enrollment record; inspect it", e.Name())
		}
		id, err := ParseIdentity(rec.Identity)
		if err != nil {
			return nil, err
		}
		out = append(out, Enrollment{Generation: generation, Role: rec.Role, Identity: id})
	}
	slices.SortFunc(out, func(a, b Enrollment) int { return a.Generation - b.Generation })
	return out, nil
}

// NextGeneration is the generation that follows every enrollment of the names.
func (r *Root) NextGeneration(names ...string) (int, error) {
	next := 1
	for _, name := range names {
		all, err := r.Enrollments(name)
		if err != nil {
			return 0, err
		}
		if n := len(all); n > 0 {
			next = max(next, all[n-1].Generation+1)
		}
	}
	return next, nil
}

// EarlierMail returns the check of whether a message file of name's mailbox is
// addressed to an earlier agent of the name. Such a message stays where it is as
// a record: the agent it was sent to has ended, and no other one is given it.
//
// Once a pair is approved, its agent is the present one, and mail to any other is
// earlier mail, whether or not a record of the other is left: a version without
// generations kept only the last. While a pair waits for its approval, only the
// records tell the agents apart.
//
// An enrollment that cannot be read, or records of which none is the approved
// agent's, are an error, and which mail is whose is not known then. The check
// says no to every file, which suits a count; a caller that would deliver or move
// a message holds it until the record is repaired.
func (r *Root) EarlierMail(name string) (func(file string) bool, error) {
	none := func(string) bool { return false }
	all, err := r.Enrollments(name)
	if err != nil {
		return none, fmt.Errorf("the messages of %s are held: %w", name, err)
	}
	if peers, ok := r.Registry(); ok {
		if i := slices.IndexFunc(peers, func(p Peer) bool { return p.Name == name }); i >= 0 {
			now := peers[i]
			enrolled := func(e Enrollment) bool { return e.Role == now.Role && e.Identity.Same(now.Identity) }
			// An inbox can be older than the records, and then has none.
			if n := len(all); n > 0 && !slices.ContainsFunc(all, enrolled) {
				return none, fmt.Errorf("the messages of %s are held: its approved agent has no enrollment record, and the newest, enrolled/%s, is of another; restore the missing record",
					name, EnrollmentFile(name, all[n-1].Generation))
			}
			return func(file string) bool {
				to, ok := r.recipient(name, file)
				return ok && !to.Same(now.Identity)
			}, nil
		}
	}
	if len(all) < 2 {
		return none, nil
	}
	now := all[len(all)-1].Identity
	approved, ok := r.Peer(name)
	return func(file string) bool {
		to, valid := r.recipient(name, file)
		if !valid || to.Same(now) || ok && to.Same(approved.Identity) {
			return false
		}
		return slices.ContainsFunc(all, func(e Enrollment) bool { return e.Identity.Same(to) })
	}, nil
}

// recipient is the agent that a message file of name's mailbox is addressed to.
// A file in new/ was not verified yet. If it is not the message as it was sent,
// or is one to another name, it has no recipient here: the checks at delivery
// decide on it.
func (r *Root) recipient(name, file string) (Identity, bool) {
	m, ok := Envelope(r.Dir, file)
	if !ok {
		return Identity{}, false
	}
	if filepath.Base(filepath.Dir(file)) == "new" {
		sent := r.Path("ids", strings.TrimSuffix(filepath.Base(file), ".md"), "envelope")
		a, okA := ReadStrict(r.Dir, file)
		b, okB := ReadStrict(r.Dir, sent)
		if m["to"] != name || !okA || !okB || !bytes.Equal(a, b) {
			return Identity{}, false
		}
	}
	b, err := json.Marshal(m["to_identity"])
	if err != nil {
		return Identity{}, false
	}
	to, err := ParseIdentity(b)
	return to, err == nil
}

// LeftBehind lists the messages that earlier generations of a name were sent
// and did not acknowledge, by id.
func (r *Root) LeftBehind(name string) ([]string, error) {
	earlier, err := r.EarlierMail(name)
	if err != nil {
		return nil, err
	}
	box := r.Path(name)
	var ids []string
	for _, d := range []string{"new", "ready", "cur"} {
		for _, f := range MdFiles(filepath.Join(box, d)) {
			if id := strings.TrimSuffix(filepath.Base(f), ".md"); earlier(f) && !r.AckValid(box, id) {
				ids = append(ids, id)
			}
		}
	}
	slices.Sort(ids)
	return ids, nil
}
