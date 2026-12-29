package intake_test

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"runtime"
	"runtime/debug"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/arafathusayn/herdsman/internal/cloud/adapter/otlplogs"
	"github.com/arafathusayn/herdsman/internal/cloud/people"
	"github.com/arafathusayn/herdsman/internal/cloud/usage"
	"github.com/arafathusayn/herdsman/internal/cloud/usage/memory"
)

const (
	serverRole = "HERDSMAN_TEST_INTAKE_SERVER"
	senders    = 24
)

// crowd is a store in which the requests meet, so that all that they hold is there at once.
type crowd struct {
	memory.Store
	here, most atomic.Int64
}

var errMet = errors.New("the requests met")

func (c *crowd) WriteReports(context.Context, func(usage.ReportTx) error) error {
	c.most.Store(max(c.most.Load(), c.here.Add(1)))
	defer c.here.Add(-1)
	time.Sleep(300 * time.Millisecond)
	return errMet
}

// TestMemoryServer is no test by itself. It is the server of the next one, in a process of
// its own: it tells its address and the tokens, and when its input ends, the most memory
// that it had.
func TestMemoryServer(t *testing.T) {
	if os.Getenv(serverRole) == "" {
		t.Skip("only as another process")
	}
	store := &crowd{}
	c := newCloudOn(t, func(*cloud, people.Subject) usage.ReportStore { return store })
	fmt.Println("url", c.url)
	for i := range senders {
		fmt.Println("token", c.token(fmt.Sprint("person ", i)))
	}
	fmt.Println("ready", 0)
	_, _ = io.Copy(io.Discard, os.Stdin)
	var used syscall.Rusage
	if err := syscall.Getrusage(syscall.RUSAGE_SELF, &used); err != nil {
		t.Fatal(err)
	}
	most := int64(used.Maxrss) // in bytes on macOS, and in KiB on Linux
	if runtime.GOOS != "darwin" {
		most <<= 10
	}
	fmt.Println("met", store.most.Load())
	fmt.Println("most", most)
}

// A body in memory is more than its bytes: it is read, its texts are copied, and what is
// not used any more waits for the collector. So this measures a whole process, with the
// largest bodies of many people at once and in the shapes that need the most.
func TestAllBodiesTogetherStayBelow512MiB(t *testing.T) {
	if testing.Short() || underRace() {
		t.Skip("it measures a process, which has to be an ordinary one")
	}
	record := func(attribute string) string {
		return `{"timeUnixNano":"1798416000000000000","eventName":"herdsman.usage.limit","attributes":[{"key":"event.id","value":{"stringValue":"x"}},{"key":"service","value":{"stringValue":"claude"}},{"key":"account.kind","value":{"stringValue":"company"}}` + attribute + `]}`
	}
	fill := func(before, item, after string) []byte {
		head := `{"resourceLogs":[{"scopeLogs":[{"logRecords":[` + before
		tail := after + `]}]}]}`
		n := (otlplogs.MaxBody - len(head) - len(tail)) / len(item)
		body := head + strings.Repeat(item, n) + tail
		return []byte(body + strings.Repeat(" ", otlplogs.MaxBody-len(body)))
	}
	around := func(attribute, item string) []byte {
		whole := record(attribute)
		before, after, _ := strings.Cut(whole, "FILL")
		return fill(before, item, after)
	}
	attributes := ""
	for i := range 90 {
		attributes += fmt.Sprintf(`,{"key":"k%d","value":{"stringValue":"%050d"}}`, i, i)
	}
	many := record(attributes)
	for name, body := range map[string][]byte{
		"a long name":            around(`,{"key":"limit.name","value":{"stringValue":"FILL"}}`, "x"),
		"a long name to unquote": around(`,{"key":"limit.name","value":{"stringValue":"\"FILL"}}`, "x"),
		"a name of escapes":      around(`,{"key":"limit.name","value":{"stringValue":"FILL"}}`, `\u003c`),
		"a long id":              around(`,{"key":"FILL","value":{}}`, "x"),
		"a list of numbers":      around(`,{"key":"plan","value":{"arrayValue":[FILL0]}}`, "0,"),
		"a list of lists":        around(`,{"key":"plan","value":{"arrayValue":[FILL0]}}`, "[],"),
		"bytes that are objects": around(`,{"key":"plan","value":{"bytesValue":[FILL0]}}`, "{},"),
		"many attributes":        fill(many, ","+many, ""),
	} {
		t.Run(name, func(t *testing.T) {
			most, met := measure(t, body)
			t.Logf("%d MiB at most, %d requests in the store at once", most/mib, met)
			if met < 2 {
				t.Error("the requests did not meet, so this measures nothing")
			}
			if most > 512*mib {
				t.Errorf("the process had %d MiB", most/mib)
			}
		})
	}
}

func underRace() bool {
	info, ok := debug.ReadBuildInfo()
	return ok && slices.Contains(info.Settings, debug.BuildSetting{Key: "-race", Value: "true"})
}

// measure sends a body for everybody at once to a server in its own process. It gives the
// most memory of that process, and how many of the requests were in the store at once.
func measure(t *testing.T, body []byte) (most, met int64) {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestMemoryServer$", "-test.v")
	cmd.Env = append(os.Environ(), serverRole+"=1")
	cmd.Stderr = os.Stderr
	in, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	lines := bufio.NewScanner(out)
	url, tokens := "", []string{}
	for lines.Scan() {
		key, value, _ := strings.Cut(lines.Text(), " ")
		if key == "url" {
			url = value
		}
		if key == "token" {
			tokens = append(tokens, value)
		}
		if key == "ready" {
			break
		}
	}
	if len(tokens) != senders {
		t.Fatalf("the server gave %d tokens", len(tokens))
	}
	var wait sync.WaitGroup
	for _, token := range tokens {
		wait.Go(func() {
			r, err := http.NewRequestWithContext(t.Context(), "POST", url+"/v1/logs", bytes.NewReader(body))
			if err != nil {
				t.Error(err)
				return
			}
			r.Header.Set("Authorization", "Bearer "+token)
			resp, err := http.DefaultClient.Do(r)
			if err != nil {
				return // turned away before the body was read
			}
			defer resp.Body.Close()
			_, _ = io.Copy(io.Discard, resp.Body)
		})
	}
	wait.Wait()
	_ = in.Close()
	for lines.Scan() {
		switch key, value, _ := strings.Cut(lines.Text(), " "); key {
		case "most":
			most, _ = strconv.ParseInt(value, 10, 64)
		case "met":
			met, _ = strconv.ParseInt(value, 10, 64)
		}
	}
	if err := cmd.Wait(); err != nil || most == 0 {
		t.Fatalf("the server told %d and ended with %v", most, err)
	}
	return most, met
}
