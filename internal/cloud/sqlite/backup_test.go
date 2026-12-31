package sqlite

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"testing/iotest"
	"time"

	"github.com/arafathusayn/herdsman/internal/cloud/graph"
	"github.com/arafathusayn/herdsman/internal/cloud/people"
	"github.com/arafathusayn/herdsman/internal/cloud/people/peopletest"
	"github.com/arafathusayn/herdsman/internal/cloud/receipt"
	"github.com/arafathusayn/herdsman/internal/sqlitefile"
)

// withoutTheKey are options as Copy gets them.
func withoutTheKey(o Options) Options { o.ReceiptKey = nil; return o }

func copyOf(t *testing.T, path string, o Options) []byte {
	t.Helper()
	to := filepath.Join(private(t), "copy.db")
	id, err := Copy(t.Context(), path, to, withoutTheKey(o))
	must(t, err)
	if want, err := InstallationIn(path); err != nil || id != want {
		t.Errorf("%q, want %q (%v)", id, want, err)
	}
	if st, err := os.Lstat(to); err != nil || st.Mode() != 0o600 {
		t.Errorf("%v %v", st, err)
	}
	b, err := os.ReadFile(to)
	must(t, err)
	return b
}

func private(t *testing.T) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "private")
	must(t, os.Mkdir(dir, 0o700))
	return dir
}

// Every table of the program, written by hand: whoever adds one decides here, before a
// reviewer, whether its rows may leave the installation.
func TestWhatABackupHas(t *testing.T) {
	want := map[string]bool{
		"meta": true, "installation": true, "node": true, "link": true, "audit": true, "receipt": true, "operation": true,
		"blocked": true, "mark": true, "person": true, "first_admin": true, "usage_report": true, "usage_seen": true, "usage_entry": true,
		"project_name": true, "repository_address": true, "mcp_client": true, "mcp_redirect": true, "usage_room": true, "clock_run": true,
		"family": false, "credential": false, "challenge": false, // sign-ins
	}
	got := map[string]bool{}
	for _, table := range register {
		got[table.name] = !table.secret
	}
	if !maps.Equal(got, want) {
		t.Errorf("a backup has %v\nwant %v", got, want)
	}
}

func TestACopyBesideTheServerHasNoSignIn(t *testing.T) {
	site := newSignIns(t)
	w := site.world(t)
	signInFirst(t, w, "first")
	for _, who := range []string{"ann", "bob", "eve"} {
		w.SignIn(who)
	}
	w.Challenge()
	secrets := site.list("SELECT id FROM family")
	must(t, site.s.r.Query("SELECT digest FROM credential UNION ALL SELECT digest FROM challenge", nil, func(r sqlitefile.Row) error {
		secrets = append(secrets, string(r.Bytes(0)))
		return nil
	}))
	if len(secrets) < 13 {
		t.Fatalf("only %d secrets", len(secrets))
	}
	var here []byte
	for _, end := range []string{"", "-wal"} {
		b, err := os.ReadFile(folder(site.path).db() + end)
		must(t, err)
		here = append(here, b...)
	}
	made := copyOf(t, site.path, peopleOptions(t, site.clock))
	for _, s := range secrets {
		if !bytes.Contains(here, []byte(s)) {
			t.Error("the search does not find a secret in the installation itself")
		}
		if bytes.Contains(made, []byte(s)) {
			t.Error("a secret is in the copy")
		}
	}
	if !bytes.Contains(made, []byte("ann@example.org")) {
		t.Error("ann is not in the copy")
	}
	w.SignIn("late") // The server goes on.
}

// bothWays runs a test for a sound copy, and for one with a last date years ahead, which needs
// a written time. change gives the copy that date, and written adds the time to the options.
func bothWays(t *testing.T, test func(t *testing.T, change func([]byte, Options) []byte, written func(Options, people.Clock) Options)) {
	t.Run("sound", func(t *testing.T) {
		test(t, func(b []byte, _ Options) []byte { return b }, func(o Options, _ people.Clock) Options { return o })
	})
	t.Run("ahead", func(t *testing.T) {
		test(t, func(b []byte, o Options) []byte {
			return editedAs(t, o, b, fmt.Sprintf("UPDATE installation SET latest_at = latest_at + %d", 3650*day))
		}, func(o Options, c people.Clock) (_ Options) {
			t.Helper()
			var err error
			o.Written, err = CheckWritten(c, c.Now())
			must(t, err)
			return o
		})
	})
}

func TestARestoreEndsEverySignIn(t *testing.T) { bothWays(t, aRestoreEndsEverySignIn) }

func aRestoreEndsEverySignIn(t *testing.T, change func([]byte, Options) []byte, written func(Options, people.Clock) Options) {
	site := newSignIns(t)
	w := site.world(t)
	signInFirst(t, w, "first")
	ann, bob := w.SignIn("ann"), w.SignIn("bob")
	annID, bobID := w.Who(ann).Person(), w.Who(bob).Person()
	w.OK(w.Remove(t.Context(), bobID))
	w.Clock.Add(time.Second)
	google := w.Google.Token(w.Proof("ann", ""))
	browser := w.Visit("ann")
	session, err := w.FinishBrowser(t.Context(), browser.Secret, browser.Back)
	w.OK(err)
	made := change(copyOf(t, site.path, peopleOptions(t, site.clock)), peopleOptions(t, site.clock))
	before, err := site.s.Status(t.Context())
	w.OK(err)
	w.OK(w.Remove(t.Context(), annID)) // The backup does not have this.

	path := t.TempDir()
	w.Clock.Add(time.Second)
	r, err := Restore(t.Context(), path, before.Installation, bytes.NewReader(made), written(peopleOptions(t, site.clock), w.Clock))
	w.OK(err)
	recorded := w.Clock.Now()
	if !r.PausedUntil.IsZero() {
		recorded = recorded.Add(time.Duration(3650*day) * time.Millisecond)
	}
	if r.Installation != before.Installation || r.LastReceipt != before.Last || r.LastChange.After(recorded) || r.LastChange.Before(recorded.Add(-time.Minute)) {
		t.Errorf("%+v, want what is in %+v", r, before)
	}
	site.close()
	site.s, site.path = nil, path
	w.Restart(site.reopen())
	after, err := site.s.Status(t.Context())
	w.OK(err)
	if after.Installation != before.Installation || after.Epoch == before.Epoch || !after.Since.After(before.Since) || after.Last != before.Last {
		t.Errorf("%+v after %+v", after, before)
	}
	if n := site.list("SELECT (SELECT count(*) FROM family) + (SELECT count(*) FROM credential) + (SELECT count(*) FROM challenge)"); n[0] != "0" {
		t.Errorf("%s secrets", n)
	}
	_, err = w.Authenticate(t.Context(), ann.Access)
	w.Refused(err, people.NoToken)
	if _, err = w.Renew(t.Context(), ann.Renewal); err == nil {
		t.Error("an old sign-in goes on")
	}
	_, err = w.AuthenticateBrowser(t.Context(), session.Secret)
	w.Refused(err, people.NoToken)
	_, err = w.AuthenticateUsage(t.Context(), google)
	w.Refused(err, people.OlderEpoch)
	w.Clock.Add(time.Second)
	_, err = w.AuthenticateUsage(t.Context(), w.Google.Token(w.Proof("bob", "")))
	w.Refused(err, people.PersonRemoved)
	// She was removed behind the backup. So she is back, and the command says that this can be.
	if got := w.Who(w.SignIn("ann")).Person(); got != annID {
		t.Errorf("ann is %s, and was %s", got, annID)
	}
}

// A backup has the registered tools and none of their codes and tokens. The restored Cloud is
// closed, and only the tools of the named admin can come in anew.
func TestARestoreEndsEveryToolAndLetsOnlyTheAdminsIn(t *testing.T) {
	bothWays(t, aRestoreEndsEveryToolAndLetsOnlyTheAdminsIn)
}

func aRestoreEndsEveryToolAndLetsOnlyTheAdminsIn(t *testing.T, change func([]byte, Options) []byte, written func(Options, people.Clock) Options) {
	b, ctx := openToolbox(t, newOffice(t)), t.Context()
	tool := b.register(t, "One")
	first := func(b *toolbox) people.Subject {
		t.Helper()
		v := b.Visit("first")
		v.Proof.Email = peopletest.FirstEmail
		session, err := b.FinishBrowser(ctx, v.Secret, v.Back)
		must(t, err)
		who, err := b.AuthenticateBrowser(ctx, session.Secret)
		must(t, err)
		return who
	}
	anns, waits := b.letIn(t, "ann", tool), b.agree(t, "ann", tool)
	firsts, err := b.grants.Agree(ctx, first(b), tool, challenge)
	must(t, err)
	site, err := b.s.Status(ctx)
	must(t, err)
	made := change(copyOf(t, b.path, officeOptions(b.Clock)), officeOptions(b.Clock))
	must(t, b.s.Close())
	path := t.TempDir()
	_, err = Restore(ctx, path, site.Installation, bytes.NewReader(made), written(officeOptions(b.Clock), b.Clock))
	must(t, err)

	o := openOffice(t, path)
	o.Clock.Add(2 * people.Tolerance) // The epoch is of the restore, and proofs have to be newer.
	options := o.World.Options()
	options.OnlyPerson, options.Rights = b.admin.Person(), o.s
	o.Service, err = people.New(options)
	must(t, err)
	b = openToolbox(t, o)
	for name, err := range map[string]error{
		"access":          second(o.AuthenticateMCP(ctx, anns.Access, tool.Resource)),
		"renewal":         second(o.RenewMCP(ctx, anns.Renewal, tool.Client, tool.Resource)),
		"code":            second(o.Redeem(ctx, waits.Secret, tool, peopletest.Verifier)),
		"the admin's own": second(o.Redeem(ctx, firsts.Secret, tool, peopletest.Verifier)),
	} {
		if !errors.Is(err, people.ErrNotSignedIn) && !errors.Is(err, people.ErrProofRefused) {
			t.Errorf("from before the restore: %s: %v", name, err)
		}
	}
	v := b.Visit("ann")
	_, err = b.FinishBrowser(ctx, v.Secret, v.Back)
	b.Refused(err, people.Closed)
	code, err := b.grants.Agree(ctx, first(b), tool, challenge) // The tool itself is in the backup.
	must(t, err)
	got, err := b.Redeem(ctx, code.Secret, tool, peopletest.Verifier)
	must(t, err)
	if who := b.WhoOf(got); who.Person() != b.admin.Person() {
		t.Errorf("%s reads", who.Person())
	}
}

// A copy has the state of one moment, whatever is written meanwhile, and holds nobody up.
func TestOthersWriteWhileACopyIsMade(t *testing.T) {
	s := team(t)
	must(t, s.Write(t.Context(), func(tx Tx) error {
		_, err := tx.c.Exec(`WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i + 1 FROM n WHERE i < 60000)
			INSERT INTO comment(tool, native, author, body) SELECT 'big', 'b' || i, 'bob', hex(zeroblob(150)) FROM n`)
		return err
	}))
	to := filepath.Join(private(t), "copy.db")
	done := make(chan error, 1)
	go func() {
		_, err := Copy(context.Background(), string(s.folder), to, withoutTheKey(options(t)))
		done <- err
	}()
	for end := time.Now().Add(20 * time.Second); ; time.Sleep(100 * time.Microsecond) {
		if st, err := os.Stat(to); err == nil && st.Size() > 0 {
			break
		}
		if time.Now().After(end) {
			t.Fatal("no copy is made")
		}
	}
	do(t, s, "link.end", 41, "kind", "member_of", "from", "ada", "to", "orchard")
	select {
	case <-done:
		t.Fatal("the copy was ready first, so this shows nothing")
	default:
	}
	must(t, <-done)
	b, err := os.ReadFile(to)
	must(t, err)
	if bytes.Contains(b, []byte("link.end")) || !bytes.Contains(b, []byte("link.add")) {
		t.Error("the copy has a part of what came after its start")
	}
	r, err := Restore(t.Context(), t.TempDir(), s.installation, bytes.NewReader(b), optionsAt(t, 50))
	if err != nil || r.LastReceipt != 3 {
		t.Errorf("%+v %v", r, err)
	}
}

// optionsAt has a clock that shows this day.
func optionsAt(t *testing.T, d int64) Options {
	o := options(t)
	o.Clock = clockAt(d * day)
	return o
}

func TestACopyOfAStoppedInstallation(t *testing.T) {
	s := team(t)
	path := string(s.folder)
	must(t, s.Close())
	before, err := os.ReadFile(s.folder.db())
	must(t, err)
	made := copyOf(t, path, options(t))
	if after, err := os.ReadFile(s.folder.db()); err != nil || !bytes.Equal(before, after) {
		t.Errorf("the copy changed the installation (%v)", err)
	}
	_, err = Restore(t.Context(), t.TempDir(), s.installation, bytes.NewReader(made), optionsAt(t, 50))
	must(t, err)
}

func TestWhatIsNoGoodForACopy(t *testing.T) {
	s := team(t)
	path := string(s.folder)
	o := withoutTheKey(options(t))
	try := func(name string, ctx context.Context, path string, o Options, want string) {
		t.Helper()
		dir := private(t)
		if _, err := Copy(ctx, path, filepath.Join(dir, "copy.db"), o); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v", name, err)
		}
	}
	bad := func(name, statement string, want string) {
		t.Helper()
		s := team(t)
		must(t, s.Write(t.Context(), func(tx Tx) error { _, err := tx.c.Exec(statement); return err }))
		try(name, t.Context(), string(s.folder), o, want)
	}
	change := func(from, to string, number int) string {
		return fmt.Sprintf("UPDATE receipt SET body = CAST(replace(CAST(body AS TEXT), '%s', '%s') AS BLOB) WHERE number = %d", from, to, number)
	}
	bad("a receipt that nobody can read", change(`"at":`, `"at":"bad","was":`, 2), "cannot be read")
	bad("a receipt of another installation", change(`"installation":"`, `"installation":"x`, 2), "after number 1")
	bad("a receipt that names another one before it", change(`"before":"`, `"before":"AAAA`, 3), "after number 2")
	bad("a receipt with another number", change(`"number":3`, `"number":4`, 3), "after number 2")
	bad("a receipt without a MAC", change(`"mac":"`, `"mac":"","was":"`, 3), "after number 2")
	try("no installation", t.Context(), t.TempDir(), o, ErrNoInstallation.Error())
	unlisted := o
	unlisted.tables = o.tables[:len(o.tables)-1]
	try("a table that nobody listed", t.Context(), path, unlisted, "table fact has no entry")
	full := o
	full.Reserve, full.Limit = 1<<58, 1<<60
	try("a full disk", t.Context(), path, full, syscall.ENOSPC.Error())
	// The copy is there twice for a while, and the server keeps its room.
	size := uint64(0)
	for _, end := range []string{"", "-wal"} {
		st, err := os.Lstat(s.folder.db() + end)
		must(t, err)
		size += uint64(st.Size())
	}
	free := freeIn
	defer func() { freeIn = free }()
	need := 2*size + 2*uint64(o.Reserve)
	freeIn = func(string) (uint64, error) { return need - 1, nil }
	try("a disk that is one byte too small", t.Context(), path, o, syscall.ENOSPC.Error())
	freeIn = func(string) (uint64, error) { return need, nil }
	copyOf(t, path, options(t))
	freeIn = free
	ctx, stop := context.WithCancelCause(t.Context())
	stop(errors.New("somebody stopped it"))
	try("stopped", ctx, path, o, "somebody stopped it")
	taken := filepath.Join(private(t), "copy.db")
	must(t, os.WriteFile(taken, []byte("mine"), 0o600))
	if _, err := Copy(t.Context(), path, taken, o); !errors.Is(err, os.ErrExist) {
		t.Errorf("over a file: %v", err)
	}
	if b, _ := os.ReadFile(taken); string(b) != "mine" {
		t.Error("it wrote over a file")
	}
}

// edited changes a copy of the data as a mistake or an intruder would.
func edited(t *testing.T, data []byte, statements ...string) []byte {
	t.Helper()
	return editedAs(t, options(t), data, statements...)
}

// editedAs is edited for a copy that was made with these options.
func editedAs(t *testing.T, o Options, data []byte, statements ...string) []byte {
	t.Helper()
	o, err := o.withDefaults()
	must(t, err)
	path := filepath.Join(private(t), "x.db")
	must(t, os.WriteFile(path, data, 0o600))
	c, err := sqlitefile.Open(path, sqlitefile.Writer, sqlitefile.Schema{Files: o.schema.Files, Kind: "cloud", Program: "v1.0.0", Remedy: "x"})
	must(t, err)
	for _, q := range append([]string{"PRAGMA foreign_keys = OFF"}, statements...) {
		if _, err := c.Exec(q); err != nil {
			t.Fatal(q, err)
		}
	}
	must(t, c.Query("PRAGMA wal_checkpoint(TRUNCATE)", nil, func(sqlitefile.Row) error { return nil }))
	must(t, c.Close())
	b, err := os.ReadFile(path)
	must(t, err)
	return b
}

func TestABackupThatIsNotWholeIsRefused(t *testing.T) {
	s := team(t)
	made := copyOf(t, string(s.folder), options(t))
	another := team(t).installation
	good := optionsAt(t, 50)
	otherKey := good
	otherKey.ReceiptKey = bytes.Repeat([]byte{1}, receipt.KeySize)
	unlisted := good
	unlisted.tables = good.tables[:len(good.tables)-1]
	gone := errors.New("the disk is away")
	torn := bytes.Clone(made)
	// The middle pages, in which there is something.
	for i := len(torn) / 3; i < len(torn)/3+3*pageSize; i++ {
		torn[i] ^= 0x55
	}
	// One name in a table, and not in its indexes. Every page can still be read.
	swapped := bytes.Replace(made, []byte("l1member_ofadaorchard"), []byte("l1member_ofboborchard"), 1)
	if bytes.Equal(swapped, made) {
		t.Fatal("the row was not found")
	}
	path := t.TempDir()
	type bad struct {
		installation string
		from         io.Reader
		o            Options
		want         error
	}
	all := func() map[string]bad {
		return map[string]bad{
			"nothing":                  {s.installation, bytes.NewReader(nil), good, sqlitefile.ErrSchemaNone},
			"the end is missing":       {s.installation, io.MultiReader(bytes.NewReader(made[:len(made)/2]), iotest.ErrReader(gone)), good, gone},
			"torn pages":               {s.installation, bytes.NewReader(torn), good, nil},
			"an index that differs":    {s.installation, bytes.NewReader(swapped), good, ErrDamaged},
			"of another installation":  {another, bytes.NewReader(made), good, ErrDamaged},
			"another key":              {s.installation, bytes.NewReader(made), otherKey, receipt.ErrBroken},
			"the last receipt is gone": {s.installation, bytes.NewReader(edited(t, made, "DELETE FROM receipt")), good, ErrDamaged},
			"a receipt is gone":        {s.installation, bytes.NewReader(edited(t, made, "DELETE FROM receipt WHERE number = 2")), good, ErrDamaged},
			"the first one was changed": {s.installation, bytes.NewReader(edited(t, made,
				"UPDATE receipt SET body = CAST(replace(CAST(body AS TEXT), '\"at\":', '\"at\":1') AS BLOB) WHERE number = 1")), good, receipt.ErrBroken},
			"loose ends":                     {s.installation, bytes.NewReader(edited(t, made, "DELETE FROM node WHERE id = 'orchard'")), good, ErrDamaged},
			"an unlisted table":              {s.installation, bytes.NewReader(made), unlisted, nil},
			"a last date without a next one": {s.installation, bytes.NewReader(edited(t, made, "UPDATE installation SET latest_at = 9223372036854775807")), good, ErrDamaged},
			"a clock behind":                 {s.installation, bytes.NewReader(made), optionsAt(t, 1), ErrClockBehind},
		}
	}
	refused := func(name string, c bad) {
		t.Helper()
		if _, err := Restore(t.Context(), path, c.installation, c.from, c.o); err == nil || !errors.Is(err, c.want) && c.want != nil {
			t.Errorf("%s: %v", name, err)
		}
		// The same folder every time: a refused backup leaves nothing.
		if left, err := os.ReadDir(path); err != nil || slices.ContainsFunc(left, func(e os.DirEntry) bool { return e.Name() != "lock" }) {
			t.Errorf("%s leaves %v (%v)", name, left, err)
		}
	}
	for name, c := range all() {
		refused(name, c)
	}
	// A written time is no way around any of it.
	written, err := CheckWritten(elapsing{good.Clock}, good.Clock.Now())
	must(t, err)
	for name, c := range all() {
		if c.o.Written = written; name != "a clock behind" {
			refused(name+", with the time", c)
		}
	}
	if _, err := Restore(t.Context(), path, s.installation, bytes.NewReader(made), good); err != nil {
		t.Errorf("the whole one: %v", err)
	}
	if _, err := Restore(t.Context(), path, s.installation, bytes.NewReader(made), good); !errors.Is(err, ErrNotEmpty) {
		t.Errorf("over an installation: %v", err)
	}
}

// A copy from a program that did not know the sign-ins as secrets has them still.
func TestARestoreTakesSecretsOutToo(t *testing.T) {
	s := team(t)
	made := edited(t, copyOf(t, string(s.folder), options(t)), "INSERT INTO tool_key(person, secret) VALUES ('ada', 'pk_very_secret')",
		"INSERT INTO clock_run(name, boot, wall_at, elapsed_ms) VALUES ('run', 'boot', 1, 1)")
	path := t.TempDir()
	_, err := Restore(t.Context(), path, s.installation, bytes.NewReader(made), optionsAt(t, 50))
	must(t, err)
	r := openAt(t, path, optionsAt(t, 50))
	rows := dump(t, r.w)
	if strings.Contains(rows, "pk_very_secret") || !strings.Contains(rows, `comment|"clickup"|"c2"`) {
		t.Error("the secret came back, or nothing did")
	}
	// No date of the old server goes on behind the copy.
	n := 0
	must(t, r.w.Query("SELECT 1 FROM clock_run WHERE end_at IS NULL", nil, func(sqlitefile.Row) error { n++; return nil }))
	if n != 0 {
		t.Error("the run of the old clock goes on")
	}
	b, err := os.ReadFile(r.folder.db())
	must(t, err)
	if bytes.Contains(b, []byte("pk_very_secret")) {
		t.Error("the file still has the secret")
	}
	// It works like any other.
	do(t, r, "link.end", 60, "kind", "member_of", "from", "ada", "to", "orchard")
	must(t, r.Write(t.Context(), func(tx Tx) error { return tx.AddNode(graph.Node{ID: "newer", Kind: "project"}) }))
}

// The room on the disk is counted for two files. A backup of an older version is brought up to
// date first, which makes a third one; that has to be gone before the new file is written.
func TestARestoreOfAnOlderBackupNeedsNoMoreRoom(t *testing.T) {
	old := options(t)
	old.schema, old.tables = withFiles(t, ""), register
	path := t.TempDir()
	_, err := Init(t.Context(), path, old)
	must(t, err)
	made := copyOf(t, path, old)

	dir := private(t)
	from, to := filepath.Join(dir, "all.db"), filepath.Join(dir, "cloud.db")
	must(t, os.WriteFile(from, made, 0o600))
	// This stops it where it would begin to write the new file.
	must(t, os.WriteFile(to, nil, 0o600))
	o, err := options(t).withDefaults()
	must(t, err)
	if err := withoutSecrets(t.Context(), from, to, o); !errors.Is(err, fs.ErrExist) {
		t.Fatal("it did not stop at the new file:", err)
	}
	c, err := sqlitefile.Open(from, sqlitefile.Reader, *o.schema)
	if err != nil {
		t.Fatal("the backup was not brought up to date before:", err)
	}
	must(t, c.Close())
	files, err := os.ReadDir(dir)
	must(t, err)
	for _, f := range files {
		if sqlitefile.IsBackup(f.Name()) {
			t.Error(f.Name(), "is still there and takes room")
		}
	}
}

// Restore is of use without the folder around it too, so it cleans up by itself. The copy from
// before the upgrade has everything in it, without encryption.
func TestARestoreOfAnOlderBackupThatFailsLeavesNothing(t *testing.T) {
	old := options(t)
	old.schema, old.tables = withFiles(t, ""), register
	from := t.TempDir()
	_, err := Init(t.Context(), from, old)
	must(t, err)
	installation, err := InstallationIn(from)
	must(t, err)
	made := copyOf(t, from, old)

	path := t.TempDir()
	db := filepath.Join(path, "db")
	backup := fmt.Sprintf("all.db.v%d.bak", ownFiles(t))
	why := errors.New("the disk is away")
	full := optionsAt(t, 50)
	real := dropBackups
	defer func() { dropBackups = real }()
	for name, c := range map[string]struct {
		from io.Reader
		drop func(string, sqlitefile.Schema) error
		want error
	}{
		"behind the upgrade": {bytes.NewReader(made), func(string, sqlitefile.Schema) error {
			_, err := os.Lstat(filepath.Join(db, backup))
			return errors.Join(why, err)
		}, why},
		"in the middle of the copy": {io.MultiReader(bytes.NewReader(made), readerOf(func() error {
			return errors.Join(why, os.WriteFile(filepath.Join(db, backup+".tmp"), []byte("a part"), 0o600))
		})), real, why},
	} {
		dropBackups = c.drop
		if _, err := Restore(t.Context(), path, installation, c.from, full); !errors.Is(err, c.want) || errors.Is(err, os.ErrNotExist) {
			t.Errorf("%s: %v", name, err)
		}
		if left, err := os.ReadDir(path); err != nil || slices.ContainsFunc(left, func(e os.DirEntry) bool { return e.Name() != "lock" }) {
			in, _ := os.ReadDir(db)
			t.Fatalf("%s: it leaves %v with %v (%v)", name, left, in, err)
		}
	}
	dropBackups = real
	if _, err := Restore(t.Context(), path, installation, bytes.NewReader(made), full); err != nil {
		t.Errorf("once more in the same folder: %v", err)
	}
}

// readerOf is a reader that only fails.
type readerOf func() error

func (r readerOf) Read([]byte) (int, error) { return 0, r() }

// Only the main file is taken, so all has to be in it, and a copy that somebody has open is
// refused.
func TestAFinishedCopyIsInOneFile(t *testing.T) {
	s := team(t)
	o := options(t)
	schema := sqlitefile.Schema{Files: o.schema.Files, Kind: "cloud", Program: "v1.0.0", Remedy: "x"}
	path := filepath.Join(private(t), "x.db")
	must(t, sqlitefile.Copy(t.Context(), s.folder.db(), schema, path))
	c, err := sqlitefile.Open(path, sqlitefile.Writer, schema)
	must(t, err)
	defer c.Close()
	_, err = c.Exec("UPDATE link SET to_at = 9999999999999")
	must(t, err)
	reader, err := sqlitefile.Open(path, sqlitefile.Reader, schema)
	must(t, err)
	must(t, reader.Tx(func(r sqlitefile.Conn) error {
		must(t, r.Query("SELECT 1 FROM meta", nil, func(sqlitefile.Row) error { return nil }))
		if err := intoOneFile(c); err == nil || !strings.Contains(err.Error(), "in use") {
			t.Errorf("beside a reader: %v", err)
		}
		return nil
	}))
	must(t, reader.Close())
	must(t, intoOneFile(c))
	if st, err := os.Lstat(path + "-wal"); err == nil && st.Size() > 0 {
		t.Errorf("%d bytes are still beside the file", st.Size())
	}
}

// So many sign-ins that their tables and indexes have pages above pages. When such a tree
// shrinks, SQLite leaves pieces of rows in the pages that stay.
func TestNoTraceOfManySignIns(t *testing.T) {
	s := team(t)
	var planted []string
	must(t, s.Write(t.Context(), func(tx Tx) error {
		run := func(q string, args ...any) { _, err := tx.c.Exec(q, args...); must(t, err) }
		digest := func(name string, i int) []byte {
			d := sha256.Sum256(fmt.Appendf(nil, "%s %d", name, i))
			planted = append(planted, string(d[:]))
			return d[:]
		}
		run("INSERT INTO person(id, issuer, subject, email, added_at, undated, generation) VALUES ('ada', 'i', 's', 'ada@example.org', 1, 0, 0)")
		for i := range 300 {
			id, nonce := fmt.Sprintf("family_planted_%04d", i), fmt.Sprintf("nonce_planted_%04d_and_a_long_one", i)
			planted = append(planted, id, nonce)
			run("INSERT INTO family(id, person, computer, client, nonce, issued_at, mark_at, saved_at, epoch) VALUES (?, 'ada', 'computer', 'client', ?, ?, ?, ?, 'epoch')", id, nonce, i, i, i)
			for _, kind := range []string{"access", "renewal"} {
				run("INSERT INTO credential(digest, family, person, kind, expires_at, used) VALUES (?, ?, 'ada', ?, ?, 0)", digest(kind, i), id, kind, i)
			}
			run("INSERT INTO challenge(digest, until_at) VALUES (?, ?)", digest("challenge", i), i)
		}
		return nil
	}))
	// A copy with everything in it, as from a program that knew no table of secrets.
	all := filepath.Join(private(t), "all.db")
	o := options(t)
	must(t, sqlitefile.Copy(t.Context(), s.folder.db(), sqlitefile.Schema{Files: o.schema.Files, Kind: "cloud", Program: "v1.0.0", Remedy: "x"}, all))
	raw, err := os.ReadFile(all)
	must(t, err)
	path := t.TempDir()
	_, err = Restore(t.Context(), path, s.installation, bytes.NewReader(raw), optionsAt(t, 50))
	must(t, err)
	restored := map[string][]byte{}
	must(t, filepath.WalkDir(path, func(name string, e fs.DirEntry, err error) error {
		if err == nil && e.Type().IsRegular() && e.Name() != "reserve" {
			restored[e.Name()], err = os.ReadFile(name)
		}
		return err
	}))
	files := map[string][]byte{"the copy": copyOf(t, string(s.folder), options(t))}
	maps.Copy(files, restored)
	for _, secret := range planted {
		if !bytes.Contains(raw, []byte(secret)) {
			t.Fatal("the search does not find what was planted")
		}
	}
	for name, text := range files {
		n := 0
		for _, secret := range planted {
			n += bytes.Count(text, []byte(secret))
		}
		if n > 0 {
			t.Errorf("%s has %d traces of secrets", name, n)
		}
	}
	if !bytes.Contains(files["the copy"], []byte("ada@example.org")) || !bytes.Contains(files["cloud.db"], []byte("ada@example.org")) {
		t.Error("ada is missing")
	}
}

// The receipts are read in parts, and none is left out.
func TestALongChainIsCheckedToItsEnd(t *testing.T) {
	const many = 2*receiptsAtOnce + 7
	s := team(t)
	must(t, s.Write(t.Context(), func(tx Tx) error {
		end, err := tx.last()
		must(t, err)
		for end.Number < many {
			r, err := receipt.Seal(receiptKey, s.installation, end, receipt.Change{Action: "link.end", Actor: "root", Rule: "r", IDs: map[string]string{"from": "ada"}, At: 41 * day})
			must(t, err)
			must(t, storeReceipt(tx.c, r))
			end = r.Head()
		}
		return nil
	}))
	made := copyOf(t, string(s.folder), options(t))
	r, err := Restore(t.Context(), t.TempDir(), s.installation, bytes.NewReader(made), optionsAt(t, 50))
	if err != nil || r.LastReceipt != many {
		t.Errorf("%+v %v", r, err)
	}
	for number, spoil := range map[int]string{many - 1: "'\"actor\":\"root\"', '\"actor\":\"bob\"'", receiptsAtOnce + 1: "'\"rule\":\"r\"', '\"rule\":\"s\"'"} {
		bad := edited(t, made, fmt.Sprintf("UPDATE receipt SET body = CAST(replace(CAST(body AS TEXT), %s) AS BLOB) WHERE number = %d", spoil, number))
		if _, err := Restore(t.Context(), t.TempDir(), s.installation, bytes.NewReader(bad), optionsAt(t, 50)); !errors.Is(err, receipt.ErrBroken) {
			t.Errorf("number %d was changed: %v", number, err)
		}
	}
	must(t, s.Write(t.Context(), func(tx Tx) error {
		_, err := tx.c.Exec("UPDATE receipt SET body = CAST(replace(CAST(body AS TEXT), '\"at\":', '\"at\":\"bad\",\"was\":') AS BLOB) WHERE number = ?", many-1)
		return err
	}))
	if _, err := Copy(t.Context(), string(s.folder), filepath.Join(private(t), "copy.db"), withoutTheKey(options(t))); !errors.Is(err, ErrDamaged) {
		t.Errorf("a receipt near the end cannot be read: %v", err)
	}
}
