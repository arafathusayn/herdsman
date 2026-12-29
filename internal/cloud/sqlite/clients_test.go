package sqlite

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/arafathusayn/herdsman/internal/cloud/clients"
	"github.com/arafathusayn/herdsman/internal/cloud/decision"
	"github.com/arafathusayn/herdsman/internal/cloud/grants"
	"github.com/arafathusayn/herdsman/internal/cloud/guard"
	"github.com/arafathusayn/herdsman/internal/cloud/people"
	"github.com/arafathusayn/herdsman/internal/cloud/people/peopletest"
	"github.com/arafathusayn/herdsman/internal/sqlitefile"
	"github.com/arafathusayn/herdsman/sdk/cloud"
)

const back = "http://127.0.0.1:4000/callback"

// toolbox is an office whose admin registers AI tools.
type toolbox struct {
	*office
	*clients.Clients
	grants *grants.Grants
	admin  people.Subject
}

func openToolbox(t *testing.T, o *office) *toolbox {
	t.Helper()
	rights, err := guard.Table()
	must(t, err)
	c, err := clients.New(t.Context(), rights, o.s.Clients(), o.Service)
	must(t, err)
	return &toolbox{o, c, grantsOf(t, o, c), o.Who(signInFirst(t, o.World, "first"))}
}

func (b *toolbox) register(t *testing.T, name string) people.Tool {
	t.Helper()
	one, err := b.Clients.Add(t.Context(), b.admin, cloud.NewOperation(), name, []string{back})
	must(t, err)
	return people.Tool{Client: one.ID, Redirect: back, Resource: peopletest.Tool.Resource}
}

func (b *toolbox) agree(t *testing.T, subject string, tool people.Tool) people.Code {
	t.Helper()
	code, err := b.grants.Agree(t.Context(), b.InBrowser(subject), tool, challenge)
	must(t, err)
	return code
}

func (b *toolbox) letIn(t *testing.T, subject string, tool people.Tool) people.Tokens {
	t.Helper()
	got, err := b.Redeem(t.Context(), b.agree(t, subject, tool).Secret, tool, peopletest.Verifier)
	must(t, err)
	return got
}

func (b *toolbox) names(t *testing.T) (out []string) {
	t.Helper()
	all, next, err := b.Clients.List(t.Context(), b.admin, 0, "")
	must(t, err)
	if next != "" {
		t.Error("there is another page")
	}
	for _, one := range all {
		out = append(out, one.Name)
	}
	slices.Sort(out)
	return out
}

func TestAnAdminRegistersTools(t *testing.T) {
	b, ctx := openToolbox(t, newOffice(t)), t.Context()
	operation := cloud.NewOperation()
	redirects := []string{"https://tool.example.org/back", back}
	one, err := b.Clients.Add(ctx, b.admin, operation, "One", redirects)
	must(t, err)
	if !strings.HasPrefix(one.ID, "mcp_client_") || one.Name != "One" || !slices.Equal(one.Redirects, []string{back, "https://tool.example.org/back"}) {
		t.Errorf("%+v", one)
	}
	if again, err := b.Clients.Add(ctx, b.admin, operation, "One", redirects); err != nil || again.ID != one.ID {
		t.Errorf("the same order: %+v, %v", again, err)
	}
	if _, err := b.Clients.Add(ctx, b.admin, operation, "One", redirects[:1]); !errors.Is(err, people.ErrOtherOrder) {
		t.Error("another order with its id:", err)
	}
	if _, err := b.Clients.Add(ctx, b.admin, cloud.NewOperation(), "One", redirects); !errors.Is(err, clients.ErrExists) {
		t.Error("the same name:", err)
	}
	for field, x := range map[string]struct {
		name      string
		redirects []string
	}{
		"name": {"a\nb", redirects}, "redirect_uris none": {"a", nil}, "redirect_uris twice": {"a", []string{back, back}},
		"redirect_uris bad": {"a", []string{back, "http://tool.example.org/x"}}, "redirect_uris many": {"a", many(11)},
	} {
		_, err := b.Clients.Add(ctx, b.admin, cloud.NewOperation(), x.name, x.redirects)
		if e, ok := errors.AsType[decision.FieldError](err); !ok || e.Field != strings.Fields(field)[0] {
			t.Errorf("%s: %v", field, err)
		}
	}
	if _, err := b.Clients.Add(ctx, b.admin, cloud.NewOperation(), "Ten", many(10)); err != nil {
		t.Error(err)
	}

	// Nobody else does it, or hears which there are. Whoever was refused is in the audit.
	ann, tool := b.Who(b.SignIn("ann")), b.through(t, "first", people.Tool{Client: one.ID, Redirect: back, Resource: peopletest.Tool.Resource})
	for name, who := range map[string]people.Subject{"a member": ann, "the tool of an admin": tool} {
		_, err := b.Clients.Add(ctx, who, cloud.NewOperation(), "Mine", redirects)
		err2 := b.Clients.Remove(ctx, who, cloud.NewOperation(), one.ID)
		if !errors.Is(err, decision.ErrDenied) || !errors.Is(err2, decision.ErrDenied) {
			t.Errorf("%s: %v, %v", name, err, err2)
		}
		if all, _, err := b.Clients.List(ctx, who, 0, ""); len(all) > 0 {
			t.Errorf("%s sees %+v, %v", name, all, err)
		}
	}
	entries := b.entries(t, "mcp_client.")
	again := 0
	for _, e := range entries {
		if strings.HasPrefix(e.Rule, "done-before:") {
			if again++; e.Object != one.ID || e.Action != "mcp_client.add" {
				t.Errorf("the order that came again is written down as %+v", e)
			}
		}
	}
	if again != 1 {
		t.Errorf("%d orders came again: %+v", again, entries)
	}
	refused := 0 // two changes and one list for each
	for _, e := range entries {
		if strings.HasPrefix(e.Rule, "refused:") {
			refused++
		}
	}
	if e := entries[0]; refused != 6 || e.Actor != b.admin.Person() || e.Object != one.ID || e.Action != "mcp_client.add" || strings.Contains(e.Rule, ":") {
		t.Errorf("%d were refused; %+v", refused, entries)
	}
	if got := b.names(t); !slices.Equal(got, []string{"One", "Ten"}) {
		t.Error(got)
	}
	// Pages, by the id.
	page, next, err := b.Clients.List(ctx, b.admin, 1, "")
	must(t, err)
	rest, end, err := b.Clients.List(ctx, b.admin, 1, next)
	must(t, err)
	if len(page) != 1 || len(rest) != 1 || end != "" || page[0].ID >= rest[0].ID {
		t.Errorf("%+v, %+v, %q", page, rest, end)
	}

	// A receipt has the id and nothing else.
	if text := fmt.Sprintf("%+v", b.receipts(t, 0)); !strings.Contains(text, one.ID) || strings.Contains(text, "One") || strings.Contains(text, "127.0.0.1") {
		t.Error(text)
	}
	for _, id := range []string{"mcp_client_gone", one.ID} {
		err := b.Clients.Remove(ctx, b.admin, cloud.NewOperation(), id)
		if (err == nil) != (id == one.ID) || err != nil && !errors.Is(err, decision.ErrDenied) {
			t.Errorf("%s: %v", id, err)
		}
	}
	if err := b.Clients.Remove(ctx, b.admin, cloud.NewOperation(), "a text"); !errors.As(err, new(decision.FieldError)) {
		t.Error(err)
	}
}

// through is somebody by an AI tool that they let in.
func (b *toolbox) through(t *testing.T, subject string, tool people.Tool) people.Subject {
	t.Helper()
	return b.WhoOf(b.letIn(t, subject, tool))
}

func many(n int) (out []string) {
	for i := range n {
		out = append(out, fmt.Sprintf("https://tool.example.org/%d", i))
	}
	return out
}

// Only a tool that is registered, with an address that is registered, gets a code.
func TestACodeIsForARegisteredToolAndAddress(t *testing.T) {
	b, ctx := openToolbox(t, newOffice(t)), t.Context()
	tool := b.register(t, "One")
	ann := b.InBrowser("ann")
	for name, x := range map[string]struct {
		client, redirect string
		want             bool
	}{
		"as registered": {tool.Client, back, true}, "another port": {tool.Client, "http://127.0.0.1:9/callback", true},
		"another path": {tool.Client, back + "/", false}, "localhost": {tool.Client, "http://localhost:4000/callback", false},
		"another host": {tool.Client, "http://127.0.0.1:4000@evil.example/callback", false}, "no address": {tool.Client, "", false},
		"another client": {"mcp_client_other", back, false}, "no client": {"", back, false},
	} {
		code, err := b.grants.Agree(ctx, ann, people.Tool{Client: x.client, Redirect: x.redirect, Resource: tool.Resource}, challenge)
		if (err == nil) != x.want || (code != people.Code{}) != x.want || err != nil && x.client != "" && x.redirect != "" && !errors.Is(err, clients.ErrUnknown) {
			t.Errorf("%s: %v", name, err)
		}
	}
	// Outside a transaction it says nothing.
	if err := b.May(ctx, tool.Client, back); err == nil {
		t.Error("it answers outside")
	}
}

func TestARemovedToolIsGoneForEverybody(t *testing.T) {
	b, ctx := openToolbox(t, newOffice(t)), t.Context()
	one, two := b.register(t, "One"), b.register(t, "Two")
	type grant struct {
		who    string
		tool   people.Tool
		tokens people.Tokens
		stream context.Context
	}
	var all []*grant
	codes := map[string]people.Code{}
	for _, who := range []string{"ann", "bob"} {
		for name, tool := range map[string]people.Tool{"one": one, "two": two} {
			g := &grant{who: who, tool: tool, tokens: b.letIn(t, who, tool)}
			stream, done, err := b.Follow(ctx, b.WhoOf(g.tokens))
			must(t, err)
			defer done()
			g.stream = stream
			all = append(all, g)
			codes[who+name] = b.agree(t, who, tool)
		}
	}
	terminal := b.SignIn("ann")
	check := func(when string) {
		t.Helper()
		for _, g := range all {
			_, err := b.AuthenticateMCP(ctx, g.tokens.Access, g.tool.Resource)
			next, err2 := b.RenewMCP(ctx, g.tokens.Renewal, g.tool.Client, g.tool.Resource)
			if g.tool == one && (people.ReasonOf(err) != people.NoToken || people.ReasonOf(err2) != people.NoToken) || g.tool == two && (err != nil || err2 != nil) {
				t.Errorf("%s, %s with %s: %v, %v", when, g.who, g.tool.Client, err, err2)
			}
			if err2 == nil {
				g.tokens = next
			}
		}
		b.Who(terminal)
	}
	operation := cloud.NewOperation()
	must(t, b.Clients.Remove(ctx, b.admin, operation, one.Client))
	for _, g := range all {
		if (g.stream.Err() != nil) != (g.tool == one) {
			t.Errorf("the open answer of %s to %s: %v", g.who, g.tool.Client, g.stream.Err())
		}
	}
	check("at once")
	_, err := b.Redeem(ctx, codes["annone"].Secret, one, peopletest.Verifier)
	b.Refused(err, people.NoToken)
	_, err = b.Redeem(ctx, codes["anntwo"].Secret, two, peopletest.Verifier)
	must(t, err)

	again := b.register(t, "One")
	if again.Client == one.Client {
		t.Error("it has its old id")
	}
	must(t, b.Clients.Remove(ctx, b.admin, operation, one.Client)) // The order that came again.
	clock := b.Clock
	must(t, b.s.Close())
	o := openOffice(t, b.path)
	o.Clock.Add(clock.Now().Sub(o.Clock.Now()))
	b = openToolbox(t, o)
	check("after a restart, and registered again")
	for _, tool := range []people.Tool{one, again} {
		_, err = b.Redeem(ctx, codes["bobone"].Secret, tool, peopletest.Verifier)
		b.Refused(err, people.NoToken)
	}
	if _, err := b.grants.Agree(ctx, b.InBrowser("ann"), one, challenge); !errors.Is(err, clients.ErrUnknown) {
		t.Error("the old id gets a code:", err)
	}
	b.letIn(t, "ann", again)
}

func TestARemovalWhileTheToolIsLetIn(t *testing.T) {
	b, ctx := openToolbox(t, newOffice(t)), t.Context()
	who := b.InBrowser("ann")
	for i := range 15 {
		tool := b.register(t, fmt.Sprint("Tool ", i))
		old, waiting := b.letIn(t, "ann", tool), b.agree(t, "ann", tool)
		var code people.Code
		var tokens [2]people.Tokens
		var removed error
		all, begin := sync.WaitGroup{}, make(chan struct{})
		for _, do := range []func(){
			func() { removed = b.Clients.Remove(ctx, b.admin, cloud.NewOperation(), tool.Client) },
			func() { code, _ = b.grants.Agree(ctx, who, tool, challenge) },
			func() { tokens[0], _ = b.Redeem(ctx, waiting.Secret, tool, peopletest.Verifier) },
			func() { tokens[1], _ = b.RenewMCP(ctx, old.Renewal, tool.Client, tool.Resource) },
		} {
			all.Go(func() { <-begin; do() })
		}
		close(begin)
		all.Wait()
		must(t, removed)
		_, err := b.Redeem(ctx, code.Secret, tool, peopletest.Verifier)
		for _, one := range append(tokens[:], old) {
			if _, err := b.AuthenticateMCP(ctx, one.Access, tool.Resource); err == nil {
				t.Fatal("the tool reads after its removal")
			}
		}
		if err == nil {
			t.Fatal("a code came after the removal")
		}
	}
}

// When anything on the way fails, the tool is there with all its sign-ins, or nothing of it is.
func TestARegistrationOrARemovalIsWhole(t *testing.T) {
	b, ctx := openToolbox(t, newOffice(t)), t.Context()
	tool := b.register(t, "One")
	b.letIn(t, "ann", tool)
	kept := func() string {
		var out strings.Builder
		for line := range strings.Lines(dump(t, b.s.w)) {
			if !strings.HasPrefix(line, "audit|") && !strings.HasPrefix(line, "installation|") && !strings.HasPrefix(line, "sqlite_") {
				out.WriteString(line)
			}
		}
		return out.String()
	}
	for name, order := range map[string]func(op string) error{
		"add":    func(op string) error { _, err := b.Clients.Add(ctx, b.admin, op, "Two", []string{back}); return err },
		"remove": func(op string) error { return b.Clients.Remove(ctx, b.admin, op, tool.Client) },
	} {
		w, r, before, stopped, done := b.s.w, b.s.r, kept(), 0, false
		for step := 1; !done && step < 1000; step++ {
			count, op := 0, cloud.NewOperation()
			b.s.w, b.s.r = flaky{Conn: w, at: step, count: &count}, flaky{Conn: r, at: step, count: &count}
			err := order(op)
			b.s.w, b.s.r = w, r
			if done = count < step; done {
				must(t, err)
				break
			}
			if stopped++; err == nil || kept() != before {
				t.Fatalf("%s: step %d failed with %v, and something was done: %v", name, step, err, kept() != before)
			}
		}
		if !done || stopped < 15 || kept() == before {
			t.Errorf("%s: %d stops, and at the end done: %v", name, stopped, done)
		}
	}
}

func TestAToolOnAFullDisk(t *testing.T) {
	full := realFull(t)
	b, ctx := openToolbox(t, newOffice(t)), t.Context()
	tool := b.register(t, "One")
	tokens := b.letIn(t, "ann", tool)
	real := b.s.w
	b.s.w = fullUntilReserveIsGone{Conn: real, reserve: b.s.folder.reserve(), err: full, writesOnly: true}
	defer func() { b.s.w = real }()
	if _, err := b.Clients.Add(ctx, b.admin, cloud.NewOperation(), "Two", []string{back}); !errors.Is(err, ErrFull) {
		t.Error("an addition:", err)
	}
	if _, _, err := b.Clients.List(ctx, b.admin, 0, ""); !errors.Is(err, ErrFull) {
		t.Error("the list, which a removal by the id can do without:", err)
	}
	must(t, b.Clients.Remove(ctx, b.admin, cloud.NewOperation(), tool.Client))
	_, err := b.AuthenticateMCP(ctx, tokens.Access, tool.Resource)
	b.Refused(err, people.NoToken)
	// The line in the audit about an order that comes again has the same room.
	if on := b.s.actions; !on.Restrict("mcp_client.remove") || on.Restrict("mcp_client.add") {
		t.Error("only a removal may use the room that is kept free")
	}
}

// A restore goes back to a copy and does the newer changes again. Everybody has to say yes
// again, and a tool that was removed since stays away.
func TestToolsAfterARestore(t *testing.T) {
	b, ctx := openToolbox(t, newOffice(t)), t.Context()
	one, two := b.register(t, "One"), b.register(t, "Two")
	ones, twos, waiting := b.letIn(t, "ann", one), b.letIn(t, "ann", two), b.agree(t, "ann", two)
	for range 4 {
		b.agree(t, "ann", two)
	}
	if _, err := b.grants.Agree(ctx, b.InBrowser("ann"), two, challenge); !errors.Is(err, people.ErrTooManyCodes) {
		t.Error("a sixth code:", err)
	}
	last := b.receipts(t, 0)
	must(t, b.s.Close())
	copied := copiedFolder(t, b.path)

	o := openOffice(t, b.path)
	o.Clock.Add(time.Minute)
	b = openToolbox(t, o)
	must(t, b.Clients.Remove(ctx, b.admin, cloud.NewOperation(), one.Client))
	three := b.register(t, "Three")
	short := b.register(t, "Short")
	must(t, b.Clients.Remove(ctx, b.admin, cloud.NewOperation(), short.Client))
	more := b.receipts(t, last[len(last)-1].Number)

	o = openOffice(t, copied)
	o.again(t, more)
	// Only that did it: the copy is of the same epoch yet.
	_, err := o.AuthenticateMCP(ctx, ones.Access, one.Resource)
	o.Refused(err, people.NoToken)
	o.WhoOf(twos)
	_, err = o.s.w.Exec("UPDATE installation SET epoch = 'epoch_restored', epoch_at = ?", o.Clock.Now().UnixMilli())
	must(t, err)
	for name, err := range map[string]error{
		"access":  second(o.AuthenticateMCP(ctx, twos.Access, two.Resource)),
		"renewal": second(o.RenewMCP(ctx, twos.Renewal, two.Client, two.Resource)),
		"code":    second(o.Redeem(ctx, waiting.Secret, two, peopletest.Verifier)),
	} {
		if err == nil {
			t.Error("from before the restore:", name)
		}
	}
	// The five codes from before still have their time, and do not count any more. The proof of
	// a provider has to be newer than the epoch by a while.
	late := o.Clock.Now().Add(people.Tolerance + time.Second).UnixMilli()
	_, err = o.s.w.Exec("UPDATE family SET mark_at = max(mark_at, ?1)", late+60_000)
	must(t, err)
	_, err = o.s.w.Exec("UPDATE credential SET expires_at = ?1 WHERE kind = 'mcp_code' AND used = 0", late+60_000)
	must(t, err)
	o.Clock.Add(people.Tolerance + time.Second)
	b = openToolbox(t, o)
	b.agree(t, "ann", two)
	o.Clock.Add(2 * time.Minute)
	if got := b.names(t); !slices.Equal(got, []string{"", "Two"}) {
		t.Errorf("%q", got)
	}
	for _, gone := range []people.Tool{one, three, short} { // The third is there without its address.
		if _, err := b.grants.Agree(ctx, b.InBrowser("ann"), gone, challenge); !errors.Is(err, clients.ErrUnknown) {
			t.Errorf("%s: %v", gone.Client, err)
		}
	}
	b.letIn(t, "ann", two)
	must(t, b.Clients.Remove(ctx, b.admin, cloud.NewOperation(), three.Client))
	b.letIn(t, "ann", b.register(t, "Three"))
}

func second[T any](_ T, err error) error { return err }

// copiedFolder copies a folder that is closed, with its modes.
func copiedFolder(t *testing.T, path string) string {
	t.Helper()
	to := filepath.Join(t.TempDir(), "copy")
	must(t, os.CopyFS(to, os.DirFS(path)))
	must(t, filepath.WalkDir(path, func(at string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		inside, err := filepath.Rel(path, at)
		return errors.Join(err, os.Chmod(filepath.Join(to, inside), info.Mode().Perm()))
	}))
	return to
}

func TestTheQuestionsAboutRegisteredToolsHaveAnIndex(t *testing.T) {
	site := newSignIns(t)
	site.reopen()
	for name, c := range map[string]struct {
		query string
		args  int
	}{"one": {qOneClient, 1}, "all": {qClients, 4}, "by name": {qClientNamed, 1}} {
		must(t, site.s.w.Query("EXPLAIN QUERY PLAN "+c.query, slices.Repeat([]any{nil}, c.args), func(r sqlitefile.Row) error {
			if step := r.Text(3); strings.Contains(step, "SCAN c") || strings.Contains(step, "SCAN mcp") || strings.Contains(step, "AUTOMATIC") {
				t.Errorf("%s: %s", name, step)
			}
			return nil
		}))
	}
}
