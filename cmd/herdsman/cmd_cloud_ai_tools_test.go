package main

import (
	"bytes"
	"errors"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/arafathusayn/herdsman/internal/cloudlink/cloudlinktest"
	"github.com/arafathusayn/herdsman/sdk/client"
	cloudv1beta1 "github.com/arafathusayn/herdsman/sdk/cloud/v1beta1"
)

// toolsDesk is a peopleDesk whose Cloud has AI tools.
type toolsDesk struct {
	*peopleDesk
	tools *cloudlinktest.McpClients
}

func newToolsDesk(t *testing.T) *toolsDesk {
	t.Helper()
	k := &toolsDesk{peopleDesk: newPeopleDesk(t)}
	k.tools = &cloudlinktest.McpClients{People: k.people, All: []*cloudv1beta1.McpClient{
		{Id: "mcp_client_a", Name: "One", RedirectUris: []string{"http://127.0.0.1/back", "https://one.example/back"}},
		{Id: "mcp_client_b"}, // As after a restore.
		{Id: "mcp_client_c", Name: "mcp_client_a", RedirectUris: []string{"https://odd.example/"}},
	}}
	server := httptest.NewServer(k.tools)
	t.Cleanup(server.Close)
	k.want(0, nil, "logout")
	k.cloud.Address = server.URL
	k.want(0, nil, "login", "--url", server.URL)
	return k
}

// give runs herdsman cloud ai-tools with these words and looks for texts in what it prints.
func (k *toolsDesk) give(code int, texts []string, args ...string) (stdout, stderr string) {
	k.t.Helper()
	var out, errs bytes.Buffer
	got := cloudThings["ai-tools"].run(k.t.Context(), k.door(), args, &out, &errs)
	all := out.String() + errs.String()
	for _, text := range texts {
		if !strings.Contains(all, text) {
			k.t.Errorf("%q lacks %q:\n%s", args, text, all)
		}
	}
	if got != code || !strings.HasPrefix(errs.String(), cloudAIToolsBeta) {
		k.t.Errorf("%q ended with %d, want %d:\n%s", args, got, code, all)
	}
	return out.String(), errs.String()
}

func TestCloudAIToolsAreListed(t *testing.T) {
	k := newToolsDesk(t)
	k.people.PageSize, k.people.Changing = 1, 1
	out, errs := k.give(0, nil)
	var got []string
	for line := range strings.Lines(out) {
		got = append(got, strings.Join(strings.Fields(line), " "))
	}
	if want := []string{"NAME ID ADDRESSES", "One mcp_client_a http://127.0.0.1/back https://one.example/back", "(lost, add it again) mcp_client_b", "mcp_client_a mcp_client_c https://odd.example/"}; !slices.Equal(got, want) {
		t.Errorf("%q, want %q", got, want)
	}
	if !strings.Contains(errs, "the AI tools of a Herdsman Cloud are a beta") {
		t.Error(errs)
	}
	const head = `{"experimental":"cloud-ai-tools/0.1.0",`
	if out, _ := k.give(0, nil, "--json"); out != head+`"tools":[{"id":"mcp_client_a","name":"One","redirects":["http://127.0.0.1/back","https://one.example/back"]},{"id":"mcp_client_b","name":"","redirects":[]},{"id":"mcp_client_c","name":"mcp_client_a","redirects":["https://odd.example/"]}]}`+"\n" {
		t.Error(out)
	}
	k.tools.All = nil
	k.give(0, []string{"The Cloud shows you no AI tool."})
	if out, _ := k.give(0, nil, "--json"); out != head+`"tools":[]}`+"\n" {
		t.Error(out)
	}
}

func TestCloudAIToolOrders(t *testing.T) {
	k := newToolsDesk(t)
	const address = "https://two.example/back"
	k.give(0, []string{"the new AI tool Two, with the client id mcp_client_3\n", notSafeYet}, "add", "Two", "--redirect", address, "--redirect", "https://two.example/other")
	k.did("AddMcpClient Two " + address + " https://two.example/other")
	k.give(0, []string{"that the AI tool Two (mcp_client_3) was removed, with every access that people gave it."}, "remove", "Two")
	k.did("RemoveMcpClient mcp_client_3")
	k.give(0, nil, "remove", "mcp_client_b")
	k.did("RemoveMcpClient mcp_client_b")
	k.give(1, []string{"2 AI tools are called mcp_client_a", "id:mcp_client_a for One", "id:mcp_client_c for "}, "remove", "mcp_client_a")
	k.give(0, nil, "remove", "id:mcp_client_a")
	k.did("RemoveMcpClient mcp_client_a")
	for _, c := range []struct {
		says string
		args []string
	}{
		{"another AI tool has this name", []string{"add", "mcp_client_a", "--redirect", address}},
		{"herdsman cloud ai-tools --help", []string{"add", "x", "--redirect", "http://two.example/"}},
		{"herdsman cloud ai-tools --help", []string{"add", "x", "--redirect", "https://two.example/\xff"}},
		{"at most 100 bytes", []string{"add", "a\xff", "--redirect", address}},
		{"no AI tool is called", []string{"remove", "gone"}},
		{"has no AI tool with this id, or you may not remove it", []string{"remove", "id:mcp_client_gone"}},
		{"this is no id", []string{"remove", "id:two words"}},
	} {
		k.give(1, []string{c.says}, c.args...)
		k.did()
	}
	k.people.Safe = true
	out, errs := k.give(0, nil, "add", "Three", "--redirect", address, "--operation", "op_1", "--json")
	if want := `{"experimental":"cloud-ai-tools/0.1.0","order":"ai-tools add","operation_id":"op_1","operation":"op_1@` + k.owner() + `","repeated":true,"tool":{"id":"mcp_client_1","name":"Three","redirects":["` + address + `"]},"safe":true}` + "\n"; out != want || strings.Contains(errs, notSafeYet) {
		t.Errorf("%s, want %s", out, want)
	}
	k.did("AddMcpClient Three " + address)
	k.people.Refusal = refusalOf(t, "denied")
	k.give(1, nil, "add", "Four", "--redirect", address)
	k.did()
}

// The line that is printed for a lost answer gives the same order, also when the tool is
// gone since.
func TestALostOrderAboutAnAIToolIsGivenAgain(t *testing.T) {
	for line, args := range map[string][]string{
		"add 'My tool' --redirect 'https://a.example/x?y=1' --operation op_": {"add", "My tool", "--redirect", "https://a.example/x?y=1"},
		"remove id:mcp_client_a --operation op_":                             {"remove", "One"},
	} {
		k := newToolsDesk(t)
		k.people.Lost = 1000
		_, errs := k.give(1, []string{errUnknownEnd.Error(), "\n  herdsman cloud ai-tools " + line}, args...)
		_, operation, _ := strings.Cut(strings.TrimSpace(errs), "--operation ")
		k.people.Still(func() { k.people.Lost, k.people.Done = 0, nil })
		if args[0] == "remove" {
			args = []string{"remove", "id:mcp_client_a"}
		}
		k.give(0, []string{"That can be from before."}, append(args, "--operation", operation)...)
		k.did()
	}
}

// A Cloud whose disk is full gives no list, and can still end a tool. So the exact id goes
// there without one, and so does the line that is printed for a lost answer.
func TestAnAIToolIsRemovedWithoutTheList(t *testing.T) {
	k := newToolsDesk(t)
	k.tools.Full = true
	k.give(1, []string{"has no room"}, "remove", "One")
	k.did()
	k.people.Still(func() { k.people.Lost = 1000 })
	_, errs := k.give(1, []string{"remove id:mcp_client_a --operation op_"}, "remove", "id:mcp_client_a")
	_, operation, _ := strings.Cut(strings.TrimSpace(errs), "--operation ")
	k.people.Still(func() { k.people.Lost, k.people.Done = 0, nil })
	k.give(0, []string{"that the AI tool mcp_client_a was removed", "That can be from before."}, "remove", "id:mcp_client_a", "--operation", operation)
	k.did()
	if out, _ := k.give(0, nil, "remove", "id:mcp_client_b", "--json"); !strings.Contains(out, `"tool":{"id":"mcp_client_b","name":"","redirects":[]}`) {
		t.Error(out)
	}
	k.did("RemoveMcpClient mcp_client_b")
}

func TestCloudAIToolsUsage(t *testing.T) {
	never := cloudDoor{dial: func() (client.Cloud, func(), error) {
		t.Error("the daemon was asked")
		return client.Cloud{}, nil, errors.New("no")
	}}
	for _, args := range [][]string{
		{"list"}, {"add"}, {"add", "a"}, {"add", "--redirect", "https://a.example/"}, {"add", "", "--redirect", "https://a.example/"}, {"add", "a", "--redirect", ""},
		{"add", "a", "b", "--redirect", "https://a.example/"}, {"remove"}, {"remove", "a", "b"}, {"remove", "a", "--redirect", "https://a.example/"},
		{"--redirect", "https://a.example/"}, {"--operation", "op_1"}, {"remove", "a", "--operation", "two words"}, {"PLANTED"}, {"--planted"},
	} {
		var out, errs bytes.Buffer
		if code := runCloudAITools(t.Context(), never, args, &out, &errs); code != 2 || out.Len() > 0 || strings.Contains(strings.ToLower(errs.String()), "planted") {
			t.Errorf("%q: %d %s%s", args, code, out.String(), errs.String())
		}
	}
	var out, errs bytes.Buffer
	if code := runCloudAITools(t.Context(), never, []string{"--help"}, &out, &errs); code != 0 || out.String() != cloudAIToolsHelp {
		t.Error(code, errs.String())
	}
}
