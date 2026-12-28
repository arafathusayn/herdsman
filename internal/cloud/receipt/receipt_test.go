package receipt

import (
	"bytes"
	"context"
	"errors"
	"testing"
)

var key = bytes.Repeat([]byte{1}, KeySize)

func chain(t *testing.T, n int) []Receipt {
	t.Helper()
	var rs []Receipt
	var last Head
	for i := range n {
		r, err := Seal(key, "cloud_1", last, Change{Action: "link.end", Actor: "root", Rule: "r", IDs: map[string]string{"from": "ada", "to": "x"}, At: int64(i)})
		if err != nil {
			t.Fatal(err)
		}
		rs, last = append(rs, r), r.Head()
	}
	return rs
}

func TestAChainShowsEveryChange(t *testing.T) {
	if end, err := Check(key, "cloud_1", Head{}, chain(t, 4)); err != nil || end.Number != 4 {
		t.Fatalf("%+v, %v", end, err)
	}
	for name, spoil := range map[string]func([]Receipt) []Receipt{
		"another action": func(rs []Receipt) []Receipt { rs[1].Action = "link.add"; return rs },
		"another person": func(rs []Receipt) []Receipt { rs[1].IDs["from"] = "bob"; return rs },
		"one more mark":  func(rs []Receipt) []Receipt { rs[3].Marks = []Mark{{"clickup", "c1"}}; return rs },
		"another time":   func(rs []Receipt) []Receipt { rs[3].At++; return rs },
		"one left out":   func(rs []Receipt) []Receipt { return append(rs[:1], rs[2:]...) },
		"another order":  func(rs []Receipt) []Receipt { rs[1], rs[2] = rs[2], rs[1]; return rs },
		"one twice":      func(rs []Receipt) []Receipt { return append(rs, rs[3]) },
	} {
		if _, err := Check(key, "cloud_1", Head{}, spoil(chain(t, 4))); !errors.Is(err, ErrBroken) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if _, err := Check(key, "cloud_2", Head{}, chain(t, 1)); !errors.Is(err, ErrBroken) {
		t.Errorf("another installation: %v", err)
	}
	if _, err := Check(bytes.Repeat([]byte{2}, KeySize), "cloud_1", Head{}, chain(t, 1)); !errors.Is(err, ErrBroken) {
		t.Errorf("another key: %v", err)
	}
	if _, err := Seal(key[1:], "cloud_1", Head{}, Change{}); err == nil {
		t.Error("a short key was taken")
	}
}

type ledger struct{ waiting []Receipt }

func (l *ledger) Waiting(context.Context) ([]Receipt, error) {
	return l.waiting[:min(2, len(l.waiting))], nil
}

func (l *ledger) Safe(_ context.Context, number int64) error {
	for len(l.waiting) > 0 && l.waiting[0].Number <= number {
		l.waiting = l.waiting[1:]
	}
	return nil
}

type archive struct {
	Archive
	stored int64
	room   int64
}

func (a *archive) Append(_ context.Context, rs []Receipt) error {
	if last := rs[len(rs)-1].Number; last > a.room {
		return errors.New("the disk is away")
	}
	a.stored = rs[len(rs)-1].Number
	return nil
}

func TestAReceiptIsSafeOnlyInTheArchive(t *testing.T) {
	l, a := &ledger{chain(t, 5)}, &archive{room: 3}
	if err := Deliver(t.Context(), l, a); err == nil || len(l.waiting) != 3 || a.stored != 2 {
		t.Errorf("%d wait, %d stored, %v", len(l.waiting), a.stored, err)
	}
	a.room = 9
	if err := Deliver(t.Context(), l, a); err != nil || len(l.waiting) != 0 || a.stored != 5 {
		t.Errorf("%d wait, %d stored, %v", len(l.waiting), a.stored, err)
	}
}
