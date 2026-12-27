package attach

// lineScript gets the address of the receiver, the person's own command, and the
// jq filter of the fields to send. It sends them in the background and for two
// seconds at most. Then it runs the person's command on the same input, so that
// the tool sees its output and its exit code.
//
// The x keeps newlines at the end of the input. The header goes through a file
// descriptor, because other people can see the arguments of curl.
const lineScript = `input=$(cat; printf x)
input=${input%x}
session=${OTEL_EXPORTER_OTLP_METRICS_HEADERS#x-herdsman-session=}
if [ -n "$session" ] && command -v jq >/dev/null 2>&1 && command -v curl >/dev/null 2>&1; then
  (
    printf %s "$input" | jq -c "$3" | curl -q -s -m 2 --noproxy "*" -H @/dev/fd/3 --data-binary @- "$1" 3<<END
X-Herdsman-Session: $session
END
  ) </dev/null >/dev/null 2>&1 &
fi
[ -n "$2" ] || exit 0
printf %s "$input" 2>/dev/null | sh -c "$2"`
