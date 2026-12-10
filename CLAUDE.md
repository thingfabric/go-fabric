# CLAUDE.md

This file provides guidance to Claude Code (claude.ai/code) when working with code in this repository.

`go-fabric` is the **device side** of Matter as an embeddable Go library: TLV
codec, Interaction Model, PASE/CASE, MRP over IPv6 UDP, DNS-SD, the cluster
servers a bridge needs, and the endpoint assembler. A host application keeps
its own device model and reaches the wire through `contract/`. It implements
the Matter specification (currently 1.6.1) in Go and follows matter.js as its
reference implementation — not a translation of matter.js's TypeScript, but
its behaviour, mirrored — and that is the single most important thing to know
before changing anything here.

## Commands

`make help` lists everything. The ones that matter:

```sh
make build          # go build ./...
make test           # go test -count=1 ./...
make race           # go test -race (needs CGO_ENABLED=1) — not optional, see below
make lint           # gofumpt check + golangci-lint + go mod tidy -diff + go mod verify
make fmt            # gofumpt -w .
make ci             # what ci.yml runs offline: build build-32bit vet archcheck apidiff-check race lint cover-check
                    # bench-smoke reachability-check surface-check testparity-check + the four nested-module checks
make ci-net         # cite-check + testparity-snapshot-check + chipdm-check + chipcases-check: the guards that read a clone at a pinned commit
make setup          # install the pinned gofumpt / golangci-lint, plus govulncheck
```

A single test or package:

```sh
go test ./im/... -run TestSubscribeChunking -v
go test -race -count=1 ./secure/...
```

`make race` is a release gate, not a nicety: the session, subscription and MRP
paths are concurrent by construction, and a race there surfaces as an
intermittent pairing failure in a controller nobody can attach a debugger to.

Guards that fail the build for reasons that are not obvious from the error:

```sh
make cover-check      # per-package statement floors in script/coverfloor/floors.go
make reachability     # regenerates script/reachability/inventory.json …
make reachability-check   # … and fails if the committed snapshot moved off its ratchet
make bench-smoke      # every benchmark still builds, finds its fixture and completes
make fuzz             # every fuzz target, iteration-budgeted (FUZZTIME=100000x)
```

`cover-check` and `reachability-check` are ratchets: when a change moves the
number legitimately, regenerate, read the diff, and commit the new snapshot —
adjusting the ratchet constant in the *same* commit.

The chip-tool guard needs Linux. CI runs it (`.github/workflows/chiptool.yml`:
besides `code touched` and the gate `chip-families-gate`, seven jobs — the
suite, the Go-TH cases in three groups (`gocert`), a control leg that
separates our defects from environment failures, the BLE-Wi-Fi leg, the BLE
cases, the certification families, and on a release pull request the nested
modules' release shape); it also runs locally without exports:

```sh
make chiptool-test       # build examples/reference-bridge, commission it for real, run the chip-tool suite
make chiptool-families   # the CSA certification families (hours; GOFABRIC_CHIP_FAMILIES=IDM,ACL narrows)
make chiptool-setup      # optional: ../connectedhomeip at the harness image's CHIP commit (sparse)
```

Both run in matter.js's CHIP image (`CHIP_TEST_IMAGE` in the Makefile, pinned
by digest; needs Docker and a running avahi-daemon). A host chip-tool —
`make chiptool-extract` on arm64, the snap on amd64 — is the fallback for
`chiptool-test`. `internal/chiptool/doc.go` has the details.

## Architecture

Two rules explain most of the layout.

**Rich model, dumb bridge.** This module owns the Matter wire format and
nothing about devices. Which data point becomes which cluster attribute, which
product maps to which device type — that lives host-side, behind `contract/`.
`contract/` therefore imports **stdlib plus `datatype`** (the typed Matter identifiers): a port contract that names a
host type drags that host's release cadence and dependency graph into this
module, and the bridge is the one seam where that coupling is expensive.

**`bridge/` is the composition root.** It depends on every other package
(`endpoint`, `transport/udp`, `mdns`, `im`) and on no host type. The host
supplies its topology through a `Snapshotter` callback, so the bridge never
imports a device model. Lifecycle is `New → Start → (Reassemble) → Stop`;
every collaborator beyond the three constructor arguments arrives through an
`Attach…`/`Set…` call afterwards, because the host's wiring has real
chicken-and-egg cycles (the session manager needs the listener, the bridge
needs the manager). Six ports are required — the ACL lister (or an explicit
`endpoint.UnenforcedACL`), the session lookup (with its subject resolver), the session registry, the ack
tracker, the subscription manager and the CASE handler provider, plus group
messaging when a Groups server is assembled: `Start` refuses a missing one
with its own error (each wraps `ErrPortMissing`) before it binds a socket, and from `Start` on an
`Attach…` of a required port returns `ErrRequiredPortFixed`. The others are
optional. `bridge/bridge.go`'s package doc lists every port, in call order,
required or optional. Read it before wiring anything.

**`client/` is the client machinery, `controller/` the role.** The
discovery browser, exchanges, the PASE/CASE initiator, the client
interaction and the peer set (`client/discovery`, `client/exchange`,
`client/handshake`, `client/interaction`, `client/peer`) serve both
roles — `binding` and `node` use them as much as the commissioner does —
so they sit below the roles (ADR 0026 principle 12, brief BX4); the old
`controller/<name>` paths forwarded to them until v0.12.0, which removed
them.

The request path, top to bottom:

```
transport/udp → transport/message (framing) → transport/mrp (reliability)
  → secure/channel (session keys, privacy)
  → bridge/receive.go → bridge/im_gate.go (the §8.5.7-style gates)
  → im/ (Read | Write | Invoke | Subscribe | Timed)
  → endpoint/dispatcher.go (path → endpoint → cluster, ACL + privilege checks)
  → cluster/… (a contract.ClusterServer)
```

Where the data model comes from:

- `parity/schema.json` — the embedded matter.js HEAD extract. The single copy;
  `package parity` embeds it and the generator reads the same file.
- `schema/clusters.go`, `schema/devicetypes.go` — **generated** from it. Never
  hand-edit. Use `schema.DeviceTypeRevision(id)` at runtime rather than a
  hand-written switch, so the next regeneration propagates without a second
  edit.
- `cluster/` — servers, hand-written, grouped by the device surface they serve
  (`onoff/`, `cover/`, `measurement/`, …) rather than one package per cluster.
  `cluster/core/` is the system set the root or every bridged endpoint
  mandates. `cluster/wire/` holds wire types and command payloads.

Everything outside `internal/` is public API, including `bridge/bridgetest`
and `endpoint/endpointtest` — see `README.md` §API stability for the
deprecation policy (no window before `v1.0.0`) before you rename anything. `internal/` holds three
kinds of package: the one-way seams (`bridgeseam`, `sessionseam` and their
siblings), the shared internals behind them (such as `serialqueue` and
`netwatch`) and test support (`paritytest`, `chipdm`, the chip-tool suite
`chiptool`). `README.md` §API stability names every one, and
`script/docscheck` holds that list to the tree.

Scope boundaries that are decisions, not backlog — do not "fix" them:
no Thread radio. Bluetooth on the device side was a second until
[ADR 0031](./docs/adr/0031-ble-and-wifi-provisioning-on-the-device-side.md)
(accepted 2026-11-11, roadmap milestone 7): a node without a fabric is
commissioned over BLE through a `contract.BLEPeripheral`, and a node with
one is never on the radio (the commissioner speaks BLE since
[ADR 0024](./docs/adr/0024-ble-commissioning-in-the-controller.md), concept v3).
The controller/commissioner role was a third
until [ADR 0020](./docs/adr/0020-commissioner-and-controller-role.md)
(accepted 2026-10-13, concept v2): it enters as `controller/` in stages;
until a stage lands nothing outside that package changes for it.
`docs/matterjs-comparison.md` records each with its reasoning. CSA
certification is not pursued by this project and nothing built on it may be
described as certified, but certifiability is a goal, tracked in
`docs/certifiability.md` ([ADR 0011](./docs/adr/0011-certifiability-is-a-goal.md)).

## matter.js is the gold standard

> **Hard rule for every package in this module — `cluster/`, `bridge/`,
> `endpoint/`, `im/`, `tlv/`, `secure/`, `transport/`, `mdns/`,
> `commissioning/`, `store/` and the rest:** the gold standard is
> [`matter.js`](https://github.com/matter-js/matter.js) HEAD.
> Apache-2.0 — the licence of this module too since ADR 0023 — and the most production-tested
> open reference stack. It is **not** certified: its own README states
> that matter.js is not certified by the Connectivity Standards
> Alliance, and devices built on it show up in the ecosystems as
> uncertified test devices. The platform-specific exceptions Apple
> Home / Google Home / Alexa apply have already been encoded into
> matter.js's behavior + protocol layers through real interop
> testing; we do not re-derive them, we mirror them.

| Repo | Local path | Role |
| --- | --- | --- |
| matter.js | `../matter.js/` | Matter Core implementation: schema (`packages/model`), wire codec (`packages/types`), behavior layer (`packages/node/src/behaviors`), device types (`packages/node/src/devices`), protocol engine (`packages/protocol`). The single Matter-side gold standard. |
| connectedhomeip ("chip") | `../connectedhomeip/` | The CSA reference implementation, checked out at the CHIP commit of the harness image by `make chiptool-setup` (sparse: the YAML and Python cases and their runners, `examples/chip-tool/` and `src/`). Not a second gold standard — matter.js remains the one. It is the **authority on tool and controller behaviour that matter.js does not model**: chip-tool's own argument handling (`examples/chip-tool/`), the access-control and read-client semantics already cited across `bridge/` and `im/` (`src/access/AccessControl.cpp`, `src/app/ReadClient.cpp`), and the source of every error string a chip-tool run prints. |

**When chip-tool behaves unexpectedly, read its source, not its output.**
The suite under `internal/chiptool/` and the CI control leg both drive the
chip-tool binary from `connectedhomeip/chip-cert-bins`, whose sources are
the local checkout above. Its argument parsing, its address handling and
its storage initialisation each rejected a plausible-looking invocation
during the control leg's bring-up, and every one of those rejections is a
readable line in `examples/chip-tool/` — the messages
(`Unknown cluster or command set`, `Unsupported address`,
`ExamplePersistentStorage.cpp` init failures) are grep-able strings there.
Reading the tree beats inferring the contract from a CI log, and beats
assuming a convention.

[`home-assistant-matter-bridge`](https://github.com/Nabu-Casa/home-assistant-matter-bridge)
(Apache-2.0, local at `../home-assistant-matter-bridge/`) is one
specific consumer of matter.js. Useful as an occasional helper
reference for "how does a real bridge wire its Aggregator + bridged
devices end-to-end?", but **not** a gold standard — it carries
Home-Assistant-specific shims (Entity-Domain → Cluster mapping, HA
Device Registry as data source) that do not translate here. When in
doubt, pull the pattern from matter.js itself, not from ha-bridge.

**What this module is.** go-fabric implements the Matter specification
(currently 1.6.1) in Go. It is not a port of matter.js's TypeScript code; it
follows matter.js because matter.js is production-hardened against the
ecosystems (Apple Home, Google Home, Alexa, …), and that hardening is what we
adopt. matter.js is our executable specification: where its production-hardened
behaviour departs from the spec text, we follow matter.js and record the
departure. The spec still defines what is mandatory. The order of authority:

1. **matter.js HEAD** decides wherever it models something. Schema values are
   taken verbatim (`parity/schema.json`), and implemented behaviour is
   mirrored — the same defaults, the same constraints, the same status codes,
   the same wire shape, the same order of attributes / commands / events.
   Where the spec text and matter.js's behaviour diverge, matter.js wins; a
   deliberate exception is a `by_design.md` entry.
2. **connectedhomeip** decides where matter.js leaves a behaviour open, and is
   the authority on tool and controller behaviour matter.js does not model.
3. **The specification** is the frame both are read against; it is never
   committed (CSA licence).

**The one exception: spec over matter.js**
([ADR 0037](./docs/adr/0037-spec-over-matterjs-when-a-certification-case-tests-it.md),
owner 2026-12-09). Where matter.js violates a mandatory requirement of the
specification (Mandatory conformance, required status code, mandatory
attribute) and a CSA certification case checks exactly that requirement, the
module follows the specification. The case is the one in connectedhomeip at
the harness commit (YAML, Python or data-model check). Conditions, so it does
not become a back door: (1) evidence, not a reading — the specification
section and the certification case with `file:line`; (2) interop reservation
— if matter.js's behaviour is a shown ecosystem adaptation (Apple, Google,
Alexa), the exception does not apply and the question is a wizard for the
owner; (3) Fable gives the verdict as a fact note with the lines of all three
sources; (4) each instance is a `by_design.md` entry in the class *Spec over
matter.js* with a row in its register (matter.js marker, certification case,
specification section), re-read at every pin lift and closed when matter.js
catches up; (5) on a security path it stays a critical decision for the
owner's wizard.

**Scope.** Everything the spec makes mandatory (certifiability,
[ADR 0011](./docs/adr/0011-certifiability-is-a-goal.md)) plus what matter.js
implements. Going beyond matter.js is allowed when justified and recorded in
the *Ahead of matter.js* register (Workflow step 5).

**Tests.** Three sources secure the module against devices and ecosystems
nobody has tried: matter.js's tests, ported by meaning rather than line by
line (`script/testparity/`); the chip-tool suite and the CSA certification
cases (`internal/chiptool/`); and this module's own tests.

TypeScript idioms (decorators, `Behavior.with(...)` mixins, `Promise<T>`)
translate to Go idioms (struct-with-methods, `context.Context`, goroutines).
Where the Go translation forces a different surface, the Go code calls out the
matter.js function it mirrors in a comment + the contract it enforces.

### Workflow

1. **Before writing any fix or feature, read the corresponding matter.js
   source.** Likely paths:
   - schema constant / cluster revision / attribute id →
     `../matter.js/packages/model/src/standard/elements/<name>.element.ts`
     (where a cluster and a device type share a name, the files are
     `<name>-cluster.element.ts` and `<name>-device.element.ts`)
   - cluster behavior (defaults, mandatory attributes, conformance
     checks) → `../matter.js/packages/node/src/behaviors/<name>/`
   - device type (DeviceTypeList revision, mandatory cluster set) →
     `../matter.js/packages/node/src/devices/<name>.ts`
   - bridge composition pattern → `../matter.js/packages/node/src/devices/aggregator.ts`
     and `../matter.js/packages/node/src/devices/bridged-device.ts`
     (ha-bridge's `packages/backend/src/matter/` is a useful
     supplementary read but is not the gold standard)
   - wire codec, IM messages, sigma → `../matter.js/packages/types/src/tlv/`
     and `../matter.js/packages/protocol/src/`
2. **Cite the matter.js path + function in the Go code**
   (`// Mirrors matter.js packages/node/src/behaviors/.../FooBehavior.ts:bar`)
   so the provenance survives drift. PR descriptions quote it too.
3. **Every change updates the parity tests** — the `*parity_matterjs_test.go`
   files across `cluster/`, `tlv/`, `im/`, `mdns/` and `schema/`. The schema
   snapshot at `parity/schema.json` is the matter.js HEAD pin; the wire-byte
   fixtures under `tlv/testdata/` and `im/testdata/` lock the codec's wire
   shape (regenerate with the scripts in `notes/parity/matter/`). New
   cluster-server tests add a parity case; PRs without parity coverage are
   rejected.
4. **Deliberate divergences are documented in `notes/parity/by_design.md`** —
   and the same divergence on a non-trivial scale gets an ADR under
   `docs/adr/`. Examples of valid divergences: a TypeScript-only optimisation
   that would fight Go's GC, a Decorator pattern that has no Go equivalent.
   Examples of invalid divergences: hand-coding cluster revisions, attribute
   IDs, constraint defaults, Apple-Home-required tag patterns — those go
   verbatim from matter.js. A gap that is *not* deliberate belongs in
   `notes/parity/matter_behaviour_findings.md` instead; closing one removes it
   from that list.
5. **Ahead of matter.js is allowed — documented, then reconciled.** matter.js
   is the reference for what it models, never a veto on what it does not.
   Schema values still come from it verbatim, and behaviour it implements is
   mirrored; but where it leaves a behaviour unimplemented — a feature its
   server declines, a cluster it gives no server logic — this module may
   implement it, with connectedhomeip as the behavioural authority and its
   tests as the parity cases. Every such implementation is an entry in the
   *Ahead of matter.js* register at the head of `notes/parity/by_design.md`:
   the **matter.js marker** (the line at the pin that shows the gap, e.g.
   `ThermostatServer.ts:82`, "MatterScheduleConfiguration: This feature is not
   implemented yet"), the source the behaviour follows, and the entry that
   describes it. At every pin lift each marker is re-read at the new pin. A
   marker that no longer holds is the verdict **caught up** in
   `notes/parity/pin-lifts.md`, and the implementations are reconciled: read
   matter.js's, compare it with ours, adopt matter.js's behaviour where they
   differ — or record the difference as an ordinary divergence with its
   reason — move the parity tests onto matter.js, and close the register row.
6. **Behavioral-parity contract + standing guards.** Ongoing parity is held by
   the build- and test-time guards catalogued in
   [`docs/matter-parity-contract.md`](./docs/matter-parity-contract.md)
   — schema parity tests, the behavioural negative-write parity table,
   wire-codec fixtures, and the `by_design.md` divergence catalogue — not by
   periodically regenerated audit reports. Every change reads matter.js / chip
   first, mirrors behaviour (not just schema), cites the source, and extends
   the relevant guard.

### Where the host's obligation begins

`contract/` is the boundary. Everything on this side of it mirrors matter.js
and is covered by the guards above. Everything on the far side — the device
projection — is the host's decision and the host's own gold standard.
[OpenCCU-Loom](https://github.com/SukramJ/openccu-loom), the reference
consumer, mirrors `aiohomematic` there; the two reference layers do not
overlap, and CCU wire knowledge never enters this module.

The consumers of this module are four repositories, all checked out beside
it: `../openccu-loom`, `../go-ha2fabric`, `../go-fabric-ui` and
`../go-fabric-server`. Any check of who uses an identifier — a deprecation,
an API break, a removal after the deprecation window, a migration note —
greps all four, names the commit each was read at, and lists the four in its
report, so a missing one is visible.

That grep measures the **impact** of a change — who migrates, what the
CHANGELOG and the migration guide must say — never whether the change is
allowed. The four are the known consumers and the measuring points, not the
audience: the public API is designed for the unknown embedder of a general
Matter implementation, as matter.js's is. A hit is no veto on a better
shape — matter.js, the specification and the architecture standard decide
the shape; a hit decides only how the migration is announced.

**Before `v1.0.0` there is no deprecation window** (owner, 2026-12-04: "Ich
riskiere lieber einen breaking change, als Alt-Lasten/Alt-Namen mit mir
herumzuschleppen"). A replaced identifier is removed in the release that
replaces it, without a deprecated alias; the CHANGELOG announces the break
with its migration, and the four consumers are migrated in the same wave.
Do not add `Deprecated:` paragraphs or forwarding names. From `v1.0.0` the
window in `README.md` §The deprecation window applies again.

### Work that starts in a host

Matter rules live here. A rule decided while working in a host — how this
module treats matter.js, what a server must do, how a divergence is recorded
— is written into this file or `notes/parity/` in this repository, not only
into the host's notes; the host's own documents point here.

Implementation this module needs is handed over in a go-fabric issue complete
enough to continue here without the host session's context: why (the host's
need, in the module's terms), the verified sources with `file:line` at the
pins (matter.js at `parity/schema.json` → `matter.sourceCommit`,
connectedhomeip at the harness commit), the scope and the port or facade
shape, the parity tests to port, the `by_design.md` row it adds, acceptance
criteria, what stays host-side, and the open questions. The host's own
follow-up is a separate issue in the host repository that references this
one. A host does not implement in this module from its own session.

---

## Regenerate the Matter schema from matter.js HEAD

The whole pipeline lives here: the extractor
(`script/extract-from-matter-js.ts`), the snapshot it produces
(`parity/schema.json`) and the generators (`script/generate_matter_schema.go`
for `schema/`, `script/clustergen` for the cluster definitions under
`cluster/spec/`, [ADR 0013](./docs/adr/0013-generated-cluster-definitions.md),
`script/devicegen` for the device types under `device/`,
[ADR 0018](./docs/adr/0018-device-layer-and-node-facade.md)).

```sh
make generate-matter-schema   # build packages/model at the checkout's HEAD, extract + generate + gofumpt
```

`make generate-matter-schema` does both halves: it copies the extractor into
the matter.js tree (so its bare `@matter/model` import resolves), runs it —
transpiled by the checkout's esbuild when node cannot strip TypeScript types —
removes the copy even on failure, then regenerates `schema/clusters.go`,
`schema/devicetypes.go`, the `SchemaSnapshotSHA256` provenance constant and
the committed cluster definitions (`go run ./script/clustergen`; which
clusters is `script/clustergen/clusters.go`) and then the device types
(`go run ./script/devicegen`; which device types is
`script/devicegen/devicetypes.go`, every other snapshot device type named in
its `excluded` list). Override the checkout with
`MATTERJS_DIR=…` if it is not at `../matter.js`.

Refreshing the snapshot is a **review decision** — it changes what upstream
says. Propagating it into Go is mechanical. Run the two consciously, not as
one habit.

Then `go test ./schema/... ./node/...`. `TestMatterSchemaSnapshotHashMatchesEmbedded`
fails when the generation half was skipped, and node's
`TestServedClusterRevisionAndFeatureMap` flags every constructed server whose
ClusterRevision or FeatureMap no longer matches the new snapshot. Update a
hand-stated revision constant to match. `go test ./script/clustergen/...` fails when a committed cluster
definition is stale, and generates and compiles every cluster of the new
snapshot. `go test ./script/devicegen/...` fails when a committed device file
is stale or a new snapshot device type is in neither of its lists.

The new snapshot must also pass the CHIP data model cross-check
(`make chipdm-check`, [ADR 0015](./docs/adr/0015-chip-data-model-read-at-run-time.md)):
it compares the whole snapshot with connectedhomeip's `data_model/<version>`
XML, the model the CSA's Python cases judge a device by, read at test time
from the `make chiptool-setup` checkout (CI fetches its own), and fails on a
difference `internal/chipdm/acknowledged.go` does not classify and on an
entry that no longer applies. A new Matter revision also moves
`CHIP_DATA_MODEL_VERSION` in the Makefile; `make chipdm-report` rewrites
[`docs/chip-datamodel-crosscheck.md`](./docs/chip-datamodel-crosscheck.md).
Never commit the XML or anything extracted from it — its CSA notice forbids
publishing and derivative works. Classify what moved — never acknowledge a
difference to make the test pass.

A host application that pins its own copy of these bytes (the reference daemon
does, to keep a schema change from arriving unnoticed in a dependency bump)
updates that pin after the snapshot lands here, not before.

## The architecture standard

Set by the owner on 2026-10-20, reaffirmed 2026-10-24 and 2026-11-04 (in
the owner's words: "hervorragende Architektur, zukunftsweisend, innovativ,
herausragend"). It is the bar every design decision in this module and
its family (go-fabric-ui, go-fabric-server, the hosts) is held to:

- **Outstanding, not adequate.** Every layer — facade, servers, protocol,
  transport, the test harness, the UI contract — is the best design we
  can state, coherent with the others, and judged as API design: one
  shape, no convenience seam, the developer's view (`node`, `device`,
  `contract` are the product).
- **Forward-looking and innovative.** A decision is weighed against where
  Matter, the ecosystems and the consumers are going, not only against
  today's need; going ahead of matter.js is allowed and recorded (the
  *Ahead of matter.js* register), copying a limitation is not.
- **Better than others, better than before, the right cut.** Every
  concept carries an explicit section that answers three questions:
  better than the comparison targets (matter.js, matterjs-server, chip's
  apps)? better than the state before? is the split between module,
  host, UI and server right? A concept without that section is not
  finished.
- **The check is stated, not assumed.** When a decision is put to the
  owner, the recommendation says whether it is the best architecture and
  why; when the owner's choice is not the best architecture in the
  assistant's judgement, the assistant says so with its reasons before
  implementing — the owner decides, the reasons are on record. A scope
  boundary that is a decision (no Thread radio on the device side) is
  kept unless the owner reopens it, as the owner reopened device-side BLE
  (ADR 0031).
- **Questions to the owner are a wizard, never a list.** Set 2026-11-06.
  Every open decision is put one step at a time (`AskUserQuestion`, one
  decision per step, the independent ones in one call): the options, the
  recommendation first and marked as such, and in one or two sentences why
  it is the best architecture — or, when the best architecture is not an
  option the owner would want, that too. A report never ends with a bare
  "questions for the owner" list; it ends with the wizard. Agents' reports
  may list questions; the assistant turns them into the wizard before it
  ends its turn.
- **Only critical decisions are asked; every decision is recorded.** Set
  2026-12-07 ("Frage nur bei kritischen Entscheidungen. Dokumentiere aber
  trotzdem alle Entscheidungen, auch die bei denen du meine Zustimmung
  angenommen hast"). Critical, and so put as a wizard: loosening a security
  property on purpose (fail-open on ACL or sessions), a divergence from
  matter.js on a security path, reopening a scope boundary, a new
  dependency or licence, anything outward-facing (release, tag, merge to
  `main`), a choice that contradicts an earlier owner decision, or effort
  that breaks the wave plan. Every other decision the assistant takes
  itself — the best and most forward-looking architecture, not the
  cheapest — and records it under "Angenommene Entscheidungen" in the
  running wave's plan: the question, the options, the choice, the reason,
  what reversing it costs. The pull request points at that section, so the
  owner reviews before the merge; before `v1.0.0` a reversal after a
  release is a break.

## Which model does which work

Set on 2026-10-10, re-cut by the owner on 2026-11-15 (in the owner's words:
"Wichtig ist, dass die Qualität hoch ist, aber Fable gezielt für die Dinge
eingesetzt wird, die es wirklich besser kann"). The bar is unchanged — a
statement about matter.js or chip behaviour that lands in the repo is cited
later as fact, so it comes from the strongest model — but the strongest model
does only the part that needs it: reading the reference and judging. The
writing, the mechanics and the code review are Opus.

| Work | Model |
| --- | --- |
| **Coordination** of a phase or a wave: starting agents, integrating, guards, pull requests, status | **Opus**, in a fresh session per phase (the state is in the notes and the memory, never in a long context) |
| **Planning and decisions:** the phase plan; the decision briefs behind the owner's wizard, with the architecture reasoning; the verdict on a finding where matter.js, connectedhomeip and the specification contradict each other | **Fable**, as a targeted agent |
| **Reading the reference and judging:** what matter.js or chip does at the pin, and whether a difference is a deliberate divergence or a gap — for `notes/parity/by_design.md`, the findings register, an ADR and every `// Mirrors matter.js …` comment | **Fable** gives the verdict with the lines as a short fact note; **Opus** writes the entry or the comment in the file's form; **Fable** reads the finished text once against its note. Every reference statement comes from Fable. |
| **Implementation**, also on `secure/`, `commissioning/`, ACL and the `cluster/core` servers; test ports; CHANGELOG and docs; rebases | **Opus** (also what fast mode runs on) — with the Fable read of the next row before it merges where it touches a security path or mirrors a reference |
| **Review** of a wave's pull request and of a review phase's own units | **Opus** does the code review — correctness, concurrency, error paths, tests, the fixed report shape. **Fable** reads on top, bounded: behaviour against matter.js and chip at the pin, the security paths (`secure/`, `commissioning/`, ACL, the handshakes), and every finding of high or medium severity for confirmation before it reaches an implementer. |
| **Citations** | A script and **Opus** check every range (the file, the lines, the construct the sentence names). **Fable** reads every citation that is the reason for behaviour ("as matter.js", "mirrors"), every doubtful one and a sample of the rest. |
| Work a test or generator checks immediately: `make generate-matter-schema`, `gofumpt`, regenerating a ratchet, adding a parity case to an existing pattern; search and first reading of a source tree whose result a stronger model reads again | **Sonnet**, including as the model of a delegated search subagent |

Sonnet never writes a fact about matter.js or chip into the repo. Opus does
not either: it writes what Fable's fact note states. When in doubt whether a
statement is a reference fact, it is one.

## Token use

Set by the owner on 2026-10-14 ("Wichtig ist mir eine effiziente Nutzung
der Token"). A wave costs on the order of half a million to a million
tokens per implementing agent before the owner's review; the rules below
are what keeps that from doubling.

- **Read slices, not files.** `sed -n a,bp`, `grep -n` with a tight
  pattern and `head`; a whole file only when the task is the file. Never
  re-read what is already in context; cite the earlier read.
- **Delegate first reads.** A source tree's inventory (matter.js, chip,
  this repo) is a Sonnet read written to a `read-*.md` with `file:line`
  for every fact; the owner spot-checks the load-bearing lines and
  verifies every matter.js or chip fact before it enters a brief, an ADR
  or `notes/parity/` — Sonnet's result is a map, never a citation.
- **Logs by their summary.** Guards run in the background with a summary
  log (HEAD before and after, one `exit` line per guard); read the
  summary, and open a guard's log only on failure, with `grep` for
  `FAIL`, `DATA RACE`, `_test.go:` and the error strings — never `cat`.
  The same for CI: the job log is fetched once to a file and grepped.
- **One turn, every independent call.** Reads, checks and background
  starts that do not depend on each other go out together; a wait is a
  `Monitor` or an `until` loop in the background, not polling by hand.
- **Short artefacts.** A brief names decisions and sections, not
  prose; a report follows the fixed shape (per §, guards with HEAD,
  differences, decisions, left out, questions, `by_design` candidates);
  a `by_design` entry is one paragraph with the citations and one
  sentence of reasoning; status messages to the owner are short, outcome
  first, in German.
- **Skip what cannot have changed.** No chip-tool run when the daemon's
  composition and FeatureMap did not move; no schema regeneration for a
  comment change; no second guard run for a notes-only commit — say
  what was skipped and why.
- **Edit by script.** Several replacements in several files are one
  scripted call with asserted anchors, not a chain of interactive
  edits; a generated file is regenerated, never patched.
- **The strongest model for the part that needs it.** Set by the owner on
  2026-11-15. Fable reads references, judges and plans (the table above);
  it does not coordinate, format, write prose or run mechanics. A Fable
  agent's brief is bounded: the lines to read, the question to answer, a
  fact note back.
- **Few turns in a long session.** A coordinator waits for several agents
  at once and integrates them together; a status message carries new
  information or is not sent; a phase starts in a fresh session.
- **The assistant says when to clear the context.** Set by the owner on
  2026-11-15. It does not wait to be asked: it proposes a fresh session
  when a phase or a pull request is merged; when the context has been
  summarised once and the work that remains is of another kind; or when
  what it still needs fits in a short hand-over and the turns are mostly
  waiting for agents or pipelines. It does NOT propose one while agents of
  the session are running or a decision of the owner is open. The proposal
  comes with the hand-over already written — the state, the open points
  with where each goes, the next step, the lessons — into the memory file
  and the notes (never only into the chat), and with the exact way to go
  on: `/clear`, the model to switch to (`/model`), and the first message
  to send, which names the files to read.
- **The pipeline's guards before the pull request, not after.** The local
  guard set is `make ci` and `make ci-net` (held to `ci.yml` by
  `TestMakeCIRunsWhatCIRuns`), and a composition change of the reference
  daemon — `make surface` shows it — gets its fixture run (`chiptool.yml`
  with `update_fixtures`) before the pull request opens. A red pipeline costs a round of coordinator
  turns.
- **Agents read what the brief names.** An implementing agent gets the
  file list and the pinned sources in the brief, reads those, and reports
  in the fixed shape; it does not survey the tree. One agent per brief;
  two agents only on disjoint paths, and the chip-tool harness is one
  agent's at a time.

## Documentation

`docs/` is the developer and architect documentation and is published as
<https://docs.thingfabric.dev/> (`mkdocs.yml`; `.github/workflows/pages.yml`
runs `mkdocs build --strict` on every pull request that touches it, and
`thingfabric/docs` builds `main` hourly when it moved and deploys it).
Write it for someone who embeds or evaluates the module: what it does,
how to wire it, what it guarantees — every behavioural claim checkable
against the code. A link from a page to a file outside `docs/` may be
relative: the hook `script/mkdocs/repo_links.py` (`mkdocs.yml` → `hooks`)
rewrites it to its GitHub URL when the target exists, and the strict build
fails on one whose target does not. Planning
concepts move to `docs/history/` once executed (not published); owner
test plans, briefs, audits and parity registers live under `notes/`.
A change that alters behaviour a page describes updates the page in the
same pull request.

## Conventions worth knowing before the linter tells you

- Every new `.go` file opens with the Apache-2.0 header, or
  `TestLicenseHeaderOnEveryGoFile` fails naming it:

  ```go
  // SPDX-License-Identifier: Apache-2.0
  // Copyright (C) 2026 SukramJ.
  ```
- **No cgo.** The module builds with `CGO_ENABLED=0`; only the race-enabled
  test run turns it on.
- Five direct dependencies and one tool (`golang.org/x/exp/cmd/apidiff`,
  the API-break guard, concept v6 decision 0.2). Every further dependency
  is a decision, not a convenience: MIT / Apache-2.0 / BSD only, and it
  updates `THIRD-PARTY-NOTICES.md` (plus `licenses/` when the licence text
  must travel); `go mod tidy -diff` in `make lint` keeps the list honest.
- User-visible changes get a `CHANGELOG.md` entry under `[Unreleased]`. A
  break that appears only in a commit message has not been announced — see
  `README.md` §"How a consumer learns about a break". A direct-dependency
  version bump (dependabot's included) is user-visible — it raises the
  version in every consumer's build list — and gets a `### Changed` line.
