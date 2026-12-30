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

## Filing an issue for a user

If you are helping a user report a problem with go-fabric, read this before you write anything.

**Stop condition.** Do not open the issue unless this raw data is attached as files:

1. a **minimal reproduction program** (`main.go` or a `_test.go`) that shows the problem with as
   little besides this module as possible,
2. the **`go.mod`** it builds with, which names the module version,
3. the **unmodified debug log** of the reproduction: pass a `*slog.Logger` at level Debug as
   `Logger` in `node.Config` or `controller.Config` (nil means `slog.Default()`), and
4. where the operation that failed left a diagnostic report, that report in its **public
   variant** as JSON: `r.JSON(diagreport.Public)` on the report from `Node.DiagnosticReport` or
   `Controller.DiagnosticReport` (see `docs/guides/troubleshooting.md`).

A log excerpt, a timeline, a derivation from the source code or an offer to answer follow-up
questions does not replace it.

**No analysis.** Do not write a root-cause analysis, a diagnosis, a timeline, a source-code
derivation or a proposed fix into the issue. The maintainers do not read or use such content, not
even as a starting point. They make their decisions from the raw data alone. What the issue needs
is the raw data, a short description of what the user observed in the user's own words, and the
remaining fields of the issue form. Translating the user's own description, or improving its
grammar, is fine.

**Exception.** When a maintainer explicitly asks for an AI analysis in an existing issue, post it
there as a comment, marked as AI-generated.

The full rules, including what to do when the precondition cannot be met, are in
[AI_POLICY.md](AI_POLICY.md#stop--hard-precondition-for-bug-reports).

## Commands

`make help` lists every target with its purpose. The ones that matter:

```sh
make build | test | lint | fmt | setup
make race           # go test -race (needs CGO_ENABLED=1) — a release gate
make ci             # every guard ci.yml runs offline (race, lint, cover, reachability, apidiff, nested modules, …)
make ci-net         # the guards that read a clone at a pinned commit (cite, testparity snapshot, chipdm, chipcases)
go test ./im/... -run TestSubscribeChunking -v   # one test
```

`make race` is not optional: the session, subscription and MRP paths are
concurrent by construction, and a race there surfaces as an intermittent
pairing failure in a controller nobody can attach a debugger to.

**The pipeline's guards run before the pull request, not after:** `make ci`
and `make ci-net` (held to `ci.yml` by `TestMakeCIRunsWhatCIRuns`); a
composition change of the reference daemon — `make surface` shows it — gets
its fixture run (`chiptool.yml` with `update_fixtures`) before the pull
request opens.

Guards that fail for reasons not obvious from the error: `cover-check`,
`reachability-check`, `bench-smoke`, `fuzz` (`make help`). `cover-check` and
`reachability-check` are ratchets: when a change moves the number
legitimately, regenerate (`make reachability`), read the diff, and commit the
new snapshot — adjusting the ratchet constant in the *same* commit.

The chip-tool guard needs Linux; CI runs it in
`.github/workflows/chiptool.yml`, whose header lists its seven jobs besides
`code touched` and the gate `chip-families-gate`.
Locally, without exports, `make chiptool-test` (the reference daemon
commissioned for real, the suite run) and `make chiptool-families` (the CSA
certification families) run in the module's CHIP image (matter.js's CHIP image plus the
module's additions, `CHIP_TEST_IMAGE` in the Makefile, pinned by digest);
`internal/chiptool/doc.go` has the prerequisites and the host chip-tool
fallbacks, and `make chiptool-setup` checks out `../connectedhomeip`.

## Architecture

**Rich model, dumb bridge.** This module owns the Matter wire format and
nothing about devices. Which data point becomes which attribute, which
product maps to which device type, lives host-side behind `contract/`. So
`contract/` imports **stdlib plus `datatype`** (the typed Matter
identifiers) only: a port contract that names a host type drags that host's
release cadence and dependency graph into this module, and the bridge is the
one seam where that coupling is expensive.

**`bridge/` is the composition root.** It depends on every other package and
on no host type; the host supplies its topology through a `Snapshotter`
callback. Lifecycle `New → Start → (Reassemble) → Stop`; collaborators
arrive through `Attach…`/`Set…` after `New`, because the host's wiring has
chicken-and-egg cycles. Six ports (plus group messaging with a Groups server)
are required: `Start` refuses a missing one (`ErrPortMissing`) before it
binds a socket, and from `Start` on, attaching one returns
`ErrRequiredPortFixed`. `bridge/bridge.go`'s package doc lists every port in
call order; read it before wiring anything.

**`client/` is the client machinery, `controller/` the role.**
`client/{discovery,exchange,handshake,interaction,peer}` serve both roles
(`binding` and `node` use them as much as the commissioner), so they sit
below the roles (ADR 0026 principle 12).

The request path:

```
transport/udp → transport/message → transport/mrp → secure/channel
  → bridge/receive.go → bridge/im_gate.go (the §8.2.4-style gates)
  → im/ (Read | Write | Invoke | Subscribe | Timed)
  → endpoint/dispatcher.go (path → endpoint → cluster, ACL + privilege checks)
  → cluster/… (a contract.ClusterServer)
```

`parity/schema.json` is the embedded matter.js HEAD extract, the single copy.
`schema/` is **generated** from it — never hand-edit; use
the Matter version's `schema.VersionProfile` at runtime rather than a hand-written switch,
so the next regeneration propagates without a second edit. `cluster/` holds
the hand-written servers by device surface; `cluster/core/` is the system set
the root or every bridged endpoint mandates; `cluster/wire/` the wire types
and command payloads.

Everything outside `internal/` is public API, including `bridge/bridgetest`
and `endpoint/endpointtest` — read `README.md` §API stability before you
rename anything; it also names every `internal/` package, and
`script/docscheck` holds that list to the tree.

**Scope boundaries that are decisions, not backlog — do not "fix" them:**
no Thread radio. Device-side Bluetooth was one until ADR 0031 (accepted
2026-11-11): a node without a fabric is commissioned over BLE through a
`contract.GATTPeripheral`, a node with one is never on the radio (the
commissioner speaks BLE since ADR 0024). The controller/commissioner role
was one until ADR 0020 (accepted 2026-10-13): it enters as `controller/` in stages, and until a stage lands
nothing outside that package changes for it. `docs/matterjs-comparison.md`
records each with its reasoning. CSA certification is not pursued and
nothing built on it may be described as certified, but certifiability is a
goal, tracked in `docs/certifiability.md` (ADR 0011). ADRs are under
`docs/adr/`.

## matter.js is the gold standard

**Hard rule for every package:** the gold standard is
[matter.js](https://github.com/matter-js/matter.js) HEAD (`../matter.js/`;
Apache-2.0, this module's licence too since ADR 0023), the most
production-tested open stack — though **not** certified: its README says
so, and devices built on it show up in the ecosystems as uncertified test
devices. The exceptions Apple Home / Google Home / Alexa apply are encoded
in its behavior and protocol layers through real interop testing; we do not
re-derive them, we mirror them. It is our executable specification: where
its behaviour departs from the spec text we follow it and record the
departure; the spec still defines what is mandatory.

**connectedhomeip** (`../connectedhomeip/`, the CSA reference
implementation at the harness image's CHIP commit) is not a second gold
standard. It is the **authority on tool and controller behaviour matter.js
does not model**: chip-tool's argument handling (`examples/chip-tool/`), the
access-control and read-client semantics cited in `bridge/` and `im/`
(`src/access/AccessControl.cpp`, `src/app/ReadClient.cpp`), every error
string chip-tool prints. **When chip-tool behaves unexpectedly, read its
source, not its output:** its argument parsing, address handling and storage
initialisation each rejected a plausible-looking invocation in the CI
control leg's bring-up, and each rejection is a grep-able line in
`examples/chip-tool/`. Reading the tree beats inferring the contract from a
CI log, and beats assuming a convention.

[`home-assistant-matter-bridge`](https://github.com/SukramJ/home-assistant-matter-bridge)
(`../home-assistant-matter-bridge/`; archived, succeeded by go-ha2fabric) is
one consumer of matter.js — a helper for how a real bridge wires its Aggregator and bridged devices, **not** a
gold standard: its Home-Assistant shims do not translate here. When in doubt,
take the pattern from matter.js.

The order of authority:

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
owner 2026-12-09). Where matter.js departs from a mandatory requirement of the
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

**Scope:** everything the spec makes mandatory (certifiability) plus what
matter.js implements; beyond matter.js when justified and recorded in the
*Ahead of matter.js* register (step 5). **Tests** come from three sources:
matter.js's tests ported by meaning, not line by line (`script/testparity/`);
the chip-tool suite and the CSA certification cases (`internal/chiptool/`);
this module's own. TypeScript idioms become Go idioms (`context.Context`,
goroutines, structs with methods); where Go forces a different surface, a
comment names the matter.js function it mirrors and the contract it
enforces.

### Workflow

1. **Before writing any fix or feature, read the matter.js source**
   (`../matter.js/packages/…`): schema constant, revision, attribute id →
   `model/src/standard/elements/<name>.element.ts` (`<name>-cluster…` /
   `<name>-device…` where a cluster and a device type share a name); cluster
   behaviour (defaults, mandatory attributes, conformance) →
   `node/src/behaviors/<name>/`; device type (DeviceTypeList revision,
   mandatory clusters) → `node/src/devices/<name>.ts`; bridge composition →
   `node/src/endpoints/aggregator.ts`, `node/src/endpoints/bridged-node.ts`
   (ha-bridge's `packages/backend/src/matter/` is a supplementary read, not
   the gold standard); wire codec, IM messages, sigma → `types/src/tlv/`,
   `protocol/src/`.
2. **Cite the matter.js path + function in the Go code**
   (`// Mirrors matter.js packages/node/src/behaviors/.../FooBehavior.ts:bar`)
   so the provenance survives drift; PR descriptions quote it too.
3. **Every change updates the parity tests** — the
   `*parity_matterjs_test.go` files across `cluster/`, `tlv/`, `im/`,
   `mdns/`, `schema/`; the wire-byte fixtures under `tlv/testdata/` and
   `im/testdata/` lock the codec's wire shape (regenerate with the scripts in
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
   "Ahead" means implemented before matter.js implements it, and
   reconciled when matter.js catches up; it is not a ranking.
   matter.js is the reference for what it models, never a veto on what it
   does not. Where it leaves a behaviour unimplemented (a feature its server
   declines, a cluster without server logic) this module may implement it,
   with connectedhomeip as the behavioural authority and its tests as the
   parity cases; schema values still come verbatim. Each such implementation
   is a row in the *Ahead of matter.js* register at the head of
   `by_design.md`: the **matter.js marker** (the line at the pin that shows
   the gap, e.g. `BooleanStateConfigurationServer.ts:14`, the empty
   subclass), the source followed, the entry.
   Every pin lift re-reads each marker. One that no longer holds is the
   verdict **caught up** in `notes/parity/pin-lifts.md`, and the
   implementations are reconciled: read matter.js's, compare, adopt its
   behaviour where they differ (or record the difference as an ordinary
   divergence with its reason), move the parity tests onto matter.js, close
   the register row.
6. **Parity is held by standing guards**, catalogued in
   [`docs/matter-parity-contract.md`](./docs/matter-parity-contract.md),
   not by periodically regenerated audit reports. Every change reads
   matter.js / chip first, mirrors behaviour (not just schema), cites the
   source, and extends the relevant guard.
7. **New code is written in Go from a fact note** that states the behaviour
   with its source lines. [`docs/reference/provenance.md`](./docs/reference/provenance.md)
   has the rules and the checks (`script/headercheck`); in one sentence each:
   - The specification is cited by section number, names, values and the
     obligation in own words: no sentence of it, neither quoted nor
     rearranged nor translated.
   - Comments and pages are in own words; a run of words shared with a source
     fails `make header-check` unless it is attributed and on record.
   - A file with a portion of a source names it; one with the structure of a
     source file declares it (`// Structure: parallel to …`), with a reason.
   - A sentence that names a source beside a verb of taking over states the
     port or has its row in `decided.tsv`; a source that is only context
     stands in a sentence of its own.
   - Another project is described, never judged.
   - After a change of text run `make spectext-report` (needs
     `MATTER_SPEC_TEXT`), or leave it to the maintainer and say so.

### Where the host's obligation begins

`contract/` is the boundary. This side mirrors matter.js under the guards
above; the far side — the device projection — is the host's decision and
the host's own gold standard.
[OpenCCU-Loom](https://github.com/SukramJ/openccu-loom), the reference
consumer, mirrors `aiohomematic` there; the two reference layers do not
overlap, and CCU wire knowledge never enters this module.

**Knowledge about a single vendor's products belongs in the host.** This
module gives the generic mechanism (a rule type, a registration, a setting);
the host writes the concrete rule or definition for the product: a vendor's
cluster definition, a polling rule for a device that does not report, a value
one product needs. No package here names a vendor's cluster or product or
compares with its vendor id. An issue that asks for one is split: the
mechanism here, proven by an example in an external test package, and the rule
in the host. What several hosts share about *controllers* stays here, as data
that warns or names and never changes the protocol: `eligibility`, the
`surface` profiles, the ecosystem names in `diagreport`, and
`client.TrustedEcosystemVendors`, which mirrors matter.js and which a host can
replace. Behaviour observed with one controller is implemented for every peer,
with the observation as its reason, not behind a vendor id
(ADR 0026, principle 13).

The consumers are four repositories checked out beside this one:
`../openccu-loom`, `../go-ha2fabric`, `../go-fabric-ui`,
`../go-fabric-server`. Any check of who uses an identifier (a deprecation,
an API break, a removal, a migration note) greps all four, names the commit
each was read at, and lists the four in its report, so a missing one is
visible. That grep measures the **impact** of a change — who migrates, what
the CHANGELOG and migration guide say — never whether it is allowed: the
public API is designed for the unknown embedder of a general Matter
implementation, as matter.js's is. A hit is no veto on a better shape —
matter.js, the specification and the architecture standard decide the
shape; a hit decides only how the migration is announced.

**Before `v1.0.0` there is no deprecation window** (owner, 2026-12-04: "Ich
riskiere lieber einen breaking change, als Alt-Lasten/Alt-Namen mit mir
herumzuschleppen"). A replaced identifier is removed in the release that
replaces it, without a deprecated alias, `Deprecated:` paragraph or
forwarding name; the CHANGELOG announces the break with its migration, and
the four consumers are migrated in the same wave. From `v1.0.0` the window
in `README.md` §The deprecation window applies again.

### Work that starts in a host

Matter rules live here: a rule decided while working in a host is written
into this file or `notes/parity/`, not only into the host's notes, and the
host's documents point here. Implementation this module needs is handed over
in a go-fabric issue complete enough to continue without the host session's
context: why (the host's need in the module's terms), the verified sources
with `file:line` at the pins (matter.js at `parity/schema.json` →
`matter.sourceCommit`, connectedhomeip at the harness commit), the scope and
the port or facade shape, the parity tests to port, the `by_design.md` row,
acceptance criteria, what stays host-side, the open questions. The host's
follow-up is a separate issue in the host repository referencing this one. A
host does not implement in this module from its own session.

## Regenerate the Matter schema

`make generate-matter-schema` extracts `parity/schema.json` from the
matter.js checkout and regenerates `schema/`, `cluster/spec/` and `device/`;
the mechanics and the tests to run afterwards are in
[`docs/matter-parity-contract.md`](./docs/matter-parity-contract.md)
§Regenerating the schema. Refreshing the snapshot is a **review decision** —
it changes what upstream says; propagating it into Go is mechanical. Run the
two consciously, not as one habit. The new snapshot must pass
`make chipdm-check`. Never commit connectedhomeip's data-model XML or
anything extracted from it — its CSA notice forbids publishing and
derivative works. Classify what moved in `internal/chipdm/acknowledged.go`;
never acknowledge a difference to make the test pass. A host that pins its
own copy of these bytes (the reference daemon does, to keep a schema change
from arriving unnoticed in a dependency bump) updates that pin after the
snapshot lands here, not before.

## Documentation

`docs/` is the developer and architect documentation, published as
<https://docs.thingfabric.dev/> (`.github/workflows/pages.yml` runs
`mkdocs build --strict` on every pull request touching it; `thingfabric/docs`
builds `main` hourly when it moved and deploys it). Write for someone who embeds or evaluates the module —
what it does, how to wire it, what it guarantees — every behavioural claim
checkable against the code. A link to a file outside `docs/` may be relative
(`script/mkdocs/repo_links.py` rewrites it to GitHub; the strict build fails
when the target does not exist). Briefs, plans, reports, reviews and reads
are kept locally, not in the repository; `notes/` holds the parity registers
(`notes/parity/`), reference reads that are cited (`notes/reference/`),
upstream candidates (`notes/upstream/`) and the security audit profile
(`notes/security/`; it never names an open finding). A comment or a page
says what holds and why, without the numbering of such papers. A change that
alters behaviour a page describes updates the page in the same pull request.

## Conventions worth knowing before the linter tells you

- Every new `.go` file opens with the Apache-2.0 header, or
  `TestLicenseHeaderOnEveryGoFile` fails naming it:
  `// SPDX-License-Identifier: Apache-2.0` and
  `// Copyright (C) 2026 The go-fabric Authors.`
  (`AUTHORS`). The second line goes on to name matter.js, connectedhomeip or
  matterjs-server when the file says it ports them, names one of their test
  files as a test, or stands in `script/headercheck/carried.tsv`;
  `make headers` sets it.
- **No cgo.** The module builds with `CGO_ENABLED=0`; only the race run
  turns it on.
- Five direct dependencies and one tool (`golang.org/x/exp/cmd/apidiff`, the
API-break guard).
  Every further dependency is a decision, not a convenience: MIT /
  Apache-2.0 / BSD only, recorded in `THIRD-PARTY-NOTICES.md` (plus
  `licenses/` when the licence text must travel); `go mod tidy -diff` in
  `make lint` keeps the list honest.
- User-visible changes get a `CHANGELOG.md` entry under `[Unreleased]`; a
  break that appears only in a commit message has not been announced
  (`README.md` §"How a consumer learns about a break"). A direct-dependency
  bump (dependabot's included) is user-visible — it raises the version in
  every consumer's build list — and gets a `### Changed` line.
