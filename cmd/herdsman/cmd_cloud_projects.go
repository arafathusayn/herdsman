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
	"unicode/utf8"

	"github.com/arafathusayn/herdsman/sdk/client"
	cloudv1beta1 "github.com/arafathusayn/herdsman/sdk/cloud/v1beta1"
)

const (
	cloudProjectsVersion = "cloud-projects/0.1.0"
	// cloudProjectsBeta goes to stderr with every run.
	cloudProjectsBeta = "herdsman: the projects of a Herdsman Cloud are a beta (" + cloudProjectsVersion + ") and can change between minor releases\n"
)

const cloudProjectsHelp = `usage: herdsman cloud projects [--json]
       herdsman cloud projects create <name> [--operation <id>] [--json]
       herdsman cloud projects rename <name|id> <new name> [--operation <id>] [--json]

Lists the projects of the Cloud that you are signed in to, and makes or renames
one (beta). They are not the projects of herdsman project, which are on this
computer. The Cloud decides what you may see and do; the changes are for its
admins.

  (none)  lists the projects that you may see, and what you are in each
  create  makes a project without members or repositories. It does not make you
          a member. No command deletes a project
  rename  gives a project another name. Its id, people and repositories stay

Name a project by its exact name or by the id from the list. A name that is also
the id of another project is refused, and id:<id> always means that id. Two
projects cannot have one name, also when you cannot see the other. A name has at
most 200 bytes and no space at its ends.
` + cloudProjectsOptions

const cloudMembersHelp = `usage: herdsman cloud members --project <name|id> [--json]
       herdsman cloud members add <email|id> --project <name|id> [--operation <id>] [--json]
       herdsman cloud members remove <email|id> --project <name|id> [--operation <id>] [--json]
       herdsman cloud members make-admin <email|id> --project <name|id> [--operation <id>] [--json]
       herdsman cloud members dismiss-admin <email|id> --project <name|id> [--operation <id>] [--json]

Lists the people in a project of the Cloud that you are signed in to, and
changes who is in it (beta). The Cloud decides what you may see and do: its
admins may do all of this, and an admin of the project may add and remove.

  (none)         lists the people of the project whom you may see
  add            puts a person into the project, as a member and not as an admin
  remove         takes a person out of the project. They keep their sign-ins and
                 their other projects. An admin of the project has to be
                 dismissed first
  make-admin     makes a member an admin of this project, and of no other
  dismiss-admin  takes that away. They stay a member

A person must have signed in to the Cloud once before you can add them. Name
them by the email or by the id; id:<id> always means that id. An admin of a
project may not see people outside it; then add takes only the id, which an
admin of the Cloud can give you.
` + cloudProjectsOptions

const cloudRepositoriesHelp = `usage: herdsman cloud repositories [--project <name|id>] [--json]
       herdsman cloud repositories add <url> --project <name|id> [--operation <id>] [--json]
       herdsman cloud repositories remove <url|id> --project <name|id> [--operation <id>] [--json]

Lists the repositories that belong to projects of the Cloud that you are signed
in to, and changes which do (beta). The Cloud decides what you may see and do;
the changes are for its admins and for those of the project.

  (none)  lists the repositories of the project, or without --project those of
          every project that you are a member of
  add     links a repository to the project. A repository can be in several
  remove  ends that link. Usage from before stays with the project, and the
          repository itself is not touched

Give an address as Git has it: https://host/path, ssh://git@host/path or
git@host:path. The Cloud gets only the host and the path, and no name, password
or port. id:<id> always means the id from the list.
` + cloudProjectsOptions

const cloudProjectsOptions = `
  --operation <id>
      sends an earlier order again. When no answer came, the message has the
      command with its id. The Cloud does an order once, however often it comes,
      for the person and the computer that began it, and others are refused.
      Give the id whole: without the part from the @ on nobody checks who began
      it, and for somebody else the Cloud would do it anew
  --json
      prints the result as one JSON object

exit codes:
  0  done
  1  it did not work; the message says why
  2  bad usage
`

// projectOrder is one change, ready to go out.
type projectOrder struct {
	// again are the words after the verb that give the same order, with exact ids.
	again []string
	send  func(ctx context.Context, operation string) (*cloudv1beta1.Change, error)
	// done says what has happened. It is asked after send.
	done func() string
	// result names what the Cloud has on record, for an order that was given again.
	result func() string
	// about adds to the JSON what the order is about.
	about func(*cloudProjectOrderJSON)
}

// projectVerb prepares an order. It reads what it needs and changes nothing.
type projectVerb struct {
	words   int // after the verb
	prepare func(ctx context.Context, d projectDesk, words []string) (projectOrder, error)
	// refusals are better words for what the Cloud says to this order, by its code.
	refusals map[string]string
	// unsure is true when the Cloud's answer does not say whether the change is safe.
	unsure bool
}

// projectDesk is what a verb works with.
type projectDesk struct {
	at      client.Cloud
	project *cloudv1beta1.Project // that --project names, or nil
	// repeated says that the order went out before. What it is about can be gone then.
	repeated bool
}

// projectThing is one of the commands of this file.
type projectThing struct {
	name, help string
	verbs      map[string]projectVerb
	// scoped says that a change needs --project, and always that the list does too.
	scoped, always bool
	list           func(ctx context.Context, d projectDesk) (cloudListJSON, error)
}

const badProjectName = "the Cloud does not take this name. It has at most 200 bytes, no space at its ends and nothing that cannot be printed"

func runCloudProjects(ctx context.Context, d cloudDoor, args []string, stdout, stderr io.Writer) int {
	taken := "another project has this name. You may not be able to see it"
	return projectThing{name: "projects", help: cloudProjectsHelp, list: listProjects, verbs: map[string]projectVerb{
		"create": {words: 1, prepare: createProject, refusals: map[string]string{"exists": taken, "invalid": badProjectName}},
		"rename": {words: 2, prepare: renameProject, refusals: map[string]string{"exists": taken, "invalid": badProjectName}, unsure: true},
	}}.run(ctx, d, args, stdout, stderr)
}

func runCloudMembers(ctx context.Context, d cloudDoor, args []string, stdout, stderr io.Writer) int {
	return projectThing{name: "members", help: cloudMembersHelp, list: listMembers, scoped: true, always: true, verbs: map[string]projectVerb{
		"add":           {words: 1, prepare: addMember, refusals: map[string]string{"exists": "this person is in the project already", "invalid": "this is not the id of a person"}},
		"remove":        {words: 1, prepare: removeMember},
		"make-admin":    {words: 1, prepare: makeProjectAdmin, refusals: map[string]string{"exists": "this person is an admin of the project already"}},
		"dismiss-admin": {words: 1, prepare: dismissProjectAdmin, refusals: map[string]string{"denied": "this person is not an admin of the project, or you may not do this"}},
	}}.run(ctx, d, args, stdout, stderr)
}

func runCloudRepositories(ctx context.Context, d cloudDoor, args []string, stdout, stderr io.Writer) int {
	return projectThing{name: "repositories", help: cloudRepositoriesHelp, list: listRepositories, scoped: true, verbs: map[string]projectVerb{
		"add":    {words: 1, prepare: addRepository, refusals: map[string]string{"exists": "the project has this repository already"}},
		"remove": {words: 1, prepare: removeRepository},
	}}.run(ctx, d, args, stdout, stderr)
}

func (p projectThing) run(ctx context.Context, d cloudDoor, args []string, stdout, stderr io.Writer) int {
	var asJSON bool
	var project string
	var operation orderName
	words, err := parseCloudThing("cloud "+p.name, args, func(fs *flag.FlagSet) {
		fs.BoolVar(&asJSON, "json", false, "")
		fs.Var(&operation, "operation", "")
		if p.scoped {
			fs.StringVar(&project, "project", "", "")
		}
	})
	if errors.Is(err, flag.ErrHelp) {
		fmt.Fprint(stdout, p.help)
		return 0
	}
	name, verb, good := "", projectVerb{}, err == nil
	if good && len(words) > 0 {
		name = words[0]
		verb, good = p.verbs[name]
		words = words[1:]
		good = good && len(words) == verb.words && !slices.Contains(words, "") && (!p.scoped || project != "")
	} else if good {
		good = operation.id == "" && (!p.always || project != "")
	}
	if !good {
		fmt.Fprintf(stderr, "herdsman cloud %s: unknown or missing words or options; see herdsman cloud %s --help\n", p.name, p.name)
		return 2
	}
	fmt.Fprint(stderr, cloudProjectsBeta)
	command, repeated := strings.TrimSpace("cloud "+p.name+" "+name), operation.id != ""
	fail := func(text string) int {
		fmt.Fprintf(stderr, "herdsman %s: %s\n", command, onlyThisTry(repeated, text))
		return 1
	}
	ctx, stop := interruptibleCloud(ctx)
	defer stop()
	at, done, err := d.dial()
	if err != nil {
		return fail(cloudWords(err))
	}
	defer done()
	desk := projectDesk{at: at, repeated: repeated}
	if name != "" {
		if _, operation, err = d.begin(ctx, at, operation); err != nil {
			return fail(cloudWords(err))
		}
	}
	if project != "" {
		if desk.project, err = whichProject(ctx, at, project); err != nil {
			return fail(cloudWords(err))
		}
	}
	if name == "" {
		list, err := p.list(ctx, desk)
		if err != nil {
			return fail(cloudWords(err))
		}
		list.show(stdout, asJSON)
		return 0
	}
	order, err := verb.prepare(ctx, desk, words)
	if err != nil {
		return fail(cloudWords(err))
	}
	var scope []string
	see := "cloud " + p.name
	if desk.project != nil {
		scope = []string{"--project", exactID + desk.project.GetId()}
		see += " --project " + shellWord(scope[1])
	}
	safe, failure := d.carryOut(ctx, operation, againLine(command, order.again, scope, operation), verb.refusals, order.send)
	if failure != "" {
		return fail(failure)
	}
	if asJSON {
		out := cloudProjectOrderJSON{Experimental: cloudProjectsVersion, Order: p.name + " " + name, OperationID: operation.id, Repeated: desk.repeated}
		if desk.project != nil {
			out.Project = &cloudProjectJSON{ID: desk.project.GetId(), Name: desk.project.GetName()}
		}
		if !verb.unsure {
			out.Safe = &safe
		}
		order.about(&out)
		_ = json.NewEncoder(stdout).Encode(out)
		return 0
	}
	if desk.repeated {
		fmt.Fprintln(stdout, onRecord(p.name+" "+name, order.result(), see))
		if !safe && !verb.unsure {
			fmt.Fprintln(stderr, "herdsman: "+notOutside)
		}
		return 0
	}
	fmt.Fprintln(stdout, order.done())
	if !safe && !verb.unsure {
		fmt.Fprintln(stderr, notSafeYet)
	}
	return 0
}

// whichProject finds the project that the caller means.
func whichProject(ctx context.Context, at client.Cloud, name string) (*cloudv1beta1.Project, error) {
	all, err := everyProject(ctx, at)
	if err != nil {
		return nil, err
	}
	id, exactly := strings.CutPrefix(name, exactID)
	var fits []*cloudv1beta1.Project
	for _, p := range all {
		if p.GetId() == id || !exactly && p.GetName() == name {
			fits = append(fits, p)
		}
	}
	switch len(fits) {
	case 1:
		return fits[0], nil
	case 0:
		return nil, fmt.Errorf("no project that you may see at the Cloud is called %s, so nothing was done. See them with: herdsman cloud projects", printable(name))
	}
	// The name of one can be the id of another.
	return nil, fmt.Errorf("%d projects are called %s, by the name or by the id, so nothing was done. Name one of these: %s", len(fits), printable(name), exactIDs(fits, nameOfProject))
}

// exactIDs lists things with the word that names each of them alone.
func exactIDs[T interface{ GetId() string }](all []T, name func(T) string) string {
	out := make([]string, len(all))
	for i, one := range all {
		out[i] = shellWord(printable(exactID+one.GetId())) + " for " + name(one)
	}
	return strings.Join(out, ", ")
}

func everyProject(ctx context.Context, at client.Cloud) ([]*cloudv1beta1.Project, error) {
	return wholeList(ctx, func(ctx context.Context, token string) ([]*cloudv1beta1.Project, string, error) {
		page, err := at.Projects.ListProjects(ctx, &cloudv1beta1.ListProjectsRequest{PageSize: cloudPageSize, PageToken: token})
		return page.GetProjects(), page.GetNextPageToken(), err
	})
}

func everyMember(ctx context.Context, d projectDesk) ([]*cloudv1beta1.Member, error) {
	return wholeList(ctx, func(ctx context.Context, token string) ([]*cloudv1beta1.Member, string, error) {
		page, err := d.at.Projects.ListMembers(ctx, &cloudv1beta1.ListMembersRequest{ProjectId: d.project.GetId(), PageSize: cloudPageSize, PageToken: token})
		return page.GetMembers(), page.GetNextPageToken(), err
	})
}

func everyRepository(ctx context.Context, d projectDesk) ([]*cloudv1beta1.Repository, error) {
	return wholeList(ctx, func(ctx context.Context, token string) ([]*cloudv1beta1.Repository, string, error) {
		page, err := d.at.Projects.ListRepositories(ctx, &cloudv1beta1.ListRepositoriesRequest{ProjectId: d.project.GetId(), PageSize: cloudPageSize, PageToken: token})
		return page.GetRepositories(), page.GetNextPageToken(), err
	})
}

func createProject(_ context.Context, d projectDesk, words []string) (projectOrder, error) {
	if !utf8.ValidString(words[0]) {
		return projectOrder{}, errors.New(badProjectName) // It cannot be sent.
	}
	var made *cloudv1beta1.Project
	return projectOrder{
		again: words,
		send: func(ctx context.Context, operation string) (*cloudv1beta1.Change, error) {
			res, err := d.at.Projects.CreateProject(ctx, &cloudv1beta1.CreateProjectRequest{OperationId: operation, Name: words[0]})
			if made = res.GetProject(); made == nil {
				return nil, err
			}
			return res.GetChange(), err
		},
		done: func() string {
			return fmt.Sprintf("The project %s is made, with nobody in it. Add people with: herdsman cloud members add <email|id> --project %s", nameOfProject(made), shellWord(exactID+made.GetId()))
		},
		result: func() string { return "the project " + nameOfProject(made) },
		about: func(out *cloudProjectOrderJSON) {
			out.Project = &cloudProjectJSON{ID: made.GetId(), Name: made.GetName()}
		},
	}, nil
}

func renameProject(ctx context.Context, d projectDesk, words []string) (projectOrder, error) {
	if !utf8.ValidString(words[1]) {
		return projectOrder{}, errors.New(badProjectName) // It cannot be sent.
	}
	project, err := whichProject(ctx, d.at, words[0])
	if err != nil {
		return projectOrder{}, err
	}
	var renamed *cloudv1beta1.Project
	return projectOrder{
		again: []string{exactID + project.GetId(), words[1]},
		send: func(ctx context.Context, operation string) (*cloudv1beta1.Change, error) {
			res, err := d.at.Projects.RenameProject(ctx, &cloudv1beta1.RenameProjectRequest{OperationId: operation, ProjectId: project.GetId(), Name: words[1]})
			if renamed = res.GetProject(); renamed == nil {
				return nil, err
			}
			return &cloudv1beta1.Change{}, err // The answer has none. See unsure.
		},
		done: func() string {
			return fmt.Sprintf("The project %s is called %s now.", nameOfProject(project), printable(renamed.GetName()))
		},
		result: func() string { return "the project " + nameOfProject(renamed) },
		about: func(out *cloudProjectOrderJSON) {
			out.Project = &cloudProjectJSON{ID: renamed.GetId(), Name: renamed.GetName()}
		},
	}, nil
}

// aboutMember is an order about one person in the project. text says what has happened, with
// a place for the person and one for the project.
func (d projectDesk) aboutMember(person *cloudv1beta1.Person, text string, send func(ctx context.Context, operation, project, person string) (*cloudv1beta1.Change, error)) projectOrder {
	return projectOrder{
		again: []string{exactID + person.GetId()},
		send: func(ctx context.Context, operation string) (*cloudv1beta1.Change, error) {
			return send(ctx, operation, d.project.GetId(), person.GetId())
		},
		done:   func() string { return fmt.Sprintf(text, nameOf(person), nameOfProject(d.project)) },
		result: func() string { return nameOf(person) + " in the project " + nameOfProject(d.project) },
		about: func(out *cloudProjectOrderJSON) {
			out.Person = &cloudPersonJSON{ID: person.GetId(), Email: person.GetEmail()}
		},
	}
}

func addMember(ctx context.Context, d projectDesk, words []string) (projectOrder, error) {
	all, err := everybody(ctx, d.at.People)
	if err != nil {
		return projectOrder{}, err
	}
	fits, id, _, err := whom(all, words[0])
	var person *cloudv1beta1.Person
	switch {
	case err != nil:
		return projectOrder{}, err
	case len(fits) > 0:
		if person, err = onePerson(all, words[0]); err != nil {
			return projectOrder{}, err
		}
	case id == "":
		return projectOrder{}, fmt.Errorf("nobody whom you may see at the Cloud is called %s, so nothing was done. They have to sign in once. If they did, an admin of the Cloud can give you their id, and you can add them by that", printable(words[0]))
	default:
		person = &cloudv1beta1.Person{Id: id} // An admin of a project may add whom they do not see.
	}
	return d.aboutMember(person, "%s is in the project %s now, as a member.", func(ctx context.Context, operation, project, person string) (*cloudv1beta1.Change, error) {
		res, err := d.at.Projects.AddMember(ctx, &cloudv1beta1.AddMemberRequest{OperationId: operation, ProjectId: project, PersonId: person})
		return res.GetChange(), err
	}), nil
}

// oneMember finds somebody in the project, by the id or by the email in any case.
func (d projectDesk) oneMember(ctx context.Context, name string) (*cloudv1beta1.Person, error) {
	all, err := everyMember(ctx, d)
	if err != nil {
		return nil, err
	}
	people := make([]*cloudv1beta1.Person, len(all))
	for i, m := range all {
		people[i] = &cloudv1beta1.Person{Id: m.GetPersonId(), Email: m.GetEmail()}
	}
	fits, id, exactly, err := whom(people, name)
	switch {
	case err != nil:
		return nil, err
	case len(fits) == 1:
		return fits[0], nil
	case len(fits) > 1:
		return nil, fmt.Errorf("%d people in the project are called %s, so nothing was done. Name one of these: %s", len(fits), printable(name), exactIDs(fits, nameOf))
	case d.repeated && exactly:
		return &cloudv1beta1.Person{Id: id}, nil // The order can have taken them out.
	}
	return nil, fmt.Errorf("nobody whom you may see in the project is called %s, so nothing was done. See who is there with: herdsman cloud members --project %s", printable(name), shellWord(exactID+d.project.GetId()))
}

func removeMember(ctx context.Context, d projectDesk, words []string) (projectOrder, error) {
	person, err := d.oneMember(ctx, words[0])
	return d.aboutMember(person, "%s is not in the project %s any more. They keep their sign-ins and their other projects.", func(ctx context.Context, operation, project, person string) (*cloudv1beta1.Change, error) {
		res, err := d.at.Projects.RemoveMember(ctx, &cloudv1beta1.RemoveMemberRequest{OperationId: operation, ProjectId: project, PersonId: person})
		return res.GetChange(), err
	}), err
}

func makeProjectAdmin(ctx context.Context, d projectDesk, words []string) (projectOrder, error) {
	person, err := d.oneMember(ctx, words[0])
	return d.aboutMember(person, "%s is an admin of the project %s now.", func(ctx context.Context, operation, project, person string) (*cloudv1beta1.Change, error) {
		res, err := d.at.Projects.AppointProjectAdmin(ctx, &cloudv1beta1.AppointProjectAdminRequest{OperationId: operation, ProjectId: project, PersonId: person})
		return res.GetChange(), err
	}), err
}

func dismissProjectAdmin(ctx context.Context, d projectDesk, words []string) (projectOrder, error) {
	person, err := d.oneMember(ctx, words[0])
	return d.aboutMember(person, "%s is not an admin of the project %s any more. They stay a member.", func(ctx context.Context, operation, project, person string) (*cloudv1beta1.Change, error) {
		res, err := d.at.Projects.DismissProjectAdmin(ctx, &cloudv1beta1.DismissProjectAdminRequest{OperationId: operation, ProjectId: project, PersonId: person})
		return res.GetChange(), err
	}), err
}

func addRepository(_ context.Context, d projectDesk, words []string) (projectOrder, error) {
	// The address as it was given can have a password in it, so nothing here repeats it.
	address, err := client.CloudRepository(words[0])
	if err != nil {
		return projectOrder{}, errors.New("this is not an address that Git has for another computer, so nothing was done. Give it as https://host/path, ssh://git@host/path or git@host:path")
	}
	var added *cloudv1beta1.Repository
	return projectOrder{
		again: []string{"https://" + address}, // It has the same spelling.
		send: func(ctx context.Context, operation string) (*cloudv1beta1.Change, error) {
			res, err := d.at.Projects.AddRepository(ctx, &cloudv1beta1.AddRepositoryRequest{OperationId: operation, ProjectId: d.project.GetId(), Address: address})
			if added = res.GetRepository(); added == nil {
				return nil, err
			}
			return res.GetChange(), err
		},
		done: func() string {
			return fmt.Sprintf("The repository %s is in the project %s now.", nameOfRepository(added), nameOfProject(d.project))
		},
		result: func() string { return nameOfRepository(added) + " in the project " + nameOfProject(d.project) },
		about: func(out *cloudProjectOrderJSON) {
			out.Repository = &cloudRepositoryJSON{ID: added.GetId(), Address: added.GetAddress()}
		},
	}, nil
}

func removeRepository(ctx context.Context, d projectDesk, words []string) (projectOrder, error) {
	id, exactly := strings.CutPrefix(words[0], exactID)
	address, bad := client.CloudRepository(words[0])
	if !client.IsCloudID(id) && bad != nil {
		// It can have a password in it, so nothing here repeats it.
		return projectOrder{}, errors.New("this is neither the address of a repository nor an id, so nothing was done")
	}
	all, err := everyRepository(ctx, d)
	if err != nil {
		return projectOrder{}, err
	}
	var fits []*cloudv1beta1.Repository
	for _, r := range all {
		if r.GetId() == id || !exactly && (r.GetAddress() == words[0] || bad == nil && r.GetAddress() == address) {
			fits = append(fits, r)
		}
	}
	var repository *cloudv1beta1.Repository
	switch {
	case len(fits) == 1:
		repository = fits[0]
	case len(fits) > 1:
		return projectOrder{}, fmt.Errorf("%d repositories of the project fit this, by the address or by the id, so nothing was done. Name one of these: %s", len(fits), exactIDs(fits, nameOfRepository))
	case d.repeated && exactly:
		repository = &cloudv1beta1.Repository{Id: id} // The order can have taken it out.
	default:
		return projectOrder{}, fmt.Errorf("the project has no such repository, so nothing was done. See them with: herdsman cloud repositories --project %s", shellWord(exactID+d.project.GetId()))
	}
	return projectOrder{
		again: []string{exactID + repository.GetId()},
		send: func(ctx context.Context, operation string) (*cloudv1beta1.Change, error) {
			res, err := d.at.Projects.RemoveRepository(ctx, &cloudv1beta1.RemoveRepositoryRequest{OperationId: operation, ProjectId: d.project.GetId(), RepositoryId: repository.GetId()})
			return res.GetChange(), err
		},
		done: func() string {
			return fmt.Sprintf("The repository %s is not in the project %s any more. Usage from before stays with the project.", nameOfRepository(repository), nameOfProject(d.project))
		},
		result: func() string { return nameOfRepository(repository) + " in the project " + nameOfProject(d.project) },
		about: func(out *cloudProjectOrderJSON) {
			out.Repository = &cloudRepositoryJSON{ID: repository.GetId(), Address: repository.GetAddress()}
		},
	}, nil
}

func nameOfProject(p *cloudv1beta1.Project) string {
	return printable(p.GetName()) + " (" + printable(p.GetId()) + ")"
}

func nameOfRepository(r *cloudv1beta1.Repository) string {
	if r.GetAddress() == "" {
		return printable(r.GetId())
	}
	return printable(r.GetAddress()) + " (" + printable(r.GetId()) + ")"
}

func projectRole(r cloudv1beta1.ProjectRole) string {
	switch r {
	case cloudv1beta1.ProjectRole_PROJECT_ROLE_MEMBER:
		return "member"
	case cloudv1beta1.ProjectRole_PROJECT_ROLE_ADMIN:
		return "admin"
	}
	return "unknown"
}

// The names in the JSON do not change within a version of this beta.
type (
	cloudProjectJSON struct {
		ID   string `json:"id"`
		Name string `json:"name"`
		// MyRole is missing when the caller is not in the project.
		MyRole string `json:"my_role,omitempty"`
	}
	cloudMemberJSON struct {
		ID    string `json:"id"`
		Email string `json:"email"`
		Role  string `json:"role"`
	}
	cloudRepositoryJSON struct {
		ID      string `json:"id"`
		Address string `json:"address"`
		// Project is there in the list of several projects.
		Project *cloudProjectJSON `json:"project,omitempty"`
	}
	cloudProjectOrderJSON struct {
		Experimental string               `json:"experimental"`
		Order        string               `json:"order"`
		OperationID  string               `json:"operation_id"`
		Repeated     bool                 `json:"repeated,omitempty"` // As for people.
		Project      *cloudProjectJSON    `json:"project"`
		Person       *cloudPersonJSON     `json:"person,omitempty"`
		Repository   *cloudRepositoryJSON `json:"repository,omitempty"`
		// Safe says that the change is also kept outside the Cloud's server. A new name is
		// without it, because the Cloud does not say it.
		Safe *bool `json:"safe,omitempty"`
	}
)

// cloudListJSON is a list for a person and for a program.
type cloudListJSON struct {
	json  any
	head  string
	rows  [][]string
	empty string
}

func (l cloudListJSON) show(stdout io.Writer, asJSON bool) {
	switch {
	case asJSON:
		_ = json.NewEncoder(stdout).Encode(l.json)
	case len(l.rows) == 0:
		fmt.Fprintln(stdout, l.empty)
	default:
		table := tabwriter.NewWriter(stdout, 0, 0, 2, ' ', 0)
		fmt.Fprintln(table, l.head)
		for _, row := range l.rows {
			fmt.Fprintln(table, strings.Join(row, "\t"))
		}
		_ = table.Flush()
	}
}

func listProjects(ctx context.Context, d projectDesk) (cloudListJSON, error) {
	all, err := everyProject(ctx, d.at)
	list := cloudListJSON{head: "NAME\tYOU ARE\tID", empty: "The Cloud shows you no project."}
	projects := []cloudProjectJSON{}
	for _, p := range all {
		role, mine := "", "not in it"
		if p.MyRole != nil {
			role = projectRole(p.GetMyRole())
			mine = role
		}
		projects = append(projects, cloudProjectJSON{p.GetId(), p.GetName(), role})
		list.rows = append(list.rows, []string{printable(p.GetName()), mine, printable(p.GetId())})
	}
	list.json = struct {
		Experimental string             `json:"experimental"`
		Projects     []cloudProjectJSON `json:"projects"`
	}{cloudProjectsVersion, projects}
	return list, err
}

func listMembers(ctx context.Context, d projectDesk) (cloudListJSON, error) {
	all, err := everyMember(ctx, d)
	list := cloudListJSON{head: "EMAIL\tROLE\tID", empty: "The Cloud shows you nobody in the project " + nameOfProject(d.project) + "."}
	members := []cloudMemberJSON{}
	for _, m := range all {
		members = append(members, cloudMemberJSON{m.GetPersonId(), m.GetEmail(), projectRole(m.GetRole())})
		email := printable(m.GetEmail())
		if email == "" {
			email = "(not shown)"
		}
		list.rows = append(list.rows, []string{email, projectRole(m.GetRole()), printable(m.GetPersonId())})
	}
	list.json = struct {
		Experimental string            `json:"experimental"`
		Project      cloudProjectJSON  `json:"project"`
		Members      []cloudMemberJSON `json:"members"`
	}{cloudProjectsVersion, cloudProjectJSON{ID: d.project.GetId(), Name: d.project.GetName()}, members}
	return list, err
}

func listRepositories(ctx context.Context, d projectDesk) (cloudListJSON, error) {
	type answer struct {
		Experimental string                `json:"experimental"`
		Project      *cloudProjectJSON     `json:"project,omitempty"`
		Repositories []cloudRepositoryJSON `json:"repositories"`
	}
	out := answer{Experimental: cloudProjectsVersion, Repositories: []cloudRepositoryJSON{}}
	if d.project != nil {
		all, err := everyRepository(ctx, d)
		list := cloudListJSON{head: "ADDRESS\tID", empty: "The Cloud shows you no repository in the project " + nameOfProject(d.project) + "."}
		out.Project = &cloudProjectJSON{ID: d.project.GetId(), Name: d.project.GetName()}
		for _, r := range all {
			out.Repositories = append(out.Repositories, cloudRepositoryJSON{ID: r.GetId(), Address: r.GetAddress()})
			list.rows = append(list.rows, []string{printable(r.GetAddress()), printable(r.GetId())})
		}
		list.json = out
		return list, err
	}
	all, err := wholeList(ctx, func(ctx context.Context, token string) ([]*cloudv1beta1.ProjectRepository, string, error) {
		page, err := d.at.Projects.ListMyRepositories(ctx, &cloudv1beta1.ListMyRepositoriesRequest{PageSize: cloudPageSize, PageToken: token})
		return page.GetRepositories(), page.GetNextPageToken(), err
	})
	list := cloudListJSON{head: "ADDRESS\tPROJECT\tID", empty: "No project that you are a member of has a repository. Others are shown with --project <name|id>."}
	for _, r := range all {
		one := r.GetRepository()
		out.Repositories = append(out.Repositories, cloudRepositoryJSON{one.GetId(), one.GetAddress(), &cloudProjectJSON{ID: r.GetProjectId(), Name: r.GetProjectName()}})
		list.rows = append(list.rows, []string{printable(one.GetAddress()), printable(r.GetProjectName()), printable(one.GetId())})
	}
	list.json = out
	return list, err
}
