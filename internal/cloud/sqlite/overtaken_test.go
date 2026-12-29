package sqlite

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/arafathusayn/herdsman/internal/cloud/decision"
	"github.com/arafathusayn/herdsman/internal/cloud/graph"
	"github.com/arafathusayn/herdsman/internal/cloud/projects"
	"github.com/arafathusayn/herdsman/sdk/cloud"
)

// overtaken is a store where something else happens as soon as a change is kept.
type overtaken struct {
	projects.Store
	next func()
}

func (o overtaken) Change(ctx context.Context, restricts bool, fn func(context.Context, projects.Tx) error) error {
	err := o.Store.Change(ctx, restricts, fn)
	if err == nil {
		o.next()
	}
	return err
}

// An admin loses the role right behind their order. The order was done, and nobody may hear
// that it was refused. The same order once more goes by the rights of that moment.
func TestAnOrderIsAnsweredThoughTheRoleIsGoneBehindIt(t *testing.T) {
	path := t.TempDir()
	_, err := Init(t.Context(), path, officeOptions(&siteClock{func() time.Time { return at(1) }}))
	must(t, err)
	o, ctx := openOffice(t, path), t.Context()
	admin := o.Who(signInFirst(t, o.World, "first"))
	old, err := o.Create(ctx, admin, cloud.NewOperation(), "Old")
	must(t, err)
	organisation, err := o.s.Organisation(ctx)
	must(t, err)
	role := graph.Pair{Kind: "platform_admin_of", From: admin.Person(), To: organisation}
	options := o.Projects.Options
	options.Store = overtaken{options.Store, func() {
		must(t, o.s.write(ctx, true, func(tx changeTx) error { return tx.EndLink(role) }))
	}}
	late, err := projects.New(ctx, options)
	must(t, err)
	for name, order := range map[string]func(p *projects.Projects, operation string) (projects.Listed, error){
		"New": func(p *projects.Projects, op string) (projects.Listed, error) { return p.Create(ctx, admin, op, "New") },
		"Older": func(p *projects.Projects, op string) (projects.Listed, error) {
			return p.Rename(ctx, admin, op, old.ID, "Older")
		},
	} {
		op := cloud.NewOperation()
		got, err := order(late, op)
		if err != nil || got.Name != name || got.ID == "" {
			t.Errorf("%s: %+v, %v", name, got, err)
		}
		if _, err := order(o.Projects, op); !errors.Is(err, decision.ErrDenied) {
			t.Errorf("%s once more, without the role: %v", name, err)
		}
		must(t, o.s.write(ctx, false, func(tx changeTx) error { return tx.AddLink("link_"+name, role) }))
		if again, err := order(o.Projects, op); err != nil || again.Name != name || again.ID == "" {
			t.Errorf("%s once more, with the role: %+v, %v", name, again, err)
		}
	}
}
