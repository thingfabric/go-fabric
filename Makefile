# SPDX-License-Identifier: Apache-2.0
# Copyright (C) 2026 The go-fabric Authors.

GO              ?= go
GOFUMPT         ?= gofumpt
GOLANGCI_LINT   ?= golangci-lint
# The linter's wall-clock budget: a guard bundle beside it on the same
# machine has taken a cold run past five minutes.
GOLANGCI_TIMEOUT ?= 25m
GOVULNCHECK     ?= govulncheck
MATTERJS_DIR    ?= ../matter.js
MATTERJS_REF    ?= HEAD
MATTERJS_SERVER_DIR ?= ../matterjs-server

# Pinned on purpose, and to the same versions .github/workflows/ci.yml uses.
# openccu-loom's setup target installs @latest, which is how a local checkout
# drifted behind its own CI; do not copy that here. Bump deliberately: raise
# both, run the linter locally, fix what it finds, in one commit.
GOFUMPT_VERSION       ?= v0.12.0
GOLANGCI_LINT_VERSION ?= v2.15.0
# The workflow linters (`make workflow-lint`): actionlint is a Go tool
# `make setup` installs; zizmor is a Python package (pip install
# zizmor==$(ZIZMOR_VERSION)), which ci.yml installs into a venv.
ACTIONLINT_VERSION    ?= v1.7.12
ZIZMOR_VERSION        ?= 1.33.1
ACTIONLINT            ?= actionlint
ZIZMOR                ?= zizmor

# govulncheck is deliberately NOT pinned (setup installs @latest, and so does
# the nightly workflow). The inverse of the lint argument: a newly published
# advisory should turn the scan red without a commit, because the code it
# indicts has not changed but its risk has.

# Fuzz smoke budget. Iteration-based (`<n>x`) on purpose: a wall-clock budget
# makes go's fuzzing coordinator cancel mid-execution on a CPU-starved runner
# and report a spurious "context deadline exceeded". A fixed execution count
# is immune to runner load — it just takes longer — while still replaying the
# full seed corpus and exploring new inputs. The nightly raises both.
FUZZTIME     ?= 100000x
FUZZ_TIMEOUT ?= 120s

# Benchmark budgets. BENCHTIME is what a contributor measuring a change
# should use; BENCH_SMOKE_TIME is the CI leg's, which only proves every
# benchmark still builds, still finds its fixture and still completes — a
# benchmark nobody runs rots exactly like a test nobody runs, except that it
# fails silently at the moment somebody finally needs a number from it.
BENCHTIME        ?= 1s
BENCH_SMOKE_TIME ?= 10x

# Where `make cover` / `make cover-check` leave the per-package coverage
# report the floor checker reads. The name ends in .out so .gitignore's
# existing `*.out` rule keeps it out of the tree — the floors themselves are
# committed (script/coverfloor/floors.go), the measurement never is.
COVER_REPORT ?= coverage.out

# Stress budget (make stress, make stress-flakes). -p 8 on a developer
# machine is the load of a CI runner that runs the race job beside its
# siblings: a test whose waits depend on the machine's speed fails here
# rather than in a pull request. STRESS_COUNT runs per test; every run is
# its own process, the race detector on.
STRESS_COUNT   ?= 50
STRESS_P       ?= 8
STRESS_TIMEOUT ?= 10m
# STRESS_INPROC instances of the test run in each process (-test.count): a
# parallel test runs them side by side, the load of its package siblings.
STRESS_INPROC  ?= 1

# The open flakes, one line each: <package>:<-run regexp>. A line is added
# when a flake is seen (a red CI or nightly run that is not the code under
# review) and removed in the commit that fixes its cause, after
# `make stress PKG=... TESTS=...` is green; an empty list is the goal.
# make stress-flakes runs every line under make stress; the nightly
# workflow runs it, a red line is a signal, not a gate. Each line is
# quoted: the recipe's shell reads the list, and ( in a regexp is shell
# syntax. #395 emptied the list: its eighteen lines were a
# regression list of earlier fixes, and each test's last wall-clock
# window moved to a settled site, a synctest bubble or a fake clock.
STRESS_FLAKES =

.DEFAULT_GOAL := help

.PHONY: help
help: ## show this help
	@grep -hE '^[a-zA-Z_-]+:.*?## ' $(MAKEFILE_LIST) \
		| awk 'BEGIN{FS=":.*?## "}{printf "  \033[36m%-24s\033[0m %s\n", $$1, $$2}'

.PHONY: setup
setup: ## install the developer tooling (lint pinned, govulncheck floating)
	$(GO) install mvdan.cc/gofumpt@$(GOFUMPT_VERSION)
	$(GO) install github.com/golangci/golangci-lint/v2/cmd/golangci-lint@$(GOLANGCI_LINT_VERSION)
	$(GO) install github.com/rhysd/actionlint/cmd/actionlint@$(ACTIONLINT_VERSION)
	$(GO) install golang.org/x/vuln/cmd/govulncheck@latest

.PHONY: build
build: ## compile every package (library module — no binaries)
	$(GO) build ./...

.PHONY: vet
vet: ## run go vet
	$(GO) vet ./...

.PHONY: build-32bit
build-32bit: ## compile for linux/armv7 and vet for linux/386 — an int is 32 bits there
	@# -gcflags=-e reports every type error, not the first ten; vet on 386
	@# type-checks the test files as well.
	CGO_ENABLED=0 GOOS=linux GOARCH=arm GOARM=7 $(GO) build -gcflags=-e ./...
	CGO_ENABLED=0 GOOS=linux GOARCH=386 $(GO) vet ./...

# The packages that parse wire input with hand-argued length and integer
# arithmetic (tlv/, secure/ and controller/ hold most of the G115
# suppressions; mdns/ parses DNS records off the wire), and transport/, where an int(uint32) of a frame length was
# a pre-authentication crash on a 32-bit int (transport/tcp/frame.go). Their tests run on linux/386, where an int is
# 32 bits. The test binaries are static (CGO_ENABLED=0) and run directly
# on a linux/amd64 host; darwin has no 386 port, so the target refuses a
# host that is not Linux rather than failing on the first exec.
TEST_32BIT_PKGS ?= ./tlv/... ./transport/... ./im/... ./secure/... ./bdx/... ./controller/... ./mdns/...

.PHONY: test-32bit
test-32bit: ## run the wire-parsing packages' tests on linux/386, where an int is 32 bits (a linux/amd64 host)
	@test "$$($(GO) env GOHOSTOS)" = linux || { echo "test-32bit: linux/386 test binaries need a Linux host; this one is $$($(GO) env GOHOSTOS)"; exit 1; }
	CGO_ENABLED=0 GOOS=linux GOARCH=386 $(GO) test -count=1 $(TEST_32BIT_PKGS)

.PHONY: archcheck
archcheck: ## layers and dependency direction (ADR 0026)
	$(GO) test -count=1 ./script/archcheck/...

.PHONY: principles-check
principles-check: ## the ADR 0026 guards beside archcheck (principle 11): one status type (8), injected and passed loggers (9), Close takes a context (5), no anonymous capability probe (E21); the Matter version is resolved once (ADR 0039)
	$(GO) test -count=1 ./script/statuscheck/... ./script/slogcheck/... ./script/loggercheck/... ./script/closecheck/... ./script/assertcheck/... ./script/versioncheck/...

.PHONY: apidiff
apidiff: ## the incompatible API changes of the public packages against the last tag
	$(GO) run ./script/apidiff

.PHONY: apidiff-check
apidiff-check: ## fail when an incompatible API change has no CHANGELOG line under [Unreleased]
	$(GO) run ./script/apidiff -check

.PHONY: test
test: ## run the test suite
	$(GO) test -count=1 ./...

.PHONY: race
race: ## run the test suite under the race detector (needs CGO)
	@# -timeout is per package: node and two of the script guards need nine of
	@# go test's default ten minutes on a CI runner.
	CGO_ENABLED=1 $(GO) test -race -count=1 -timeout 20m ./...

.PHONY: stress
stress: ## run TESTS of PKG under x/tools/cmd/stress with -race, -p $(STRESS_P), -count $(STRESS_COUNT); fails on any failure
	@test -n "$(PKG)" -a -n "$(TESTS)" || { echo "usage: make stress PKG=./node TESTS='^TestFoo$$'"; exit 2; }
	@dir=$$(mktemp -d) && trap 'rm -rf "$$dir"' EXIT && \
	$(GO) build -o "$$dir/stress" golang.org/x/tools/cmd/stress && \
	CGO_ENABLED=1 $(GO) test -race -c -o "$$dir/pkg.test" $(PKG) && \
	echo "stress $(PKG) $(TESTS): -p $(STRESS_P) -count $(STRESS_COUNT)" && \
	cd $(PKG) && "$$dir/stress" -p $(STRESS_P) -count $(STRESS_COUNT) -timeout $(STRESS_TIMEOUT) \
		-o "$${STRESS_OUT:-$$dir/fail-}" "$$dir/pkg.test" -test.run '$(TESTS)' -test.count=$(STRESS_INPROC)

.PHONY: stress-flakes
stress-flakes: ## make stress for every line of STRESS_FLAKES (the open flakes); fails on the first line with a failure
	@set -- $(STRESS_FLAKES); \
	if [ $$# -eq 0 ]; then echo "stress-flakes: no open flakes"; exit 0; fi; \
	for line in "$$@"; do \
		$(MAKE) --no-print-directory stress PKG="$${line%%:*}" TESTS="$${line#*:}" || exit 1; \
	done

.PHONY: cover
cover: ## run the suite with per-package statement coverage
	$(GO) test -count=1 -cover ./... 2>&1 | tee $(COVER_REPORT)

.PHONY: cover-check
cover-check: ## regenerate the coverage report, then fail on a package below its floor
	@# Two steps rather than one pipeline: `sh` has no pipefail, so a failing
	@# `go test` on the left of a pipe would be masked by the checker's own
	@# exit status. The checker refuses a report carrying FAIL lines for the
	@# same reason — coverage from a run that did not finish is not a
	@# measurement, and ratcheting against it would bake in a partial number.
	$(GO) test -count=1 -cover ./... > $(COVER_REPORT) 2>&1 || { cat $(COVER_REPORT); exit 1; }
	$(GO) run ./script/coverfloor -report $(COVER_REPORT)

.PHONY: bench
bench: ## run every benchmark at $(BENCHTIME)
	$(GO) test -run '^$$' -bench . -benchtime $(BENCHTIME) ./...

.PHONY: bench-smoke
bench-smoke: ## run every benchmark for $(BENCH_SMOKE_TIME) iterations in -short mode — a build-and-run check, not a measurement
	@# -short: a benchmark that sweeps sizes registers its smallest only
	@# (node's BenchmarkAggregatorBatchDeclare).
	$(GO) test -short -run '^$$' -bench . -benchtime $(BENCH_SMOKE_TIME) ./...

.PHONY: fuzz
fuzz: ## run every fuzz target for $(FUZZTIME) executions as a smoke test
	@# The package list is discovered, not hand-maintained: a checked-in
	@# pattern list turns into a no-op that still reports success the moment a
	@# target moves packages, and nothing announces it. grep only nominates the
	@# candidate directories; `go test -list` is the authority on the target
	@# names, so a file behind a build tag is honoured rather than guessed at.
	@dirs=$$(grep -rl '^func Fuzz' --include='*_test.go' . | xargs -n1 dirname | sort -u); \
	if [ -z "$$dirs" ]; then echo "fuzz: no fuzz targets in this module"; exit 1; fi; \
	ran=0; \
	for dir in $$dirs; do \
		for fn in $$($(GO) test -list 'Fuzz.*' $$dir 2>/dev/null | grep '^Fuzz'); do \
			echo "-> fuzz $$dir :: $$fn ($(FUZZTIME))"; \
			$(GO) test $$dir -fuzz=^$${fn}$$ -fuzztime=$(FUZZTIME) -timeout=$(FUZZ_TIMEOUT) -run=^$$ || exit 1; \
			ran=$$((ran+1)); \
		done; \
	done; \
	if [ "$$ran" -eq 0 ]; then echo "fuzz: fuzz files found but no target ran — check build tags"; exit 1; fi; \
	echo "fuzz: $$ran target(s) completed at $(FUZZTIME)"

# Every Go module of the tree: the root and the nested modules the root's
# ./... does not reach. script/requiredchecks holds the list to the go.mod
# files of the tree (TestEveryModuleIsScanned).
GO_MODULES ?= . ble/bluez ble/esphome wifi/wpasupplicant examples/ble-wifi-light

.PHONY: vuln
vuln: ## report known vulnerabilities on code paths this module and its nested modules actually call
	@# Each nested module in its own build list: its third-party requires
	@# (flynn/noise and golang.org/x/crypto in ble/esphome, godbus in
	@# ble/bluez and wifi/wpasupplicant) are in no other. Every module is
	@# scanned; the target fails when one of them reports.
	@rc=0; for m in $(GO_MODULES); do \
		echo "-> govulncheck $$m"; \
		(cd $$m && $(GOVULNCHECK) ./...) || rc=1; \
	done; exit $$rc

.PHONY: reachability
reachability: ## regenerate script/reachability/inventory.json — which exported API no test reaches
	@# The root set is this module's own tests, not a production main: go-fabric
	@# is a library, and its example programs are one host's composition. See
	@# the package doc of script/reachability for why a production-only run
	@# here would measure the wrong thing.
	$(GO) run ./script/reachability

# The regenerating guards read the working tree, untracked files included, and
# compare with HEAD: an untracked .go file would make their verdict one about a
# tree no commit holds. On CI's clean checkout this passes.
.PHONY: no-untracked-go
no-untracked-go: ## fail when the tree holds an untracked .go file (the regenerating guards read it)
	@u=$$(git ls-files --others --exclude-standard -- '*.go'); \
	if [ -n "$$u" ]; then echo "untracked .go files — commit, remove or ignore them before a regenerating guard:"; echo "$$u"; exit 1; fi

.PHONY: reachability-check
reachability-check: no-untracked-go reachability ## regenerate, then fail if the committed snapshot moved or is off its ratchet
	@git diff --quiet HEAD -- script/reachability/inventory.json script/reachability/summary.md || { \
		echo ""; \
		echo "The committed reachability snapshot is stale: regenerating it changed the file."; \
		echo "Run 'make reachability', read the diff, and commit it with the change that moved"; \
		echo "it — adjusting reachabilityUnreachedRatchet in the same commit if the count moved."; \
		echo ""; \
		git --no-pager diff --stat HEAD -- script/reachability/; \
		exit 1; \
	}
	$(GO) test -count=1 -run 'Reachab' ./script/reachability/

.PHONY: surface
surface: ## regenerate script/surfacecheck's snapshots — what a controller sees of the reference daemon, per Matter version
	@# Builds examples/reference-bridge and runs it with --dump-surface: default
	@# flags, surface policies of its Matter version alone, the node started on a loopback port to
	@# assemble its topology and stopped again (ADR 0030); surface.json and summary.md at 1.6,
	@# surface-1.7.json and summary-1.7.md at 1.7.
	GO=$(GO) $(GO) run ./script/surfacecheck

.PHONY: surface-check
surface-check: no-untracked-go surface ## regenerate, then fail if the committed surface snapshot moved
	@git diff --quiet HEAD -- 'script/surfacecheck/surface*.json' 'script/surfacecheck/summary*.md' || { \
		echo ""; \
		echo "The committed surface snapshot is stale: regenerating it changed the files."; \
		echo "Run 'make surface', read the diff — it is what a controller sees change — and"; \
		echo "commit it with the change that moved it."; \
		echo ""; \
		git --no-pager diff --stat HEAD -- script/surfacecheck/; \
		exit 1; \
	}
	$(GO) test -count=1 ./script/surfacecheck/

.PHONY: testparity
testparity: ## render notes/parity/matterjs_tests.md from the matter.js test register (no matter.js clone needed)
	$(GO) run ./script/testparity -render

.PHONY: testparity-snapshot
testparity-snapshot: ## refresh script/testparity/matterjs_tests.json from $(MATTERJS_DIR) at the schema pin (exit 2 without the clone)
	@# A pin lift's step: the diff names the matter.js test files added, removed
	@# and changed; testparity-check then lists every mapping to re-check.
	MATTERJS_DIR=$(MATTERJS_DIR) $(GO) run ./script/testparity -snapshot

.PHONY: testparity-snapshot-check
testparity-snapshot-check: no-untracked-go testparity-snapshot testparity-server ## regenerate both test snapshots from the pinned clones, then fail if either moved off the committed one
	@# testparity-check holds the register to the committed snapshots and
	@# checks only their commit and roots; this leg holds the snapshots to
	@# the clones, so a test file a snapshot lost or never gained fails.
	@# ci-net and ci.yml's cite-check job run it.
	@git diff --quiet HEAD -- script/testparity/matterjs_tests.json script/testparity/matterjsserver_tests.json || { \
		echo ""; \
		echo "A committed test snapshot is not what the pinned clone holds: regenerating it changed the file."; \
		echo "Run 'make testparity-snapshot testparity-server', read the diff, and commit it."; \
		echo ""; \
		git --no-pager diff --stat HEAD -- script/testparity/; \
		exit 1; \
	}

.PHONY: testparity-server
testparity-server: ## refresh script/testparity/matterjsserver_tests.json from $(MATTERJS_SERVER_DIR) at the matterjs-server pin (exit 2 without the clone)
	@# The matterjs-server register's snapshot step: the diff names the test
	@# files added, removed and changed; testparity-check then lists every
	@# mapping to re-check.
	MATTERJS_SERVER_DIR=$(MATTERJS_SERVER_DIR) $(GO) run ./script/testparity -server-snapshot

.PHONY: testparity-check
testparity-check: ## fail if the test register and the snapshot disagree, a Go test it names is gone, the page is stale, a FixMe skip is unregistered, or planned, ported or missing is off its ratchet
	$(GO) test -count=1 -run 'Testparity' ./script/testparity/

.PHONY: ahead-check
ahead-check: ## check the Ahead-of-matter.js markers of notes/parity/by_design.md at the pin and at MATTERJS_REF (default the clone's HEAD; weekly: MATTERJS_REF=origin/main)
	@# Built, not `go run`, for the same reason as cite-check: exit 2 (no clone,
	@# the pin or the ref unresolvable) must not read as a finding.
	@# The verdict depends on the clone: by default it reads
	@# the neighbour checkout's HEAD, with MATTERJS_REF=origin/main the ref as
	@# of its last fetch. The weekly job (matterjs-pin.yml) reads origin/main
	@# of a fresh clone; the line below names the ref's commit and date.
	@git -C $(MATTERJS_DIR) log -1 --format='ahead-check: $(MATTERJS_REF) is %h of %cs' $(MATTERJS_REF) 2>/dev/null || true
	@bin=$$(mktemp -d)/aheadcheck; $(GO) build -o $$bin ./script/aheadcheck || exit 1; \
	$$bin -matterjs $(MATTERJS_DIR) -ref $(MATTERJS_REF); rc=$$?; rm -rf $$(dirname $$bin); \
	if [ $$rc -eq 2 ]; then echo "ahead-check: no matter.js clone with the pin and $(MATTERJS_REF) at $(MATTERJS_DIR)"; fi; \
	exit $$rc

.PHONY: cite-report
cite-report: ## regenerate script/citecheck/drift.json, summary.md, registers.json, bare.json, chip.json, edges.json, constructs.json, constructs-earlier.json and stale.json — the matter.js (and matterjs-server) citations checked at the pin, connectedhomeip's at the harness commit
	@# Reads MATTERJS_DIR, MATTERJS_SERVER_DIR and CHIP_ROOT through git
	@# plumbing only (a clone may stand at any commit that has the cited ones;
	@# CHIP_ROOT must hold CHIP_TEST_IMAGE_COMMIT). stale.json and
	@# constructs-earlier.json read the commits followed before as well
	@# (stalecheck.go, constructgate.go), which both clones must hold too. Exit 2 when a clone or a commit is missing.
	$(GO) run ./script/citecheck -matterjs $(MATTERJS_DIR) -server $(MATTERJS_SERVER_DIR) -chip $(CHIP_ROOT) -report -earlier

.PHONY: chip-drift
chip-drift: ## list the connectedhomeip files the production code cites that changed since FROM=<old harness commit>, most changed first (TO=<commit>, default the harness commit): what a chip lift reads
	@test -n "$(FROM)" || { echo "chip-drift: FROM=<old harness commit> is missing"; exit 2; }
	@$(GO) run ./script/citecheck -chip $(CHIP_ROOT) -chip-drift $(FROM) -chip-to "$(TO)"

.PHONY: cite-check
cite-check: no-untracked-go ## regenerate the citation artefacts, then fail on a hard error or when they moved off the committed ones
	@# Built, not `go run`: go run turns every non-zero exit into 1, and exit 2
	@# (no clone, no pin) must not read as "hard errors".
	@bin=$$(mktemp -d)/citecheck; $(GO) build -o $$bin ./script/citecheck || exit 1; \
	$$bin -matterjs $(MATTERJS_DIR) -server $(MATTERJS_SERVER_DIR) -chip $(CHIP_ROOT); rc=$$?; rm -rf $$(dirname $$bin); \
	if [ $$rc -eq 2 ]; then echo "cite-check: no matter.js clone with the pin at $(MATTERJS_DIR), no matterjs-server clone at $(MATTERJS_SERVER_DIR), or no connectedhomeip clone with CHIP_TEST_IMAGE_COMMIT at $(CHIP_ROOT)"; exit 2; fi; \
	git diff --quiet HEAD -- script/citecheck/drift.json script/citecheck/summary.md script/citecheck/registers.json script/citecheck/chip.json script/citecheck/bare.json script/citecheck/edges.json script/citecheck/constructs.json || { \
		echo ""; \
		echo "The committed citation artefacts are stale: regenerating them changed the files."; \
		echo "Run 'make cite-report', read the diff, and commit it with the change that moved"; \
		echo "it — adjusting citecheckDriftRatchet in the same commit if the drift count moved."; \
		echo ""; \
		git --no-pager diff --stat HEAD -- script/citecheck/; \
		exit 1; \
	}; \
	if [ $$rc -ne 0 ]; then echo "cite-check: hard errors (summary.md lists them)"; exit $$rc; fi
	$(GO) test -count=1 -run 'Citecheck' ./script/citecheck/

# The file header (script/headercheck): SPDX and copyright line, the latter
# naming the projects a file has portions of. TestLicenseHeaderOnEveryGoFile
# holds every file to its line offline; header-check measures the comment
# text the files share with matter.js, connectedhomeip and matterjs-server.
.PHONY: headers
headers: ## set the copyright line of every file from what it says (generated files: their generators, see script/headercheck)
	$(GO) run ./script/headercheck

.PHONY: header-check
header-check: no-untracked-go ## fail when a file has comment text of a source it does not name, text script/headercheck/overlap.json does not record, or a list in a source's order that lists.tsv does not
	@# Built, not `go run`, for the same reason as cite-check: exit 2 (no
	@# clone, a commit missing) must not read as a finding.
	@bin=$$(mktemp -d)/headercheck; $(GO) build -o $$bin ./script/headercheck || exit 1; \
	$$bin -overlap -matterjs $(MATTERJS_DIR) -server $(MATTERJS_SERVER_DIR) -chip $(CHIP_ROOT); rc=$$?; rm -rf $$(dirname $$bin); exit $$rc
	$(GO) test -count=1 -run 'Headercheck' ./script/headercheck/

.PHONY: header-upstream
header-upstream: ## as header-check, against UPSTREAM_REF of the three clones instead of the pins: what the next lift would bring; writes nothing
	$(GO) run ./script/headercheck -upstream "$(UPSTREAM_REF)" -matterjs $(MATTERJS_DIR) -server $(MATTERJS_SERVER_DIR) -chip $(CHIP_ROOT)
UPSTREAM_REF ?= origin/HEAD

.PHONY: header-report
header-report: no-untracked-go ## write script/headercheck/notices.tsv from the sources and take the comment text that is gone out of overlap.json (new text is refused); the two ratchets follow in the same commit
	$(GO) run ./script/headercheck -overlap -update -matterjs $(MATTERJS_DIR) -server $(MATTERJS_SERVER_DIR) -chip $(CHIP_ROOT)

.PHONY: header-accept
header-accept: no-untracked-go ## as header-report, and take new comment text into overlap.json with REASON (a renamed file, a source that adopted the words)
	@test -n "$(REASON)" || { echo "header-accept: set REASON"; exit 2; }
	$(GO) run ./script/headercheck -overlap -accept "$(REASON)" -matterjs $(MATTERJS_DIR) -server $(MATTERJS_SERVER_DIR) -chip $(CHIP_ROOT)

# The specification is not in the repository: MATTER_SPEC_TEXT names a
# directory with its documents as text (pdftotext -layout). Without it the
# check does not run and says so. script/headercheck/spectext.tsv holds what it
# found by file, and TestHeadercheckSpecText fails for a file whose words are
# others.
.PHONY: spectext-check
spectext-check: no-untracked-go ## fail when a tracked text has a run of the Matter specification's words (needs MATTER_SPEC_TEXT, a directory with its text)
	$(GO) run ./script/headercheck -spectext

.PHONY: spectext-report
spectext-report: no-untracked-go ## as spectext-check, and write script/headercheck/spectext.tsv; commit it with the text that moved
	$(GO) run ./script/headercheck -spectext -update

.PHONY: spectext-sense
spectext-sense: no-untracked-go ## list the clauses close to one sentence of the Matter specification that nobody read, before a release and at a pin lift (needs MATTER_SPEC_TEXT); READ=1 records them as read
	$(GO) run ./script/headercheck -sense $(if $(READ),-update)

.PHONY: compared
compared: no-untracked-go ## take the final rows of a table of reads (FROM) into script/headercheck/compared.tsv, and write the notices, the copyright lines and the lists that follow; `make header-report` afterwards
	@test -n "$(FROM)" || { echo "compared: set FROM"; exit 2; }
	$(GO) run ./script/headercheck -compared "$(FROM)" -matterjs $(MATTERJS_DIR) -server $(MATTERJS_SERVER_DIR) -chip $(CHIP_ROOT)

.PHONY: structure-list
structure-list: ## list the files that declare the structure of a source file, as TSV: source, project, reason, code lines, the source's commits in the six months before its pin (REASON='pin lifts' keeps one reason)
	@$(GO) run ./script/headercheck -structures -reason "$(REASON)" -matterjs $(MATTERJS_DIR) -server $(MATTERJS_SERVER_DIR) -chip $(CHIP_ROOT)

.PHONY: ledger
ledger: ## print the open cells of the provenance ledger and its totals (script/headercheck)
	$(GO) run ./script/headercheck -ledger

.PHONY: provenance-sample
provenance-sample: ## print the repeatable random sample of files of SEED, without their class, for an independent read (script/headercheck/sample.go)
	@$(GO) run ./script/headercheck -sample $(SEED)

# --- the real-commissioner guard ----------------------------------------
#
# CHIP_TEST_IMAGE (below) is the SINGLE SOURCE for the commissioner, the CSA
# certification harness and the CHIP reference apps this module is tested
# against: the suite, the certification families and the CI control leg
# (.github/workflows/chiptool.yml) all run inside it.
#
# CHIP_CERT_BINS_IMAGE is only the host fallback: `make chiptool-extract`
# copies chip-tool out of it for a run without Docker (arm64 hosts; the image
# publishes arm64 manifests only). Bump it deliberately, like the image pin.
# Pinned by digest as well: the tag names a commit but can be pushed again;
# the digest is the index `docker buildx imagetools inspect` printed for the
# tag on 2026-11-18.
CHIP_CERT_BINS_IMAGE ?= connectedhomeip/chip-cert-bins:6feac778f196483b6355d35fc529f183b293b71f@sha256:aa51b88d33e8a29304941eecd46eae5f6e4aa597627581c9d6b425895e8fb0ba
CHIPTOOL_BIN_DIR     ?= bin

# The CHIP test harness image the chip-tool suite runs by default: the
# module's own (internal/chiptool/image, built and pushed by
# .github/workflows/chip-image.yml, amd64), which is matter.js's CHIP image
# (CHIP_BASE_IMAGE, ../matter.js/support/chip: chip-tool, the YAML and Python
# certification cases and the CHIP reference apps at one CHIP commit) plus
# chip's jf-admin-app, jf-control-app and Push AV server at that commit, its all-devices-app, fabric-admin, fabric-bridge-app and
# lighting app without a UniqueID (2026-12), and chip-tool-ble and all-clusters-app-ble (BLE and Wi-Fi on) with bluezoo for the BLE-Wi-Fi leg; the Dockerfile lists
# the rest. Both pinned by digest, never a floating tag; the CHIP commit
# is in the images' org.opencontainers.image.revision label and
# /etc/chip-version, recorded below; `make chiptool-setup` checks the CHIP
# source out at that commit. Bump the three together, deliberately: a new
# digest is a new commissioner and a new case set — lift CHIP_BASE_IMAGE and
# the commit, dispatch chip-image.yml, then pin the digest it prints here.
CHIP_BASE_IMAGE        ?= ghcr.io/matter-js/chip@sha256:85ca8edc32a3e0659b31059f38b67b2554a7f66f1a5ec99632a4a2cfbfd57d57
CHIP_TEST_IMAGE        ?= ghcr.io/thingfabric/go-fabric-chip@sha256:69da7e65a1ca93a6ca6d8aca1f9247811fbae63ccc825488ffde23a157cb900b
CHIP_TEST_IMAGE_COMMIT ?= 043d5633caf595cf69465d9fe9ae69d58b729ab9

# The CHIP data model directory the snapshot is cross-checked against
# (internal/chipdm): data_model/<the snapshot's Matter revision>, read at
# CHIP_TEST_IMAGE_COMMIT from a connectedhomeip checkout at test time and
# never committed (ADR 0015). TestChipDataModelPins holds it to
# parity/schema.json's revision.
CHIP_DATA_MODEL_VERSION ?= 1.6.1

# The data_model directories the specification-level cross-check reads
# (internal/chipdm TestChipDataModelLevels, ADR 0015 addendum 2026-10-30):
# one per level in parity/levels (DataModelVersion: 1.6.0 reads data_model/1.6).
CHIP_LEVEL_DATA_MODELS ?= 1.4 1.4.1 1.4.2 1.5.1 1.6 1.6.1

# The versions in preview (ADR 0039 decision 7): parity/preview/<version>.json
# is made of the ZAP XML under src/app at CHIP_TEST_IMAGE_COMMIT, and held to
# data_model/<version>. TestChipDataModelPreviewPins holds the list to
# parity/preview.
CHIP_PREVIEW_VERSIONS ?= 1.7

.PHONY: chiptool-extract
chiptool-extract: ## copy chip-tool out of the pinned chip-cert-bins image into ./bin (arm64 hosts; ~2.5 GiB pull)
	@# The image publishes arm64 manifests only. On any other host the pull
	@# fails with Docker's "no matching manifest for linux/amd64", which names
	@# neither the cause nor a way out -- so say both before Docker does.
	@arch=$$(uname -m); case "$$arch" in aarch64|arm64) ;; *) \
		echo "chiptool-extract: $(CHIP_CERT_BINS_IMAGE) publishes linux/arm64 only; this host is $$arch."; \
		echo "  On amd64, use the chip-tool snap instead -- the suite finds it on PATH and"; \
		echo "  keeps its storage under ~/snap/chip-tool/common by itself:"; \
		echo "      sudo snap install chip-tool"; \
		echo "  or point GOFABRIC_CHIPTOOL_BIN at any other chip-tool build."; \
		echo "  See internal/chiptool/doc.go for what differs between the snap and the CI pin."; \
		exit 1;; esac
	@mkdir -p $(CHIPTOOL_BIN_DIR)
	@# /root/chip-tool in the image is a symlink; /root/apps/chip-tool is the file.
	docker create --name gofabric-chip-cert-bins $(CHIP_CERT_BINS_IMAGE)
	docker cp gofabric-chip-cert-bins:/root/apps/chip-tool $(CHIPTOOL_BIN_DIR)/chip-tool
	docker rm gofabric-chip-cert-bins
	chmod +x $(CHIPTOOL_BIN_DIR)/chip-tool
	@# The suite logs this sidecar as the binary's identity in every run.
	@echo "$(CHIP_CERT_BINS_IMAGE)" > $(CHIPTOOL_BIN_DIR)/chip-tool.source

# Where `make chiptool-setup` puts the CHIP source: the path CLAUDE.md names
# for the connectedhomeip checkout, beside the main working tree — also when
# make runs in a linked git worktree, whose ../ is not that tree's
# (git rev-parse --git-common-dir names the main tree's .git). Outside git it
# is ../connectedhomeip.
GIT_COMMON_DIR := $(shell git rev-parse --path-format=absolute --git-common-dir 2>/dev/null)
CHIP_ROOT ?= $(if $(GIT_COMMON_DIR),$(abspath $(dir $(GIT_COMMON_DIR))../connectedhomeip),../connectedhomeip)

.PHONY: chiptool-setup
chiptool-setup: ## sparse connectedhomeip checkout at the harness image's CHIP commit (source to read, nothing to build)
	script/chiptool-setup.sh "$(CHIP_TEST_IMAGE_COMMIT)" "$(CHIP_ROOT)" "data_model/$(CHIP_DATA_MODEL_VERSION)" $(addprefix data_model/,$(CHIP_LEVEL_DATA_MODELS) $(CHIP_PREVIEW_VERSIONS))

.PHONY: chipdm-check
chipdm-check: ## run the CHIP data model cross-check against CHIP_ROOT, for the snapshot and the versions in preview; fails instead of skipping without the checkout
	GOFABRIC_CHIP_ROOT="$(abspath $(CHIP_ROOT))" GOFABRIC_CHIP_REQUIRED=1 $(GO) test -count=1 -run 'TestChipDataModel|TestCompareSeededDifferences' -v ./internal/chipdm/

.PHONY: chipcases-check
chipcases-check: ## hold the certification family table to chip's Python cases at CHIP_TEST_IMAGE_COMMIT (CHIP_ROOT); fails instead of skipping without the checkout
	GOFABRIC_CHIP_ROOT="$(abspath $(CHIP_ROOT))" GOFABRIC_CHIP_REQUIRED=1 $(GO) test -count=1 -run 'TestChipPythonCasesCovered|TestChipPythonCoverageSeeded|TestChipPyCaseID' -v ./internal/chiptool/

.PHONY: pinned-examples-check
pinned-examples-check: ## hold the certificates and setup data the tests carry in place of matter.js's to the originals at the schema pin (MATTERJS_DIR); fails instead of skipping without the clone
	MATTERJS_DIR="$(abspath $(MATTERJS_DIR))" GOFABRIC_MATTERJS_REQUIRED=1 $(GO) test -count=1 -run 'TestPqcAnnexHCertificatesParityMatterJS|TestCertificatesPinnedSetParityMatterJS|TestQrCodeTlvDataPinnedParityMatterJS' -v ./controller/attestation/ ./secure/mattercert/ ./secure/setup/

.PHONY: generate-preview-overlay
generate-preview-overlay: ## write parity/preview/<version>.json of the versions in preview from the ZAP XML of CHIP_ROOT at CHIP_TEST_IMAGE_COMMIT and the list of the values not taken over
	GOFABRIC_CHIP_ROOT="$(abspath $(CHIP_ROOT))" GOFABRIC_CHIP_REQUIRED=1 $(GO) test -count=1 -run 'TestChipDataModelPreviewRejected' ./internal/chipdm/ -args -update-preview-rejected
	for v in $(CHIP_PREVIEW_VERSIONS); do $(GO) run ./script/zapextract -chip "$(abspath $(CHIP_ROOT))" -commit $(CHIP_TEST_IMAGE_COMMIT) -version $$v || exit 1; done

.PHONY: chipdm-report
chipdm-report: ## rewrite the generated block of docs/chip-datamodel-crosscheck.md from CHIP_ROOT
	GOFABRIC_CHIP_ROOT="$(abspath $(CHIP_ROOT))" GOFABRIC_CHIP_REQUIRED=1 $(GO) test -count=1 -run 'TestChipDataModelCrosscheck' ./internal/chipdm/ -args -update-chipdm-doc

.PHONY: chiptool-image
chiptool-image: ## pull the pinned CHIP test harness image (the suite also pulls it on first use)
	@# The pin in this file is a digest, never a tag (the comment over
	@# CHIP_BASE_IMAGE); a value set on the command line or in the
	@# environment is the caller's own and is not checked.
	@case "$(origin CHIP_TEST_IMAGE)/$(CHIP_TEST_IMAGE)" in file/*@sha256:*|command\ line/*|environment*) ;; *) \
		echo "chiptool-image: CHIP_TEST_IMAGE in the Makefile ($(CHIP_TEST_IMAGE)) is not pinned by digest (@sha256:…)"; exit 1;; esac
	docker pull $(CHIP_TEST_IMAGE)

.PHONY: chiptool-build
chiptool-build: ## build the reference daemon the chip-tool guard commissions
	$(GO) build -o $(CHIPTOOL_BIN_DIR)/reference-bridge ./examples/reference-bridge

# CHIPTOOL_TIMEOUT bounds the commissioning test and the chip-tool suite;
# CHIP_FAMILIES_TIMEOUT the certification families, which run for hours in
# full. Raise them rather than trimming tests. The Go-TH leg alone ran
# 36 minutes on a developer machine once it held 104 cases (2026-11-15),
# several of which wait out a three-minute commissioning window, and
# 2453 s on a runner (chiptool.yml run 43707934752); CI runs it in three
# groups of its own (chiptool.yml, job gocert).
CHIPTOOL_TIMEOUT      ?= 5400s
CHIP_FAMILIES_TIMEOUT ?= 10h

# GOFABRIC_MATTER_VERSION=1.7 in the environment runs chiptool-test, chiptool-gocert and
# chiptool-families at that Matter version, held to the fixtures below testdata/1.7; without it they
# run at 1.6 (internal/chiptool/doc.go, "The Matter version of a run").

# The top-level tests `make chiptool-test` leaves to their own targets.
# CI's chip-tool job adds TestGoCertificationCases, which its gocert job
# runs in groups (`make chiptool-test CHIPTOOL_TEST_SKIP_GOCERT=1`).
CHIPTOOL_TEST_SKIP := TestChipCertificationFamilies|TestChipToolBLEWiFi|TestChipToolBLECases
ifeq ($(CHIPTOOL_TEST_SKIP_GOCERT),1)
CHIPTOOL_TEST_SKIP := $(CHIPTOOL_TEST_SKIP)|TestGoCertificationCases
endif

.PHONY: chiptool-test
chiptool-test: chiptool-build ## commission the reference daemon and run the chip-tool suite (Linux + Docker, or a host chip-tool)
	@# Skips itself, naming the missing prerequisite, without Docker or a
	@# chip-tool; fails loudly on a missing daemon binary, which
	@# chiptool-build has just produced.
	$(GO) test -tags=chiptool -count=1 -timeout=$(CHIPTOOL_TIMEOUT) -v \
		-skip '^($(CHIPTOOL_TEST_SKIP))$$' ./internal/chiptool/...

# `make chiptool-container`: the chip-tool suite's host fallback inside one linux/arm64 container
# on a user-defined IPv6 bridge network, never the host network — for a machine that cannot run the
# harness image on its host network (a Mac under Docker Desktop). The container holds the pinned
# chip-tool (CHIP_CERT_BINS_IMAGE, arm64 only), Go at go.mod's version, and an avahi of its own.
# Two legs are skipped, each for a measured reason (2026-11-13, main 95e03096): the group toggle of
# TestChipToolSuite/groups never arrives in the container (the cause — presumably multicast on the
# bridge network — is not established), and the Go-TH cases against the harness image need Docker
# inside the container. The certification families and the BLE legs need the harness image and stay
# in CI. CHIPTOOL_CONTAINER_RUN narrows the run, e.g.
# CHIPTOOL_CONTAINER_RUN='^TestChipToolCommissionsReferenceBridge$$'. The target leaves behind what
# makes the next run fast: the image $(CHIPTOOL_CONTAINER_IMAGE), the network
# $(CHIPTOOL_CONTAINER_NETWORK) and the Docker volumes gofabric-chiptool-gomod and
# gofabric-chiptool-gocache (Go's module and build caches).
CHIPTOOL_CONTAINER_IMAGE   ?= gofabric-chiptool-container:local
CHIPTOOL_CONTAINER_NETWORK ?= gofabric-chiptool
CHIPTOOL_CONTAINER_SUBNET  ?= fd00:6f66:6162:c7::/64
CHIPTOOL_CONTAINER_RUN     ?= .
CHIPTOOL_CONTAINER_SKIP    ?= ^(TestChipCertificationFamilies|TestChipToolBLEWiFi|TestChipToolBLECases)$$|^TestChipToolSuite$$/^groups$$|^TestGoCertificationCases$$/^(CAMERA-GO|WEBRTCR)$$|^TestGoCertificationCases$$/^DA$$/^1\.[4689]$$|^TestGoCertificationCases$$/^SC$$/^3\.5$$
GO_MOD_VERSION := $(shell sed -n 's/^go //p' go.mod)
# The Go image of chiptool-container, by tag and digest (the index digest of
# golang:1.27.5 on 2026-12-28). The target refuses a GO_IMAGE whose version
# is not go.mod's: a digest that outlived a go.mod bump would build with the
# old Go under the new tag's name.
GO_IMAGE ?= golang:1.27.5@sha256:3e9fdd830830e9c6005d172aefd8a14aa1fd193c9975c6cb244b7810173f6d1a

.PHONY: chiptool-container
chiptool-container: ## the chip-tool suite's host fallback in one linux/arm64 container on a bridge network — the local loop where the harness image cannot use the host network (arm64 + Docker)
	@arch=$$(uname -m); case "$$arch" in aarch64|arm64) ;; *) \
		echo "chiptool-container: $(CHIP_CERT_BINS_IMAGE) publishes linux/arm64 only; this host is $$arch."; \
		echo "  On amd64 Linux use 'make chiptool-test' (the harness image)."; \
		exit 1;; esac
	@case "$(CHIPTOOL_CONTAINER_NETWORK)" in host|none|bridge|"") \
		echo "chiptool-container: CHIPTOOL_CONTAINER_NETWORK must be a user-defined bridge network, not '$(CHIPTOOL_CONTAINER_NETWORK)': this target never runs on the host network."; \
		exit 1;; esac
	@docker network inspect $(CHIPTOOL_CONTAINER_NETWORK) >/dev/null 2>&1 || \
		docker network create --ipv6 --subnet $(CHIPTOOL_CONTAINER_SUBNET) $(CHIPTOOL_CONTAINER_NETWORK) >/dev/null
	@[ "$$(docker network inspect -f '{{.EnableIPv6}}' $(CHIPTOOL_CONTAINER_NETWORK))" = "true" ] || { \
		echo "chiptool-container: the network $(CHIPTOOL_CONTAINER_NETWORK) exists without IPv6, which Matter needs; name another with CHIPTOOL_CONTAINER_NETWORK."; \
		exit 1; }
	@case "$(GO_IMAGE)" in golang:$(GO_MOD_VERSION)@sha256:*) ;; *) \
		echo "chiptool-container: GO_IMAGE $(GO_IMAGE) is not golang:$(GO_MOD_VERSION)@sha256:… — move the pin with go.mod"; \
		exit 1;; esac
	docker build --platform linux/arm64 \
		--build-arg CHIP_CERT_BINS_IMAGE=$(CHIP_CERT_BINS_IMAGE) \
		--build-arg GO_IMAGE=$(GO_IMAGE) \
		-t $(CHIPTOOL_CONTAINER_IMAGE) internal/chiptool/container
	docker run --rm --platform linux/arm64 --network $(CHIPTOOL_CONTAINER_NETWORK) \
		-v "$(CURDIR)":/src \
		-v gofabric-chiptool-gomod:/go/pkg/mod \
		-v gofabric-chiptool-gocache:/root/.cache/go-build \
		$(CHIPTOOL_CONTAINER_IMAGE) \
		-timeout=$(CHIPTOOL_TIMEOUT) -run '$(CHIPTOOL_CONTAINER_RUN)' -skip '$(CHIPTOOL_CONTAINER_SKIP)'

.PHONY: chiptool-ble-wifi
chiptool-ble-wifi: ## chip-tool-ble commissions examples/ble-wifi-light over BLE onto Wi-Fi under chip's BlueZ and wpa_supplicant mocks, all-clusters-app-ble as the control (Linux + Docker, a privileged container)
	@# Required: an image without the -ble binaries or bluezoo, or no Docker,
	@# fails (GOFABRIC_CHIP_BLEWIFI=require); =1 by hand lets it skip.
	GOFABRIC_CHIP_BLEWIFI=require $(GO) test -tags=chiptool -count=1 -timeout=40m -v \
		-run '^TestChipToolBLEWiFi$$' ./internal/chiptool/...

.PHONY: chiptool-ble-cases
chiptool-ble-cases: ## chip's Python certification cases that commission over BLE onto Wi-Fi, against examples/ble-wifi-light under chip's mocks, all-clusters-app-ble as the control (Linux + Docker, a privileged container)
	@# Required (GOFABRIC_CHIP_BLECASES=require): no Docker fails; an image
	@# without the BLE Python controller (/opt/matter-ble) skips, naming why.
	GOFABRIC_CHIP_BLECASES=require $(GO) test -tags=chiptool -count=1 -timeout=40m -v \
		-run '^TestChipToolBLECases$$' ./internal/chiptool/...

.PHONY: chiptool-gocert
chiptool-gocert: chiptool-build ## run the Go-TH leg alone: matter.js's cert cases with the Go controller as TH (read mirrored) and as DUT (GOFABRIC_GOCERT=DD,ICDM narrows, -CADMIN leaves a family out)
	@# Part of chiptool-test's scope as well; needs the daemon binary and
	@# the host's multicast, and Docker with the CHIP harness image for
	@# the cases of chiptool.yml's gocert-image group (goCertCase.image).
	@# GOFABRIC_GOCERT takes families and case ids, comma-separated; an
	@# entry with a leading - excludes, and an entry that names no
	@# registered case fails the test. GOCERT_ARGS=-update-chip-cases
	@# writes the counts of the cases that pass into the golden file.
	$(GO) test -tags=chiptool -count=1 -timeout=$(CHIPTOOL_TIMEOUT) -v \
		-run '^TestGoCertificationCases$$' ./internal/chiptool/... $(if $(GOCERT_ARGS),-args $(GOCERT_ARGS))

.PHONY: chiptool-families
chiptool-families: chiptool-build ## run the CSA certification families in the CHIP harness image (GOFABRIC_CHIP_FAMILIES=IDM,ACL narrows)
	$(GO) test -tags=chiptool -count=1 -timeout=$(CHIP_FAMILIES_TIMEOUT) -v \
		-run '^TestChipCertificationFamilies$$' ./internal/chiptool/...

.PHONY: chiptool-families-update
chiptool-families-update: chiptool-build ## the families run that rewrites its fixtures: PICS slices, chip-cases golden, docs/certifiability.md (read the diff before committing)
	$(GO) test -tags=chiptool -count=1 -timeout=$(CHIP_FAMILIES_TIMEOUT) -v \
		-run '^TestChipCertificationFamilies$$' ./internal/chiptool/... \
		-args -update-chip-cases -update-certifiability-doc

.PHONY: chiptool-fixtures-apply
chiptool-fixtures-apply: ## take a fixture run's artefacts into the tree (DIR=<directory of gh run download>, COMMIT=<the run's commit> where the artefacts do not name it, MATTER_VERSION=1.7 for that version's)
	@# Entry by entry against the run's commit (script/fixtures): a conflict
	@# writes nothing. The status page is rendered from the result, and the
	@# slices are held to the daemon's compositions.
	$(GO) run ./script/fixtures -dir "$(DIR)" -commit "$(COMMIT)" -matter-version "$(MATTER_VERSION)"
	$(GO) test -count=1 -run '^TestCertifiabilityDocument$$' ./internal/chiptool/ -args -update-certifiability-doc
	$(GO) test -count=1 -run '^(TestCertifiabilityDocument|TestCommittedSlicesMatchComposition)$$' ./internal/chiptool/

# What fmt and fmt-check hand gofumpt: every top-level directory and the
# top-level .go files, but not .claude, whose worktrees hold other
# branches' files (agent worktrees). `gofumpt -w .` rewrote them, and a
# file there that does not parse failed fmt-check.
GOFUMPT_PATHS = $$(find . -mindepth 1 -maxdepth 1 \( -type d ! -name .claude ! -name .git \) -o \( -type f -name '*.go' \))

.PHONY: fmt
fmt: ## format with gofumpt
	$(GOFUMPT) -w $(GOFUMPT_PATHS)

.PHONY: fmt-check
fmt-check: ## fail when gofumpt would reformat a file, or when gofumpt itself fails
	@# gofumpt reads GOFUMPT_PATHS (no .claude). Its own status is read,
	@# so a missing or failing formatter is a failure, not an empty list;
	@# no temporary file, so concurrent runs do not share one.
	@out=$$($(GOFUMPT) -l $(GOFUMPT_PATHS)) || \
		{ echo "gofumpt: '$(GOFUMPT) -l' failed (installed? make setup)"; exit 1; }; \
		test -z "$$out" || { printf '%s\n' "$$out"; echo "gofumpt: files need formatting (run 'make fmt')"; exit 1; }

.PHONY: lint
lint: fmt-check ## gofumpt check + golangci-lint + module hygiene
	$(GOLANGCI_LINT) config verify
	$(GOLANGCI_LINT) run --timeout=$(GOLANGCI_TIMEOUT) ./...
	@# The chip-tool harness builds only with the chiptool tag; lint it under
	@# that tag so it is held to the module's standard.
	$(GOLANGCI_LINT) run --timeout=$(GOLANGCI_TIMEOUT) --build-tags chiptool ./internal/chiptool/...
	$(GO) mod tidy -diff
	$(GO) mod verify

.PHONY: tidy
tidy: ## tidy go.mod / go.sum
	$(GO) mod tidy

.PHONY: generate-matter-schema
generate-matter-schema: ## regenerate parity/schema.json, schema/ and the generated cluster definitions from a matter.js checkout
	# packages/model is built at the checkout's HEAD first: the extractor
	# imports the build output, which git ignores, so a stale build would
	# yield a snapshot labelled with HEAD.
	cd $(MATTERJS_DIR)/packages/model && npm run --silent build
	# The extractor runs inside the matter.js tree so its bare @matter/model
	# import resolves; the copy is removed again even when node fails.
	cp script/extract-from-matter-js.ts $(MATTERJS_DIR)/.gofabric-extract.mts
	# The snapshot is written to a temporary file and moved into place only
	# on success: a failing extractor must not truncate the committed pin.
	# A node that cannot run TypeScript itself (a distribution build without
	# type stripping) gets it transpiled by the checkout's own esbuild first.
	cd $(MATTERJS_DIR) && { \
		if [ -x node_modules/.bin/esbuild ]; then \
			node_modules/.bin/esbuild --log-level=warning --format=esm --platform=node \
				.gofabric-extract.mts --outfile=.gofabric-extract.mjs && \
			node .gofabric-extract.mjs; \
		else node .gofabric-extract.mts; fi; \
	} > $(CURDIR)/parity/schema.json.tmp; \
		rc=$$?; rm -f .gofabric-extract.mts .gofabric-extract.mjs; \
		if [ $$rc -ne 0 ]; then rm -f $(CURDIR)/parity/schema.json.tmp; exit $$rc; fi
	mv parity/schema.json.tmp parity/schema.json
	$(GO) run ./script/generate_matter_schema.go
	$(GOFUMPT) -w schema/
	@# The cluster definitions under cluster/spec/ (ADR 0013) are generated
	@# from the same snapshot; script/clustergen/clusters.go lists which.
	$(GO) run ./script/clustergen
	@# The device types under device/ (ADR 0018) reference those definitions;
	@# script/devicegen/devicetypes.go lists which.
	$(GO) run ./script/devicegen

# The specification levels (ADR 0030 decision 5): one matter.js release tag
# per Matter revision matter.js shipped, extracted by
# script/extract-levels-from-matter-js.ts into parity/levels/<revision>.json
# (script/generate-level.sh: a detached worktree of MATTERJS_DIR at the tag,
# the tag's own npm ci and model build, removed again on exit), then
# schema/levels_gen.go and docs/reference/spec-levels.md (script/levelgen).
# Refreshing a level file is a review decision like the main snapshot — it
# changes what upstream says a revision contains; read the diff before
# committing. LEVELS_WORKDIR picks where the worktrees go.
MATTERJS_LEVEL_TAGS ?= v0.13.0 v0.14.0 v0.16.0 v0.17.0 v0.17.9 v0.18.0

# The controller profiles: surface/profiles_gen.go from the evidence
# register notes/parity/controller_profiles.md (script/profilegen). go
# test ./script/profilegen/ fails when the generated file is stale or a
# row breaks the register's rules — a remove row that is not Reproduced
# among them.
.PHONY: generate-profiles
generate-profiles: ## regenerate surface/profiles_gen.go from notes/parity/controller_profiles.md
	$(GO) run ./script/profilegen

.PHONY: generate-levels
generate-levels: ## re-extract every parity/levels/<level>.json from MATTERJS_LEVEL_TAGS, then schema/levels_gen.go (a review decision)
	@for t in $(MATTERJS_LEVEL_TAGS); do script/generate-level.sh $$t "$(MATTERJS_DIR)" parity/levels || exit $$?; done
	$(GO) run ./script/levelgen

.PHONY: generate-level
generate-level: ## re-extract one level: make generate-level TAG=v0.16.0 (a review decision)
	@test -n "$(TAG)" || { echo "generate-level: set TAG=<matter.js tag>"; exit 2; }
	script/generate-level.sh "$(TAG)" "$(MATTERJS_DIR)" parity/levels
	$(GO) run ./script/levelgen

.PHONY: update-dcl-snapshot
update-dcl-snapshot: ## refetch controller/dcl/snapshot/data (PAAs, CD signers, SOURCE) from the production DCL — a review step, read the diff before committing
	@# Never automatic: like the schema refresh this changes what the
	@# controller trusts. The CRL check stays online (controller/dcl).
	$(GO) run ./script/dclsnapshot -out controller/dcl/snapshot/data

.PHONY: ble-virtual-test
ble-virtual-test: ## BLE end to end over btvirt, both directions: pair --ble -> a matter.js node on bleno; pair --ble and matter.js -> examples/ble-wifi-light on BlueZ (Linux; sudo, bluez + bluez-test-tools, Node.js, make, g++; hostapd + wpa_supplicant + mac80211_hwsim for its Wi-Fi)
	@# The same script .github/workflows/ble-virtual.yml runs. Exit 2 is the
	@# environment (btvirt, BlueZ, Node.js, the bleno build, the HCI claim),
	@# exit 1 a defect.
	script/ble-virtual-test.sh

.PHONY: otbr-virtual-test
otbr-virtual-test: ## the OTBR adapter against an otbr-agent on the simulation RCP, built from ot-br-posix (Linux; sudo, the agent's bootstrap dependencies; OTBR_REF picks the ref)
	@# The same script .github/workflows/otbr-virtual.yml runs (ADR 0027
	@# decision 7). Exit 2 is the environment (the clone, the bootstrap, the
	@# builds, the agent), exit 1 a defect.
	script/otbr-virtual-test.sh

# ble/bluez is a Go module of its own (ADR 0024 decision 3): the main
# module's ./... does not reach it, so it has its own leg. The !linux stub
# is built for darwin as well.
BLUEZ_DIR ?= ble/bluez

.PHONY: bluez-check
bluez-check: ## the ble/bluez sub-module: build (Linux and the stub), vet, test, golangci-lint, go mod tidy -diff
	cd $(BLUEZ_DIR) && $(GO) build ./...
	cd $(BLUEZ_DIR) && GOOS=darwin $(GO) build ./...
	cd $(BLUEZ_DIR) && $(GO) vet ./...
	cd $(BLUEZ_DIR) && $(GO) test -count=1 ./...
	cd $(BLUEZ_DIR) && $(GOLANGCI_LINT) run --timeout=$(GOLANGCI_TIMEOUT) ./...
	cd $(BLUEZ_DIR) && $(GO) mod tidy -diff
	cd $(BLUEZ_DIR) && $(GO) mod verify

# ble/esphome is a Go module of its own as well (ADR 0024 decision 3): BLE
# commissioning through ESPHome Bluetooth proxies, with its one Noise
# library. Pure Go, so it builds for every platform; its tests run against
# the in-process fake proxy (ble/esphome/esphometest).
ESPHOME_DIR ?= ble/esphome

.PHONY: esphome-check
esphome-check: ## the ble/esphome sub-module: build (Linux, darwin, windows), vet, test with -race, golangci-lint, go mod tidy -diff
	cd $(ESPHOME_DIR) && $(GO) build ./...
	cd $(ESPHOME_DIR) && GOOS=darwin $(GO) build ./...
	cd $(ESPHOME_DIR) && GOOS=windows $(GO) build ./...
	cd $(ESPHOME_DIR) && $(GO) vet ./...
	cd $(ESPHOME_DIR) && CGO_ENABLED=1 $(GO) test -race -count=1 ./...
	cd $(ESPHOME_DIR) && $(GOLANGCI_LINT) run --timeout=$(GOLANGCI_TIMEOUT) ./...
	cd $(ESPHOME_DIR) && $(GO) mod tidy -diff
	cd $(ESPHOME_DIR) && $(GO) mod verify

# wifi/wpasupplicant is a Go module of its own (ADR 0031): the
# node's Wi-Fi driver over wpa_supplicant's D-Bus interface, with godbus.
# The main module's ./... does not reach it. The !linux stub is built for
# darwin as well; its tests run over an in-process bus.
WPASUPPLICANT_DIR ?= wifi/wpasupplicant

.PHONY: wpasupplicant-check
wpasupplicant-check: ## the wifi/wpasupplicant sub-module: build (Linux and the stub), vet, test with -race, golangci-lint, go mod tidy -diff
	cd $(WPASUPPLICANT_DIR) && $(GO) build ./...
	cd $(WPASUPPLICANT_DIR) && GOOS=darwin $(GO) build ./...
	cd $(WPASUPPLICANT_DIR) && $(GO) vet ./...
	cd $(WPASUPPLICANT_DIR) && CGO_ENABLED=1 $(GO) test -race -count=1 ./...
	cd $(WPASUPPLICANT_DIR) && $(GOLANGCI_LINT) run --timeout=$(GOLANGCI_TIMEOUT) ./...
	cd $(WPASUPPLICANT_DIR) && $(GO) mod tidy -diff
	cd $(WPASUPPLICANT_DIR) && $(GO) mod verify

# examples/ble-wifi-light is a module of its own: it
# composes ble/bluez and wifi/wpasupplicant, which neither the main module
# nor either library module imports. Built for the Linux targets a Pi runs.
BLEWIFI_DIR ?= examples/ble-wifi-light

.PHONY: ble-wifi-light-check
ble-wifi-light-check: ## the examples/ble-wifi-light module: build (linux amd64, arm64, arm), vet, test, golangci-lint, go mod tidy -diff
	cd $(BLEWIFI_DIR) && GOOS=linux GOARCH=amd64 $(GO) build -o /dev/null .
	cd $(BLEWIFI_DIR) && GOOS=linux GOARCH=arm64 $(GO) build -o /dev/null .
	cd $(BLEWIFI_DIR) && GOOS=linux GOARCH=arm GOARM=7 $(GO) build -o /dev/null .
	cd $(BLEWIFI_DIR) && $(GO) vet ./...
	cd $(BLEWIFI_DIR) && $(GO) test -count=1 ./...
	@# Linted for the platform it runs on: off Linux,
	@# wpasupplicant.New is the stub that always fails, and staticcheck
	@# reads its error check as always true (SA4023).
	cd $(BLEWIFI_DIR) && GOOS=linux $(GOLANGCI_LINT) run --timeout=$(GOLANGCI_TIMEOUT) ./...
	cd $(BLEWIFI_DIR) && $(GO) mod tidy -diff
	cd $(BLEWIFI_DIR) && $(GO) mod verify

# The release shape of the nested modules: each one built with its replace
# of go-fabric dropped, against the versions its go.mod requires — what a
# consumer's build resolves. Needs the tags (git fetch --tags) and the
# module proxy. A release pull request runs it (chiptool.yml, job
# nested-release), and so does the push of a nested tag (release.yml).
# NESTED_MODULES narrows. NESTED_RELEASED names the tags a nested release
# pull request makes at its merge (NESTED_RELEASED="ble/bluez/v0.23.0
# wifi/wpasupplicant/v0.23.0"): a sibling's require of such a version
# builds against the sibling's checked copy (chiptool.yml derives them on
# the pull request).
NESTED_MODULES ?= ble/bluez ble/esphome wifi/wpasupplicant examples/ble-wifi-light
NESTED_RELEASED ?=

.PHONY: nested-release-check
nested-release-check: ## build each nested module against the go-fabric version it requires, its replace dropped (needs the tags and the module proxy)
	script/nested-release-check.sh $(addprefix --released ,$(NESTED_RELEASED)) $(NESTED_MODULES)

.PHONY: workflow-lint
workflow-lint: ## actionlint and zizmor over .github/workflows (pinned: ACTIONLINT_VERSION, ZIZMOR_VERSION)
	@# shellcheck runs inside actionlint over every run script.
	@# Without it on PATH actionlint skips the check silently, so the target
	@# refuses to run; ubuntu-latest has it, `make setup` does not install
	@# it. pyflakes is off: no step's shell is python.
	@command -v shellcheck >/dev/null || { echo "workflow-lint: shellcheck is not on PATH; actionlint would skip the run scripts"; exit 1; }
	$(ACTIONLINT) -pyflakes=
	$(ZIZMOR) --offline .github/workflows

# What ci.yml runs, as make targets: `make ci` the guards that need no
# network beyond the module proxy, `make ci-net` the six that read a clone
# at a pinned commit (matter.js for cite-check, header-check,
# testparity-snapshot-check and pinned-examples-check, matterjs-server for the
# first three, connectedhomeip for cite-check, header-check, chipdm-check and
# chipcases-check; MATTERJS_DIR,
# MATTERJS_SERVER_DIR and CHIP_ROOT name them, `make chiptool-setup`
# makes the last). Not in either, each for a reason script/requiredchecks
# records (TestMakeCIRunsWhatCIRuns): test-32bit needs a Linux host,
# workflow-lint needs zizmor, which is no Go tool.
.PHONY: ci
ci: build build-32bit vet archcheck principles-check apidiff-check race lint cover-check bench-smoke reachability-check surface-check testparity-check bluez-check esphome-check wpasupplicant-check ble-wifi-light-check ## everything the pipeline runs offline (ci-net: the guards that read a pinned clone)

.PHONY: ci-net
ci-net: cite-check header-check testparity-snapshot-check pinned-examples-check chipdm-check chipcases-check ## the pipeline's guards that read a clone at a pinned commit (matter.js and matterjs-server, connectedhomeip's data model and Python cases)
