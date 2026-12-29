package sqlite

import (
	"fmt"
	"slices"
	"strings"

	"github.com/arafathusayn/herdsman/internal/cloud/receipt"
	"github.com/arafathusayn/herdsman/internal/sqlitefile"
)

// table says what becomes of a table when a person is purged. A domain that adds a table
// adds an entry here; a test compares the entries with the real schema, column by column.
type table struct {
	name string
	// person is the column with the id of the person whose rows these are.
	person string
	// text are the columns that a purge empties. Without any, it deletes the rows.
	text []string
	// tool and toolID name the row at its task tool. A purge marks them, and a row that is
	// marked is not taken in again.
	tool, toolID string
	// kept are the columns that a purge leaves: ids, times and settings.
	kept []string
	// secret is true for a table of tokens or keys. Nothing of it ever leaves the installation.
	secret bool
	// definition are the columns of a project or repository that Definitions
	// writes, for a person who sets up a new installation by hand. node is the column with
	// its id. Nothing about people and no secret can be one.
	node       string
	definition []string
}

var register = []table{
	{name: "meta", kept: []string{"k", "v"}},
	{name: "installation", kept: []string{"one", "id", "epoch", "epoch_at", "latest_at", "ceiling"}},
	{name: "node", kept: []string{"id", "kind", "added_at"}},
	{name: "link", kept: []string{"id", "kind", "src", "dst", "from_at", "to_at", "generation"}},
	{name: "audit", kept: []string{"number", "actor", "action", "object", "rule", "at"}},
	{name: "receipt", kept: []string{"number", "body"}},
	{name: "operation", kept: []string{"person", "computer", "id", "digest", "results"}},
	{name: "blocked", kept: []string{"issuer", "subject", "at"}},
	{name: "mark", kept: []string{"tool", "id", "at"}},
	{name: "person", person: "id", text: []string{"email"}, kept: []string{"issuer", "subject", "email_from", "added_at", "ended_at", "undated", "generation"}},
	// It stays, or somebody else could become the first one.
	{name: "first_admin", kept: []string{"one", "person"}},
	{name: "family", person: "person", secret: true, kept: []string{"id", "computer", "client", "nonce", "issued_at", "mark_at", "saved_at", "epoch", "resource"}},
	{name: "credential", person: "person", secret: true, kept: []string{"digest", "family", "kind", "expires_at", "used"}},
	// Nobody can tell whose it was, and it goes within hours.
	{name: "challenge", secret: true, kept: []string{"digest", "until_at"}},
	// The name of a limit is what the AI service calls it. The rows go as a whole, so the
	// sums of a project get smaller.
	{name: "usage_report", person: "person", kept: append([]string{"number", "id", "fact", "set_aside", "service", "account", "name", "window_ns", "used", "resets_at", "applies"}, tally...)},
	{name: "usage_seen", person: "person", kept: []string{"report", "at"}},
	{name: "usage_entry", person: "person", kept: append([]string{"number", "installation", "session", "run", "service", "model", "day", "project", "membership", "repository", "link",
		"account", "clock", "server_at", "took_ms", "first_at", "last_at", "set_aside"}, tally...)},
	{name: "project_name", kept: []string{"project", "name"}, node: "project", definition: []string{"project", "name"}},
	{name: "repository_address", kept: []string{"repository", "address"}, node: "repository", definition: []string{"repository", "address"}},
	{name: "usage_room", person: "person", kept: []string{"bytes"}},
	{name: "mcp_client", kept: []string{"id", "name", "added_at"}},
	{name: "mcp_redirect", kept: []string{"client", "address"}},
	{name: "clock_run", kept: []string{"name", "boot", "wall_at", "elapsed_ms", "end_at"}},
}

var tally = strings.Split("complete, "+tallyColumns, ", ")

// checkRegister compares the entries with the tables of the open file.
func checkRegister(c sqlitefile.Conn, tables []table) error {
	real := map[string][]string{}
	err := c.Query(`SELECT m.name, p.name FROM main.sqlite_schema m, pragma_table_info(m.name) p
		WHERE m.type = 'table' AND m.name NOT LIKE 'sqlite\_%' ESCAPE '\'`, nil, func(r sqlitefile.Row) error {
		real[r.Text(0)] = append(real[r.Text(0)], r.Text(1))
		return nil
	})
	if err != nil {
		return err
	}
	for _, t := range tables {
		columns, ok := real[t.name]
		if !ok {
			return fmt.Errorf("the purge register names %s, which is not in the schema or has two entries", t.name)
		}
		delete(real, t.name)
		if err := t.check(columns); err != nil {
			return err
		}
	}
	for name := range real {
		return fmt.Errorf("table %s has no entry in the purge register", name)
	}
	return nil
}

func (t table) check(columns []string) error {
	named := slices.Concat([]string{t.person, t.tool, t.toolID}, t.text, t.kept)
	named = slices.DeleteFunc(named, func(c string) bool { return c == "" })
	slices.Sort(named)
	columns = slices.Sorted(slices.Values(columns))
	if !slices.Equal(named, columns) {
		return fmt.Errorf("the purge register names %v of table %s, which has %v", named, t.name, columns)
	}
	for _, c := range t.definition {
		if !slices.Contains(t.kept, c) || !slices.Contains(t.kept, t.node) || t.person != "" || t.secret {
			return fmt.Errorf("the purge register exports %s of table %s, which is no definition of a node", c, t.name)
		}
	}
	if (t.tool == "") != (t.toolID == "") || t.person == "" && (len(t.text) > 0 || t.tool != "") {
		return fmt.Errorf("the entry of table %s in the purge register is not complete", t.name)
	}
	return nil
}

// purge deletes what t has of a person and returns what the tools call it.
func (t table) purge(c sqlitefile.Conn, person string) ([]receipt.Mark, error) {
	if t.person == "" {
		return nil, nil
	}
	var marks []receipt.Mark
	if t.tool != "" {
		// A row that no tool knows yet has nothing to mark. NULL is not <> ''.
		q := fmt.Sprintf("SELECT DISTINCT %[1]s, %[2]s FROM %[3]s WHERE %[4]s = ? AND %[1]s <> '' AND %[2]s <> '' ORDER BY 1, 2", t.tool, t.toolID, t.name, t.person)
		if err := c.Query(q, []any{person}, func(r sqlitefile.Row) error {
			marks = append(marks, receipt.Mark{Tool: r.Text(0), ID: r.Text(1)})
			return nil
		}); err != nil {
			return nil, err
		}
	}
	q := "DELETE FROM " + t.name
	if len(t.text) > 0 {
		q = "UPDATE " + t.name + " SET " + strings.Join(t.text, " = '', ") + " = ''"
	}
	_, err := c.Exec(q+" WHERE "+t.person+" = ?", person)
	return marks, err
}

const purged = "this thing was purged"

// refuseMarked makes the connection refuse text of a thing that a purge has marked.
func (t table) refuseMarked(c sqlitefile.Conn) error {
	if t.tool == "" {
		return nil
	}
	marked := fmt.Sprintf("EXISTS (SELECT 1 FROM main.mark WHERE tool = NEW.%s AND id = NEW.%s)", t.tool, t.toolID)
	raise := fmt.Sprintf("BEGIN SELECT RAISE(ABORT, '%s'); END", purged)
	if _, err := c.Exec(fmt.Sprintf("CREATE TEMP TRIGGER marked_new_%s BEFORE INSERT ON main.%s WHEN %s %s", t.name, t.name, marked, raise)); err != nil {
		return err
	}
	// An emptied row stays, so an update of it is fine as long as it brings no text.
	brings := "1"
	if len(t.text) > 0 {
		brings = "NEW." + strings.Join(t.text, " <> '' OR NEW.") + " <> ''"
	}
	_, err := c.Exec(fmt.Sprintf("CREATE TEMP TRIGGER marked_text_%s BEFORE UPDATE ON main.%s WHEN (%s) AND %s %s", t.name, t.name, brings, marked, raise))
	return err
}
