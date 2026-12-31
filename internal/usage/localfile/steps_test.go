package localfile

import (
	"github.com/arafathusayn/herdsman/internal/daemon/store"
	"github.com/arafathusayn/herdsman/internal/usage"
)

func (s steps) Save(records []usage.Record, keep func(usage.Handover) bool) error {
	for _, r := range records {
		for _, e := range r.Events {
			s.r.sees(e)
		}
	}
	return s.step("save", func() error { return s.Memory.Save(records, keep) })
}

func keep(m usage.Memory, state *usage.State, h usage.Handover) error {
	return m.Save([]usage.Record{{State: state, Handover: h}}, nil)
}

// settings are those of the daemon, with this organisation and another one.
func (r *rig) settings() (rules map[string]usage.Rules, list []string) {
	if rules = map[string]usage.Rules{}; r.how != "missing" && r.how != "removed" {
		rules[org] = r.rules
	}
	if r.how == "missing" {
		return rules, nil
	}
	if list = []string{"other"}; r.how != "removed" {
		list = append(list, org)
	}
	return rules, list
}

// use changes the settings as the daemon does: first the tracker, and then the queues.
func (r *rig) use(rules usage.Rules) error {
	r.rules = rules
	r.changes.Add(r.settings())
	return r.apply()
}

// apply is what the daemon does at each heartbeat until it succeeds. With the file it does
// what has to come with it: the tracker is there also for a pause after a start, and what
// has to be deleted is known then.
func (r *rig) apply() error {
	r.refuse("DELETE", r.fail["queue"] != nil)
	if r.dead {
		return errDead
	}
	tracker := r.tracker
	if tracker == nil {
		tracker = r.newTracker()
	}
	if r.purge = r.purge || r.how == "removed"; r.purge {
		r.purge = tracker.Purge() != nil
	}
	if r.how == "removed" && !r.purge {
		tracker.Close()
		r.tracker = nil
		_, err := r.changes.Follow(r.account)
		return err
	}
	if !r.present() {
		tracker.Pause()
	}
	if r.how != "missing" {
		if err := tracker.Use(r.rules); err != nil {
			return err
		}
	}
	if _, err := r.changes.Follow(r.account); err != nil {
		return err
	}
	if r.present() {
		if tracker.Open(); r.tracker == nil {
			if err := tracker.Drain(); err != nil {
				return err
			}
		}
	}
	r.tracker = tracker
	return nil
}

// signOut is a sign-out by hand. forget is the part of it that waits for a message that is
// under way.
func (r *rig) signOut() {
	r.t.Helper()
	r.must(store.SignOutUsage(r.account, org))
	r.person = ""
	r.forget()
}

func (r *rig) forget() {
	r.purge = true
	if r.tracker != nil && !r.dead {
		r.purge = r.tracker.Purge() != nil
	}
}

// present says whether the organisation gets reports now, and from somebody.
func (r *rig) present() bool { return r.how == "" && r.person != "" && !r.ended }

func (r *rig) foundLoss() bool {
	r.t.Helper()
	since, err := r.memory.Lost()
	r.must(err)
	if since.IsZero() {
		return false
	}
	// The next loss has to be seen too.
	var all usage.Part
	ids, err := r.memory.Sessions()
	r.must(err)
	for _, id := range ids {
		state, _, err := r.memory.Load(id)
		r.must(err)
		all.States = append(all.States, state)
	}
	all.Waiting, _, err = r.memory.Pending(0, usage.MaxWaiting)
	r.must(err)
	r.memory.Memory = usage.Left(all)
	return true
}
