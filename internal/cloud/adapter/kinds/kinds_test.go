package kinds

import (
	"testing"

	"github.com/arafathusayn/herdsman/internal/cloud/graph"
	"github.com/arafathusayn/herdsman/internal/cloud/ontology"
)

func TestTheStoreGetsTheKindsOfTheOntology(t *testing.T) {
	registry := ontology.Builtin()
	k := Of(registry)
	for _, kind := range registry.Nodes() {
		if !k.Node(string(kind)) {
			t.Error("no node", kind)
		}
	}
	if len(registry.Nodes()) == 0 || len(registry.Links()) == 0 {
		t.Fatal("the registry is empty")
	}
	for _, kind := range registry.Links() {
		want, _ := registry.Link(kind)
		if got, ok := k.Link(string(kind)); !ok || got != (graph.Ends{From: string(want.From), To: string(want.To), OneFrom: want.OneFrom, OneTo: want.OneTo}) {
			t.Errorf("%s: %+v, want %+v", kind, got, want)
		}
	}
	if got, _ := k.Link("platform_admin_of"); got != (graph.Ends{From: "person", To: "organisation", OneFrom: true}) {
		t.Errorf("%+v", got)
	}
	if got, _ := k.Link("holds"); got != (graph.Ends{From: "person", To: "account", OneTo: true}) {
		t.Errorf("%+v", got)
	}
	if _, ok := k.Link("eats"); ok || k.Node("dragon") {
		t.Error("an unknown kind is known")
	}
}
