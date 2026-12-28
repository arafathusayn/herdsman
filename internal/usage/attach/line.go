package attach

// lineScript gets the address of the receiver, the person's own command, and the
// jq filter of the fields to send. It sends them in the background and for two
// seconds at most. Then it runs the person's command on the same input, so that
// the tool sees its output and its exit code. Without a program that it needs,
// it runs the person's command and nothing else.
//
// The x keeps newlines at the end of the input. The header goes through a file
// descriptor, because other people can see the arguments of curl.
const lineScript = `for need in cat jq curl; do
  command -v $need >/dev/null 2>&1 || HERDSMAN_USAGE_SESSION=
done
if [ -z "$HERDSMAN_USAGE_SESSION" ]; then
  [ -n "$2" ] || exit 0
  exec /bin/sh -c "$2"
fi
input=$(cat; printf x)
input=${input%x}
(
  printf %s "$input" | jq -c "$3" | curl -q -s -m 2 --noproxy "*" -H @/dev/fd/3 --data-binary @- "$1" 3<<END
X-Herdsman-Session: $HERDSMAN_USAGE_SESSION
END
) </dev/null >/dev/null 2>&1 &
[ -n "$2" ] || exit 0
printf %s "$input" 2>/dev/null | /bin/sh -c "$2"`

// containerLineScript finds the person's own command first, in the files of the
// container that it runs in. The tool leaves that command out for ours.
const containerLineScript = `theirs=$(jq -r '.statusLine | select(.type == "command") | .command // empty' "${CLAUDE_CONFIG_DIR:-$HOME/.claude}/settings.json" 2>/dev/null)
set -- "$1" "$theirs" "$3"
` + lineScript

// fileLineScript has the secret from the file that is its fourth word. Without the
// file, which is there only while the session reports, it runs the person's command
// and nothing else. That command does not see the secret.
const fileLineScript = `unset HERDSMAN_USAGE_SESSION
[ -r "$4" ] && { IFS= read -r HERDSMAN_USAGE_SESSION <"$4"; } 2>/dev/null
` + lineScript
