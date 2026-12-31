package outbox

import (
	"errors"
	"maps"
	"reflect"
	"slices"
	"sync"

	"github.com/arafathusayn/herdsman/internal/daemon/store"
	"github.com/arafathusayn/herdsman/internal/usage"
)

var errBehind = errors.New("usage: the queue could not follow the settings yet")

// Changes are what the queues of all organisations still have to follow. An event that did
// not fit settings in between is not sent, also when the last ones would allow it again. The
// zero value is ready to use.
type Changes struct {
	mu   sync.Mutex
	last map[string]usage.Rules
	owed map[string]usage.Restriction
	// list has the organisations of the last settings, and kept those that all settings
	// since the last Follow had. Any other queue is removed, and only the database knows
	// whether there is one. nil is for no such settings.
	list, kept []string
}

// Outbox returns the outbox of an organisation that takes nothing while its queue owes a
// change or its removal, or the next Follow would measure new events by settings of before.
func (c *Changes) Outbox(db store.Conn, org string) *Outbox {
	return &Outbox{db: db, org: org, behind: func() bool {
		c.mu.Lock()
		defer c.mu.Unlock()
		return c.owed[org].Owed() || c.kept != nil && !slices.Contains(c.kept, org)
	}}
}

// Add notes the rules of the organisations that get reports, and the names of all that are
// in the settings. Any other one is removed. One with a name and no rules keeps its queue,
// because reporting is only switched off. A nil list is for no settings at all, which
// remove nobody.
func (c *Changes) Add(rules map[string]usage.Rules, list []string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.last == nil {
		c.last, c.owed = map[string]usage.Rules{}, map[string]usage.Restriction{}
	}
	if list != nil {
		slices.Sort(list)
		if c.list == nil || !slices.Equal(c.list, list) {
			if c.kept == nil {
				c.kept = list
			}
			c.kept = slices.DeleteFunc(slices.Clone(c.kept), func(org string) bool { return !slices.Contains(list, org) })
			c.list = list
		}
		maps.DeleteFunc(c.last, func(org string, _ usage.Rules) bool { return !slices.Contains(list, org) })
	}
	for org, r := range rules {
		last, met := c.last[org]
		if !met || !reflect.DeepEqual(last, r) {
			owed := c.owed[org]
			owed.Add(r)
			c.last[org], c.owed[org] = r, owed
		}
	}
}

// Follow makes all queues fit what they owe, and returns the organisations that owed
// anything. It is all or nothing, because an account can go from one to another. What fails
// is still owed.
func (c *Changes) Follow(db store.Conn) (changed []string, err error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.kept == nil && len(c.owed) == 0 {
		return nil, nil
	}
	owed := maps.Clone(c.owed)
	err = db.Tx(func(tx store.Conn) error {
		if c.kept != nil {
			queued, err := store.UsageOutboxOrgs(tx)
			if err != nil {
				return err
			}
			for _, org := range queued {
				if !slices.Contains(c.kept, org) {
					all := owed[org]
					all.Retire()
					owed[org] = all
				}
			}
		}
		for _, org := range slices.Sorted(maps.Keys(owed)) {
			if err := New(tx, org).Follow(owed[org].Rules()); err != nil {
				return err
			}
		}
		return nil
	})
	if err == nil {
		c.kept = nil
		clear(c.owed)
	}
	return slices.Sorted(maps.Keys(owed)), err
}
