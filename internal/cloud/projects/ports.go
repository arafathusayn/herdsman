package projects

import (
	"context"

	"github.com/arafathusayn/herdsman/internal/cloud/access"
	"github.com/arafathusayn/herdsman/internal/cloud/audit"
	"github.com/arafathusayn/herdsman/internal/cloud/change"
	"github.com/arafathusayn/herdsman/internal/cloud/decision"
	"github.com/arafathusayn/herdsman/internal/cloud/operation"
	"github.com/arafathusayn/herdsman/internal/cloud/receipt"
)

// Project is a project with its name. One that lost its name has its id there.
type Project struct{ ID, Name string }

// Repository is a repository with its address, in the spelling of the contract. Its
// address can be lost, and then it is empty.
type Repository struct{ ID, Address string }

// Member is somebody in a project. An admin who is no member is here too.
type Member struct {
	Person string
	Admin  bool
}

// Mine is a repository in a project that somebody is a member of, with the numbers of the
// membership and of the link as they are now.
type Mine struct {
	Repository
	Project          string
	Membership, Link int64
}

// View reads in one transaction. Whatever has a content comes sealed, and a thing that is
// not there comes sealed for everybody.
type View interface {
	decision.View
	// Organisation is the id of the one that the installation is for.
	Organisation() (string, error)
	Project(id string) (access.Sealed[Project], error)
	Repository(id string) (access.Sealed[Repository], error)
	// The lists give what the terms let through, by the id, from the one after this one on:
	// as many as limit, or all that there are.
	Projects(terms access.Terms, after string, limit int) ([]access.Sealed[Project], error)
	Members(project string, terms access.Terms, after string, limit int) ([]access.Sealed[Member], error)
	Repositories(project string, terms access.Terms, after string, limit int) ([]access.Sealed[Repository], error)
	// Mine gives the repositories with an address in the projects that a person is a member
	// of, by the id of the project and then of the repository, after these two. The terms
	// are those for repositories.
	Mine(person string, terms access.Terms, afterProject, afterRepository string, limit int) ([]access.Sealed[Mine], error)
}

// Tx also writes.
type Tx interface {
	View
	// Do makes one of the Actions with its audit entry and its receipt, once for each
	// operation. Receipt gives the ids of a receipt by its number.
	Do(o operation.Operation, c receipt.Change) (change.Result, error)
	Receipt(number int64) (map[string]string, error)
	// A change without a receipt needs these.
	operation.Log
	Note(e audit.Entry) error

	// ProjectNamed and RepositoryAt find the id, or "" when there is none. They are for the
	// rules of this package, and no caller hears of what they find.
	ProjectNamed(name string) (id string, err error)
	RepositoryAt(address string) (id string, err error)
	// NewRepositoryID is the id for a repository that is not here yet. It is RepositoryID with
	// a key that the installation always has.
	NewRepositoryID(address string) string
	NameProject(id, name string) error
	PlaceRepository(id, address string) error
}

// Store keeps the projects in one place with the people, their rights and the audit.
type Store interface {
	decision.Store[View]
	// Change runs fn in one transaction: all of it is kept, or nothing. The context that fn
	// gets carries it, for Joined. One that restricts may use the room that is kept free for
	// that. fn can run a second time.
	Change(ctx context.Context, restricts bool, fn func(context.Context, Tx) error) error
}
