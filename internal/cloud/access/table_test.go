package access

import (
	"errors"
	"fmt"
	"iter"
	"slices"
	"strings"
	"testing"

	"github.com/arafathusayn/herdsman/internal/cloud/ontology"
)

func mustBuiltin(tb testing.TB) *Policy {
	tb.Helper()
	p, err := Builtin()
	if err != nil {
		tb.Fatal(err)
	}
	return p
}

// at is a moment of the tests. last answers whether anybody is the last Platform Admin.
func at(ch Channel, last bool, given []Given) moment {
	return moment{ch, func(string) (bool, error) { return last, nil }, given}
}

// answers has what the tools may have given: nothing; item i to the key that the person
// has now, to an earlier key of theirs, or to another account; and i by one tool after
// another tool gave j.
func answers() [][]Given {
	i, j := map[Item]bool{{ID: "i"}: true}, map[Item]bool{{ID: "j"}: true, {ID: "k"}: false}
	return [][]Given{nil, {{"acc", 7, i}}, {{"acc", 6, i}}, {{"else", 7, i}}, {{"acc", 7, j}, {"acc", 7, i}}, {{"acc", 6, i}, {"acc", 7, j}}}
}

// subjects has every person who can ask in a world of two projects: nobody; and with
// access, removed, or with a sign-in that was ended; Platform Admin or not; in p nothing,
// member, admin since 1 or 2, or admin and member at once; in q nothing, member or admin
// since 2. Everybody has one account at a task tool, with the seventh key.
func subjects() []subject {
	all := []subject{{}, {platformAdmin: true, admin: map[string]int64{"p": 1}, member: map[string]int64{"q": 1}, connections: map[string]int64{"acc": 7}}}
	for i := range 3 * 2 * 5 * 3 {
		state, inP, inQ := i%3, i/6%5, i/30
		s := subject{
			id: "me", removed: state == 1, ended: state == 2, platformAdmin: i/3%2 == 1,
			admin: map[string]int64{}, member: map[string]int64{}, connections: map[string]int64{"acc": 7},
		}
		if inP >= 2 {
			s.admin["p"] = int64(min(inP-1, 2))
		}
		if inP == 1 || inP == 4 {
			s.member["p"] = 1
		}
		if inQ == 1 {
			s.member["q"] = 1
		} else if inQ == 2 {
			s.admin["q"] = 2
		}
		all = append(all, s)
	}
	return all
}

// resources has every thing of a type: of me, of somebody else, of nobody, or not known;
// in no project, either, both or a foreign one, or not known; of time 0 to 3 or not known;
// the item i, another one, one without an id, or not known; and, where the type is about a
// link, with that known or not.
func resources(t Type) iter.Seq[Resource] {
	links := []Attr[ontology.Link]{{}}
	if _, _, _, link, _ := needsOf(t); link {
		links = append(links, Known(ontology.Link{}))
	}
	return func(yield func(Resource) bool) {
		for _, owner := range []Attr[string]{Known("me"), Known("else"), Known(""), {}} {
			for _, projects := range []Attr[[]string]{Known([]string{}), Known([]string{"p"}), Known([]string{"q"}), Known([]string{"q", "p"}), Known([]string{"x"}), {}} {
				for _, time := range []Attr[int64]{Known[int64](0), Known[int64](1), Known[int64](2), Known[int64](3), {}} {
					for _, item := range []Attr[Item]{Known(Item{ID: "i"}), Known(Item{ID: "j"}), Known(Item{}), {}} {
						for _, link := range links {
							if !yield(Resource{Type: t, ID: "it", Owner: owner, Projects: projects, Time: time, Link: link, Item: item}) {
								return
							}
						}
					}
				}
			}
		}
	}
}

// differs looks for a question that the policy and the oracle answer differently: every
// subject, every thing, every channel and an invented one, the last admin or not, and
// every answer of the tool. An action that has nothing to do with the last admin must
// not even ask for that. The answers of the tool are left out where a type has no item. Things of a wrong
// type are asked over one channel.
func differs(p *Policy, a Action) (difference string, questions, allowed int) {
	aboutLast := a == PersonRemove || a == PersonPurge || a == PlatformAdminRevoke
	_, _, _, _, aboutTool := needsOf(typeOf(a))
	lasts, gives := []bool{false}, answers()[:1]
	if aboutLast {
		lasts = []bool{false, true}
	}
	if aboutTool {
		gives = answers()
	}
	for _, s := range subjects() {
		for _, t := range []Type{typeOf(a), "", Audit, Person} {
			channels := append([]Channel{"other"}, allChannels...)
			if t != typeOf(a) {
				channels = []Channel{Command}
			}
			for res := range resources(t) {
				for _, ch := range channels {
					for _, last := range lasts {
						for _, given := range gives {
							asksLast := false
							got := p.decide(s, a, res, moment{
								ch: ch, given: given,
								isLast: func(string) (bool, error) { asksLast = true; return last, nil },
							})
							want := oracle(a, ask(s, a, res, ch, last, given))
							questions++
							if got.Allow {
								allowed++
							}
							if got.Allow != want || got.Rule == "" || asksLast && !aboutLast {
								return fmt.Sprintf("%s by %+v on %+v over %q, last %v, given %v: %+v, want %v", a, s, res, ch, last, given, got, want), questions, allowed
							}
						}
					}
				}
			}
		}
	}
	return "", questions, allowed
}

func TestTheRightsAreWhatTheOwnerDecided(t *testing.T) {
	p := mustBuiltin(t)
	total, yeses := 0, 0
	for _, a := range allActions {
		difference, questions, allowed := differs(p, a)
		if difference != "" {
			t.Error(difference)
		}
		if never := a == AccessKeyRead || a == AuditDelete || a == AgentStart; never != (allowed == 0) {
			t.Errorf("%s was allowed %d times", a, allowed)
		}
		total, yeses = total+questions, yeses+allowed
	}
	t.Logf("%d questions, %d allowed", total, yeses)
}

// rows are all things of a type, those that lack a fact included, and one of each other
// type that lacks nothing.
func rows(on Type) iter.Seq[Resource] {
	return func(yield func(Resource) bool) {
		for res := range resources(on) {
			if !yield(res) {
				return
			}
		}
		for _, other := range append([]Type{""}, allTypes...) {
			res := Resource{
				Type: other, ID: "it", Owner: Known("me"), Projects: Known([]string{"p"}), Time: Known[int64](3),
				Link: Known(ontology.Link{}), Item: Known(Item{ID: "i"}),
			}
			if other != on && !yield(res) {
				return
			}
		}
	}
}

// Lists and totals must have exactly the rows that the evaluator allows one by one, also
// among rows that the store has only in part.
func TestTheTermsOfAListAreTheEvaluator(t *testing.T) {
	p := mustBuiltin(t)
	compared := 0
	for _, a := range allActions {
		for _, s := range subjects() {
			for _, ch := range append([]Channel{"other"}, allChannels...) {
				for _, given := range answers() {
					terms := p.terms(s, a, at(ch, false, given))
					if p.row(a).kind != reads {
						if !terms.nothing() {
							t.Fatalf("%s is no reading and has terms", a)
						}
						continue
					}
					if !terms.OnlyItems && len(terms.Items) > 0 {
						t.Fatalf("%s does not ask for items and has %v", a, terms.Items)
					}
					passes := 0
					for res := range rows(typeOf(a)) {
						got, want := terms.Matches(res), p.decide(s, a, res, at(ch, false, given)).Allow
						if got != want {
							t.Fatalf("%s by %+v on %+v over %s with %v: the list says %v, one by one %v", a, s, res, ch, given, got, want)
						}
						if got {
							passes++
						}
						compared++
					}
					if terms.nothing() && passes > 0 {
						t.Fatalf("%+v lets %d rows through and says that it lets none", terms, passes)
					}
				}
			}
		}
	}
	t.Logf("%d rows compared", compared)
}

// A total has to cover the rows that can be read, or it tells about the others.
func TestATotalCoversWhatCanBeRead(t *testing.T) {
	p := mustBuiltin(t)
	for _, s := range subjects() {
		for _, ch := range allChannels {
			if !p.terms(s, UsageRead, at(ch, false, nil)).equal(p.terms(s, UsageTotal, at(ch, false, nil))) {
				t.Fatalf("%+v over %s", s, ch)
			}
		}
	}
}

// Each forbid that could be added to the table takes something away and gives nothing.
func TestAForbidNeverGives(t *testing.T) {
	p := mustBuiltin(t)
	for _, a := range allActions {
		for _, when := range []string{always, lastPlatformAdmin} {
			with := *p
			with.forbids = append(slices.Clone(p.forbids), forbid{"new", when, []Action{a}})
			for _, s := range subjects() {
				for res := range resources(typeOf(a)) {
					for _, last := range []bool{false, true} {
						if with.decide(s, a, res, at(Command, last, answers()[1])).Allow && !p.decide(s, a, res, at(Command, last, answers()[1])).Allow {
							t.Fatalf("%s with a forbid %s: %+v on %+v", a, when, s, res)
						}
					}
				}
			}
		}
	}
}

// Every change of one word of the table that the loader accepts must change an answer that
// the owner decided. A word whose change nobody notices is not proved.
func TestEveryWordOfTheTableMatters(t *testing.T) {
	refused, caught := 0, 0
	try := func(what, text string, actions ...Action) {
		p, err := load(text)
		if err != nil {
			refused++
			return
		}
		for _, a := range actions {
			// The type of what is always forbidden and the receipt change no answer. They are
			// compared themselves; TestTheKindOfEachAction has what they should be.
			if difference, _, _ := differs(p, a); difference != "" || p.row(a).on != typeOf(a) || p.NeedsReceipt(a) != mustBuiltin(t).NeedsReceipt(a) {
				caught++
				return
			}
		}
		t.Errorf("nobody noticed: %s", what)
	}
	lines := strings.Split(builtin, "\n")
	for i, line := range lines {
		f := strings.Fields(line)
		if len(f) == 0 || strings.HasPrefix(f[0], "#") {
			continue
		}
		with := func(change ...string) string {
			return strings.Join(slices.Concat(lines[:i], change, lines[i+1:]), "\n")
		}
		try("without: "+line, with(), allActions...)
		choices := map[int][]string{}
		var about []Action
		switch f[0] {
		case "type":
			for _, a := range allActions {
				if typeOf(a) == Type(f[1]) {
					about = append(about, a)
				}
			}
			for j := range f[2:] {
				choices[j+2] = []string{""}
			}
			for _, attr := range []string{"owner", "projects", "time", "link", "item"} {
				// Nothing about an agent or a stored key is ever allowed, so more cannot be refused.
				if !slices.Contains(f, attr) && f[1] != string(Agent) && f[1] != string(AccessKey) {
					try(line+" "+attr, with(line+" "+attr), about...)
				}
			}
		case "action":
			about = []Action{Action(f[1])}
			// A new kind changes no answer; TestTheKindOfEachAction has the kinds.
			for _, t := range allTypes {
				choices[3] = append(choices[3], string(t))
			}
			choices[4], choices[6] = []string{yes, no}, []string{yes, no, withOwnAccess}
			choices[5], choices[7] = []string{yes, no, sinceRole, withOwnAccess}, []string{yes, no, withOwnAccess}
			choices[9] = []string{"receipt", "-"}
			for set := range 1 << len(allChannels) {
				var channels []string
				for k, ch := range allChannels {
					if set>>k&1 == 1 {
						channels = append(channels, string(ch))
					}
				}
				if joined := strings.Join(channels, ","); joined == "" {
					choices[8] = append(choices[8], "-")
				} else if !sameParts(f[8], joined) {
					choices[8] = append(choices[8], joined)
				}
			}
		case "forbid":
			about = allActions
			choices[2] = []string{always, lastPlatformAdmin}
			parts := strings.Split(f[3], ",")
			for k := range parts {
				choices[3] = append(choices[3], strings.Join(slices.Delete(slices.Clone(parts), k, k+1), ","))
			}
			for _, a := range allActions {
				if !slices.Contains(parts, string(a)) {
					choices[3] = append(choices[3], f[3]+","+string(a))
				}
			}
		}
		for column, words := range choices {
			for _, word := range words {
				if f[column] == word {
					continue
				}
				changed := slices.Clone(f)
				changed[column] = word
				if f[0] == "forbid" && column == 3 { // only the action that comes or goes
					about = slices.DeleteFunc(slices.Clone(allActions), func(a Action) bool {
						return slices.Contains(strings.Split(f[3], ","), string(a)) == slices.Contains(strings.Split(word, ","), string(a))
					})
				}
				try(line+" -> "+strings.Join(changed, " "), with(strings.Join(changed, " ")), about...)
			}
		}
	}
	t.Logf("%d changes: the loader refused %d, a wrong answer showed %d", refused+caught, refused, caught)
}

func sameParts(a, b string) bool {
	x, y := strings.Split(a, ","), strings.Split(b, ",")
	slices.Sort(x)
	slices.Sort(y)
	return slices.Equal(x, y)
}

// The kinds, written out here: what changes rights and what only reads.
func TestTheKindOfEachAction(t *testing.T) {
	kinds := map[string][]Action{
		changesRights: {
			PersonRemove, PersonRestore, PersonPurge, ProjectCreate, ProjectAdminAppoint, ProjectAdminRemove, MemberAdd,
			MemberRemove, RepositoryAdd, RepositoryRemove, TaskListLink, TaskListUnlink, PlatformAdminGrant, PlatformAdminRevoke,
		},
		reads: {
			PersonRead, ProjectRead, MemberRead, RepositoryRead, UsageRead, UsageTotal, TaskRead, TaskHistory, TaskFeed,
			CommentRead, TaskListRead, ConnectionRead, AccessKeyRead, MCPClientRead, MCPGrantRead, RightsRead, RightsExplain, AuditRead,
		},
	}
	for _, r := range mustBuiltin(t).rows {
		want := writes
		for kind, actions := range kinds {
			if slices.Contains(actions, r.action) {
				want = kind
			}
		}
		if r.kind != want {
			t.Errorf("%s is of kind %s, want %s", r.action, r.kind, want)
		}
		if slices.Contains([]Action{PersonEndAccess, UsageDelete, MCPClientAdd, MCPClientRemove}, r.action) != (r.receipt && r.kind == writes) {
			t.Errorf("%s: a receipt is %v", r.action, r.receipt)
		}
		if r.on != typeOf(r.action) {
			t.Errorf("%s is about a %s", r.action, r.on)
		}
	}
}

func TestTheLoaderRefuses(t *testing.T) {
	if p := mustBuiltin(t); !p.NeedsReceipt(MemberAdd) || !p.NeedsReceipt(UsageDelete) || p.NeedsReceipt(TaskChange) || p.NeedsReceipt("x") {
		t.Error("the receipts")
	}
	// With one space between the words, so that the changes are easy to read.
	lines := strings.Split(builtin, "\n")
	for i := range lines {
		lines[i] = strings.Join(strings.Fields(lines[i]), " ")
	}
	table := strings.Join(lines, "\n")
	for want, change := range map[string][2]string{
		"unknown word":                     {"type audit", "typo audit"},
		"unknown type":                     {"type audit", "type audits"},
		"a type without a name":            {"type audit", "type"},
		"type agent is there twice":        {"type audit", "type audit\ntype agent"},
		"type audit is missing":            {"type audit\n", "\n"},
		"unknown fact":                     {"type project projects", "type project projects color"},
		"fact \"projects\" is there":       {"type project projects", "type project projects projects"},
		"columns, not 10":                  {"no no no no - -", "no no no no no - -"},
		"unknown action \"audit.see\"":     {"action audit.read", "action audit.see"},
		"action audit.read is there twice": {"action audit.delete", "action audit.read"},
		"action audit.read is missing":     {"action audit.read read audit yes no no no command,web -\n", ""},
		"unknown kind":                     {"audit.read read", "audit.read look"},
		"answer for a platform":            {"read audit yes", "read audit maybe"},
		"answer for a project admin":       {"usage yes since-role", "usage yes with-luck"},
		"answer for a project member":      {"project_admin.appoint rights appointment yes no no", "project_admin.appoint rights appointment yes no since-role"},
		"answer for the owner":             {"project_admin.appoint rights appointment yes no no no", "project_admin.appoint rights appointment yes no no since-role"},
		"unknown channel":                  {"audit yes no no no command,web", "audit yes no no no command,fax"},
		"channel \"web\" is there twice":   {"audit yes no no no command,web", "audit yes no no no web,web"},
		"a forbid has 3 columns":           {"forbid never", "forbid never x"},
		"forbid never is there twice":      {"forbid the-last-platform-admin-stays", "forbid never"},
		"unknown condition":                {"never always", "never sometimes"},
		"unknown action \"\"":              {"access_key.read,", "access_key.read,,"},
		"action \"audit.delete\" is there": {"access_key.read,", "access_key.read,audit.delete,"},
		"asks for the owner":               {"type rights owner link", "type rights link"},
		"projects, which a rights":         {"rights.read read rights yes no", "rights.read read rights yes yes"},
		"asks for the projects":            {"type project projects", "type project"},
		"asks for the time":                {"owner projects time", "owner projects"},
		"asks for the item":                {"type task projects item", "type task projects"},
		"unknown receipt":                  {"audit yes no no no command,web -", "audit yes no no no command,web maybe"},
		"leaves a receipt":                 {"project yes no no no command,web receipt", "project yes no no no command,web -"},
		"and reading leaves none":          {"audit yes no no no command,web -", "audit yes no no no command,web receipt"},
		"not the answer of a project":      {"usage yes since-role no", "usage yes since-role yes"},
		"already have as a member":         {"comment.read read comment no with-own-access with-own-access no", "comment.read read comment no with-own-access with-own-access with-own-access"},
		"owner and their access at once":   {"comment.read read comment no with-own-access with-own-access no", "comment.read read comment no no no with-own-access"},
		"only admins change rights":        {"rights rights yes no no no", "rights rights yes no no yes"},
		"cannot ask for the last":          {"person.remove,person.purge", "person.read,person.remove,person.purge"},
		"MCP only reads":                   {"usage yes no no no command,web", "usage yes no no no command,web,mcp"},
		"a usage token sends usage":        {"command,usage-token", "command"},
		"exactly when it is always":        {"never always access_key.read,", "never always "},
		"is always forbidden, and a cell":  {"access_key no", "access_key yes"},
	} {
		if !strings.Contains(table, change[0]) {
			t.Errorf("%s: %q is not in the table", want, change[0])
			continue
		}
		p, err := load(strings.Replace(table, change[0], change[1], 1))
		if p != nil || !errors.Is(err, ErrPolicy) || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v", want, err)
		}
	}
}

// Whatever the text is, the loader answers without a panic, and a table that it accepts
// keeps the promises that hold for every table.
func FuzzLoad(f *testing.F) {
	f.Add(builtin)
	f.Add("")
	f.Add(strings.Replace(builtin, "since-role", "yes", 1))
	f.Add("action a b c d e f g h\nforbid x always ,\ntype")
	f.Fuzz(func(t *testing.T, text string) {
		p, err := load(text)
		if err != nil {
			if p != nil || !errors.Is(err, ErrPolicy) {
				t.Fatalf("%v, %v", p, err)
			}
			return
		}
		keepsItsPromises(t, p)
	})
}

// FuzzLoadChanged lets the fuzzer change a table that works, which it would not find.
func FuzzLoadChanged(f *testing.F) {
	words := strings.Fields(builtin)
	f.Add(uint16(3), uint16(9), uint16(40), uint16(100))
	f.Fuzz(func(t *testing.T, line1, from1, line2, from2 uint16) {
		lines := strings.Split(builtin, "\n")
		for _, c := range [][2]uint16{{line1, from1}, {line2, from2}} {
			i := int(c[0]) % len(lines)
			fields := strings.Fields(lines[i])
			if len(fields) > 0 {
				fields[int(c[0]/256)%len(fields)] = words[int(c[1])%len(words)]
				lines[i] = strings.Join(fields, " ")
			}
		}
		if p, err := load(strings.Join(lines, "\n")); err == nil {
			keepsItsPromises(t, p)
		}
	})
}

func keepsItsPromises(t *testing.T, p *Policy) {
	// Somebody with everything that a member can have, and a Platform Admin with it.
	member := subject{id: "me", member: map[string]int64{"p": 1}, connections: map[string]int64{"acc": 7}}
	admin := member
	admin.platformAdmin = true
	for _, a := range allActions {
		r := p.row(a)
		res := Resource{Type: r.on, Owner: Known("me"), Projects: Known([]string{"p"}), Time: Known[int64](1), Link: Known(ontology.Link{}), Item: Known(Item{ID: "i"})}
		for _, ch := range allChannels {
			allowed := func(s subject, res Resource) bool { return p.decide(s, a, res, at(ch, false, answers()[1])).Allow }
			removed, ended := admin, admin
			removed.removed, ended.ended = true, true
			switch {
			case allowed(subject{}, res), allowed(removed, res), allowed(ended, res):
				t.Fatalf("%s is allowed to nobody, to a removed person or after the end of a sign-in", a)
			case allowed(admin, Resource{}):
				t.Fatalf("%s is allowed on nothing", a)
			case r.kind == changesRights && allowed(member, res):
				t.Fatalf("%s changes rights and is allowed to a member", a)
			case r.kind != reads && ch == MCP && allowed(admin, res):
				t.Fatalf("%s is allowed over MCP", a)
			}
		}
	}
}
