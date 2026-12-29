package projects

import (
	"errors"

	"github.com/arafathusayn/herdsman/internal/cloud/access"
	"github.com/arafathusayn/herdsman/internal/cloud/change"
	"github.com/arafathusayn/herdsman/internal/cloud/graph"
	"github.com/arafathusayn/herdsman/internal/cloud/ontology"
	"github.com/arafathusayn/herdsman/internal/cloud/receipt"
)

// The names of the ids in a receipt. They never change, because receipts are kept.
const (
	projectID      = "project"
	organisationID = "organisation"
	personID       = "person"
	repositoryID   = "repository"
	linkID         = "link"
	// pairID is both ends of a link, as the rights name it: the project first.
	pairID = "pair"
)

// Actions are the changes of projects that leave a receipt. The store is opened with them.
//
// A receipt holds ids only. So whoever does one again gets the project or the repository
// without its name or address, and an admin has to give it anew.
func Actions() []change.Action {
	return []change.Action{
		{Name: string(access.ProjectCreate), Object: projectID, Apply: adds(ontology.PartOf, ontology.Project, projectID, organisationID)},
		{Name: string(access.MemberAdd), Object: pairID, Apply: adds(ontology.ProjectMember, "", personID, projectID)},
		{Name: string(access.MemberRemove), Object: pairID, Restricts: true, Apply: ends(ontology.ProjectMember, personID, projectID)},
		{Name: string(access.ProjectAdminAppoint), Object: pairID, Apply: adds(ontology.ProjectAdmin, "", personID, projectID)},
		{Name: string(access.ProjectAdminRemove), Object: pairID, Restricts: true, Apply: ends(ontology.ProjectAdmin, personID, projectID)},
		{Name: string(access.RepositoryAdd), Object: pairID, Apply: adds(ontology.Includes, ontology.Repository, projectID, repositoryID)},
		{Name: string(access.RepositoryRemove), Object: pairID, Restricts: true, Apply: ends(ontology.Includes, projectID, repositoryID)},
	}
}

// nodes is what a transaction has beside change.Things.
type nodes interface{ AddMissingNode(n graph.Node) error }

func pair(kind ontology.Kind, from, to string, c *receipt.Change) graph.Pair {
	return graph.Pair{Kind: string(kind), From: c.IDs[from], To: c.IDs[to]}
}

// adds makes a link, and before it the thing of the kind made, if there is one. That is a
// project or a repository, whose id has the same name as its kind.
func adds(kind, made ontology.Kind, from, to string) func(change.Things, *receipt.Change) error {
	return func(t change.Things, c *receipt.Change) error {
		if made != "" {
			on, ok := t.(nodes)
			if !ok {
				return errors.New("this transaction cannot add a project or a repository")
			}
			if err := on.AddMissingNode(graph.Node{ID: c.IDs[string(made)], Kind: string(made)}); err != nil {
				return err
			}
		}
		return t.AddLink(c.IDs[linkID], pair(kind, from, to, c))
	}
}

func ends(kind ontology.Kind, from, to string) func(change.Things, *receipt.Change) error {
	return func(t change.Things, c *receipt.Change) error { return t.EndLink(pair(kind, from, to, c)) }
}
