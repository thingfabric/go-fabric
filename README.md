# go-fabric

`go-fabric` is a pure-Go implementation of the Matter protocol, packaged as
a library a host application embeds. On the **device side** it brings the
TLV codec, the Interaction Model, PASE and CASE session establishment, MRP
over IPv6 UDP and TCP, DNS-SD advertisement, the cluster servers a bridge
needs (including the media clusters, the OTA requestor and provider, and
DiagnosticLogs over BDX), and the endpoint assembler that turns a host's own
device list into a Matter topology. The host keeps its device model; this
module owns the wire format and hands back the port contracts (`contract/`)
a device implements to appear as a bridged endpoint. On the **controller
side** (`controller/`, [ADR 0020](./docs/adr/0020-commissioner-and-controller-role.md))
it is a full commissioner: discovery, attestation (with the CSA Distributed
Compliance Ledger, opt-in), NOC issuance, the client interaction and a typed
image of a remote node, bindings and the group sender —
`examples/reference-controller` drives it from the command line. It
implements the Matter specification (currently 1.6.1) and follows
[matter.js](https://github.com/matter-js/matter.js) as its reference
implementation — not a translation of its TypeScript, but its behaviour.
matter.js is our executable specification: where its production-hardened
behaviour departs from the spec text, we follow matter.js and record the
departure; the spec still defines what is mandatory. Cluster IDs, revisions,
attribute IDs, constraints and wire shape are mirrored from matter.js HEAD
rather than transcribed from the specification, and the extracted matter.js
element model ships embedded so parity is a test, not a claim.

## Why go-fabric, and its relation to matter.js

go-fabric is a Go implementation of Matter that follows matter.js as its
reference implementation, and it says so plainly: the data model is
extracted from matter.js and embedded, behaviour is mirrored with a citation
of the matter.js file and function, matter.js's tests are ported, and
several packages are ports of named matter.js files. The architecture, the
public API, the host contract and the concurrency model are this module's
own; no matter.js source file is in the tree. Deliberate differences from
matter.js are recorded in
[`notes/parity/by_design.md`](./notes/parity/by_design.md), known gaps in
[`notes/parity/matter_behaviour_findings.md`](./notes/parity/matter_behaviour_findings.md).

It began in 2026 as the Matter bridge of
[OpenCCU-Loom](https://github.com/SukramJ/openccu-loom), a Go daemon for
Homematic devices, and was extracted into this module in September 2026.
For a Go host it gives matter.js's behaviour in-process, behind a typed API,
in one binary built with `CGO_ENABLED=0`. Apache-2.0 like matter.js, with
matter.js's NOTICE reproduced. The long form, with every source:
[`docs/why-go-fabric.md`](./docs/why-go-fabric.md). If go-fabric is useful
to you, please consider supporting
[matter.js and its contributors](https://github.com/matter-js/matter.js) as
well.

## Status

As of `v0.24.0` (2026-11-22); the starting point of the milestones is [the roadmap's baseline](./docs/roadmap.md#baseline-2026-10-17-v060) of 2026-10-17.

| Area | State |
| --- | --- |
| Matter versions | 1.6 is served completely (1.6.1) and 1.7 as a preview, older versions only as a limit on optional functions; the policy is the current version and its predecessor complete ([ADR 0039](./docs/adr/0039-matter-versions.md)) |
| Device side | all 135 clusters of the matter.js snapshot served, all 91 device types generated ([comparison](./docs/matterjs-comparison.md), [roadmap](./docs/roadmap.md)) |
| Controller side | full commissioner (BLE, Wi-Fi and Thread network steps, keys behind `crypto.Signer`, the embedded DCL snapshot), controller role stages 1–6c, Joint Commissioning after connectedhomeip ([comparison](./docs/matterjs-comparison.md)) |
| BLE | controller: done with [milestone 1](./docs/roadmap.md#milestone-1-the-commissioner-in-the-field) — `ble/bluez` on Linux, `ble/esphome` through ESPHome Bluetooth proxies, `pair --ble`, proven against a matter.js node over virtual controllers; device: `node.Network.BLE` with `ble/bluez` as the GATT peripheral on Linux, commissioned over BLE onto Wi-Fi ([guide](./docs/guides/first-boot-without-network.md), [milestone 7](./docs/roadmap.md#milestone-7-ble-on-the-device-side)); proven by chip-tool under chip's BlueZ and wpa_supplicant mocks (`make chiptool-ble-wifi`) and by the weekly btvirt job in both directions, the hardware test follows |
| Wi-Fi | device: `node.Network.WiFi.Driver` joins the network a commissioner provisions; `wifi/wpasupplicant` is the driver on Linux (wpa_supplicant over D-Bus, a nested module), `examples/ble-wifi-light` the example node with BLE and Wi-Fi ([operations](./docs/guides/operations.md#wi-fi-provisioning), [milestone 7](./docs/roadmap.md#milestone-7-ble-on-the-device-side)) |
| Thread | a Thread Border Router over an OTBR and ThreadNetworkDirectory on the device side ([guide](./docs/guides/thread-border-router.md)); the commissioner provisions datasets; no Thread radio ([comparison](./docs/matterjs-comparison.md)) |
| ICD | shipped with [milestone 5](./docs/roadmap.md#milestone-5-icd-and-the-controller-remainder): the device side (`node.Config.ICD`, Check-In) and the controller's ICD client ([guide](./docs/guides/icd.md)) |
| Certification | not pursued; certifiability is a goal ([certifiability](./docs/certifiability.md)) |
| Verified ecosystems | Apple Home, Home Assistant; Google Home and Alexa pending ([roadmap](./docs/roadmap.md#baseline-2026-10-17-v060)) |

## Not certified

This is an independent open-source implementation. It has **no certification** from the Connectivity
Standards Alliance and is not a project of the Alliance. No warranty or assurance is made about rights that may be required
to implement it. Using it does not certify anything: it does not assure
compliance with the Matter specification, and it does not convey any right to
describe a device, product or service built with it as Matter compliant,
certified or similar. Certification requires membership in the Alliance and
compliance with Alliance policy; so does any use of Alliance trademarks and
logos. See [`licenses/NOTICE-matter.js.txt`](./licenses/NOTICE-matter.js.txt),
reproduced from matter.js, which states the same terms for matter.js, the
reference implementation this module follows.

### Why "Matter" is not in the name

"Matter" and the Matter logo are trademarks of the Connectivity Standards
Alliance. Their use — in a product, project or repository name as much as
on a device — is reserved to Alliance members and certified products under
the *Connectivity Standards Alliance Trademark and Logo Usage Guidelines
and Terms* (<https://csa-iot.org/resources/governing-documents/>; the
terms are restated in [`licenses/NOTICE-matter.js.txt`](./licenses/NOTICE-matter.js.txt):
"Only the Alliance and its members may use Alliance trademarks and logos,
including, without limitation, the Matter trademarks and logos"). This
project is neither, so the mark is not part of its name or of the names of
the repositories built on it (`go-ha2fabric`, `go-hamapping`); the word
appears only descriptively — a library that implements the Matter
specification, a bridge for Matter controllers — and never to suggest
certification or endorsement. The name `go-fabric` is the specification's
own term for a commissioned network of nodes.

Certification is not pursued by this project. Certifiability is a goal: the
module is meant to let a product built on it pass certification, and the CSA
certification test families run against the reference daemon to hold it
there. What passes, what does not and why, and what a product owner must
supply that a library cannot is in
[`docs/certifiability.md`](./docs/certifiability.md)
([ADR 0011](./docs/adr/0011-certifiability-is-a-goal.md)).

## Documentation

The site (rendered from `docs/`) is at
<https://docs.thingfabric.dev/>; the API reference is
[pkg.go.dev](https://pkg.go.dev/thingfabric.dev/go-fabric).

| | |
| --- | --- |
| [`docs/index.md`](./docs/index.md) | Where to start, by role: embedding the device side, driving the controller, evaluating the architecture. |
| [`docs/architecture.md`](./docs/architecture.md) | The two roles, the layers, the request path, the package map and the scope boundaries that are decisions rather than backlog. |
| [`docs/getting-started/`](./docs/getting-started) | A minimal device host and a minimal controller, each a compiling example. |
| [`docs/guides/host-view.md`](./docs/guides/host-view.md) | A bridge as a host writes it — two declared devices, the change's origin, the device's lifecycle — every line explained. |
| [`docs/guides/`](./docs/guides) | Host ports, concurrency, persistence. |
| [`docs/security.md`](./docs/security.md) | The security model of both roles. |
| [`docs/matterjs-comparison.md`](./docs/matterjs-comparison.md) | Feature-by-feature against matter.js, with a verdict on whether each gap is worth closing here. |
| [`docs/certifiability.md`](./docs/certifiability.md) | What the CSA certification families say about this module, family by family. |
| [`docs/matter-parity-contract.md`](./docs/matter-parity-contract.md) | What parity means and which standing guards enforce it. Read before your first change. |
| [`docs/matter-ecosystem-observations.md`](./docs/matter-ecosystem-observations.md) | What is known of how Apple Home, Google Home, Alexa and others behave: observed here, inherited from matter.js or reported, each with its evidence. |
| [`docs/adr/`](./docs/adr) | Architecture decision records. |
| [`notes/parity/by_design.md`](./notes/parity/by_design.md) | The catalogue of intentional divergences from matter.js. |
| [`notes/parity/matter_behaviour_findings.md`](./notes/parity/matter_behaviour_findings.md) | Known behaviour gaps that are *not* intentional, as scoped fix packages. |

## Examples

[`examples/reference-bridge`](./examples/reference-bridge) is the reference
daemon: a bridge on this module, the binary the chip-tool suite runs
against. [`examples/reference-controller`](./examples/reference-controller)
is the controller role as a command-line tool — pair a node by its QR or
manual code, read, write, invoke, subscribe, provision groups and bindings,
serve an OTA image — with its fabric kept in one SQLite file; its
[README](./examples/reference-controller/README.md) lists every command.

## API stability

The module carries its own SemVer lane, independent of any host that embeds
it.

### What "public API" means here

**Every exported identifier outside `internal/` is public API.** The module
already draws that line for itself: `internal/` holds three kinds of
package, and Go makes all of them unimportable from outside — the one-way
seams through which the facade, the test-support packages, the reference
programs and the module's own tests reach package internals (`attestseam`, `bridgeseam`,
`controllerseam`, `coreseam`, `dclseam`, `deviceseam`, `exchangeseam`, `facadeseam`, `fabrictestseam`,
`interactionseam`, `nodeseam`, `onoffseam`, `sealseam`, `sessionseam`, `storeseam`, `subscriptionseam`, `surfaceseam`, `versionseam`, `vocabseam`, `wrapseam`, `inflight`, `clockvar`; each in one of
two forms, a resolver or a function variable its owner installs once,
[ADR 0035](./docs/adr/0035-module-private-seams.md)); shared
internals behind them (`serialqueue`, `observe`, `ordered`, `changetx`, `moved`, `outbox`, `opqueue`, `forward`, `netwatch`, `netiface`, `memnet`, `atomicfile`, `valuejson`, `attestids`, `attestcert`, `reportchunk`, `valueenc`, `aclsubject`, `caseauth`, `deepcopy`, `commissionbound`, `idvalue`, `sessionturn`, `destguard`, `dclcert`, `revocation`, `dclfetch`, `specbase`, `serverlife`, `portbind`, `udperr`, `udpserve`, `loglimit`, `der`, `pairsignal`, `thobserve`, `diagrecord`, `redact`, `hostcall`, `logattrs`, `tracing`, `metriclabel`, `readpass`, `aclrule`, `keysetrule`, `restticker`, `writetx`, `schemaddl`, `versiondef`, `timedstate`);
and test support (`paritytest`, `failsafetest`, `storeimage`, `smalldisk`, `changetest`, `versiontest`, `canonical`, `tracing/tracetest`, `chipdm`, the chip-tool suite `chiptool`). One
package tree keeps an `internal/` of its own: `controller/internal/` holds
the controller's update manager, the seam to the value package it
serves, the time service's schedule (`controller/internal/timekeeper`), the round over the nodes it
shares with `controller/refresh` (`controller/internal/nodecycle`), and the seam through which the controller's packages' tests load
a client node without a registry (`controller/internal/clientseam`),
which only the controller's packages can import. Nothing else is private by convention, so nothing
else may be changed as if it were.

Depend freely on `bdx/`, `binding/`, `bridge/`, `client/…`, `clock/`, `cluster/…`,
`contract/`, `controller/…`, `datatype/`, `dcl/`, `device/`, `diag/`, `diagevent/`, `diagreport/`,
`eligibility/`, `endpoint/` (including `endpoint/sqlitestore`), `groups/`,
`icd/`, `im/`, `im/subscription`, `logring/`, `mdns/`, `node/`,
`parity/`, `schema/`, `secure/…`, `store/`, `surface/`, `thread/`, `tlv/` and `transport/…`. The
device layer `device/` and the node facade `node/` are public API since
`v0.3.0`; that release freezes nothing, and the `v1.0.0` freeze is still
ahead.

`bridge/bridgetest`, `endpoint/endpointtest`, `controller/ble/bletest`,
`clock/clocktest`, `surface/surfacetest`, `store/storetest` and `fabrictest` are public API on the same terms as the
rest, not a lower tier. They exist for the reason
`net/http/httptest` exists — a consumer's tests need to place a bridge in a
state the production API is not shaped to reach — and a consumer's test suite
is as expensive to break as its production code.

Three things outside `internal/` are still not API. `conformance/` is this
module's own suite, shaped for the tests in this repository rather than for a
consumer -- one of its three exported identifiers takes a `*testing.T`, and the
other two exist to serve it. `examples/reference-bridge`,
`examples/reference-controller` and everything under `script/` are programs
and the packages that serve them (`examples/reference-controller/cli`, the
guards and generators' own packages under `script/`) — runnable, not a
library. Copy from them; do not build against them. One program among them is
for hosts, `script/clustergen` with `-custom`: its arguments and the snapshot it
reads ([custom clusters](docs/reference/custom-clusters.md)) change only with an
entry in the CHANGELOG, its Go packages stay internal.

One value-level caveat on `parity/` and `schema/`: their Go surface is
covered by everything below, but the data behind it is a matter.js HEAD
extract. Cluster revisions, attribute IDs and constraint values move when
upstream corrects them. That is a behaviour change, not a signature change,
and it is announced the same way — see the exception under
[Pre-1.0](#pre-10).

### The deprecation window

An identifier on its way out is marked, kept working, and only then removed.

1. **Marked.** Its doc comment gains a paragraph beginning `Deprecated: `,
   naming the replacement and the release the removal becomes permissible in.
   That exact prefix is what `gopls`, `staticcheck` (SA1019) and the Go
   documentation renderer key on, so a consumer sees it in an editor without
   reading a changelog.
2. **Kept.** A deprecated identifier keeps its exact behaviour for the whole
   window. It is not degraded, does not start logging, and does not become a
   no-op. A rename lands the new name first and leaves the old one delegating
   to it.
3. **Removed** no earlier than the **second minor release after the one that
   marked it**. Deprecated in `v0.4.0` means removable in `v0.6.0`, not
   before. Consumers who upgrade minor-by-minor therefore see at least one
   release in which their code still compiles and the warning is already
   visible.

**Suspended until `v1.0.0`**. The module is pre-1.0 and its known consumers
are migrated with it, so an old name is not carried forward: a replaced
identifier is removed in the release that replaces it, with no deprecated
alias in between. The break is announced under `### Removed` or `### Changed`
with its migration, and the four known consumers are migrated in the same
wave. A cleanup wave removes every identifier still marked `Deprecated:`. The
window above applies again from `v1.0.0`. History: suspended from 2026-10-21
while the reference consumer was the only one, in force from 2026-11-18.

Currently deprecated: nothing. The cleanup wave of issue 682 removed every
identifier that was marked `Deprecated:`, each listed with its migration
under `### Removed` in [`CHANGELOG.md`](./CHANGELOG.md); under the pre-1.0
policy above no identifier is marked again before `v1.0.0`. The table stays
for the window that applies from then, each row with its replacement and the
release its removal becomes permissible in:

| Deprecated | Replacement | Removable in |
| --- | --- | --- |

A patch release (`v0.x.y`) never removes or renames a public identifier and
never changes a signature. Deprecations may be *marked* in a patch release;
they are only ever *acted on* in a minor one.

### Pre-1.0

The module is at `v0`; `v0.1.0` is its first tag. Before it, `main` was the
only consumable version and could break in any commit, which is why consumers
tracked a pseudo-version. `main` is still consumable the same way — see
`CONTRIBUTING.md` — but a tagged version is what a consumer should pin.

SemVer permits a `v0` module to break on any minor bump, and until `v1.0.0`
this module uses that permission: a breaking change is a minor bump, never a
patch, and lands without a deprecated alias, announced in the changelog with
its migration. The API is cleaned before it is frozen at `v1.0.0`, from
which the window above applies.

`v0.3.0` is the first release to act on the window: it removes the
identifiers `v0.2.0` marked for removal in it, each listed with its
replacement under `### Removed` in the [`v0.3.0` release](https://github.com/thingfabric/go-fabric/releases/tag/v0.3.0).

Two changes bypass the window, and both are named as such in their entry:

- **A matter.js parity correction.** matter.js HEAD is the gold standard for
  every cluster ID, revision, attribute ID and wire shape in this module.
  When upstream corrects one, this module follows it in the next release
  without a window. Holding a value stable *because it is stable* would mean
  knowingly shipping a wrong one, and the failure it produces is a silent
  pairing abort in a controller nobody can attach a debugger to.
- **A security fix that cannot be made without an API change.** It ships in
  the next release, marked `### Security`.

What `v0` does *not* excuse: an unannounced break. Every one of these lands
in the changelog before a consumer meets it.

### How a consumer learns about a break

[`CHANGELOG.md`](./CHANGELOG.md) is the single place. It follows
[Keep a Changelog](https://keepachangelog.com/en/1.1.0/), so the headings
already carry the meaning:

- `### Deprecated` — the release that marks an identifier. The entry gives
  the full import path and name, the replacement, and the earliest release
  the removal may happen in.
- `### Removed` — the release that removes it. The entry repeats the
  replacement, so a consumer who skipped the deprecation release still finds
  it here rather than in a diff.
- `### Changed` — behaviour that moved under an unchanged signature. A parity
  correction lands here and says which matter.js element changed.
- `### Security` — a fix that forced an API change out of band.

A release note carries, for the version it names: every entry from those four
headings, and an explicit statement of whether upgrading requires a source
change. "No source change required" is a claim worth making when it is true,
because it is the only sentence most consumers need to read.

The rule behind all of the above: **a break that appears only in a commit
message, a doc comment or a diff has not been announced.** If it is not in
the changelog, it does not ship.

A release pull request (head branch `release/*`) is also the gate of the
certification run: it runs every chip-tool job and certification family the
nightly run does — the `long` group, whose one case waits 3 h 10 min, by its
result on the base commit when the pull request changes documentation only —
checks that the nested modules build against the versions
they require, and cannot merge with one of them red. A release pull request in
release shape — documentation (the header check's `spectext.tsv` and
`specread.tsv` count as such) plus, in the nested modules' and the examples'
`go.mod`, only `require` lines of `thingfabric.dev/go-fabric…` modules that the
same `go.mod` replaces with a local path — builds nothing its base commit did
not, so it takes every chip-tool job's and family group's result from a
nightly or dispatched run on the base commit and runs the nested modules'
check and `ci.yml` itself
([Certifiability](https://github.com/thingfabric/go-fabric/blob/main/docs/certifiability.md#how-the-status-is-produced)).

A guard holds the rule: `make apidiff` compares every public package with
the last release tag (`golang.org/x/exp/cmd/apidiff`, a tool dependency of
the module) and prints the incompatible changes, and `make apidiff-check`,
a CI job, fails when one of them is not named under `[Unreleased]` in
`CHANGELOG.md` (`### Changed`, `### Removed` or `### Deprecated`).

## Licence

Apache License 2.0 — see [`LICENSE`](./LICENSE) and [`NOTICE`](./NOTICE)
([ADR 0023](./docs/adr/0023-apache-2-and-the-cla.md): the same licence as
matter.js and connectedhomeip, with their patent grant; `v0.4.0` and earlier
were released under MIT and stay so, except that what they contain from
matter.js — the extracted data model and the code mirrored from it — stays
under matter.js's Apache-2.0 licence and its NOTICE, which those versions
carried too). Parts are ported from connectedhomeip and matterjs-server,
both Apache-2.0. Upstream notices and the dependency licences are recorded in
[`THIRD-PARTY-NOTICES.md`](./THIRD-PARTY-NOTICES.md). Contributions need
the contributor licence agreement in [`CLA.md`](./CLA.md), agreed once per
account in the first pull request. The use of AI tools when
contributing is governed by [`AI_POLICY.md`](./AI_POLICY.md).
