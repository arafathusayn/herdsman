package ops

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/arafathusayn/herdsman/internal/daemon/store"
	"github.com/arafathusayn/herdsman/internal/routesfile"
)

// ErrStateNotEmpty means an import would mix with existing state.
var ErrStateNotEmpty = errors.New("the state directory is not empty")

// Import rebuilds an account from an export into an empty state directory,
// which appears by one rename. No daemon may be serving that directory.
func Import(ctx context.Context, src, state string) error {
	if !filepath.IsAbs(src) || !filepath.IsAbs(state) {
		return fmt.Errorf("import: paths must be absolute: %q, %q", src, state)
	}
	state = filepath.Clean(state)
	m, err := readExportManifest(src)
	if err != nil {
		return err
	}
	// A link would lead every write below to where the export has its state.
	if info, err := os.Lstat(filepath.Join(src, exportStateDir)); err != nil {
		return fmt.Errorf("import: %w", err)
	} else if !info.IsDir() {
		return fmt.Errorf("import: %s is not a folder of the export's own; put what it leads to in its place", filepath.Join(src, exportStateDir))
	}
	free, err := pathFree(state)
	if err != nil {
		return err
	}
	if !free {
		return fmt.Errorf("%w: %s; stop the daemon that uses it, if one runs, then move the folder away and keep it", ErrStateNotEmpty, state)
	}
	if err := os.MkdirAll(filepath.Dir(state), 0o700); err != nil {
		return err
	}
	// A private folder of this attempt: a fixed name beside the state could
	// be someone else's, and this code removes what it staged.
	stage, err := os.MkdirTemp(filepath.Dir(state), ".herdsman-import-*")
	if err != nil {
		return err
	}
	defer os.RemoveAll(stage)
	tmp := filepath.Join(stage, "state")
	if err := copyTree(filepath.Join(src, exportStateDir), tmp, nil); err != nil {
		return err
	}
	if err := os.Chmod(tmp, 0o700); err != nil {
		return err
	}
	if err := refuseLeavingLinks(tmp); err != nil {
		return err
	}
	for _, id := range m.Snapshots {
		copied := filepath.Join(tmp, exportSnapshotDir, id)
		err := copySnapshot(ctx, id, filepath.Join(src, exportSnapshotDir, id), copied)
		if err == nil {
			err = rebaseResources(copied, m.StateRoot, state)
		}
		if err != nil {
			return fmt.Errorf("import: snapshot %s: %w", id, err)
		}
	}
	if err := adoptDatabase(filepath.Join(tmp, filepath.FromSlash(accountDatabase)), state, m); err != nil {
		return err
	}
	if err := rebaseFiles(tmp, m.StateRoot, state); err != nil {
		return err
	}
	if err := syncTree(tmp); err != nil {
		return err
	}
	if err := dropEmptyFolder(state); err != nil {
		return err
	}
	if err := os.Rename(tmp, state); err != nil {
		return err
	}
	return syncPath(filepath.Dir(state))
}

// refuseLeavingLinks fails on a link in the staged state that does not resolve
// to a place inside it. The folder is private to this attempt, so nothing can
// add one after the walk. A link that resolves nowhere is refused too: a write
// through it would create its target.
func refuseLeavingLinks(root string) error {
	real, err := filepath.EvalSymlinks(root)
	if err != nil {
		return err
	}
	return filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.Type()&fs.ModeSymlink == 0 {
			return err
		}
		rel, _ := filepath.Rel(root, path)
		target, err := filepath.EvalSymlinks(path)
		if err != nil {
			return fmt.Errorf("import: the link %s leaves the state: it resolves nowhere", rel)
		}
		if inside, err := filepath.Rel(real, target); err != nil || !filepath.IsLocal(inside) {
			return fmt.Errorf("import: the link %s leaves the state", rel)
		}
		return nil
	})
}

func readExportManifest(src string) (*exportManifest, error) {
	raw, err := os.ReadFile(filepath.Join(src, ExportManifestName))
	if err != nil {
		return nil, fmt.Errorf("import: %s is not an export: %w", src, err)
	}
	var m exportManifest
	if err := json.Unmarshal(raw, &m); err != nil {
		return nil, fmt.Errorf("import: %s: %w", ExportManifestName, err)
	}
	if !strings.HasPrefix(m.Schema, "1.") {
		return nil, fmt.Errorf("import: unsupported export schema %q", m.Schema)
	}
	for _, id := range m.Snapshots {
		if id == "" || id == "." || strings.ContainsAny(id, `/\`) || !filepath.IsLocal(id) {
			return nil, fmt.Errorf("import: unsafe snapshot id %q", id)
		}
	}
	return &m, nil
}

// rebase moves a path under the old state root to the new one. A path outside
// it, an inbox kept in a repository for example, stays as it is.
func rebase(p, from, to string) string {
	if from == "" || !filepath.IsAbs(p) {
		return p
	}
	rel, err := filepath.Rel(from, p)
	if err != nil || !filepath.IsLocal(rel) {
		return p
	}
	return filepath.Join(to, rel)
}

// rebaseFiles rewrites the inbox paths of the two registry files.
func rebaseFiles(root, from, to string) error {
	dir := filepath.Join(root, "daemon")
	if err := rebaseJSON(filepath.Join(dir, "routes.json"), routesfile.Read, encodeRoutes, func(doc map[string]any) {
		routes, _ := doc["routes"].(map[string]any)
		for _, v := range routes {
			rebaseField(v, from, to)
		}
	}); err != nil {
		return err
	}
	return rebaseJSON(filepath.Join(dir, "adopting.json"), os.ReadFile, encodeIndented, func(doc map[string]any) {
		inboxes, _ := doc["inboxes"].([]any)
		for _, v := range inboxes {
			rebaseField(v, from, to)
		}
	})
}

func rebaseField(entry any, from, to string) {
	if m, ok := entry.(map[string]any); ok {
		if p, ok := m["inbox"].(string); ok {
			m["inbox"] = rebase(p, from, to)
		}
	}
}

// encodeRoutes is routes.json as the daemon writes it. A longer state path can
// make it too long, and the daemon would then not start.
func encodeRoutes(doc map[string]any) ([]byte, error) {
	b, err := routesfile.Encode(doc, routesfile.MaxWrite)
	var long *routesfile.TooLongError
	if errors.As(err, &long) {
		return nil, fmt.Errorf("import: %w; import into a shorter path, or remove routes from the account and export it again", err)
	}
	return b, err
}

func encodeIndented(doc map[string]any) ([]byte, error) {
	b, err := json.MarshalIndent(doc, "", "  ")
	return append(b, '\n'), err
}

func rebaseJSON(name string, read func(string) ([]byte, error), encode func(map[string]any) ([]byte, error), edit func(map[string]any)) error {
	raw, err := read(name)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber() // created times stay exact integers
	var doc map[string]any
	if err := decoder.Decode(&doc); err != nil {
		return fmt.Errorf("import: %s: %w", filepath.Base(name), err)
	}
	edit(doc)
	out, err := encode(doc)
	if err != nil {
		return err
	}
	return os.WriteFile(name, out, 0o600)
}

// rebaseTable rewrites one path column, row by row, since the mapping is not
// expressible in SQL for paths that must stay when outside the root.
func rebaseTable(tx store.Conn, table, key, column, from, to string) error {
	type row struct{ id, path string }
	var rows []row
	query := fmt.Sprintf("SELECT %s, %s FROM %s", key, column, table)
	if err := tx.Query(query, nil, func(r store.Row) error { rows = append(rows, row{r.Text(0), r.Text(1)}); return nil }); err != nil {
		return err
	}
	update := fmt.Sprintf("UPDATE %s SET %s = ? WHERE %s = ?", table, column, key)
	for _, r := range rows {
		if next := rebase(r.path, from, to); next != r.path {
			if _, err := tx.Exec(update, next, r.id); err != nil {
				return err
			}
		}
	}
	return nil
}

// adoptDatabase checks the copied records against the export, repoints the
// snapshot rows at their new home, and ends the export's own operation: the
// copy was taken while it was running, and a restart must not run it again.
func adoptDatabase(path, state string, m *exportManifest) error {
	c, err := store.Open(path, store.Writer, store.KindAccount)
	if err != nil {
		return fmt.Errorf("import: account database: %w", err)
	}
	defer c.Close()
	return c.Tx(func(tx store.Conn) error {
		recs, err := store.AccountRecords(tx)
		if err != nil {
			return err
		}
		if got := store.Digest(recs); got != m.Digest {
			return fmt.Errorf("import: the account records have digest %s, the export recorded %s", got, m.Digest)
		}
		rows, err := loadSnapshots(tx)
		if err != nil {
			return err
		}
		for _, s := range rows {
			if !slices.Contains(m.Snapshots, s.ID) {
				return fmt.Errorf("import: snapshot %s is recorded but not in the export", s.ID)
			}
			if _, err := tx.Exec("UPDATE snapshots SET dir = ? WHERE id = ?", filepath.Join(state, exportSnapshotDir, s.ID), s.ID); err != nil {
				return err
			}
		}
		for _, column := range []struct{ table, key, name string }{
			{"routes", "route", "inbox"},
			{"routes", "route", "db_path"},
			{"adoptions", "route", "inbox"},
			{"adoptions", "route", "staging_path"},
		} {
			if err := rebaseTable(tx, column.table, column.key, column.name, m.StateRoot, state); err != nil {
				return err
			}
		}
		if err := rebaseSteps(tx, m.StateRoot, state, m.Snapshots); err != nil {
			return err
		}
		return endExportOperation(tx, m.Op)
	})
}

// stepPaths are the fields of a route's step, on either backend, that hold a
// path which can be in the state directory: the route's inbox, what is in it,
// and the daemon's own sockets. The other steps name repositories, which an
// import does not move. A prompt or an argument that happens to be such a path
// is what a person wrote, and stays. What a delete removed goes with the inbox.
var stepPaths = map[string]bool{
	"inbox":                                         true,
	"env.HERDSMAN_INBOX":                            true,
	"env.HERDSMAN_PREFLIGHT":                        true,
	"sandbox.grants[]":                              true,
	"sandbox.protected[]":                           true,
	"control.captures[]":                            true,
	"control.targets[]":                             true,
	"core.service.inbox":                            true,
	"core.launch.wrapper[]":                         true,
	"core.launch.descriptor.env.HERDSMAN_INBOX":     true,
	"core.launch.descriptor.env.HERDSMAN_PREFLIGHT": true,
	"core.launch.descriptor.notice_socket":          true,
}

// rebaseSteps moves the paths in the text of every step of a route. A step that
// is done counts too: pausing or stopping a route reads what its start did. The
// snapshot of a delete has the id of its operation, and is with the others now.
func rebaseSteps(tx store.Conn, from, to string, snapshots []string) error {
	type row struct {
		op      string
		ordinal int64
		text    string
	}
	var rows []row
	err := tx.Query("SELECT op_id, ordinal, spec FROM operation_steps WHERE effect LIKE 'route.%' OR effect LIKE 'core.%'", nil, func(r store.Row) error {
		rows = append(rows, row{r.Text(0), r.Int64(1), r.Text(2)})
		return nil
	})
	if err != nil {
		return err
	}
	for _, r := range rows {
		next := rebaseText(r.text, func(at, path string) string {
			if at == "control.snapshot" && slices.Contains(snapshots, r.op) {
				return filepath.Join(to, exportSnapshotDir, r.op)
			}
			if !stepPaths[at] {
				return path
			}
			return rebase(path, from, to)
		})
		if next == r.text {
			continue
		}
		if _, err := tx.Exec("UPDATE operation_steps SET spec = ? WHERE op_id = ? AND ordinal = ?", next, r.op, r.ordinal); err != nil {
			return err
		}
	}
	return nil
}

// rebaseResources moves the folders in the state directory that a snapshot has
// an archive of. An undo puts them where the imported account looks for them.
func rebaseResources(folder, from, to string) error {
	name := filepath.Join(folder, ResourcesName)
	raw, err := os.ReadFile(name)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	next := rebaseText(string(raw), func(at, path string) string {
		if at != "scratch[].path" {
			return path
		}
		return rebase(path, from, to)
	})
	if next == string(raw) {
		return nil
	}
	return os.WriteFile(name, []byte(next), 0o600)
}

// rebaseText gives each string of a JSON document to move, with its place there,
// and keeps every byte of those that stay the same. Text that is not one JSON
// document comes back as it is.
func rebaseText(text string, move func(at, value string) string) string {
	m := mover{text: text, move: move, dec: json.NewDecoder(strings.NewReader(text))}
	if err := m.value(""); err != nil {
		return text
	}
	if _, err := m.dec.Token(); !errors.Is(err, io.EOF) {
		return text
	}
	return m.out.String() + text[m.copied:]
}

type mover struct {
	text   string
	move   func(at, value string) string
	dec    *json.Decoder
	out    strings.Builder
	copied int // how much of text is in out
}

// value reads one value, whose place in the document is at.
func (m *mover) value(at string) error {
	before := m.dec.InputOffset()
	token, err := m.dec.Token()
	if err != nil {
		return err
	}
	switch token := token.(type) {
	case string:
		next := m.move(at, token)
		if next == token {
			return nil
		}
		quoted, err := json.Marshal(next)
		if err != nil {
			return err
		}
		start := int(before) + strings.IndexByte(m.text[before:], '"')
		m.out.WriteString(m.text[m.copied:start])
		m.out.Write(quoted)
		m.copied = int(m.dec.InputOffset())
	case json.Delim:
		for m.dec.More() {
			below := at + "[]"
			if token == '{' {
				name, err := m.dec.Token()
				if err != nil {
					return err
				}
				below = strings.TrimPrefix(fmt.Sprintf("%s.%s", at, name), ".")
			}
			if err := m.value(below); err != nil {
				return err
			}
		}
		_, err := m.dec.Token()
		return err
	}
	return nil
}

func endExportOperation(tx store.Conn, op string) error {
	if _, err := tx.Exec("UPDATE operation_steps SET state = 'done' WHERE op_id = ?", op); err != nil {
		return err
	}
	if _, err := tx.Exec("UPDATE operations SET state = 'done' WHERE id = ?", op); err != nil {
		return err
	}
	return releaseLocks(tx, op)
}
