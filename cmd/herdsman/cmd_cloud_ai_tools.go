package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/arafathusayn/herdsman/sdk/client"
	cloudv1beta1 "github.com/arafathusayn/herdsman/sdk/cloud/v1beta1"
)

const (
	cloudAIToolsVersion = "cloud-ai-tools/0.1.0"
	// cloudAIToolsBeta goes to stderr with every run.
	cloudAIToolsBeta = "herdsman: the AI tools of a Herdsman Cloud are a beta (" + cloudAIToolsVersion + ") and can change between minor releases. No AI tool can sign in to a Cloud yet\n"
)

const cloudAIToolsHelp = `usage: herdsman cloud ai-tools [--json]
       herdsman cloud ai-tools add <name> --redirect <address> [--redirect <address>]... [--operation <order>] [--json]
       herdsman cloud ai-tools remove <name|id|id:<id>> [--operation <order>] [--json]

Lists the AI tools that are registered at the Cloud that you are signed in to,
and registers or removes one (beta). Only an admin of the Cloud may do this. No
AI tool can sign in to a Cloud yet: this prepares it, and nothing reads there
because of it.

  (none)  lists the tools with their ids and addresses
  add     registers a tool. Its id is the client id that you give to the tool.
          It has no secret
  remove  ends a tool for everybody, with every access that people gave it. A
          tool that you add again has a new id, and people have to allow it anew.
          With id:<id> it does not read the list first, so it also works when the
          disk of the Cloud is full

A name has at most 100 bytes and no space at its ends. People see it when the
tool asks them, and no two tools can have the same.

  --redirect <address>
      where a browser goes back to the tool, as the maker of the tool names it.
      Give it once for each address, up to 10 times. It is one of these:
        https://<host>/<path>
        http://127.0.0.1/<path>          any port is good then
        http://localhost:<port>/<path>   only this port
      <host> is a name in small letters or an IPv4 address, and can have a port.
      IPv6 addresses are not taken. The address has at most 500 bytes and a path,
      and no user name and no part after #. The Cloud compares every letter of it
` + cloudProjectsOptions

const (
	badToolName  = "the Cloud does not take this name. It has at most 100 bytes, no space at its ends and nothing that cannot be printed"
	badToolOrder = "the Cloud does not take the name or an address. See what they can be with: herdsman cloud ai-tools --help"
)

// The names in the JSON do not change within a version of this beta.
type (
	cloudAIToolJSON struct {
		ID        string   `json:"id"`
		Name      string   `json:"name"`
		Redirects []string `json:"redirects"`
	}
	cloudAIToolOrderJSON struct {
		Experimental string          `json:"experimental"`
		Order        string          `json:"order"`
		OperationID  string          `json:"operation_id"`
		Operation    string          `json:"operation"`          // This and the next
		Repeated     bool            `json:"repeated,omitempty"` // are as for people.
		Tool         cloudAIToolJSON `json:"tool"`
		Safe         bool            `json:"safe"`
	}
)

func aiToolJSON(c *cloudv1beta1.McpClient) cloudAIToolJSON {
	return cloudAIToolJSON{c.GetId(), c.GetName(), append([]string{}, c.GetRedirectUris()...)}
}

func nameOfTool(c *cloudv1beta1.McpClient) string {
	if c.GetName() == "" {
		return printable(c.GetId())
	}
	return printable(c.GetName()) + " (" + printable(c.GetId()) + ")"
}

func runCloudAITools(ctx context.Context, d cloudDoor, args []string, stdout, stderr io.Writer) int {
	var asJSON bool
	var redirects multi
	var operation orderName
	words, err := parseCloudThing("cloud ai-tools", args, func(fs *flag.FlagSet) {
		fs.BoolVar(&asJSON, "json", false, "")
		fs.Var(&redirects, "redirect", "")
		fs.Var(&operation, "operation", "")
	})
	if errors.Is(err, flag.ErrHelp) {
		fmt.Fprint(stdout, cloudAIToolsHelp)
		return 0
	}
	verb := ""
	if len(words) > 0 {
		verb = words[0]
	}
	good := err == nil && !slices.Contains(words, "") && !slices.Contains(redirects, "")
	switch {
	case len(words) == 0:
		good = good && operation.id == "" && len(redirects) == 0
	case verb == "add":
		good = good && len(words) == 2 && len(redirects) > 0
	default:
		good = good && verb == "remove" && len(words) == 2 && len(redirects) == 0
	}
	if !good {
		fmt.Fprintln(stderr, "herdsman cloud ai-tools: unknown or missing words or options; see herdsman cloud ai-tools --help")
		return 2
	}
	fmt.Fprint(stderr, cloudAIToolsBeta)
	command, repeated := strings.TrimSpace("cloud ai-tools "+verb), operation.id != ""
	fail := func(text string) int {
		fmt.Fprintf(stderr, "herdsman %s: %s\n", command, onlyThisTry(repeated, text))
		return 1
	}
	ctx, stop := interruptibleCloud(ctx)
	defer stop()
	at, done, err := d.dial()
	if err != nil {
		return fail(cloudWords(err))
	}
	defer done()
	if verb == "" {
		list, err := listAITools(ctx, at)
		if err != nil {
			return fail(cloudWords(err))
		}
		list.show(stdout, asJSON)
		return 0
	}
	if _, operation, err = d.begin(ctx, at, operation); err != nil {
		return fail(cloudWords(err))
	}
	order := addAITool(at, words[1], redirects)
	if verb == "remove" {
		order, err = removeAITool(ctx, at, words[1])
	} else if !utf8.ValidString(words[1]) {
		err = errors.New(badToolName) // It cannot be sent.
	} else if !utf8.ValidString(strings.Join(redirects, "")) {
		err = errors.New(badToolOrder)
	}
	if err != nil {
		return fail(cloudWords(err))
	}
	safe, failure := d.carryOut(ctx, operation, againLine(command, order.again, order.options, operation), order.refusals, order.send)
	if failure != "" {
		return fail(failure)
	}
	if asJSON {
		_ = json.NewEncoder(stdout).Encode(cloudAIToolOrderJSON{Experimental: cloudAIToolsVersion, Order: "ai-tools " + verb,
			OperationID: operation.id, Operation: operation.String(), Repeated: repeated, Tool: aiToolJSON(order.tool()), Safe: safe})
		return 0
	}
	fmt.Fprintln(stdout, recorded(order.recorded(), repeated, "cloud ai-tools"))
	if !safe {
		fmt.Fprintln(stderr, notSafeYet)
	}
	return 0
}

// aiToolOrder is one change, ready to go out.
type aiToolOrder struct {
	// again and options are the words that give the same order, with an exact id.
	again, options []string
	send           func(ctx context.Context, operation string) (*cloudv1beta1.Change, error)
	refusals       map[string]string
	// These two are asked after send.
	tool     func() *cloudv1beta1.McpClient
	recorded func() string
}

func addAITool(at client.Cloud, name string, redirects []string) aiToolOrder {
	var added *cloudv1beta1.McpClient
	var options []string
	for _, address := range redirects {
		options = append(options, "--redirect", address)
	}
	return aiToolOrder{
		again: []string{name}, options: options,
		refusals: map[string]string{"exists": "another AI tool has this name", "invalid": badToolOrder},
		send: func(ctx context.Context, operation string) (*cloudv1beta1.Change, error) {
			res, err := at.McpClients.AddMcpClient(ctx, &cloudv1beta1.AddMcpClientRequest{OperationId: operation, Name: name, RedirectUris: redirects})
			if added = res.GetClient(); added == nil {
				return nil, err
			}
			return res.GetChange(), err
		},
		tool: func() *cloudv1beta1.McpClient { return added },
		recorded: func() string {
			return "the new AI tool " + printable(added.GetName()) + ". Its client id is " + printable(added.GetId())
		},
	}
}

func everyAITool(ctx context.Context, at client.Cloud) ([]*cloudv1beta1.McpClient, error) {
	return wholeList(ctx, func(ctx context.Context, token string) ([]*cloudv1beta1.McpClient, string, error) {
		page, err := at.McpClients.ListMcpClients(ctx, &cloudv1beta1.ListMcpClientsRequest{PageSize: cloudPageSize, PageToken: token})
		return page.GetClients(), page.GetNextPageToken(), err
	})
}

// oneAITool finds the tool that a person means. An exact id needs no list: a Cloud whose disk
// is full gives none, and can still end a tool.
func oneAITool(ctx context.Context, at client.Cloud, name string) (*cloudv1beta1.McpClient, error) {
	if id, exactly := strings.CutPrefix(name, exactID); exactly {
		if !client.IsCloudID(id) {
			return nil, errors.New("this is no id, so nothing was done. See the AI tools with: herdsman cloud ai-tools")
		}
		return &cloudv1beta1.McpClient{Id: id}, nil
	}
	all, err := everyAITool(ctx, at)
	if err != nil {
		return nil, err
	}
	fits := slices.DeleteFunc(all, func(c *cloudv1beta1.McpClient) bool { return c.GetId() != name && c.GetName() != name })
	switch len(fits) {
	case 0:
		return nil, fmt.Errorf("no AI tool is called %s, so nothing was done. See them with: herdsman cloud ai-tools", printable(name))
	case 1:
		return fits[0], nil
	}
	// The name of one can be the id of another.
	return nil, fmt.Errorf("%d AI tools are called %s, by the name or by the id, so nothing was done. Name one of these: %s", len(fits), printable(name), exactIDs(fits, nameOfTool))
}

func removeAITool(ctx context.Context, at client.Cloud, name string) (aiToolOrder, error) {
	tool, err := oneAITool(ctx, at, name)
	if err != nil {
		return aiToolOrder{}, err
	}
	return aiToolOrder{
		refusals: map[string]string{"denied": "the Cloud has no AI tool with this id, or you may not remove it. See them with: herdsman cloud ai-tools"},
		again:    []string{exactID + tool.GetId()},
		send: func(ctx context.Context, operation string) (*cloudv1beta1.Change, error) {
			res, err := at.McpClients.RemoveMcpClient(ctx, &cloudv1beta1.RemoveMcpClientRequest{OperationId: operation, ClientId: tool.GetId()})
			return res.GetChange(), err
		},
		tool: func() *cloudv1beta1.McpClient { return tool },
		recorded: func() string {
			return "that the AI tool " + nameOfTool(tool) + " was removed, with every access that people gave it."
		},
	}, nil
}

func listAITools(ctx context.Context, at client.Cloud) (cloudListJSON, error) {
	all, err := everyAITool(ctx, at)
	list := cloudListJSON{head: "NAME\tID\tADDRESSES", empty: "The Cloud shows you no AI tool. Only an admin of the Cloud sees them."}
	tools := []cloudAIToolJSON{}
	for _, c := range all {
		tools = append(tools, aiToolJSON(c))
		name := printable(c.GetName())
		if name == "" {
			name = "(lost, add it again)"
		}
		list.rows = append(list.rows, []string{name, printable(c.GetId()), printable(strings.Join(c.GetRedirectUris(), " "))})
	}
	list.json = struct {
		Experimental string            `json:"experimental"`
		Tools        []cloudAIToolJSON `json:"tools"`
	}{cloudAIToolsVersion, tools}
	return list, err
}
