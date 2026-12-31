# Contributing to go-fabric

`go-fabric` is a library: a pure-Go implementation of the device side of the
Matter protocol that a host application embeds. Everything below follows from
that — the module has no binary, no configuration file and no operator
surface, and its public API is the whole of its contract.

## Licence and contributor agreement

go-fabric is licensed under the Apache License 2.0 ([`LICENSE`](./LICENSE),
[`NOTICE`](./NOTICE); [ADR 0023](./docs/adr/0023-apache-2-and-the-cla.md)).
Every contribution needs the individual contributor licence agreement in
[`CLA.md`](./CLA.md): write `I have read and agree to CLA.md` in the
description of your first pull request — the template has the line — and
every later one from the same account is covered. Pull requests without
it are not merged. The agreement lets the project be licensed as a whole,
including under other terms later; it takes nothing from your own rights
to your work.

## Before you open a PR

- Read [`AGENTS.md`](./AGENTS.md). matter.js HEAD is the gold standard for
  every Matter-side decision, and the workflow for citing it is written down
  there.
- Open an issue for any non-trivial change so the shape is agreed before the
  code lands.
- Sign off every commit (`git commit -s`) — DCO applies, so the authorship
  chain stays verifiable.

## Local setup

```sh
git clone https://github.com/thingfabric/go-fabric
cd go-fabric
go build ./...
go test ./...
```

Prerequisites:

- Go 1.27+ (`go.mod` pins the language version; CI installs the same
  toolchain it declares).
- `gofumpt` and `golangci-lint` **v2** — a v1 binary rejects this repo's
  v2-format `.golangci.yaml`. Install the versions CI pins, which are the
  `GOFUMPT_VERSION` and `GOLANGCI_LINT_VERSION` values in
  [`.github/workflows/ci.yml`](./.github/workflows/ci.yml):

  ```sh
  go install mvdan.cc/gofumpt@<GOFUMPT_VERSION>
  go install github.com/golangci/golangci-lint/v2/cmd/golangci-lint@<GOLANGCI_LINT_VERSION>
  ```

  Both are pinned deliberately. A new lint release adds checks that are style
  decisions, and floating on `@latest` makes the gate report on the calendar
  rather than on the diff. Bumping one is its own change, with whatever the
  new release finds fixed or justified in the same commit.

`make help` lists the targets; `make ci` runs what the pipeline runs
offline, `make ci-net` the six guards that read a clone at a pinned commit
(`cite-check`, `header-check`, `testparity-snapshot-check`,
`pinned-examples-check`, `chipdm-check`, `chipcases-check`). `TestMakeCIRunsWhatCIRuns`
(`script/requiredchecks`) holds both to `ci.yml`; `test-32bit` (a Linux host)
and `workflow-lint` (zizmor) stay outside them.

## The chip-tool suite

`internal/chiptool` drives the CSA reference commissioner and the CSA
certification harness against `examples/reference-bridge` over real PASE and
CASE. It needs Linux, Docker and a running avahi-daemon, and runs locally
with no exports:

```sh
make chiptool-test       # commission the daemon, run the chip-tool suite
make chiptool-families   # the CSA certification families (hours in full;
                         # GOFABRIC_CHIP_FAMILIES=IDM,ACL narrows)
make chiptool-setup      # optional: CHIP source at ../connectedhomeip to read
```

Both run inside matter.js's CHIP image, pinned by digest in the Makefile
(`CHIP_TEST_IMAGE`); the first run pulls it. A host chip-tool
(`$GOFABRIC_CHIPTOOL_BIN`, `./bin/chip-tool`, PATH) is the fallback for
`chiptool-test`. Every run logs the image digest and CHIP commit it used.
A change that moves a family's result updates
`internal/chiptool/testdata/chip-cases.golden.json` and
`docs/certifiability.md` in the same commit. `internal/chiptool/doc.go`
explains the rest.

## What a passing PR looks like

- `go build ./...` and `go vet ./...` clean.
- `go test -race ./...` green. The race detector is not optional here: the
  session, subscription and MRP paths are concurrent by construction, and a
  race in them surfaces as an intermittent pairing failure in a controller
  nobody can attach a debugger to. `-race` needs cgo, so run it with
  `CGO_ENABLED=1`; everything else builds with cgo off.
- `gofumpt -l .` prints nothing and `golangci-lint run ./...` reports zero
  findings.
- `go mod tidy -diff` prints nothing.
- User-visible changes have an entry in [`CHANGELOG.md`](./CHANGELOG.md)
  under `[Unreleased]`.
- Every new `.go` file opens with the Apache-2.0 header — `TestLicenseHeaderOnEveryGoFile`
  fails naming the file otherwise:

  ```go
  // SPDX-License-Identifier: Apache-2.0
  // Copyright (C) 2026 The go-fabric Authors.
  ```

  A file with portions of matter.js, connectedhomeip or matterjs-server, and a
  test that names one of them, has them on the second line; `make headers` sets
  it from what the file says
  (`script/headercheck`). A contributor who wants to be named adds themselves
  to [`AUTHORS`](./AUTHORS) in the pull request.

## Matter-side changes

Cluster IDs, revisions, attribute IDs, constraints, defaults and wire shape
come verbatim from matter.js HEAD — hand-coding any of them from the
specification is what drift is made of, and drift shows up as a silent
Apple/Google pair-abort rather than a failing test. Cite the matter.js path
and function in the Go code, and extend the parity tests
(`parity_matterjs_test.go`, the embedded schema under `parity/`) in the same
change.

## Dependencies

Five direct requires, listed in `go.mod` and recorded with their licences in
[`THIRD-PARTY-NOTICES.md`](./THIRD-PARTY-NOTICES.md). Adding a sixth is a
decision, not a convenience:

- **No cgo.** The module builds with `CGO_ENABLED=0`; only the race-enabled
  test run turns it on.
- **MIT / Apache-2.0 / BSD only.** GPL, LGPL, MPL and AGPL pull in copyleft
  obligations the Apache-2.0 licence of this module cannot carry — stop and discuss.
- A new dependency updates `THIRD-PARTY-NOTICES.md` and, when its licence
  requires the text to travel, adds it under `licenses/`.

## Versioning

The module has an independent SemVer lane; `v0.1.0` is its first tag. A
merge to `main` is still immediately consumable by anyone who runs
`go get thingfabric.dev/go-fabric@main`, so treat `main` accordingly. A
release is a commit that turns `## [Unreleased]` into a dated
`## [x.y.z]` section, followed by the `vx.y.z` tag on that commit; the
release workflow refuses a tag without its CHANGELOG section, and a tag
whose commit is not on `main` or has no run of the `ci` workflow in which
every required check `ci.yml` defines passed (`script/release-provenance.sh`;
the required checks are `script/requiredchecks/required.txt`); a tag
pushed while that run is still going waits for it, up to an hour. The module
proxy can serve a version as soon as its tag is pushed, before the workflow
has judged it, so make the tag locally and check it before the push:

```sh
git fetch origin main
git tag -a vx.y.z <commit>
GITHUB_REPOSITORY=thingfabric/go-fabric script/release-provenance.sh vx.y.z
script/release-notes.sh vx.y.z "$(mktemp)"
git push origin vx.y.z
```

A release pull request that changes documentation only (or is in release
shape) takes the `long`
family group (TC-DGGEN-2.1, 3 h 10 min of literal waits) from a nightly or
dispatched `chip-tool` run on its base commit, or on an older commit on
`main` (at most 7 days and 50 commits back) from which nothing the group
exercises changed — `internal/chiptool/long-exercised-paths.txt`, which a
change to the group, the harness, the CHIP image pin or the workflow
always counts as touched, and a failed `long` on a newer commit always
stops; while the run it needs is still in progress the
release gate shows the wait as pending and re-evaluates itself when that
run ends. When you move or add a package the reference daemon links,
`TestLongExercisedPaths` asks you to classify it there. A nested
module's tag (`ble/bluez/vX.Y.Z`) gets no GitHub release; the workflow
checks that the module builds against the versions it requires
(`script/nested-release-check.sh`).

Before a release pull request a maintainer who has the specification's text runs
`make spectext-sense` and reads what it lists
([provenance.md](docs/reference/provenance.md), "The specification's text").
