# Maintaining herdsman

## Build modes

Every Go command runs in one of three modes, never a mix.

| Mode | Environment | Used by |
| --- | --- | --- |
| Repository | `GOPROXY=off`, `GOFLAGS=-mod=vendor` | Each `Makefile` target that builds or tests Go, including `make check`, and the release build |
| Maintenance | `GOFLAGS` unset, a module proxy | `make tools-go`, `make vendor`, `make deps-verify`, `go mod tidy` |
| External consumer | `GOWORK=off`, `GOFLAGS` empty | `.github/scripts/sdk-consumer.sh`, `.github/scripts/sdk-docs.sh` |

The `Makefile` exports the repository mode for every target; the maintenance targets leave it explicitly.

`staticcheck`, `govulncheck` and `goreleaser` are build tools. `make tools-go` installs them at the versions the `Makefile` pins, into `.tools/bin`, in the maintenance mode. They ship in no binary. Run it once per checkout, and again when a pin or the `toolchain` line changes.

## Re-vendor an upstream

The goal is a fix landed within a day of an upstream advisory. A bot's pull request is the signal; these steps are the change.

For a copy under `third_party/` (for example `third_party/qr`):

1. Download the release: `go mod download -json <module>@<version>`, which prints its `Dir` and `Sum`.
2. Replace the directory's contents with `Dir`'s, keeping `VENDOR.md`. Change nothing else: `TestDependencyBudget` hashes the copy.
3. Update `Version`, `Commit` and `Sum` in `VENDOR.md`, and the `require` line in every `go.mod` that has one.

For a module only under `vendor/` (for example `golang.org/x/sys`):

1. Update the `require` line in every `go.mod` that has one.
2. Update `Version` and `Commit` in `third_party/vendored/<module>/VENDOR.md`. After `make vendor` below, set `Sum` to the value `TestDependencyBudget` reports, then run `make vendor` again. For these modules `Sum` covers the vendored packages, not the whole release; `make deps-verify` proves they match upstream.

Then, for both:

1. `go mod tidy` in each module that changed.
2. `make vendor`.
3. `make deps-verify` on the commit, then `make check`.

## Add an upstream

A new upstream is a decision. Record it in `docs/adr/`, add it to `dependencyBudget` in `internal/guard/budget_test.go`, and write its `VENDOR.md` from `third_party/VENDOR.template.md`.

## Checks

`make hooks` sets up a clone once: `.githooks/pre-push` then runs `make check-push` before each push, and remembers the files that passed. It runs on macOS and on Linux, for the system that it is on, and needs `make tools`, the submodule `web/vendor/reactre`, Bun, Chrome, `jq`, `curl`, `lsof`, a newer Git and the network. It needs no Docker, and no check that needs Docker belongs in it. `git push --no-verify` leaves it out, so nothing on GitHub shows whether a pull request was tested.

On Linux, `jq` and `lsof` can be packages to install. `make check-push` stops at once without `jq`. It does not look for `lsof`: without it some tests fail and others are skipped. herdsman itself needs `lsof` for a few commands, and no `jq`.

**Git.** Some tests of `internal/gitrefs` fail with Git 2.43 and 2.47, so the checks cannot pass there. These tests make repositories with options that an older Git does not have, such as `git worktree add --relative-paths`, or compare herdsman with what a newer Git prints. They pass with Git 2.54 on macOS. This is a limit for the checks: it does not say which Git herdsman itself needs.

For the pull request of somebody else, or of a bot:

1. Read the change first, above all scripts, the `Makefile`, tests and new modules. The checks run its code on your computer, with your files and sign-ins.
2. Merge the current `main` into it in a clone, and run `make check-push`.
3. Merge it only when that passes.

It tests the tip of each branch or tag that you push, and only in the folder that has it checked out.

Not in it: `make acceptance`, with the gates for containers and for the real service of the daemon, `make bench`, the release build of a change to the packaging, `.github/scripts/sdk-consumer.sh`, which needs a commit that is pushed already (run it with the Go of the `toolchain` line in `go.mod`, and with the oldest one that `sdk/go.mod` allows), the official TOML and YAML suites (`HERDSMAN_TOML_TEST_DIR`, `HERDSMAN_YAML_TEST_DIR`), the WebSocket suite of `sdk/internal/ws/autobahn`, which needs Docker, and `make limits-check`.

## Limits

`make limits-check` measures the CPU time, memory and open files of the long-running commands against fakes, in 20 scenarios, and writes a folder with `summary.md` for each run to `.tools/limits`. It takes several minutes. A scenario that does not work fails it; a value over its budget in `internal/limits/budgets.json` only warns, unless `LIMITS_ENFORCE=fail`. `LIMITS_SCENARIOS=web-idle,wait-idle LIMITS_RUNS=1 LIMITS_WINDOW=5s` makes it short.

The watchdog (`HERDSMAN_WATCHDOG`, a beta) holds the commands of users against the same table, so a new table changes when it warns. A budget holds for the system and processor that it was measured on. To measure on your own machine, while nothing else works on it:

1. Begin with a clean folder: `.tools/limits-baseline` must not exist, or name another one with `LIMITS_BASELINES`, the same for steps 2 and 3.
2. Run `make limits-baseline` five times, one after another. Each run repeats every scenario three times and gets a folder and an id of its own, so leave `LIMITS_RUN_ID` unset. When a run fails, delete its folder and run it again.
3. `make limits-budgets` writes `internal/limits/budgets.json` from the five runs. It replaces the whole table: for a second system, first put the five folders from that machine beside them.
4. Check the table with one more run, which goes to `.tools/limits` and not to the baseline: `make limits-check LIMITS_ENFORCE=fail`.

## Advisories

`make vuln` asks two sources because neither is enough alone. `govulncheck` follows the code paths, but a module behind a local `replace`, such as go-sqlite3 and qr, is invisible to it. `.github/scripts/vendor-advisories.sh` asks OSV about the version every `VENDOR.md` pins, so those modules stay covered. `check-root` and `make release` run `make vuln`.

Run `make vuln` often: nothing runs it on a schedule. A failure says which module is affected and by which advisory; re-vendor a fixed release with the steps above.

## Releases

The actions in `release.yml` are named by their commit, because the run holds the signing key. Dependabot proposes new ones; read what changed before you take it.

Release a commit that is, or was, the head of `main`, on a Mac, from a clone that has it checked out without other changes:

```sh
make release TAG=v1.2.3
```

It needs `make tools`, Bun, the versions of Go and zig that `go.mod` and `.goreleaser.yaml` name, `gh` with a sign-in, access to GitHub over SSH, and a committer address of `users.noreply.github.com`, because the tag shows it for good. `.github/scripts/release-stage.sh` then does this:

1. It runs the push hook for the commit, which runs `make check-push` unless the same files have passed, and it always runs `make vuln`, because advisories appear without a commit. GitHub runs no tests, so this is the only gate.
2. It builds the tag twice at the same time, each time in a new clone, from empty caches. GoReleaser gets only `PATH`, `HOME`, `TMPDIR` and `GOMAXPROCS` of your shell. `.github/scripts/release-binaries.sh` looks at each binary: its target, that the Linux ones are static, and that the macOS ones name macOS 13 or older as the oldest system. A difference in `checksums.txt` or in the cask stops the release.
3. It uploads the files as a draft, which only maintainers see, and pushes an annotated tag. The message of the tag holds the SHA-256 of `checksums.txt` and of the cask. A `v*` tag cannot be moved or deleted, so this step cannot be taken back. When a build fails, its output can show folders of your Mac, so read it before you share it.

The tag runs `.github/workflows/release.yml`, the only workflow, which should take less than two minutes. It refuses a commit that is not on `main`. `.github/scripts/release-tag.sh` downloads the draft and stops unless the tag is an annotated one, the draft has exactly the expected files with the digests of the tag, and each binary says that it was built from this commit, without changes, with the Go of `go.mod`. Only then it signs the checksums. Just before it makes the draft public, it asks GitHub again for the tag and for the digest of each file. Then it pushes the Homebrew casks. When it stops in the middle, start the run again. If the release is public by then, the run checks its files and its signature, changes neither, and only finishes Homebrew.

`.github/scripts/release-stage.sh --dry-run v1.2.3` only builds and compares: it uploads and pushes nothing, but it fetches the tags and the submodule from GitHub. Do that when the packaging changed.

The check covers the system that it runs on. Before a final release run it on macOS and on Linux, and `make acceptance` on both, with `LACKS=disposable-account`, and `LACKS=disposable-account,docker` on Linux without Docker. The gate `daemon-service-upgrade` needs an account that is thrown away, and nothing runs it now: try the upgrade of the real service on a spare machine.

**What this trusts.** The files of a release come from one Mac. A program that controls that Mac could put something into them that is not in the source, and neither the two equal builds nor GitHub would notice, because what a binary says about itself can be forged. The signature shows that the files passed through this repository's release, not that GitHub built them. So there is no provenance attestation; releases up to `v1.0.0-rc.1` have one. Anybody with a Mac and the same versions of Go, zig, Bun and Xcode can build a tag and compare the checksums.

The tag picks the Homebrew channel. A prerelease tag such as `v1.2.3-rc.1` updates only the `herdsman@preview` cask. A final tag updates `herdsman` and `herdsman@preview`. Neither moves to an older version, whichever run finishes last. Publishing stops when the built version is not the tag's, or when the tag no longer names the commit that was built.

What a release carries:

- `checksums.txt`, for every archive and the SBOM.
- `checksums.txt.sig`, one line: the scheme, the id of the key, the signature. `herdsman update` checks it against the keys in `internal/update/release_keys.txt`, then the archive against the checksums, and only then replaces the binary.
- `herdsman_<version>.spdx.json`, written by `internal/update/releasetool`: every `VENDOR.md` under `vendor/` and `third_party/`, the SQLite inside the driver, each submodule, the Go standard library, and the musl and compiler runtime that zig links into the linux binaries. A folder named `conformance` holds test-only code and is left out.

### The signing key

The private key is the repository secret `HERDSMAN_RELEASE_SIGNING_KEY`, and it exists nowhere else. The public half is committed, one `ed25519:<base64>` line per key. The release stops when the secret is absent or when its public half is not in that file, so no release can ship that its own binaries would refuse.

To make or replace a key, on a machine you trust:

1. `go run ./internal/update/releasetool keygen --seed-out <file> --public-out <file>`.
2. Add the public line to `internal/update/release_keys.txt`, keeping any old line, and merge that.
3. Store the seed as the secret, then destroy the file.
4. Once every supported binary trusts the new key, remove the old line.

If a key leaks, remove its line at once and publish a release signed by a new key. Binaries that still trust only the old key must be replaced by hand; say so in the advisory.

### Man pages

`docs/man/` is generated from the command table. `TestManPagesAreCurrent` fails when a command's help changes without it; regenerate with `HERDSMAN_WRITE_MAN=1 go test ./cmd/herdsman -run TestManPagesAreCurrent`.

### Fuzzing

`.github/scripts/fuzz-nightly.sh <time per target> . sdk` runs every native fuzz target, starting from the corpus under each package's `testdata/fuzz/`. Nothing runs it on a schedule. A failure leaves the input that broke it there: fix the bug and commit the input with the fix, so the corpus only grows.

## The yearly routine

Once a year, open an issue from the "Yearly routine" template. Its checklist should take an afternoon: replace the release keys, reread `docs/threat-model.md`, move to a newer Go toolchain, refresh every upstream copy, leave the fuzz targets going for a long session, and repeat the benchmarks.
