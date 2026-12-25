package watchdog

import (
	"context"
	"os"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/arafathusayn/herdsman/internal/limits"
)

func TestWatchdogNoFlagFolderWritesNoFileAndWarns(t *testing.T) {
	cases := []struct {
		name string
		env  map[string]string
	}{
		{"empty HOME", map[string]string{"HOME": ""}},
		{"relative watchdog dir", map[string]string{"HOME": "/kickoff-home", "HERDSMAN_WATCHDOG_DIR": "relative-wd"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Chdir(t.TempDir())
			rec := &stderrRecorder{}
			after := make(chan int, 16)
			opts := Options{
				Command: "web", Scenario: "idle", StateDir: "", Stderr: rec, goos: "linux", goarch: runtime.GOARCH,
				Budgets: watchFile("linux", "web", "idle", limits.WatchdogBudget{PeakRSSBytes: 1000}),
				getenv:  mapGetenv(tc.env), afterSample: func(n int) { after <- n },
			}
			fc := newFakeClock()
			h := start(context.Background(), opts, &constantSampler{vals: payload(6, func(int) sample { return sample{Trigger: 2000} })}, fc)
			for n := 1; n <= 5; n++ {
				fc.advance(t, sampleInterval)
				waitSample(t, after, n, 10*time.Second)
			}
			h.Stop()
			got := rec.String()
			if !strings.Contains(got, "herdsman watchdog: web RSS=2000B budget=1000B sustained=15s (warning only; HERDSMAN_WATCHDOG=exit to exit)\n") {
				t.Fatalf("missing warning line: %q", got)
			}
			if n := strings.Count(got, "cannot write flag file"); n != 1 {
				t.Fatalf("flag folder error count = %d in %q", n, got)
			}
			if !strings.Contains(got, `flag folder "" is not an absolute path`) {
				t.Fatalf("missing folder error text: %q", got)
			}
			entries, err := os.ReadDir(".")
			if err != nil {
				t.Fatal(err)
			}
			if len(entries) != 0 {
				t.Fatalf("files written without a flag folder: %v", entries)
			}
		})
	}
}
