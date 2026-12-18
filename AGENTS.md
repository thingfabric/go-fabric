# AGENTS.md

Rules for any coding agent (Claude Code, Codex, Copilot, Cursor, …) in this
repository. `CLAUDE.md` imports this file and adds the owner's process rules
for Claude sessions.

**Before surveying the tree, read
[`docs/reference/software-map.md`](./docs/reference/software-map.md)** —
every package by layer, and the "where is X" topic index.

`go-fabric` is the **device side** of Matter as an embeddable Go library:
TLV codec, Interaction Model, PASE/CASE, MRP over IPv6 UDP, DNS-SD, the
cluster servers a bridge needs, and the endpoint assembler. A host keeps its
own device model and reaches the wire through `contract/`. The module
implements the Matter specification (currently 1.6.1) in Go and follows
matter.js as its reference implementation — not a translation of its
TypeScript, but its behaviour, mirrored. That is the most important thing to
know before changing anything here.

## Commands

`make help` lists everything. The ones that matter:

```sh
make build          # go build ./...
make test           # go test -count=1 ./...
make race           # go test -race (needs CGO_ENABLED=1) — a release gate
make lint           # gofumpt check + golangci-lint + go mod tidy -diff + go mod verify
make fmt            # gofumpt -w .
make ci             # what ci.yml runs offline: build build-32bit vet archcheck apidiff-check race lint cover-check
                    # bench-smoke reachability-check surface-check testparity-check + the four nested-module checks
make ci-net         # cite-check + testparity-snapshot-check + chipdm-check + chipcases-check: the guards that read a clone at a pinned commit
make setup          # install the pinned gofumpt / golangci-lint, plus govulncheck
go test ./im/... -run TestSubscribeChunking -v   # one test
go test -race -count=1 ./secure/...              # one package
```

`make race` is not optional: the session, subscription and MRP paths are
concurrent by construction, and a race there surfaces as an intermittent
pairing failure in a controller nobody can attach a debugger to.

**The pipeline's guards run before the pull request, not after:** `make ci`
and `make ci-net` (held to `ci.yml` by `TestMakeCIRunsWhatCIRuns`); a
composition change of the reference daemon — `make surface` shows it — gets
its fixture run (`chiptool.yml` with `update_fixtures`) before the pull
request opens.

Guards that fail for reasons not obvious from the error: `make cover-check`
(per-package statement floors, `script/coverfloor/floors.go`),
`make reachability` / `reachability-check` (regenerates
`script/reachability/inventory.json` / fails when the committed snapshot
moved off its ratchet), `make bench-smoke` (every benchmark builds, finds its
fixture, completes), `make fuzz` (every fuzz target, `FUZZTIME=100000x`).
`cover-check` and `reachability-check` are ratchets: when a change moves the
number legitimately, regenerate, read the diff, and commit the new snapshot —
adjusting the ratchet constant in the *same* commit.

The chip-tool guard needs Linux. CI runs it in
`.github/workflows/chiptool.yml` (gate `chip-families-gate`; the suite,
Go-TH in three `gocert` groups, a control leg separating our defects from
environment failures, BLE-Wi-Fi, BLE, the certification families, and the
nested modules' release shape on a release pull request). Locally, without
exports: `make chiptool-test` (build `examples/reference-bridge`,
commission it for real, run the suite), `make chiptool-families` (the CSA
certification families, hours; `GOFABRIC_CHIP_FAMILIES=IDM,ACL` narrows),
`make chiptool-setup` (optional: `../connectedhomeip` at the harness image's
CHIP commit, sparse). Both run in matter.js's CHIP image (`CHIP_TEST_IMAGE`
in the Makefile, pinned by digest; needs Docker and a running avahi-daemon);
a host chip-tool — `make chiptool-extract` on arm64, the snap on amd64 — is
the fallback for `chiptool-test`. Details: `internal/chiptool/doc.go`.

## Architecture

**Rich model, dumb bridge.** This module owns the Matter wire format and
nothing about devices. Which data point becomes which attribute, which
product maps to which device type, lives host-side behind `contract/`. So
`contract/` imports **stdlib plus `datatype`** (the typed Matter
identifiers) only: a port contract that names a host type drags that host's
release cadence and dependency graph into this module, and the bridge is the
one seam where that coupling is expensive.

**`bridge/` is the composition root.** It depends on every other package
(`endpoint`, `transport/udp`, `mdns`, `im`) and on no host type; the host
supplies its topology through a `Snapshotter` callback. Lifecycle:
`New → Start → (Reassemble) → Stop`. Every collaborator beyond the three
constructor arguments arrives through `Attach…`/`Set…` afterwards, because
the host's wiring has real chicken-and-egg cycles (the session manager needs
the listener, the bridge needs the manager). Six ports are required — the
ACL lister (or an explicit `endpoint.UnenforcedACL`), the session lookup
(with its subject resolver), the session registry, the ack tracker, the
subscription manager, the CASE handler provider — plus group messaging when
a Groups server is assembled. `Start` refuses a missing one with its own
error (each wraps `ErrPortMissing`) before it binds a socket; from `Start`
on, `Attach…` of a required port returns `ErrRequiredPortFixed`. The others
are optional. `bridge/bridge.go`'s package doc lists every port in call
order; read it before wiring anything.

**`client/` is the client machinery, `controller/` the role.**
`client/{discovery,exchange,handshake,interaction,peer}` serve both roles
(`binding` and `node` use them as much as the commissioner), so they sit
below the roles (ADR 0026 principle 12).

The request path:

```
transport/udp → transport/message (framing) → transport/mrp (reliability)
  → secure/channel (session keys, privacy)
  → bridge/receive.go → bridge/im_gate.go (the §8.5.7-style gates)
  → im/ (Read | Write | Invoke | Subscribe | Timed)
  → endpoint/dispatcher.go (path → endpoint → cluster, ACL + privilege checks)
  → cluster/… (a contract.ClusterServer)
```

The data model: `parity/schema.json` is the embedded matter.js HEAD
extract, the single copy (`package parity` embeds it, the generator reads
it). `schema/clusters.go` and `schema/devicetypes.go` are **generated** from
it — never hand-edit; use `schema.DeviceTypeRevision(id)` at runtime rather
than a hand-written switch, so the next regeneration propagates without a
second edit. `cluster/` holds the hand-written servers, grouped by device
surface (`onoff/`, `cover/`, `measurement/`, …); `cluster/core/` is the
system set the root or every bridged endpoint mandates; `cluster/wire/`
holds wire types and command payloads.

Everything outside `internal/` is public API, including `bridge/bridgetest`
and `endpoint/endpointtest` — read `README.md` §API stability before you
rename anything. `internal/` holds the one-way seams (`bridgeseam`,
`sessionseam` and siblings), the shared internals behind them (such as
`serialqueue`, `netwatch`) and test support (`paritytest`, `chipdm`, the
chip-tool suite `chiptool`); `README.md` §API stability names every one, and
`script/docscheck` holds that list to the tree.

**Scope boundaries that are decisions, not backlog — do not "fix" them:**
no Thread radio. Device-side Bluetooth was one until
[ADR 0031](./docs/adr/0031-ble-and-wifi-provisioning-on-the-device-side.md)
(accepted 2026-11-11, milestone 7): a node without a fabric is commissioned
over BLE through a `contract.BLEPeripheral`, a node with one is never on the
radio (the commissioner speaks BLE since
[ADR 0024](./docs/adr/0024-ble-commissioning-in-the-controller.md), concept
v3). The controller/commissioner role was one until
[ADR 0020](./docs/adr/0020-commissioner-and-controller-role.md) (accepted
2026-10-13, concept v2): it enters as `controller/` in stages, and until a
stage lands nothing outside that package changes for it.
`docs/matterjs-comparison.md` records each with its reasoning. CSA
certification is not pursued and nothing built on it may be described as
certified, but certifiability is a goal, tracked in `docs/certifiability.md`
([ADR 0011](./docs/adr/0011-certifiability-is-a-goal.md)).

## matter.js is the gold standard

**Hard rule for every package:** the gold standard is
[matter.js](https://github.com/matter-js/matter.js) HEAD — Apache-2.0 (this
module's licence too since ADR 0023), the most production-tested open stack,
though **not** certified: its README says so, and devices built on it show
up in the ecosystems as uncertified test devices. The exceptions Apple Home /
Google Home / Alexa apply are encoded in its behavior and protocol layers
through real interop testing; we do not re-derive them, we mirror them.

| Repo | Local path | Role |
| --- | --- | --- |
| matter.js | `../matter.js/` | schema (`packages/model`), wire codec (`packages/types`), behaviors (`packages/node/src/behaviors`), device types (`packages/node/src/devices`), protocol (`packages/protocol`). The single Matter-side gold standard. |
| connectedhomeip ("chip") | `../connectedhomeip/` | The CSA reference implementation at the harness image's CHIP commit (`make chiptool-setup`, sparse). Not a second gold standard; the **authority on tool and controller behaviour matter.js does not model**: chip-tool's argument handling (`examples/chip-tool/`), the access-control and read-client semantics cited in `bridge/` and `im/` (`src/access/AccessControl.cpp`, `src/app/ReadClient.cpp`), every error string chip-tool prints. |

**When chip-tool behaves unexpectedly, read its source, not its output.**
The binary (`connectedhomeip/chip-cert-bins`) is built from the checkout
above; its argument parsing, address handling and storage initialisation
each rejected a plausible-looking invocation in the control leg's bring-up,
and each rejection is a grep-able line in `examples/chip-tool/`
(`Unknown cluster or command set`, `Unsupported address`,
`ExamplePersistentStorage.cpp`). Reading the tree beats inferring the
contract from a CI log, and beats assuming a convention.

[`home-assistant-matter-bridge`](https://github.com/Nabu-Casa/home-assistant-matter-bridge)
(Apache-2.0, `../home-assistant-matter-bridge/`) is one consumer of
matter.js: an occasional helper for how a real bridge wires its Aggregator
and bridged devices, **not** a gold standard — its Home-Assistant shims do
not translate here. When in doubt, take the pattern from matter.js.

**Why matter.js.** It is production-hardened against the ecosystems (Apple
Home, Google Home, Alexa, …), and that hardening is what we adopt. It is our
executable specification: where its behaviour departs from the spec text, we
follow it and record the departure; the spec still defines what is
mandatory. The order of authority:

1. **matter.js HEAD** decides wherever it models something. Schema values
   verbatim (`parity/schema.json`); implemented behaviour mirrored — the same
   defaults, constraints, status codes, wire shape, order of attributes /
   commands / events. Where spec text and matter.js diverge, matter.js wins;
   a deliberate exception is a `by_design.md` entry.
2. **connectedhomeip** decides where matter.js leaves a behaviour open, and
   on tool and controller behaviour matter.js does not model.
3. **The specification** is the frame both are read against; it is never
   committed (CSA licence).

**The one exception: spec over matter.js**
([ADR 0037](./docs/adr/0037-spec-over-matterjs-when-a-certification-case-tests-it.md),
owner 2026-12-09). Where matter.js violates a mandatory requirement of the
specification (Mandatory conformance, required status code, mandatory
attribute) and a CSA certification case checks exactly that requirement,
the module follows the specification. The case is the one in
connectedhomeip at the harness commit (YAML, Python or data-model check).
Conditions, so it does not become a back door: (1) evidence, not a reading —
the specification section and the certification case with `file:line`;
(2) interop reservation — if matter.js's behaviour is a shown ecosystem
adaptation (Apple, Google, Alexa), the exception does not apply and the
question is a wizard for the owner; (3) Fable gives the verdict as a fact
note with the lines of all three sources; (4) each instance is a
`by_design.md` entry in the class *Spec over matter.js* with a row in its
register (matter.js marker, certification case, specification section),
re-read at every pin lift and closed when matter.js catches up; (5) on a
security path it stays a critical decision for the owner's wizard.

**Scope:** everything the spec makes mandatory (certifiability, ADR 0011)
plus what matter.js implements; beyond matter.js when justified and recorded
in the *Ahead of matter.js* register (step 5). **Tests** come from three
sources: matter.js's tests ported by meaning, not line by line
(`script/testparity/`); the chip-tool suite and the CSA certification cases
(`internal/chiptool/`); this module's own. TypeScript idioms (decorators,
`Behavior.with(...)` mixins, `Promise<T>`) become Go idioms
(struct-with-methods, `context.Context`, goroutines); where Go forces a
different surface, the code names the matter.js function it mirrors and the
contract it enforces in a comment.

### Workflow

1. **Before writing any fix or feature, read the matter.js source.** Schema
   constant, cluster revision, attribute id →
   `../matter.js/packages/model/src/standard/elements/<name>.element.ts`
   (`<name>-cluster.element.ts` / `<name>-device.element.ts` where a cluster
   and a device type share a name); cluster behavior (defaults, mandatory
   attributes, conformance) → `packages/node/src/behaviors/<name>/`; device
   type (DeviceTypeList revision, mandatory clusters) →
   `packages/node/src/devices/<name>.ts`; bridge composition →
   `packages/node/src/endpoints/aggregator.ts` and
   `packages/node/src/endpoints/bridged-node.ts` (ha-bridge's
   `packages/backend/src/matter/` is a supplementary read, not the gold
   standard); wire codec, IM messages, sigma → `packages/types/src/tlv/` and
   `packages/protocol/src/`.
2. **Cite the matter.js path + function in the Go code**
   (`// Mirrors matter.js packages/node/src/behaviors/.../FooBehavior.ts:bar`)
   so the provenance survives drift; PR descriptions quote it too.
3. **Every change updates the parity tests** — the
   `*parity_matterjs_test.go` files across `cluster/`, `tlv/`, `im/`,
   `mdns/`, `schema/`. `parity/schema.json` is the matter.js HEAD pin; the
   wire-byte fixtures under `tlv/testdata/` and `im/testdata/` lock the
   codec's wire shape (regenerate with the scripts in
   `notes/parity/matter/`). New cluster-server tests add a parity case; PRs
   without parity coverage are rejected.
4. **Deliberate divergences go into `notes/parity/by_design.md`**, and one on
   a non-trivial scale gets an ADR under `docs/adr/`. Valid: a
   TypeScript-only optimisation that would fight Go's GC, a Decorator pattern
   with no Go equivalent. Invalid: hand-coding cluster revisions, attribute
   IDs, constraint defaults, Apple-Home-required tag patterns — those come
   verbatim from matter.js. A gap that is *not* deliberate goes into
   `notes/parity/matter_behaviour_findings.md`; closing it removes it there.
5. **Ahead of matter.js is allowed — documented, then reconciled.**
   matter.js is the reference for what it models, never a veto on what it
   does not. Schema values still come from it verbatim and behaviour it
   implements is mirrored; where it leaves a behaviour unimplemented (a
   feature its server declines, a cluster without server logic) this module
   may implement it, with connectedhomeip as the behavioural authority and
   its tests as the parity cases. Each such implementation is a row in the
   *Ahead of matter.js* register at the head of `notes/parity/by_design.md`:
   the **matter.js marker** (the line at the pin that shows the gap, e.g.
   `ThermostatServer.ts:82`, "MatterScheduleConfiguration: This feature is
   not implemented yet"), the source the behaviour follows, and the entry
   describing it. Every pin lift re-reads each marker at the new pin. A marker
   that no longer holds is the verdict **caught up** in
   `notes/parity/pin-lifts.md`, and the implementations are reconciled: read
   matter.js's, compare, adopt its behaviour where they differ (or record the
   difference as an ordinary divergence with its reason), move the parity
   tests onto matter.js, close the register row.
6. **Parity is held by standing guards**, catalogued in
   [`docs/matter-parity-contract.md`](./docs/matter-parity-contract.md) —
   schema parity tests, the behavioural negative-write table, wire-codec
   fixtures, the `by_design.md` catalogue — not by periodically regenerated
   audit reports. Every change reads matter.js / chip first, mirrors
   behaviour (not just schema), cites the source, and extends the relevant
   guard.

### Where the host's obligation begins

`contract/` is the boundary. This side mirrors matter.js under the guards
above; the far side — the device projection — is the host's decision and
the host's own gold standard.
[OpenCCU-Loom](https://github.com/SukramJ/openccu-loom), the reference
consumer, mirrors `aiohomematic` there; the two reference layers do not
overlap, and CCU wire knowledge never enters this module.

The consumers are four repositories checked out beside this one:
`../openccu-loom`, `../go-ha2fabric`, `../go-fabric-ui`,
`../go-fabric-server`. Any check of who uses an identifier (a deprecation,
an API break, a removal, a migration note) greps all four, names the commit
each was read at, and lists the four in its report, so a missing one is
visible. That grep measures the **impact** of a change — who migrates, what
the CHANGELOG and migration guide say — never whether it is allowed. The four
are measuring points, not the audience: the public API is designed for the
unknown embedder of a general Matter implementation, as matter.js's is. A hit
is no veto on a better shape — matter.js, the specification and the
architecture standard decide the shape; a hit decides only how the migration
is announced.

**Before `v1.0.0` there is no deprecation window** (owner, 2026-12-04: "Ich
riskiere lieber einen breaking change, als Alt-Lasten/Alt-Namen mit mir
herumzuschleppen"). A replaced identifier is removed in the release that
replaces it, without a deprecated alias or `Deprecated:` paragraph or
forwarding name; the CHANGELOG announces the break with its migration, and
the four consumers are migrated in the same wave. From `v1.0.0` the window in
`README.md` §The deprecation window applies again.

### Work that starts in a host

Matter rules live here: a rule decided while working in a host (how this
module treats matter.js, what a server must do, how a divergence is
recorded) is written into this file or `notes/parity/`, not only into the
host's notes, and the host's documents point here. Implementation this
module needs is handed over in a go-fabric issue complete enough to continue
without the host session's context: why (the host's need in the module's
terms), the verified sources with `file:line` at the pins (matter.js at
`parity/schema.json` → `matter.sourceCommit`, connectedhomeip at the harness
commit), the scope and the port or facade shape, the parity tests to port,
the `by_design.md` row, acceptance criteria, what stays host-side, the open
questions. The host's own follow-up is a separate issue in the host
repository referencing this one. A host does not implement in this module
from its own session.

## Regenerate the Matter schema from matter.js HEAD

The extractor (`script/extract-from-matter-js.ts`), its snapshot
(`parity/schema.json`) and the generators (`script/generate_matter_schema.go`
for `schema/`; `script/clustergen` for `cluster/spec/`,
[ADR 0013](./docs/adr/0013-generated-cluster-definitions.md);
`script/devicegen` for `device/`,
[ADR 0018](./docs/adr/0018-device-layer-and-node-facade.md)) live here.
`make generate-matter-schema` does both halves — extract at the checkout's
HEAD (`MATTERJS_DIR=…` overrides `../matter.js`; the Makefile has the
mechanics), then regenerate `schema/`, the `SchemaSnapshotSHA256`
provenance constant, the cluster definitions (which:
`script/clustergen/clusters.go`) and the device types (which:
`script/devicegen/devicetypes.go`, every other snapshot device type in its
`excluded` list).

Refreshing the snapshot is a **review decision** — it changes what upstream
says; propagating it into Go is mechanical. Run the two consciously, not as
one habit. Then `go test ./schema/... ./node/...`:
`TestMatterSchemaSnapshotHashMatchesEmbedded` fails when the generation half
was skipped; `TestServedClusterRevisionAndFeatureMap` flags every
constructed server whose ClusterRevision or FeatureMap no longer matches —
update the hand-stated revision constant. `go test ./script/clustergen/...`
fails on a stale cluster definition and compiles every cluster of the new
snapshot; `go test ./script/devicegen/...` fails on a stale device file or a
new device type in neither list.

The new snapshot must pass `make chipdm-check`
([ADR 0015](./docs/adr/0015-chip-data-model-read-at-run-time.md)): it
compares the snapshot with connectedhomeip's `data_model/<version>` XML (the
model the CSA's Python cases judge a device by), read at test time from the
`make chiptool-setup` checkout (CI fetches its own), and fails on a
difference `internal/chipdm/acknowledged.go` does not classify and on an
entry that no longer applies. A new Matter revision also moves
`CHIP_DATA_MODEL_VERSION` in the Makefile; `make chipdm-report` rewrites
[`docs/chip-datamodel-crosscheck.md`](./docs/chip-datamodel-crosscheck.md).
Never commit the XML or anything extracted from it — its CSA notice forbids
publishing and derivative works. Classify what moved; never acknowledge a
difference to make the test pass. A host that pins its own copy of these
bytes (the reference daemon does, to keep a schema change from arriving
unnoticed in a dependency bump) updates that pin after the snapshot lands
here, not before.

## Documentation

`docs/` is the developer and architect documentation, published as
<https://docs.thingfabric.dev/> (`mkdocs.yml`; `.github/workflows/pages.yml`
runs `mkdocs build --strict` on every pull request touching it;
`thingfabric/docs` builds `main` hourly when it moved and deploys it). Write
for someone who embeds or evaluates the module — what it does, how to wire
it, what it guarantees — every behavioural claim checkable against the code.
A link to a file outside `docs/` may be relative: `script/mkdocs/repo_links.py`
(`mkdocs.yml` → `hooks`) rewrites it to its GitHub URL when the target
exists, and the strict build fails when it does not. Planning concepts move
to `docs/history/` once executed (not published); owner test plans, briefs,
audits and parity registers live under `notes/`. A change that alters
behaviour a page describes updates the page in the same pull request.

## Conventions worth knowing before the linter tells you

- Every new `.go` file opens with the Apache-2.0 header, or
  `TestLicenseHeaderOnEveryGoFile` fails naming it:
  `// SPDX-License-Identifier: Apache-2.0` and
  `// Copyright (C) 2026 SukramJ.`
- **No cgo.** The module builds with `CGO_ENABLED=0`; only the race run
  turns it on.
- Five direct dependencies and one tool (`golang.org/x/exp/cmd/apidiff`, the
  API-break guard, concept v6 decision 0.2). Every further dependency is a
  decision, not a convenience: MIT / Apache-2.0 / BSD only, recorded in
  `THIRD-PARTY-NOTICES.md` (plus `licenses/` when the licence text must
  travel); `go mod tidy -diff` in `make lint` keeps the list honest.
- User-visible changes get a `CHANGELOG.md` entry under `[Unreleased]`; a
  break that appears only in a commit message has not been announced
  (`README.md` §"How a consumer learns about a break"). A direct-dependency
  bump (dependabot's included) is user-visible — it raises the version in
  every consumer's build list — and gets a `### Changed` line.
