package web

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net/http"
	"strings"

	"github.com/arafathusayn/herdsman/internal/cloud/decision"
	"github.com/arafathusayn/herdsman/internal/cloud/directory"
	"github.com/arafathusayn/herdsman/internal/cloud/figures"
	"github.com/arafathusayn/herdsman/internal/cloud/guard"
	"github.com/arafathusayn/herdsman/internal/cloud/people"
	"github.com/arafathusayn/herdsman/internal/cloud/projects"
	"github.com/arafathusayn/herdsman/internal/cloud/usage"
	"github.com/arafathusayn/herdsman/sdk/cloud"
)

// rows is how many things a page lists.
const rows = 50

// view is a page, and what it shows.
type view struct {
	page  string
	about any
}

// notice is a page that says one thing.
type notice struct {
	At, Title string
	Text      []string
	Back      link
}

type link struct{ Href, Text string }

// asked is a page that asks before a change is made, and has the form that makes it.
type asked struct {
	At, Title, Thing string
	ID               string // of a person, because two can have one email
	Text             []string
	Action, Button   string
	Danger           bool
	Operation        string
	Fields           []field
	Back             link
}

type field struct{ Name, Value string }

// page serves what somebody may see. The actions are those that the use cases ask for.
func (o Options) page(path string, make func(*http.Request, people.Subject) (view, error), actions ...string) guard.Route {
	return guard.Route{Method: http.MethodGet, Path: path, Rule: guard.Browser(actions...), Refuse: refuseHere,
		Handler: func(w http.ResponseWriter, r *http.Request, who people.Subject) {
			v, err := make(r, who)
			if err != nil {
				o.tell(w, r.Context(), err)
				return
			}
			show(w, http.StatusOK, v.page, v.about)
		}}
}

// change is one order that a form gives. After it there is no other page to go to, only an
// answer: whoever ended their own access hears that it is done, and could open nothing more.
// When a browser sends the form again, it is the same order, which does nothing twice.
type change struct {
	path   string
	action string
	reads  []string // What it asks for besides.
	fields []string
	do     func(ctx context.Context, who people.Subject, operation string, f map[string]string) error
	done   string
	// noReceipt is true for a change that an older copy of the database may undo.
	noReceipt bool
	at        string
	back      func(f map[string]string) link
}

func (o Options) change(c change) guard.Route {
	return guard.Route{Method: http.MethodPost, Path: c.path, Rule: guard.Browser(append([]string{c.action}, c.reads...)...), Refuse: refuseHere, MaxBody: 64 << 10,
		Handler: func(w http.ResponseWriter, r *http.Request, who people.Subject) {
			f, err := formOf(r, append([]string{"operation"}, c.fields...))
			var operation string
			if err == nil {
				operation, err = operationOf(who, f["operation"])
			}
			if err == nil {
				err = c.do(r.Context(), who, operation, f)
			}
			if err != nil {
				o.tell(w, r.Context(), err)
				return
			}
			text := []string{"The Cloud recorded " + c.done}
			if !c.noReceipt {
				text = append(text, notSafeYet)
			}
			show(w, http.StatusOK, "notice", notice{c.at, "Done", text, c.back(f)})
		}}
}

// notSafeYet is on each answer to a change, because nothing outside the server has the changes
// yet. The commands say the same.
const notSafeYet = "The Cloud does not say yet that this is also kept outside its server, so an older copy of its database would not have it."

// formOf reads the body, never the address. A field that is missing or there twice has no
// meaning.
func formOf(r *http.Request, names []string) (map[string]string, error) {
	if err := r.ParseForm(); err != nil {
		return nil, decision.FieldError{Field: "form"}
	}
	out := map[string]string{}
	for _, name := range names {
		if len(r.PostForm[name]) != 1 {
			return nil, decision.FieldError{Field: name}
		}
		out[name] = r.PostForm.Get(name)
	}
	return out, nil
}

// asking gives one word of the address, or "" when it is not there exactly once.
func asking(r *http.Request, name string) string {
	if all := r.URL.Query()[name]; len(all) == 1 {
		return all[0]
	}
	return ""
}

// tell says no in words for the person. What they may not see and what is not there is the
// same. An error that is not listed goes to Trouble, because its text could hold anything.
func (o Options) tell(w http.ResponseWriter, ctx context.Context, err error) {
	say := func(status int, title string, text ...string) {
		show(w, status, "notice", notice{Title: title, Text: text, Back: link{home, "Go to the start page"}})
	}
	const undone = "Nothing was changed."
	var wrong decision.FieldError
	switch {
	case errors.Is(err, people.ErrNotSignedIn):
		show(w, http.StatusUnauthorized, "sign-in", nil)
	case errors.Is(err, decision.ErrDenied), errors.Is(err, people.ErrNoPerson):
		say(http.StatusNotFound, "Not here, or not for you", "It is not here, or you may not see it or do this. "+undone, "If you need it, ask an admin of your organisation.")
	case errors.As(err, &wrong):
		say(http.StatusBadRequest, "That is not right", wrongWords(wrong.Field), undone)
	case errors.Is(err, errEarlier):
		say(http.StatusConflict, "This page is from an earlier sign-in", "Open it again and send the form from there. "+undone)
	case errors.Is(err, errSeveral):
		say(http.StatusConflict, "Several people have this email", "Use the id of the one whom you mean. "+undone)
	case errors.Is(err, errNobody):
		say(http.StatusNotFound, "Nobody found", "Nobody whom you may see has this email. "+undone, "The Cloud knows a person from a sign-in or a usage report. If they had one, an admin of the Cloud can give you their id.")
	case errors.Is(err, people.ErrNotRemoved):
		say(http.StatusConflict, "Not possible now", "This person has not been removed. "+undone)
	case errors.Is(err, people.ErrOtherOrder):
		say(http.StatusConflict, "This form was used already", "Open the page again and send it from there. "+undone)
	case errors.Is(err, projects.ErrExists):
		say(http.StatusConflict, "It is there already", "The name is taken, or this is in the project already. You may not be able to see a project that has the name. "+undone)
	case errors.Is(err, projects.ErrStillAdmin):
		say(http.StatusConflict, "Still an admin", "This person is an admin of the project. An admin of the Cloud has to dismiss them first. "+undone)
	case errors.Is(err, directory.ErrLastAdmin):
		say(http.StatusConflict, "The last admin has to stay", "Without this person the Cloud would have no admin. Make somebody else an admin first. "+undone)
	case errors.Is(err, decision.ErrListChanged):
		say(http.StatusConflict, "The list has changed", "Something in it, or what you may see, is not as before. Start again from its first page.")
	case errors.Is(err, o.Full), errors.Is(err, usage.ErrNoRoom):
		say(http.StatusServiceUnavailable, "There is no room", "The store of this Cloud is full. "+undone+" Ask whoever runs it.")
	case errors.Is(err, figures.ErrBusy):
		say(http.StatusServiceUnavailable, "Try again in a moment", "Another list of usage is being read.")
	default:
		if ctx.Err() == nil { // Whoever left hears nothing, and the log need not know.
			o.Trouble(err)
		}
		refuseHere(w, http.StatusServiceUnavailable)
	}
}

func wrongWords(name string) string {
	switch name {
	case "name":
		return "The Cloud does not take this name. It has at most 200 bytes, no space at its ends and nothing that cannot be printed."
	case "address":
		return "This is not an address that Git has for another computer. Give it as https://host/path, ssh://git@host/path or git@host:path."
	case "period":
		return "The first day cannot be after the last one, and at most 366 days fit. If there is too much for one page, ask for a shorter time."
	case "person_id", "email":
		return "This is neither an email address nor the id of a person."
	}
	return "Something in the address or the form is missing or has the wrong form. Go back and try again."
}

// refuseHere writes the refusals of the guard on a page for somebody who is signed in.
func refuseHere(w http.ResponseWriter, status int) {
	switch status {
	case http.StatusUnauthorized:
		show(w, status, "sign-in", nil)
	case http.StatusForbidden:
		show(w, status, "notice", notice{Title: "That did not come from here", Text: []string{"Another site asked for a change, so nothing was changed. If it was you, open the page here and do it again."}, Back: link{home, "Go to the start page"}})
	default:
		show(w, status, "notice", notice{Title: "That is not possible now", Text: []string{"The Cloud cannot answer at the moment, or your rights have just changed. Try again in a minute. If you sent a form, look first whether it was done."}, Back: link{home, "Go to the start page"}})
	}
}

var errEarlier = errors.New("the form is from an earlier sign-in")

// newOrder is what each form has in its field "operation": a mark of the sign-in that its page
// was made in, and the operation. Sending the form twice is one order.
func newOrder(who people.Subject) string { return markOf(who) + "." + cloud.NewOperation() }

// operationOf takes the operation out of an order of this sign-in. The Cloud knows an operation
// only together with the sign-in, so after another one it would do an old form anew, and undo
// what was changed in between. The page can also be one of somebody else at the same computer.
func operationOf(who people.Subject, order string) (string, error) {
	mark, operation, found := strings.Cut(order, ".")
	switch {
	case !found:
		return "", decision.FieldError{Field: "operation"}
	case mark != markOf(who):
		return "", errEarlier
	}
	return operation, nil
}

// markOf is different for each sign-in and opens nothing. It is a hash, so that a page has no
// id that only the server and its store know.
func markOf(who people.Subject) string {
	sum := sha256.Sum256([]byte("a form of the sign-in " + who.Computer()))
	return hex.EncodeToString(sum[:16])
}

// shown is how somebody is called: by the email, or by the id where that is not known.
func shown(name, id string) string {
	if name == "" {
		return id
	}
	return name
}
