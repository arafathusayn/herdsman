package attach

import (
	"fmt"
	"slices"
	"strings"
)

// codex adds its settings as options of their own. Other otel options of the
// person, such as the name of the environment, stay beside them.
func codex(args []string, to Target) ([]string, error) {
	rest := args
	for {
		at, width, value := option(rest, "-c", "--config")
		if at < 0 {
			break
		}
		if err := codexKey(value); err != nil {
			return nil, err
		}
		rest = append(slices.Clone(rest[:at]), rest[at+width:]...)
	}
	for _, arg := range rest[:end(rest)] {
		// -c with its value in the same word.
		if value, ok := strings.CutPrefix(arg, "-c"); ok {
			if err := codexKey(value); err != nil {
				return nil, err
			}
		}
	}
	out := []string{
		"-c", `otel.exporter="none"`,
		"-c", `otel.trace_exporter="none"`,
		"-c", `otel.log_user_prompt=false`,
		"-c", fmt.Sprintf(`otel.metrics_exporter={otlp-http={endpoint=%q,protocol="json",headers={}}}`, to.URL+"/v1/metrics"),
	}
	return append(out, args...), nil
}

// codexKey refuses an option of the person that says where telemetry goes.
func codexKey(setting string) error {
	key, _, _ := strings.Cut(setting, "=")
	key = strings.NewReplacer(" ", "", "\t", "", `"`, "", "'", "").Replace(key)
	path := strings.Split(key, ".")
	at := slices.Index(path, "otel") // a profile can have one too
	switch {
	case at < 0:
		return nil
	case at == len(path)-1:
		return ErrUnreadable // a whole table, with anything in it
	case strings.Contains(path[at+1], "exporter") || path[at+1] == "log_user_prompt":
		return ErrOwnTelemetry
	}
	return nil
}
