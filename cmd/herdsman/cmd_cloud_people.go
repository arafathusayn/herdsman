package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"slices"
	"strings"
	"text/tabwriter"

	"github.com/arafathusayn/herdsman/sdk/client"
	cloudv1beta1 "github.com/arafathusayn/herdsman/sdk/cloud/v1beta1"
)

const (
	cloudPeopleVersion = "cloud-people/0.1.0"
	// cloudPeopleBeta goes to stderr with every run.
	cloudPeopleBeta = "herdsman: the people of a Herdsman Cloud are a beta (" + cloudPeopleVersion + ") and can change between minor releases\n"
)

const cloudPeopleHelp = `usage: herdsman cloud people [--json]
       herdsman cloud people end-access <email|id> [--operation <id>] [--json]
       herdsman cloud people remove <email|id> [--yes] [--operation <id>] [--json]
       herdsman cloud people take-back <email|id> [--operation <id>] [--json]
       herdsman cloud people purge <email|id> [--yes] [--operation <id>] [--json]
       herdsman cloud people make-admin <email|id> [--operation <id>] [--json]
       herdsman cloud people dismiss-admin <email|id> [--yes] [--operation <id>] [--json]

Lists the people of the Cloud that you are signed in to, and changes what they
may do there (beta). The Cloud decides what you may see and do; the changes are
for its admins.

  (none)         lists the people whom you may see, and who is an admin where
                 the Cloud tells you
  end-access     ends every sign-in that the person has now, on all computers.
                 They are not locked out: they can sign in again at once
  remove         ends every sign-in too, and the person cannot sign in again
                 until take-back. Their name and records stay
  take-back      lets a removed person sign in again. It brings back nothing
                 that was purged
  purge          deletes the usage, the keys, the email and the texts of a
                 person who was removed. Nobody can bring them back. Older
                 backups have them until those expire
  make-admin     makes the person an admin of the whole Cloud
  dismiss-admin  takes that away. They keep their sign-ins, and the last admin
                 has to stay

Name a person by the email or by the id from the list. An email that fits nobody
or several people is refused. purge always asks you at the terminal first.
remove and dismiss-admin do that when they are about yourself, because then only
another admin can undo them.

  --yes
      answers that question, for scripts
  --operation <id>
      sends an earlier order again. When no answer came, the message has the
      command with its id. The Cloud does an order once, however often it comes
  --json
      prints the result as one JSON object

exit codes:
  0  done
  1  it did not work, or you did not say yes; the message says why
  2  bad usage
`

// personOrder is one change that an admin makes about a person.
type personOrder struct {
	send func(ctx context.Context, people cloudv1beta1.PeopleService, operation, person string) (*cloudv1beta1.Change, error)
	// done says what has happened to somebody.
	done string
	// forGood is what a person has to know before what cannot be undone, or empty.
	forGood string
	// ofSelf is the same for an order about whoever gives it.
	ofSelf string
}

var personOrders = map[string]personOrder{
	"end-access": {
		send: func(ctx context.Context, people cloudv1beta1.PeopleService, operation, person string) (*cloudv1beta1.Change, error) {
			res, err := people.EndAccess(ctx, &cloudv1beta1.EndAccessRequest{OperationId: operation, PersonId: person})
			return res.GetChange(), err
		},
		done: "Every sign-in of %s has ended. They can sign in again.",
	},
	"remove": {
		send: func(ctx context.Context, people cloudv1beta1.PeopleService, operation, person string) (*cloudv1beta1.Change, error) {
			res, err := people.RemovePerson(ctx, &cloudv1beta1.RemovePersonRequest{OperationId: operation, PersonId: person})
			return res.GetChange(), err
		},
		done:   "%s is removed. Every sign-in has ended, and they cannot sign in again until take-back.",
		ofSelf: "This is you. You are signed out and cannot sign in again until another admin takes you back.",
	},
	"take-back": {
		send: func(ctx context.Context, people cloudv1beta1.PeopleService, operation, person string) (*cloudv1beta1.Change, error) {
			res, err := people.TakeBackPerson(ctx, &cloudv1beta1.TakeBackPersonRequest{OperationId: operation, PersonId: person})
			return res.GetChange(), err
		},
		done: "%s can sign in again. What was purged does not come back.",
	},
	"purge": {
		send: func(ctx context.Context, people cloudv1beta1.PeopleService, operation, person string) (*cloudv1beta1.Change, error) {
			res, err := people.PurgePerson(ctx, &cloudv1beta1.PurgePersonRequest{OperationId: operation, PersonId: person})
			return res.GetChange(), err
		},
		done:    "The usage, the keys, the email and the texts of %s are deleted.",
		forGood: "This deletes their usage, their keys, their email and their texts. Nobody can bring them back.",
	},
	"make-admin": {
		send: func(ctx context.Context, people cloudv1beta1.PeopleService, operation, person string) (*cloudv1beta1.Change, error) {
			res, err := people.GrantPlatformAdmin(ctx, &cloudv1beta1.GrantPlatformAdminRequest{OperationId: operation, PersonId: person})
			return res.GetChange(), err
		},
		done: "%s is an admin of the Cloud.",
	},
	"dismiss-admin": {
		send: func(ctx context.Context, people cloudv1beta1.PeopleService, operation, person string) (*cloudv1beta1.Change, error) {
			res, err := people.RevokePlatformAdmin(ctx, &cloudv1beta1.RevokePlatformAdminRequest{OperationId: operation, PersonId: person})
			return res.GetChange(), err
		},
		done:   "%s is not an admin of the Cloud any more. Their sign-ins stay.",
		ofSelf: "This is you. Only another admin can make you one again.",
	},
}

func runCloudPeople(ctx context.Context, d cloudDoor, args []string, stdout, stderr io.Writer) int {
	var asJSON, yes bool
	operation := ""
	words, err := parseCloudThing("cloud people", args, func(fs *flag.FlagSet) {
		fs.BoolVar(&asJSON, "json", false, "")
		fs.BoolVar(&yes, "yes", false, "")
		fs.StringVar(&operation, "operation", "", "")
	})
	if errors.Is(err, flag.ErrHelp) {
		fmt.Fprint(stdout, cloudPeopleHelp)
		return 0
	}
	order, verb := personOrder{}, ""
	good := err == nil && (len(words) == 0 || len(words) == 2)
	if good && len(words) == 2 {
		verb = words[0]
		order, good = personOrders[verb]
		good = good && words[1] != "" && (operation == "" || orderID.MatchString(operation)) && (!yes || order.forGood+order.ofSelf != "")
	} else if good {
		good = !yes && operation == ""
	}
	if !good {
		fmt.Fprintln(stderr, "herdsman cloud people: unknown or missing words or options; see herdsman cloud people --help")
		return 2
	}
	fmt.Fprint(stderr, cloudPeopleBeta)
	fail := func(text string) int {
		fmt.Fprintln(stderr, strings.TrimSpace("herdsman cloud people "+verb)+":", text)
		return 1
	}
	ctx, stop := interruptibleCloud(ctx)
	defer stop()
	at, done, err := d.dial()
	if err != nil {
		return fail(cloudWords(err))
	}
	defer done()
	all, err := everybody(ctx, at.People)
	if err != nil {
		return fail(cloudWords(err))
	}
	if verb == "" {
		if asJSON {
			return encodeCloudPeople(all, stdout)
		}
		return showCloudPeople(all, stdout)
	}
	person, err := onePerson(all, words[1])
	if err != nil {
		return fail(err.Error())
	}
	if !yes {
		if err := d.agree(ctx, at, verb, order, person); err != nil {
			return fail(cloudWords(err))
		}
	}
	if operation == "" {
		operation = newOrderID()
	}
	safe, err := d.order(ctx, func(ctx context.Context) (*cloudv1beta1.Change, error) {
		return order.send(ctx, at.People, operation, person.GetId())
	})
	switch {
	case errors.Is(err, errUnknownEnd):
		return fail(fmt.Sprintf("%v. Ask again with the same order, which is done once at most:\n  herdsman cloud people %s %s --operation %s", err, verb, printable(person.GetId()), operation))
	case err != nil:
		return fail(cloudWords(err))
	case asJSON:
		_ = json.NewEncoder(stdout).Encode(cloudOrderJSON{cloudPeopleVersion, verb, operation, cloudPersonJSON{ID: person.GetId(), Email: person.GetEmail()}, safe})
		return 0
	}
	fmt.Fprintf(stdout, order.done+"\n", nameOf(person))
	if !safe {
		fmt.Fprintln(stderr, "herdsman: it counts from now on. The Cloud does not say yet that it is also kept outside its server, so an older copy of its database would not have it.")
	}
	return 0
}

// agree asks the person before what they cannot undo.
func (d cloudDoor) agree(ctx context.Context, at client.Cloud, verb string, order personOrder, person *cloudv1beta1.Person) error {
	if order.forGood+order.ofSelf == "" {
		return nil
	}
	if verb == "purge" && person.GetState() == cloudv1beta1.PersonState_PERSON_STATE_ACTIVE {
		return fmt.Errorf("%s has not been removed, and only then can be purged. First: herdsman cloud people remove %s", nameOf(person), printable(person.GetId()))
	}
	address, me, err := signedInAs(ctx, at.Link)
	if err != nil {
		return err
	}
	warning := order.forGood
	if warning == "" {
		if !strings.EqualFold(me, person.GetEmail()) {
			return nil
		}
		warning = order.ofSelf
	}
	return d.ask(ctx, fmt.Sprintf("%s: %s at %s\n%s\n", verb, nameOf(person), printable(address), warning))
}

// everybody reads the whole list. One that changes in between starts again.
func everybody(ctx context.Context, people cloudv1beta1.PeopleService) ([]*cloudv1beta1.Person, error) {
	ctx, cancel := context.WithTimeout(ctx, cloudCallLimit)
	defer cancel()
	for try := 1; ; try++ {
		all, err := onePass(ctx, people)
		if err == nil || try == orderTries || cloudCode(err) != "list_changed" {
			return all, err
		}
	}
}

func onePass(ctx context.Context, people cloudv1beta1.PeopleService) (all []*cloudv1beta1.Person, err error) {
	req := &cloudv1beta1.ListPeopleRequest{PageSize: 500}
	for {
		page, err := people.ListPeople(ctx, req)
		if err != nil {
			return nil, err
		}
		all = append(all, page.GetPeople()...)
		next := page.GetNextPageToken()
		if next == "" {
			return all, nil
		}
		if next == req.PageToken || len(page.GetPeople()) == 0 {
			return nil, errors.New("the Cloud's list does not end")
		}
		req.PageToken = next
	}
}

// onePerson finds whom the caller means. An id fits exactly, and an email in any case.
func onePerson(all []*cloudv1beta1.Person, name string) (*cloudv1beta1.Person, error) {
	isEmail := strings.Contains(name, "@")
	fits := slices.DeleteFunc(slices.Clone(all), func(p *cloudv1beta1.Person) bool {
		return p.GetId() != name && !(isEmail && strings.EqualFold(p.GetEmail(), name))
	})
	switch len(fits) {
	case 1:
		return fits[0], nil
	case 0:
		return nil, fmt.Errorf("nobody whom you may see at the Cloud is called %s, so nothing was done. See who is there with: herdsman cloud people", printable(name))
	}
	ids := make([]string, len(fits))
	for i, p := range fits {
		ids[i] = printable(p.GetId()) + " (" + cloudPersonState(p) + ")"
	}
	return nil, fmt.Errorf("%d people have the email %s, so nothing was done. Name one by the id: %s", len(fits), printable(name), strings.Join(ids, ", "))
}

func nameOf(p *cloudv1beta1.Person) string {
	if p.GetEmail() == "" {
		return printable(p.GetId())
	}
	return printable(p.GetEmail()) + " (" + printable(p.GetId()) + ")"
}

func cloudPersonState(p *cloudv1beta1.Person) string {
	switch p.GetState() {
	case cloudv1beta1.PersonState_PERSON_STATE_ACTIVE:
		return "active"
	case cloudv1beta1.PersonState_PERSON_STATE_REMOVED:
		return "removed"
	}
	return "unknown"
}

// The names in the JSON do not change within a version of this beta.
type (
	cloudPersonJSON struct {
		ID    string `json:"id"`
		Email string `json:"email"`
		State string `json:"state,omitempty"`
		// PlatformAdmin is missing when the Cloud does not say it.
		PlatformAdmin *bool `json:"platform_admin,omitempty"`
	}
	cloudPeopleJSON struct {
		Experimental string            `json:"experimental"`
		People       []cloudPersonJSON `json:"people"`
	}
	cloudOrderJSON struct {
		Experimental string          `json:"experimental"`
		Order        string          `json:"order"`
		OperationID  string          `json:"operation_id"`
		Person       cloudPersonJSON `json:"person"`
		// Safe says that the change is also kept outside the Cloud's server.
		Safe bool `json:"safe"`
	}
)

func encodeCloudPeople(all []*cloudv1beta1.Person, stdout io.Writer) int {
	out := cloudPeopleJSON{cloudPeopleVersion, []cloudPersonJSON{}}
	for _, p := range all {
		out.People = append(out.People, cloudPersonJSON{p.GetId(), p.GetEmail(), cloudPersonState(p), p.PlatformAdmin})
	}
	_ = json.NewEncoder(stdout).Encode(out)
	return 0
}

func showCloudPeople(all []*cloudv1beta1.Person, stdout io.Writer) int {
	if len(all) == 0 {
		fmt.Fprintln(stdout, "The Cloud shows you nobody.")
		return 0
	}
	table := tabwriter.NewWriter(stdout, 0, 0, 2, ' ', 0)
	fmt.Fprintln(table, "EMAIL\tADMIN\tSTATE\tID")
	for _, p := range all {
		email, admin := printable(p.GetEmail()), "not told"
		if email == "" {
			email = "(purged)"
		}
		if p.PlatformAdmin != nil {
			admin = map[bool]string{true: "yes", false: "no"}[p.GetPlatformAdmin()]
		}
		fmt.Fprintf(table, "%s\t%s\t%s\t%s\n", email, admin, cloudPersonState(p), printable(p.GetId()))
	}
	_ = table.Flush()
	return 0
}
