package main

import (
	"bytes"
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/arafathusayn/herdsman/sdk/client"
	cloudv1beta1 "github.com/arafathusayn/herdsman/sdk/cloud/v1beta1"
)

// interrupted lets something happen before the orders of a command go out.
type interrupted struct {
	cloudv1beta1.PeopleService
	cloudv1beta1.ProjectService
	before func()
}

func (i interrupted) EndAccess(ctx context.Context, req *cloudv1beta1.EndAccessRequest) (*cloudv1beta1.EndAccessResponse, error) {
	i.before()
	return i.PeopleService.EndAccess(ctx, req)
}

func (i interrupted) AddMember(ctx context.Context, req *cloudv1beta1.AddMemberRequest) (*cloudv1beta1.AddMemberResponse, error) {
	i.before()
	return i.ProjectService.AddMember(ctx, req)
}

func (i interrupted) CreateProject(ctx context.Context, req *cloudv1beta1.CreateProjectRequest) (*cloudv1beta1.CreateProjectResponse, error) {
	i.before()
	return i.ProjectService.CreateProject(ctx, req)
}

// A command is for one sign-in from its first call to its last, whoever signs in meanwhile.
func TestACloudCommandKeepsToOneSignIn(t *testing.T) {
	const taken, ended = "another sign-in has taken the place of this one meanwhile; nothing more was done", "the sign-in has ended meanwhile; nothing more was done"
	for _, args := range [][]string{{"people", "end-access", bobID}, {"members", "add", bobID, "--project", "project-1"}, {"projects", "create", "New"}} {
		for _, then := range []string{"bob@example.org", "ann@example.org", ""} {
			for _, lost := range []bool{false, true} {
				k := newProjectsDesk(t)
				says := taken
				if then == "" {
					says = ended
				}
				if lost {
					k.people.Lost = 1000
				}
				tries, heard := 0, 0
				change := func() {
					tries++
					if lost && tries == 1 {
						return // This try goes out, and no answer comes.
					}
					k.people.Still(func() { k.people.Lost, heard = 0, len(k.people.Heard) })
					k.want(0, nil, "logout")
					if then != "" {
						k.google.Be(then, "example.org")
						k.want(0, []string{then}, "login", "--address", k.cloud.Address)
					}
				}
				door := k.door()
				dial := door.dial
				door.dial = func() (client.Cloud, func(), error) {
					at, done, err := dial()
					i := interrupted{at.People, at.Projects, change}
					at.People, at.Projects = i, i
					return at, done, err
				}
				var out, errs bytes.Buffer
				code := cloudThings[args[0]].run(t.Context(), door, args[1:], &out, &errs)
				if code != 1 || !strings.Contains(errs.String(), says) || strings.Contains(errs.String(), errUnknownEnd.Error()) != lost {
					t.Errorf("%q, then %q, lost %t: ended with %d: %s%s", args, then, lost, code, &out, &errs)
				}
				k.people.Still(func() {
					did := len(k.people.Done)
					if len(k.people.Heard) != heard || did != len(slices.Compact(slices.Clone(k.people.Heard))) || (did == 1) != lost {
						t.Errorf("%q, then %q, lost %t: the Cloud heard %q after %d and did %q", args, then, lost, k.people.Heard, heard, k.people.Done)
					}
				})
			}
		}
	}
}
