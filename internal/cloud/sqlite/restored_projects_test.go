package sqlite

import (
	"bytes"
	"context"
	"crypto/hkdf"
	"crypto/sha256"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	real "github.com/arafathusayn/herdsman/internal/cloud/adapter/kinds"
	"github.com/arafathusayn/herdsman/internal/cloud/adapter/peoplechange"
	"github.com/arafathusayn/herdsman/internal/cloud/change"
	"github.com/arafathusayn/herdsman/internal/cloud/clients"
	"github.com/arafathusayn/herdsman/internal/cloud/decision"
	"github.com/arafathusayn/herdsman/internal/cloud/graph"
	"github.com/arafathusayn/herdsman/internal/cloud/guard"
	"github.com/arafathusayn/herdsman/internal/cloud/ontology"
	"github.com/arafathusayn/herdsman/internal/cloud/people"
	"github.com/arafathusayn/herdsman/internal/cloud/people/peopletest"
	"github.com/arafathusayn/herdsman/internal/cloud/projects"
	"github.com/arafathusayn/herdsman/internal/cloud/receipt"
	"github.com/arafathusayn/herdsman/sdk/cloud"
)

// office is a Cloud with projects, whose folder can be copied.
type office struct {
	*peopletest.World
	*projects.Projects
	s    *Store
	path string
}

func officeOptions(clock Clock) Options {
	return Options{Kinds: real.Of(ontology.Builtin()), Actions: slices.Concat(peoplechange.Actions(), projects.Actions(), clients.Actions()), Clock: clock, ReceiptKey: receiptKey, Program: "v1"}
}

func openOffice(t *testing.T, path string) *office {
	t.Helper()
	return openOfficeAt(t, path, 0)
}

// openOfficeAt is openOffice with a clock that is ahead by so much from the start.
func openOfficeAt(t *testing.T, path string, ahead time.Duration) *office {
	t.Helper()
	clock := &siteClock{func() time.Time { return at(1) }}
	s, err := Open(t.Context(), path, officeOptions(clock))
	must(t, err)
	t.Cleanup(func() { _ = s.Close() })
	must(t, s.MakeOrganisation(t.Context()))
	organisation, err := s.Organisation(t.Context())
	must(t, err)
	port, err := peoplechange.New(s.Joined(), organisation)
	must(t, err)
	w := peopletest.NewWorld(t, peopletest.Fixture{Store: s.People(), Changes: port,
		Note: func(context.Context, string) error { return nil }, Notes: func() []string { return nil }})
	w.Clock.Correct(ahead)
	clock.now = w.Clock.Now
	o := w.Options()
	o.Admins, o.Rights = port, s
	w.Service, err = people.New(o)
	must(t, err)
	rights, err := guard.Table()
	must(t, err)
	p, err := projects.New(t.Context(), projects.Options{Policy: rights, Store: s.Projects(), SignIns: w.Service,
		IsAddress: func(text string) bool {
			address, err := cloud.CanonicalRepository("https://" + text)
			return err == nil && address == text
		},
		Clock: func(context.Context) (projects.Sample, error) {
			return projects.Sample{At: w.Clock.Now(), Run: "run"}, nil
		}})
	must(t, err)
	return &office{w, p, s, path}
}

// again does the changes of these receipts, as a restore of an older copy has to.
func (o *office) again(t *testing.T, rs []receipt.Receipt) {
	t.Helper()
	all := map[string]change.Action{}
	for _, a := range slices.Concat(peoplechange.Actions(), projects.Actions(), clients.Actions()) {
		all[a.Name] = a
	}
	must(t, o.s.write(t.Context(), true, func(tx changeTx) error {
		for _, r := range rs {
			c := r.Change
			if err := all[c.Action].Apply(peopleTx{tx}, &c); err != nil {
				return fmt.Errorf("%s: %w", c.Action, err)
			}
			if err := errors.Join(storeReceipt(tx.c, r), tx.keepRequest(*c.Request, []string{fmt.Sprint(r.Number)})); err != nil {
				return err
			}
		}
		return nil
	}))
}

func (o *office) receipts(t *testing.T, after int64) (rs []receipt.Receipt) {
	t.Helper()
	must(t, o.s.Read(t.Context(), func(v View) (err error) {
		rs, err = v.receipts("WHERE number > ? ORDER BY number", after)
		return err
	}))
	return rs
}

// A project and the repositories that are newer than a backup come back from the receipts
// without a name or an address. Whoever gives an address again gets the same repository.
func TestWhatIsNewerThanABackupIsTheSameThingAgain(t *testing.T) {
	path := t.TempDir()
	_, err := Init(t.Context(), path, officeOptions(&siteClock{func() time.Time { return at(1) }}))
	must(t, err)
	o, ctx := openOffice(t, path), t.Context()
	admin := o.Who(signInFirst(t, o.World, "first"))
	add := func(o *office, who people.Subject, project, address string) string {
		t.Helper()
		r, err := o.AddRepository(ctx, who, cloud.NewOperation(), project, address)
		must(t, err)
		if r.Address != address {
			t.Errorf("%s has the address %q", address, r.Address)
		}
		return r.ID
	}
	old, err := o.Create(ctx, admin, cloud.NewOperation(), "Old")
	must(t, err)
	known := add(o, admin, old.ID, "git.example.org/known")

	must(t, o.s.Close())
	backup := filepath.Join(t.TempDir(), "backup")
	must(t, os.CopyFS(backup, os.DirFS(path)))
	must(t, filepath.WalkDir(path, func(at string, d fs.DirEntry, err error) error { // The copy has other modes.
		if err != nil {
			return err
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		inside, err := filepath.Rel(path, at)
		return errors.Join(err, os.Chmod(filepath.Join(backup, inside), info.Mode().Perm()))
	}))
	o = openOffice(t, path)
	o.Clock.Add(time.Hour)
	admin = o.Who(signInFirst(t, o.World, "first"))
	ann, bob := o.Who(o.SignIn("ann")), o.Who(o.SignIn("bob")) // The backup knows neither.
	last := o.receipts(t, 0)
	fresh, err := o.Create(ctx, admin, cloud.NewOperation(), "Fresh")
	must(t, err)
	must(t, o.AddMember(ctx, admin, cloud.NewOperation(), fresh.ID, ann.Person()))
	must(t, o.Appoint(ctx, admin, cloud.NewOperation(), fresh.ID, ann.Person()))
	must(t, o.AddMember(ctx, admin, cloud.NewOperation(), fresh.ID, bob.Person()))
	first := cloud.NewOperation()
	was, err := o.AddRepository(ctx, admin, first, fresh.ID, "git.example.org/linked")
	must(t, err)
	gone := add(o, admin, fresh.ID, "git.example.org/removed")
	must(t, o.RemoveRepository(ctx, admin, cloud.NewOperation(), fresh.ID, gone))
	if back := add(o, admin, fresh.ID, "git.example.org/removed"); back != gone {
		t.Errorf("a repository that was removed comes back as %s, and was %s", back, gone)
	}
	must(t, o.RemoveRepository(ctx, admin, cloud.NewOperation(), fresh.ID, gone))
	add(o, admin, fresh.ID, "git.example.org/known")
	more := o.receipts(t, last[len(last)-1].Number)
	if text := fmt.Sprintf("%+v", more); strings.Contains(text, "example.org") || strings.Contains(text, "Fresh") {
		t.Errorf("a receipt has a text: %s", text)
	}

	r := openOffice(t, backup)
	r.Clock.Add(2 * time.Hour)
	r.again(t, more)
	admin = r.Who(signInFirst(t, r.World, "first"))
	inFresh := func() string {
		t.Helper()
		all, _, err := r.Members(ctx, admin, fresh.ID, 0, "")
		must(t, err)
		slices.SortFunc(all, func(a, b projects.Person) int { return strings.Compare(a.Person, b.Person) })
		return fmt.Sprintf("%+v", all)
	}
	members := func(annsEmail, bobsEmail string) string {
		all := []projects.Person{{Member: projects.Member{Person: ann.Person(), Admin: true}, Email: annsEmail}, {Member: projects.Member{Person: bob.Person()}, Email: bobsEmail}}
		slices.SortFunc(all, func(a, b projects.Person) int { return strings.Compare(a.Person, b.Person) })
		return fmt.Sprintf("%+v", all)
	}
	if got, want := inFresh(), members("", ""); got != want {
		t.Errorf("before they sign in again: %s, want %s", got, want)
	}
	lead, member := r.Who(r.SignIn("ann")), r.Who(r.SignIn("bob"))
	if lead.Person() != ann.Person() || member.Person() != bob.Person() {
		t.Fatalf("ann is %s now, and was %s; bob is %s, and was %s", lead.Person(), ann.Person(), member.Person(), bob.Person())
	}
	if got, want := inFresh(), members(r.Proof("ann", "").Email, r.Proof("bob", "").Email); got != want {
		t.Errorf("after they signed in: %s, want %s", got, want)
	}
	listed, _, err := r.List(ctx, admin, 0, "")
	must(t, err)
	if i := slices.IndexFunc(listed, func(p projects.Listed) bool { return p.ID == fresh.ID }); i < 0 || listed[i].Name != fresh.ID {
		t.Errorf("the project is not there under its id: %+v", listed)
	}
	addresses := func() map[string]string {
		t.Helper()
		found, _, err := r.Repositories(ctx, lead, fresh.ID, 0, "")
		must(t, err)
		out := map[string]string{}
		for _, one := range found {
			out[one.ID] = one.Address
		}
		return out
	}
	if got := addresses(); len(got) != 2 || got[was.ID] != "" || got[known] != "git.example.org/known" {
		t.Errorf("after the restore: %v", got)
	}

	// The order from before is done, and does not come twice.
	count := len(r.receipts(t, 0))
	if same, err := r.AddRepository(ctx, admin, first, fresh.ID, "git.example.org/linked"); err != nil || same.ID != was.ID {
		t.Errorf("the order from before: %+v, %v", same, err)
	}
	// It is linked and has no address. A Project Admin gives it back, without another link.
	order := cloud.NewOperation()
	for range 2 {
		if back, err := r.AddRepository(ctx, lead, order, fresh.ID, "git.example.org/linked"); err != nil || back != was {
			t.Errorf("it comes back as %+v, %v, and was %+v", back, err, was)
		}
	}
	if _, err := r.AddRepository(ctx, lead, order, fresh.ID, "git.example.org/other"); !errors.Is(err, people.ErrOtherOrder) {
		t.Errorf("the id of that order with another address: %v", err)
	}
	if _, err := r.AddRepository(ctx, lead, cloud.NewOperation(), fresh.ID, "git.example.org/linked"); !errors.Is(err, projects.ErrExists) {
		t.Errorf("once it has its address: %v", err)
	}
	if now := len(r.receipts(t, 0)); now != count {
		t.Errorf("%d receipts for an address", now-count)
	}
	if notes := r.audits(t, "repository.add", fresh.ID+"/"+was.ID, lead.Person()); notes != 1 {
		t.Errorf("%d entries say that the address was given", notes)
	}
	// One that was removed before the restore has no link, and is the same one too.
	if back := add(r, lead, fresh.ID, "git.example.org/removed"); back != gone {
		t.Errorf("the removed one is %s, and was %s", back, gone)
	}
	if got := addresses(); len(got) != 3 || got[was.ID] != was.Address {
		t.Errorf("at the end: %v", got)
	}

	// An admin gives the project its name again.
	if p, err := r.Rename(ctx, admin, cloud.NewOperation(), fresh.ID, "Fresh"); err != nil || p.Name != "Fresh" || p.ID != fresh.ID {
		t.Errorf("%+v, %v", p, err)
	}
}

// audits counts the entries of what was done. A refusal or a repeated order has a colon.
func (o *office) audits(t *testing.T, action, object, actor string) (n int) {
	t.Helper()
	must(t, o.s.Read(t.Context(), func(v View) error {
		all, err := v.Audit(1000)
		for _, e := range all {
			if e.Action == action && e.Object == object && e.Actor == actor && !strings.Contains(e.Rule, ":") {
				n++
			}
		}
		return err
	}))
	return n
}

// One address has one spelling here, and another address is another repository.
func TestAnAddressIsOneRepository(t *testing.T) {
	path := t.TempDir()
	_, err := Init(t.Context(), path, officeOptions(&siteClock{func() time.Time { return at(1) }}))
	must(t, err)
	o, ctx := openOffice(t, path), t.Context()
	admin := o.Who(signInFirst(t, o.World, "first"))
	p, err := o.Create(ctx, admin, cloud.NewOperation(), "One")
	must(t, err)
	ids := map[string]string{}
	for _, remote := range []string{"https://Git.Example.org/Team/API.git", "git@git.example.org:team/api", "ssh://git@git.example.org:22/team/api/"} {
		address, err := cloud.CanonicalRepository(remote)
		must(t, err)
		ids[projects.RepositoryID(o.s.repositoryKey, address)] = address
		if _, err := o.AddRepository(ctx, admin, cloud.NewOperation(), p.ID, remote); !errors.As(err, new(decision.FieldError)) {
			t.Errorf("%s is taken as it is: %v", remote, err)
		}
	}
	if len(ids) != 1 {
		t.Fatalf("one address has the ids %v", ids)
	}
	one, err := o.AddRepository(ctx, admin, cloud.NewOperation(), p.ID, "git.example.org/team/api")
	must(t, err)
	if ids[one.ID] == "" {
		t.Errorf("its id is %s, want one of %v", one.ID, ids)
	}
	moved, err := o.AddRepository(ctx, admin, cloud.NewOperation(), p.ID, "git.example.org/team/moved")
	must(t, err)
	if moved.ID == one.ID {
		t.Error("another address is the same repository")
	}

	// One that is here keeps its id, however it got that.
	must(t, o.s.Projects().Change(ctx, false, func(_ context.Context, tx projects.Tx) error {
		const id = "repository_of_an_earlier_kind"
		return errors.Join(tx.(projectTx).tx.AddMissingNode(graph.Node{ID: id, Kind: "repository"}), tx.PlaceRepository(id, "git.example.org/early"))
	}))
	if early, err := o.AddRepository(ctx, admin, cloud.NewOperation(), p.ID, "git.example.org/early"); err != nil || early.ID != "repository_of_an_earlier_kind" {
		t.Errorf("one that was here is %+v, %v", early, err)
	}

	// A restore makes the key again, so the way to it never changes either.
	want, err := hkdf.Key(sha256.New, receiptKey, []byte(o.s.installation), "herdsman cloud: ids of repositories", 32)
	if err != nil || !bytes.Equal(o.s.repositoryKey, want) {
		t.Errorf("the key for the ids is another one: %v", err)
	}
}

// Nobody can say from an id which address it is, and the way to an id never changes.
func TestTheIDOfARepositoryNeedsTheKey(t *testing.T) {
	key := func(b byte) []byte { return slices.Repeat([]byte{b}, 32) }
	const address = "git.example.org/team/api"
	if got := projects.RepositoryID(key(7), address); got != "repository_XKsor2xS0-S2Su3S7TQ4Mw" || projects.RepositoryID(key(8), address) == got {
		t.Errorf("the id is %s", got)
	}
}
