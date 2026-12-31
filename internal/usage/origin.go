package usage

import (
	"bytes"
	"cmp"
	"encoding/json"
	"maps"
	"slices"
)

// Origin says where a copy of an event comes from. Copies with one ID from two origins wait
// side by side, because a doubt about one says nothing about the other. It is for this
// machine only.
type Origin struct {
	Session      SessionKey
	Conversation string // the digest of the one that a limit was read in, and else empty
	// By is the end of the number that named the account, in nanoseconds since 1970.
	By int64
	// Replaced says that another reading of this origin gave its place to it.
	Replaced bool
}

// key is what two copies of one origin have in common.
func (o Origin) key() Origin { return Origin{Session: o.Session, Conversation: o.Conversation} }

// over is e in the place of an older copy of its origin. The same report was sure from the
// first number on that named its account.
func (e Event) over(old Event) Event {
	if e.Time.Equal(old.Time) && alike(e.Attributes, old.Attributes) && slices.Equal(e.To, old.To) {
		e.Origin = old.Origin
	} else {
		e.Origin.Replaced = true
	}
	return e
}

// alike compares them as an address gets them: a number has another type once it was in a file.
func alike(a, b map[string]any) bool {
	one, failed := json.Marshal(a)
	other, err := json.Marshal(b)
	return failed == nil && err == nil && bytes.Equal(one, other)
}

// doubt says that a conversation used an account up to a moment. A limit of another account
// that was named then or later is not sure.
type doubt struct {
	about string // the account, as in Event.About
	at    int64  // as Origin.By
}

// doubts are those of each conversation. One without a conversation takes back all of its
// session.
type doubts map[Origin][]doubt

// add keeps two of a conversation: the earliest, and the earliest of another account, for
// the limits of the first one.
func (d doubts) add(o Origin, more ...doubt) {
	all := slices.Concat(d[o], more)
	slices.SortStableFunc(all, func(a, b doubt) int { return cmp.Compare(a.at, b.at) })
	second := slices.IndexFunc(all, func(x doubt) bool { return x.about != all[0].about })
	if d[o] = all[:1]; second > 0 {
		d[o] = []doubt{all[0], all[second]}
	}
}

// retire takes back all of a session.
func (d doubts) retire(id SessionKey) {
	maps.DeleteFunc(d, func(o Origin, _ []doubt) bool { return o.Session == id })
	d[Origin{Session: id}] = nil
}

func (d doubts) hit(e Event) bool {
	if _, all := d[Origin{Session: e.Origin.Session}]; all {
		return true
	}
	return slices.ContainsFunc(d[e.Origin.key()], func(x doubt) bool { return x.at <= e.Origin.By && !slices.Contains(e.About, x.about) })
}
