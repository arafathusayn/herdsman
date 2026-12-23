package audit

import "testing"

// Single quotes hide text from the shell only where the shell reads them as
// quotes: not inside double quotes, and not between two quoted words.
func TestQuotesHideOnlyWhatTheShellDoesNotRun(t *testing.T) {
	runs := []string{
		`echo "'$(/tmp/do-push.sh)'"`,
		`echo "it's" && /tmp/do-push.sh 'x'`,
		`echo 'a' ; /tmp/do-push.sh 'b'`,
		`echo "a \" '$(/tmp/do-push.sh)'"`,
		"echo \"first\n'$(/tmp/do-push.sh)'\"",
		"echo \"'`/tmp/do-push.sh`'\"",
		`echo "$(echo 'a b')'$(/tmp/do-push.sh)'"`,
		`echo "\$( '$(/tmp/do-push.sh)'"`,
		"echo \x00 \"'$(/tmp/do-push.sh)'\"",
		`echo "'a \\" ; /tmp/do-push.sh 'b'`,
		`echo "'\\$(/tmp/do-push.sh)'"`,
		`echo "'\$ $(/tmp/do-push.sh)'"`,
		"echo \"'\\\\`/tmp/do-push.sh`'\"",
		// Backticks take one layer of backslashes away before they run.
		"echo `echo \"'\\$(/tmp/do-push.sh)'\"`",
		"echo \"`echo \\\"'$(/tmp/do-push.sh)'\\\"`\"",
	}
	for _, cmd := range runs {
		if got := (auditor{}).scriptRun(cmd); got != "script-run do-push.sh" {
			t.Errorf("%s: %q", cmd, got)
		}
	}
	clean := []string{
		`echo "'a \" ; /tmp/do-push.sh '"`,
		`echo "'\$(/tmp/do-push.sh)'"`,
		"echo \"'run \\`/tmp/do-push.sh\\`'\"",
		"echo `awk '/a b/ {print \\$1; /c/}' file`",
		`echo '$(/tmp/do-push.sh)'`,
		`x="$(awk '/a b/ {print $1; next} /c/' file)"`,
		"cat <<EOF\ndon't\nEOF\ngrep 'a b; /c/d' file",
		`echo "$(echo 'a (/b/c)')"`,
	}
	for _, cmd := range clean {
		if got := (auditor{}).scriptRun(cmd); got != "" {
			t.Errorf("%s: %q", cmd, got)
		}
	}
}
