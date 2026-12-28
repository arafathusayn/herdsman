package gate

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"testing"

	"github.com/arafathusayn/herdsman/internal/inbox"
)

// A busy route's agents cannot be read, so the go is held with exit 3 as for
// any failed list, but the line says why and that a retry is fine: nothing was
// recorded, and the retry consumes the go. Another failure says nothing of a
// retry.
func TestGateSaysThatTheRouteWasBusy(t *testing.T) {
	r := newRig(t)
	b, err := os.ReadFile(r.c.Proof)
	if err != nil {
		t.Fatal(err)
	}
	var old map[string]any
	if err := json.Unmarshal(b, &old); err != nil {
		t.Fatal(err)
	}
	r.c.Write(filepath.Join(r.c.Dir, "state", "owner.json"), `{"owner":"daemon","epoch":"e1","contract":2,"protocol":1,"adopted_from":null}`+"\n")
	rule, exe := filepath.Join(r.c.Base, "ignore-rule"), inbox.RunningExecutable()
	r.c.WriteJSON(r.c.Proof, map[string]any{"version": 2, "inbox": r.c.Dir, "policy_verified": true,
		"rules": []any{map[string]any{"path": rule, "sha256": sum(t, rule)}}, "binary": map[string]any{"path": exe, "sha256": sum(t, exe)},
		"boundary": old["boundary"], "probes": []any{}})
	r.gojson("b1", 600, nil)

	var listErr error
	r.inventory = inbox.ListedInventory{List: func(context.Context) ([]inbox.Unknown, error) { return nil, listErr }}
	human := "^" + regexp.QuoteMeta(inbox.HumanLine)

	listErr = fmt.Errorf("%w: another write is running", inbox.ErrRouteBusy)
	match(t, "a busy route", human+` .*route was busy.*retry.* rc=3$`, r.consume("b1"))
	listErr = errors.New("the daemon does not answer")
	match(t, "another failure", human+` rc=3$`, r.consume("b1"))
	if exists(r.consumed("b1")) || exists(filepath.Join(r.c.Dir, "state", "boundary-tainted")) {
		t.Error("a held go was recorded")
	}
	listErr = nil
	match(t, "the retry", `^CONSUME b1.*rc=0`, r.consume("b1"))
}
