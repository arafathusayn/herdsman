package update

import (
	"crypto/sha256"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// The tools that a release calls, except git, which is the real one. FAKE is their
// folder. The script starts goreleaser without any variable of the shell, so its path
// is written into it.
var fakeReleaseTools = map[string]string{
	"uname": `echo Darwin`,
	"zig":   `echo 8.8.8`,
	"bun":   `echo 7.7.7`,
	"go": `case "$1" in
env) echo go9.9.9 ;;
version) cat "$3" ;;
*)
  echo "go $*" >>"$FAKE/log"
  if [ "$3" = sign ]; then echo sig >dist/checksums.txt.sig; else grep -qx sig dist/checksums.txt.sig; fi ;;
esac`,
	// It keeps one release: its files in draft/, and whether it is public. The file
	// others holds more releases, and lose names a command whose answer gets lost.
	"gh": `echo "gh $*" >>"$FAKE/log"
release() {
  for f in "$FAKE"/draft/*; do
    jq -n --arg n "$(basename "$f")" --arg d "sha256:$(shasum -a 256 "$f" | cut -d ' ' -f 1)" '{name: $n, state: "uploaded", digest: $d}'
  done | jq -s --arg t "$(cat "$FAKE/tag")" --argjson d "$([ -f "$FAKE/public" ] && echo false || echo true)" '{id: 5, tag_name: $t, draft: $d, html_url: "https://own", assets: .}'
}
api() {
  local path= query=. method=GET input=
  while [ $# -gt 0 ]; do
    case $1 in
    --jq) query=$2; shift ;;
    -X) method=$2; shift ;;
    -H) shift ;;
    --input) input=$2; shift ;;
    -f | -F) if [ "$2" = draft=false ]; then touch "$FAKE/public"; fi; shift ;;
    --*) ;;
    *) path=$1 ;;
    esac
    shift
  done
  case $method:$path in
  GET:*/releases) { if [ -f "$FAKE/tag" ]; then release; fi; cat "$FAKE/others" 2>/dev/null; } | jq -s . | jq -r "$query" ;;
  GET:*/releases/5) release | jq -r "$query" ;;
  PATCH:*/releases/5) ;;
  "POST:https://uploads.github.com/repos/arafathusayn/herdsman/releases/5/assets?name="*)
    # GitHub refuses a second file of one name.
    [ ! -f "$FAKE/draft/${path#*name=}" ] && cp "$input" "$FAKE/draft/${path#*name=}" ;;
  *) exit 1 ;;
  esac
}
case "$1 $2" in
"api "*) shift; api "$@" || exit ;;
"release create")
  echo "$3" >"$FAKE/tag"
  for f in "$@"; do
    case $f in
    */CHANGELOG.md) ;;
    */*) cp "$f" "$FAKE/draft/" ;;
    esac
  done ;;
"release download") cp "$FAKE"/draft/* dist/ ;;
"release upload")
  # With --clobber, the real one deletes the old file before it uploads.
  rm -f "$FAKE/draft/$(basename "$4")"
  [ ! -f "$FAKE/public" ] || exit 1
  cp "$4" "$FAKE/draft/" ;;
"release delete-asset") rm "$FAKE/draft/$4" ;;
esac
[ "$1 $2" != "$(cat "$FAKE/lose" 2>/dev/null)" ]`,
	"goreleaser": `if [ "$1" = --version ]; then echo "GitVersion:    v6.6.6"; exit; fi
fake='FOLDER'
echo "goreleaser secret=[$HOMEBREW_TAP_SSH_KEY$HERDSMAN_BUILD_TAGS] $GOCACHE $ZIG_GLOBAL_CACHE_DIR $ZIG_LOCAL_CACHE_DIR $*" >>"$fake/log"
if [ -f "$fake/broken" ]; then echo "the build broke"; exit 1; fi
v=${GORELEASER_CURRENT_TAG#v}
mkdir -p dist/homebrew/Casks
cd dist
archive=; cask=
case "$(cat "$fake/differ" 2>/dev/null)" in archive) archive=$PWD ;; cask) cask=$PWD ;; esac
echo changes >CHANGELOG.md
echo sbom >"herdsman_$v.spdx.json"
for os in darwin linux; do
  for arch in amd64 arm64; do
    # As go version -m prints it.
    printf '%b\n' "herdsman: go9.9.9" '\tpath\tm/cmd/herdsman' '\tmod\tm\tv1.2.3' '\tdep\tother\tv1.0.0\th1:x=' \
      "\tbuild\t-ldflags=\"-s -w -extldflags '-static -s'\"" "\tbuild\tGOARCH=$arch" "\tbuild\tGOOS=$os" \
      "\tbuild\tvcs.revision=$(git rev-parse HEAD)" '\tbuild\tvcs.modified=false' "$archive" >herdsman
    touch -t 202601010000 herdsman
    tar -cf - herdsman | gzip -n >"herdsman_${v}_${os}_$arch.tar.gz"
  done
done
rm herdsman
shasum -a 256 *.tar.gz *.json >checksums.txt
if [ -f "$fake/version" ]; then v=$(cat "$fake/version"); fi
name=herdsman
if [ -f "$fake/name" ]; then name=$(cat "$fake/name"); fi
printf '%s\n' "cask \"$name\" do" "  version \"$v\"" ${cask:+"# $cask"} '  binary "herdsman"' end >homebrew/Casks/herdsman.rb`,
}

// releaseBench is a repository with a bare remote, a Homebrew tap, and the tools above.
// Its machine stages a release; its runner publishes one, as release.yml does.
type releaseBench struct {
	machine, runner, remote, tap, fake, state, commit string
	env                                               []string
}

func newReleaseBench(t *testing.T) *releaseBench {
	t.Helper()
	root := t.TempDir()
	at := func(name string) string { return filepath.Join(root, name) }
	b := &releaseBench{machine: at("machine"), runner: at("runner"), remote: at("remote.git"), tap: at("tap.git"), fake: at("fake"), state: at("state")}
	for _, dir := range []string{b.fake, b.state, filepath.Join(b.fake, "draft"), filepath.Join(b.fake, "bin")} {
		mustDo(t, os.MkdirAll(dir, 0o755))
	}
	for name, body := range fakeReleaseTools {
		body = strings.ReplaceAll(body, "FOLDER", b.fake)
		mustDo(t, os.WriteFile(filepath.Join(b.fake, "bin", name), []byte("#!/bin/bash\n"+body+"\n"), 0o755))
	}
	b.env = append(os.Environ(),
		"FAKE="+b.fake, "RELEASE_STATE="+b.state, "RELEASE_REMOTE="+b.remote,
		"GORELEASER="+filepath.Join(b.fake, "bin", "goreleaser"),
		"PATH="+filepath.Join(b.fake, "bin")+":"+os.Getenv("PATH"),
		"HOMEBREW_TAP_SSH_KEY=tap-secret", "HERDSMAN_BUILD_TAGS=cgoprobe",
		"GIT_AUTHOR_NAME=a", "GIT_AUTHOR_EMAIL=a@users.noreply.github.com",
		"GIT_COMMITTER_NAME=a", "GIT_COMMITTER_EMAIL=a@users.noreply.github.com",
		"GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_COUNT=1",
		"GIT_CONFIG_KEY_0=url."+b.tap+".insteadOf",
		"GIT_CONFIG_VALUE_0=git@github.com:arafathusayn/homebrew-tap.git",
	)
	b.git(t, root, "init", "-q", "--bare", "-b", "main", b.remote)
	b.git(t, root, "init", "-q", "--bare", "-b", "main", b.tap)
	b.git(t, root, "init", "-q", "-b", "main", b.machine)
	for name, body := range map[string]string{
		"go.mod":                              "module m\n\ntoolchain go9.9.9\n",
		".goreleaser.yaml":                    "      - --zig-version\n      # why\n      - 8.8.8\n      - --root\n",
		"Makefile":                            "GORELEASER := github.com/goreleaser/goreleaser/v2@v6.6.6\nvuln:\n\t@echo vuln >>\"$$FAKE/log\"\n\t@if [ -f \"$$FAKE/vulnerable\" ]; then echo an advisory; exit 1; fi\n",
		".gitignore":                          "dist/\n",
		".githooks/pre-push":                  "#!/bin/bash\necho \"hook $(cat)\" >>\"$FAKE/log\"\nif [ -f \"$FAKE/untested\" ]; then echo a check failed; exit 1; fi\n",
		".github/scripts/release-binaries.sh": "#!/bin/bash\nls dist/checksums.txt\n",
	} {
		file := filepath.Join(b.machine, name)
		mustDo(t, os.MkdirAll(filepath.Dir(file), 0o755))
		mustDo(t, os.WriteFile(file, []byte(body), 0o755))
	}
	b.commitAll(t, b.machine, b.remote)
	b.commit = strings.TrimSpace(b.git(t, b.machine, "rev-parse", "HEAD"))
	b.seedTap(t, map[string]string{"herdsman.rb": "old stable\n"})
	return b
}

func mustDo(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func (b *releaseBench) git(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir, cmd.Env = dir, b.env
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return string(out)
}

func (b *releaseBench) commitAll(t *testing.T, dir, remote string) {
	t.Helper()
	b.git(t, dir, "add", "-A")
	b.git(t, dir, "commit", "-q", "-m", "change")
	b.git(t, dir, "push", "-q", remote, "HEAD:main")
}

// seedTap makes the casks that are public before the release.
func (b *releaseBench) seedTap(t *testing.T, casks map[string]string) {
	t.Helper()
	dir := t.TempDir()
	b.git(t, dir, "init", "-q", "-b", "main")
	mustDo(t, os.Mkdir(filepath.Join(dir, "Casks"), 0o755))
	for name, body := range casks {
		mustDo(t, os.WriteFile(filepath.Join(dir, "Casks", name), []byte(body), 0o644))
	}
	b.git(t, dir, "add", "-A")
	b.git(t, dir, "commit", "-q", "-m", "casks")
	b.git(t, dir, "push", "-q", "-f", b.tap, "HEAD:main")
}

func (b *releaseBench) tell(t *testing.T, name, body string) {
	t.Helper()
	mustDo(t, os.WriteFile(filepath.Join(b.fake, name), []byte(body), 0o644))
}

func (b *releaseBench) run(t *testing.T, dir, name string, args ...string) (string, error) {
	t.Helper()
	script, err := filepath.Abs("../../.github/scripts/" + name)
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("/bin/bash", append([]string{script}, args...)...)
	cmd.Dir, cmd.Env = dir, append(b.env, "GITHUB_SHA="+b.commit)
	out, err := cmd.CombinedOutput()
	return string(out), err
}

func (b *releaseBench) stage(t *testing.T, args ...string) (string, error) {
	t.Helper()
	return b.run(t, b.machine, "release-stage.sh", args...)
}

func (b *releaseBench) mustStage(t *testing.T, tag string) {
	t.Helper()
	if out, err := b.stage(t, tag); err != nil {
		t.Fatalf("stage: %v\n%s", err, out)
	}
}

// release does the steps of release.yml on a new runner, and stops at the first that
// fails. As the checkout action does, it leaves the tag without its message. What
// before holds for a step happens just before it.
func (b *releaseBench) release(t *testing.T, tag string, before ...map[string]func()) (string, error) {
	t.Helper()
	for _, old := range []string{b.runner, b.state} {
		mustDo(t, os.RemoveAll(old))
	}
	mustDo(t, os.Mkdir(b.state, 0o755))
	b.git(t, filepath.Dir(b.runner), "clone", "-q", b.remote, b.runner)
	b.git(t, b.runner, "tag", "-f", tag, b.commit)
	all := ""
	for _, step := range []string{"fetch", "sign", "publish"} {
		for _, m := range before {
			if change := m[step]; change != nil {
				change()
			}
		}
		out, err := b.run(t, b.runner, "release-tag.sh", step, tag)
		all += out
		if err != nil {
			return all, err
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

func (b *releaseBench) hasTag(t *testing.T, tag string) bool {
	t.Helper()
	return b.git(t, b.machine, "ls-remote", b.remote, "refs/tags/"+tag) != ""
}

func (b *releaseBench) isPublic() bool {
	_, err := os.Stat(filepath.Join(b.fake, "public"))
	return err == nil
}

// refused fails the test unless the run stopped for the given reason before anything
// was signed, made public or sent to Homebrew.
func (b *releaseBench) refused(t *testing.T, out string, err error, want string) {
	t.Helper()
	log := b.log(t)
	if err == nil || !strings.Contains(out, want) {
		t.Errorf("want a stop with %q, got %v\n%s", want, err, out)
	}
	if b.isPublic() || strings.Contains(log, "releasetool sign") {
		t.Errorf("it was signed or published:\n%s", log)
	}
	if n := strings.TrimSpace(b.git(t, b.tap, "rev-list", "--count", "main")); n != "1" {
		t.Error("the tap changed")
	}
}

func TestStageUploadsADraftAndTagsItsDigests(t *testing.T) {
	t.Parallel()
	b := newReleaseBench(t)
	b.mustStage(t, "v1.2.3-rc.1")
	log := b.log(t)
	if n := strings.Count(log, "goreleaser secret=[] "); n != 2 {
		t.Fatalf("%d builds without a variable of the shell, want 2:\n%s", n, log)
	}
	caches := map[string]bool{}
	for _, m := range regexp.MustCompile(`(?m)^goreleaser \S+ (\S+) (\S+) (\S+) release --clean --skip=publish$`).FindAllStringSubmatch(log, -1) {
		for _, dir := range m[1:] {
			caches[dir] = true
		}
	}
	if len(caches) != 6 {
		t.Errorf("the builds share a cache:\n%s", log)
	}
	wantAll(t, "log", log, "hook refs/tags/v1.2.3-rc.1 "+b.commit, "\nvuln\n", "--draft --target "+b.commit, "--prerelease")
	message := b.git(t, b.remote, "tag", "-l", "--format=%(contents)", "v1.2.3-rc.1")
	for name, file := range map[string]string{"checksums-sha256": "checksums.txt", "cask-sha256": "herdsman.rb"} {
		data, err := os.ReadFile(filepath.Join(b.fake, "draft", file))
		mustDo(t, err)
		if want := fmt.Sprintf("%s: %x\n", name, sha256.Sum256(data)); !strings.Contains(message, want) {
			t.Errorf("the tag lacks %q:\n%s", want, message)
		}
	}
}

func TestStageDryRunLeavesTheMachineAlone(t *testing.T) {
	t.Parallel()
	b := newReleaseBench(t)
	out, err := b.stage(t, "--dry-run", "v1.2.3")
	if err != nil || !strings.Contains(out, "the two builds are identical") {
		t.Fatalf("%v\n%s", err, out)
	}
	if log := b.log(t); strings.Contains(log, "gh ") || b.hasTag(t, "v1.2.3") || b.git(t, b.machine, "tag") != "" {
		t.Errorf("a dry run did more than build:\n%s", log)
	}
}

const left = `{"id": 7, "tag_name": "v1.2.3", "draft": true, "html_url": "https://left", "assets": []}`

func TestStageStopsBeforeAnythingLeavesTheMachine(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		tag, want string
		change    func(t *testing.T, b *releaseBench)
	}{
		"archives differ": {want: "the two builds differ", change: func(t *testing.T, b *releaseBench) { b.tell(t, "differ", "archive\n") }},
		"casks differ":    {want: "the two builds differ", change: func(t *testing.T, b *releaseBench) { b.tell(t, "differ", "cask\n") }},
		"a build fails":   {want: "the build broke", change: func(t *testing.T, b *releaseBench) { b.tell(t, "broken", "") }},
		"vuln fails":      {want: "an advisory", change: func(t *testing.T, b *releaseBench) { b.tell(t, "vulnerable", "") }},
		"checks fail":     {want: "a check failed", change: func(t *testing.T, b *releaseBench) { b.tell(t, "untested", "") }},
		"a draft is left": {want: "https://left", change: func(t *testing.T, b *releaseBench) { b.tell(t, "others", left) }},
		"not a version":   {tag: "1.2", want: "usage:"},
		"uncommitted file": {want: "not in a commit", change: func(t *testing.T, b *releaseBench) {
			b.git(t, b.machine, "config", "status.showUntrackedFiles", "no")
			mustDo(t, os.WriteFile(filepath.Join(b.machine, "new"), nil, 0o644))
		}},
		"not on main": {want: "is not on main", change: func(t *testing.T, b *releaseBench) {
			b.git(t, b.machine, "commit", "-q", "--allow-empty", "-m", "local")
		}},
		"tag exists": {want: "exists already", change: func(t *testing.T, b *releaseBench) {
			b.git(t, b.machine, "push", "-q", b.remote, "HEAD:refs/tags/v1.2.3")
		}},
		"private address": {want: "private address", change: func(_ *testing.T, b *releaseBench) {
			b.env = append(b.env, "GIT_COMMITTER_EMAIL=me@example.test")
		}},
		"other zig": {want: "the installed zig is not", change: func(t *testing.T, b *releaseBench) {
			mustDo(t, os.WriteFile(filepath.Join(b.fake, "bin", "zig"), []byte("#!/bin/bash\necho 8.8.9\n"), 0o755))
		}},
		"other go": {want: "the installed Go is not", change: func(t *testing.T, b *releaseBench) {
			mustDo(t, os.WriteFile(filepath.Join(b.fake, "bin", "go"), []byte("#!/bin/bash\necho go9.9.8\n"), 0o755))
		}},
		"other goreleaser": {want: "is not version 6.6.6", change: func(t *testing.T, b *releaseBench) {
			mustDo(t, os.WriteFile(filepath.Join(b.fake, "bin", "goreleaser"), []byte("#!/bin/bash\necho GitVersion: v6.6.60\n"), 0o755))
		}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			b := newReleaseBench(t)
			if c.change != nil {
				c.change(t, b)
			}
			if c.tag == "" {
				c.tag = "v1.2.3"
			}
			existed := b.hasTag(t, c.tag)
			out, err := b.stage(t, c.tag)
			b.refused(t, out, err, c.want)
			if strings.Contains(b.log(t), "release create") || b.hasTag(t, c.tag) != existed {
				t.Errorf("something left the machine:\n%s", b.log(t))
			}
		})
	}
}

func TestStageTakesBackATagThatWasNotPushed(t *testing.T) {
	t.Parallel()
	b := newReleaseBench(t)
	hook := filepath.Join(b.remote, "hooks", "pre-receive")
	mustDo(t, os.MkdirAll(filepath.Dir(hook), 0o755))
	mustDo(t, os.WriteFile(hook, []byte("#!/bin/bash\nexit 1\n"), 0o755))
	out, err := b.stage(t, "v1.2.3")
	b.refused(t, out, err, "nothing is released")
	if b.git(t, b.machine, "tag") != "" {
		t.Error("the local tag is left")
	}
}

// The tag can arrive although the push fails, as when the connection ends too early.
func TestStageLooksWhetherAFailedPushArrived(t *testing.T) {
	t.Parallel()
	const git = `#!/bin/bash
real=$(PATH=${PATH#*:} command -v git)
"$real" "$@" || exit
case "$*" in
push*refs/tags/*) touch "$FAKE/pushed"; exit 1 ;;
ls-remote*) [ ! -f "$FAKE/pushed" ] || [ ! -f "$FAKE/offline" ] ;;
esac
`
	for _, offline := range []bool{false, true} {
		b := newReleaseBench(t)
		mustDo(t, os.WriteFile(filepath.Join(b.fake, "bin", "git"), []byte(git), 0o755))
		if offline {
			b.tell(t, "offline", "")
		}
		out, err := b.stage(t, "v1.2.3")
		if (err != nil) != offline || strings.Contains(out, "nothing is released") {
			t.Errorf("offline %v: %v\n%s", offline, err, out)
		}
		if offline && !strings.Contains(out, "nobody knows") {
			t.Errorf("no word about the doubt:\n%s", out)
		}
		if strings.TrimSpace(b.git(t, b.machine, "tag")) != "v1.2.3" {
			t.Errorf("offline %v: the local tag is gone", offline)
		}
	}
}

func TestReleasePublishesTheStagedFiles(t *testing.T) {
	t.Parallel()
	for tag, pre := range map[string]string{"v1.2.3-rc.1": "true", "v1.2.3": "false"} {
		t.Run(tag, func(t *testing.T) {
			t.Parallel()
			b := newReleaseBench(t)
			b.mustStage(t, tag)
			out, err := b.release(t, tag)
			if err != nil {
				t.Fatalf("%v\n%s", err, out)
			}
			at, log := 0, b.log(t)
			for _, step := range []string{"releasetool sign", "gh api -X POST https://uploads.github.com/repos/arafathusayn/herdsman/releases/5/assets?name=checksums.txt.sig", "gh api repos/arafathusayn/herdsman/releases/5 ", "gh api -X PATCH repos/arafathusayn/herdsman/releases/5 --silent -f tag_name=" + tag + " -F draft=false -F prerelease=" + pre, "gh release delete-asset " + tag + " herdsman.rb"} {
				i := strings.Index(log[at:], step)
				if i < 0 {
					t.Fatalf("no %q, or too early:\n%s", step, log)
				}
				at += i
			}
			if n := strings.Count(log, "goreleaser "); n != 2 {
				t.Errorf("%d builds, want the 2 of the machine", n)
			}
			if strings.Contains(out, "tap-secret") || strings.Contains(log, "tap-secret") {
				t.Error("the tap key was printed")
			}
			if _, err := os.Stat(filepath.Join(b.state, "tap-key")); !os.IsNotExist(err) {
				t.Error("the tap key is left")
			}
		})
	}
}

// A run can stop after the release is public and before Homebrew has the cask. The next
// one leaves the public files and their signature alone.
func TestAReleaseThatStoppedInTheMiddleCanBeStartedAgain(t *testing.T) {
	t.Parallel()
	b := newReleaseBench(t)
	b.mustStage(t, "v1.2.3")
	away := b.tap + ".away"
	mustDo(t, os.Rename(b.tap, away))
	if out, err := b.release(t, "v1.2.3"); err == nil || !b.isPublic() {
		t.Fatalf("it did not stop at the tap: %v\n%s", err, out)
	}
	mustDo(t, os.Rename(away, b.tap))
	if out, err := b.release(t, "v1.2.3"); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if got := b.git(t, b.tap, "show", "main:Casks/herdsman.rb"); !strings.Contains(got, `version "1.2.3"`) {
		t.Errorf("the tap has:\n%s", got)
	}
	log := b.log(t)
	for _, once := range []string{"releasetool sign", "-X POST", "-X PATCH"} {
		if n := strings.Count(log, once); n != 1 {
			t.Errorf("%q ran %d times, want once:\n%s", once, n, log)
		}
	}
	if !strings.Contains(log, "releasetool verify") {
		t.Error("the public signature was not checked")
	}
	if _, err := os.Stat(filepath.Join(b.fake, "draft/herdsman.rb")); !os.IsNotExist(err) {
		t.Error("the cask is still a file of the release")
	}
}

// The last step can work and still report a failure. Then nothing is left to do.
func TestACompleteReleaseCanBeStartedAgain(t *testing.T) {
	t.Parallel()
	b := newReleaseBench(t)
	b.mustStage(t, "v1.2.3")
	b.tell(t, "lose", "release delete-asset")
	if out, err := b.release(t, "v1.2.3"); err == nil {
		t.Fatalf("the lost answer was not noticed:\n%s", out)
	}
	mustDo(t, os.Remove(filepath.Join(b.fake, "lose")))
	before := b.git(t, b.tap, "rev-parse", "main")
	out, err := b.release(t, "v1.2.3")
	if err != nil || !strings.Contains(out, "public and complete") {
		t.Fatalf("%v\n%s", err, out)
	}
	if b.git(t, b.tap, "rev-parse", "main") != before || strings.Count(b.log(t), "releasetool sign") != 1 {
		t.Error("it did something again")
	}
}

// A signature that is there already is never replaced, because the release can become
// public at any moment, and a failed replacement would leave it without one.
func TestASignatureIsNeverReplaced(t *testing.T) {
	t.Parallel()
	const file = "draft/checksums.txt.sig"
	for name, c := range map[string]struct {
		signed string // the signature that an earlier run left in the draft
		step   string // before it, somebody changes the release
		change func(t *testing.T, b *releaseBench)
		want   string // why the run stops; empty when it does not
		keeps  string
	}{
		"draft of an earlier run": {signed: "sig\n", keeps: "sig\n"},
		"wrong one in the draft":  {signed: "evil\n", want: "the signature on the release of v1.2.3 is wrong", keeps: "evil\n"},
		"signed draft becomes public": {signed: "sig\n", step: "publish", want: "changed after", keeps: "sig\n",
			change: func(t *testing.T, b *releaseBench) { b.tell(t, "public", "") }},
		"unsigned draft becomes public": {step: "publish", want: "changed after", keeps: "sig\n",
			change: func(t *testing.T, b *releaseBench) { b.tell(t, "public", "") }},
		"another run signs first": {step: "publish", want: "has a signature now", keeps: "other\n",
			change: func(t *testing.T, b *releaseBench) { b.tell(t, file, "other\n") }},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			b := newReleaseBench(t)
			b.mustStage(t, "v1.2.3")
			if c.signed != "" {
				b.tell(t, file, c.signed)
			}
			before := map[string]func(){}
			if c.change != nil {
				before[c.step] = func() { c.change(t, b) }
			}
			out, err := b.release(t, "v1.2.3", before)
			if (err != nil) != (c.want != "") || !strings.Contains(out, c.want) {
				t.Errorf("want a stop with %q, got %v\n%s", c.want, err, out)
			}
			got, err := os.ReadFile(filepath.Join(b.fake, file))
			if err != nil || string(got) != c.keeps {
				t.Errorf("the release has the signature %q, %v", got, err)
			}
			log := b.log(t)
			if strings.Contains(log, "--clobber") || c.signed != "" && strings.Contains(log, "releasetool sign") {
				t.Errorf("it signed again:\n%s", log)
			}
			if c.want != "" && strings.Contains(log, "-X PATCH") {
				t.Error("it was published")
			}
		})
	}
}

// v1.2.3 stops before its last step, v1.2.4 comes out, and v1.2.3 is started again.
func TestAnOlderFinalReleaseNeverDowngradesHomebrew(t *testing.T) {
	t.Parallel()
	b := newReleaseBench(t)
	b.mustStage(t, "v1.2.3")
	b.tell(t, "lose", "release delete-asset")
	if _, err := b.release(t, "v1.2.3"); err == nil {
		t.Fatal("it did not stop")
	}
	mustDo(t, os.Remove(filepath.Join(b.fake, "lose")))
	b.tell(t, "draft/herdsman.rb", b.git(t, b.tap, "show", "main:Casks/herdsman.rb"))
	newer := "  version \"1.2.4\"\n"
	b.seedTap(t, map[string]string{"herdsman.rb": newer, "herdsman@preview.rb": newer})
	if out, err := b.release(t, "v1.2.3"); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	for _, name := range []string{"herdsman.rb", "herdsman@preview.rb"} {
		if got := b.git(t, b.tap, "show", "main:Casks/"+name); got != newer {
			t.Errorf("%s went back to:\n%s", name, got)
		}
	}
}

// Without its cask file, a release is only complete when Homebrew has it.
func TestAMissingCaskIsNotProofOfCompletion(t *testing.T) {
	t.Parallel()
	for tag, casks := range map[string]map[string]string{
		"v1.2.3":      {"herdsman.rb": "  version \"1.2.2\"\n", "herdsman@preview.rb": "  version \"1.2.3\"\n"},
		"v1.2.3-rc.2": {"herdsman.rb": "  version \"1.2.2\"\n", "herdsman@preview.rb": "  version \"1.2.3-rc.1\"\n"},
	} {
		t.Run(tag, func(t *testing.T) {
			t.Parallel()
			b := newReleaseBench(t)
			b.mustStage(t, tag)
			b.tell(t, "draft/checksums.txt.sig", "sig\n")
			b.tell(t, "public", "")
			mustDo(t, os.Remove(filepath.Join(b.fake, "draft/herdsman.rb")))
			b.seedTap(t, casks)
			out, err := b.release(t, tag)
			if err == nil || !strings.Contains(out, "Homebrew does not have") {
				t.Errorf("%v\n%s", err, out)
			}
		})
	}
}

func TestARerunDoesNotTrustThePublicFiles(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct{ file, body, want string }{
		"signature":    {"checksums.txt.sig", "evil", "the signature on the release of v1.2.3 is wrong"},
		"no signature": {"checksums.txt.sig", "", "does not have exactly"},
		"cask":         {"herdsman.rb", "evil", "herdsman.rb is not the file that the tag names"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			b := newReleaseBench(t)
			b.mustStage(t, "v1.2.3")
			away := b.tap + ".away"
			mustDo(t, os.Rename(b.tap, away))
			if _, err := b.release(t, "v1.2.3"); err == nil {
				t.Fatal("it did not stop at the tap")
			}
			mustDo(t, os.Rename(away, b.tap))
			if c.body == "" {
				mustDo(t, os.Remove(filepath.Join(b.fake, "draft", c.file)))
			} else {
				b.tell(t, "draft/"+c.file, c.body)
			}
			out, err := b.release(t, "v1.2.3")
			if err == nil || !strings.Contains(out, c.want) {
				t.Errorf("%v\n%s", err, out)
			}
			if n := strings.TrimSpace(b.git(t, b.tap, "rev-list", "--count", "main")); n != "1" {
				t.Error("the tap changed")
			}
		})
	}
}

// What changes on GitHub after the files were checked does not become public.
func TestPublishLooksAgainAtTheTagAndTheFiles(t *testing.T) {
	t.Parallel()
	const archive = "draft/herdsman_1.2.3_linux_arm64.tar.gz"
	for name, c := range map[string]struct {
		step, want string
		change     func(t *testing.T, b *releaseBench)
	}{
		"archive replaced": {"publish", "changed after", func(t *testing.T, b *releaseBench) { b.tell(t, archive, "evil") }},
		"file added":       {"publish", "changed after", func(t *testing.T, b *releaseBench) { b.tell(t, "draft/extra", "") }},
		"file removed": {"publish", "changed after", func(t *testing.T, b *releaseBench) {
			mustDo(t, os.Remove(filepath.Join(b.fake, "draft/herdsman_1.2.3.spdx.json")))
		}},
		"other message before signing":    {"sign", "is not the tag that was read", func(t *testing.T, b *releaseBench) { b.retag(t, "", "") }},
		"other message before publishing": {"publish", "is not the tag that was read", func(t *testing.T, b *releaseBench) { b.retag(t, "", "") }},
		"tag gone": {"publish", "is gone now", func(t *testing.T, b *releaseBench) {
			b.git(t, b.machine, "push", "-q", b.remote, ":refs/tags/v1.2.3")
		}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			b := newReleaseBench(t)
			b.mustStage(t, "v1.2.3")
			out, err := b.release(t, "v1.2.3", map[string]func(){c.step: func() { c.change(t, b) }})
			if err == nil || !strings.Contains(out, c.want) || b.isPublic() {
				t.Errorf("public %v, %v\n%s", b.isPublic(), err, out)
			}
			if signed := strings.Contains(b.log(t), "releasetool sign"); signed != (c.step == "publish") {
				t.Errorf("signed: %v", signed)
			}
		})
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
	t.Parallel()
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
			t.Parallel()
			version := strings.TrimPrefix(c.tag, "v")
			b := newReleaseBench(t)
			old := fmt.Sprintf("  version %q\n", c.preview)
			if c.preview != "" {
				b.seedTap(t, map[string]string{"herdsman.rb": "old stable\n", "herdsman@preview.rb": old})
			}
			b.mustStage(t, c.tag)
			if out, err := b.release(t, c.tag); err != nil {
				t.Fatalf("%v\n%s", err, out)
			}
			if changed := b.git(t, b.tap, "show", "main:Casks/herdsman.rb") != "old stable\n"; changed != c.stable {
				t.Errorf("stable cask changed: %v, want %v", changed, c.stable)
			}
			want := old
			if c.change {
				want = fmt.Sprintf(previewCask, version)
			}
			if got := b.git(t, b.tap, "show", "main:Casks/herdsman@preview.rb"); got != want {
				t.Errorf("preview cask:\n%s\nwant:\n%s", got, want)
			}
		})
	}
}

func TestPublishStopsOnTheWrongCask(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct{ file, value, tag, want string }{
		"another name":         {"name", "renamed", "v1.2.3", "not the expected shape"},
		"final tag, candidate": {"version", "1.2.3-rc.1", "v1.2.3", "the build is of version"},
		"candidate tag, final": {"version", "1.2.3", "v1.2.3-rc.1", "the build is of version"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			b := newReleaseBench(t)
			b.tell(t, c.file, c.value)
			b.mustStage(t, c.tag)
			out, err := b.release(t, c.tag)
			if err == nil || !strings.Contains(out, c.want) || b.isPublic() {
				t.Fatalf("%v\n%s", err, out)
			}
		})
	}
}

// Whoever can change the draft after the tag still cannot get a file signed.
func TestFetchRefusesOtherFilesThanTheTagNames(t *testing.T) {
	t.Parallel()
	const archive = "herdsman_1.2.3_linux_arm64.tar.gz"
	write := func(name, body string) func(*testing.T, *releaseBench) {
		return func(t *testing.T, b *releaseBench) { b.tell(t, "draft/"+name, body) }
	}
	// repack puts another binary into the archive, with digests that all fit.
	repack := func(old, new string) func(*testing.T, *releaseBench) {
		return func(t *testing.T, b *releaseBench) {
			script := `set -e
cd "$FAKE/draft"
tar -xzf ` + archive + `
sed 's/` + old + `/` + new + `/' herdsman >h2 && mv h2 herdsman
tar -czf ` + archive + ` herdsman && rm herdsman
shasum -a 256 *.tar.gz *.json >checksums.txt`
			cmd := exec.Command("/bin/bash", "-c", script)
			cmd.Env = b.env
			if out, err := cmd.CombinedOutput(); err != nil {
				t.Fatalf("%v\n%s", err, out)
			}
			b.retag(t, "m\n", "")
		}
	}
	for name, c := range map[string]struct {
		want   string
		change func(*testing.T, *releaseBench)
	}{
		"archive":      {archive + ": FAILED", write(archive, "evil")},
		"cask":         {"herdsman.rb is not the file that the tag names", write("herdsman.rb", "evil")},
		"extra file":   {"the release does not have exactly", write("extra", "")},
		"empty list":   {"checksums.txt does not list exactly", write("checksums.txt", "")},
		"missing file": {"the release does not have exactly", func(t *testing.T, b *releaseBench) { mustDo(t, os.Remove(filepath.Join(b.fake, "draft", archive))) }},
		"archive and its checksum": {"checksums.txt is not the file that the tag names", func(t *testing.T, b *releaseBench) {
			list, err := os.ReadFile(filepath.Join(b.fake, "draft/checksums.txt"))
			mustDo(t, err)
			b.tell(t, "draft/"+archive, "evil")
			line := regexp.MustCompile(`[0-9a-f]{64}(  ` + regexp.QuoteMeta(archive) + `)`)
			b.tell(t, "draft/checksums.txt", line.ReplaceAllString(string(list), fmt.Sprintf("%x$1", sha256.Sum256([]byte("evil")))))
		}},
		"two drafts": {"there has to be one release or draft", func(t *testing.T, b *releaseBench) { b.tell(t, "others", left) }},
		"no draft":   {"not: none", func(t *testing.T, b *releaseBench) { mustDo(t, os.Remove(filepath.Join(b.fake, "tag"))) }},
		// The commit of a plain tag can have a message with the right digests.
		"plain tag": {"is not an annotated tag", func(t *testing.T, b *releaseBench) {
			b.git(t, b.machine, "commit", "-q", "--allow-empty", "-m", b.git(t, b.machine, "tag", "-l", "--format=%(contents)", "v1.2.3"))
			b.commit = strings.TrimSpace(b.git(t, b.machine, "rev-parse", "HEAD"))
			b.git(t, b.machine, "push", "-q", b.remote, "HEAD:main")
			b.git(t, b.machine, "push", "-q", "-f", b.remote, "HEAD:refs/tags/v1.2.3")
		}},
		"tag without digests": {"exactly one digest", func(t *testing.T, b *releaseBench) {
			b.git(t, b.machine, "tag", "-f", "-a", "v1.2.3", b.commit, "-m", "m")
			b.git(t, b.machine, "push", "-q", "-f", b.remote, "refs/tags/v1.2.3")
		}},
		"tag with two digests": {"exactly one digest", func(t *testing.T, b *releaseBench) {
			b.retag(t, "", "checksums-sha256: "+strings.Repeat("0", 64)+"\n")
		}},
		"tag of another commit": {"does not name", func(t *testing.T, b *releaseBench) {
			b.git(t, b.machine, "commit", "-q", "--allow-empty", "-m", "other")
			b.git(t, b.machine, "tag", "-f", "-a", "v1.2.3", "-m", "m")
			b.git(t, b.machine, "push", "-q", "-f", b.remote, "refs/tags/v1.2.3")
		}},
		"built from another commit": {"lacks vcs.revision=", repack("revision=.*", "revision=0123")},
		"built with changed files":  {"lacks vcs.modified=false", repack("modified=false", "modified=true")},
		"built for another system":  {"lacks GOARCH=arm64", repack("arm64", "amd64")},
		"built with another Go":     {"lacks go9.9.9", repack("go9.9.9", "go9.9.90")},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			b := newReleaseBench(t)
			b.mustStage(t, "v1.2.3")
			c.change(t, b)
			out, err := b.release(t, "v1.2.3")
			b.refused(t, out, err, c.want)
		})
	}
}

// retag replaces the tag v1.2.3 on the remote by another annotated one of the same
// commit, with the digests of the draft as it is now.
func (b *releaseBench) retag(t *testing.T, first, more string) {
	t.Helper()
	message := first + "another message\n\n" + more
	for name, file := range map[string]string{"checksums-sha256": "checksums.txt", "cask-sha256": "herdsman.rb"} {
		data, err := os.ReadFile(filepath.Join(b.fake, "draft", file))
		mustDo(t, err)
		message += fmt.Sprintf("%s: %x\n", name, sha256.Sum256(data))
	}
	b.git(t, b.machine, "tag", "-f", "-a", "v1.2.3", b.commit, "-m", message)
	b.git(t, b.machine, "push", "-q", "-f", b.remote, "refs/tags/v1.2.3")
}

func TestSignAndPublishNeedFetchedFiles(t *testing.T) {
	t.Parallel()
	b := newReleaseBench(t)
	b.mustStage(t, "v1.2.3")
	b.git(t, filepath.Dir(b.runner), "clone", "-q", b.remote, b.runner)
	for _, step := range [][]string{{"sign", "v1.2.3"}, {"publish", "v1.2.3"}} {
		out, err := b.run(t, b.runner, "release-tag.sh", step...)
		b.refused(t, out, err, "no files have passed")
	}
	if out, err := b.run(t, b.runner, "release-tag.sh", "fetch", "v1.2.3"); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	mustDo(t, os.WriteFile(filepath.Join(b.runner, "dist/checksums.txt"), []byte("x"), 0o644))
	out, err := b.run(t, b.runner, "release-tag.sh", "sign", "v1.2.3")
	b.refused(t, out, err, "differ")
	for _, args := range [][]string{nil, {"publish"}, {"sign"}, {"build", "v1.2.3"}} {
		if out, err := b.run(t, b.runner, "release-tag.sh", args...); err == nil || !strings.Contains(out, "usage:") {
			t.Errorf("%v was accepted: %s", args, out)
		}
	}
}

// The job with the keys checks before it signs, and it builds nothing.
func TestReleaseWorkflowOrder(t *testing.T) {
	const f = ".github/workflows/release.yml"
	text := repoFile(t, f)
	at := 0
	for _, step := range []string{"permissions:\n  contents: read\n", "persist-credentials: false", `git merge-base --is-ancestor "$GITHUB_SHA" origin/main`,
		"release-tag.sh fetch", "release-tag.sh sign", "HERDSMAN_RELEASE_SIGNING_KEY: ${{ secrets.HERDSMAN_RELEASE_SIGNING_KEY }}", "release-tag.sh publish", "HOMEBREW_TAP_SSH_KEY: ${{ secrets.HOMEBREW_TAP_SSH_KEY }}"} {
		i := strings.Index(text[at:], step)
		if i < 0 {
			t.Fatalf("the workflow lacks %q, or has it too early", step)
		}
		at += i
	}
	for _, no := range []string{" if:", "continue-on-error", "goreleaser", "attest-build-provenance"} {
		if strings.Contains(text, no) {
			t.Errorf("the workflow has %q", no)
		}
	}
	if n := strings.Count(text, "runs-on:"); n != 1 {
		t.Errorf("%d jobs: a second one waits for a machine", n)
	}
}

// release-stage.sh reads the zig that it demands from the SBOM's arguments.
func TestSBOMZigVersionMatchesTheBuild(t *testing.T) {
	if !regexp.MustCompile(`- --zig-version\n(\s+#.*\n)*\s+- \d+\.\d+\.\d+\n`).MatchString(sbomBlock(t)) {
		t.Fatal("release-stage.sh finds no zig version after --zig-version")
	}
	wantAll(t, "release-stage.sh", repoFile(t, ".github/scripts/release-stage.sh"), "/--zig-version/", "zig version")
}

// The debug information of the C code names the folder of the build.
func TestCgoWritesNoDebugInformation(t *testing.T) {
	text := repoFile(t, ".goreleaser.yaml")
	wantAll(t, ".goreleaser.yaml", text, "- CGO_CFLAGS=-O2 -g0\n")
	if n, m := strings.Count(text, "-linkmode external"), strings.Count(text, "-linkmode external -extldflags '-static -s'\n"); n == 0 || n != m {
		t.Errorf("%d of %d linux links strip zig's C library", m, n)
	}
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
