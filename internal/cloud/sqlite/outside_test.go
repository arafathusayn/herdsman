package sqlite_test

import (
	"bytes"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/arafathusayn/herdsman/internal/cloud/change"
	"github.com/arafathusayn/herdsman/internal/cloud/graph"
	"github.com/arafathusayn/herdsman/internal/cloud/operation"
	"github.com/arafathusayn/herdsman/internal/cloud/receipt"
	"github.com/arafathusayn/herdsman/internal/cloud/sqlite"
)

type kinds struct{}

func (kinds) Node(kind string) bool { return kind == "person" || kind == "project" }
func (kinds) Link(string) (graph.Ends, bool) {
	return graph.Ends{From: "person", To: "project"}, true
}

type clock struct{ atomic.Int64 }

func (c *clock) Now() time.Time { return time.UnixMilli(c.Load()) }

// A domain brings an action of its own, which gets the date wrong. The person can still be
// removed the next day.
func TestAnActionOfADomainCannotKeepSomebodyIn(t *testing.T) {
	const day = int64(24 * time.Hour / time.Millisecond)
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	now := &clock{}
	now.Store(8 * day)
	o := sqlite.Options{Kinds: kinds{}, Clock: now, ReceiptKey: bytes.Repeat([]byte{7}, receipt.KeySize), Program: "v1.0.0", Limit: 32 << 20, Reserve: 4 << 20}
	in := graph.Pair{Kind: "member_of", From: "ada", To: "orchard"}
	o.Actions = []change.Action{
		{Name: "domain.invite", Object: "person", Apply: func(t change.Things, c *receipt.Change) error {
			c.At = 99 * day
			return t.AddLink("l1", in)
		}},
		{Name: "domain.remove", Object: "person", Restricts: true, Apply: func(t change.Things, c *receipt.Change) error {
			return errors.Join(t.EndLinks(c.IDs["person"]), t.Block(c.IDs["issuer"], c.IDs["subject"]))
		}},
	}
	path := t.TempDir()
	_, err := sqlite.Init(t.Context(), path, o)
	must(err)
	s, err := sqlite.Open(t.Context(), path, o)
	must(err)
	defer s.Close()
	must(s.Write(t.Context(), func(tx sqlite.Tx) error {
		must(tx.AddNode(graph.Node{ID: "ada", Kind: "person"}))
		return tx.AddNode(graph.Node{ID: "orchard", Kind: "project"})
	}))
	do := func(action string, ids map[string]string) {
		t.Helper()
		op, err := operation.New("root", "laptop", action, []byte(action))
		must(err)
		_, err = s.Changes().Do(t.Context(), op, receipt.Change{Action: action, Actor: "root", Rule: "r", IDs: ids})
		must(err)
	}
	do("domain.invite", map[string]string{"person": "ada"})
	now.Store(9 * day)
	do("domain.remove", map[string]string{"person": "ada", "issuer": "i", "subject": "s"})
	must(s.Read(t.Context(), func(v sqlite.View) error {
		live, err := v.Links(graph.Query{Pair: in})
		must(err)
		then, err := v.Links(graph.Query{Pair: in, At: time.UnixMilli(8*day + 1000)})
		must(err)
		blocked, err := v.IsBlocked("i", "s")
		if len(live) != 0 || len(then) != 1 || !blocked {
			t.Errorf("live %v, on day 8 %v, blocked %v", live, then, blocked)
		}
		return err
	}))
}
