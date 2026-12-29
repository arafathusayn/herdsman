# 0044: The checks run before a push

Status: accepted; the part about releases amended on 2026-12-29

## Context

GitHub ran the tests on macOS and Linux for each pull request, and again on `main` before a release. One round took up to half an hour, and the same tests had already run on the developer's machine. Waiting for them slowed every merge and every release.

## Decision

GitHub runs no tests for a push or a pull request. The hook `.githooks/pre-push` runs all of them on the developer's machine before a push, and stops the push when one fails. `make hooks` switches it on in a clone. It runs on macOS and on Linux, for the system that it is on, and nothing in it needs Docker. Files that passed are not tested again.

`release.yml` is the only workflow. It builds, signs and publishes a release, for which it holds the keys, and it looks for known vulnerabilities first. GitHub's own code scanning is on in the settings of the repository; no merge waits for it.

**Amended on 2026-12-29:** `release.yml` does not build a release any more, and it does not look for vulnerabilities. A build on GitHub took many minutes, and a release may take less than two there. `make release` looks for vulnerabilities and builds twice on the maintainer's Mac. `release.yml` checks those files against the digests in the tag, signs them and publishes them. The price is that nothing on GitHub shows that the files come from the source; `docs/threat-model.md` says what that leaves open.

## Consequences

A merge waits for nothing on GitHub, and a release for no separate test job.

A push from a Mac tests nothing on Linux, and the other way round. `git push --no-verify` and a clone without `make hooks` leave the checks out, and nothing notices. So the maintainer runs `make check-push` on a contributor's branch before a merge, and on both systems before a final release.

Nothing runs on a schedule any more: known vulnerabilities and fuzzing have to be looked at by hand. `MAINTAINING.md` lists that and every other check that is not in the hook.
