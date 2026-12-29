# Developer tasks. Users never need any of this: they download one binary.
#
# Tools: Go (the version in go.mod's toolchain line) and Bun. Bun builds,
# type-checks, formats and tests the web app; it is not needed at run time.
# The web app uses Reactre's source submodule, with no app package.json or
# node_modules. Bun's own types come from a global install (`make tools`). Only its browser checks (web/e2e) have
# a package.json, for puppeteer-core, and they need Chrome or Chromium.

BUN_TYPES_VERSION := 1.4.4
STATICCHECK       := honnef.co/go/tools/cmd/staticcheck@v0.8.2
GOVULNCHECK       := golang.org/x/vuln/cmd/govulncheck@v1.9.0
GORELEASER        := github.com/goreleaser/goreleaser/v2@v2.19.0
BUF               := github.com/bufbuild/buf/cmd/buf@v1.75.0

BUN_GLOBAL  := $(or $(BUN_INSTALL),$(HOME)/.bun)/install/global/node_modules
WEB_DIST    := internal/web/dist

# The test file names bun test runs. check-sdk-ts passes without running Bun
# only when no such file exists.
BUN_TEST_NAMES := $(foreach kind,.test _test .spec _spec,$(foreach ext,js jsx ts tsx mjs mts cjs cts,-o -name '*$(kind).$(ext)'))

# One target per module, in the order MODULES.md lists them.
MODULE_CHECKS := $(shell sed -n 's/^|.*| `make \(check-[a-z-]*\)` |.*/\1/p' MODULES.md)

# The Go module directories, from the same manifest.
GO_MODULES := $(shell sed -n 's/^|[^|]*| `\([^`]*\)` | Go |.*/\1/p' MODULES.md)

# The module proxy of the maintenance mode, the only mode that uses one.
DEPS_GOPROXY ?= https://proxy.golang.org,direct

# The repository mode, for every target and whatever the caller's environment.
# The maintenance targets (tools-go, vendor, deps-verify) leave it explicitly.
export GOFLAGS := -mod=vendor
export GOPROXY := off

# The pinned Go tools, installed by tools-go.
TOOLS_BIN ?= $(CURDIR)/.tools/bin

# The limits harness: concurrency and output. The baseline runs have a folder of their
# own, because limits-budgets reads every run in it.
LIMITS_ENFORCE   ?= warn
LIMITS_OUT       ?= $(CURDIR)/.tools/limits
LIMITS_PARALLEL  ?= 7
LIMITS_BASELINES ?= $(CURDIR)/.tools/limits-baseline

# Where make docs keeps the spec output it renders; ignored by git.
DOCS_INPUTS := $(CURDIR)/.tools/docs

# Where proto-check regenerates the SDK to compare it; ignored by git, and
# overwritten on each run. Contracts only grow, so no file there goes stale.

# need-tool stops with the step to run when a pinned tool is not installed.
define need-tool
	@test -x $(TOOLS_BIN)/$(1) || { echo "$(1) is not installed: run make tools-go"; exit 1; }
endef

.PHONY: tools-wt herdr-pin bench bench-up bench-results docs acceptance live-core live-app proto proto-check proto-baseline proto-beta proto-plugin tools-bun tools-go all tools web pages web-check web-e2e web-fmt build check check-root check-sdk check-conformance check-sdk-ts check-web guard-report test test-slow test-rest check-push hooks limits-check limits-baseline limits-soak limits-budgets lint lint-fmt vuln vendor deps-verify release release-check clean

all: check build

## tools: every pinned tool
tools: tools-bun tools-go

## tools-bun: install bun-types globally (outside the repo) for `bun check`
tools-bun:
	bun add -g bun-types@$(BUN_TYPES_VERSION)

## tools-go: install the pinned Go tools into .tools/bin (maintenance mode; uses
## the network)
tools-go:
	@for tool in $(STATICCHECK) $(GOVULNCHECK) $(GORELEASER) $(BUF); do \
		env -u GOFLAGS GOWORK=off GOPROXY=$(DEPS_GOPROXY) GOBIN=$(TOOLS_BIN) go install $$tool || exit 1; \
	done

## docs: the generated reference pages, from what the binary says about itself
docs:
	@mkdir -p $(DOCS_INPUTS)
	CGO_ENABLED=1 go build -trimpath -o $(DOCS_INPUTS)/herdsman ./cmd/herdsman
	$(DOCS_INPUTS)/herdsman spec cli > $(DOCS_INPUTS)/cli.json
	$(DOCS_INPUTS)/herdsman spec descriptor > $(DOCS_INPUTS)/descriptor.bin
	$(DOCS_INPUTS)/herdsman spec proto > $(DOCS_INPUTS)/contracts.proto
	go run ./cmd/herdsman-docs --cli $(DOCS_INPUTS)/cli.json --descriptor $(DOCS_INPUTS)/descriptor.bin --proto $(DOCS_INPUTS)/contracts.proto --out docs
	HERDSMAN_WRITE_MAN=1 go test -count=1 ./cmd/herdsman -run TestManPagesAreCurrent
## herdr-pin: refresh the committed herdr pin hashes and schema golden from a
## release (uses the network; VERSION=x.y.z is required)
herdr-pin:
	@test -n "$(VERSION)" || { echo "usage: make herdr-pin VERSION=x.y.z"; exit 1; }
	go run ./cmd/herdr-pin refresh -version "$(VERSION)"

## tools-wt: install the wt release the benchmark pins into .tools/bin, after
## checking the release's checksum (uses the network)
WT_VERSION = $(shell cat bench/worktrees/wt.version)
WT_TARGET  = $(shell uname -m | sed 's/arm64/aarch64/')-$(if $(filter Darwin,$(shell uname -s)),apple-darwin,unknown-linux-musl)
WT_ARCHIVE = worktrunk-$(WT_TARGET).tar.xz
WT_URL     = https://github.com/max-sixty/worktrunk/releases/download/$(WT_VERSION)/$(WT_ARCHIVE)
tools-wt:
	@work=$$(mktemp -d) && cd $$work && \
	curl -fsSLO $(WT_URL) && curl -fsSLO $(WT_URL).sha256 && \
	want=$$(cut -d' ' -f1 $(WT_ARCHIVE).sha256) && \
	got=$$(shasum -a 256 $(WT_ARCHIVE) | cut -d' ' -f1) && \
	{ test "$$want" = "$$got" || { echo "wt checksum mismatch"; exit 1; }; } && \
	tar xf $(WT_ARCHIVE) && mkdir -p $(TOOLS_BIN) && \
	cp worktrunk-$(WT_TARGET)/wt $(TOOLS_BIN)/wt

## bench: measure the worktree verbs against wt and write the results file.
## Run it on a quiet machine, and commit the file it writes.
BENCH_ARGS ?=
bench:
	@test -x $(TOOLS_BIN)/wt || { echo "wt is not installed: run make tools-wt"; exit 1; }
	go build -o .tools/bench/herdsman ./cmd/herdsman
	go run ./bench/worktrees run --herdsman $(CURDIR)/.tools/bench/herdsman --wt $(TOOLS_BIN)/wt --repo . $(BENCH_ARGS)

## bench-up: measure `up` on herdr-core against the fake core world, with the
## A/A control, as a 95% confidence interval. Run it on a quiet machine.
UP_ROUNDS ?= 20
bench-up:
	GOMAXPROCS=1 go run ./bench/up -rounds $(UP_ROUNDS)

## bench-results: fail when the committed results are stale or record a lost case
bench-results:
	go run ./bench/worktrees check --repo . --results bench/worktrees/results

## web: build the web app into internal/web/dist for go:embed
web:
	@test -f web/vendor/reactre/packages/core/src/index.ts || { echo "run git submodule update --init web/vendor/reactre"; exit 1; }
	find $(WEB_DIST) -type f ! -name .gitkeep -delete
	cd web && bun run build.ts

## pages: the web app as a static site (Cloudflare Pages runs this), with its
## security headers
pages: web
	cp web/public/_headers $(WEB_DIST)/

## web-check: format check, type check and tests of the web app
web-check:
	cd web && bun fmt --check
	cd web && bun run src/sdk/boundary.ts
	cd web && bun check --no-pretty --typeRoots "$(BUN_GLOBAL)"
	cd web && bun check --no-pretty -p tsconfig.strict.json --typeRoots "$(BUN_GLOBAL)"
	cd web && bun check --no-pretty -p ../bench/web/herdsman-ui-cases/legacy/tsconfig.json --typeRoots "$(BUN_GLOBAL)"
	cd web && bun test
	cd web && bun test ../bench/web/herdsman-ui-cases/legacy

## web-e2e: the built app and its forms in headless Chrome (CHROME=path picks
## the browser)
web-e2e: web
	cd web/e2e && bun install --frozen-lockfile
	cd web && bun check --no-pretty -p e2e/tsconfig.json --typeRoots "$(BUN_GLOBAL)"
	cd web/e2e && bun run e2e

## web-fmt: format the web app
web-fmt:
	cd web && bun fmt

## build: the herdsman binary with the web app inside, into bin/ (cgo: the
## daemon store links the SQLite driver)
build: web
	CGO_ENABLED=1 go build -trimpath -o bin/herdsman ./cmd/herdsman

# The packages whose tests take many minutes in one process. test-slow splits
# them; test-rest runs all others. CI gives each part a machine of its own.
SLOW_TESTS := internal/route internal/daemon internal/message

## test: Go tests with the race detector, in two parts
test: test-slow test-rest

## test-slow: the slow packages, split over several processes
test-slow:
	bash .github/scripts/test-shards.sh $(SLOW_TESTS)

## check-push: every check, with what GitHub used to run, some at the same time
check-push:
	.github/scripts/check-push.sh

## hooks: run check-push before each push from this clone; GitHub runs no checks
hooks:
	git config --local core.hooksPath .githooks

## test-rest: every package that test-slow does not run
test-rest:
	@module=$$(sed -n 's/^module //p' go.mod); all=$$(go list -race ./...) && \
	rest=$$(echo "$$all" | grep -vxF $(foreach p,$(SLOW_TESTS),-e "$$module/$(p)")) && \
	echo "go test -race -count=1 -timeout=40m, every package but $(SLOW_TESTS)" && \
	go test -race -count=1 -timeout=40m $$rest

## limits-check: run the 20-scenario limits harness against fakes (scenario failures fail; budget breaches warn by default)
limits-check: web
	CGO_ENABLED=1 LIMITS_ENFORCE="$(LIMITS_ENFORCE)" LIMITS_OUT="$(LIMITS_OUT)" LIMITS_PARALLEL="$(LIMITS_PARALLEL)" LIMITS_RUN_ID="$(LIMITS_RUN_ID)" LIMITS_SCENARIOS="$(LIMITS_SCENARIOS)" LIMITS_RUNS="$(or $(LIMITS_RUNS),3)" LIMITS_WINDOW="$(or $(LIMITS_WINDOW),20s)" go test -tags limits -p 1 -count=1 -timeout=25m ./internal/limits

## limits-baseline: one of the five baseline runs that limits-budgets needs (3 repeats
## per scenario); MAINTAINING.md says how to measure
limits-baseline: web
	CGO_ENABLED=1 LIMITS_ENFORCE=warn LIMITS_OUT="$(LIMITS_BASELINES)" LIMITS_PARALLEL="$(LIMITS_PARALLEL)" LIMITS_RUN_ID="$(LIMITS_RUN_ID)" LIMITS_SCENARIOS="$(LIMITS_SCENARIOS)" LIMITS_RUNS="$(or $(LIMITS_RUNS),3)" LIMITS_WINDOW="$(or $(LIMITS_WINDOW),20s)" go test -tags limits -p 1 -count=1 -timeout=25m ./internal/limits

## limits-soak: manual 300 s window, one repeat, warn only
limits-soak: web
	CGO_ENABLED=1 LIMITS_ENFORCE=warn LIMITS_OUT="$(LIMITS_OUT)" LIMITS_PARALLEL="$(LIMITS_PARALLEL)" LIMITS_RUN_ID="$(LIMITS_RUN_ID)" LIMITS_SCENARIOS="$(LIMITS_SCENARIOS)" LIMITS_RUNS="$(or $(LIMITS_RUNS),1)" LIMITS_WINDOW="$(or $(LIMITS_WINDOW),300s)" go test -tags limits -p 1 -count=1 -timeout=60m ./internal/limits

## limits-budgets: build budgets.json from the five baseline runs in LIMITS_BASELINES
limits-budgets:
	go run ./internal/limits/budgettool -in "$(LIMITS_BASELINES)" -out internal/limits/budgets.json

## lint-fmt: gofmt on the repository's own files; pinned copies stay as upstream
## wrote them, or their sums would no longer match
lint-fmt:
	@bad="$$(find . -name '*.go' -not -path './vendor/*' -not -path './third_party/*' -exec gofmt -l {} +)"; \
	test -z "$$bad" || { echo "$$bad"; echo "run gofmt -w on the files above"; exit 1; }

## lint: gofmt, go vet, also of the tests that only make acceptance or limits runs, and
## staticcheck
lint: lint-fmt
	$(call need-tool,staticcheck)
	go vet ./...
	go vet -tags acceptance ./acceptance/...
	go vet -tags limits ./internal/limits
	$(TOOLS_BIN)/staticcheck ./...

## vuln: known vulnerabilities, the one online step of the checks: the code paths
## herdsman uses, then OSV on every pin, because a local replace hides a module
## from govulncheck
vuln:
	$(call need-tool,govulncheck)
	$(TOOLS_BIN)/govulncheck ./...
	bash .github/scripts/vendor-advisories.sh .

## acceptance: the real-platform gates, one suite; a capability requirements.md
## declares for this platform must work, and only one declared absent, or named
## in LACKS as missing on this machine, skips
acceptance:
	go run ./acceptance -lacks "$(LACKS)"

## live-core: the herdr-core section 17 gates against private cores of the
## installed hc (darwin/arm64; never the user's core or the herdr app)
live-core:
	HERDSMAN_HC_LIVE=1 GOFLAGS=-mod=vendor GOPROXY=off GOMAXPROCS=1 nice -n 10 go test -count=1 -p 1 -run Live ./internal/hc/... ./internal/runtime/core/ ./internal/coreview/

## live-app: the native visibility and endpoint mismatch gates with a real
## herdr app window, opened with a fresh app home on a private core and quit
## afterwards (darwin/arm64; never the user's window, app home or core);
## HERDSMAN_APP_SHOTS=<folder> keeps the window's screenshots
live-app:
	HERDSMAN_HC_LIVE=1 HERDSMAN_APP_LIVE=1 GOFLAGS=-mod=vendor GOPROXY=off GOMAXPROCS=1 nice -n 10 go test -count=1 -p 1 -run LiveNative -v ./internal/runtime/core/

## check: every module in MODULES.md, one after another; every module runs, and
## the target fails when any failed
check:
	@test -n "$(MODULE_CHECKS)" || { echo "no modules found in MODULES.md"; exit 1; }
	@failed=""; \
	for target in $(MODULE_CHECKS); do \
		echo "==> $$target"; \
		$(MAKE) --no-print-directory $$target || failed="$$failed $$target"; \
	done; \
	if [ -n "$$failed" ]; then echo "failed:$$failed"; exit 1; fi; \
	echo "all modules passed"

## check-root: the root module, with the web app built for go:embed
check-root: web lint test guard-report vuln

## guard-report: the import guard, the dependency budget and the offline
## compile, with -v, so every allowlisted file and upstream shows in each run
guard-report:
	go test -count=1 -v -run '^(TestImportGuard|TestDependencyBudget|TestNoNetworkBuildFromEveryModuleRoot)$$' ./internal/guard

# go-module-check runs format, vet, staticcheck and tests from a module's root.
define go-module-check
	@cd $(1) && test -z "$$(gofmt -l .)" || { gofmt -l .; echo "run gofmt -w $(1)"; exit 1; }
	$(call need-tool,staticcheck)
	cd $(1) && go vet ./...
	cd $(1) && $(TOOLS_BIN)/staticcheck ./...
	cd $(1) && go test -race -count=1 ./...
endef

## check-sdk: the SDK module, then its generated code proven current
check-sdk:
	$(call go-module-check,sdk)
	@$(MAKE) --no-print-directory proto-check

## check-conformance: the conformance module
check-conformance:
	$(call go-module-check,sdk/conformance)

## check-sdk-ts: the TypeScript SDK's strict type check, tests and build
check-sdk-ts:
	@if [ -n "$$(find sdk/ts -type f ! -path '*/node_modules/*' \( -false $(BUN_TEST_NAMES) \) 2>/dev/null)" ]; then \
		cd sdk/ts && bun check --no-pretty --typeRoots "$(BUN_GLOBAL)" && bun test && bun run build.ts; \
	else \
		echo "sdk/ts: no test files yet"; \
	fi

## check-web: format check, type check and tests of the web app
check-web: web-check

## vendor: rewrite vendor/ from the workspace (maintenance mode), then restore
## the VENDOR.md files the tool clears
vendor:
	env -u GOFLAGS GOPROXY=$(DEPS_GOPROXY) go work vendor
	@find third_party/vendored -name VENDOR.md | while read -r file; do \
		cp "$$file" "vendor/$${file#third_party/vendored/}" || exit 1; \
	done

## deps-verify: every module tidy, and a fresh re-vendor changes nothing that
## is committed (maintenance mode; uses the network)
deps-verify:
	@test -n "$(GO_MODULES)" || { echo "no Go modules found in MODULES.md"; exit 1; }
	@for dir in $(GO_MODULES); do \
		echo "==> go mod tidy -diff in $$dir"; \
		(cd $$dir && env -u GOFLAGS GOPROXY=$(DEPS_GOPROXY) go mod tidy -diff) || exit 1; \
	done
	@$(MAKE) --no-print-directory vendor
	@changed="$$(git status --porcelain -- vendor go.work.sum go.sum sdk/go.sum sdk/conformance/go.sum)"; \
	test -z "$$changed" || { echo "$$changed"; echo "the committed tree differs from a re-vendor: run make vendor and commit"; exit 1; }

## proto-plugin: build the code generators from the vendored sources
proto-plugin:
	go build -o $(TOOLS_BIN)/protoc-gen-herdsman-go ./cmd/protoc-gen-herdsman-go
	go build -o $(TOOLS_BIN)/protoc-gen-herdsman-ts ./cmd/protoc-gen-herdsman-ts

## proto: regenerate the SDK's Go and TypeScript code and the two goldens
proto: proto-plugin
	$(call need-tool,buf)
	PATH="$(TOOLS_BIN):$$PATH" $(TOOLS_BIN)/buf generate
	go run ./cmd/herdsman spec descriptor > sdk/testdata/descriptor.golden.new
	mv sdk/testdata/descriptor.golden.new sdk/testdata/descriptor.golden
	go run ./cmd/herdsman spec cli > sdk/conformance/cli/testdata/spec.golden.json.new
	mv sdk/conformance/cli/testdata/spec.golden.json.new sdk/conformance/cli/testdata/spec.golden.json

## proto-check: lint, no breaking change, and generated code that matches the
## contracts, regenerated into a new directory each run so that nothing left
## over can pass for fresh; the descriptor golden is compared by the
## cmd/herdsman tests
proto-check: proto-plugin
	$(call need-tool,buf)
	$(TOOLS_BIN)/buf lint
	$(TOOLS_BIN)/buf breaking --against proto/baseline.binpb
	$(TOOLS_BIN)/buf breaking --against proto/beta.binpb || \
		{ echo "the beta contract breaks its callers: if that is meant, say so in the release notes and run make proto-beta"; exit 1; }
	@dir="$$(mktemp -d)"; \
	PATH="$(TOOLS_BIN):$$PATH" $(TOOLS_BIN)/buf generate -o "$$dir" || exit 1; \
	(cd "$$dir/sdk" && find . -name '*.pb.go' -o -path './ts/src/generated/*.ts' | sort > "$$dir/fresh"); \
	(cd sdk && find . -name '*.pb.go' -o -path './ts/src/generated/*.ts' | sort > "$$dir/committed"); \
	diff "$$dir/fresh" "$$dir/committed" || { echo "generated files differ: run make proto"; exit 1; }; \
	while read -r file; do \
		cmp "$$dir/sdk/$$file" "sdk/$$file" || { echo "$$file is stale: run make proto"; exit 1; }; \
	done < "$$dir/fresh"

## proto-baseline: write the contracts that proto-check compares with, as they
## are now. Run it when a contract is added and before a release: whatever came
## after the last run is not protected. It refuses a breaking change, so the
## baseline only grows
proto-baseline:
	$(call need-tool,buf)
	$(TOOLS_BIN)/buf breaking --against proto/baseline.binpb
	$(TOOLS_BIN)/buf build --as-file-descriptor-set --exclude-source-info --exclude-path proto/herdsman/cloud --exclude-path proto/herdsman/daemon/v1beta1 -o proto/baseline.new.binpb
	mv proto/baseline.new.binpb proto/baseline.binpb

## proto-beta: write the beta contracts that proto-check compares with. Unlike the
## baseline it takes a breaking change, so run it only when one is meant
proto-beta:
	$(call need-tool,buf)
	$(TOOLS_BIN)/buf build --as-file-descriptor-set --exclude-source-info --path proto/herdsman/cloud --path proto/herdsman/daemon/v1beta1 -o proto/beta.new.binpb
	mv proto/beta.new.binpb proto/beta.binpb

## release: make the release TAG=v1.2.3 of this commit: build it twice here, upload
## a draft and push the tag; GitHub signs and publishes it
release:
	GORELEASER=$(TOOLS_BIN)/goreleaser TOOLS_BIN=$(TOOLS_BIN) .github/scripts/release-stage.sh $(TAG)

## release-check: validate the goreleaser config
release-check:
	$(call need-tool,goreleaser)
	$(TOOLS_BIN)/goreleaser check

clean:
	find $(WEB_DIST) -type f ! -name .gitkeep -delete
	rm -f bin/herdsman
