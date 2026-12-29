package receipt

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"testing"
)

var key = bytes.Repeat([]byte{1}, KeySize)

func asked(operation string) *Request {
	return &Request{Person: "root", Computer: "laptop", ID: operation, Digest: bytes.Repeat([]byte{3}, 32)}
}

func chain(t *testing.T, n int) []Receipt {
	t.Helper()
	var rs []Receipt
	var last Head
	for i := range n {
		r, err := Seal(key, "cloud_1", last, Change{Action: "link.end", Actor: "root", Rule: "r", IDs: map[string]string{"from": "ada", "to": "x"}, Request: asked("o1"), At: int64(i)})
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
		"another action":  func(rs []Receipt) []Receipt { rs[1].Action = "link.add"; return rs },
		"another person":  func(rs []Receipt) []Receipt { rs[1].IDs["from"] = "bob"; return rs },
		"one more mark":   func(rs []Receipt) []Receipt { rs[3].Marks = []Mark{{"clickup", "c1"}}; return rs },
		"another request": func(rs []Receipt) []Receipt { rs[2].Request = asked("o2"); return rs },
		"another digest":  func(rs []Receipt) []Receipt { rs[2].Request.Digest[31]++; return rs },
		"no request":      func(rs []Receipt) []Receipt { rs[2].Request = nil; return rs },
		"no version":      func(rs []Receipt) []Receipt { rs[2].Version = 0; return rs },
		"another time":    func(rs []Receipt) []Receipt { rs[3].At++; return rs },
		"one left out":    func(rs []Receipt) []Receipt { return append(rs[:1], rs[2:]...) },
		"another order":   func(rs []Receipt) []Receipt { rs[1], rs[2] = rs[2], rs[1]; return rs },
		"one twice":       func(rs []Receipt) []Receipt { return append(rs, rs[3]) },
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

// What an older program wrote is checked for as long as an installation has it. So these
// files never change. A new form of the receipts gets a new version and a file of its own.
func TestReceiptsOfEveryVersion(t *testing.T) {
	begin := Change{Action: "installation.begin", Actor: "cloud_1", Rule: "installation.begin", IDs: map[string]string{"epoch": "epoch_1"}, At: 1}
	purge := Change{Action: "person.purge", Actor: "root", Rule: "r", IDs: map[string]string{"person": "ada"}, Request: asked("o1"), Marks: []Mark{{"clickup", "c1"}, {"linear", "l1"}}, At: 2}
	for name, version := range map[string]int{"without-version": 0, "version-1": 1} {
		text, err := os.ReadFile("testdata/" + name + ".jsonl")
		if err != nil {
			t.Fatal(err)
		}
		var rs []Receipt
		for line := range bytes.Lines(text) {
			var r Receipt
			if err := json.Unmarshal(line, &r); err != nil || r.Version != version {
				t.Fatalf("%s: version %d, %v", name, r.Version, err)
			}
			rs = append(rs, r)
		}
		if _, err := Check(key, "cloud_1", Head{}, rs); err != nil || len(rs) < 2 {
			t.Errorf("%s: %d receipts, %v", name, len(rs), err)
		}
		if version != Version {
			continue
		}
		var again []byte
		var last Head
		for _, c := range []Change{begin, purge} {
			r, err := Seal(key, "cloud_1", last, c)
			if err != nil {
				t.Fatal(err)
			}
			line, err := json.Marshal(r)
			if err != nil {
				t.Fatal(err)
			}
			again, last = append(append(again, line...), '\n'), r.Head()
		}
		if !bytes.Equal(again, text) {
			t.Errorf("receipts are written in another form:\n%s\nwant\n%s", again, text)
		}
	}
}

func TestAReceiptOfANewerProgram(t *testing.T) {
	rs := chain(t, 1)
	rs[0].Version = Version + 1
	if _, err := Check(key, "cloud_1", Head{}, rs); !errors.Is(err, ErrNewer) || errors.Is(err, ErrBroken) {
		t.Error(err)
	}
	rs[0].Version = -1
	if _, err := Check(key, "cloud_1", Head{}, rs); !errors.Is(err, ErrBroken) {
		t.Error(err)
	}
}

func TestARequestHoldsNoText(t *testing.T) {
	for name, spoil := range map[string]func(*Request){
		"an email":             func(r *Request) { r.Person = "ada@example.org" },
		"a name":               func(r *Request) { r.Computer = "laptop of Ada" },
		"no id":                func(r *Request) { r.ID = "" },
		"a text as the digest": func(r *Request) { r.Digest = []byte("buy milk") },
	} {
		r := asked("o1")
		spoil(r)
		if _, err := Seal(key, "cloud_1", Head{}, Change{Action: "a", Actor: "root", Rule: "r", Request: r}); err == nil {
			t.Errorf("%s was taken", name)
		}
	}
}
