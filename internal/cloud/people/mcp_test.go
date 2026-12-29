package people_test

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/arafathusayn/herdsman/internal/cloud/people"
	"github.com/arafathusayn/herdsman/internal/cloud/people/peopletest"
)

func redeem(w *peopletest.World, code string) (people.Tokens, error) {
	return w.Redeem(ctx, code, peopletest.Tool, peopletest.Verifier)
}

func TestACodeGivesAToolASignInOfItsOwn(t *testing.T) {
	w, store := world(t)
	who := w.InBrowser("ann")
	issued := w.Clock.Now().Truncate(time.Second)
	w.Clock.Add(time.Hour)
	now := w.Clock.Now().Truncate(time.Millisecond)
	var said people.Grant
	code, err := w.Grant(ctx, who, peopletest.Tool, peopletest.ChallengeOf(peopletest.Verifier), func(_ context.Context, g people.Grant) error { said = g; return nil })
	w.OK(err)
	if !code.Ends.Equal(now.Add(time.Minute)) || !strings.HasPrefix(code.Secret, "hcloud_mcp_code_") || said.ID == "" || said.Person != who.Person() || said.Client != "tool-1" {
		t.Errorf("until %v, %+v", code.Ends, said)
	}
	w.Clock.Add(time.Minute - time.Millisecond)
	got, err := redeem(w, code.Secret)
	w.OK(err)
	if !got.Mark.Equal(issued.Add(24*time.Hour)) || !got.AccessExpires.Equal(got.Given.Add(5*time.Minute)) ||
		!strings.HasPrefix(got.Access, "hcloud_mcp_access_") || !strings.HasPrefix(got.Renewal, "hcloud_mcp_renewal_") {
		t.Errorf("the mark %v, want a day after %v; it expires %v after %v", got.Mark, issued, got.AccessExpires, got.Given)
	}
	tool := w.WhoOf(got)
	if tool.Person() != who.Person() || tool.OnlyAddsUsage() || len(tool.Computer()) < 22 || tool.Computer() == who.Computer() {
		t.Errorf("%q on %q", tool.Person(), tool.Computer())
	}
	w.OK(w.Fixture.Store.Read(ctx, func(_ context.Context, v people.View) error {
		s, err := w.Session(v, tool)
		if s.Kind != people.MCPAccess || !s.Ends.Equal(got.Mark) {
			t.Errorf("%+v", s)
		}
		f, ok, err2 := v.Family(said.ID)
		if !ok || f.Client != "tool-1" {
			t.Errorf("the grant names no sign-in: %+v", f)
		}
		return errors.Join(err, err2)
	}))
	// Of a code that nobody uses, nothing stays.
	w.Agree(who)
	if families, _, _ := store.Size(); families != 3 {
		t.Error("families:", families)
	}
	w.Clock.Add(time.Minute)
	w.InBrowser("bob")
	if families, _, _ := store.Size(); families != 3 {
		t.Error("the sign-in of an unused code stays; families:", families)
	}
}

// Whatever a request has wrong, the code stays good for the tool that it was made for.
func TestOnlyTheToolThatAskedCanUseACode(t *testing.T) {
	for name, change := range map[string]func(tool *people.Tool, verifier *string){
		"another client":       func(tool *people.Tool, _ *string) { tool.Client = "tool-2" },
		"no client":            func(tool *people.Tool, _ *string) { tool.Client = "" },
		"another redirect":     func(tool *people.Tool, _ *string) { tool.Redirect += "/" },
		"another resource":     func(tool *people.Tool, _ *string) { tool.Resource = "https://cloud.example.org/" },
		"no resource":          func(tool *people.Tool, _ *string) { tool.Resource = "" },
		"another verifier":     func(_ *people.Tool, v *string) { *v = strings.Repeat("x", 43) },
		"no verifier":          func(_ *people.Tool, v *string) { *v = "" },
		"the challenge itself": func(_ *people.Tool, v *string) { *v = peopletest.ChallengeOf(*v) },
		"a letter that goes over": func(tool *people.Tool, _ *string) {
			tool.Client, tool.Redirect = tool.Client+tool.Redirect[:1], tool.Redirect[1:]
		},
	} {
		t.Run(name, func(t *testing.T) {
			w, _ := world(t)
			code := w.Agree(w.InBrowser("ann"))
			tool, verifier := peopletest.Tool, peopletest.Verifier
			change(&tool, &verifier)
			got, err := w.Redeem(ctx, code.Secret, tool, verifier)
			w.Refused(err, people.OtherTool)
			if got != (people.Tokens{}) {
				t.Error("tokens came with an error")
			}
			_, err = redeem(w, code.Secret)
			w.OK(err)
		})
	}
}

// OAuth 2.1 leaves the address out of this request. The code stays bound to all the rest.
func TestACodeWithoutItsAddress(t *testing.T) {
	w, _ := world(t)
	code := w.Agree(w.InBrowser("ann"))
	for name, change := range map[string]func(tool *people.Tool, verifier *string){
		"another client":   func(tool *people.Tool, _ *string) { tool.Client = "tool-2" },
		"another resource": func(tool *people.Tool, _ *string) { tool.Resource += "/" },
		"another verifier": func(_ *people.Tool, v *string) { *v = strings.Repeat("x", 43) },
	} {
		tool, verifier := peopletest.Tool, peopletest.Verifier
		tool.Redirect = ""
		change(&tool, &verifier)
		if _, err := w.Redeem(ctx, code.Secret, tool, verifier); people.ReasonOf(err) != people.OtherTool {
			t.Errorf("%s: %v", name, err)
		}
	}
	tool := peopletest.Tool
	tool.Redirect = ""
	got, err := w.Redeem(ctx, code.Secret, tool, peopletest.Verifier)
	w.OK(err)
	_, err = w.RenewMCP(ctx, got.Renewal, tool.Client, tool.Resource)
	w.OK(err)
	w.Refused(second(w.Redeem(ctx, code.Secret, tool, peopletest.Verifier)), people.Reused)
}

func TestAVerifierHasTheFormOfPKCE(t *testing.T) {
	for verifier, good := range map[string]bool{
		strings.Repeat("a", 43): true, strings.Repeat("Z", 128): true, strings.Repeat("0-._~", 9): true,
		strings.Repeat("a", 42): false, strings.Repeat("a", 129): false, strings.Repeat("a", 43) + "+": false, strings.Repeat("a", 43) + "é": false, strings.Repeat("a", 43) + " ": false,
	} {
		w, _ := world(t) // A code that is refused goes on waiting, and only a few may.
		code, err := w.Grant(ctx, w.InBrowser("ann"), peopletest.Tool, peopletest.ChallengeOf(verifier), w.Agreed)
		w.OK(err)
		_, err = w.Redeem(ctx, code.Secret, peopletest.Tool, verifier)
		if good {
			w.OK(err)
		} else {
			w.Refused(err, people.OtherTool)
		}
	}
}

func TestACodeCountsForAMinute(t *testing.T) {
	w, _ := world(t)
	code := w.Agree(w.InBrowser("ann"))
	w.Clock.Add(time.Minute)
	_, err := redeem(w, code.Secret)
	if people.ReasonOf(err) == "" {
		t.Error("it counts after a minute", err)
	}
}

// A thief and the tool both have the code, and nobody can tell which is which.
func TestACodeThatComesTwiceEndsTheSignIn(t *testing.T) {
	for name, again := range map[string]func(*peopletest.World, string) error{
		"at once": func(w *peopletest.World, code string) error { return second(redeem(w, code)) },
		"after the code's minute": func(w *peopletest.World, code string) error {
			w.Clock.Add(3 * time.Hour)
			return second(redeem(w, code))
		},
		"from somebody who has nothing else": func(w *peopletest.World, code string) error {
			return second(w.Redeem(ctx, code, people.Tool{}, ""))
		},
	} {
		t.Run(name, func(t *testing.T) {
			w, _ := world(t)
			who := w.InBrowser("ann")
			code, elsewhere := w.Agree(who), w.LetIn("ann")
			got, err := redeem(w, code.Secret)
			w.OK(err)
			stream, done, err := w.Follow(ctx, w.WhoOf(got))
			w.OK(err)
			defer done()
			w.Refused(again(w, code.Secret), people.Reused)
			if stream.Err() == nil {
				t.Error("the open answer goes on")
			}
			_, err = w.AuthenticateMCP(ctx, got.Access, peopletest.Tool.Resource)
			w.Refused(err, people.NoToken)
			_, err = w.RenewMCP(ctx, got.Renewal, "tool-1", peopletest.Tool.Resource)
			w.Refused(err, people.NoToken)
			w.OK(w.Confirm(who)) // The browser and the other tool go on.
			_, err = w.RenewMCP(ctx, elsewhere.Renewal, "tool-1", peopletest.Tool.Resource)
			w.OK(err)
		})
	}
}

func second(_ people.Tokens, err error) error { return err }

func TestAToolRenews(t *testing.T) {
	w, _ := world(t)
	one := w.LetIn("ann")
	w.Clock.Add(5 * time.Minute)
	_, err := w.AuthenticateMCP(ctx, one.Access, peopletest.Tool.Resource)
	w.Refused(err, people.Expired)
	two, err := w.RenewMCP(ctx, one.Renewal, "tool-1", peopletest.Tool.Resource)
	w.OK(err)
	if two.Access == one.Access || two.Renewal == one.Renewal || !two.Mark.Equal(one.Mark) {
		t.Error("the pair is not new, or the mark moved")
	}
	// Another client or resource, or a guess, gives nothing and ends nothing.
	for _, x := range []struct{ client, resource string }{
		{"tool-2", peopletest.Tool.Resource}, {"", peopletest.Tool.Resource},
		{"tool-1", "https://cloud.example.org/"}, {"tool-1", ""}, {"tool-1", peopletest.Tool.Resource + "/"},
	} {
		got, err := w.RenewMCP(ctx, two.Renewal, x.client, x.resource)
		if w.Refused(err, people.OtherTool); got != (people.Tokens{}) {
			t.Error("tokens came with an error")
		}
	}
	for _, resource := range []string{"", "https://cloud.example.org/", peopletest.Tool.Resource + "/"} {
		w.Refused(noOne(w.AuthenticateMCP(ctx, two.Access, resource)), people.OtherTool)
	}
	for _, guess := range []string{"", "x", two.Renewal + "x", "hcloud_mcp_renewal_" + strings.Repeat("A", 43)} {
		_, err = w.RenewMCP(ctx, guess, "tool-1", peopletest.Tool.Resource)
		w.Refused(err, people.NoToken)
		_, err = redeem(w, guess)
		w.Refused(err, people.NoToken)
	}
	w.WhoOf(two)
	// The first one again ends it for both, whichever client says so.
	_, err = w.RenewMCP(ctx, one.Renewal, "tool-2", peopletest.Tool.Resource)
	w.Refused(err, people.Reused)
	_, err = w.AuthenticateMCP(ctx, two.Access, peopletest.Tool.Resource)
	w.Refused(err, people.NoToken)
}

func TestATokenOfAToolIsNothingElse(t *testing.T) {
	w, _ := world(t)
	who := w.InBrowser("ann")
	v := w.Visit("ann")
	browser, err := w.FinishBrowser(ctx, v.Secret, v.Back)
	w.OK(err)
	terminal, tool, code := w.SignIn("ann"), w.LetIn("ann"), w.Agree(who)
	secrets := map[string]string{"access": terminal.Access, "renewal": terminal.Renewal, "browser": browser.Secret, "code": code.Secret, "tool access": tool.Access, "tool renewal": tool.Renewal}
	proof := w.Google.Token(w.Proof("ann", ""))
	for door, x := range map[string]struct {
		key string
		try func(string) error
	}{
		"a terminal's call": {"access", func(s string) error { return noOne(w.Authenticate(ctx, s)) }},
		"a page":            {"browser", func(s string) error { return noOne(w.AuthenticateBrowser(ctx, s)) }},
		"a tool's call":     {"tool access", func(s string) error { return noOne(w.AuthenticateMCP(ctx, s, peopletest.Tool.Resource)) }},
		"a renewal":         {"renewal", func(s string) error { return second(w.Renew(ctx, s)) }},
		"an extension":      {"renewal", func(s string) error { return second(w.Extend(ctx, s, proof)) }},
		"a tool's renewal":  {"tool renewal", func(s string) error { return second(w.RenewMCP(ctx, s, "tool-1", peopletest.Tool.Resource)) }},
		"a code":            {"code", func(s string) error { return second(redeem(w, s)) }},
	} {
		for name, secret := range secrets {
			if name != x.key {
				if err := x.try(secret); people.ReasonOf(err) != people.WrongKind {
					t.Errorf("%s with a token for %s: %v (%s)", door, name, err, people.ReasonOf(err))
				}
			}
		}
	}
	// None of it ended anything.
	w.Who(terminal)
	w.WhoOf(tool)
	_, err = redeem(w, code.Secret)
	w.OK(err)
}

func noOne(who people.Subject, err error) error {
	if err != nil && who != (people.Subject{}) {
		return errors.New("a subject came with an error")
	}
	return err
}

func TestOnlyAPersonInABrowserLetsAToolIn(t *testing.T) {
	w, store := world(t)
	w.Agree(w.InBrowser("ann"))
	usage, err := w.AuthenticateUsage(ctx, w.Google.Token(w.Proof("ann", "")))
	w.OK(err)
	tool, gone, late := w.WhoOf(w.LetIn("ann")), w.InBrowser("bob"), w.InBrowser("cat")
	w.OK(w.EndAccess(ctx, gone.Person()))
	terminal := w.Who(w.SignIn("ann"))
	before, _, _ := store.Size()
	for name, x := range map[string]struct {
		who  people.Subject
		want people.Reason
	}{
		"nobody": {people.Subject{}, people.WrongKind}, "a terminal": {terminal, people.WrongKind},
		"a tool": {tool, people.WrongKind}, "a token for usage": {usage, people.WrongKind}, "a session that was ended": {gone, people.AccessEnded},
	} {
		_, err := w.Grant(ctx, x.who, peopletest.Tool, peopletest.ChallengeOf(peopletest.Verifier), func(context.Context, people.Grant) error {
			t.Errorf("%s: the rights are asked", name)
			return nil
		})
		if people.ReasonOf(err) != x.want {
			t.Errorf("%s: %v (%s)", name, err, people.ReasonOf(err))
		}
	}
	if after, _, _ := store.Size(); after != before {
		t.Error("something was stored")
	}
	w.Clock.Add(8 * time.Hour)
	_, err = w.Grant(ctx, late, peopletest.Tool, peopletest.ChallengeOf(peopletest.Verifier), w.Agreed)
	if people.ReasonOf(err) == "" {
		t.Error("a session that is over", err)
	}
}

func TestAGrantNeedsAYesAndAWholeRequest(t *testing.T) {
	w, store := world(t)
	who := w.InBrowser("ann")
	before, _, _ := store.Size()
	no := errors.New("no")
	_, err := w.Grant(ctx, who, peopletest.Tool, peopletest.ChallengeOf(peopletest.Verifier), func(context.Context, people.Grant) error { return no })
	if !errors.Is(err, no) {
		t.Error("the rights say no", err)
	}
	if _, err = w.Grant(ctx, who, peopletest.Tool, peopletest.ChallengeOf(peopletest.Verifier), nil); err == nil {
		t.Error("nobody was asked about the rights")
	}
	good := peopletest.ChallengeOf(peopletest.Verifier)
	for name, x := range map[string]struct {
		tool      people.Tool
		challenge string
	}{
		"no client":         {people.Tool{Redirect: "r", Resource: "s"}, good},
		"no redirect":       {people.Tool{Client: "c", Resource: "s"}, good},
		"no resource":       {people.Tool{Client: "c", Redirect: "r"}, good},
		"no challenge":      {peopletest.Tool, ""},
		"a short challenge": {peopletest.Tool, good[:42]},
		"a long one":        {peopletest.Tool, good + "A"},
		"one with padding":  {peopletest.Tool, good + "="},
		"a line end in it":  {peopletest.Tool, "\n" + strings.Repeat("A", 42)},
		"a line end":        {peopletest.Tool, good + "\n"},
	} {
		if _, err := w.Grant(ctx, who, x.tool, x.challenge, w.Agreed); err == nil || people.ReasonOf(err) != "" {
			t.Errorf("%s: %v", name, err)
		}
	}
	if after, _, _ := store.Size(); after != before {
		t.Error("something was stored")
	}
}

// A day counts from the word of the provider, however late the person says yes.
func TestAToolNeverPassesTheMark(t *testing.T) {
	w, _ := world(t)
	v := w.Visit("ann")
	v.Proof.Issued = v.Proof.Issued.Add(-24*time.Hour + 30*time.Second)
	session, err := w.FinishBrowser(ctx, v.Secret, v.Back)
	w.OK(err)
	who, err := w.AuthenticateBrowser(ctx, session.Secret)
	w.OK(err)
	mark := v.Proof.Issued.Add(24 * time.Hour)
	code := w.Agree(who)
	got, err := redeem(w, code.Secret)
	w.OK(err)
	if !code.Ends.Equal(mark) || !got.Mark.Equal(mark) || !got.AccessExpires.Equal(mark) {
		t.Errorf("%v, %v and %v, want %v", code.Ends, got.Mark, got.AccessExpires, mark)
	}
	w.Clock.Add(mark.Sub(w.Clock.Now()))
	_, err = w.AuthenticateMCP(ctx, got.Access, peopletest.Tool.Resource)
	w.Refused(err, people.PastMark)
	_, err = w.RenewMCP(ctx, got.Renewal, "tool-1", peopletest.Tool.Resource)
	w.Refused(err, people.PastMark)

	// A provider whose clock is ahead gives no more time.
	v = w.Visit("bob")
	v.Proof.Issued = w.Clock.Now().Add(30 * time.Second)
	session, err = w.FinishBrowser(ctx, v.Secret, v.Back)
	w.OK(err)
	signedIn := w.Clock.Now().Truncate(time.Millisecond)
	w.Clock.Add(time.Hour)
	who, err = w.AuthenticateBrowser(ctx, session.Secret)
	w.OK(err)
	got, err = redeem(w, w.Agree(who).Secret)
	w.OK(err)
	if want := signedIn.Add(24 * time.Hour); !got.Mark.Equal(want) {
		t.Errorf("the mark %v, want %v", got.Mark, want)
	}
}

func TestWhatEndsATool(t *testing.T) {
	for name, x := range map[string]struct {
		end       func(*peopletest.World, people.Subject) error
		cut, goes bool // The open answer ends at once; the tool goes on.
		want      people.Reason
	}{
		"end of the access": {func(w *peopletest.World, who people.Subject) error { return w.EndAccess(ctx, who.Person()) }, true, false, people.NoToken},
		"removal":           {func(w *peopletest.World, who people.Subject) error { return w.Remove(ctx, who.Person()) }, true, false, people.NoToken},
		"restore":           {func(w *peopletest.World, _ people.Subject) error { w.Fixture.Restore(w.Clock.Now()); return nil }, false, false, people.OlderEpoch},
		"somebody else's end": {func(w *peopletest.World, _ people.Subject) error {
			return w.EndAccess(ctx, w.InBrowser("bob").Person())
		}, false, true, ""},
	} {
		t.Run(name, func(t *testing.T) {
			w, _ := world(t)
			who := w.InBrowser("ann")
			waiting := w.Agree(who)
			got := w.LetIn("ann")
			stream, done, err := w.Follow(ctx, w.WhoOf(got))
			w.OK(err)
			defer done()
			w.OK(x.end(w, who))
			if (stream.Err() != nil) != x.cut {
				t.Error("the open answer", stream.Err())
			}
			_, err = redeem(w, waiting.Secret)
			w.Refused(err, x.want)
			_, err = w.AuthenticateMCP(ctx, got.Access, peopletest.Tool.Resource)
			w.Refused(err, x.want)
			_, err = w.RenewMCP(ctx, got.Renewal, "tool-1", peopletest.Tool.Resource)
			w.Refused(err, x.want)
		})
	}
	t.Run("the sign-out in the browser does not", func(t *testing.T) {
		w, _ := world(t)
		v := w.Visit("ann")
		session, err := w.FinishBrowser(ctx, v.Secret, v.Back)
		w.OK(err)
		who, err := w.AuthenticateBrowser(ctx, session.Secret)
		w.OK(err)
		got, err := redeem(w, w.Agree(who).Secret)
		w.OK(err)
		w.OK(w.SignOut(ctx, session.Secret))
		w.WhoOf(got)
		// The tool's own sign-out does.
		w.OK(w.SignOut(ctx, got.Renewal))
		_, err = w.AuthenticateMCP(ctx, got.Access, peopletest.Tool.Resource)
		w.Refused(err, people.NoToken)
	})
}

func TestACodeIsNotPrinted(t *testing.T) {
	w, _ := world(t)
	code := w.Agree(w.InBrowser("ann"))
	var log strings.Builder
	slog.New(slog.NewJSONHandler(&log, nil)).Info("x", "code", code)
	if text := fmt.Sprintf("%v %+v %#v %s %s", code, code, code, code, log.String()); strings.Contains(text, code.Secret) {
		t.Error("a secret is in", text)
	}
}

func TestAFewCodesWaitForAPerson(t *testing.T) {
	w, _ := world(t)
	ann, bob := w.InBrowser("ann"), w.InBrowser("bob")
	codes := []people.Code{}
	for range 5 {
		codes = append(codes, w.Agree(ann))
	}
	full := func() error {
		_, err := w.Grant(ctx, ann, peopletest.Tool, peopletest.ChallengeOf(peopletest.Verifier), func(context.Context, people.Grant) error {
			t.Error("the rights are asked")
			return nil
		})
		return err
	}
	if err := full(); !errors.Is(err, people.ErrTooManyCodes) || people.ReasonOf(err) != "" {
		t.Error("a sixth code:", err)
	}
	w.Agree(bob)
	_, err := redeem(w, codes[0].Secret)
	w.OK(err)
	w.Agree(ann) // The one that was used does not wait.
	if err := full(); !errors.Is(err, people.ErrTooManyCodes) {
		t.Error(err)
	}
	w.Clock.Add(time.Minute)
	w.Agree(ann)
}

func TestTheEndOfOneGrant(t *testing.T) {
	w, _ := world(t)
	who := w.InBrowser("ann")
	one, two, bob, terminal := w.LetIn("ann"), w.LetIn("ann"), w.LetIn("bob"), w.SignIn("ann")
	follow := func(tokens people.Tokens) context.Context {
		stream, done, err := w.Follow(ctx, w.WhoOf(tokens))
		w.OK(err)
		t.Cleanup(done)
		return stream
	}
	first, second := follow(one), follow(two)
	id := w.GrantID(one)
	no := errors.New("no")
	if err := w.EndGrant(ctx, id, func(context.Context, people.Grant) error { return no }); !errors.Is(err, no) || first.Err() != nil {
		t.Error("the rights say no", err)
	}
	if w.EndGrant(ctx, id, nil) == nil {
		t.Error("nobody was asked about the rights")
	}
	w.WhoOf(one)
	var said people.Grant
	yes := func(_ context.Context, g people.Grant) error { said = g; return nil }
	// What is no grant has no person, so the rights can only say no. A yes ends nothing.
	browser := ""
	w.OK(w.Fixture.Store.Read(ctx, func(_ context.Context, v people.View) error {
		if _, ok, err := w.GrantOf(v, w.GrantID(terminal)); ok || err != nil {
			t.Error("the sign-in of a terminal is a grant", err)
		}
		browser = w.GrantID(terminal)
		return nil
	}))
	for _, other := range []string{"family_x", "", browser} {
		if err := w.EndGrant(ctx, other, yes); err == nil || said != (people.Grant{ID: other}) {
			t.Errorf("%q: %+v, %v", other, said, err)
		}
	}
	w.Clock.Correct(-48 * time.Hour) // Nobody knows the time, and it ends all the same.
	w.OK(w.EndGrant(ctx, id, yes))
	w.Clock.Correct(48 * time.Hour)
	if said != (people.Grant{ID: id, Person: who.Person(), Client: "tool-1"}) || first.Err() == nil || second.Err() != nil {
		t.Errorf("%+v; the open answers: %v, %v", said, first.Err(), second.Err())
	}
	_, err := w.AuthenticateMCP(ctx, one.Access, peopletest.Tool.Resource)
	w.Refused(err, people.NoToken)
	_, err = w.RenewMCP(ctx, one.Renewal, "tool-1", peopletest.Tool.Resource)
	w.Refused(err, people.NoToken)
	w.WhoOf(two)
	w.WhoOf(bob)
	w.Who(terminal)
	w.OK(w.Confirm(who))
	// A code that waits is a grant too.
	code := w.Agree(who)
	w.OK(w.EndGrant(ctx, w.GrantID(people.Tokens{Access: code.Secret}), w.Agreed))
	_, err = redeem(w, code.Secret)
	w.Refused(err, people.NoToken)
}

// The store tells of the sign-ins that went with a client.
func TestASignInThatIsGoneTakesItsAnswersWithIt(t *testing.T) {
	w, _ := world(t)
	one, two := w.LetIn("ann"), w.LetIn("ann")
	usage, err := w.AuthenticateUsage(ctx, w.Google.Token(w.Proof("ann", "")))
	w.OK(err)
	answer := func(who people.Subject) *people.Answer {
		a, err := w.Service.Follow(ctx, who)
		w.OK(err)
		t.Cleanup(a.Close)
		return a
	}
	gone, stays, report := answer(w.WhoOf(one)), answer(w.WhoOf(two)), answer(usage)
	w.Lose(people.Loss{Families: []string{w.GrantID(one), ""}})
	if people.ReasonOf(gone.May()) != people.AccessEnded || stays.May() != nil || report.May() != nil {
		t.Error(gone.May(), stays.May(), report.May())
	}
}

func TestAGrantAsItStands(t *testing.T) {
	w, _ := world(t)
	who := w.InBrowser("ann")
	got := w.LetIn("ann")
	id := w.GrantID(got)
	of := func() (g people.Grant, ok bool) {
		w.OK(w.Fixture.Store.Read(ctx, func(_ context.Context, v people.View) (err error) { g, ok, err = w.GrantOf(v, id); return err }))
		return g, ok
	}
	if g, ok := of(); !ok || g.ID != id || g.Person != who.Person() || g.Client != "tool-1" || !g.Last.Equal(got.Given.Truncate(time.Millisecond)) && !g.Last.Equal(got.Given) || !g.Ends.Equal(got.Mark) || !g.Code.IsZero() {
		t.Errorf("%+v, %v", g, ok)
	}
	// While its code waits, the longest time is the same.
	code := w.Agree(who)
	taken := id
	id = w.GrantID(people.Tokens{Access: code.Secret})
	if g, ok := of(); !ok || !g.Ends.Equal(got.Mark) || !g.Code.Equal(code.Ends) {
		t.Errorf("with a code that waits: %+v, %v", g, ok)
	}
	w.Clock.Add(time.Minute)
	if g, ok := of(); ok {
		t.Errorf("after the time of the code: %+v", g)
	}
	id = taken
	w.Fixture.Restore(w.Clock.Now())
	if g, ok := of(); ok || g != (people.Grant{}) {
		t.Errorf("it is from before a restore: %+v", g)
	}
}

// While an installation is closed after a restore, tools have no way around that either: only
// the one person who is let in can let a tool in, and only their tools read.
func TestAClosedInstallationLetsOnlyTheirToolsIn(t *testing.T) {
	w, _ := world(t)
	anns, bobs, annsWaits, bobsWaits := w.LetIn("ann"), w.LetIn("bob"), w.Agree(w.InBrowser("ann")), w.Agree(w.InBrowser("bob"))
	ann, bob := w.InBrowser("ann"), w.InBrowser("bob")
	restart := func(person string) {
		t.Helper()
		o := w.Options()
		o.OnlyPerson = person
		s, err := people.New(o)
		w.OK(err)
		w.Service = s
	}
	counts := func(got people.Tokens) (ok bool) {
		w.OK(w.Fixture.Store.Read(ctx, func(_ context.Context, v people.View) (err error) {
			_, ok, err = w.GrantOf(v, w.GrantID(got))
			return err
		}))
		return ok
	}
	restart(ann.Person())
	for what, try := range map[string]func() error{
		"an access token": func() error { _, err := w.AuthenticateMCP(ctx, bobs.Access, peopletest.Tool.Resource); return err },
		"a renewal token": func() error {
			_, err := w.RenewMCP(ctx, bobs.Renewal, peopletest.Tool.Client, peopletest.Tool.Resource)
			return err
		},
		"a code": func() error { _, err := redeem(w, bobsWaits.Secret); return err },
		"a yes": func() error {
			_, err := w.Grant(ctx, bob, peopletest.Tool, peopletest.ChallengeOf(peopletest.Verifier), w.Agreed)
			return err
		},
	} {
		if err := try(); people.ReasonOf(err) != people.Closed || strings.Contains(err.Error(), "closed") {
			t.Errorf("%s of somebody else: %v", what, err)
		}
	}
	if counts(bobs) || !counts(anns) {
		t.Error("the wrong grants count")
	}
	w.WhoOf(anns)
	_, err := w.RenewMCP(ctx, anns.Renewal, peopletest.Tool.Client, peopletest.Tool.Resource)
	w.OK(err)
	_, err = redeem(w, annsWaits.Secret)
	w.OK(err)
	w.WhoOf(w.LetIn("ann"))
	// Nothing of it was used up by a refusal.
	restart("")
	w.WhoOf(bobs)
	_, err = redeem(w, bobsWaits.Secret)
	w.OK(err)
}
