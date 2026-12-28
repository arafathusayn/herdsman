package update

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

const fakeGoreleaser = `#!/bin/bash
mkdir -p dist/homebrew/Casks
n=$(cat "$FAKE/count" 2>/dev/null || echo 0); n=$((n+1)); echo "$n" > "$FAKE/count"
if [ "${DIFFER:-}" = 1 ]; then echo "$n" > dist/a.tar.gz; else echo same > dist/a.tar.gz; fi
(cd dist && shasum -a 256 a.tar.gz > checksums.txt)
printf '%s\n' "${CASK:-cask \"herdsman\" do}" "  version \"${CASK_VERSION:-1.2.3}\"" ${CASK_DIFFERS:+"  sha256 \"$n\""} '  binary "herdsman"' 'end' > dist/homebrew/Casks/herdsman.rb
echo "goreleaser $GOCACHE $ZIG_GLOBAL_CACHE_DIR $ZIG_LOCAL_CACHE_DIR $*" >> "$FAKE/log"
`

const fakeLogger = `#!/bin/bash
echo "$(basename "$0") $*" >> "$FAKE/log"
`

// fakeGo signs.
const fakeGo = fakeLogger + `echo sig > dist/checksums.txt.sig
`

// fakeGit says that an annotated tag names $TAGGED.
const fakeGit = fakeLogger + `[ "$1" != ls-remote ] || printf 'object\trefs/tags/v\n%s\trefs/tags/v^{}\n' "${TAGGED:-built}"
`

// releaseBench is a checkout with fake goreleaser, gh, git and go on PATH.
type releaseBench struct {
	dir, fake, state string
	env              []string
}

func newReleaseBench(t *testing.T, extra ...string) *releaseBench {
	t.Helper()
	b := &releaseBench{dir: t.TempDir(), fake: t.TempDir(), state: t.TempDir()}
	for name, body := range map[string]string{"goreleaser": fakeGoreleaser, "gh": fakeLogger, "git": fakeGit, "go": fakeGo} {
		if err := os.WriteFile(filepath.Join(b.fake, name), []byte(body), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	b.env = append(os.Environ(),
		"FAKE="+b.fake, "RELEASE_STATE="+b.state,
		"GORELEASER="+filepath.Join(b.fake, "goreleaser"),
		"PATH="+b.fake+":"+os.Getenv("PATH"),
		"HOMEBREW_TAP_SSH_KEY=tap-secret",
		"GITHUB_SHA=built",
	)
	b.env = append(b.env, extra...)
	return b
}

func (b *releaseBench) run(t *testing.T, args ...string) (string, error) {
	t.Helper()
	script, err := filepath.Abs("../../.github/scripts/release-tag.sh")
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("/bin/bash", append([]string{script}, args...)...)
	cmd.Dir = b.dir
	cmd.Env = b.env
	out, err := cmd.CombinedOutput()
	return string(out), err
}

// build does what the jobs of the workflow do before they publish: two builds, the
// comparison and the signature.
func (b *releaseBench) build(t *testing.T) (string, error) {
	t.Helper()
	all := ""
	for _, step := range [][]string{{"build"}, {"build"}, {"compare", "first"}, {"sign"}} {
		out, err := b.run(t, step...)
		all += out
		if err != nil {
			return all, err
		}
		if first := filepath.Join(b.dir, "first"); step[0] == "build" {
			if _, err := os.Stat(first); err != nil {
				if err := os.Rename(filepath.Join(b.dir, "dist"), first); err != nil {
					t.Fatal(err)
				}
			}
		}
	}
	return all, nil
}

func (b *releaseBench) log(t *testing.T) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(b.fake, "log"))
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	return string(data)
}

func TestPublishSendsTheComparedBytesWithoutRebuilding(t *testing.T) {
	b := newReleaseBench(t, "CASK_VERSION=1.2.3-rc.1")
	if out, err := b.build(t); err != nil {
		t.Fatalf("build: %v\n%s", err, out)
	}
	if out, err := b.run(t, "publish", "v1.2.3-rc.1"); err != nil {
		t.Fatalf("publish: %v\n%s", err, out)
	}
	log := b.log(t)
	if n := strings.Count(log, "goreleaser "); n != 2 {
		t.Fatalf("%d builds, want 2:\n%s", n, log)
	}
	wantAll(t, "log", log,
		"--skip=publish", "cache-go "+b.state+"/cache-zig "+b.state+"/cache-zig ", "releasetool sign",
		"gh release create v1.2.3-rc.1", "dist/a.tar.gz", "dist/checksums.txt dist/checksums.txt.sig", "--verify-tag", "--prerelease",
		" push origin main",
	)
	if strings.Index(log, "gh release") > strings.Index(log, " push origin main") {
		t.Fatalf("the cask went out before the release:\n%s", log)
	}
}

func TestPublishFinalReleaseIsNotAPrerelease(t *testing.T) {
	b := newReleaseBench(t)
	b.build(t)
	if out, err := b.run(t, "publish", "v1.2.3"); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if strings.Contains(b.log(t), "--prerelease") {
		t.Fatal("a final release was marked as a prerelease")
	}
}

const previewCask = `cask "herdsman@preview" do
  version "%s"
  conflicts_with cask: "herdsman"

  binary "herdsman"
end
`

// A release candidate must not reach people who follow the stable cask, and a
// final release must reach people who follow the preview. Neither moves the
// preview to an older version, whichever run finishes last.
func TestPublishWritesTheCaskOfTheChannel(t *testing.T) {
	for name, c := range map[string]struct {
		tag, preview   string
		stable, change bool
	}{
		"candidate, no preview yet":            {tag: "v1.2.3-rc.5", change: true},
		"candidate over an older one":          {tag: "v1.2.3-rc.10", preview: "1.2.3-rc.9", change: true},
		"candidate over an older final":        {tag: "v1.2.3-rc.1", preview: "1.2.2", change: true},
		"late candidate after a newer one":     {tag: "v1.2.3-rc.9", preview: "1.2.3-rc.10"},
		"late candidate after its final":       {tag: "v1.2.3-rc.5", preview: "1.2.3"},
		"final, no preview yet":                {tag: "v1.2.3", stable: true, change: true},
		"final over its candidate":             {tag: "v1.2.3", preview: "1.2.3-rc.10", stable: true, change: true},
		"final over itself":                    {tag: "v1.2.3", preview: "1.2.3", stable: true, change: true},
		"final while a later candidate is out": {tag: "v1.2.3", preview: "1.10.0-rc.1", stable: true},
	} {
		t.Run(name, func(t *testing.T) {
			version := strings.TrimPrefix(c.tag, "v")
			b := newReleaseBench(t, "CASK_VERSION="+version)
			casks := filepath.Join(b.state, "tap", "Casks")
			if err := os.MkdirAll(casks, 0o755); err != nil {
				t.Fatal(err)
			}
			write := func(file, body string) {
				if err := os.WriteFile(filepath.Join(casks, file), []byte(body), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			write("herdsman.rb", "old stable\n")
			old := fmt.Sprintf("  version %q\n", c.preview)
			if c.preview != "" {
				write("herdsman@preview.rb", old)
			}
			if out, err := b.build(t); err != nil {
				t.Fatalf("build: %v\n%s", err, out)
			}
			if out, err := b.run(t, "publish", c.tag); err != nil {
				t.Fatalf("publish: %v\n%s", err, out)
			}
			read := func(file string) string {
				data, err := os.ReadFile(filepath.Join(casks, file))
				if err != nil {
					t.Fatal(err)
				}
				return string(data)
			}
			if changed := read("herdsman.rb") != "old stable\n"; changed != c.stable {
				t.Errorf("stable cask changed: %v, want %v", changed, c.stable)
			}
			want := old
			if c.change {
				want = fmt.Sprintf(previewCask, version)
			}
			if got := read("herdsman@preview.rb"); got != want {
				t.Errorf("preview cask:\n%s\nwant:\n%s", got, want)
			}
			if pushed := strings.Contains(b.log(t), " push origin main"); pushed != (c.stable || c.change) {
				t.Errorf("pushed to the tap: %v", pushed)
			}
		})
	}
}

func TestPublishStopsOnTheWrongCask(t *testing.T) {
	for name, c := range map[string]struct{ env, tag string }{
		"another name":             {`CASK=cask "renamed" do`, "v1.2.3"},
		"final tag, candidate":     {"CASK_VERSION=1.2.3-rc.1", "v1.2.3"},
		"candidate tag, final":     {"CASK_VERSION=1.2.3", "v1.2.3-rc.1"},
		"candidate tag, other one": {"CASK_VERSION=1.2.3-rc.1", "v1.2.3-rc.2"},
	} {
		t.Run(name, func(t *testing.T) {
			b := newReleaseBench(t, c.env)
			if out, err := b.build(t); err != nil {
				t.Fatalf("build: %v\n%s", err, out)
			}
			if out, err := b.run(t, "publish", c.tag); err == nil {
				t.Fatalf("published:\n%s", out)
			}
			if log := b.log(t); strings.Contains(log, "gh ") || strings.Contains(log, "git ") {
				t.Fatalf("something was published:\n%s", log)
			}
		})
	}
}

func TestDifferingBuildsNeverReachPublishing(t *testing.T) {
	for _, what := range []string{"DIFFER=1", "CASK_DIFFERS=1"} {
		t.Run(what, func(t *testing.T) { differingBuilds(t, what) })
	}
}

func differingBuilds(t *testing.T, what string) {
	b := newReleaseBench(t, what)
	if out, err := b.build(t); err == nil {
		t.Fatalf("two different builds passed:\n%s", out)
	}
	if _, err := b.run(t, "publish", "v1.2.3"); err == nil {
		t.Fatal("publish ran after a failed comparison")
	}
	if log := b.log(t); strings.Contains(log, "gh ") || strings.Contains(log, "git ") {
		t.Fatalf("something was published:\n%s", log)
	}
}

func TestPublishRefusesFilesChangedAfterTheComparison(t *testing.T) {
	for name, change := range map[string]func(dir string) error{
		"archive":      func(d string) error { return os.WriteFile(filepath.Join(d, "dist/a.tar.gz"), []byte("evil"), 0o644) },
		"list":         func(d string) error { return os.WriteFile(filepath.Join(d, "dist/checksums.txt"), []byte("x"), 0o644) },
		"no signature": func(d string) error { return os.Remove(filepath.Join(d, "dist/checksums.txt.sig")) },
		"cask": func(d string) error {
			return os.WriteFile(filepath.Join(d, "dist/homebrew/Casks/herdsman.rb"), []byte("cask \"herdsman\" do\n  version \"1.2.3\"\n  sha256 \"evil\"\n  binary \"herdsman\"\nend\n"), 0o644)
		},
		"no cask": func(d string) error { return os.Remove(filepath.Join(d, "dist/homebrew/Casks/herdsman.rb")) },
	} {
		t.Run(name, func(t *testing.T) {
			b := newReleaseBench(t)
			if out, err := b.build(t); err != nil {
				t.Fatalf("%v\n%s", err, out)
			}
			if err := change(b.dir); err != nil {
				t.Fatal(err)
			}
			if out, err := b.run(t, "publish", "v1.2.3"); err == nil {
				t.Fatalf("published:\n%s", out)
			}
			if strings.Contains(b.log(t), "gh release") {
				t.Fatal("the release was created")
			}
		})
	}
}

func TestReleaseScriptUsageAndSecrets(t *testing.T) {
	b := newReleaseBench(t)
	if _, err := b.run(t); err == nil {
		t.Error("no arguments were accepted")
	}
	b.build(t)
	if _, err := b.run(t, "publish"); err == nil {
		t.Error("publish without a tag was accepted")
	}
	out, err := b.run(t, "publish", "v1.2.3")
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if strings.Contains(out, "tap-secret") || strings.Contains(b.log(t), "tap-secret") {
		t.Fatal("the tap key was printed")
	}
}

func TestATagThatMovedIsNotPublished(t *testing.T) {
	b := newReleaseBench(t, "CASK_VERSION=1.2.3", "TAGGED=other")
	if out, err := b.build(t); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	out, err := b.run(t, "publish", "v1.2.3")
	if err == nil || !strings.Contains(out, "names other now") || strings.Contains(b.log(t), "gh release") || strings.Contains(b.log(t), "push") {
		t.Fatalf("%v\n%s\n%s", err, out, b.log(t))
	}
}

func TestAFileThatIsNotTheComparedOneIsNotSigned(t *testing.T) {
	b := newReleaseBench(t)
	for range 2 {
		if out, err := b.run(t, "build"); err != nil {
			t.Fatalf("%v\n%s", err, out)
		}
	}
	if _, err := b.run(t, "sign"); err == nil {
		t.Error("a build that nobody compared was signed")
	}
	if err := os.CopyFS(filepath.Join(b.dir, "first"), os.DirFS(filepath.Join(b.dir, "dist"))); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(b.dir, "dist/a.tar.gz"), []byte("evil"), 0o644); err != nil {
		t.Fatal(err)
	}
	if out, err := b.run(t, "compare", "first"); err == nil {
		t.Errorf("an archive with another checksum passed:\n%s", out)
	}
	if strings.Contains(b.log(t), "releasetool sign") {
		t.Error("it was signed")
	}
}

// Only the last job has a key or a right to write, and it waits for all the others.
func TestReleaseWorkflowOrder(t *testing.T) {
	const f = ".github/workflows/release.yml"
	text := repoFile(t, f)
	before, publish, ok := strings.Cut(text, "\n  publish:\n")
	if !ok {
		t.Fatal("no job publish at the end")
	}
	wantAll(t, f, before, "permissions:\n  contents: read\n", "run: make vuln", "build: [first, second]",
		"run: .github/scripts/release-tools.sh", "release-tag.sh build", "run: .github/scripts/release-binaries.sh",
		"GORELEASER_CURRENT_TAG: ${{ github.ref_name }}")
	for _, no := range []string{"secrets.", ": write"} {
		if strings.Contains(before, no) {
			t.Errorf("a job before publish has %q", no)
		}
	}
	wantAll(t, f, publish, "needs: [advisories, build]")
	at := 0
	for _, step := range []string{"release-tag.sh compare first", "release-tag.sh sign", "attest-build-provenance", "release-tag.sh publish"} {
		i := strings.Index(publish[at:], step)
		if i < 0 {
			t.Fatalf("publish lacks %q, or has it too early", step)
		}
		at += i
	}
	if n, m := strings.Count(text, `git merge-base --is-ancestor "$GITHUB_SHA" origin/main`), strings.Count(text, "runs-on:"); n != m {
		t.Errorf("%d of %d jobs look whether the commit is on main", n, m)
	}
	for _, skip := range []string{" if:", "continue-on-error"} {
		if strings.Contains(text, skip) {
			t.Errorf("a step of the release can be left out: %q", skip)
		}
	}
	if strings.Contains(publish, "release-tag.sh build") || strings.Contains(text, "goreleaser release") {
		t.Error("the workflow builds outside the compared builds")
	}
}

// A server that gives something else than the pinned file is not believed.
func TestReleaseToolsRefuseAnotherFile(t *testing.T) {
	fake, tools := t.TempDir(), t.TempDir()
	curl := `#!/bin/bash
echo "$*" >> "$FAKE/log"
while [ "$1" != -o ]; do shift; done
echo evil > "$2"
`
	if err := os.WriteFile(filepath.Join(fake, "curl"), []byte(curl), 0o755); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("/bin/bash", "../../.github/scripts/release-tools.sh")
	cmd.Env = append(os.Environ(), "FAKE="+fake, "RELEASE_TOOLS="+tools, "PATH="+fake+":"+os.Getenv("PATH"))
	out, err := cmd.CombinedOutput()
	if err == nil || !strings.Contains(string(out), "no server gave the right") {
		t.Fatalf("%v\n%s", err, out)
	}
	if left, _ := os.ReadDir(filepath.Join(tools, "bin")); len(left) != 0 {
		t.Errorf("installed: %v", left)
	}
}

func TestReleaseToolsAreTheVersionsOfTheMakefile(t *testing.T) {
	version := scriptValue(t, "goreleaser_version")
	if !strings.Contains(repoFile(t, "Makefile"), "github.com/goreleaser/goreleaser/v2@v"+version+"\n") {
		t.Errorf("the Makefile does not name goreleaser %s", version)
	}
}

// scriptValue is a variable at the top of release-tools.sh.
func scriptValue(t *testing.T, name string) string {
	t.Helper()
	for line := range strings.Lines(repoFile(t, ".github/scripts/release-tools.sh")) {
		if value, ok := strings.CutPrefix(line, name+"="); ok {
			return strings.Fields(value)[0]
		}
	}
	t.Fatalf("release-tools.sh has no %s", name)
	return ""
}

func sbomBlock(t *testing.T) string {
	t.Helper()
	text := repoFile(t, ".goreleaser.yaml")
	start, end := strings.Index(text, "sboms:"), strings.Index(text, "# release-tag.sh signs")
	if start < 0 || end < start {
		t.Fatal("no sboms block")
	}
	return text[start:end]
}

// GoReleaser gives an SBOM command a scrubbed environment, so the repository
// mode has to be stated there.
func TestSBOMCommandRunsOffline(t *testing.T) {
	wantAll(t, "sboms", sbomBlock(t), "env:", "GOFLAGS=-mod=vendor", "GOPROXY=off", "GOCACHE=", "--zig-version")
}

func TestSBOMZigVersionMatchesTheBuild(t *testing.T) {
	version := scriptValue(t, "zig_version")
	if !strings.Contains(sbomBlock(t), "- "+version+"\n") {
		t.Fatalf("the SBOM does not name zig %s", version)
	}
}

func TestStaticLinkComponents(t *testing.T) {
	got := StaticLinkComponents("0.17.0")
	want := map[string]string{"musl": "MIT", "zig-compiler-rt": "MIT"}
	if len(got) != len(want) {
		t.Fatalf("%+v", got)
	}
	for _, c := range got {
		if want[c.Name] != c.License || !strings.Contains(c.Version, "0.17.0") || c.Upstream == "" {
			t.Errorf("%+v", c)
		}
	}
}
