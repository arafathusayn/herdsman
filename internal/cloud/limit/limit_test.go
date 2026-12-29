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
