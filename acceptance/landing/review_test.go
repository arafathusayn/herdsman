//go:build acceptance

package landing

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/arafathusayn/herdsman/acceptance/internal/modelcheck"
	"github.com/arafathusayn/herdsman/internal/landing"
	"github.com/arafathusayn/herdsman/internal/landing/ghtest"
	landinggithub "github.com/arafathusayn/herdsman/internal/landing/github"
	"github.com/arafathusayn/herdsman/internal/policy"
)

type reviewFixture struct {
	root  string
	repo  string
	headA string
	headB string
	treeA string
	treeB string
}

func reviewWrite(t *testing.T, path, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

func reviewGit(t *testing.T, dir string, args ...string) string {
	t.Helper()
	all := append([]string{"-C", dir, "-c", "user.name=t", "-c", "user.email=t@example.invalid"}, args...)
	out, err := exec.Command("git", all...).CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func reviewGitExit(t *testing.T, dir string, args ...string) int {
	t.Helper()
	all := append([]string{"-C", dir, "-c", "user.name=t", "-c", "user.email=t@example.invalid"}, args...)
	err := exec.Command("git", all...).Run()
	if err == nil {
		return 0
	}
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		return exit.ExitCode()
	}
	t.Fatalf("git %v: %v", args, err)
	return -1
}

func newReviewFixture(t *testing.T) reviewFixture {
	t.Helper()
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	repoDir := filepath.Join(root, "repo")
	if err := os.MkdirAll(repoDir, 0o755); err != nil {
		t.Fatal(err)
	}
	reviewGit(t, repoDir, "init", "-q")
	reviewWrite(t, filepath.Join(repoDir, "a.txt"), "line\n")
	reviewGit(t, repoDir, "add", "a.txt")
	reviewGit(t, repoDir, "commit", "-q", "-m", "base")
	headA := reviewGit(t, repoDir, "rev-parse", "HEAD")
	treeA := reviewGit(t, repoDir, "rev-parse", "HEAD^{tree}")
	reviewWrite(t, filepath.Join(repoDir, "a.txt"), "line   \n")
	reviewGit(t, repoDir, "add", "a.txt")
	reviewGit(t, repoDir, "commit", "-q", "-m", "whitespace")
	headB := reviewGit(t, repoDir, "rev-parse", "HEAD")
	treeB := reviewGit(t, repoDir, "rev-parse", "HEAD^{tree}")
	if headA == headB {
		t.Fatalf("whitespace commit did not move the head: %s", headA)
	}
	if treeA == treeB {
		t.Fatalf("whitespace commit did not change the tree: %s", treeA)
	}
	if len(headA) != 40 || len(headB) != 40 {
		t.Fatalf("heads are not full commit ids: %q %q", headA, headB)
	}
	if code := reviewGitExit(t, repoDir, "diff", "--quiet", "-w", headA, headB); code != 0 {
		t.Fatalf("git diff -w headA headB exit = %d, want 0", code)
	}
	if code := reviewGitExit(t, repoDir, "diff", "--quiet", headA, headB); code != 1 {
		t.Fatalf("git diff headA headB exit = %d, want 1", code)
	}
	reviewGit(t, repoDir, "reset", "-q", "--hard", headA)
	if got := reviewGit(t, repoDir, "rev-parse", "HEAD"); got != headA {
		t.Fatalf("HEAD after reset = %s, want %s", got, headA)
	}
	return reviewFixture{root: root, repo: repoDir, headA: headA, headB: headB, treeA: treeA, treeB: treeB}
}

func reviewInitial(state modelcheck.State) modelcheck.Vars {
	vars := modelcheck.Vars{
		"policyReview": "required",
		"waiver":       "none",
		"checks":       "missing",
		"contract":     "exact",
		"reviewed":     "no",
		"head":         "headA",
		"pin":          "headA",
		"treeDigest":   "dA",
		"reviewDigest": "",
		"puts":         "0",
		"effect":       "none",
	}
	if state == "reviewed" {
		vars["reviewed"] = "yes"
		vars["reviewDigest"] = "dA"
	}
	return vars
}

func reviewWith(in modelcheck.Vars, overrides map[string]string) modelcheck.Vars {
	out := make(modelcheck.Vars, len(in)+len(overrides))
	for key, value := range in {
		out[key] = value
	}
	for key, value := range overrides {
		out[key] = value
	}
	return out
}

func reviewUpdate(overrides map[string]string) modelcheck.Update {
	return func(in modelcheck.Vars) modelcheck.Vars {
		return reviewWith(in, overrides)
	}
}

func reviewBindUpdate(in modelcheck.Vars) modelcheck.Vars {
	out := reviewWith(in, map[string]string{"reviewed": "yes", "effect": "none"})
	out["reviewDigest"] = out["treeDigest"]
	out["pin"] = out["head"]
	return out
}

func reviewFlipUpdate(in modelcheck.Vars) modelcheck.Vars {
	out := reviewWith(in, map[string]string{"effect": "none"})
	if out["head"] == "headA" {
		out["head"] = "headB"
	} else {
		out["head"] = "headA"
	}
	if out["treeDigest"] == "dA" {
		out["treeDigest"] = "dB"
	} else {
		out["treeDigest"] = "dA"
	}
	return out
}

func reviewMismatchUpdate(in modelcheck.Vars) modelcheck.Vars {
	out := reviewWith(in, map[string]string{"puts": "0", "effect": "none"})
	if out["head"] == "headA" {
		out["head"] = "headB"
	} else {
		out["head"] = "headA"
	}
	return out
}

func reviewIgnored() map[modelcheck.State]map[modelcheck.Event]bool {
	// Terminal states need no entries because Explore skips their events.
	return map[modelcheck.State]map[modelcheck.Event]bool{
		// candidate: review and unreviewed land attempts are next; merge and reviewed-only land paths need a review first.
		"candidate": {
			"LandWaiver": true, "LandChecks": true, "LandDelegated": true, "LandAllowed": true,
			"LandPinned": true, "LandStaleDigest": true, "MergePinMatch": true,
			"MergePinMismatch": true, "MergeBaseRetarget": true, "MergeRefuse": true,
		},
		// reviewed: review already ran; landing refusals and whitespace edits remain, but merge needs a landing state.
		"reviewed": {
			"Review": true, "LandUnreviewedRequired": true, "LandUnreviewedOptional": true,
			"LandPinned": true, "LandStaleDigest": true, "MergePinMatch": true,
			"MergePinMismatch": true, "MergeBaseRetarget": true, "MergeRefuse": true,
		},
		// stale: a whitespace edit invalidated review; only pinned landing and stale refusal apply, merge needs a landing state.
		"stale": {
			"Review": true, "LandUnreviewedRequired": true, "LandUnreviewedOptional": true,
			"LandWaiver": true, "LandChecks": true, "LandDelegated": true, "LandAllowed": true,
			"MergePinMatch": true, "MergePinMismatch": true, "MergeBaseRetarget": true,
			"MergeRefuse": true,
		},
		// landing: policy and pin checks passed; only a merge outcome may follow, not another review or land check.
		"landing": {
			"Review": true, "EditWhitespace": true, "LandUnreviewedRequired": true,
			"LandUnreviewedOptional": true, "LandWaiver": true, "LandChecks": true,
			"LandDelegated": true, "LandAllowed": true, "LandPinned": true,
			"LandStaleDigest": true,
		},
	}
}

func reviewMachine() modelcheck.Machine {
	states := []modelcheck.State{
		"candidate", "reviewed", "stale", "policyRefused", "landing",
		"waiverRefused", "checksMissing", "delegatedRefused", "staleRefused",
		"headMovedRefused", "merged", "needsPerson", "failed",
	}
	events := []modelcheck.Event{
		"Review", "EditWhitespace", "LandUnreviewedRequired", "LandUnreviewedOptional",
		"LandWaiver", "LandChecks", "LandDelegated", "LandAllowed", "LandPinned",
		"LandStaleDigest", "MergePinMatch", "MergePinMismatch", "MergeBaseRetarget",
		"MergeRefuse",
	}
	transitions := []modelcheck.Transition{
		{Name: "Review", From: "candidate", To: "reviewed", On: "Review", Update: reviewBindUpdate},
		{Name: "CandidateEditWhitespace", From: "candidate", To: "candidate", On: "EditWhitespace",
			Update: reviewUpdate(map[string]string{"head": "headB", "pin": "headB", "treeDigest": "dB", "effect": "none"})},
		{Name: "ReviewStaleWhitespace", From: "reviewed", To: "stale", On: "EditWhitespace", Update: reviewFlipUpdate},
		{Name: "StaleEditWhitespace", From: "stale", To: "stale", On: "EditWhitespace", Update: reviewUpdate(map[string]string{"effect": "none"})},
		{Name: "LandUnreviewedRequired", From: "candidate", To: "policyRefused", On: "LandUnreviewedRequired",
			Update: reviewUpdate(map[string]string{"policyReview": "required", "reviewed": "no", "puts": "0", "effect": "none"})},
		{Name: "LandUnreviewedOptional", From: "candidate", To: "landing", On: "LandUnreviewedOptional",
			Update: func(in modelcheck.Vars) modelcheck.Vars {
				out := reviewWith(in, map[string]string{"policyReview": "optional", "reviewed": "no", "puts": "0", "effect": "none"})
				out["pin"] = out["head"]
				return out
			}},
		{Name: "LandWaiver", From: "reviewed", To: "waiverRefused", On: "LandWaiver",
			Update: reviewUpdate(map[string]string{"policyReview": "required", "waiver": "given", "puts": "0", "effect": "none"})},
		{Name: "LandChecks", From: "reviewed", To: "checksMissing", On: "LandChecks",
			Update: reviewUpdate(map[string]string{"checks": "missing", "puts": "0", "effect": "none"})},
		{Name: "LandDelegated", From: "reviewed", To: "delegatedRefused", On: "LandDelegated",
			Update: reviewUpdate(map[string]string{"contract": "delegated", "puts": "0", "effect": "none"})},
		{Name: "LandAllowed", From: "reviewed", To: "landing", On: "LandAllowed",
			Update: func(in modelcheck.Vars) modelcheck.Vars {
				out := reviewWith(in, map[string]string{"reviewed": "yes", "checks": "passed", "contract": "exact", "puts": "0", "effect": "none"})
				out["pin"] = out["head"]
				return out
			}},
		{Name: "LandPinned", From: "stale", To: "headMovedRefused", On: "LandPinned",
			Update: reviewUpdate(map[string]string{"puts": "0", "effect": "none"})},
		{Name: "LandStaleDigest", From: "stale", To: "staleRefused", On: "LandStaleDigest",
			Update: reviewUpdate(map[string]string{"puts": "0", "effect": "none"})},
		{Name: "MergePinMatch", From: "landing", To: "merged", On: "MergePinMatch",
			Update: reviewUpdate(map[string]string{"puts": "1", "effect": "put"})},
		{Name: "MergePinMismatch", From: "landing", To: "headMovedRefused", On: "MergePinMismatch", Update: reviewMismatchUpdate},
		{Name: "MergeBaseRetarget", From: "landing", To: "needsPerson", On: "MergeBaseRetarget",
			Update: reviewUpdate(map[string]string{"puts": "1", "effect": "put"})},
		{Name: "MergeRefuse", From: "landing", To: "failed", On: "MergeRefuse",
			Update: reviewUpdate(map[string]string{"puts": "1", "effect": "put"})},
		{Name: "AssertLandingSendsNothing", From: "landing", To: "landing", On: "MergePinMatch",
			Guard: func(vars modelcheck.Vars) bool { return vars["puts"] != "0" }, Forbidden: true},
		{Name: "AssertStaleDigestDiffers", From: "stale", To: "stale", On: "EditWhitespace",
			Guard: func(vars modelcheck.Vars) bool { return vars["treeDigest"] == vars["reviewDigest"] }, Forbidden: true},
		{Name: "AssertReviewedDigestPresent", From: "reviewed", To: "reviewed", On: "EditWhitespace",
			Guard: func(vars modelcheck.Vars) bool { return vars["reviewDigest"] == "" }, Forbidden: true},
		{Name: "AssertCandidateSendsNothing", From: "candidate", To: "candidate", On: "EditWhitespace",
			Guard: func(vars modelcheck.Vars) bool { return vars["puts"] != "0" }, Forbidden: true},
	}
	return modelcheck.Machine{
		Name:        "review-policy-and-head-pin",
		States:      states,
		Initial:     []modelcheck.Config{{State: "candidate", Vars: reviewInitial("candidate")}, {State: "reviewed", Vars: reviewInitial("reviewed")}},
		Events:      events,
		Transitions: transitions,
		Terminal: map[modelcheck.State]bool{
			"policyRefused": true, "waiverRefused": true, "checksMissing": true,
			"delegatedRefused": true, "staleRefused": true, "headMovedRefused": true,
			"merged": true, "needsPerson": true, "failed": true,
		},
		Ignored: reviewIgnored(),
		ModelOnly: map[string]string{
			"Review":          "No production review-evidence producer exists and no production review artifact is wired to Landing.Reviewed; review recording is a model-only policy abstraction. Update sets reviewed=yes, reviewDigest=treeDigest and pin=head; the reviewed Initial replays the real policy and pin checks. Event Review is used only by this ModelOnly transition.",
			"LandStaleDigest": "No production producer computes or compares a review tree or head digest; production enforces full-head pinning and CheckLanding bool refusals only, so stale-digest refusal is model-only desired policy. Event LandStaleDigest is used only by this ModelOnly transition.",
		},
		Invariants: []modelcheck.Invariant{
			{Name: "UnreviewedNeverLands", Check: func(state modelcheck.State, vars modelcheck.Vars) error {
				if state == "landing" && vars["reviewed"] != "yes" && vars["policyReview"] != "optional" {
					return errors.New("landing without a review under required policy")
				}
				return nil
			}},
			{Name: "PinMismatchRefusedNoPUT", Check: func(state modelcheck.State, vars modelcheck.Vars) error {
				if state == "headMovedRefused" && vars["puts"] != "0" {
					return fmt.Errorf("puts = %s", vars["puts"])
				}
				return nil
			}},
			{Name: "UnreviewedRequiredRefused", Check: func(state modelcheck.State, vars modelcheck.Vars) error {
				if state == "policyRefused" && (vars["reviewed"] != "no" || vars["policyReview"] != "required") {
					return fmt.Errorf("reviewed = %s, policy = %s", vars["reviewed"], vars["policyReview"])
				}
				return nil
			}},
			{Name: "WaiverRefusedUnderRequiredReview", Check: func(state modelcheck.State, vars modelcheck.Vars) error {
				if state == "waiverRefused" && (vars["waiver"] != "given" || vars["policyReview"] != "required") {
					return fmt.Errorf("waiver = %s, policy = %s", vars["waiver"], vars["policyReview"])
				}
				return nil
			}},
			{Name: "MissingCheckRefused", Check: func(state modelcheck.State, vars modelcheck.Vars) error {
				if state == "checksMissing" && vars["checks"] != "missing" {
					return fmt.Errorf("checks = %s", vars["checks"])
				}
				return nil
			}},
			{Name: "DelegatedRefusedUnderExact", Check: func(state modelcheck.State, vars modelcheck.Vars) error {
				if state == "delegatedRefused" && vars["contract"] != "delegated" {
					return fmt.Errorf("contract = %s", vars["contract"])
				}
				return nil
			}},
			{Name: "MergedUsesPinnedHead", Check: func(state modelcheck.State, vars modelcheck.Vars) error {
				if state == "merged" && vars["head"] != vars["pin"] {
					return fmt.Errorf("head = %s, pin = %s", vars["head"], vars["pin"])
				}
				return nil
			}},
			{Name: "AtMostOnceLanding", Check: func(state modelcheck.State, vars modelcheck.Vars) error {
				if vars["puts"] != "0" && vars["puts"] != "1" {
					return fmt.Errorf("puts = %s", vars["puts"])
				}
				return nil
			}},
			{Name: "ReviewBindsFullHeadAndTreeDigest", ModelOnly: true, Check: func(state modelcheck.State, vars modelcheck.Vars) error {
				if state == "reviewed" && (vars["reviewDigest"] != vars["treeDigest"] || vars["pin"] != vars["head"]) {
					return fmt.Errorf("reviewDigest = %s, treeDigest = %s, pin = %s, head = %s", vars["reviewDigest"], vars["treeDigest"], vars["pin"], vars["head"])
				}
				return nil
			}},
			{Name: "WhitespaceEditChangesTreeDigest", ModelOnly: true, Check: func(state modelcheck.State, vars modelcheck.Vars) error {
				if state == "stale" && vars["treeDigest"] == vars["reviewDigest"] {
					return errors.New("stale review still matches the tree digest")
				}
				return nil
			}},
			{Name: "StaleSelfLoopKeepsCurrentDigest", ModelOnly: true, Check: func(state modelcheck.State, vars modelcheck.Vars) error {
				if state == "stale" && (vars["treeDigest"] == vars["reviewDigest"] || vars["head"] == vars["pin"]) {
					return fmt.Errorf("treeDigest = %s, reviewDigest = %s, head = %s, pin = %s", vars["treeDigest"], vars["reviewDigest"], vars["head"], vars["pin"])
				}
				return nil
			}},
			{Name: "StaleReviewNeverLands", ModelOnly: true, Check: func(state modelcheck.State, vars modelcheck.Vars) error {
				if state == "staleRefused" && vars["treeDigest"] == vars["reviewDigest"] {
					return errors.New("stale review was not refused")
				}
				return nil
			}},
			{Name: "StaleDigestBlocksLanding", ModelOnly: true, Check: func(state modelcheck.State, vars modelcheck.Vars) error {
				if state == "staleRefused" && (vars["puts"] != "0" || vars["treeDigest"] == vars["reviewDigest"]) {
					return fmt.Errorf("puts = %s, treeDigest = %s, reviewDigest = %s", vars["puts"], vars["treeDigest"], vars["reviewDigest"])
				}
				return nil
			}},
		},
	}
}

type reviewDriver struct {
	fixture    reviewFixture
	fake       *ghtest.Fake
	backend    *landinggithub.Backend
	state      modelcheck.State
	vars       modelcheck.Vars
	headSymbol string
	pinSymbol  string
	treeSymbol string
	headActual string
	pinActual  string
}

func (d *reviewDriver) Reset(t *testing.T, c modelcheck.Config) {
	t.Helper()
	fixture := newReviewFixture(t)
	fake := ghtest.New(t, repo)
	fake.AddPR(ghtest.PR{Number: 7, HeadRef: "feat/x", HeadSHA: fixture.headA, BaseRef: "main", MergeableState: "clean"})
	backend, err := landinggithub.New(repo, landinggithub.Options{
		Bin: fake.Bin(), CallTimeout: 3 * time.Second, PollInterval: time.Millisecond, PollTimeout: 100 * time.Millisecond,
	})
	if err != nil {
		t.Fatal(err)
	}
	d.fixture = fixture
	d.fake = fake
	d.backend = backend
	switch c.State {
	case "candidate", "reviewed":
	default:
		t.Fatalf("review driver initial state = %q, want candidate or reviewed", c.State)
	}
	d.state = c.State
	d.vars = reviewInitial(c.State)
	d.headSymbol = "headA"
	d.pinSymbol = "headA"
	d.treeSymbol = "dA"
	d.headActual = fixture.headA
	d.pinActual = fixture.headA
}

func (d *reviewDriver) Supports(ev modelcheck.Event) bool {
	switch ev {
	case "EditWhitespace", "LandUnreviewedRequired", "LandUnreviewedOptional",
		"LandWaiver", "LandChecks", "LandDelegated", "LandAllowed", "LandPinned",
		"MergePinMatch", "MergePinMismatch", "MergeBaseRetarget", "MergeRefuse":
		return true
	}
	return false
}

func (d *reviewDriver) moveHead(t *testing.T, actual, symbol, tree string) {
	t.Helper()
	reviewGit(t, d.fixture.repo, "reset", "-q", "--hard", actual)
	d.fake.PushHead(7, actual)
	d.headActual = actual
	d.headSymbol = symbol
	d.treeSymbol = tree
}

func (d *reviewDriver) Apply(t *testing.T, ev modelcheck.Event, effect string) {
	t.Helper()
	switch ev {
	case "EditWhitespace":
		d.applyEditWhitespace(t)
		return
	case "LandUnreviewedRequired", "LandUnreviewedOptional", "LandWaiver", "LandChecks", "LandDelegated", "LandAllowed":
		d.applyPolicy(t, ev)
		return
	}

	switch ev {
	case "LandPinned":
		d.fake.PushHead(7, d.headActual)
		result, _, puts, merges := d.merge(t, d.pinActual)
		if result.State != landing.MergeHeadMoved || puts != 0 || merges != 0 {
			t.Fatalf("LandPinned: state = %s, puts = %d, merges = %d", result.State, puts, merges)
		}
		d.state = "headMovedRefused"
		d.vars = reviewWith(d.vars, map[string]string{"puts": "0", "effect": "none"})
	case "MergePinMatch":
		d.fake.PushHead(7, d.pinActual)
		result, _, puts, merges := d.merge(t, d.pinActual)
		if result.State != landing.MergeMerged || puts != 1 || merges != 1 {
			t.Fatalf("MergePinMatch: state = %s, puts = %d, merges = %d", result.State, puts, merges)
		}
		d.state = "merged"
		d.vars = reviewWith(d.vars, map[string]string{"puts": "1", "effect": "put"})
	case "MergePinMismatch":
		if d.headSymbol == "headA" {
			d.moveHead(t, d.fixture.headB, "headB", "dB")
		} else {
			d.moveHead(t, d.fixture.headA, "headA", "dA")
		}
		d.vars = reviewWith(d.vars, map[string]string{"head": d.headSymbol, "puts": "0", "effect": "none"})
		result, _, puts, merges := d.merge(t, d.pinActual)
		if result.State != landing.MergeHeadMoved || puts != 0 || merges != 0 {
			t.Fatalf("MergePinMismatch: state = %s, puts = %d, merges = %d", result.State, puts, merges)
		}
		d.state = "headMovedRefused"
	case "MergeBaseRetarget":
		d.fake.PushHead(7, d.pinActual)
		d.fake.Inject(ghtest.Fault{Method: "PUT", Path: mergeCall, Apply: true, Before: func() {
			d.fake.Retarget(7, "release")
		}})
		result, _, puts, _ := d.merge(t, d.pinActual)
		if result.State != landing.MergeNeedsPerson || puts != 1 {
			t.Fatalf("MergeBaseRetarget: state = %s, puts = %d", result.State, puts)
		}
		d.state = "needsPerson"
		d.vars = reviewWith(d.vars, map[string]string{"puts": "1", "effect": "put"})
	case "MergeRefuse":
		d.fake.PushHead(7, d.pinActual)
		d.fake.Inject(ghtest.Fault{Method: "PUT", Path: mergeCall, Status: 400, Body: `{"status":"failed","message":"refused"}`})
		result, _, puts, merges := d.merge(t, d.pinActual)
		if result.State != landing.MergeFailed || puts != 1 || merges != 0 {
			t.Fatalf("MergeRefuse: state = %s, puts = %d, merges = %d", result.State, puts, merges)
		}
		d.state = "failed"
		d.vars = reviewWith(d.vars, map[string]string{"puts": "1", "effect": "put"})
	default:
		t.Fatalf("review driver has no scenario for %q", ev)
	}
}

func (d *reviewDriver) applyEditWhitespace(t *testing.T) {
	t.Helper()
	switch d.state {
	case "candidate":
		d.moveHead(t, d.fixture.headB, "headB", "dB")
		d.pinSymbol = "headB"
		d.pinActual = d.fixture.headB
		d.vars = reviewWith(d.vars, map[string]string{"head": "headB", "pin": "headB", "treeDigest": "dB", "effect": "none"})
	case "reviewed":
		d.moveHead(t, d.fixture.headB, "headB", "dB")
		d.vars = reviewWith(d.vars, map[string]string{"head": "headB", "treeDigest": "dB", "effect": "none"})
		d.state = "stale"
	case "stale":
		if got := reviewGit(t, d.fixture.repo, "rev-parse", "HEAD"); got != d.headActual {
			t.Fatalf("stale self-loop moved HEAD to %s, want %s", got, d.headActual)
		}
		d.vars = reviewWith(d.vars, map[string]string{"effect": "none"})
	default:
		t.Fatalf("EditWhitespace from state %q", d.state)
	}
}

func (d *reviewDriver) applyPolicy(t *testing.T, ev modelcheck.Event) {
	t.Helper()
	var err error
	var refusal *policy.Refusal
	switch ev {
	case "LandUnreviewedRequired":
		err = policy.Policy{Review: policy.ReviewRequired}.CheckLanding(policy.Landing{
			Contract: policy.LandingExact, Reviewed: false,
		})
		if !errors.As(err, &refusal) || refusal.Reason != policy.ReasonReview {
			t.Fatalf("LandUnreviewedRequired refusal = %v", err)
		}
		d.state = "policyRefused"
		d.vars = reviewWith(d.vars, map[string]string{"policyReview": "required", "reviewed": "no", "puts": "0", "effect": "none"})
	case "LandUnreviewedOptional":
		err = policy.Policy{Review: policy.ReviewOptional}.CheckLanding(policy.Landing{
			Contract: policy.LandingExact, Reviewed: false,
		})
		if err != nil {
			t.Fatalf("LandUnreviewedOptional: %v", err)
		}
		d.state = "landing"
		d.vars = reviewWith(d.vars, map[string]string{"policyReview": "optional", "reviewed": "no", "puts": "0", "effect": "none"})
		d.vars["pin"] = d.vars["head"]
	case "LandWaiver":
		err = policy.Policy{Review: policy.ReviewRequired}.CheckLanding(policy.Landing{
			Contract: policy.LandingExact, Reviewed: true, Waiver: "urgent",
		})
		if !errors.As(err, &refusal) || refusal.Reason != policy.ReasonReview {
			t.Fatalf("LandWaiver refusal = %v", err)
		}
		d.state = "waiverRefused"
		d.vars = reviewWith(d.vars, map[string]string{"policyReview": "required", "waiver": "given", "puts": "0", "effect": "none"})
	case "LandChecks":
		err = policy.Policy{Review: policy.ReviewRequired, RequiredChecks: []string{"test"}}.CheckLanding(policy.Landing{
			Contract: policy.LandingExact, Reviewed: true, Checks: map[string]bool{},
		})
		if !errors.As(err, &refusal) || refusal.Reason != policy.ReasonChecks || !slices.Equal(refusal.Missing, []string{"test"}) {
			t.Fatalf("LandChecks refusal = %v", err)
		}
		d.state = "checksMissing"
		d.vars = reviewWith(d.vars, map[string]string{"checks": "missing", "puts": "0", "effect": "none"})
	case "LandDelegated":
		err = policy.Policy{}.CheckLanding(policy.Landing{Contract: policy.LandingDelegated, Reviewed: true})
		if !errors.As(err, &refusal) || refusal.Reason != policy.ReasonLanding {
			t.Fatalf("LandDelegated refusal = %v", err)
		}
		d.state = "delegatedRefused"
		d.vars = reviewWith(d.vars, map[string]string{"contract": "delegated", "puts": "0", "effect": "none"})
	case "LandAllowed":
		err = policy.Policy{Review: policy.ReviewRequired, RequiredChecks: []string{"test"}}.CheckLanding(policy.Landing{
			Contract: policy.LandingExact, Reviewed: true, Checks: map[string]bool{"test": true},
		})
		if err != nil {
			t.Fatalf("LandAllowed: %v", err)
		}
		d.state = "landing"
		d.vars = reviewWith(d.vars, map[string]string{"reviewed": "yes", "checks": "passed", "contract": "exact", "puts": "0", "effect": "none"})
		d.vars["pin"] = d.vars["head"]
	default:
		t.Fatalf("review driver policy event %q", ev)
	}
}

func (d *reviewDriver) merge(t *testing.T, pin string) (landing.MergeResult, error, int, int) {
	t.Helper()
	result, err := d.backend.Merge(context.Background(), landing.MergeRequest{
		Number: 7, Head: pin, Base: "main", Method: "squash", Title: "feat: x (#7)", Message: "body",
	})
	if err != nil {
		t.Fatalf("Merge: %v", err)
	}
	return result, err, d.fake.Count("PUT", mergeCall), d.fake.Merges(7)
}

func (d *reviewDriver) Observe(t *testing.T) modelcheck.Observation {
	t.Helper()
	vars := reviewWith(d.vars, nil)
	vars["puts"] = strconv.Itoa(d.fake.Count("PUT", mergeCall))
	if d.state == "merged" && d.fake.Merges(7) != 1 {
		t.Fatalf("merged state has %d live merges, want 1", d.fake.Merges(7))
	}
	return modelcheck.Observation{Config: modelcheck.Config{State: d.state, Vars: vars}}
}

func checkReviewPolicy(t *testing.T) {
	t.Helper()
	var refusal *policy.Refusal
	required := policy.Policy{Review: policy.ReviewRequired}
	err := required.CheckLanding(policy.Landing{Contract: policy.LandingExact, Reviewed: false})
	if !errors.As(err, &refusal) || refusal.Reason != policy.ReasonReview {
		t.Fatalf("unreviewed required = %v", err)
	}
	err = required.CheckLanding(policy.Landing{Contract: policy.LandingExact, Reviewed: true, Waiver: "urgent"})
	if !errors.As(err, &refusal) || refusal.Reason != policy.ReasonReview {
		t.Fatalf("waived required = %v", err)
	}
	withChecks := policy.Policy{Review: policy.ReviewRequired, RequiredChecks: []string{"test"}}
	err = withChecks.CheckLanding(policy.Landing{Contract: policy.LandingExact, Reviewed: true, Checks: map[string]bool{}})
	if !errors.As(err, &refusal) || refusal.Reason != policy.ReasonChecks || !slices.Equal(refusal.Missing, []string{"test"}) {
		t.Fatalf("missing check = %v", err)
	}
	err = withChecks.CheckLanding(policy.Landing{Contract: policy.LandingExact, Reviewed: true, Checks: map[string]bool{"test": false}})
	if !errors.As(err, &refusal) || refusal.Reason != policy.ReasonChecks {
		t.Fatalf("failed check = %v", err)
	}
	if err := withChecks.CheckLanding(policy.Landing{Contract: policy.LandingExact, Reviewed: true, Checks: map[string]bool{"test": true}}); err != nil {
		t.Fatalf("passed check = %v", err)
	}
	if err := required.CheckLanding(policy.Landing{Contract: policy.LandingExact, Reviewed: true, Checks: map[string]bool{"test": true}}); err != nil {
		t.Fatalf("required no checks = %v", err)
	}
	err = policy.Policy{}.CheckLanding(policy.Landing{Contract: policy.LandingDelegated, Reviewed: true})
	if !errors.As(err, &refusal) || refusal.Reason != policy.ReasonLanding {
		t.Fatalf("delegated = %v", err)
	}
}

func checkReviewPin(t *testing.T) {
	t.Helper()
	fixture := newReviewFixture(t)
	fake := ghtest.New(t, repo)
	fake.AddPR(ghtest.PR{Number: 7, HeadRef: "feat/x", HeadSHA: fixture.headB, BaseRef: "main", MergeableState: "clean"})
	backend, err := landinggithub.New(repo, landinggithub.Options{
		Bin: fake.Bin(), CallTimeout: 3 * time.Second, PollInterval: time.Millisecond, PollTimeout: 100 * time.Millisecond,
	})
	if err != nil {
		t.Fatal(err)
	}
	result, err := backend.Merge(context.Background(), landing.MergeRequest{
		Number: 7, Head: fixture.headA, Base: "main", Method: "squash",
	})
	if err != nil {
		t.Fatal(err)
	}
	if result.State != landing.MergeHeadMoved {
		t.Fatalf("moved head state = %s, want head_moved", result.State)
	}
	if merges := fake.Merges(7); merges != 0 {
		t.Fatalf("moved head merged %d times", merges)
	}
	if puts := fake.Count("PUT", mergeCall); puts != 0 {
		t.Fatalf("moved head sent %d PUT calls", puts)
	}

	shortFake := ghtest.New(t, repo)
	shortFake.AddPR(ghtest.PR{Number: 7, HeadRef: "feat/x", HeadSHA: fixture.headA, BaseRef: "main", MergeableState: "clean"})
	shortBackend, err := landinggithub.New(repo, landinggithub.Options{
		Bin: shortFake.Bin(), CallTimeout: 3 * time.Second, PollInterval: time.Millisecond, PollTimeout: 100 * time.Millisecond,
	})
	if err != nil {
		t.Fatal(err)
	}
	_, err = shortBackend.Merge(context.Background(), landing.MergeRequest{
		Number: 7, Head: fixture.headA[:7], Base: "main", Method: "squash",
	})
	if err == nil {
		t.Fatal("Merge accepted a short head")
	}
	if calls := len(shortFake.Calls()); calls != 0 {
		t.Fatalf("short head made %d calls", calls)
	}
}

// This is not the merge-stale-review gate. It covers the policy rules and the
// head pin, but nothing in production yet decides whether a review still covers
// a candidate, so the stale review itself exists only in the model. The gate's
// test, TestWhitespaceEditInvalidatesReview, stays unwritten and its gate fails
// until that decision exists and can be driven here.
func TestReviewPolicyAndHeadPin(t *testing.T) {
	t.Run("whitespace commit", func(t *testing.T) {
		_ = newReviewFixture(t)
	})
	t.Run("policy", checkReviewPolicy)
	t.Run("head pin", checkReviewPin)
	t.Run("modelcheck", func(t *testing.T) {
		modelcheck.Conform(t, reviewMachine(), &reviewDriver{})
	})
}
