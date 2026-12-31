# Matter Behavioural-Parity Contract

**Audience:** every contributor and AI agent that touches code in this module.
This is a standing contract, not an audit you run once. Read it before your
first change here and treat it as binding.

`go-fabric` implements the Matter specification (currently 1.6.1) in Go. It
follows [matter.js](https://github.com/matter-js/matter.js) HEAD as its
reference implementation: the behaviour is mirrored, the data model
extracted, the tests ported, and some packages are ports of named matter.js
files ([why go-fabric](why-go-fabric.md)). The reason is that matter.js is
tested with Apple Home, Google Home, Alexa and other ecosystems (its
[README](https://github.com/matter-js/matter.js/blob/2fc8945be5066dea9957abb4d86a361b947fb400/README.md#compatibility-with-popular-ecosystems)), and what it learned there is what this
module adopts. matter.js is our executable specification: where its
behaviour departs from the spec text, we follow matter.js and record the
departure. The spec still defines what is mandatory. The
order of authority is fixed:

1. **matter.js HEAD** decides wherever it models something — schema values
   verbatim, implemented behaviour mirrored. Where the spec text and
   matter.js's behaviour diverge, matter.js wins; a deliberate exception is
   recorded in `notes/parity/by_design.md`.
2. **connectedhomeip** decides where matter.js leaves a behaviour open, and
   for tool and controller behaviour matter.js does not model.
3. **The specification** is the frame both are read against.

The scope is everything the specification makes mandatory — certifiability is
a goal — plus what matter.js implements; going beyond matter.js is allowed
when justified and registered. Three test sources hold it: matter.js's tests
ported by meaning rather than line by line, the chip-tool suite with the CSA
certification cases, and this module's own tests.

This page defines what "parity" means in practice and which standing guards
keep it honest, so that a change which merely *looks* right but drifts from
the reference cannot land unnoticed.

It complements the
[`matter.js is the gold standard`](../AGENTS.md) section of this repository's
`AGENTS.md`: that one tells you matter.js HEAD is the gold standard; this one tells you what *parity* means, why
**behaviour** parity (not just schema parity) is the bar, and which standing
guards enforce it. What the ecosystems themselves do with the result is
collected in
[Matter Ecosystem Observations](./matter-ecosystem-observations.md).

---

## 1. The principle

> **Think for yourself, and always verify against matter.js / connectedhomeip.
> Mirror behaviour, not just shape.**

Two halves, both mandatory:

1. **Reason about the change.** Understand the cluster, the command, the state
   machine, the failure modes. Do not cargo-cult.
2. **Verify against the gold standard.** Before you write a fix or feature,
   read the corresponding matter.js source (and connectedhomeip for
   wire-truth). Your implementation mirrors theirs — same defaults, same
   constraints, same status codes, same order, same wire shape — unless a
   divergence is deliberate and recorded.

One exception reverses the order: where matter.js departs from a mandatory
requirement of the specification and a CSA certification case in
connectedhomeip checks exactly that requirement, the module follows the
specification — under the evidence, interop and record conditions of
[ADR 0037](./adr/0037-spec-over-matterjs-when-a-certification-case-tests-it.md),
each instance a row of the *Spec over matter.js* register in `by_design.md`.

A change that "looks right" but was never checked against matter.js is not
acceptable, no matter how reasonable it seems. matter.js names the ecosystems
it was tested with ([README](https://github.com/matter-js/matter.js/blob/2fc8945be5066dea9957abb4d86a361b947fb400/README.md#compatibility-with-popular-ecosystems)); we mirror its
behaviour rather than re-deriving it.

## 2. Why matter.js / chip, and why *behaviour*

matter.js HEAD is a production-tested, continuously-evolving Matter stack (it
is not CSA-certified, and neither is this module). connectedhomeip (chip) is
the CSA reference. Together they are the authority for:

- cluster IDs, revisions, attribute / command / event IDs (schema), **and**
- defaults, constraint enforcement on writes, command semantics, status codes,
  conformance gating, subscribe / report cadence, commissioning and CASE state
  machines (**behaviour**), **and**
- the byte-level wire shape (TLV, IM messages, sigma).

**Schema parity is necessary but not sufficient.** It is easy to advertise the
right attribute IDs and revisions and still get the behaviour wrong — accept a
write matter.js rejects, return the wrong status, skip a constraint, drop a
session that must survive. Those defects pass every schema test and surface
only against a controller, as an aborted pairing or a misbehaving device.
Behaviour parity is the bar.

This is not hypothetical: a parity sweep found a whole class of write-constraint
and command-semantics defects (wrong setpoint limits, an unenforced
percent-max, a `SupportedOperatingModes` bitmap that marked a mandatory mode
unsupported, a `MoveToColorTemperature` that never moved, an `UpdateNOC` that
tore down its own response session) — every one of which a schema test would
have waved through.

## 3. The workflow for every change

1. **Read the matter.js source first.** Likely paths:
   - schema constant / revision / id → `../matter.js/packages/model/src/standard/elements/<name>.element.ts`
   - cluster behaviour (defaults, mandatory attrs, conformance, write
     constraints, command logic) → `../matter.js/packages/node/src/behaviors/<name>/<Name>Server.ts`
   - device type → `../matter.js/packages/node/src/devices/<name>.ts`
   - wire codec / IM / sigma → `../matter.js/packages/types/src/tlv/`, `../matter.js/packages/protocol/src/`
   - wire-truth cross-check → `../connectedhomeip/src/app/...`, `../connectedhomeip/src/messaging/...`
2. **Mirror the behaviour** in Go idiom (struct-with-methods, `context.Context`,
   goroutines for TS decorators / mixins / `Promise<T>`). Keep the same
   defaults, constraints, status codes, and order.
3. **Cite the source in the Go code:**
   `// Mirrors matter.js packages/node/src/behaviors/.../FooServer.ts:bar`
   (or the chip path). Provenance must survive drift.
4. **Add a parity test — behaviour, not just schema.** A new constraint adds a
   row to the negative-write parity table (§4). A new cluster server adds a
   schema parity case. A wire change adds / updates a TLV fixture. PRs without
   parity coverage are rejected.
5. **Record deliberate divergences** in
   [`notes/parity/by_design.md`](../notes/parity/by_design.md) (the living
   catalogue). A non-trivial divergence also gets an ADR under
   [`docs/adr/`](./adr/README.md). Valid divergences are TypeScript-only optimisations
   that fight Go's GC, or decorator patterns with no Go equivalent. Invalid
   divergences are hand-coding cluster revisions, attribute IDs, constraint
defaults, status codes, or tag patterns — those go verbatim
from matter.js.

## 4. The standing guards (enforcement)

Parity is held by build- and test-time guards, **not** by periodically
regenerated audit reports. These are the mechanism; keep them green and extend
them with every change:

| Guard | Location | Locks |
| --- | --- | --- |
| **Schema parity** | [`parity/`](../parity) (the embedded matter.js HEAD extract) + [`schema/parity_test.go`](../schema/parity_test.go), `schema/provenance_test.go`, `schema/staleness_test.go`, and the schema and revision `*parity_matterjs_test.go` files across the tree (the behavioural ones have rows of their own below) | cluster / device-type IDs, revisions, attribute / command / event IDs vs matter.js HEAD; that the generated Go maps match the snapshot they were generated from |
| **Behavioural negative-write parity** | [`cluster/matter_negative_write_parity_test.go`](../cluster/matter_negative_write_parity_test.go) | a write/invoke matter.js *rejects* is rejected with the matching IM status (ConstraintError 0x87 / InvalidCommand 0x85), plus boundary positive controls against over-rejection. Add one row per new constraint. |
| **Behavioural gate parity** | [`endpoint/write_gates_parity_matterjs_test.go`](https://github.com/thingfabric/go-fabric/blob/main/endpoint/write_gates_parity_matterjs_test.go), [`endpoint/invoke_gates_parity_matterjs_test.go`](https://github.com/thingfabric/go-fabric/blob/main/endpoint/invoke_gates_parity_matterjs_test.go), [`bridge/imwrite_parity_matterjs_test.go`](https://github.com/thingfabric/go-fabric/blob/main/bridge/imwrite_parity_matterjs_test.go), [`im/mandatory_field_parity_matterjs_test.go`](https://github.com/thingfabric/go-fabric/blob/main/im/mandatory_field_parity_matterjs_test.go) | the per-path rules of a write and the per-path gates of a concrete and a wildcard invoke through the IM handlers and the `TopologyDispatcher`, in the order of the matter.js files each test names at the pin; the Write, Invoke and Timed interactions as they are answered on the wire through the bridge; an absent mandatory IM field answered InvalidAction |
| **Wire-codec parity** | [`tlv/parity_matterjs_test.go`](../tlv/parity_matterjs_test.go), [`im/wire_fixtures_parity_test.go`](../im/wire_fixtures_parity_test.go), [`bridge/groups_parity_matterjs_test.go`](../bridge/groups_parity_matterjs_test.go) (GroupKeyManagement / Groups command payloads), [`bridge/groupcast_parity_matterjs_test.go`](../bridge/groupcast_parity_matterjs_test.go) (Groupcast commands, Membership / AuxiliaryAcl values and events) and [`groups/parity_matterjs_test.go`](../groups/parity_matterjs_test.go) (group key schedule and sealed group messages), each reading its own `testdata/` copy of the fixtures; the generators live at [`notes/parity/matter/`](../notes/parity/matter) | byte-level TLV / IM / group-message shape |
| **Reference-controller validation** | `internal/chiptool/` under the `chiptool` build tag, driven by `.github/workflows/chiptool.yml` | end-to-end behaviour against the real `chip-tool` commissioner, plus borrowed CSA `Test_TC_*` cases |
| **Go-TH certification leg** | [`internal/chiptool/gocert_test.go`](https://github.com/thingfabric/go-fabric/blob/main/internal/chiptool/gocert_test.go) and the `gocert_*_test.go` cases under the `chiptool` build tag, `make chiptool-gocert` (part of `make chiptool-test` locally; in CI the `gocert` job of `.github/workflows/chiptool.yml`, in four groups through `GOFABRIC_GOCERT`, while the `chiptool` job skips the leg), counts in `internal/chiptool/testdata/chip-cases.golden.json` → `goCert` | the certification cases matter.js automates in `support/chip-testing/test/cert/` at the snapshot's pin (`effbe215`, `parity/schema.json` → `matter.sourceCommit`), each case of that list run or classified with its reason (`matterJSCasesNotRun`, `controllerRoleCases`), in both roles: read mirrored, the reference daemon answers the Go controller as the TS file's TH expects; in matter.js's own direction (`role` "dut" in the counts), the Go controller is the DUT against the daemon as the TS file's TH device, its PICS its own declarations. Step by step, each step citing its TS line and naming its evidence; a step whose PICS is false is recorded skipped, and a changed step count fails the case |
| **Per-attribute timed-write parity** | [`endpoint/timed_write_parity_matterjs_test.go`](https://github.com/thingfabric/go-fabric/blob/main/endpoint/timed_write_parity_matterjs_test.go), [`bridge/write_timed_stamp_test.go`](https://github.com/thingfabric/go-fabric/blob/main/bridge/write_timed_stamp_test.go) | an attribute with the timed access quality answers NEEDS_TIMED_INTERACTION outside a timed interaction on a concrete path and is skipped on a wildcard one, after the access check, and is applied inside one (matter.js `AttributeWriteResponse.ts:243-247`, `:343-345`); the snapshot has no timed attribute yet, so the test marks one |
| **chip-tool proof legs** | `groups` and `subscription-restart` of `TestChipToolSuite` ([`internal/chiptool/groups_proof_test.go`](https://github.com/thingfabric/go-fabric/blob/main/internal/chiptool/groups_proof_test.go), [`internal/chiptool/subscription_proof_test.go`](https://github.com/thingfabric/go-fabric/blob/main/internal/chiptool/subscription_proof_test.go)), `make chiptool-test` and the `chiptool` job of `.github/workflows/chiptool.yml`, which fails when the `groups` leg skips for want of multicast | chip-tool's own group configuration and Groupcast JoinGroup make the daemon act on a multicast OnOff Toggle; a subscription chip-tool holds survives a daemon restart, re-established by the daemon without a new SubscribeRequest |
| **Surface snapshot** | [`script/surfacecheck`](https://github.com/thingfabric/go-fabric/tree/main/script/surfacecheck), `make surface-check`, the `surface` step of `.github/workflows/ci.yml` | what a controller sees of the reference daemon at each Matter version, one snapshot a version (`--dump-surface`: the assembled topology — every endpoint's device types and every cluster's revision, FeatureMap and lists, the clusters the endpoint assembler mounts included); every change is a review diff |
| **Definitions outside the model** | [`script/clustergen`](https://github.com/thingfabric/go-fabric/tree/main/script/clustergen) with `-custom`, its test against a snapshot of the test vendors, `cluster/custom/unittesting:TestReadAtThePin`, and [`script/archcheck`](https://github.com/thingfabric/go-fabric/tree/main/script/archcheck) `TestNoVendorsProducts` | a host generates its packages from its snapshot in a module of its own, and they compile and register; no id of one, of a cluster or an added element, is one of the Matter model's; the one definition the module has was read at the pin, so a lift fails until it is read again; no package states an element id under a vendor's prefix, nor a vendor's id outside the listed ones |
| **Specification levels** | [`parity/levels/`](https://github.com/thingfabric/go-fabric/tree/main/parity/levels) (one file per Matter revision a matter.js release tag models, `make generate-levels`), [`script/levelgen`](https://github.com/thingfabric/go-fabric/tree/main/script/levelgen) (`schema/levels_gen.go`, `docs/reference/spec-levels.md`), the drift tests `schema/levels_test.go` and `examples/reference-bridge/surface_level_test.go`, and the chipdm level cross-check (`internal/chipdm` `TestChipDataModelLevels`, `make chipdm-check`) | which device types, clusters, features, attributes, commands and events exist at each level the surface's level policy composes at; the daemon at every level serves nothing the level does not know without a keep decision |
| **matterjs-server test-porting register** | [`script/testparity/`](https://github.com/thingfabric/go-fabric/tree/main/script/testparity) (`matterjsserver_register.json` against the committed snapshot `matterjsserver_tests.json`, taken with `-server-snapshot` from `MATTERJS_SERVER_DIR` at `matterjsServerCommit`), rendered to [`notes/parity/matterjsserver_tests.md`](https://github.com/thingfabric/go-fabric/blob/main/notes/parity/matterjsserver_tests.md); the same `make testparity-check` | every test file of the matterjs-server parts the module ports ahead of matter.js (its camera stream management, its network topology, #380, two of its custom clusters' test files, #859 and #863) at the matterjs-server pin — `ported`, `partial`, `planned` or `excluded` (class `host-server` for a test of its WebSocket server, which is go-fabric-server's), with the `planned` count on a ratchet | since `v0.18.0` |
| **Controller profiles** | [`notes/parity/controller_profiles.md`](https://github.com/thingfabric/go-fabric/blob/main/notes/parity/controller_profiles.md) (the evidence register), [`script/profilegen`](https://github.com/thingfabric/go-fabric/tree/main/script/profilegen) (`surface/profiles_gen.go`, `make generate-profiles`), its drift test `TestRegisterIsCurrent` and its register test `TestCommittedRegister` | the generated profiles are exactly the register's rows; every row names a known profile, a parseable element of the pin's schema, a confidence and a source; a remove row (and a level row) needs the confidence *Reproduced* — any other fails the test — so only a measured row removes an element, and a Reported or Inherited row is a warning decision in the surface report |
| **matter.js pin freshness** | `.github/workflows/matterjs-pin.yml` + `schema/staleness_test.go` | the embedded extract does not silently fall behind matter.js HEAD |
| **matter.js citations** | [`script/citecheck`](https://github.com/thingfabric/go-fabric/tree/main/script/citecheck), `make cite-check` (needs a matter.js clone in `MATTERJS_DIR`), the `cite-check` job in `.github/workflows/ci.yml` | every `<file>.ts:<line>` the Go code cites resolves at the pin (`parity/schema.json` → `matter.sourceCommit`, or the citation's own `at <sha>`) — a `packages/…` path exactly, a partial path as a unique suffix, a bare file name as a unique basename — and its lines exist (hard: fails); a citation whose sentence gives, nearer to it than to any other reference, names the cited file contains, none of them within ±15 lines of the cited range, is drift (soft), listed in the committed `script/citecheck/drift.json` and held by the exact ratchet `citecheckDriftRatchet`. A citation or a bare line part of any tree whose first line is a closing bracket, the end of a comment or empty is listed in `script/citecheck/edges.json` and held by the exact ratchet `citecheckEdgeRatchet`: the code moved and the range did not, or it takes a line too many. `make cite-report` also compares every citation with the pins and harness commits followed before: one whose names stand in its lines at an earlier commit and not at the present one is listed in `script/citecheck/stale.json` with the line its code has now, held by `citecheckStaleRatchet`. CI holds the committed list only, its clones do not have the earlier commits. Every citation with lines, those of `docs/`, the root documents and the parity registers included, is also read against what its sentence names: the function, type, test title or quoted line stands in the cited lines, the name in the cited file, and the lines hold more than brackets (`script/citecheck/constructs.json`, at other commits `constructs-earlier.json`; no finding is allowed, and the citations whose sentence names nothing are held at their count by `citecheckNamesNothingInCode`, `…InTests` and `…InDocs`). Fails on a hard error and when regenerating moves `drift.json` or `summary.md`; `make cite-report` regenerates them, committed with the ratchet constant in the same commit. A citation whose sentence names matterjs-server resolves against a second clone, `MATTERJS_SERVER_DIR` (default `../matterjs-server`), at the sentence's own `at <sha>` — it has no pin, so a sentence naming none is a hard error; without that clone the guard exits 2 as it does without matter.js. After a pin or harness lift `go run ./script/citecheck -moves <file> -apply` moves every citation whose cited text git's diff of the two commits leaves alone, and lists the rest to be read. |
| **Provenance** | [`script/headercheck`](https://github.com/thingfabric/go-fabric/tree/main/script/headercheck): `TestLicenseHeaderOnEveryGoFile` and `TestHeadercheckLedger` offline; `make header-check` (needs the clones `make cite-check` reads), a step of the `cite-check` job; `make spectext-check` locally | the rules of [Provenance](reference/provenance.md): every file names the projects it has portions of; text and structure shared with matter.js, connectedhomeip and matterjs-server at their pins are attributed, declared and on record; no sentence of the specification; the rate at which each kind of takeover is found |
| **Ahead-of-matter.js markers** | [`script/aheadcheck`](https://github.com/thingfabric/go-fabric/tree/main/script/aheadcheck), `make ahead-check` (needs a matter.js clone in `MATTERJS_DIR`; `MATTERJS_REF`, default `HEAD`), the weekly `ahead-markers` job in `.github/workflows/matterjs-pin.yml` against `origin/main` | every row of the *Ahead of matter.js* register in [`notes/parity/by_design.md`](https://github.com/thingfabric/go-fabric/blob/main/notes/parity/by_design.md) names a matter.js file and a text that holds while matter.js does not implement the behaviour; the text is present at the pin (otherwise the row is wrong) and at the ref (otherwise the finding "caught up?" names the row, the trigger of the pin-lift reconciliation); a marker is a quoted text or `class <Name>` (the class's whole body at the pin); a row without a marker fails. Exit 1 on a finding, 2 when the check could not run. And the measured `surface` column with its completeness check: `script/aheadcheck`'s surface test builds every cluster a server declares an ahead row for with and without the row's elements, every declared row must change FeatureMap or a list and read `yes`, and the column and the declarations (`node.AheadRows`) must match in both directions. |
| **Changes state their values** | [`cluster/unstated_values_test.go`](https://github.com/thingfabric/go-fabric/blob/main/cluster/unstated_values_test.go) (offline, the calls in the sources) and `paritytest.SetIsOneCommit` ([`internal/paritytest/stated.go`](https://github.com/thingfabric/go-fabric/blob/main/internal/paritytest/stated.go), every server with a host set) | a server tells a change with the new and the old value it captured where it stored them (`contract.Change.Values`); a call or an attribute without them is listed with its reason, and an entry that no longer holds fails |
| **Changes are told in store order** | `paritytest.ChangesFormAChain`, two goroutines on one server: the tables of [`cluster/change_chain_test.go`](https://github.com/thingfabric/go-fabric/blob/main/cluster/change_chain_test.go) and [`cluster/core/change_chain_test.go`](https://github.com/thingfabric/go-fabric/blob/main/cluster/core/change_chain_test.go), a row in a server's own package, and `paritytest.SetIsOneCommit`, which sets each server with a host set back and forth; `TestEveryNotifierIsHeldToAChain` ([`internal/paritytest/onecommit_coverage_test.go`](https://github.com/thingfabric/go-fabric/blob/main/internal/paritytest/onecommit_coverage_test.go)); [`cluster/seam_guard_test.go`](https://github.com/thingfabric/go-fabric/blob/main/cluster/seam_guard_test.go) (offline, the calls in the sources) | each change is from the value the one before it stored, and the last one told is the state; a server with change listeners that no test holds to it is listed with its reason; a collector of a host set is closed; a server with change listeners has `SettleChanges`, which the dispatcher waits on before it answers a peer, and does not embed its `cluster.AttributeChanges` |
| **One time port** | [`clock/noraw_test.go`](https://github.com/thingfabric/go-fabric/blob/main/clock/noraw_test.go), part of `make test` | no production `.go` file outside `clock/`, `examples/`, `script/` and the nested modules (a directory with its own `go.mod`) calls or references `time.Now`, `time.AfterFunc`, `time.NewTimer`, `time.NewTicker`, `time.Sleep`, `time.After`, `time.Tick`, `time.Since` or `time.Until`, and none in a package with a `clock.Clock` in one of its structs calls `context.WithTimeout`, `context.WithDeadline` or their `Cause` forms (`clock.WithTimeout` and its siblings take the clock); every interval runs on a `clock.Clock`, so a test drives matter.js's timings with `clocktest.Fake` (after matter.js `MockTime`) instead of the wall clock. Exceptions are listed in the test with a reason and an exact count: socket read deadlines, the bounds of HTTP requests and of a test site's teardown; an entry that begins with "open:" is a bound still to move. |
| **Pinned examples** | `TestPqcAnnexHCertificatesParityMatterJS` (`controller/attestation`), `TestCertificatesPinnedSetParityMatterJS` (`secure/mattercert`), `TestQrCodeTlvDataPinnedParityMatterJS` (`secure/setup`), `make pinned-examples-check` (needs a matter.js clone in `MATTERJS_DIR`), a step of the `cite-check` job in `.github/workflows/ci.yml` | the ML-DSA attestation certificates, the operational certificate set and the QR code TLV data the tests carry have the shape and the verdicts of the ones matter.js's tests read at the pin; elsewhere the tests skip |
| **Divergence catalogue** | [`notes/parity/by_design.md`](../notes/parity/by_design.md) | every intentional deviation, with rationale and what pins it |
| **Open-gap register** | [`notes/parity/matter_behaviour_findings.md`](../notes/parity/matter_behaviour_findings.md) | known behaviour gaps that are *not* by design, as scoped fix packages |
| **Test-porting register** | [`script/testparity/`](https://github.com/thingfabric/go-fabric/tree/main/script/testparity) (`register.json` against the committed snapshot `matterjs_tests.json`), rendered to [`notes/parity/matterjs_tests.md`](https://github.com/thingfabric/go-fabric/blob/main/notes/parity/matterjs_tests.md); `make testparity-check` and the CI job `testparity` | every `*Test.ts` under matter.js's `packages/general/test`, `packages/model/test`, `packages/node/test`, `packages/nodejs/test`, `packages/protocol/test`, `packages/thread-br-client/test` and `packages/types/test` at the pin (the roots; `packages/matter.js`, `nodejs-ble`, `nodejs-ws`, `testing` and `support/codegen` stay out, each named with its reason on the rendered page) is `ported`, `partial` (naming the `it` cases not covered), a `ported` or `partial` entry's `left` naming each `it` case that will not be ported with its class (an exclusion class, `by-design` with the `by_design.md` entry, or `skip` with the Go subtest) and reason, never also `missing`, `planned` or `excluded` with one of five classes; every Go test an entry names exists; a `ported`, `partial` or `excluded` verdict fails once its matter.js file changes; the number of `planned` files, of `ported` files, of missing `it` cases summed over the `partial` entries and of `left` cases sit exactly on `testparityPlannedRatchet`, `testparityPortedRatchet`, `testparityMissingRatchet` and `testparityLeftRatchet`; every Go test whose body is a `t.Skip("FixMe: …")` is a row of the register's `skips` |

When a parity sweep is genuinely warranted, prefer extending these guards over
producing a throw-away report: a guard catches the *next* regression, a report
catches only today's.

### Regenerating the schema

The extractor (`script/extract-from-matter-js.ts`), its snapshot
(`parity/schema.json`) and the generators live in this repository:
`script/generate_matter_schema.go` writes `schema/` (`clusters.go`,
`devicetypes.go`, the `SchemaSnapshotSHA256` provenance constant and the
other `*_gen.go` tables), `script/clustergen` the cluster definitions under
`cluster/spec/` ([ADR 0013](adr/0013-generated-cluster-definitions.md);
which clusters: `script/clustergen/clusters.go`), `script/devicegen` the
device types under `device/` ([ADR 0018](adr/0018-device-layer-and-node-facade.md);
which: `script/devicegen/devicetypes.go`, every other snapshot device type in
its `excluded` list). All three read one ordered list, a snapshot for each
Matter version the module defines (`script/versioninput`): a package has one
set of Go types for all of them and one complete definition for each, and what
two versions state alike is written once. The versions may not contradict each
other in what a Go type can hold only once — an element of one name with two
ids, a type of two shapes: the generator stops and names both. A payload the
versions read differently has a decoder for each (`decode…AtV1_6`). The snapshot
of 1.7 is `parity/schema.json` with the overlay of `parity/preview` merged in
([the version in preview](chip-datamodel-crosscheck.md#the-version-in-preview)).
A host names it with `surface.Matter17`, and `surface.Versions` states it as a
preview. The generators write the identifiers only it has
to `script/apidiff/preview`, where `make apidiff-check` finds what is no break
(ADR 0039 decision 10). The values of
1.6 are held to digests taken before the definitions were split by version
(`cluster/spec/testdata`, `schema/testdata`, `device/testdata`).

`make generate-matter-schema` does both halves. It builds `packages/model`
at the checkout's HEAD, copies the extractor into the matter.js tree (so its
bare `@matter/model` import resolves), runs it — transpiled by the
checkout's esbuild when node cannot strip TypeScript types — and removes the
copy even on failure; the snapshot is moved into place only on success. Then
it runs the three generators and gofumpt on `schema/`. `MATTERJS_DIR=…`
overrides the checkout at `../matter.js`.

Afterwards, `go test ./schema/... ./node/...`:
`TestMatterSchemaSnapshotHashMatchesEmbedded` fails when the generation half
was skipped, and node's `TestServedClusterRevisionAndFeatureMap` flags every
constructed server whose ClusterRevision or FeatureMap no longer matches the
new snapshot.
`go test ./script/clustergen/...` fails when a committed cluster definition
is stale, and generates and compiles every cluster of the new snapshot;
`go test ./script/devicegen/...` fails when a committed device file is stale
or a new snapshot device type is in neither of its lists.

What holds the two versions apart:

- `cluster/spec`: a definition of 1.7 differs from that of 1.6 where the
  overlay, a fill or a removal names the element, and nowhere else
  (`TestTheNextVersionDiffersWhereItsOverlaySays`); a payload with a decoder for
  each version is read by the presence and the bounds of its own
  (`TestAPayloadOfTwoVersions`).
- `endpoint`: no attribute, command or event that only another version has is
  reachable, whatever server a host brings
  (`TestAForeignElementIsNotReachable`).
- `device` and `fabrictest`: every device type is built at 1.7 and serves that
  version's definitions, and nodes and controllers of both versions are paired
  in all four combinations (`TestTheNextVersionServesItsDefinitions`,
  `TestTheNextVersionOnTheWire`).
- `script/surfacecheck`: the reference daemon has a snapshot at 1.6 and one at
  1.7, so a change says which version it moves.
- `internal/chiptool`: the chip-tool suite, the Go-TH groups and the
  certification families run against the daemon at 1.6 and at 1.7, each held to
  fixtures of its own. The runs at 1.7 are shown and not required while it is a
  preview ([status at 1.7](certifiability.md#status-at-matter-17)).
- `script/aheadcheck`: each cluster and device type the overlay changes is a row
  of the *Ahead of matter.js* register (`TestEveryPartOfThePreviewIsARow`).

`make chipdm-check` ([ADR 0015](adr/0015-chip-data-model-read-at-run-time.md))
compares the whole snapshot with connectedhomeip's `data_model/<version>`
XML — the model the CSA's Python cases judge a device by — read at test time
from the `make chiptool-setup` checkout (CI fetches its own). It fails on a
difference `internal/chipdm/acknowledged.go` does not classify and on an
entry that no longer applies. A new Matter revision also moves
`CHIP_DATA_MODEL_VERSION` in the Makefile; `make chipdm-report` rewrites
[`chip-datamodel-crosscheck.md`](chip-datamodel-crosscheck.md).

### Sweeping a pin bump

Moving `parity/schema.json` to a newer matter.js commit propagates the
schema mechanically; the behaviour that changed between the two pins does
not follow by itself. Every pin bump is therefore followed by a sweep of the
commits in between, the way
[`notes/parity/sweeps/2026-10-f07365a8-85cf6647.md`](../notes/parity/sweeps/2026-10-f07365a8-85cf6647.md)
was made:

1. List the commits, not just the files:
   `git -C ../matter.js log --oneline <old>..<new> -- packages/node/src
   packages/protocol/src packages/types/src`. A commit message carries the
   reason a file diff hides.
2. Read each commit at its pin (`git -C ../matter.js show <commit>`) and give
   it one verdict: (1) not applicable to the roles this module plays
   (device-side responder, commissioner/controller) or to a feature it does
   not have — say which; (2) already matches — cite
   the Go code; (3) go-fabric differs — fix it through the workflow above
   (read, mirror, cite, unit or parity test, CHANGELOG), or, if it is large,
   record a finding in the open-gap register.
3. Commit the table as `notes/parity/sweeps/<yyyy-mm>-<old>-<new>.md`
   (commit, subject, verdict, Go reference / fix commit / finding), and
   re-run every certification family that covers a verdict-3 change.
4. Refresh the test snapshot (`make testparity-snapshot`, against the same
   clone): `make testparity-check` then names every test file upstream added
   or removed and every `ported`, `partial` or `excluded` entry whose file
   changed. Re-check those mappings and exclusions, update their `snapshotSha`, and move
   `testparityPlannedRatchet` with the `planned` count in the same commit.

### The custom clusters

The definitions of vendors' clusters are a host's, and so are their snapshot, the
source it is read from and the lift of that source
([custom clusters](reference/custom-clusters.md)). For a host whose source is
written against matter.js's model, `script/extract-from-matter-js.ts --with <module>`
runs the host's reader with the functions that extract the standard clusters. It
needs a matter.js checkout at the schema pin with its dependencies installed.

## 5. Where the host's own parity obligation begins

This module owns the wire format. A bridge is this module *plus* a host that
projects its own devices onto clusters, and the host half has its own gold
standard — for OpenCCU-Loom, the reference consumer, that is `aiohomematic` on
the CCU side. The two reference layers do not overlap: CCU wire knowledge stays
in aiohomematic, Matter wire knowledge stays in matter.js.

The boundary is the [`contract/`](../contract) package. Everything on this side
of it mirrors matter.js and is covered by §4. Everything on the far side —
which data point becomes which cluster, which device type a product maps to —
is the host's decision and the host's parity contract. A host that gets the
projection wrong produces a device that pairs and then misbehaves, which is
exactly the class of defect §2 is about; it is simply not caught by the guards
listed here.

One asymmetry worth stating: a port of a CCU stack converges, because the
source stands still. The Matter mirror never "finishes" — matter.js HEAD bumps
cluster and device-type revisions, and the wire shape is interop-critical.
Parity here is a permanent discipline, re-verified on every change and whenever
the matter.js pin is advanced.

## 6. The non-negotiable checklist

Before you open a PR:

- [ ] I read the matter.js (and, for wire-truth, chip) source for this
      cluster / behaviour / device-type.
- [ ] My implementation mirrors its defaults, constraints, status codes, and
      order — or the divergence is recorded in `by_design.md` (+ ADR if
      non-trivial).
- [ ] I cited the matter.js / chip `path:line` in the Go code.
- [ ] I added or extended a **behaviour** parity test (a constraint row, a
      command-semantics case, a wire fixture) — not only a schema assertion.
- [ ] The standing guards in §4 are green.

If you cannot check every box, the change is not ready.
