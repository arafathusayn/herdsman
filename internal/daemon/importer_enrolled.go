package daemon

import (
	"encoding/json"
	"maps"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/arafathusayn/herdsman/internal/inbox"
)

// The importer's enrollments. File mode keeps a record of every name that was
// ever enrolled, enrolled/<name>.json, which never changes: a later generation
// of the same name has a record of its own, enrolled/<name>.g<n>.json. A name
// that was retired has the mark enrolled/<name>.retired beside its record, and
// its mailbox stays.

// enrollment is one record of a name.
type enrollment struct {
	path       string
	raw        []byte
	generation int
	role       string
	identity   inbox.Identity
}

// enrolledFile splits the file name of a record into its name and generation.
func enrolledFile(file string) (name string, generation int, ok bool) {
	base, ok := strings.CutSuffix(file, ".json")
	name, n, later := strings.Cut(base, ".g")
	generation = 1
	if later {
		var err error
		if generation, err = strconv.Atoi(n); err != nil || generation < 2 || strconv.Itoa(generation) != n {
			return "", 0, false
		}
	}
	return name, generation, ok && inbox.NameOK(name)
}

// enrollments reads the folder enrolled/: the records of each name, the newest
// last, and the retired names with the bytes of their marks. A file of another
// name is left to the census.
func (im *importer) enrollments() (map[string][]enrollment, map[string][]byte, *APIError) {
	dir := im.rt.Path("enrolled")
	files, e := im.names(dir)
	if e != nil {
		return nil, nil, e
	}
	records, retired := map[string][]enrollment{}, map[string][]byte{}
	for _, file := range files {
		p := filepath.Join(dir, file)
		if name, ok := strings.CutSuffix(file, ".retired"); ok && inbox.NameOK(name) {
			if retired[name], e = im.raw(p); e != nil {
				return nil, nil, e
			}
			continue
		}
		name, generation, ok := enrolledFile(file)
		if !ok {
			continue
		}
		b, _, e := im.strict(p)
		if e != nil {
			return nil, nil, e
		}
		var rec struct {
			Role     string          `json:"role"`
			Identity json.RawMessage `json:"identity"`
		}
		if !inbox.KeysExactly(b, "identity", "role") || json.Unmarshal(b, &rec) != nil ||
			rec.Role != "adjutant" && rec.Role != "orchestrator" || !inbox.IdentityOK(rec.Identity) {
			return nil, nil, importErr("%s is not an enrollment (role, identity)", im.rel(p))
		}
		id, _ := inbox.ParseIdentity(rec.Identity)
		records[name] = append(records[name], enrollment{path: p, raw: b, generation: generation, role: rec.Role, identity: id})
	}
	for _, all := range records {
		slices.SortFunc(all, func(a, b enrollment) int { return a.generation - b.generation })
	}
	return records, retired, nil
}

// enrolledGeneration is the generation in which a party of the registry is
// enrolled: that of the record with its identity, or the first in an inbox
// without records.
func enrolledGeneration(p inbox.Peer, all []enrollment) (int, *APIError) {
	if len(all) == 0 {
		return 1, nil
	}
	for _, r := range slices.Backward(all) {
		if r.role == p.Role && r.identity.Same(p.Identity) {
			return r.generation, nil
		}
	}
	return 0, importErr("%s is in the registry with an identity that it is not enrolled with", p.Name)
}

// retiredParties imports the retired names as retired parties, so that they
// stay taken, and returns them.
func (im *importer) retiredParties(registered map[string]bool, records map[string][]enrollment, retired map[string][]byte) ([]string, *APIError) {
	names := slices.Sorted(maps.Keys(retired))
	for _, name := range names {
		mark, all := im.rt.Path("enrolled", name+".retired"), records[name]
		if registered[name] {
			return nil, importErr("%s retires a name that is still in the registry; finish the retirement before adopting", im.rel(mark))
		}
		if len(all) == 0 {
			return nil, importErr("%s retires a name that has no enrollment", im.rel(mark))
		}
		last := all[len(all)-1]
		session, _ := json.Marshal(last.identity.Session)
		if _, err := im.tx.Exec(`INSERT INTO parties(name, role, pane, session, generation, state, enrolled_at, retired_at)
			VALUES (?, ?, ?, ?, ?, 'retired', ?, ?)`, name, last.role, last.identity.Pane, string(session), last.generation, mtime(last.path), mtime(mark)); err != nil {
			return nil, importErr("retired party %s: %v", name, err)
		}
		if e := im.log(mark, retired[name], "parties retired"); e != nil {
			return nil, e
		}
	}
	return names, nil
}

// logEnrollments logs every record. One of a name that is neither registered
// nor retired is of an enrollment that was cut off, and is evidence only.
func (im *importer) logEnrollments(registered map[string]bool, records map[string][]enrollment, retired map[string][]byte) *APIError {
	for _, name := range slices.Sorted(maps.Keys(records)) {
		disposition := "legacy evidence: an enrollment that did not reach the registry"
		if registered[name] {
			disposition = "parties"
		} else if _, ok := retired[name]; ok {
			disposition = "parties retired"
		}
		for _, r := range records[name] {
			if e := im.log(r.path, r.raw, disposition); e != nil {
				return e
			}
		}
	}
	return nil
}
