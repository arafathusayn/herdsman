package attach

import (
	"encoding/json"
	"slices"
	"strings"
)

// antigravityFields are what goes out of its status line: no account, no folder and
// no title.
const antigravityFields = "{session_id, plan_tier, quota, context_window: (.context_window | {total_output_tokens, current_usage})}"

// antigravity gives its settings a status line. The tool has no telemetry, so all
// that it reports comes from there.
func antigravity(args []string, found Found, to Target, readFile func(string) ([]byte, error)) ([]string, []byte, error) {
	// A first word without a dash is a command, which takes other options.
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") || slices.ContainsFunc(args[:end(args)], noStatusLine) {
		return nil, nil, ErrMode
	}
	settings, at, width, err := givenSettings(args, readFile, "--settings", "-settings")
	if err != nil {
		return nil, nil, err
	}
	line, has := settings["statusLine"]
	if !has {
		if found.KeepLine {
			return nil, nil, ErrLine
		}
		line = found.StatusLine
	}
	if len(line) == 0 || string(line) == "null" {
		// The tool's own line stays with this, and ours prints nothing below it.
		line = json.RawMessage(`{"type":"command","command":"","stack_with_default":true}`)
	}
	if settings["statusLine"], err = statusLine(line, fileLineScript, to.URL, antigravityFields, to.SecretFile); err != nil {
		return nil, nil, err
	}
	merged, err := plainJSON(settings)
	if err != nil {
		return nil, nil, err
	}
	return withSettings(args, at, width, to.File), merged, nil
}

// noStatusLine finds the options with which Antigravity shows no status line, or
// reads the person's settings from another folder.
func noStatusLine(arg string) bool {
	name, _, _ := strings.Cut(arg, "=")
	return strings.HasPrefix(arg, "-") &&
		slices.Contains([]string{"p", "print", "prompt", "hub", "remote-agent", "gemini_dir", "app_data_dir"}, strings.TrimLeft(name, "-"))
}
