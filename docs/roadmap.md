# Roadmap

Set by the owner on 2026-10-17, at `v0.6.0`, after the module's node had
been paired and driven by Apple Home and by Home Assistant's Matter server
(both on the reference bridge and OpenCCU-Loom). This page is the one place
where the order of the remaining work is written down: what each milestone
contains, roughly how it is phased, what it is worth and to whom, and when
it counts as closed. The detail of a phase lives in its own document,
written when the phase is next (see [How a phase is planned](#how-a-phase-is-planned)).

## The goal

**Complete Matter 1.6.1, wherever matter.js implements it.** matter.js is
the gold standard ([`AGENTS.md`](https://github.com/thingfabric/go-fabric/blob/main/AGENTS.md));
the measure of "complete" is therefore its HEAD, not the specification
text: every cluster, device type, protocol feature and behaviour matter.js
has, this module has — semantically, with the same defaults, the same
constraints and the same wire shape — and nothing it lacks is invented here
unless a connectedhomeip reference exists, as the parity contract already
allows (DiagnosticLogs, FanControl coupling). A generated matter.js stub
counts as an implementation: it is served here by the generated default
server ([ADR 0017](./adr/0017-generated-default-cluster-server.md)), which
is exactly as much as matter.js offers for it.

**Beyond the standard: the embedding layer.** matter.js is the gold
standard; this module is meant to be the diamond one — not a larger
protocol surface, but a smaller distance between a host's device model and
a paired, working Matter node. The consumers that set that bar:

| Consumer | State | What it needs from this module |
| --- | --- | --- |
| [OpenCCU-Loom](https://github.com/SukramJ/openccu-loom) | in production; imports 32 packages of this module in its product code (45 with tests) at its `v0.6.0` pin; the target after milestone 4 is the facade plus the cluster packages of the servers it customises ([concept v6](https://github.com/thingfabric/go-fabric/blob/main/docs/history/concept-v6-embedding-layer.md), decision 0.4) | a complete `node/` + `device/` + `contract/` surface so that a bridge needs nothing below it; depth in the clusters HomeMatic devices map to (Switch, Thermostat, DoorLock, WindowCovering) |
| [go-ha2fabric](https://github.com/SukramJ/go-ha2fabric) (Home Assistant entities as a bridge for Matter controllers) | released: `v0.14.1` (2026-12-16) on go-fabric `v0.41.1`, read at its commit `b741edf`; a daemon and a Home Assistant add-on that embed this module in process rather than talk to `go-fabric-server` (the owner's decision of the evening of 2026-10-24, after its `CONCEPT.md` of the same day, wave CF); concept v8 wave H2 shipped it as `v0.1.0` (2026-10-25) | the `node` facade and the device kit in process; the node pages of go-fabric-ui; the mapping table of go-hamapping |
| the `go-*2mqtt` family (daikin, homeconnect, mtec, unifi, zendure) via [go-hamapping](https://github.com/SukramJ/go-hamapping) (`go-hamqtt`'s Home-Assistant vocabulary → the device kit's declarations; lives outside this module, so `contract/` stays stdlib-only) | released: `v0.16.0` (2026-12-15), read at its commit `d2fcceb`; go-ha2fabric imports it; concept v8 wave H1 shipped it as `v0.1.0` (2026-10-25) after its `CONCEPT.md` of 2026-10-24 (wave CF); go-zendure2mqtt embeds the kit directly in the phase-22 cookbook (wave CE) | the declarative device kit, the in-process test pair; energy and appliance device types, which already exist |
| `examples/reference-controller` and a host acting as commissioner | shipped, controller stages 1–6b | the field features (milestone 1), ICD peers and the rest of OTA push (milestone 5) |

Priority follows from that table: a feature a consumer uses comes before
one none uses, and both come before completeness for its own sake.

## How to read this page

- A **milestone** closes a topic area completely; it is not a sprint. One
  minor version per milestone (`v0.7.0` is milestone 1), patch versions for
  the waves inside it. The `v1.0.0` cut is the owner's call and is not
  scheduled here; the `0.x` series continues until then, and the freeze of
  `device/`, `node/` and `controller/` stays bound to that cut.
- **Phases** continue the numbering of the concepts (concept v3 ends at
  phase 13). A phase is one to three implementation waves, one pull request
  per wave ([the working rules in the handover](https://github.com/thingfabric/go-fabric/blob/main/notes/handover.md#4-how-the-work-is-done-rules-that-are-not-in-claudemd)).
- **Definition of done** is the same three pillars for every milestone, and
  a milestone is not closed while one is missing:
    1. the chip certification families the milestone names run green in
       the harness (`make chiptool-families`), or are classified in
       [`certifiability.md`](./certifiability.md);
    2. the matter.js test files the milestone names are ported as Go tests
       and recorded in the test-porting register with its ratchet
       (milestone 2 creates both);
    3. the rows of [`matterjs-comparison.md`](./matterjs-comparison.md)
       the milestone names move to ✅, or the gap moves to
       [`by_design.md`](https://github.com/thingfabric/go-fabric/blob/main/notes/parity/by_design.md)
       with its reasoning.
- **Every milestone opens with a pin check.** matter.js HEAD moves while a
  milestone runs (the checkout is 52 commits past the pin `0ceb202d`
  today); the first wave of each milestone lifts the pin, classifies the
  snapshot diff and regenerates, as concept v2 phase 6 did. A fact about
  matter.js quoted in this page is at the pin named in the milestone.

## Baseline (2026-10-17, `v0.6.0`)

- 118 of the snapshot's 135 clusters served, 79 of its 91 device types
  generated; the matter.js servers with hand-written logic number 25
  (≥150 lines) and their depth here varies from a full port (ColorControl,
  LevelControl, WindowCovering, OnOff, OTA) to none (Switch: the generated
  definition and the wire type only, against `SwitchServer.ts` 486 lines
  and a 3 527-line test).
- Controller role stages 1–6b landed; Joint Fabric (6c) deferred by
  decision ([ADR 0020](./adr/0020-commissioner-and-controller-role.md)).
- Concept v3 phases 11–13 open: `crypto.Signer`, window-open from the
  reference controller, the DCL snapshot and BLE commissioning
  ([ADR 0024](./adr/0024-ble-commissioning-in-the-controller.md)) — none
  of it in the tree yet.
- Verified ecosystems: Apple Home, Home Assistant (owner, 2026-10-17);
  Google Home and Alexa await the owner at the device
  ([ecosystem observations](./matter-ecosystem-observations.md)).
- matter.js's own tests, the proof for devices nobody has on the bench:
  209 `*Test.ts` under `packages/node/test` (54 of them behaviour tests
  in 36 cluster directories, 49 node-level), 114 under
  `packages/protocol/test`, 68 certification cases under
  `support/chip-testing/test/cert`. None of them is ported as such; the
  module's parity tests were written from the servers, not from these
  files.

## Milestones

| # | Milestone | Version | Phases | Value, in one line |
| --- | --- | --- | --- | --- |
| 1 | [The commissioner in the field](#milestone-1-the-commissioner-in-the-field) | `v0.7.0` | 11–13 | a boxed Wi-Fi or Thread product is commissioned by this module and handed on to Apple Home |
| 2 | [The test foundation](#milestone-2-the-test-foundation) | `v0.8.0` | 14–16 | every later milestone is proved against matter.js's own tests; consumers test their bridge without hardware |
| 3 | [Behaviour depth](#milestone-3-behaviour-depth) | `v0.9.0` | 17–19 | the 25 matter.js servers with logic are ported line for line — remotes, thermostats, locks behave as the ecosystems expect |
| 4 | [The embedding layer](#milestone-4-the-embedding-layer) | `v0.11.0` | 20–22 | a bridge is `node/` + `device/` + `contract/`; a new consumer is a day's work, not a port |
| 5 | [ICD and the controller remainder](#milestone-5-icd-and-the-controller-remainder) | `v0.12.0` (23–24), `v0.13.0` (25) | 23–25 | battery devices stay reachable; the controller pushes firmware and uses TCP |
| 6 | [Completeness](#milestone-6-completeness) | `v0.14.0` | 26–27 | 135/135 clusters, 91/91 device types, every matter.js row of the comparison closed |
| 7 | [BLE on the device side](#milestone-7-ble-on-the-device-side) | `v0.22.0` | 28 | a node of this module without a network is commissioned over BLE, as matter.js's `nodejs-ble` node is |
| 8 | [Proof](#milestone-8-proof) | `v0.17.0` | 29–35 | what is automatable runs: the 68 certification cases matter.js automated, the four defects, 644 more matter.js cases, the families without a run, no sleep-driven test |
| 9 | [View](#milestone-9-view) | go-fabric-ui `0.4.0`, contract `0.3.0`/`0.3.1` (U3a/U3b); go-fabric-ui `0.5.0`, contract `0.4.0` (U4) | U3–U5 | topology, live device details and an operator's diagnostics in the UI, from data the module already has |
| 10 | [The rest of the standard](#milestone-10-the-rest-of-the-standard) | `v0.18.0` | 36–40 | the features matter.js serves and we refuse; the consumer features after chip; the 1.7 pin when matter.js moves |

Milestones 8–10 are [concept v13](https://github.com/thingfabric/go-fabric/blob/main/docs/concept-v13-roadmap-extension.md)
(2026-11-02, German while current); the owner's order of the same day is
**8 → 10 → 9 → 7**: the proof first, the feature remainder on that base,
the UI with its contract, the BLE device side last.

Milestones 2 and 3 are the owner's order of 2026-10-17: the test
foundation first, because milestones 3–7 are proved on it; the behaviour
depth before the embedding layer, so that the API frozen in milestone 4 has
seen what Switch, Thermostat and ICD need from it.

### Milestone 1: The commissioner in the field

**Detail:** [concept v3](https://github.com/thingfabric/go-fabric/blob/main/docs/history/concept-v3-commissioner-in-the-field.md) (German, in the history since the milestone closed) and
[ADR 0024](./adr/0024-ble-commissioning-in-the-controller.md).

| Phase | Content | Proof |
| --- | --- | --- |
| 11 | `crypto.Signer` behind the controller CA; window-open from the reference controller (multi-admin from our side); the embedded DCL snapshot with modes dev / prod / none; the status table in the README | in-repo tests; the hand-over to Apple Home in the manual test plan |
| 12 | BTP (`transport/btp`), `controller/ble`, the network steps of the commissioning flow (Wi-Fi credentials, Thread operational dataset, `ConnectNetwork`), a simulated Wi-Fi driver in the reference daemon; **the decision where the Thread dataset comes from** (operator-supplied, or the Thread border-router client of milestone 5) | BTP vectors against `BtpSessionHandlerTest.ts` (1 526 lines) and `BtpCodecTest.ts`; network steps against the daemon |
| 13 | the sub-module `ble/bluez`, `pair --ble`, the `btvirt` job with chip's all-clusters-app | BLE end to end, virtual; a real device in the test plan |

**Value.** A commissioner that only reaches devices already on the network
is a laboratory tool. After this milestone a host built on this module
commissions a boxed product and hands it on. Consumers: the reference
controller, a loom installation acting as commissioner.

**Done when.** The comparison rows BLE/BTP and DCL move to ✅ for the
controller role; `TC-DD` and `TC-SC` BLE cases are classified; the
`btvirt` job passes.

**Status 2026-10-18.** Done, released as `v0.7.0`: phases 11–13 landed
(pull requests 143, 144, 147, 149); the `ble-virtual` job is green against a
matter.js node (ADR 0024 §5 as amended); the BLE and Thread cases of DD and
SC are classified out of scope for the device side
([certifiability](./certifiability.md)). The field proof with a boxed
product is the owner's manual test plan.

### Milestone 2: The test foundation

**Detail:** [concept v4](https://github.com/thingfabric/go-fabric/blob/main/docs/history/concept-v4-test-foundation.md) (German), written 2026-10-18 when the milestone opened, in the history since it closed.

**Status 2026-10-18.** Phase 14 done, released as `v0.7.1` (pull requests 151–154): pin `862ad75f`, the upstream fixes classified, the test-porting register (134 `planned` on its ratchet) and the citation guard (266 drifts on its ratchet) in CI. Phase 15 done, released as `v0.7.2` (pull requests 157, 158, 160): every time source of the module behind `clock.Clock`, `clocktest.Fake` after `MockTime` and the no-raw-time guard; the public `fabrictest` package — in-process devices and controllers on an in-memory network and one clock, after `MockSite` — with the controller's own tests on it and the testing-in-process guide. Phase 16, first wave (brief BH, pull request 164), released as `v0.7.3`: the port of `packages/protocol/test` — 987 cases in Go, every missing case with its reason, 13 files `planned` with an `until`, the fixes the ports found and the X.520 DN gap registered first among eighteen findings; the second wave (brief BI, pull request 168), released as `v0.8.0`: the port of `packages/node/test/node` onto `fabrictest` — device side and controller side, every missing case with its reason, 69 files `planned` on the ratchet (the four node files left with `until M5 phase 25`), 22 fixes the ports found, the controller's `Restart`/`CommissionNode`/`Discover` in `fabrictest`. **Milestone 2 is closed with `v0.8.0` (2026-10-19).**

| Phase | Content | Proof |
| --- | --- | --- |
| 14 | pin lift to matter.js HEAD (snapshot diff classified, generators, citations re-checked, `chipdm-check` green); the **test-porting register** `notes/parity/matterjs_tests.md`: every `*Test.ts` under `packages/node/test` and `packages/protocol/test` mapped to the Go test(s) that port it or to a classified exclusion (controller-only at this stage, JS-runtime-only, Joint Fabric), with a ratchet guard like `reachability-check` | the guard fails when a matter.js test file is unmapped |
| 15 | the public test package (working name `fabrictest`, next to `bridgetest` and `endpointtest`): an in-process node, an in-process controller, the commissioned pair (`MockSite.addCommissionedPair`), a fake clock injected through one `Clock` port instead of the five ad-hoc fakes in the tree today (`MockTime`: `advance`, `resolve`, `yield`), the wire-path helpers (`interaction.read/write/invoke/subscribe` of `node-helpers.ts`) | the module's own suites run on it; the concurrency guide names it |
| 16 | the protocol ports: `packages/protocol/test` (114 files — MRP, MessageExchange, MessageReceptionState, SessionManager, SecureSession, PASE/CASE pairing, MessageCodec, Certificates, DeviceAttestationValidator, Bdx, TcpChannel, Mdns*, FailsafeContext …) and the node-level suite `packages/node/test/node` (49 files — the Attribute/Command/Event response tests, the commissioning tests, ServerSubscription) as Go tests against this stack | register at 100 % for the two trees, behaviour tests excepted (milestone 3) |

**Value.** The owner's premise: the bench will never hold every device, so
the proof has to come from matter.js's tests — which encode the ecosystem
fixes matter.js collected. The package of phase 15 is also the first piece
of the embedding layer: a consumer (loom, the HA bridge, a 2mqtt daemon)
tests its own device mapping against an in-process controller, with no
chip-tool and no radio. Consumers: every one.

**Done when.** The register exists, the guard holds, phases 15–16 are at
100 %, and the per-package coverage floors did not drop.

### Milestone 3: Behaviour depth

The 25 matter.js servers with hand-written logic, each audited against its
Go counterpart with the matter.js test file ported as the proof. Grouped
by the surface they serve; the figures are matter.js lines of server / of
test.

**Detail:** [concept v5](https://github.com/thingfabric/go-fabric/blob/main/docs/history/concept-v5-behaviour-depth.md) (German), written 2026-10-19 when the milestone opened, in the history since it closed.

| Phase | Content | Proof |
| --- | --- | --- |
| 17 | **the device surface loom and the HA bridge map to:** Switch — a real server (486 / 3 527: the multi-press and long-press state machine, `SwitchServer.ts`), Thermostat — presets, schedules, atomic writes (1 790 / 1 776 in six files), DoorLock (1 628 / 1 946), WindowCovering (654 / 145), OnOff (343 / 352), LevelControl (875 / 944), ColorControl (2 046 / 610), Identify (156 / 187), ServiceArea (300 / 234) | SWTCH, TSTAT, DRLK, WNCV, OO, LVL, CC, I families green; the nine test files ported |
| 18 | **the system set:** Descriptor (303 / 685), GeneralDiagnostics (631 / 235), AccessControl (775 / 619), OperationalCredentials (632 / 360), GroupKeyManagement (618 / 209), Groups (232 / 100), Groupcast (938 / 2 243), Binding (214 / 2 455), BasicInformation (213 / 214), GeneralCommissioning (285), AdministratorCommissioning (267), ScenesManagement (1 109 / 99) | ACL, ACE, DESC, DGGEN, OPCREDS, GRPKEY, G, S, BIND, BINFO, CGEN, CADMIN green; the test files ported |
| 19 | **OTA and the remaining behaviour tests:** OTA requestor and provider (1 436 + 697 / 2 819 + utils), and the behaviour tests of the generated servers (boolean-state, fan-control, measurement, occupancy-sensing, power-source, hepa-filter-monitoring, concentration-measurement, energy-evse-mode, rvc-operational-state, commodity-tariff, thermostat-user-interface-configuration, time-format-localization, unit-localization, window-covering) | SU green; the register at 100 % for `packages/node/test/behaviors`: no `planned` left there, every `missing` with its reason (js-runtime-only, a `by_design` entry, or `until` M4/M5 with a findings entry) — owner decision 19.4, [concept v5](https://github.com/thingfabric/go-fabric/blob/main/docs/history/concept-v5-behaviour-depth.md) Teil F |

**Value.** This is where the ecosystems judge a bridge: a HomeMatic remote
that double-clicks, a thermostat whose presets Apple Home writes
atomically, a KeyMatic that reports its lock state the way `DoorLockServer`
does. Consumers: loom (switches, thermostats, locks, covers), the HA bridge
(the same surface from the Home Assistant side).

**Done when.** The behaviour-test register is at 100 %, the named
families are green, and no ◐ remains in the comparison's cluster section
for a cluster with a hand-written matter.js server.

**Status 2026-10-19.** Phase 17 planned: [concept v5](https://github.com/thingfabric/go-fabric/blob/main/docs/history/concept-v5-behaviour-depth.md) (German) with the owner's decisions 0.1–0.4 — a real Switch server after `SwitchServer.ts` beside the host-gesture path, the full Thermostat (presets, atomic writes, occupancy) and DoorLock (users, credentials, schedules) scope as selectable features, four waves in two parallel pairs (BJ ∥ BK, BL ∥ BM) as `v0.8.1`–`v0.8.4`, starting after `v0.8.0`. Phase 17a (brief BJ, pull request 170) released as `v0.8.1`: the behaviour-test ports of OnOff, LevelControl, ColorControl, Identify, WindowCovering and ServiceArea — 66 of 76 cases, three fixes the ports found (window-covering enum conformance at construction, the level-control quiesce, the colour-temperature coupling floor), `fabrictest.Endpoint`; Phase 17b (brief BK, pull request 171) released as `v0.8.2`: `cluster/switch`, the port of `SwitchServer.ts` with matter.js's position input beside the kept gesture path, the reference daemon's button on positions, SwitchServerTest.ts 69 of 69 cases, TC-SWTCH-2.5 passing; Phase 17c (brief BL, pull request 175) released as `v0.8.3`: the Thermostat's Presets, atomic writes and Occupancy after `ThermostatServer.ts`, `AtomicWriteHandler.ts` and `AtomicWriteState.ts`, the seven thermostat test files 70 of 82 cases, presets persisted on the store (migration v5), KeypadLockout persistence, the reference daemon's thermostat in the shape of matter.js's CHIP test instance with TC-TSTAT-4.2 passing; Phase 17d (brief BM, pull request 176) released as `v0.8.4`: the DoorLock server after `DoorLockServer.ts`, `LockAuth.ts` and `LockSchedule.ts` with every feature selectable (PIN, RID, FGP, COTA, USR, WDSCH, YDSCH, HDSCH, DPS, UBOLT), users, credentials and schedules persisted on the store (migration v6, credential data encrypted at rest), the DRLK families against the reference daemon's lock. Phase 17 is complete. Phase 18 planned: [concept v5](https://github.com/thingfabric/go-fabric/blob/main/docs/history/concept-v5-behaviour-depth.md) Teil E with the owner's decisions 18.1–18.3 — Opus implements all four waves, Fable reads every cited fix line of the security servers against the pin before the merge; `AccessControlCustomExtensionTest.ts` deferred to milestone 4; four sequential waves `v0.8.5`–`v0.8.8` (18a Descriptor, GeneralDiagnostics, BasicInformation, Groups, ScenesManagement and the protocol group tests; 18b AccessControl, OperationalCredentials, GroupKeyManagement and the system commissioning tests; 18c Groupcast; 18d Binding); Phase 18a (brief BN, pull request 182) released as `v0.8.5`: the ports of Descriptor, GeneralDiagnostics, BasicInformation, Groups, ScenesManagement and the protocol group tests, 38 of 47 open cases, four fixes (the bridge raises the node's ConfigurationVersion once for a grouped change, the operational time no longer wraps on a backward clock step, GeneralDiagnostics feature selection with the DataModelTest check, Descriptor TagList opt-in with matter.js's tag rules); Phase 18b (brief BO, pull request 184) released as `v0.8.6`: the ports of AccessControl Auxiliary, OperationalCredentials, GroupKeyManagement and the system commissioning tests, 30 of 42 open cases, two fixes (SetVIDVerificationStatement refuses vendor ID 0, ArmFailSafe(0) leaves the Breadcrumb to the fail-safe's expiry), the node's MaxPathsPerInvoke, CapabilityMinima, GeneralDiagnostics feature selection and grouped ConfigurationVersion, the GeneralCommissioning and AdministratorCommissioning audit (seven findings); the rotated-IPK gap (key set 0) is the owner's `secure/` change in 18c; Phase 18c (brief BP, pull request 186) released as `v0.8.7`: the Groupcast port, 49 of 50 open cases, on a multicast model of `fabrictest` (memberships, delivery, failure injection, the join seam in `transport/udp`), two fixes (JoinGroup binds the group's own address first, one log line per join-failure streak), `MaxMcastAddrCount` as an option, and the Identity Protection Key set held as key set 0 so a rotated IPK reaches CASE (the responder under every key of key set 0, the initiator on the second-newest); Phase 18d (brief BQ, pull request 189) released as `v0.8.8`: the Binding port, 41 of 47 open cases (the three default-subscription cases wait for a node client stack on `fabrictest`, a phase-19 harness commit), group sends on the multicast model (`SendMulticast` through the socket seam, `Topology.Prepare`), two fixes (a group entry unregistered while it resolves is not established, a group invoke logs as it leaves). Phase 18 is complete. Phase 19 planned: [concept v5](https://github.com/thingfabric/go-fabric/blob/main/docs/history/concept-v5-behaviour-depth.md) Teil F with the owner's decisions 19.1–19.4 (2026-10-20) — one wave (brief BR), ICD to milestone 5 phase 23, WebRTC and Thread diagnostics to milestone 6 phase 26 (`until`, not `excluded`: phase 26 builds both; corrected at the `v0.8.8` cut), the 23 runtime test files classified (40 cases into phase 19, the validation and endpoint-model files to milestone 4, discovery to milestone 5, DCL to milestone 6), "100 %" defined as no `planned` left under `packages/node/test/behaviors` with every `missing` reasoned. Phase 19 (brief BR, pull request 191) released as `v0.9.0`: 75 of 159 open cases ported (OTA on two `fabrictest` devices of one site with the node client stack, the small servers, the open partial cases, the four controller files against `controller/client` and the reference controller's window helpers), the other 84 `missing` with their class, the planned ratchet 52 → 37, five fixes; 29 `OtaTest.ts` cases wait for the controller-side SoftwareUpdateManager (milestone 5 phase 25). Phase 19 is complete. **Milestone 3 closed 2026-10-20 with `v0.9.0`** (the last wave carries the minor, as `v0.8.0` did): no `planned` is left under `packages/node/test/behaviors` except the `until` entries, the families are green, and the ◐ rows left in the comparison's cluster section are ICDManagement (milestone 5 phase 23, decision 19.2), Thread diagnostics (milestone 6 phase 26) and Joint Fabric (excluded).

### Milestone 4: The embedding layer

**Detail:** [concept v6](https://github.com/thingfabric/go-fabric/blob/main/docs/history/concept-v6-embedding-layer.md) (German), written
2026-10-20 when the milestone opened, with the owner's decisions 0.1–0.4 and
the drafts of the go-ha-matter-bridge and adapter-module concepts (Teil B/C),
because the three shape each other; the two drafts move to their own
repositories in phase 22.

| Phase | Content | Proof |
| --- | --- | --- |
| 20 | the `node/` facade complete: everything loom reaches below it today (`bridge`, `store`, `secure/*`, `mdns`, `im`) is reachable through `node/`, `device/` and `contract/`, or is documented as an advanced seam; the **declarative device kit** — a bridged device from a device type, its values and its command handlers in one declaration, with attribute change propagation, transitions and the device-type validator behind it; an `apidiff` guard from this milestone on, so that a break is announced before it ships | loom's import list shrinks to the facade; the reference bridge is rewritten on the kit |
| 21 | observability and persistence as ports: `slog` attribute conventions, a metrics hook, the diagnostic event ring; the `Store` seam proved by a second implementation (in-memory, for tests and small daemons); hardening a daemon in the field needs (session and subscription limits documented, PASE attempt limit after §5.5, fuzz targets for the controller decoders) | the persistence and concurrency guides describe the ports; `make fuzz` covers the new targets |
| 22 | the cookbook and the operations page: the "embed in a daemon" guide written against a `go-*2mqtt` project, `operations.md` (what a host daemon minds when it runs a node); the concept documents of go-ha2fabric and go-hamapping in their own repositories. Container image, systemd unit and arm64 build left this milestone on 2026-10-24 (concept v7 decision 0.9): they belong to `go-fabric-server`, the stand-alone daemon with a remote protocol planned after milestone 4, which also carries the item "a bridge operable out of the box" | a 2mqtt daemon exposes one device type end to end on the kit |

**Value.** The diamond-standard claim lives here, and it is a claim about
embedding and operation, not about Matter semantics: **ahead of matter.js
in embedding and operation, equal in semantics** (owner, 2026-10-19).
matter.js asks a host to learn behaviours, agents and transactions; this
module should ask for a device type and a handful of callbacks, and ship
as one static binary with a small footprint. On the wire it mirrors
matter.js and claims no semantics beyond it, except the cases registered as
ahead of matter.js or as spec over matter.js; the ecosystem exceptions stay
matter.js's. Consumers: every one; the HA bridge and the
2mqtt family cannot start before it.

**Done when.** The comparison's "device model" and "runtime" sections have
no ◐ left except the behaviour-layer idiom row; loom and one 2mqtt daemon
build on the facade alone.

**Status 2026-10-20.** Phase 20 planned: concept v6 Teil A — a facade route or a documented advanced seam for every symbol loom reaches below `node/` today, the generated typed cluster layer (`State`, `Patch`, typed `OnChanged` and command handlers per cluster) and the declaration form of the device kit, the reference bridge rewritten on it, the apidiff guard on `golang.org/x/exp/cmd/apidiff` against the last tag; four waves (BS ∥ BT, then BU, BV) as `v0.9.1`–`v0.9.4`, the twelve `until: M4` test files ported where their subject exists. Phase 20a (brief BS, pull request 197) released as `v0.9.1`: a facade route or a documented advanced seam (`docs/guides/advanced-seams.md`) for every symbol loom reaches below `node/`, the migration guide (`docs/guides/migrating-to-the-facade.md`), the reference daemon on the routes; with it the archcheck guard (brief BW, pull request 196) and ADR 0025 / ADR 0026. Versions (owner, 2026-10-20): phase 20b (the typed cluster layer, an accessor break) and 20c land together as `v0.10.0`, milestone 4 closes with `v0.11.0`, and the later milestones shift by one minor in the table above.

**Status 2026-10-22.** Phase 20 complete, released as `v0.10.0`: phase 20b (brief BT, pull request 198) — the typed cluster layer, a typed server over every cluster server (`State`, `Patch`, `Set`, `Get`, `OnChanged`, `OnWrite`, `Handle<Command>`, `Emit<Event>`), every device accessor returning it; the first architecture gate (report G1, pull requests 200/201, ADR 0026 amended) with its fix waves BX1–BX4 (pull requests 202–206, 205: the kit's defaults are the self-held servers, one request decoder, one shape over every server, goroutine ownership and locks, the sweeps, the client machinery under `client/`); phase 20c (brief BU, pull requests 208/209, 213) — the declaration `<cluster>def.Declare` with its typed host ports and `device.FromSpec`, the lifecycle (`SetReachable`, `Rename`, `Replace`, `EndpointNumber`, `Node.Topology`), callbacks inline with the `…Async` variant on one goroutine per device, `contract.Change` with its origin, the reference bridge and `examples/host-view` on the declaration; the deprecated surface removed under the suspended window (brief BZ, pull requests 211/212; owner decision 2026-10-21, README §API stability); the second gate over the whole facade including `controller/` (report G2, pull request 215: 16 findings, a context-free consumer's bridge and controller) with its fix waves BY-1 (pull request 216: LevelControl's change path and the written setpoint reach the host; the host view and the wire view of a change) and BY-2 (pull request 218: docs a consumer can read with a citation guard, one shape for the Async hook, `schema.DeviceTypeID`, typed refusal statuses, `State` from the generator, the lock sites, one DataVersion per write, the `forbidigo` and error-prefix guards, the flake sweep). Left for BV after the tag: the typed controller reads and writes with owned aliases in `controller/client` and `fabrictest`, the node-feature routes the reference bridge still imports, `apidiff`. Phases 21 and 22 next; milestone 4 closes with `v0.11.0`. The reference consumer's migration against this tag: openccu-loom issue 995. `v0.10.1` (2026-10-22, brief BV-0, pull request 226) answers the six findings that migration filed (issues 220–225): the 32-bit build with a CI cross-compile job, `device.HostServer(srv)` and `device.Measurement(src)` for a data-driven host, `NativeMover` on the generated request, the validator's route through `secure/setup` and `secure/spake2`, three guide gaps. `v0.10.2` (2026-10-23, brief BV-1, pull request 233) closes the gaps that kept the reference consumer off a declaration-only device model (issues 228–232): `levelcontroldef.Declare.Ramp` for a device that ramps by itself, the value helpers moved into the generated `<cluster>def` packages (a source change for a host that imports them), `closurecontroldef.StopObserver`, and the Aggregator's partitions with `RetirePartition` and `Batch`. `v0.10.3` (2026-10-23, phase 20d, briefs BV-a and BV-b1, pull requests 240 and 243): the controller's typed surface (`spec.Value`, `<cluster>def.StateFrom`, `fabrictest.ReadCluster`, owned aliases in `controller/client` and `fabrictest`), `controller.New` as the role's composition root, the `apidiff` guard as a tool dependency in `make ci`, the report-exchange ack fix, and the host statements of a bound device (`Device.Update`, `device.ComposeNodeLabel`; issues 238, 239). `v0.10.4` (2026-10-24, brief BV-b, pull request 245): the node-feature routes the reference bridge still imported (OTA, DCL, Actions, EcosystemInformation, the root servers a host drives after Start), `device.FixedLabel`, ContentControl by declaration, a declared PowerSource's EndpointList and defaults, and the `until: M4` test ports; two owner decisions follow it (2026-10-23): the typed declaration accepts the Base device type's optional clusters (phase 21, wave CB, `device.FixedLabel` goes with it), and the eight test ports whose subject is M5's are still ported in milestone 4, as a wave of their own before `v0.11.0`. Phase 21a (brief CA, pull request 247) released as `v0.10.5` (2026-10-24): the persistence port `store.Port` (one interface per area), `store/memstore` and `endpoint/memstore` as the second implementation, the contract table `store/storetest`, `fabrictest` on the in-memory stores by default, `node.Config.Store.Credentials` on the port (a break under the suspended window, migration guide); the comparison row "Pluggable storage" is ✅. Phase 21b (brief CB, pull request 250) released as `v0.10.6` (2026-10-24): the metrics port `contract.Metrics` with its named set and `node/metrics/expvar`, the diagnostic trace on the facade (`node.Config.Diagnostics`, `Node.DiagnosticEvents`, `OnDiagnosticEvent`), one log-key table with the guard `script/slogkeys` and the observability guide, and the Base device type's optional clusters (FixedLabel, UserLabel) by typed declaration on every device type, `device.FixedLabel` removed. Phase 21c (brief CC, pull request 252) released as `v0.10.7` (2026-10-24): the limits page with its value guard, `node.Config.Limits` for the capacities matter.js keeps configurable, 16 fuzz targets for the controller side's decoders and the `otaimage.ReadHeader` allocation fix they found; the hardening item of phase 21 is done. Phase 22 narrowed the same day (concept v7 decision 0.9): the container image and systemd unit leave this milestone for `go-fabric-server`. Phase 21d (brief CT, pull request 254, owner decision 0.8) released as `v0.10.8` (2026-10-24): the eight test ports whose subject exists in part (`MarkChangedTest`, `ValuePatcherTest`, `conformanceTest`, `EndpointNumberConflictTest`, `ProtocolServiceTest`, `ConstructionValidationTest`, `RuntimeValidationTest`, `StandardDeviceTypeCorpusTest`; the planned count 35 → 27) and the hooks they needed: `spec.Server.MarkChanged`, defaults per feature set, field conformance on struct and command fields, a strict validator that refuses only what an addition causes, and the unimplemented mandatory command as a validator verdict. What stays open is in the findings register (field conformance on the host's own values, request constraints on the wire). Phase 22 (briefs CE and CF, pull requests 258 and 256) released as `v0.10.9` (2026-10-24): the cookbook [Embed in a daemon](https://github.com/thingfabric/go-fabric/blob/main/docs/guides/embed-in-a-daemon.md) written against the go-zendure2mqtt pull request that exposes each Zendure unit as a bridged Electrical Sensor with its battery (the phase-22 proof), the operations page, the two facade fixes the cookbook found (PowerSource by declaration on every bridged device; the PowerSource server forwards its source's changes), and the concept repositories go-ha2fabric and go-hamapping. Built with Go 1.27.3 (pull request 257). The flake sweep (brief CG, pull request 262, [ADR 0028](./adr/0028-site-paces-by-counted-work.md)) released as `v0.11.0` (2026-10-25): paced code holds no wall-clock deadline (`clock.WithTimeout`, a guard), the stack counts its in-flight work (`internal/inflight`) and `fabrictest` judges quiet by it, `Site.Step`, `make stress` / `make stress-flakes` with a nightly job, nine named flakes at 0/50 under stress twice. **Milestone 4 is closed with `v0.11.0`:** a bridge is `node/` + `device/` + `contract/`, the persistence and metrics ports exist with second implementations, the limits and operations pages hold, the cookbook embeds the kit in a real daemon, the concept repositories go-ha2fabric and go-hamapping exist, and `go-fabric-server` is concept v8's product. What left the milestone: the container image and systemd unit (decision 0.9, now `go-fabric-server`'s).

### Milestone 5: ICD and the controller remainder

| Phase | Content | Proof |
| --- | --- | --- |
| 23 | the ICD server (`IcdManagementServer.ts` 838 + `IcdMode.ts` 152: SIT / LIT, the check-in sender, `UserActiveModeTrigger`, the registration table), mounted where the device type asks for it; the check-in protocol (`protocol/src/icd`, 1 162) | ICDM and ICDB families; `IcdManagementServerTest` (1 415) and the eight `protocol/test/icd` files ported |
| 24 | the controller side: `IcdClient` (1 140), the check-in receiver (`FabricIcd.processCheckIn`), peer wakefulness, the sustained subscription parking on a LIT peer and re-subscribing when it wakes (`SustainedSubscription.ts` 672 / test 1 712), `RebootResubscribeArmer` | the module's controller holds a subscription to the module's own LIT node across its idle cycles |
| 25 | the controller remainder: the rest of OTA push from the controller (`ota serve --announce` sends `AnnounceOTAProvider` today; writing `DefaultOTAProviders` and the provider's per-node consent record do not exist), the TCP initiator in `controller/`, the Thread border-router client (`packages/thread-br-client`: discovery, dataset codec, MeshCoP / OTBR diagnostics) if phase 12 chose it as the dataset source | `ClientNodeTcpTest`, the `peer/` tests ported; the reference controller updates the reference daemon over the air |

**Value.** The battery sensor, lock or button commissioned over BLE in
milestone 1 is an ICD; without this milestone the controller loses it at
its first idle period. Consumers: the controller role; the device side of
loom and the HA bridge is mains-powered and gains the server only for
completeness.

**Done when.** The comparison's ICD and CASE-initiator rows are ✅; the
ICDM / ICDB families are green or classified; issues #273 and #274
closed.

**Status 2026-10-25.** Phases 23 and 24 are one bundle, released as
`v0.12.0` (owner decision 2026-10-24: one release per bundle; phase 25
follows as `v0.13.0`). Phase 23 (brief CH): `cluster/core.ICDManagement`
after `IcdManagementServer.ts` and `IcdMode.ts`, the `icd` package after
`protocol/src/icd` (counter, back-off, suppression, registrations, sender,
the Check-In codec in `icd/checkin`), `store.ICD` (migration v7), the
facade's `node.Config.ICD` and `Node.ICD()`. Phase 24: the Check-In
receive path, `controller/client.ICDClient` after `IcdClient.ts`, the hold
of a sleeping LIT peer, the sustained subscription's ICD branches,
`client/peer.RebootResubscribeArmer`; the end-to-end proof holds a
subscription to the module's own LIT node across three idle cycles
(`controller/client/icd_e2e_test.go`). The comparison's ICD rows are ✅;
ICDM and ICDB are classified as not applicable to the reference daemon,
which is mains-powered and sets no `Config.ICD`, and applicable to a host
that sets it. The [ICD guide](./guides/icd.md) is the host's view.
Milestone 5 also closes issues #274 (the Ahead-of-matter.js marker check,
wave CN) and #273 (wave CO, one pull request after phase 25; owner decisions
2026-10-25 and 2026-10-26).

**Status 2026-10-26.** Phase 25 (brief CM) is one bundle for `v0.13.0`:
the OTA push from the controller (`controller/softwareupdate` after
`SoftwareUpdateManager.ts`, `OtaAnnouncements.ts` and the
`DclOtaUpdateService` store; the provider on the controller's own node,
composed by `node/controllernode`; the reference controller's `ota serve`
updates the reference daemon over the air), the TCP initiator
(`client/peer`, `client/exchange`; `ClientNodeTcpTest`), the network
profiles and MRP margins (`client/peer.NetworkProfiles`;
`NetworkProfileTest`, `MRPTest`), the `_matterd._udp` commissioner
advertisement, the parked register items (`Interaction.Close` and the
abandoned subscribe, write chunking across messages, `includeKnownVersions`
on a subscription, `Cluster.Supports` by conformance, nodes kept when they
fail to load, `Registry.CompleteCommissioning`, the payload identity
check) and the `MarkComplete` break. The four controller-discovery test
files and `ReportedSessionParametersTest` move to milestone 6 phase 27
with their reasons. The Thread border-router client is milestone 6 phase
26a ([ADR 0027](./adr/0027-thread-border-router-over-otbr-rest.md)).
Wave CO (brief CO, pull request 287) released as `v0.13.3` (2026-10-26): the Thermostat serves `TemperatureSetpointHold` (with its duration) and `ThermostatRunningState`, the hold reaching the host through `Sink.SetTemperatureSetpointHold`; MatterScheduleConfiguration ahead of matter.js after connectedhomeip (`SchedulePort`, `SetActiveScheduleRequest`, the Schedules atomic write, the first row of the Ahead-of-matter.js register with a chip source), the five multi-attribute `AtomicWriteHandlerTest` cases ported; hosts serve MSCH behind a flag until the owner's live pairing with Apple Home is verified. TEVT (the seven Thermostat events) is a milestone 6 candidate. **Milestone 5 is closed with `v0.13.3`.** Owner decisions 2026-10-26 at the CM review: the invoke batcher is decided with the milestone 6 concept; the snapshot extractor gains the "L" (large message) quality in a small pull request after `v0.13.0`; the controller's own node stays behind the `controller.OwnNode` port with no layering exception.

### Milestone 6: Completeness

| Phase | Content | Proof |
| --- | --- | --- |
| 26 | the 15 clusters matter.js serves as generated stubs, through the generated default server: Camera (7), TLS (2), Thread and network infrastructure (4), AmbientContextSensing, WaterTankLevelMonitoring; `WebRtcTransportRequestor` with its logic (224 / 605) as the one camera-side server matter.js hand-writes; the 12 device types (Camera, SnapshotCamera, FloodlightCamera, CameraController, VideoDoorbell, AudioDoorbell, Intercom, Chime, CastingVideoClient, ThreadBorderRouter, NetworkInfrastructureManager, …) | `chipdm-check` green; every snapshot device type in a devicegen list |
| 26a | a Thread Border Router over OTBR REST ([ADR 0027](./adr/0027-thread-border-router-over-otbr-rest.md), accepted 2026-10-25): the dataset codec moves to `thread/` (layer `foundation`, `controller/thread` forwards until `v0.12.0`); `cluster/threadbr` with ThreadBorderRouterManagement (chip's rules, `ThreadBorderRouterManagementCluster.cpp` at `6170af84`, line-cited; a `by_design` entry for logic matter.js's stub does not carry) and ThreadNetworkDiagnostics (the mandatory set plus `MLECNT` / `MACCNT`); the Thread variant of NetworkCommissioning next to the Wi-Fi one, `ScanNetworks` answering the border router's own network from the active dataset; the adapter `thread/otbr` over stdlib `net/http` after `@matter/thread-br-client`'s `OtbrRestClient.ts`, no new dependency, MeshCoP out; the reference daemon's optional `--otbr` flag adds one `ThreadBorderRouter` endpoint | unit tests one per cited chip rule; adapter tests against recorded OTBR REST fixtures in both key formats; the harness's `TBRM` family (`Test_TC_TBRM_2_1` … `2_4`, `3_1_Simulated`) against the daemon with a virtual OTBR built as chip's CI builds it (`otbr-agent` with the simulation RCP), manually dispatched first; a real OTBR in the manual test plan |
| 27 | the comparison swept: every remaining ◐ / ○ row is ✅ or a `by_design` entry; the findings register empty (the controller remainder of phase 25 included: the invoke batcher, the controller's `Discovery` shape, reported session parameters on the device, the device-side BDX MRP delay); the test-porting register at 100 % for `packages/node/test` (endpoint, validation, storage) | the three registers agree; one spot-check run of the CSA Test Harness (`project-chip/certification-tool`) against the reference daemon, report under `notes/` (owner, 2026-10-21; the harness stays outside the guards, see `docs/certifiability.md`) |

Excluded by decision, restated so they are not re-opened by accident:
**ARL / managed aggregator** (no
matter.js logic exists, `BD-Matter-ARL-NotMounted`), the **Thread radio**
(hardware; the border-router *client* over OTBR REST is phase 26a,
[ADR 0027](./adr/0027-thread-border-router-over-otbr-rest.md)), **certification itself** ([ADR 0011](./adr/0011-certifiability-is-a-goal.md)).

**Value.** The claim in the first sentence of this page becomes checkable:
135/135, 91/91, no row of the comparison older than its milestone. No
consumer asked for a camera, which is why this is milestone 6 and not 2.

**Status 2026-10-27.** [Concept v10](https://github.com/thingfabric/go-fabric/blob/main/docs/history/concept-v10-completeness.md) (German, in the history since the milestone closed) plans the milestone from the read map of 2026-10-26: the 17 clusters of phase 26 already have generated servers (brief CL, 2026-10-25); matter.js carries behaviour for `WebRtcTransportRequestor` only, connectedhomeip for 15 of the 17, none for WaterTankLevelMonitoring. Waves: 26-A1 camera signalling (`WebRtcTransportRequestor` after matter.js, Chime, CameraAvSettingsUserLevelManagement) → 26-A2 streams (CameraAvStreamManagement, ZoneManagement) → 26-A3 transport (TLS, WebRtcTransportProvider, PushAvStreamTransport), in parallel 26-B network infrastructure (WiFiNetworkManagement, ThreadNetworkDirectory, the provisional ThreadNetworkDiagnostics attributes) → 26a Thread Border Router (ADR 0027) → 26-C AmbientContextSensing (WaterTankLevelMonitoring stays generated, a `by_design` entry) → 26-D Joint Fabric after connectedhomeip (owner decision 2026-10-27: stage 6c of ADR 0020 is pulled into this milestone) → 27-A the controller remainder (the invoke batcher — owner decision 2026-10-27: implemented after matter.js —, the `Discovery` shape, the DCL vendor information service, NOC rotation with the PQC phase 1 sizes) → 27-B the device remainder (reported session parameters, the BDX MRP delay, TEVT, composite device types in `devicegen`, TimeSynchronization's optional features after connectedhomeip, AirQuality's feature-gated values) → 27-C the sweep. An audit of every generated server against connectedhomeip (2026-10-27) found no further rules to port: `BD-Matter-GeneratedServerSuffices` lists the clusters that are complete by the model alone. Every chip-sourced server is a row of the Ahead-of-matter.js register with a host port and the chip unit tests as parity cases; camera clusters stay out of host devices until a live pairing with Apple Home passes. One release per wave, `v0.13.4` onwards; **milestone 6 closes with `v0.14.0`.**

**Status 2026-10-28.** Wave 26-D implements Joint Fabric after connectedhomeip, ahead of matter.js (ADR 0020 stage 6c): the JointFabricDatastore and JointFabricAdministrator servers in `cluster/jointfabric` behind the host ports `DatastoreSync`, `DatastoreStore`, `AdministratorPort` and `CommissionerReach`, the shared trust verification in `client/jcm`, and the commissioner's Joint Commissioning step with the host's consent ([Joint Fabric guide](guides/joint-fabric.md)); chip's 62 unit tests ported, 58 by meaning and 4 C++ lifetime cases replaced by a context test.

**Status 2026-10-28: closed.** Every wave landed with its release:

| Phase | Wave | Content | Release |
| --- | --- | --- | --- |
| 26 | 26-B | WiFiNetworkManagement, ThreadNetworkDirectory, the provisional ThreadNetworkDiagnostics attributes | `v0.13.4` |
| 26 | 26-A1 | camera signalling: WebRtcTransportRequestor, Chime, CameraAvSettingsUserLevelManagement | `v0.13.6` |
| 26 | 26-A2 | camera streams: CameraAvStreamManagement, ZoneManagement | `v0.13.7` |
| 26a | 26a | the Thread Border Router over OTBR REST (ADR 0027) | `v0.13.7` |
| 26 | 26-C | AmbientContextSensing; WaterTankLevelMonitoring stays generated | `v0.13.8` |
| 26 | 26-A3 | camera transport: the TLS clusters, WebRtcTransportProvider, PushAvStreamTransport | `v0.13.9` |
| 26 | 26-D | Joint Fabric (ADR 0020 stage 6c) | `v0.13.10` |
| 27 | 27-A | the controller remainder: the invoke batcher, discovery sessions, DCL vendor information, NOC rotation, PQC phase 1 | `v0.13.11` |
| 27 | 27-B | the device remainder: session intervals, the BDX MRP delay, TEVT, the composite device types, TimeSynchronization's features, AirQuality's feature-gated values | `v0.13.12` |
| 27 | #326 | the peer's reported session parameters on both ends | `v0.14.0` |
| 27 | 27-C | the sweep: the comparison, the findings, test and Ahead-of-matter.js registers, this page and the certifiability page | `v0.14.0` |

The snapshot's 135 clusters each have a server, and its device types are
generated 91/91 (CastingVideoClient, the last excluded one, joined in the
27-C follow-up, owner decision 2026-10-29: matter.js's
`casting-video-client.ts` carries client behaviours only, which the
generator emits as for the controller device types). What the sweep left open is in
[report 27-C](https://github.com/thingfabric/go-fabric/blob/main/notes/briefs/reports/27C.md):
the rows the comparison keeps with their decisions, the findings that
outlived their milestone tags, and the owner's hand tests (group multicast
against a real controller, the ESPHome proxy live test, the Apple Home
camera pairing) and the CSA Test Harness spot check of phase 27, which
stay open. **Milestone 6 is closed with `v0.14.0`.**

**Status 2026-11-02, the `v0.15` line.** `v0.15.0` to `v0.15.6`
(2026-10-30 to 2026-11-01) shipped no milestone: the surface policies of
[concept v11](https://github.com/thingfabric/go-fabric/blob/main/docs/history/concept-v11-surface.md)
(the *Ahead of matter.js* elements composed only when their register ID is
enabled, the surface snapshot and its digest, the specification level) and
fixes. The whole-codebase review of 2026-11 followed in six fix pull
requests (`notes/review/2026-11/`) and closed with `v0.16.0` (2026-11-02).
Milestone 7 keeps its content; its version is assigned when it is planned,
after milestones 8–10 (owner order 2026-11-02).

### Milestone 7: BLE on the device side

| Phase | Content | Proof |
| --- | --- | --- |
| 28 | the peripheral role of BTP (shared with milestone 1's central), `ble/bluez` as GATT peripheral, the commissionable advertisement over BLE, `NetworkCommissioning` with the Wi-Fi feature on a Linux host (the `wpa_supplicant` driver behind a host port) | the reference daemon on a Pi without a cable is commissioned by the reference controller and by Apple Home over BLE |

**Value.** matter.js's `nodejs-ble` node does it, so by the premise this
module does too; the owner's decision of 2026-10-17 reopens ADR 0024's
device-side exclusion as a late milestone. Consumers: a future Go device
without a network at first boot — none of the current bridges.

**Done when.** The comparison's BLE row is ✅ for both roles; the DD and
SC BLE cases run.

**Status 2026-11-12.** Phase 28 in three waves for `v0.22.0` (ADR 0031,
owner decisions 2026-11-11). Wave 28a (pull request 498): the peripheral
port `contract.GATTPeripheral`, BTP's peripheral side `btp.Accept`, the
advertisement on matter.js's schedule, `node.Network.GATT` and `ble/bluez`'s
GATT peripheral. Wave 28b (pull request 499): `node.Network.WiFi.Driver`,
the nested module `wifi/wpasupplicant` and `examples/ble-wifi-light`. Wave
28c: the second direction of the weekly btvirt job (the example on real
BlueZ, commissioned by `pair --ble` and by matter.js's controller, its Wi-Fi
on mac80211_hwsim where the kernel has it), the mDNS responder that joins
an interface coming up after start (a node without a network at first boot
was not found on the network it joined), the certifiability rows moved, the
[guide](./guides/first-boot-without-network.md) and the owner's manual test
plan; then (owner decision 2026-11-12) the harness image's own BLE builds
`chip-tool-ble` and `all-clusters-app-ble` with bluezoo, the
`make chiptool-ble-wifi` leg — chip-tool commissions the example over BLE
onto Wi-Fi under chip's BlueZ and wpa_supplicant mocks, chip's
all-clusters app as its control — and `ble/bluez`'s acquired flags. Not
run: the DD BLE cases (manual) and the Python cases that commission over
BLE inside the test (the image's Python controller has no BLE). The
hardware test (Raspberry Pi, Apple Home) follows the tag.

### Milestone 8: Proof

| Phase | Content | Proof |
| --- | --- | --- |
| 29 | the 68 certification cases matter.js automated in `support/chip-testing/test/cert/` (862ad75f) ported by meaning into the harness, the Go controller in the TH role (`internal/chiptool/gocontroller_test.go`), chip-tool only where matter.js uses it; 44 of them are "manual" rows of the status page today; wave 29a-1 ran 18 of them with the Go controller as TH, wave 29a-2 the BDX, SU, BIND and device-side DD cases (22 more; harness-class rows 167 → 130); wave 29b-1 runs the DD onboarding-payload cases and the ICD client cases with the Go controller as DUT (10) and the TCP cases with it as TH (7); wave 29b-2 runs TC-BR-4, the bridge client, with the Go controller as DUT against the daemon's simulated bridge (`--bridge-sim`); the cases 29b does not run carry their reason on the status page | harness-class cases 167 → ≤ 120; each ported case cites its TS source |
| 30 | the four class-(a) defects (TC-CNET-4.1/4.4/4.9: committed Wi-Fi networks persist; TC-EEVSE-2.3: the list decoder's RESOURCE_EXHAUSTED before CONSTRAINT_ERROR) and the three real-controller proofs the comparison still owes: group messaging (chip-tool `groupcast` leg), subscription re-establishment after a chip-tool restart, per-attribute timed writes (`schema/timed.go`); landed in phase 30: the Wi-Fi server persists and rejoins its committed network, TC-EEVSE-2.3 answers chip's RESOURCE_EXHAUSTED (`BD-chip-EVSE-TargetsServerHeld`), the write path enforces timed attributes, chip-tool's `groups` and `subscription-restart` legs run in `TestChipToolSuite`, and the device kit declares further device types and semantic tags | 0 class (a); comparison rows ✅ or `by_design` |
| 31 | the server tranche of the matter.js port: `ServerNodeTest`, `InteractionProtocolTest`, `ServerSubscriptionTest`, `SuppressResponseTest`, the validation family (`DeviceTypeConformance*`, `RuntimeValidation`, `StandardDeviceTypeCorpus`, `ValueValidator`, `constraint`, `ValidatedElements`) — 332 cases | missing ratchet 1140 → ≤ 810 |
| 32 | the controller and protocol tranche: `ClientNodeTest`, `ClientSubscribeTest`, `ClientEventNotificationTest`, `IcdClientTest`, `DclOtaUpdateServiceTest`, `CertificatesTest` and `PqcAttestationCertificatesTest`, `SessionManagerTest`, `OtaTest` — 312 cases (the certificate and session files on the security path) | missing ≤ 500 |
| 33 | new register roots: `packages/types/test/tlv`, `packages/general/test/net`, `packages/general/test/codec`, `packages/model/test/aspects`, `packages/types/test/schema`, `packages/general/test/crypto`; the rest of `general`, `model` and `nodejs` excluded with a reason | roots in `matterjs_tests.json`, ratchets set |
| 34 | a second composition profile of the reference daemon so the families without a run can run: WEBRTCP, AVSM, PAVST, AVANALY, TLSCERT, ZONEMGMT, CHIME, JFADMIN, JFDS, TBRM (against the virtual OTBR), DGTHREAD, THNETDIR; landed in phase 34: the daemon variants `--tls-sim`, `--camera-sim` (after chip's camera-app), `--jointfabric-sim` and the Thread variant on `--otbr` (THNETDIR and the four diagnostics counts on the border router), Messages on the media player, their family rows (TLSCERT, TLSCLIENT, WEBRTCP, AVSM, AVSUM, ZONEMGMT, PAVST, PAVSTI, CHIME, JFADMIN, JFDS, TBRM, DGTHREAD, THNETDIR, MESS), the own harness image with chip's JF apps and Push AV server, and AVANALY, ESALM, EPALM, TSTATM and seven more classified (cluster not in the matter.js snapshot) | 31 prefixes without a family → ≤ 8, the rest classified; `TestUnfamiliedPrefixes`: 31 → 0 |
| 35 | determinism: `time.Sleep` outside `synctest` moves to clock seams, the stress-flake list empties, the `err == nil`-only refusals get status assertions, the mdns and endpoint skips are justified or gone | nightly `stress-flakes` empty; a sleep ratchet |

**Value.** The status page stops calling automatable cases manual; the in-process proofs get their real-controller counterpart; the port backlog halves. Every later milestone is proved on this.

**Status 2026-11-04.** Phase 33 (branch `m8/phase-33`): the test-parity register covers `packages/general/test`, `packages/model/test`, `packages/nodejs/test` and `packages/types/test` at `862ad75f` — 192 more files, every one decided. The six roots (TLV, net, codec, model aspects, schema, crypto) and six files with a Go subject elsewhere are ported by meaning, with their `left` rows and the gaps they found in the findings register; the rest is excluded with its class. Fixes the ports brought: the TLV decoder refuses implicit-profile tags, a nullable bitmap reserves its top bit, the controller decodes a reported integer of the other signedness as matter.js's data reports do, the mDNS reader keeps the readable records of a damaged message, queries split at 1232 bytes with known answers carrying their remaining TTL, the conformance parser refuses range-form choices. No `planned` file is added (the ratchet stays 2).
**Status 2026-11-04.** Phase 35, wave A (issue 395): `TestSleepRatchet` (`clock/sleep_ratchet_test.go`) holds the wall-clock waits in test files outside `synctest` at 66 `time.Sleep` and 130 `time.After` calls (165 and 166 at the phase's start), the rest being socket-bound polls, one helper per package, the chip-tool suite and a few named windows; the issue #383 steps end on their events; `STRESS_FLAKES` is the list of open flakes and empty; the three failures of nightly run 41816797999 are fixed in their tests; every mdns and endpoint skip names its condition. Wave B, the status assertions on 87 `err == nil`-only refusals, landed in the same pull request (399); the seam wave (400, 401) and the follow-up wave (405) took the T3 items with it.

**Status 2026-11-05.** Phase 34 (403): the reference daemon's second compositions — `--tls-sim`, `--camera-sim` after connectedhomeip's camera-app, `--jointfabric-sim`, `--otbr` with ThreadNetworkDirectory and the four diagnostics counts on the border router, `--media --media-messages` — with their harness variants, family rows (TLSCERT, TLSCLIENT, WEBRTCP, AVSM, AVSUM, ZONEMGMT, PAVST, PAVSTI, CHIME, JFADMIN, JFDS, TBRM, DGTHREAD, THNETDIR, MESS) and the counter `TestUnfamiliedPrefixes` at 0 (31 → 0 unaccounted prefixes); the module's own harness image (`internal/chiptool/image`, `chip-image.yml`, pinned as `CHIP_TEST_IMAGE` in 407 with matter.js's as `CHIP_BASE_IMAGE`); the thread group in `otbr-virtual.yml`, armed by the repository variable after its golden from a fresh agent (#408). The runs found three bridge defects (a plain enum slice sent as null, a written structure decoded to null, a status on a list-item path) and two in the TLS and Thread servers; TC-JFADMIN-1.2 passes to the end once `secure/mattercert` requires a DN to be a TLV list (406). A TH limitation is recorded: TC-IDM-10.5 judges a device type's revision term against revision 1, so Messages sits behind its own flag.

**Status 2026-11-05: closed.** Every phase landed, released as `v0.17.0` together with milestone 9:

| Phase | Pull requests |
| --- | --- |
| 29 | #377, #378 (29a); #379, #382 (29b) |
| 30 | #386, #387 |
| 31 | #389 |
| 32 | #390 |
| 33 | #402 |
| 34 | #403, #406, #407, #408 |
| 35 | #399; seam wave #400, #401; follow-up wave #405 |

Open after the close, none a gate: the flake family of issue 383 (the flake pass after the release, owner decision 2026-11-03) and the unit coverage of the camera and joint-fabric simulations (issue 404, the daemon's floor at 67 until then).

### Milestone 9: View

Planned in go-fabric-ui (concept U3 there, like U1 and U2); this page records the module side and the contract.

| Phase | Content | Proof |
| --- | --- | --- |
| U3 | topology: the node family's graph aggregator → bridged devices → parts with fabrics and their sessions and subscriptions (data: `Topology()`, `FabricInfos`, `SessionDiagnostics`, `Subscriptions()`), the controller family's network graph from the server's `get_network_topology` (Thread role, RLOC16, LQI/RSSI; Wi-Fi SSID/BSSID), own SVG, no graph library | contract 0.3.0 (additive), golden fixtures |
| U4 | device details: per endpoint the device type with revision, clusters with revision and feature map, the attribute inventory with live values, events, parts, tags, reachability, the host's surface decision; on the controller side an inventory tab, an event log, decoded feature maps | contract 0.4.0 (go-fabric-ui 0.5.0); the two detail pages |
| U5 | operation: live status, a diagnostics page with log level, log stream and `ping_node`, the camera QR scan in commissioning, ecosystem hints in pairing, node pages for every node on the server, Playwright end-to-end per page | e2e green; README and contract version current |

**Value.** The data the module and the server already hold becomes an operator's view: who is connected to whom, what a device does now.

**Status 2026-11-03.** Module side landed (brief M9-module, issues 380 and 381): `controller/topology` builds the controller's network graph after matterjs-server's `NetworkTopologyService` (Ahead of matter.js, `BD-matterjs-server-NetworkTopology`), so go-fabric-server's `get_network_topology` and go-fabric-ui's adapter become two callers of one implementation; the node facade lists subscriptions (`Subscriptions().Snapshot()`, `SessionInfo.SubscriptionIDs`), gives each bridged device its `Scope`, `Tags` and `Labels` (and `Aggregator.Partitions()`), and reports every attribute change (`Observers.OnAttributeChanged`). The milestone's version is go-fabric-ui `0.4.0`: go-fabric-ui's own `0.3.0` was its dependency release of 2026-11-02, so the row's former `0.3.0` was stale. Next: go-fabric-server's switch to `controller/topology` and go-fabric-ui U3b.

**Status 2026-11-04.** The U4 module side (issue 388, the M9 module wave): the node facade reads its served attribute values with their DataVersion (`Node.ReadAttribute`, `Node.ReadCluster`, rendered by name with `JSON`), queries its served events (`Node.Events`) and reports each new one (`Observers.OnEvent`); `schema` names every attribute, command and event of the snapshot and titles its features; `controller/client` keeps a bounded per-node event history (`Node.EventHistory`, announced by `Hooks.Event`); a Descriptor TagList no longer goes on the wire as null.

**Status 2026-11-05.** U5, the module side: `logring` (a bounded slog ring with a run-time level, 397), `Node.Endpoints` and the per-attribute status of `ReadCluster` for the endpoint tree (401), `Node.PingAddress` for the ping measured per address (405), a device that leaves a fabric delivering its Leave event (392). go-fabric-ui U5a (its #42, #45) and go-fabric-server S-U5 (its #35, #37) consume them.

**Status 2026-11-05: closed.** Every phase landed, released as `v0.17.0` together with milestone 8 — module side: U3 #384, #385; U4 #391; U5 #397, #401, #405, #392. go-fabric-ui carries the pages (U3 #33/#34, U4 #36/#37/#44, U5 #42/#45) and go-fabric-server the ports (#31, #35, #37); their releases follow this one.

### Milestone 10: The rest of the standard

| Phase | Content | Proof |
| --- | --- | --- |
| 36 | the parity features (matter.js serves them, this module refuses them): DoorLock FACE, AdministratorCommissioning BC, OccupancySensing beyond PIR with `OccupancyChanged`, PowerSource WIRED/RECHG/REPLC | comparison rows ✅; DRLK, CADMIN, OCC, PS families |
| 37 | the controller side of Matter cameras on one operational identity (issue 410, owner decisions 2026-11-05): `controller/camera` after matterjs-server's stream management with chip as the provider authority, the controller serving the camera's callbacks through the client stack as matter.js's one node does, OTA moved onto that identity (the own node removed, a documented break), the ecosystem gate excepting the controller's requestor | an Ahead row; a chip-camera-app session end to end in the harness; the acceptance of issue 410 |
| 38 | the consumer features after chip (owner decision 2026-11-02, all four groups; cut by the read map and the owner on 2026-11-06, brief `notes/briefs/phase-38-consumer-features.md`): ClosureControl LT/IS/SP/CL, Valve LVL/TS, Thermostat TSUGGEST and GeneralCommissioning TC as *Ahead of matter.js* rows with chip as the source; the concentration LEV/MED/CRI/PEA/AVG and AirQuality levels through a contract selection (the generated servers accept them already); ColorControl primaries and Descriptor TAGLIST as parity (matter.js serves both; TAGLIST is served here since phase 30); LevelControl FQ stays refused — Provisional, no logic at chip nor matter.js — and is recorded | Ahead rows, chip families green |
| 39 | the protocol remainder (owner decision 2026-11-06, brief `notes/briefs/phase-39-protocol-remainder.md`, executed on the second machine): the OTA requestor over HTTPS and the BTP renegotiation after a stall as matter.js parity; the trusted-time-source client after connectedhomeip, with the node's UTC as a served source (an offset over the host clock, set by SetUTCTime, the client and the NTP fallback — the 2026-10-28 decision closed); the Fabric Sync remainder cut to the datastore's `SyncNode` overload; ARL and NFC stay non-goals | comparison rows, the by_design entries, the fabrictest pairs |
| 40 | the 1.7 pin when matter.js's snapshot moves (chip's `data_model/1.7`: 12 clusters, 13 device types beyond the snapshot): pin lift, generators, `chipdm-check` 1.7; nothing before. The Commissioning Proxy cluster (0x0455) and its CommissioningByProxy device type, which chip's 1.7 model carries and matter.js does not model at `db021da0`, are decided with that lift in a concept of their own — a commissioning proxy is a new role with its own threat model (owner decision 93 of review II) | the weekly `matterjs-pin` job reports the jump |

**Status 2026-11-12: milestone 7's phase 28 landed, released as `v0.22.0`.** The owner unparked milestone 7 on 2026-11-11. Waves 28a (#498), 28b (#499) and 28c (#502): BLE on the device side, Wi-Fi provisioning through `wifi/wpasupplicant`, and the automated proof — the chip-tool `ble-wifi` leg under connectedhomeip's mocks and the `ble-virtual` job in both directions. Open against the milestone's "done when": the owner's hardware test on a Raspberry Pi and with Apple Home (`notes/manual-test-plan-m7-ble-wifi.md`), and the DD and SC cases over BLE, which the harness's Python controller cannot run. After the release the pause of 2026-11-09 holds again.

**Status 2026-11-12, later: wave W15 landed, released as `v0.22.1`.** Issue 507 (a border router's SRV for a Thread node's instance evicting the node's own addresses) is closed by #509: the proven host's last addresses and the attempts on them outlive the foreign SRV, bounded by `Timing.ProvenAddressRetention`; a Busy answer's delay is held for the peer (`BD-Matter-ProvenAddressRetention`, `BD-Matter-PeerBusyDeadline`). Built with Go 1.27.4. The check against the live network follows the consumers' releases; the roadmap's pause holds.

**Status 2026-11-12, later still: `v0.22.2`, a fix release.** A device that leaves BLE on `ConnectNetwork` ended the pending C1 write through an ESPHome Bluetooth proxy with a GATT error the commissioner did not know as a dropped commissioning channel; `ble/esphome` now reports it as the peripheral's disconnect (#512, matter.js `isNobleDisconnectError`). The root module has no code change.

**Status 2026-11-18: review II, phases 0 to 6b, released as `v0.23.0`.** The module read against matter.js `db021da0` and connectedhomeip at the harness pin, fixed in #524 to #538 (`notes/review/2026-11-13/`); the API breaks are in the CHANGELOG with their migrations, and the deprecation window is in force again (removable in `v0.25.0`). The nested modules follow with a release of their own that requires `v0.23.0`. Next: phase 7 of the review, then the matter.js pin lift (owner decision 187).

**Status 2026-11-22: review II's phase 7 and the matter.js pin lift `db021da0` → `b25ed960`, released as `v0.24.0`.** Phase 7 of the review and its backlog landed in #549 to #558; the pin lift (#559 to #569, waves P0 to P6, `notes/parity/pin-lifts.md`) read the module again against matter.js at `b25ed960` and closed the lift. The API breaks are in the CHANGELOG with their migrations; what `v0.24.0` deprecates is removable in `v0.26.0`. The nested modules still require `v0.23.0`.

**Status 2026-12-04: the `cluster/spec` split (ADR 0033, issue 683), unreleased.** After the cleanup wave (issue 682) removed every deprecated identifier, the server runtime moved out of `cluster/spec` into `cluster/specserver` in one step, with the renames of [ADR 0033](./adr/0033-cluster-spec-split-vocabulary-and-server-runtime.md) (`Instance` → `Elements`, `New` → `NewElements`, `NewServer` → `New`, …); `cluster/spec` is the model vocabulary alone. The CHANGELOG carries the migration; the four consumers migrate in the same wave.

**Status 2026-11-10, latest: waves W13 and W14 landed, released as `v0.21.0`.** The owner lifted the pause for the items below. Issue 483 (#487): the controller serves a diagnostics snapshot, one trace and mDNS findings through the new `diag` package. Issue 488 (#490), the residual cases of issue 478: the proven operational host is learned from discovery and survives a flushed SRV (the *Ahead of matter.js* row extended), link-local zone variants leave with their record (a `by_design` row). Issue 426 (#485) closes the BlueZ ATT_MTU settle gap, issue 481 (#484) the chip-tool harness's choice of device on a shared LAN; issue 491 (#492) restores the CommodityTariff server's declared clock. The pause resumes: milestone 7 stays parked and the 1.7 pin lift (phase 40) waits for the owner's release or for the weekly `matterjs-pin` job to report the jump.

**Status 2026-11-10: wave W12 landed, released as `v0.20.0`.** Issue 478 (Thread nodes behind an Apple TV border router that answers their instances with its own host) is closed by #480: the proven operational host ranks first on reconnect (an *Ahead of matter.js* row), a failed attempt advances the next address and a suspect probe walks the alternates (two `by_design` rows), the SRV targets are logged. Issues 420 (#479) and 476 (#477) landed before it, decoupled from phase 40. The pause of the roadmap continues: milestone 7 (#426) and the 1.7 pin lift (phase 40) wait for the owner's release or for the weekly `matterjs-pin` job to report the jump.

**Status 2026-11-09, latest: wave W11 landed, released as `v0.19.2`.** Issue 473 (go-fabric-server's S9 log: `FactoryReset` waiting about 14 s) is closed by #474: the fabric-leaving flush is one report per subscription, sent once and bounded at 500 ms like matter.js's closed-subscription flush. The pause of the roadmap continues: milestone 7 (#426) and issue 420 (bound to phase 40) wait for the owner's release or for the weekly `matterjs-pin` job to report the 1.7 jump. Since then issue 420 has landed, decoupled from phase 40 by owner decision (2026-11-09): the five closure and valve capability ports are generated from `script/clustergen`'s port table, with no user-visible change.

**Status 2026-11-09, later: wave W10 landed, released as `v0.19.1`.** Issue 464 (the camera family's second-session race) is closed by #471: the served requestor learns a new WebRTC session at the response's arrival (`InvokeOptions.ResponseArrived`), the refusals are visible (`CameraSignalRefused`), the harness prints the camera app's log on a failed step. The roadmap pauses here by owner decision (2026-11-09): milestone 7 (#426) and issue 420 (bound to phase 40) wait for the owner's release or for the weekly `matterjs-pin` job to report the 1.7 jump.

**Status 2026-11-09: the issue waves after `v0.18.0`, released as `v0.19.0`.** Phase 40 still waits for matter.js's snapshot (the pin-lift read of 2026-11-08 found `db021da0..9f91615c` moving only chip's `sha.txt`; every Ahead-of-matter.js marker holds). The release carries the flake pass FP2 (#451), issue 414 (#454), wave W7 (#458: issues 438–441, 445, 449, 450, 455, 459), wave W8 (#466: issues 457, 460, 461 — host hand-overs from go-ha2fabric and go-fabric-server), wave W9 (#469: issue 462 from 452, and 467), the macOS host-name verification (#468, issue 465) and the review split written into `CLAUDE.md` (#456). Open after the release, none a gate: issue 464 (the camera family's second-session race, the harness reproduces it), 420 (bound to phase 40), 426 (milestone 7).

**Status 2026-11-07: phases 36–39 landed, released as `v0.18.0`.** Phase 40 stays open: the 1.7 pin lift waits for matter.js's snapshot to move (the weekly `matterjs-pin` job reports the jump), and the milestone closes with it. The release also carries the pin lift 862ad75f → db021da0 (`notes/parity/pin-lifts.md`) in its four waves and the review follow-ups of phase 39:

| Phase | Pull requests |
| --- | --- |
| 36 | #411 |
| 37 | #416; harness image #417 |
| 38 | #418; #425 (issue 419) |
| 39 | #430; follow-ups #444, #447 (issues 428, 429) |
| pin lift db021da0 | #434; P1 #435, P2 #436, P3 #437 and #446, P4 #442 |
| outside the phases | #413 (issue 404, the daemon's unit coverage), #443 (dependabot) |

Open after the release, none a gate: issues 438–441 (after waves P3 and P4), 445 (the remaining device-side Matter-time readers), 427 and the flake family, 414, 420; 426 belongs to milestone 7.

**Status 2026-11-06 (phase 39).** Phase 39 on one branch (`m10/phase-39`, brief `notes/briefs/phase-39-protocol-remainder.md`, issues 421–424), executed on the second machine in four worktrees, one per wave; the closing guards, the pull request and the line review run on the Linux machine. The OTA requestor downloads over HTTPS, opt-in through `TransferProtocols` as matter.js's default list is BDX only, through the `OtaHTTPClient` port with a size cap and an idle timeout as recorded deviations (`BD-Matter-OTARequestor-HTTPS`; owner decision 2026-11-06: an idle timeout, and the module's client refuses a redirect to `http://`); the BLE channel renegotiates the BTP session once at the minimum segment size when a peripheral stalls after the handshake, replaying the unacknowledged messages, and waits up to 2 s for the ATT_MTU exchange (`BD-Matter-BTP-RenegotiationAfterStall`; matter.js's `NobleBleChannelTest.ts` ported by meaning, `packages/nodejs-ble/test` now a test-parity root); the trusted-time-source client after connectedhomeip over the `TimePeerReader` port the node implements on its client stack, with the NTP fallback through the host's `NTPClient`, `TimeSource` served, `TimeFailure` emitted, and the node's UTC an offset over the host clock set by SetUTCTime, the client and the fallback alike (owner decision 2; `BD-chip-TimeSynchronization-Features` rewritten); the datastore's endpoint-scoped binding push through the required `DatastoreSync.SyncEndpointBindings` (owner decision over the recommended optional interface; an announced break with the migration guide, `SyncBinding` dropped from the port as the datastore merges itself) with the merge connectedhomeip's jf-admin-app delegate does — chip's own datastore never calls the `SyncNode(nodeId, endpointId, bindings)` overload, so the guide's "left" sentence was a misnomer (`BD-chip-JointFabricDatastore-RulesInServer` extended). ARL and NFC stay non-goals. No chip-tool golden moved on the second machine (no harness there); the reference daemon's composition is unchanged.

**Status 2026-11-06.** Phase 38 on one branch (`m10/phase-38`, brief `notes/briefs/phase-38-consumer-features.md`), the owner's cut of 2026-11-06 (one pull request, LevelControl FQ out): ClosureControl LT/IS/SP/CL over optional capability ports of the Mover (`Latcher`, `SpeedMover`, `Calibrator`) and Valve LVL/TS over a `LevelSource` and the node's Matter time, after connectedhomeip (`BD-chip-ClosureControl-RulesInServer` extended, `BD-chip-Valve-RulesInServer` new; CLCTRL/3.1 and 4.2 run, VALCC/3.2 and 3.3 run); Thermostat TSUGGEST as the server's own suggestion list on its clock (`BD-chip-Thermostat-Suggestions`; TSTAT/4.3 runs); GeneralCommissioning TC as a node option (`node.Commissioning.TermsAndConditions`, `BD-chip-GeneralCommissioning-TermsAndConditions`) with the commissioner's ConfigureTCAcknowledgements step and the CGENTC harness family against the daemon's `--tc-required` (CGEN/2.5–2.11 run); the concentration LEV/MED/CRI/PEA/AVG features and the AirQuality grades through `contract.ConcentrationSelection` (CDOCONC/2.1 runs its skipped steps); ColorControl primaries, white point and colour points as the light supplies them (parity; NumberOfPrimaries derived as chip derives it); the reference daemon's closures opt into TagList. LevelControl FQ stays refused and is recorded (`BD-Matter-LevelControl-NoFrequency`: Provisional, no logic at chip nor matter.js). Every Ahead row is served behind `surface.Policies.Extensions`; the daemon enables them under `--extensions`, the harness on every daemon.

**Status 2026-11-05.** Phase 37 on one branch (`m10/phase-37`, issue 410): the controller serves endpoints of its own under its one operational identity through the client stack's Interaction Model server (`client/interaction`, matter.js's one `InteractionServer`) — a Camera Controller endpoint with the WebRtcTransportRequestor, the OTA provider (the own node and `node/controllernode` retired, a database migration), and the group sender on the same identity; `controller/camera` ports matterjs-server's stream management by meaning (wave B the policies, wave C the service; 18 of 20 test files, the *Ahead of matter.js* row `BD-matterjs-server-CameraStreamManagement`); the camera's signals reach the controller over the session it opened and, after a camera restart, over the camera's own CASE session to the controller's operational record; the ecosystem gate excepts the controller's requestor; TC-WEBRTCR-2.x are the harness's follow-up. Wave D's chip-camera-app session in the harness: see the pull request.

**Status 2026-11-05.** Phase 36 landed on one branch: DoorLock serves FACE as matter.js's base server does; AdministratorCommissioning's Basic feature is a node option (`node.Commissioning.BasicCommissioning`), which the reference daemon turns on; OccupancySensing takes any detector selection with OccupancyChanged on the OccupancyEvent feature — on the device kit's new self-held server (`cluster/sensing.Occupancy`), which also runs chip's HoldTime timer (*Ahead of matter.js*), and on the measurement projection, whose host states its selection through `contract.OccupancySelection`; the projected PowerSource serves WIRED for a mains-powered source (`contract.PowerSourceSelection`). The DRLK, CADMIN, OCC and PS families run green in update mode, CADMIN 1.4, 1.6 and 1.16 and the OccupancyEvent and HoldTime steps of OCC 2.1–3.2 newly exercised; the PS family runs on the PowerSource part, where TC-PS-2.1 runs again.

**Value.** The premise's remainder, in the premise's order: matter.js's features first, the consumers' features with chip as the authority, the next revision when the gold standard moves.

## Standing work, outside the milestones

- **Pin lifts** open every milestone (above).
- **The chip harness** keeps running on every wave that moves the
  daemon's composition or a FeatureMap; a wave that does not is said so in
  its report.
- **The findings register** takes every gap an audit finds; closing one
  removes it. Ecosystem findings go to the observations page.
- **Google Home and Alexa** runs happen when the owner is at the device;
  their findings enter the register and may re-order a milestone's phases,
  not the milestones.
- **Security paths** (`secure/`, `commissioning/`, ACL, the four
  hand-written core servers) are reviewed by the strongest model whatever
  the milestone, as `CLAUDE.md` assigns them.

## How a phase is planned

A phase gets its detail document when it is next, not before: German,
under `docs/` while it is current (as concept v3), moved to
`docs/history/` when its milestone closes. It names the matter.js files
at the pin with line ranges, the Go packages it touches, the decisions it
needs from the owner (asked as a wizard with a recommendation), the waves
with one agent each, and the three pillars it has to show. An architecture
decision or a deliberate divergence inside it becomes an ADR or a
`by_design` entry in the same pull request. The adapter module and the
Home Assistant bridge got their own concept documents in their own
repositories on 2026-10-24 (wave CF): [go-hamapping](https://github.com/SukramJ/go-hamapping)
and [go-ha2fabric](https://github.com/SukramJ/go-ha2fabric).
