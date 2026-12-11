package web

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

// The message list reads each envelope once: ack validation compares the
// checksum against the bytes already read, not a second read of cur/.
func TestChannelReadsEachEnvelopeOnce(t *testing.T) {
	root := newInbox(t)
	// Deliver a second message so two files are read.
	writeFile(t, filepath.Join(root, "boss", "cur", "m000000000004.md"), envelopeJSON("m000000000004", "front", "boss", "brief", ""))
	var opens []string
	prev := beforeEnvelopeRead
	beforeEnvelopeRead = func(p string) { opens = append(opens, p) }
	t.Cleanup(func() { beforeEnvelopeRead = prev })
	_ = readChannel(root, time.Now())
	count := map[string]int{}
	for _, p := range opens {
		count[p]++
	}
	for _, p := range opens {
		if filepath.Base(filepath.Dir(p)) != "cur" || !isEnvelope(p) {
			continue
		}
		if count[p] != 1 {
			t.Errorf("%s opened %d times", p, count[p])
		}
	}
}

func isEnvelope(p string) bool {
	return filepath.Ext(p) == ".md" && filepath.Base(filepath.Dir(filepath.Dir(p))) != "ids"
}

// A tampered cur file still voids its ack, since the checksum it holds no
// longer matches the envelope the list read.
func TestTamperedEnvelopeVoidsItsAck(t *testing.T) {
	root := newInbox(t)
	if ch := readChannel(root, time.Now()); !ch.Messages[0].Acked {
		t.Fatalf("ack lost before the tamper: %+v", ch.Messages[0])
	}
	p := filepath.Join(root, "boss", "cur", "m000000000001.md")
	orig, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	writeFile(t, p, string(orig)+"\n")
	if ch := readChannel(root, time.Now()); ch.Messages[0].Acked || ch.Messages[0].State != "cur" {
		t.Fatalf("a tampered envelope kept its ack: %+v", ch.Messages[0])
	}
}
