package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"testing"

	daemonv1 "github.com/arafathusayn/herdsman/sdk/daemon/v1"
	"github.com/arafathusayn/herdsman/sdk/rpc"
)

// usageDaemon answers as the daemon does.
type usageDaemon struct {
	status *daemonv1.UsageServiceStatusResponse
	pages  []*daemonv1.UsageServiceShowResponse
	set    []*daemonv1.UsageServiceSetPersonalRequest
	err    error
}

func (d *usageDaemon) Status(_ context.Context, r *daemonv1.UsageServiceStatusRequest) (*daemonv1.UsageServiceStatusResponse, error) {
	if d.err != nil {
		return nil, d.err
	}
	got := &daemonv1.UsageServiceStatusResponse{Enabled: d.status.GetEnabled(), Problem: d.status.GetProblem(), NotCounted: d.status.GetNotCounted(), NoNumbersYet: d.status.GetNoNumbersYet(), CountsMissingSince: d.status.GetCountsMissingSince()}
	for _, o := range d.status.GetOrgs() {
		if r.GetOrg() == "" || r.GetOrg() == o.GetOrg() {
			got.Orgs = append(got.Orgs, o)
		}
	}
	return got, nil
}

func (d *usageDaemon) Show(_ context.Context, r *daemonv1.UsageServiceShowRequest) (*daemonv1.UsageServiceShowResponse, error) {
	if d.err != nil {
		return nil, d.err
	}
	return d.pages[len(r.GetPage())], nil
}

func (d *usageDaemon) SetPersonal(_ context.Context, r *daemonv1.UsageServiceSetPersonalRequest) (*daemonv1.UsageServiceSetPersonalResponse, error) {
	d.set = append(d.set, r)
	return &daemonv1.UsageServiceSetPersonalResponse{Orgs: []string{"acme"}}, d.err
}

// usageCall runs the command. With an answer it is a person at a terminal.
func usageCall(t *testing.T, d *usageDaemon, answer string, args ...string) (code int, stdout, stderr string) {
	t.Helper()
	dial, terminal := dialUsage, approvalTerminal
	defer func() { dialUsage, approvalTerminal = dial, terminal }()
	dialUsage = func() (daemonv1.UsageService, func(), error) { return d, func() {}, nil }
	approvalTerminal = func(_ io.Reader, out io.Writer) (io.Writer, bool) { return out, answer != "" }
	var out, errs bytes.Buffer
	code = runUsage(args, strings.NewReader(answer+"\n"), &out, &errs)
	return code, out.String(), errs.String()
}

func acmeUsage(address *daemonv1.UsageAddressStatus) *daemonv1.UsageOrgStatus {
	return &daemonv1.UsageOrgStatus{Revision: "r1", Org: "acme", SignIn: "signed_in", Email: "ada@example.org", Services: []string{"claude", "codex"}, Addresses: []*daemonv1.UsageAddressStatus{address},
		Limits: []*daemonv1.UsageLimitReading{{Service: "claude", Plan: "team", Limit: "five_hour", UsedPercent: 41.5, ResetsAt: 1_800_000_000, ObservedAt: 1_799_990_000}}}
}

func TestUsageStatusSaysWhatIsInTheWay(t *testing.T) {
	inUsualFolder(t)
	good := &daemonv1.UsageAddressStatus{Address: "https://a.example", LastSuccess: 1_800_000_000}
	bad := &daemonv1.UsageAddressStatus{Address: "https://a.example", Waiting: 7, Problem: "it is broken", Advice: "repair it", Refused: 2, LastRefusal: "too old"}
	for name, c := range map[string]struct {
		status *daemonv1.UsageServiceStatusResponse
		code   int
		says   []string
	}{
		"off":           {&daemonv1.UsageServiceStatusResponse{}, 0, []string{"not reported"}},
		"off, set up":   {&daemonv1.UsageServiceStatusResponse{Orgs: []*daemonv1.UsageOrgStatus{{Org: "acme", SignIn: "signed_out"}}}, 0, []string{"not reported"}},
		"works":         {&daemonv1.UsageServiceStatusResponse{Enabled: true, Orgs: []*daemonv1.UsageOrgStatus{acmeUsage(good)}}, 0, []string{"is on", "ada@example.org", "0 waiting", "claude team five_hour: 41.5%", "Your own account: no service"}},
		"broken":        {&daemonv1.UsageServiceStatusResponse{Enabled: true, Orgs: []*daemonv1.UsageOrgStatus{acmeUsage(bad)}}, 1, []string{"7 waiting", "it is broken", "repair it", "2 reports", "too old"}},
		"the port":      {&daemonv1.UsageServiceStatusResponse{Enabled: true, Problem: "the port is taken", Orgs: []*daemonv1.UsageOrgStatus{acmeUsage(good)}}, 1, []string{"the port is taken"}},
		"signed out":    {&daemonv1.UsageServiceStatusResponse{Enabled: true, Orgs: []*daemonv1.UsageOrgStatus{{Org: "acme", SignIn: "signed_out"}}}, 1, []string{"herdsman auth login --org acme", "no address"}},
		"nothing setup": {&daemonv1.UsageServiceStatusResponse{Enabled: true}, 1, []string{"herdsman auth setup"}},
	} {
		code, out, errs := usageCall(t, &usageDaemon{status: c.status}, "", "status")
		if code != c.code || errs != "" {
			t.Errorf("%s: %d, %s", name, code, errs)
		}
		for _, want := range c.says {
			if !strings.Contains(out, want) {
				t.Errorf("%s: no %q in:\n%s", name, want, out)
			}
		}
		inJSON, out, _ := usageCall(t, &usageDaemon{status: c.status}, "", "status", "--json")
		var got struct {
			Enabled *bool
			Orgs    []struct {
				Org, Email string
				Addresses  []struct{ Address, Problem string }
			}
		}
		if err := json.Unmarshal([]byte(out), &got); err != nil || inJSON != c.code || got.Enabled == nil || got.Orgs == nil || len(got.Orgs) != len(c.status.GetOrgs()) {
			t.Errorf("%s: %d, %v, %s", name, inJSON, err, out)
		}
	}
	if code, _, errs := usageCall(t, &usageDaemon{err: errors.New("no daemon")}, "", "status"); code != 1 || !strings.Contains(errs, "no daemon") {
		t.Errorf("%d, %s", code, errs)
	}
	older := rpc.Errorf(rpc.Unimplemented, "no such procedure: x")
	if code, _, errs := usageCall(t, &usageDaemon{err: older}, "", "status"); code != 1 || !strings.Contains(errs, " daemon status") || strings.Contains(errs, "no such procedure") {
		t.Errorf("%d, %s", code, errs)
	}
}

func TestUsageStatusSaysThatTheQueueIsFull(t *testing.T) {
	address := &daemonv1.UsageAddressStatus{Address: "https://a.example", Waiting: 9_999}
	d := &usageDaemon{status: &daemonv1.UsageServiceStatusResponse{Enabled: true, Orgs: []*daemonv1.UsageOrgStatus{acmeUsage(address)}}}
	for _, full := range []bool{false, true} {
		address.Full = full
		if code, out, _ := usageCall(t, d, "", "status"); code != 0 || strings.Contains(out, "While the queue is full, a new report takes the place of the oldest one that waits.\n") != full {
			t.Errorf("full is %v: %d, %s", full, code, out)
		}
		if _, out, _ := usageCall(t, d, "", "status", "--json"); !strings.Contains(out, fmt.Sprintf(`"full":%v`, full)) {
			t.Error(out)
		}
	}
}

func TestUsageStatusAsksForANewYes(t *testing.T) {
	acme := acmeUsage(&daemonv1.UsageAddressStatus{Address: "https://a.example"})
	acme.Personal, acme.PersonalUnconfirmed = []string{"claude"}, []string{"claude"}
	d := &usageDaemon{status: &daemonv1.UsageServiceStatusResponse{Enabled: true, Orgs: []*daemonv1.UsageOrgStatus{acme}}}
	if code, out, _ := usageCall(t, d, "", "status"); code != 0 || !strings.Contains(out, "herdsman usage personal on claude --org acme") {
		t.Errorf("%d, %s", code, out)
	}
	if _, out, _ := usageCall(t, d, "", "status", "--json"); !strings.Contains(out, `"personal_unconfirmed":["claude"]`) {
		t.Error(out)
	}
	acme.SignIn = "signed_out" // The next sign-in comes first.
	if _, out, _ := usageCall(t, d, "", "status"); strings.Contains(out, "personal on") {
		t.Error(out)
	}
}

func TestUsageShowPrintsEveryPage(t *testing.T) {
	report := func(facts string) *daemonv1.UsageReport {
		return &daemonv1.UsageReport{Org: "acme", Address: "https://a.example", Name: "herdsman.usage.limit", Time: "2026-01-02T03:00:00Z", AttributesJson: facts}
	}
	d := &usageDaemon{pages: []*daemonv1.UsageServiceShowResponse{
		{Reports: []*daemonv1.UsageReport{report(`{"limit.used_percent":42.5}`)}, NextPage: "x"},
		{Reports: []*daemonv1.UsageReport{report(`{"limit.used_percent":43}`)}},
	}}
	code, out, errs := usageCall(t, d, "", "show")
	if code != 0 || !strings.Contains(out, `{"limit.used_percent":42.5}`) || !strings.Contains(out, `{"limit.used_percent":43}`) || !strings.Contains(out, "https://a.example") {
		t.Errorf("%d, %s, %s", code, out, errs)
	}
	code, out, _ = usageCall(t, d, "", "show", "--json")
	lines := strings.Split(strings.TrimSpace(out), "\n")
	if code != 0 || len(lines) != 2 || lines[0] != `{"org":"acme","address":"https://a.example","name":"herdsman.usage.limit","time":"2026-01-02T03:00:00Z","attributes":{"limit.used_percent":42.5}}` {
		t.Errorf("%d, %s", code, out)
	}
	none := &usageDaemon{pages: []*daemonv1.UsageServiceShowResponse{{}}}
	if code, out, _ := usageCall(t, none, "", "show"); code != 0 || !strings.Contains(out, "Nothing waits") {
		t.Errorf("%d, %s", code, out)
	}
	if code, out, _ := usageCall(t, none, "", "show", "--json"); code != 0 || out != "" {
		t.Errorf("%d, %s", code, out)
	}
}

func TestOnlyATypedYesReportsTheOwnAccount(t *testing.T) {
	d := &usageDaemon{status: &daemonv1.UsageServiceStatusResponse{Enabled: true, Orgs: []*daemonv1.UsageOrgStatus{acmeUsage(&daemonv1.UsageAddressStatus{Address: "https://a.example"})}}}
	if code, _, errs := usageCall(t, d, "", "personal", "on", "claude"); code != 2 || !strings.Contains(errs, "terminal") {
		t.Errorf("without a terminal: %d, %s", code, errs)
	}
	if code, _, errs := usageCall(t, d, "y", "personal", "on", "claude"); code != 1 || !strings.Contains(errs, "nothing was switched on") {
		t.Errorf("another answer: %d, %s", code, errs)
	}
	if code, _, errs := usageCall(t, d, "yes", "personal", "on", "pi"); code != 1 || !strings.Contains(errs, "claude, codex") {
		t.Errorf("a service that is not there: %d, %s", code, errs)
	}
	if len(d.set) != 0 {
		t.Fatalf("switched: %v", d.set)
	}
	code, out, errs := usageCall(t, d, "yes", "personal", "on", "claude")
	question, _, _ := strings.Cut(out, "Type yes")
	for _, want := range []string{"tokens", "plan", "no prompt", "https://a.example", "ada@example.org", "acme", "personal off claude", "this sign-in and these addresses only"} {
		if !strings.Contains(question, want) {
			t.Errorf("the question does not say %q:\n%s", want, question)
		}
	}
	if code != 0 || len(d.set) != 1 || !d.set[0].GetOn() || d.set[0].GetOrg() != "acme" || d.set[0].GetRevision() != "r1" {
		t.Errorf("%d, %s, %v", code, errs, d.set)
	}
	// Off needs nobody, and counts for all organisations.
	if code, out, errs := usageCall(t, d, "", "personal", "off", "claude"); code != 0 || len(d.set) != 2 || d.set[1].GetOn() || d.set[1].GetOrg() != "" || !strings.Contains(out, "not reported") {
		t.Errorf("%d, %s, %s, %v", code, out, errs, d.set)
	}
	// With two of them, a yes is for one.
	other := acmeUsage(&daemonv1.UsageAddressStatus{Address: "https://b.example"})
	other.Org = "other"
	d.status.Orgs = append(d.status.Orgs, other)
	if code, _, errs := usageCall(t, d, "yes", "personal", "on", "claude"); code != 1 || !strings.Contains(errs, "acme, other") {
		t.Errorf("%d, %s", code, errs)
	}
	if code, out, _ := usageCall(t, d, "yes", "personal", "on", "claude", "--org", "other"); code != 0 || !strings.Contains(out, "https://b.example") || strings.Contains(out, "https://a.example") {
		t.Errorf("%d, %s", code, out)
	}
}

// A yes can cover more than the person thinks of, so the question says it.
func TestTheQuestionSaysWhatAYesCovers(t *testing.T) {
	at := acmeUsage(&daemonv1.UsageAddressStatus{Address: "https://a.example"})
	at.Services = []string{"claude", "codex", "antigravity"}
	d := &usageDaemon{status: &daemonv1.UsageServiceStatusResponse{Enabled: true, Orgs: []*daemonv1.UsageOrgStatus{at}}}
	for service, want := range map[string]string{
		"claude":      "It covers every Claude account that is in none of the company_accounts lists in your settings, also one of another employer or client.",
		"codex":       "It covers every Codex session that reports, also one with a company account, because Codex does not say which account it uses.",
		"antigravity": "It covers every Antigravity session that reports, also one with a company account, because Antigravity does not say which account it uses.",
	} {
		_, out, _ := usageCall(t, d, "no", "personal", "on", service)
		question, _, _ := strings.Cut(out, "Type yes")
		if got := strings.Join(strings.Fields(question), " "); !strings.Contains(got, want) || strings.Count(got, "It covers") != 1 {
			t.Errorf("%s:\n%s", service, question)
		}
		for line := range strings.Lines(question) {
			if len(line) > 81 && !strings.Contains(line, "herdsman usage personal off") {
				t.Errorf("%s: a line of %d: %s", service, len(line)-1, line)
			}
		}
	}
}

func TestUsageRefusesWhatItDoesNotKnow(t *testing.T) {
	d := &usageDaemon{status: &daemonv1.UsageServiceStatusResponse{}}
	for _, args := range [][]string{{}, {"other"}, {"show", "x"}, {"status", "--x"}, {"status", "--", "x"}, {"personal"}, {"personal", "on"}, {"personal", "maybe", "claude"}, {"personal", "off", "claude", "--json"}} {
		if code, _, errs := usageCall(t, d, "yes", args...); code != 2 || errs == "" {
			t.Errorf("%v: %d, %s", args, code, errs)
		}
	}
	if len(d.set) != 0 {
		t.Error(d.set)
	}
}

func TestUsageStatusSaysSinceWhenCountsAreMissing(t *testing.T) {
	d := &usageDaemon{status: &daemonv1.UsageServiceStatusResponse{Enabled: true, Orgs: []*daemonv1.UsageOrgStatus{acmeUsage(&daemonv1.UsageAddressStatus{Address: "https://a.example"})}}}
	for since, want := range map[int64][2]string{0: {}, 1_800_000_000: {"\nCounts may be missing since 2027-01-15T08:00:00Z, ", `"counts_missing_since":"2027-01-15T08:00:00Z"`}} {
		d.status.CountsMissingSince = since
		for i, args := range [][]string{{"status"}, {"status", "--json"}} {
			code, out, _ := usageCall(t, d, "", args...)
			if says := strings.Contains(strings.ToLower(out), "missing"); code != 0 || says != (since != 0) || !strings.Contains(out, want[i]) {
				t.Errorf("%d, %v: %d, %s", since, args, code, out)
			}
		}
	}
}

func TestUsageStatusSaysWhatIsNotCounted(t *testing.T) {
	d := &usageDaemon{status: &daemonv1.UsageServiceStatusResponse{Enabled: true, Orgs: []*daemonv1.UsageOrgStatus{acmeUsage(&daemonv1.UsageAddressStatus{Address: "https://a.example"})},
		NotCounted:   []*daemonv1.UsageUncounted{{Service: "codex", Reason: "in the herdr app"}, {Service: "claude", Agent: "harbor", Reason: "a \x1b[31mreason"}},
		NoNumbersYet: []*daemonv1.UsageSilent{{Service: "antigravity", Agent: "quay\x1b[31m"}}}}
	code, out, _ := usageCall(t, d, "", "status")
	if code != 0 || !strings.Contains(out, "\nNot counted:\n  codex in the herdr app.\n  harbor (claude): ") || strings.Contains(out, "\x1b") || !strings.Contains(out, "no numbers yet") || !strings.Contains(out, "(antigravity)\n") {
		t.Errorf("%d, %q", code, out)
	}
	code, out, _ = usageCall(t, d, "", "status", "--json")
	if code != 0 || !strings.Contains(out, `"not_counted":[{"service":"codex","reason":"in the herdr app"},{"service":"claude","agent":"harbor"`) || !strings.Contains(out, `"no_numbers_yet":[{"service":"antigravity","agent":"quay`) {
		t.Errorf("%d, %s", code, out)
	}
}
