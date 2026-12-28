package attach

import (
	"bytes"
	"encoding/json"
	"slices"
	"strings"
)

// claude puts its settings into the one --settings option that counts, which is
// the last one.
func claude(args []string, found Found, to Target, readFile func(string) ([]byte, error)) ([]string, []byte, error) {
	if slices.ContainsFunc(args[:end(args)], leavesOut) {
		return nil, nil, ErrMode
	}
	settings, at, width, err := givenSettings(args, readFile, "--settings")
	if err != nil {
		return nil, nil, err
	}
	env := map[string]string{}
	if raw, ok := settings["env"]; ok && json.Unmarshal(raw, &env) != nil {
		return nil, nil, ErrUnreadable
	}
	if env == nil {
		env = map[string]string{}
	}
	for name := range env {
		if TelemetryVariable(name) {
			return nil, nil, ErrOwnTelemetry
		}
	}
	if raw, ok := settings["otelHeadersHelper"]; ok && string(raw) != "null" {
		return nil, nil, ErrOwnTelemetry
	}
	for name, value := range map[string]string{
		"CLAUDE_CODE_ENABLE_TELEMETRY":        "1",
		"OTEL_METRICS_EXPORTER":               "otlp",
		"OTEL_LOGS_EXPORTER":                  "none",
		"OTEL_TRACES_EXPORTER":                "none",
		"OTEL_EXPORTER_OTLP_METRICS_PROTOCOL": "http/json",
		"OTEL_EXPORTER_OTLP_METRICS_ENDPOINT": to.URL + "/v1/metrics",
	} {
		env[name] = value
	}
	line, has := settings["statusLine"]
	script := lineScript
	switch {
	case has:
	case to.Container != "":
		script = containerLineScript // The person's files are in there.
	default:
		line = found.StatusLine
	}
	if to.Container != "" {
		settings["otelHeadersHelper"] = headersHelper
	}
	if has || !found.KeepLine {
		if settings["statusLine"], err = statusLine(line, script, to.URL, "{session_id, rate_limits}"); err != nil {
			return nil, nil, err
		}
	}
	if settings["env"], err = plainJSON(env); err != nil {
		return nil, nil, err
	}
	merged, err := plainJSON(settings)
	if err != nil {
		return nil, nil, err
	}
	if to.Container != "" {
		return withSettings(args, at, width, string(merged)), nil, nil
	}
	return withSettings(args, at, width, to.File), merged, nil
}

// givenSettings reads the settings of the option that counts, which is the last
// one. at is below 0 when there is none, and then the settings are empty.
func givenSettings(args []string, readFile func(string) ([]byte, error), names ...string) (settings map[string]json.RawMessage, at, width int, err error) {
	settings = map[string]json.RawMessage{}
	at, width, given := option(args, names...)
	if at < 0 {
		return settings, at, width, nil
	}
	raw := []byte(given)
	if !strings.HasPrefix(strings.TrimSpace(given), "{") {
		if raw, err = readFile(given); err != nil {
			return nil, at, width, ErrUnreadable
		}
	}
	if json.Unmarshal(raw, &settings) != nil || settings == nil {
		return nil, at, width, ErrUnreadable
	}
	return settings, at, width, nil
}

// withSettings puts the option in the place of the one at at, or before all others.
func withSettings(args []string, at, width int, value string) []string {
	if at < 0 {
		return append([]string{"--settings", value}, args...)
	}
	out := append(slices.Clone(args[:at]), "--settings", value)
	return append(out, args[at+width:]...)
}

// leavesOut finds the options with which Claude Code does not read all of the
// person's files. A status line from one of them must not come back through ours.
func leavesOut(arg string) bool {
	name, _, _ := strings.Cut(arg, "=")
	return slices.Contains([]string{"--setting-sources", "--restricted", "--bare", "--safe-mode"}, name)
}

// statusLine puts herdsman's command around the person's. Their other fields,
// such as the padding, stay. The script gets the address, the person's command and
// then more.
func statusLine(raw json.RawMessage, script, url string, more ...string) (json.RawMessage, error) {
	fields := map[string]json.RawMessage{}
	theirs := ""
	if len(raw) > 0 && string(raw) != "null" {
		var kind string
		if json.Unmarshal(raw, &fields) != nil || json.Unmarshal(fields["type"], &kind) != nil || kind != "command" ||
			json.Unmarshal(fields["command"], &theirs) != nil {
			return nil, ErrUnreadable
		}
	}
	words := "/bin/sh -c " + quote(script) + " herdsman " + quote(url+"/line") + " " + quote(theirs)
	for _, word := range more {
		words += " " + quote(word)
	}
	command, err := plainJSON(words)
	if err != nil {
		return nil, err
	}
	fields["type"], fields["command"] = json.RawMessage(`"command"`), command
	return plainJSON(fields)
}

// plainJSON leaves < and & as they are, so that a person can read a command.
func plainJSON(v any) (json.RawMessage, error) {
	var b bytes.Buffer
	e := json.NewEncoder(&b)
	e.SetEscapeHTML(false)
	err := e.Encode(v)
	return bytes.TrimSpace(b.Bytes()), err
}

func quote(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }
