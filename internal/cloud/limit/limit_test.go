package limit

import (
	"strconv"
	"testing"
	"time"
)

func TestOneCallerDoesNotHoldUpAnother(t *testing.T) {
	now := time.Unix(1000, 0)
	l := New(3, 2, func() time.Time { return now })
	for i := range 5 {
		if got := l.Take("ann"); got != (i < 3) {
			t.Error("call", i, got)
		}
	}
	if !l.Take("ben") {
		t.Error("ben waits for ann")
	}
	now = now.Add(time.Second)
	for i := range 3 {
		if got := l.Take("ann"); got != (i < 2) {
			t.Error("a second later", i, got)
		}
	}
	now = now.Add(-time.Hour) // A clock that goes back gives nobody more, and takes nothing.
	if l.Take("ann") {
		t.Error("a call after the clock went back")
	}
}

// Somebody with very many addresses fills no memory, and those who are known go on.
func TestVeryManyCallers(t *testing.T) {
	now := time.Unix(1000, 0)
	l := New(3, 1, func() time.Time { return now })
	l.Take("ann")
	for i := range 2 * mostCallers {
		l.Take(strconv.Itoa(i))
	}
	if len(l.callers) > mostCallers+1 {
		t.Error(len(l.callers), "callers are remembered")
	}
	if l.Take("one more") {
		t.Error("the new ones have no limit")
	}
	if !l.Take("ann") {
		t.Error("somebody who was there before waits")
	}
	now = now.Add(time.Minute)
	if !l.Take("one more") || len(l.callers) > 2 {
		t.Error("they are not forgotten:", len(l.callers))
	}
}

// The callers who are not known are many, and the ones without a name are one. Neither takes
// anything from the other, whoever comes first.
func TestAReservedCallerSharesWithNobody(t *testing.T) {
	const own = "no name"
	flood := func(l *Limit) {
		for i := range 2 * mostCallers {
			l.Take(strconv.Itoa(i))
		}
		if l.Take("one more") {
			t.Fatal("the new ones have a count of their own, so this shows nothing")
		}
	}
	empty := func(l *Limit) {
		for i := range 5 {
			if got := l.Take(own); got != (i < 3) {
				t.Error("without a name, call", i, got)
			}
		}
	}
	now := time.Unix(1000, 0)
	for name, first := range map[string]func(*Limit){"it comes last": flood, "it was idle and full again": func(l *Limit) {
		empty(l)
		now = now.Add(time.Minute)
		flood(l)
	}} {
		l := New(3, 1, func() time.Time { return now })
		l.Reserve(own)
		first(l)
		if len(l.callers) > mostCallers+1 {
			t.Error(name, len(l.callers), "callers are remembered")
		}
		empty(l)
	}
	l := New(3, 1, func() time.Time { return now })
	l.Reserve(own)
	empty(l)
	for i := range mostCallers - 1 {
		l.Take(strconv.Itoa(i))
	}
	for i := range 5 {
		if got := l.Take("new " + strconv.Itoa(i)); got != (i < 3) {
			t.Error("behind the one without a name, new caller", i, got)
		}
	}
}
