// Package kinds gives the store the kinds of things and links that the ontology has.
package kinds

import (
	"slices"

	"github.com/arafathusayn/herdsman/internal/cloud/graph"
	"github.com/arafathusayn/herdsman/internal/cloud/ontology"
)

type kinds struct{ registry *ontology.Registry }

// Of implements graph.Kinds with a registry.
func Of(r *ontology.Registry) graph.Kinds { return kinds{r} }

func (k kinds) Node(kind string) bool {
	return slices.Contains(k.registry.Nodes(), ontology.Kind(kind))
}

func (k kinds) Link(kind string) (graph.Ends, bool) {
	l, ok := k.registry.Link(ontology.Kind(kind))
	return graph.Ends{From: string(l.From), To: string(l.To), OneFrom: l.OneFrom, OneTo: l.OneTo}, ok
}
