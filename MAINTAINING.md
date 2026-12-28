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

`make hooks` sets up a clone once: `.githooks/pre-push` then runs `make check-push` before each push, and remembers the files that passed. It runs on macOS and on Linux, for the system that it is on, and needs `make tools`, the submodule `web/vendor/reactre`, Bun, Chrome, `jq`, `curl` and the network. It needs no Docker, and no check that needs Docker belongs in it. `git push --no-verify` leaves it out, so nothing on GitHub shows whether a pull request was tested.

For the pull request of somebody else, or of a bot:

1. Read the change first, above all scripts, the `Makefile`, tests and new modules. The checks run its code on your computer, with your files and sign-ins.
2. Merge the current `main` into it in a clone, and run `make check-push`.
3. Merge it only when that passes.

It tests the tip of each branch or tag that you push, and only in the folder that has it checked out.

Not in it: `make acceptance`, with the gates for containers and for the real service of the daemon, `make bench`, the release build of a change to the packaging, `.github/scripts/sdk-consumer.sh`, which needs a commit that is pushed already (run it with the Go of the `toolchain` line in `go.mod`, and with the oldest one that `sdk/go.mod` allows), the official TOML and YAML suites (`HERDSMAN_TOML_TEST_DIR`, `HERDSMAN_YAML_TEST_DIR`) and the WebSocket suite of `sdk/internal/ws/autobahn`, which needs Docker.

## Advisories

`make vuln` asks two sources because neither is enough alone. `govulncheck` follows the code paths, but a module behind a local `replace`, such as go-sqlite3 and qr, is invisible to it. `.github/scripts/vendor-advisories.sh` asks OSV about the version every `VENDOR.md` pins, so those modules stay covered. `check-root` and `release.yml` run `make vuln`.

Run `make vuln` often: nothing runs it on a schedule. A failure says which module is affected and by which advisory; re-vendor a fixed release with the steps above.

## Releases

The actions in `release.yml` are named by their commit, because the run holds the signing keys. Dependabot proposes new ones; read what changed before you take it.

Tag a commit that is, or was, the head of `main`, and push the tag from a clone with `make hooks`: GitHub runs no tests, so the hook's `make check-push` is the only gate, and nothing on GitHub looks for it. It covers the system that it runs on. Before a final release run it on macOS and on Linux, and `make acceptance` on both, with `LACKS=disposable-account`, and `LACKS=disposable-account,docker` on Linux without Docker. The gate `daemon-service-upgrade` needs an account that is thrown away, and nothing runs it now: try the upgrade of the real service on a spare machine. A pushed `v*` tag runs `.github/workflows/release.yml`, the only workflow. Every job of it refuses a commit that is not on `main`. One runs `make vuln`, because advisories appear without a commit. Two machines each build the tag from empty caches, without any key, with the GoReleaser and zig that `.github/scripts/release-tools.sh` pins by digest. On both, `.github/scripts/release-binaries.sh` looks at each binary: its target, that the Linux ones are static, and that the macOS ones name macOS 13 or older as the oldest system. It runs only the one for its own Mac. The last job is the only one with the keys. It compares `checksums.txt` and the cask of both builds, and a difference stops the run before anything is signed, released or sent to Homebrew. Until then the unsigned files are only artifacts of the run, for one day. Then `.github/scripts/release-tag.sh` signs the checksums, the files of the second build are attested and uploaded unchanged, and the Homebrew casks are pushed last. No file of the release is built after the comparison. To repeat the comparison without a release, run `make tools` and then `GORELEASER=.tools/bin/goreleaser .github/scripts/reproducible-build.sh` on a Mac with zig. Do that when the packaging changed, and start the binary for your own system from `dist/`.

The tag picks the Homebrew channel. A prerelease tag such as `v1.2.3-rc.1` updates only the `herdsman@preview` cask. A final tag updates `herdsman` and `herdsman@preview`. The preview never moves to an older version, whichever run finishes last. Publishing stops when the built version is not the tag's, or when the tag no longer names the commit that was built.

What a release carries:

- `checksums.txt`, for every archive and the SBOM.
- `checksums.txt.sig`, one line: the scheme, the id of the key, the signature. `herdsman update` checks it against the keys in `internal/update/release_keys.txt`, then the archive against the checksums, and only then replaces the binary.
- `herdsman_<version>.spdx.json`, written by `internal/update/releasetool`: every `VENDOR.md` under `vendor/` and `third_party/`, the SQLite inside the driver, each submodule, the Go standard library, and the musl and compiler runtime that zig links into the linux binaries. A folder named `conformance` holds test-only code and is left out.
- A provenance attestation; check it with `gh attestation verify <file> --repo arafathusayn/herdsman`.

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
