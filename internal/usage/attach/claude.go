package attach

import (
	"bytes"
	"encoding/json"
	"strings"
)

// claude puts its settings into the one --settings option that counts, which is
// the last one.
func claude(args []string, found Found, to Target, readFile func(string) ([]byte, error)) ([]string, error) {
	settings := map[string]json.RawMessage{}
	at, width, given := option(args, "--settings")
	if at >= 0 {
		raw := []byte(given)
		if !strings.HasPrefix(strings.TrimSpace(given), "{") {
			var err error
			if raw, err = readFile(given); err != nil {
				return nil, ErrUnreadable
			}
		}
		if json.Unmarshal(raw, &settings) != nil || settings == nil {
			return nil, ErrUnreadable
		}
	}
	env := map[string]string{}
	if raw, ok := settings["env"]; ok && json.Unmarshal(raw, &env) != nil {
		return nil, ErrUnreadable
	}
	if env == nil {
		env = map[string]string{}
	}
	for name := range env {
		if TelemetryVariable(name) {
			return nil, ErrOwnTelemetry
		}
	}
	if raw, ok := settings["otelHeadersHelper"]; ok && string(raw) != "null" {
		return nil, ErrOwnTelemetry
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
	if !has {
		line = found.StatusLine
	}
	var err error
	if has || !found.KeepLine {
		if settings["statusLine"], err = statusLine(line, to, "{session_id, rate_limits}"); err != nil {
			return nil, err
		}
	}
	if settings["env"], err = plainJSON(env); err != nil {
		return nil, err
	}
	merged, err := plainJSON(settings)
	if err != nil {
		return nil, err
	}
	if at < 0 {
		return append([]string{"--settings", string(merged)}, args...), nil
	}
	out := append([]string{}, args[:at]...)
	out = append(out, "--settings", string(merged))
	return append(out, args[at+width:]...), nil
}

// statusLine puts herdsman's command around the person's. Their other fields,
// such as the padding, stay.
func statusLine(raw json.RawMessage, to Target, send string) (json.RawMessage, error) {
	fields := map[string]json.RawMessage{}
	theirs := ""
	if len(raw) > 0 && string(raw) != "null" {
		var kind string
		if json.Unmarshal(raw, &fields) != nil || json.Unmarshal(fields["type"], &kind) != nil || kind != "command" ||
			json.Unmarshal(fields["command"], &theirs) != nil {
			return nil, ErrUnreadable
		}
	}
	command, err := plainJSON("sh -c " + quote(lineScript) + " herdsman " + quote(to.URL+"/line") + " " + quote(theirs) + " " + quote(send))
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
