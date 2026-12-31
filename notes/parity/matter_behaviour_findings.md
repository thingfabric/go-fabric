# Matter behaviour-parity findings register

!!! info "Who this page is for"
    Contributors and AI agents implementing Matter-side fixes. This is a
    **work backlog**, not an audit-trail report: each entry is a scoped,
    independently testable fix package against matter.js HEAD. It complements
    the [behavioural-parity contract](../../docs/matter-parity-contract.md) (which
    defines *what* parity means) and [`by_design.md`](./by_design.md) (the
    catalogue of *intentional* divergences). Nothing here is a deliberate
    divergence — every item is a fix, and closing one removes it from this list.

**Method.** Code-against-code review of this module against the
matter.js HEAD checkout at `../matter.js` (Go file:line vs matter.js file:line).
Comments and prior parity docs were deliberately ignored; only running code was
trusted. Scenario scoped to this deployment: a pure Matter **bridge**
(server/responder only) — RootNode + Aggregator + bridged HomeMatic endpoints,
Ethernet/IP only, commissioned and controlled concurrently by Apple Home,
Google Home, Alexa and chip-tool.

**Confidence.** The five CRITICAL items were re-verified in code by hand
(C1, C3, C4, the C5 chain, App-C0 — all confirmed). HIGH/MEDIUM items come from
single-pass subsystem review: before implementing one, read the cited matter.js
source yourself (that is the contract rule anyway) and confirm the Go side still
matches these line references.

**Closed entries.** Since 2026-11-13 this register holds open entries only.
Every closed entry — the Tier 0 and Tier 1 findings, the fixed Tier 2 bullets
with their batch notes, three closed bullets
and the two "Closed in …" appendices — stands verbatim in
[`matter_behaviour_findings_closed.md`](./matter_behaviour_findings_closed.md),
and closing an entry moves its text there.

**How to use an entry.** Each finding gives (1) the Go defect with file:line,
(2) the matter.js reference to mirror, (3) the failure it produces in the bridge
scenario, (4) a fix package a mid-level implementation agent can execute,
including the test to add. Cite the matter.js `path:line` in the Go code you
write, per the contract.

---

## Matter 1.6.1 pin — open items

Raised when `parity/schema.json` moved from matter.js `f07365a8` (Matter 1.6.0)
to `85cf6647` (Matter 1.6.1). The schema-level numbers (cluster and
device-type revisions, SpecificationVersion, DataModelRevision, IM revision,
Thermostat access strings) were followed in the same change; the items below
are the behaviour the new pin implies and this module does not have yet.

The item this section opened with — Groupcast (0x0065) on the root with the
AccessControl Auxiliary ACL, which the 1.6.1 device library requires for the
light and plug types (RootNode `GroupcastListenerCond`) — is built: [ADR
0010](../../docs/adr/0010-groupcast-and-auxiliary-acl.md), with Listener, PerGroup and Sender — FeatureMap 0x07, the group sender in `groups/`. What
remains:

- **Field conformance does not hold the host's own values.** matter.js validates every commit, the host's included (`ValueValidator.ts:392-467`, `conformance.ts:19-60` at `862ad75f`). `spec.Instance.CheckConformance` holds a controller's write of a struct attribute on a generic server; the host's `Initial`/`Set` and the checks self-held servers call are not held, because the reference bridge's CHIP-mirrored tariff thresholds (both `O.b`) and DEM forecasts fail the check. Route: correct the samples (a chip-tool families run of SETRF and DEM decides what they publish), then hold the host path.
- **A command response is held to field presence only.** matter.js validates the whole response payload (`ProtocolService.ts:725-740` at `862ad75f`; DoorLock switches the constraint off per response, `DoorLockServer.ts:704-707`); the Go server checks which fields a response carries, not their enum values or nested structs. Route: a response check of its own — the request check closed without it, and matter.js's response relaxations (Groups' AddGroupResponse, ViewGroupResponse and RemoveGroupResponse, `GroupsServer.ts:43-49` at `db021da0`) are not in the relaxation table.
- **Groupcast has not met a real controller.** The evidence is the in-process
  end-to-end test (`bridge/groupcast_e2e_test.go`) and the wire fixtures
  matter.js produced (`bridge/testdata/groupcast-wire-fixtures.json`).
  Unverified controller-side assumptions: that a controller provisions a
  1.6.1 node through Groupcast JoinGroup (rather than KeySetWrite /
  GroupKeyMap / AddGroup) and sends on FF05::FA for IanaAddr; that it relies
  on `UseAuxiliaryAcl` instead of writing a Group ACL entry; and that
  chip-tool's `groupcast` commands encode the optional fields as matter.js
  does. Fix package: an `internal/chiptool` leg (`groupcast join-group`, a
  multicast `onoff toggle`, `groupcast leave-group`). Read again at `16a8f6e5`: still true — an evidence gap, not a code row; no `internal/chiptool` groupcast leg was looked for (unverified).

## matter.js pin 862ad75f — open items (pin lift 2026-10-18)

Found by the port of `packages/protocol/test` (PR #164,
2026-10-18). Each closes with the fix named, or with the milestone in
brackets; the feature-sized ones carry an `until` in the test register.

Controller side:

- **The close cause of a PASE session that lost the race.**
  `controller/commissioner/connection.go:249` `launch`; matter.js closes it
  with the composed signal's reason (`peer/CommissioningConnection.ts:140-151`).
  Low, no deterministic test.
- **PQC on the device side.** A device's own ML-DSA attestation chain files
  are refused by the 600-byte limit (`secure/attestation/files.go`; matter.js
  allows 10 240 bytes for a PQC chain, `certificate/kinds/common.ts:19`). The
  controller side is ported behind the forward-feature switch
  (`controller/attestation/pqc.go`).

Found by the security and commissioning port (PR #184, 2026-10-19).
Line numbers at `862ad75f`.

- **The effective ACL is applied entry by entry.** matter.js applies a written ACL to
  the manager when the interaction ends (`AccessControlServer.ts:545-560`
  `#handleInteractionBegin`/`End`, `:598-602` `#applyDelayedAclUpdateFor`); a chunked Go
  write is in force per entry, so a concurrent request can meet a partly written list.
  One `AccessControlAuxiliaryTest.ts` case is `missing` for this. The change is the
  write path's, not `cluster/core/access_control.go`'s alone: the bridge's write
  dispatch would collect a CASE session's ACL list items per fabric for the interaction
  (matter.js `#prepareAclUpdateFor` at interaction begin, `#delayAclUpdateFor` per
  write), the access check keep reading the list in force, and the interaction's end
  store the collected list as one replacement (`#applyDelayedAclUpdateFor`) — more than
  a few dozen lines in `im/`, `bridge/` and the ACL server, so it was left.
- **No extension access-check hook.** `extensionEntryAccessCheck`
  (`AccessControlServer.ts:441-450`) is an overridable check per entry; Go
  has none.

Found by the port. Line numbers at `862ad75f`.

- **The Groupcast server has no Listener-only configuration.** The module
  builds Groupcast with Listener, Sender and PerGroup
  (`GroupcastServer.ts:122-124` as RootEndpoint installs it); a node without
  the Sender feature (`ListenerOnlyRootEndpoint`) cannot be configured, so
  one `GroupcastServerTest.ts` loop case is `missing`.
- **The concentration servers serve NumericMeasurement only.** Every
  `cluster/measurement` concentration server is bound to the MEA
  selection (`concentration.go` `concOptions`), and its host port
  carries a number (`contract.FloatMeasurementSource`), so the
  LevelIndication feature and its LevelValue cannot be served; two
  `ConcentrationMeasurementServerTest.ts` cases are `missing` for this.
- **The controller chooses no TCP session.** `PeerExchangeProvider`'s
  selection of a TCP session among a peer's sessions (skipping closing
  ones) has no Go counterpart: `client/peer` opens UDP sessions. Four
  `TcpSessionBindingTest.ts` cases are `missing` for this. (Register
  candidate, with a controller TCP transport.).
- **The event store is volatile only.** matter.js keeps the events of a
  former run with `events: { nonvolatile: true }`
  (`EventsBehaviorTest.ts:45-54`); the Go node's event log lives in
  memory and persists only the event-number ceiling. One
  `EventsBehaviorTest.ts` case is `missing` for this. Read again at `16a8f6e5`: still true — `im/eventlog.go` persists only the number's ceiling, not the records; matter.js has `NonvolatileEventStore.ts` at the pin (file present; not read).

Found by the Switch server (PR #171, 2026-10-19).

- **TC-SWTCH-2.6 is not covered.** It needs ActionSwitch, which excludes
  MomentarySwitchRelease (`switch.element.ts:25-27` at `862ad75f`: MSR
  "[MS & !AS]", MSM "AS, [MS & MSR]"); the daemon's one button serves MSR.
  A second switch endpoint (MS, AS, MSL, MSM, matter.js's all-clusters
  `ep3`) would move the composition and the IDM goldens. Harness note, not
  a parity gap; `internal/chiptool/families_table_test.go` classifies it.
  (With the next CHIP image lift, if at all.)

Found by the port of `packages/node/test` (2026-11-03). Line numbers at `862ad75f`.

- **A corrupt endpoint allocation counter fails the allocation.**
  `endpoint/sqlitestore` `allocate` refuses a counter below the first part
  number (and a non-integer one fails its scan); matter.js starts over from
  the first number (ServerNodeTest.ts:941-957, "starts over from 1 when the
  next number in storage is corrupt", stays missing).
- **No flushing close of a subscription.** `Manager.Close` drops the
  queued changes; matter.js's close of a subscription sends a report queued
  behind the one in flight first, despite a deferral
  (ServerSubscriptionTest.ts:1183-1255 and :559-615 stay missing). Read again at `16a8f6e5`: narrowed — the flush exists for a leaving fabric and a session rollover (`Manager.FlushFabric`, `FlushSession`, `im/subscription/manager.go`). What remains: the two `ServerSubscriptionTest.ts` cases the row names; `script/testparity/register.json` holds one `partial` entry for the whole file, so the two could not be told apart (not performable from the register as it is). 

## Application cluster servers — open items.

---.

- **A change listener that commands the server that tells it waits for ever, in
  four clusters (2026-12-23; read again 2026-12-31, no test).** These servers tell
  their listeners while they hold the queue their commands take: the alarm
  servers (`cluster/alarmbase`, `op`, whose host setters take it too), DoorLock
  (`cluster/lock`, `op`), Groupcast (`cluster/core/groupcast.go`, `cmdMu`,
  through its AccessControl's telling) and, only when the device reports from
  inside `Open` or `Close`, ValveConfiguration (`cluster/valve`, `cmd`, through
  the notifier of its source). What a host sees: a function registered with
  `OnAttributeChange` that sends the same server a command, on the goroutine it
  is told on, never returns, and no later command of the server does either. A
  command sent from a goroutine of its own, or to another cluster's server that
  does not wait for this one, is not affected. DeviceEnergyManagement,
  WaterHeaterManagement, MicrowaveOvenControl and the media and camera servers
  tell what a command changed after it; there the same happens for a setter the
  host calls from inside the port the command runs. A write veto
  (`SetBeforeWrite`) that sends OnOff a command waits for ever as well: it runs in
  the queue and its context does not name the write. The other servers with a
  command queue are free of it, which
  `cluster/port_reentry_test.go` holds. The shape that cures the rest is theirs: the holder of the queue
  pauses the server's telling (`cluster.AttributeChanges.PauseChanges`) and
  resumes it once the queue is released. It moves an event the operation emits by
  itself, such as Notify of the alarm servers, ahead of the change, so the event
  has to be queued behind the change in the same hold (`cluster.Storing.Then`)
  first.

- **The open-window commands are not Busy while a rollback runs (2026-12-31).**
  OpenCommissioningWindow and OpenBasicCommissioningWindow ask
  `GeneralCommissioning.FailSafeArmed` (`cluster/core/general_commissioning.go`,
  wired in `node/root.go`), which is false from the end of the fail-safe on, and
  already for a window that is due and not ended yet. The rollback then still
  runs: store, participants, a border router's driver; until the credentials went
  the fabric of the failed commissioning has its CASE sessions. connectedhomeip
  answers Busy until the cleanup is over: neither armed nor busy is
  `IsFailSafeFullyDisarmed` (`src/app/FailSafeContext.h:93` at 043d5633), which
  both open commands ask, `OpenCommissioningWindow`
  (`src/app/clusters/administrator-commissioning-server/AdministratorCommissioningLogic.cpp:53` at 043d5633)
  the first. matter.js holds while the context exists, `isFailsafeArmed`
  (`packages/protocol/src/protocol/DeviceCommissioner.ts:201-203` at 2fc8945be), and
  the context outlives its rollback: `beginDestruction`
  (`packages/general/src/util/Construction.ts:444-448` at 2fc8945be) runs
  `invokeDestructor` (`packages/general/src/util/Construction.ts:429-440` at 2fc8945be),
  here the callback of `close`
  (`packages/protocol/src/common/FailsafeContext.ts:198-207` at 2fc8945be) with the
  rollback, before `destroyed`
  (`packages/general/src/util/Construction.ts:406-407` at 2fc8945be), on which
  `beginTimed` (`packages/protocol/src/protocol/DeviceCommissioner.ts:167-169` at 2fc8945be)
  lets the context go.
  Fix: the probe of AdministratorCommissioning answers armed while a rollback is in
  flight or a window is due; `FailSafeFabric`, which the credential commands ask,
  stays as it is. Test: an open command from inside a role's expiry answers Busy.

- **The PASE sessions close after the participants of the rollback
  (2026-12-31).** `trackRollbackLocked`
  (`cluster/core/general_commissioning_rollback.go`) closes them behind the role's
  expiry, which reverts the credentials and then the participants, the network
  driver among them (`node/root.go`, `FailSafeExpired`). matter.js
  closes the PASE session before it restores the networks, both in `rollback`
  (`packages/protocol/src/common/FailsafeContext.ts:275-318` at 2fc8945be). A
  slow border router keeps the PASE session and its implicit Administer for as long.
  Candidate: close the sessions right after the credentials and keep the deferred
  close for a role that panics.

- **A listener of the fabric list runs inside the rollback of the credentials
  (2026-12-31, by reading only, no test).** `reportRolledBack`
  (`cluster/core/operational_credentials.go`) tells the listeners of
  OperationalCredentials (`notifyChanged`, `OnMatterValueChanged`) after the pending
  fabric's row went and before the removal is handed on (`fabricRemoved`), which
  among the rest ends the fabric's sessions. A listener of the host that blocks there
  holds up that, the participants and the close of the PASE sessions. The change of
  GeneralCommissioning is told after the rollback for this reason. Fix: hand the
  removal on first and tell the list last, the same for RemoveFabric; to be judged
  against both references.

- **Three servers wait for another goroutine's event without a bound
  (2026-12-31).** A peer's request that raised an event waits until it was
  emitted, also when another goroutine is emitting and a hook of the host blocks
  it: AccessControl (`cluster/core/access_control.go`, `stored`, which holds the
  session's turn, the write hold of endpoint 0 and the write transaction), the
  energy servers' event queue (`cluster/energy/eventqueue.go`, `emit`, a
  `sync.Cond` that not even the node's stop ends) and BooleanState
  (`cluster/measurement/booleanstate_held.go`, `aroundStore`). A blocked hook then
  holds the requests of every peer to that server, where the wait for a change is
  bounded (`endpoint/settle_changes.go`). Way out: queue the event in the storing
  hold with `cluster.Storing.Then` and drop the server's own queue and wait; the
  dispatcher's `SettleChanges` then covers it, with its grace and its bound. Two
  things change with it and are to be decided: the response may precede the event
  once the bound is over, which for AccessControl is the record of who changed the
  list, and the energy servers return the emitter's error to the call, which a
  queued call can only log.

- **On a bridged endpoint OnOff's DataVersion advances with the telling, not
  with the store (2026-12-23).** The endpoint keeps the version of a bridged
  server's clusters, and the bridge advances it from the change listener
  (`bridge/subscribe_wiring.go`, `BumpDataVersionOf`); OnOff's own version, which
  a root's or the Aggregator's server serves, advances with the store. While
  another goroutine's listener takes its time, a read of a bridged OnOff
  returns the new value under the old version, and the version moves when the
  change is told, so a controller that kept the pair reads it again after. A
  peer's own command answers after both. matter.js advances the version in the
  commit (`Datasource.ts:1672-1673` at `2fc8945be`). Fix: the endpoint takes the
  version with the store, from the server, for every server that tells later —
  with the order of the changes in `cluster/specserver` itself.

## The general, model and types test roots (matter.js 862ad75f)

Cases of the six register roots (`notes/parity/matterjs_tests.md`)
the Go tests do not cover and no `by_design.md` entry explains. Each closes
with a port of the named case.

- **Defaults matter.js derives without a stated one.** matter.js's
  `DefaultValue` gives a list whose type permits no entries the empty list,
  builds a bitmap's default from its members' defaults (bit placement
  across bit 31, a member without an upper bound, the first member to claim
  a bit), and scales a unit default by the type a declared type derives
  from (`packages/model/test/logic/DefaultValueTest.ts` at `862ad75f`,
  nine cases). `script/clustergen` writes only the default the snapshot
  states (`defaultLiteral`), scaling a unit by the declared type name
  (`encodedUnit`). Route: derive these in the generator, or have the
  extractor write matter.js's computed default into `parity/schema.json`.

- **No copyHealth for re-resolved addresses.** matter.js's
  `ServerAddressSet.copyHealth` carries an address's health markers onto an
  equal address of a new set (`ServerAddressSetTest.ts` "copies health
  markers onto equal targets"); `client/discovery` keeps health on
  `Address` (`HealthyAt`, `UnhealthyAt`) and has no copy step.

## matter.js pin db021da0 — open items (pin lift 2026-11-06)

- **F-db021da0-44: a hand-off LevelControl whose port is also the endpoint's source notifier is told of a host change on two subscriptions whose order the host decides.** The bridge subscribes the endpoint's source notifier for the paths of the source's own cluster (`bridge/subscribe.go:2091-2120`), and a LevelControl server without the transition engine subscribes to its port's notifier itself once it has a change listener (`reconcileHost`, `cluster/levelcontrol/levelcontrol_server.go:611-635`), handing a notification to its forwarded callbacks before its listeners (`onHost`, `:586-607`). When port and source are one notifier, the bridge's callback and the server's are two callbacks of the host's notifier, in the order the host calls them. By the fix's reading the server's change, when it comes first, advances the version and takes the value into the notification's memory (`quieterChanged`, `bridge/subscribe.go:2472`; `settlerFor`, `:2495`), so the notification after it finds nothing moved and reports nothing; with the bridge's half of the fix alone that showed as an advance without a report in 7 of 60 runs of `bridge:TestHostChangeAdvancesOnceOnAHandOffServer`, in a wiring where the server forwards the notifier. For the wiring of this row nothing was run, and the reading was not repeated (unverified). matter.js has one datasource per behavior, whose commit advances and broadcasts together (`packages/node/src/behavior/state/managed/Datasource.ts:1456-1457`, `:1319` at `db021da0`). Who would see it: a subscriber of CurrentLevel on such a device misses a host change until the next one. Fix: one subscription per host notifier and endpoint, or the settlement told which callback comes last. Not reproduced — a run of exactly this wiring (a fifth sub-test of `bridge:TestHostChangeAdvancesOnceOnAHandOffServer`, the port's own notifier as the endpoint source's) passed 300 runs, 100 under `-race`: one advance, one report, and a notification that moved nothing advances nothing. Both callback orders are inferred from Go's random map iteration over the runs (the test notifier keeps its callbacks in a map, `bridge/write_notifier_version_test.go:29-57`), not instrumented; that both callbacks were registered when it fired was not asserted. The row stays as "not reproduced".
- **F-db021da0-50: the re-establishment of former subscriptions connects over UDP only.** matter.js prefers TCP for it when the peer's last known operational address was TCP (`packages/node/src/behavior/system/subscriptions/SubscriptionsServer.ts:298-309` at `db91886c`). Here the ADR 0008 initiator resolves and handshakes over UDP (`connectPeer`, `runCASEInitiator`, `bridge/case_initiator.go`). Not deliberate: the order of the steps (ADR 0032, Shape 1). Fix: the re-establishment on the one session path; the single session layer ADR 0032 names as the direction closes it. Connectedhomeip re-establishes over MRP as well (`SubscriptionResumptionSessionEstablisher.cpp:83`, `CASESessionManager.h:87` at `6170af84`); stays open with ADR 0032's direction.
- **F-db021da0-53: a pairing hint with any of bits 16 to 22 set is no hint at all to a commissioner built on connectedhomeip.** Upstream finding [UC-12](../upstream/uc-12-chip-pairing-hint-above-16-bits.md). matter.js models 23 hint bits, the last `powerCycleUntilIndication`, bit 22 (`packages/protocol/src/advertisement/PairingHintBitmap.ts:145` at `db91886c`). connectedhomeip reads PH with `MakeU16FromAsciiDecimal` (`src/lib/dnssd/TxtFields.cpp:195-198` at `6170af84`), which returns 0 for a value that does not fit 16 bits (`:104-108`), and stores that (`:274-275`): a PH above 65535 is read as 0, the whole hint. The DNS-SD reader is the only parser of the TXT key; the value has a second carrier, the UDC message's TLV field (`src/protocols/user_directed_commissioning/UserDirectedCommissioningServer.cpp:302`, holder `UserDirectedCommissioning.h:132`, 16 bits). The module advertises the bits the host sets, as matter.js, and its docs state the consequence (`mdns.PairingHints`, `node.Commissioning.PairingHints`). Who sees it: a chip-based commissioner shown a device whose host set a hint of bit 16 or above, which sees no hint. Fix: none in this module while the two references differ; a host that wants every commissioner to see its hint keeps to bits 0 to 15.
- **F-db021da0-54: matter.js's set of hints that need a PairingInstruction leaves out bits 20 to 22.** matter.js's bitmap comments say the PairingInstruction shall carry the value for bits 20, 21 and 22 (`packages/protocol/src/advertisement/PairingHintBitmap.ts:128-145` at `db91886c`), but its instruction set names eleven bits without them (`PAIRING_HINTS_REQUIRING_INSTRUCTION`, `packages/protocol/src/mdns/MdnsConsts.ts:20-32`). The module mirrors the set (`mdns.PairingHints`): bit 20 with a PairingInstruction is refused, as in matter.js. A gap of matter.js's, mirrored; the row closes when matter.js's set changes, and the mirror follows.
- **R2-P6-par-1360: a field conformance that compares a field with the null literal never conforms.** Upstream finding [UC-13](../upstream/uc-13-conformance-comparison-with-null.md). `performComparison` is conformant only when both sides are non-null (`packages/node/src/behavior/state/validation/conformance-util.ts:183-209` at `db91886c`), and this module's comparison is the same (`cluster/specserver/field_conformance.go`). At the pin this hits WebRtcTransportProvider ProvideOffer's five fields (`MetadataEnabled` disallowed even with a null session id); the device only logs the misfit, because ProvideOffer states no Refusal. A gap of matter.js's, mirrored; the row closes when matter.js compares with null, and the mirror follows. Reach at b5ffb4c9: one definition (WebRTCTransportProvider), no refusing command — a log line only; connectedhomeip's `HandleProvideOffer` has no generic conformance evaluation and no check of MetadataEnabled (`src/app/clusters/webrtc-transport-provider-server/WebRTCTransportProviderCluster.cpp:844-1104` at `6170af84`), so chip accepts the offer, as this module does.
- **R2-P6-fsm-1412 (parked loop): a mode switch or a MoveToHueAndSaturation over a colour loop stops its transition but leaves ColorLoopActive 1.** As matter.js (`stopAllColorMovement`, `packages/node/src/behaviors/color-control/ColorControlServer.ts:843-848` at `db91886c`, no `colorLoopActive`) and connectedhomeip, which leaves it 1 by design: a command's hue transition parks the loop, "ColorLoopActive stays 1 … only ColorLoopSet re-engages it" (`src/app/clusters/color-control-server/ColorControlCluster.cpp:698-701` at `6170af84`), the attribute keeps the value 1 during that dormancy (`:972-973`), a MoveToColor or MoveToColorTemperature may leave it so, active and dormant (`:1717-1718`). Recorded as both references' behaviour. The Time-0 half follows connectedhomeip (`BD-chip-ColorControl-LoopTimeZero`).
- **R2-P6-err-1404 (follow-on): a scene recall of an active colour loop no longer invalidates the scene in passing.** `MatterApplySceneValues` calls `colorLoopSet` directly (`cluster/light/colorcontrol_scenes.go`), whose invalidation mark only `MatterInvoke` reads; matter.js invalidates there (`packages/node/src/behaviors/color-control/ColorControlServer.ts:1869` → `:1145` at `db91886c`). The net state is equal — core activates the scene after applying (`cluster/core/scenes_management.go`) — only the intermediate invalid state is gone. Inferred from the read, not run.
- **R2-P6-par-1466 (follow-on): ElectricalPowerMeasurement's Accuracy entries are a stub.** One entry per served measurement type (Voltage, ActiveCurrent, ActivePower, Frequency; three without Frequency for DC), as the model's text asks (`packages/model/src/standard/resources/electrical-power-measurement.resource.ts:57-59` at `db91886c`), but each states the attribute's constraint as its Min/MaxMeasuredValue and FixedMax 1 (`cluster/measurement/measurement.go`): no source carries a meter's accuracy — the contract has none, matter.js's server is empty and connectedhomeip's values were not taken. Fix: a host-supplied accuracy, a contract capability.
- **R2-P6-sec-1513: the door lock's credential data are sealed without associated data, under a key kept in the same store.** As matter.js (`packages/general/src/crypto/Cipher.ts:34-49`, `packages/node/src/behaviors/door-lock/DoorLockServer.ts:153-155`, `:1569-1573` at `db021da0`); the module's store-wide sealing is `BD-Matter-SealedAtRest`. Reaching it needs store access; no network party gains. A gap of matter.js's, mirrored. Connectedhomeip at `6170af84` does not seal the data at all (no `encrypt` or `AES` under `src/app/clusters/door-lock-server`, grep).
- **R2-P6-err-1560: a host preset setter between the candidate check and the apply can still make the apply refuse after the presets were stored.** `checkCandidate` and `applySet` do not run under one hold of `mu` (`cluster/thermo/thermostat_typed.go`). Closing it needs the preset setters under the same hold, which the `op` / `persist` order forbids for the inbound path. This module's own; no reference sentence. Kept as this registered residue. A host-path lock taken by every inbound setter that moves setpoint state and held by SetAttributes from the check to the apply would deadlock: SetAttributes holds it while SetPresets runs `reevaluateOnPresetsChange`, which can follow a suggestion into the Sink, and the Sink may call the inbound setters, which wait for the same lock (`cluster/thermo/thermostat_server.go`). Applying the limits and setpoints before the presets changes the call's meaning, and rolling the stored presets back is itself a save that can fail.
- **R2-P6-store-1501: the wait on the preset store takes no context.** A `SavePresets` that never returns blocks every inbound setpoint setter, which did not wait on the store before; stated on the exported `thermo.PresetStore` doc. This module's own.
- **F56-n: a host change that arrives outside an attribute data of a write — between two, or after the last — gets no advance of its own when the write changed its cluster.** The bridge's hold table stamps such a change with no attribute data and settles it against the whole record (`bridge/write_hold.go` `open`, `settleWrite`; measured by run at `7eea3b49`'s code: no advance after an attribute data that changed the cluster, none before a later one that does); matter.js would give a change after a commit its own commit and advance (inferred from `packages/node/src/behavior/state/managed/Datasource.ts:1456-1457` at `db021da0`).
- **R2-P6-acl-0402 (follow-on): the accessing-fabric stamp of a written fabric-scoped entry finds the field by its Go name `FabricIndex`.** A host struct that names field 254 otherwise passes unstamped (`endpoint/dispatcher.go` `WriteAuthorized`), while `contract/matter.go`'s `MatterWrite` doc states the condition. matter.js injects the accessing fabric into every decoded write (`packages/protocol/src/action/server/AttributeWriteResponse.ts:477-484`, the comment `:482` at `2fc8945be`). No in-tree server is exposed. The index the client wrote reaches no server at 2fc8945be: the readers of a written value drop field 254 at any depth and for every attribute (`bridge/attribute_value_reader.go` `definedValue`, `cluster/wire/appcodec.go` `AttributeValueReader`), so such a field arrives as 0, no fabric. Open is the stamp by field id: it changes what `contract.ClusterServer.MatterWrite` promises a host and belongs with the next change of that contract.
- **The sealed store's v11 baseline is a hand list.** `store` `TestSecretsAddedAfterV11ShipAnUpgradeStep` holds `sealedAtBaseline` equal to the sealed lists at `fcfbcb3c`; that it is exactly v11's rests on v11 being unreleased with all of them (the canary `f4de428e`, the RI key `425207e1`, the same day), not on a tag. The guard proves an upgrade step by the name of a package test, not by what it does; adding a secret together with its baseline line passes — only review stops that.
- **R2-P6-fsm-2109: the controller takes a granted MaxInterval unchecked — not performable.** Missing input: the peer's IdleModeDuration, which the SubscribeResponse does not carry. Both references accept the granted value: matter.js decodes the response straight into its subscription (`packages/protocol/src/action/client/ClientInteraction.ts:1099`, `:1101-1109` at `db021da0`; the timeout `subscription/PeerSubscription.ts:38-39`), and connectedhomeip's client takes `GetMaxInterval(&mMaxInterval)` unchecked (`src/app/ReadClient.cpp:1122` at `6170af84`) and uses it for the liveness timeout (`:1032`). connectedhomeip's publisher may grant more than the ceiling by design: `src/app/ReadHandler.cpp:780` `maxIntervalCeiling = std::max(GetPublisherSelectedIntervalLimit(), mMaxInterval)`, the limit being 3600 s (`ReadHandler.h:58`) or, on an ICD, `max(IdleModeDuration, 3600)` (`ReadHandler.cpp:42-50`). A client clamp or refusal at `max(ceiling, 3600 s)` would refuse those devices (inferred). Register only.
- **R2-P6-par-2156: the status budget of a write chunk with a wildcard-endpoint path — not performable.** Missing input: the device's endpoint count, which is the number of statuses such a write is answered with. matter.js budgets one status per AttributeDataIB by the request path (`maxStatusSizeOf(path)`, `packages/protocol/src/interaction/InteractionMessenger.ts:103-105`, `:1344-1346`, `:1376-1381` at `db021da0`); connectedhomeip reserves for the MIC and the request's TLV overhead only (`src/app/WriteClient.cpp:183-204` at `6170af84`). The budget of `client/interaction`'s write chunking holds for concrete paths only. Register only.
- **R2-P6-fsm-1915: one OTA update at a time, and any progress of its transfer keeps the slot.** Any change of the BDX transfer counter counts as progress (`isTransferring`, `controller/internal/updates/manager_attempts.go`, and the queue loop, `manager_queue.go`); a commissioned node that negotiates a block size of 1 and queries a block every few minutes keeps the single slot. Not changed: an overall deadline or a minimum rate would be a decision. This module's own; whether matter.js behaves the same was not read (unverified).
- **N-fabric-2 (stored-subscriptions half): whether a removed fabric's stored server subscriptions are swept is not performable here.** The reconcile (`node/fabric_state.go`) does not sweep `matter_server_subscriptions`; whether a row of a gone fabric is loaded or re-established is decided by the bridge's load and re-establish path (`bridge/subscription_persistence.go`), the input this check did not have. Recorded.
- **R2-P6-doc-3084 (OTA requestor image): the OTA requestor keeps its downloaded image in a file, outside the persistence seam.** `cluster/core/ota_requestor_query.go` stats, opens and removes the image file directly (`os.Stat`, `os.Open`, `os.Remove`). ADR 0026 principle 7 named it one of two residues to move behind a seam; the seam landed (`store.Port`, `store/memstore`) and this one stayed. A host on a non-file store still needs a file system for the image.
- **R2-P6-doc-3084 (DCL snapshot fetch): the DCL snapshot is written to files, outside the persistence seam.** `internal/dclfetch/dclfetch.go` (moved there from the snapshot package by #175) writes with `os.MkdirAll` and `os.WriteFile`, the second residue ADR 0026 principle 7 names.
- **R2-P6-sec-2401 (limit half): the node's own ACL entry can take a fabric's list past AccessControlEntriesPerFabric.** As matter.js: `packages/node/src/behaviors/web-rtc-transport-requestor/WebRtcTransportRequestorServer.ts:81-91` builds `[...acl, entry]` and sets it; the validation wired to `acl$Changing` (`packages/node/src/behaviors/access-control/AccessControlServer.ts:72`) returns at `:154-156` (`if (!hasRemoteActor(context)) return;`) before the limit check `:178-181` (at `db021da0`), so a local change is not held to the limit (inferred: that the node's own `setStateOf` carries no remote actor was not read), and a later controller write of a list longer than the limit is refused at `:179-180`. connectedhomeip refuses: `AccessControl::CreateEntry` checks `(count + 1) <= maxCount` (`src/access/AccessControl.cpp:252-257` at `6170af84`). The node's own Operate entry (WebRTC requestor, OTA provider) is appended the same way (`node/local_acl.go`); an administrator whose list is then full must drop an entry before any whole-list write succeeds (ResourceExhausted). Kept as matter.js. Candidate for a later unit (*Ahead*): serve AccessControlEntriesPerFabric with headroom for the node's own entries, so a controller's four are never used up — a separate decision.
## matter.js pin b25ed960 — open items (pin lift 2026-11-19)

The gaps of the lift db021da0 → b25ed960 (`pin-lifts.md`), each with the
wave unit that closes it (every one before the release). The
rows the lift caught up in the *Ahead of matter.js* register are reconciled
by their units too and tracked there, not here. matter.js lines are at
b25ed960; connectedhomeip was read only where an entry names it at 6170af84 (otherwise unverified). Closed entries move to `matter_behaviour_findings_closed.md`, same section. The rows left are carried past the lift with their reasons.

- **F-b25ed960-32: `Relaxed` stands for two matter.js switches.** matter.js turns a field's validation off as a whole (`validate = false`, `packages/node/src/behavior/state/validation/conformance.ts:36-40` at `db91886c`) or only its constraint (`constraint = false`, `constraint.ts:91-95`, the enum and the conformance staying); `spec.Field.Relaxed` drops the enum-member check either way (`cluster/specserver/field_conformance.go` `fieldValidator`). Every `constraint = false` field at the pin is an integer (`DoorLockServer.ts:1520-1526`), so nothing differs today. Latent, low: a `constraint = false` enum field would need its own relaxation kind; one sentence in `script/clustergen/relaxed.go`'s header when it is next touched. Carried past the lift: doc-only, nothing differs at the pin.
- **F-b25ed960-34: a session closed after the Success's first transmission is still handed over and its record saved.** matter.js the same: an established session that is closing completes (`NodeSession.ts:242-244` at `db91886c`) and the responder saves the record (`CaseServer.ts:337-357`). Here `completeEstablishment` (`client/exchange/session.go`) and `handshake.CASEServer` follow it. Consequence on the controller's UpdateNOC sweep (`node/client.go`, the sessions closed, then the peer's record deleted): a responder handshake in its ack wait can save a record after the deletion; `node`'s client stack serves no `handshake.CASEServer`: it builds `peer.NewSet` over its resumption store and registers no responder (`node/client.go:132-145`); the only `NewCASEServer` callers are `controller/commissioner/commissioner.go:285` and `bridge/bridgetest/commissioner.go:271`, so node's UpdateNOC sweep (`node/client.go:390-435`) is unaffected. Whether the controller's commissioner has a comparable sweep was not read (unverified). Low, a gap of matter.js's, mirrored; the row closes when matter.js refuses it or the commissioner is shown unaffected. Carried past the lift: a gap of matter.js's own, mirrored; nothing to close before matter.js moves.
- **F-b25ed960-45: `client/peer:TestPeerAddressMonitorCoalescing` — watch.** Failed once under the full `make race` (`VerifyReachability did not return`, `monitor_test.go:62`, 10 s wall clock); not reproduced in 3000 runs alone and 270 loaded package runs. Hypothesis, unverified: `waitVerifyCallers` counts `verify(` frames process-wide, so a stale caller of an earlier test still unwinding would let it return before the second caller joined, which would then start a second run whose probe nobody answers. No fix without a reproduction; reopen with the next failure's log. Carried past the lift: watch, no reproduction.
- **F-b25ed960-48: node `TestPeerPathWithoutTCPRefusesTheSignal` times out under `-race` (at a9658f58 too, not traced), not reproduced — watch.** 0/3 `-v`, 0/120 beside a full `./node/` race run, 2 full runs green; The fix at `c4ed9574`: 0/150 (`GOTRACEBACK=all timeout 900 go test -race -count=50 -cpu 1,2,8 -timeout 120s -run '^TestPeerPathWithoutTCPRefusesTheSignal$' ./node/`, under concurrent race load). No blocking call found on the test's path (`peer_path_test.go:47-124`, `:162-176` at `4a3a152c`; waits bounded by `parityCtx`, 90 s). Test quality, no matter.js behaviour in it. Whoever sees it again: rerun that command with `-v` and keep the goroutine dump; no fix without it. Carried past the lift: watch, no reproduction.
- **F-P8-694: host value whose encoder fails or panics — #625.** A host value whose `EncodeTLV` leaves a container open, or any host panic while a report is built, ended the process in an ongoing subscription report: the report goroutines of `im/subscription` (`engine.go` tick, `manager.go` flush) had no recover (red runs of `bridge` `TestHostEncoderPanicInOngoingReportKeepsTheNodeW2B10` and the two `im/subscription` W2B10 tests before the fix). Backstop: the panic is recovered in both goroutines, logged ERROR `im.subscription.report_panic`, the report is dropped with everything in it, the subscription kept. matter.js at db91886c has its catch-all at the same place and does not close the subscription either (`ServerSubscription.ts:530-532`; its flush goes through it, `:777-780`), but it requeues an ongoing update for its first two failures and drops it from the third (`:584-585`, `:606`); the backstop drops at once — to be settled with the rest. Still open: a Read and a Subscribe's priming report of such a value get no answer (measured once over UDP by the B2b agent, no reply within 3 s; not re-checked; matter.js answers the whole Read with Failure, `packages/protocol/src/interaction/InteractionMessenger.ts:425-462`); the engine's event-source read on the tick goroutine has no backstop (`engine.go:166`, inferred from the code). Target: a per-path status with the rest of the report sent, as connectedhomeip `src/app/reporting/Engine.cpp:460-503` at 6170af84 (Option A).

## matter.js pin db91886c — open items (pin lift 2026-11-27)

The gaps of the lift b25ed960 → db91886c (`pin-lifts.md`). Of the two rows
the lift caught up in the *Ahead of matter.js* register,
`BD-chip-Thermostat-Schedules` is tracked there and in
`script/aheadcheck/caught-up.txt`; `BD-chip-Commissioner-AbortDisarmsFailSafe`
closed, with the reconcile's differences, F-db91886c-5, in
`matter_behaviour_findings_closed.md`. matter.js lines are at db91886c, Go lines at
c26625dfa; connectedhomeip at 6170af84 where an entry names it. Closed entries move
to `matter_behaviour_findings_closed.md`, same section.

F-db91886c-8 closed 2026-11-28; F-db91886c-9, found and closed in #654
on 2026-11-29, went to the closed register directly; F-db91886c-10 and
F-db91886c-11 closed 2026-12-04 (#695); F-db91886c-14, -15 and -17
closed 2026-12-12 (C6-SEC), F-db91886c-16 in part; F-db91886c-18, found
and closed in C6-SEC, went to the closed register directly;
F-db91886c-16 closed 2026-12-13 (its full-CASE half); F-db91886c-19,
found in the device-side pairing report, closed 2026-12-14 in the same
pull request.

- **F-db91886c-12: the accessing fabric is stamped by field name at the top level only, matter.js stamps field 254 at any depth.** Recorded 2026-12-06, not fixed. matter.js injects the accessing fabric into a written value by field id 254 in every struct it decodes, at any depth and through a nullable (`packages/protocol/src/action/server/AttributeWriteResponse.ts:477-484`, `packages/types/src/tlv/TlvObject.ts:299-319`, `TlvArray.ts:85-96`, `TlvNullable.ts:111-116` at db91886c). go-fabric stamps the field named `FabricIndex` of the written struct or of each list element, and nothing nested inside them (`stampAccessingFabric`, `stampable`, `stampedCopy`, `endpoint/dispatcher.go:2244-2308` at 4d2b16702). The two would differ on the wire for a writable fabric-scoped attribute with a nested struct that has a field 254 alone, and `parity/schema.json` has none at 2fc8945be: the entries of its six (Acl, Extension, Binding, GroupKeyMap, GroupcastAdoption, DefaultOtaProviders) nest no struct with that field. `endpoint:TestNoWritableAttributeNestsAFabricIndex` holds that and fails with the first attribute that does. A nested field 254 arrives as 0, no fabric, never as the index the client wrote (`bridge:TestWrittenFabricIndexIsNeverTheClients`); in an attribute that is not fabric-scoped the entry's own does too, where matter.js sets the accessing fabric there as well. Open with the stamp by field id (R2-P6-acl-0402 above).
## matter.js pin 2fc8945be — open items (2026-12) Gaps found with the certification cases. matter.js lines are
at 2fc8945be, Go lines at c69d2dfad. Closed entries move to
`matter_behaviour_findings_closed.md`, same section.

- **F-effbe2151-3: OTA requestor: DownloadProtocolNotSupported returns to Idle with reason Success.** As matter.js (`OtaSoftwareUpdateRequestorServer.ts:700-707` at `2fc8945be`); connectedhomeip reports Failure (the default branch of its QueryImage response handler) and Core §11.20.3.2 names the status an error. No certification case that checks it was found (only TC-SU-2.2 was read), so ADR 0037 does not reach it and matter.js's answer stays. Found in the certification wave.
- **F-effbe2151-4: Joint Fabric Administrator: nobody receives the ICAC of an AddICAC.** `cluster/jointfabric.Administrator` checks the ICAC and answers OK, but `AdministratorPort` has the CSR alone, so a host cannot take the certificate from the server. connectedhomeip hands its delegate the ICAC, the materials for its commissioner (ICAC, root, IPK) and the announcing administrator's node id; a refused store answers InvalidICAC, a refused push FAILURE with AddICAC open again (`src/app/clusters/joint-fabric-administrator-server/joint-fabric-administrator-server.cpp:535-625`, `src/app/server/JointFabricAdministrator.h:41-62` at `043d5633`; the IPK it pushes is its test default). matter.js's server is the empty subclass (`BD-chip-JointFabricAdministrator-RulesInServer`). Fix: a port method that takes the ICAC and can refuse it, and the two answers. Found in the chip lift to `043d5633`.
- **F-effbe2151-5: AccountLogin: LoggedOut carries no FabricIndex.** matter.js's model declares the field Node alone (`packages/model/src/standard/elements/account-login.element.ts:21-24` at `2fc8945be`), so the generated payload has no fabric and implements no `contract.FabricEvent`; connectedhomeip's payload is fabric-scoped and carries field 254 (`zzz_generated/app-common/clusters/AccountLogin/Events.h:49-66` at `043d5633`). Of the ten fabric-sensitive events of the base it is the one without field 254 (measured in `parity/schema.json`). The schema values are matter.js's; closed when its model gains the field.
- **F-2fc8945be-2: one order for every writer of a resumption record.** The node writes a peer's record in the order of the handshakes (`recordTurns`, `node/security.go`, BD-Matter-CASE-ResumptionRecordInHandshakeOrder). Three writers do not take part: the node's client stack, which saves into the same row (`node/client.go`, `client/handshake/store_resumption.go`), the CASE client (`client/handshake/case.go`) and the controller's responder `CASEServer` (`client/handshake/server.go`), which saves once the wait for its Success's acknowledgement ended and so may replace a later handshake's record; and the turn of the node's initiator is taken after its handshake ended, not before. As matter.js, which has no order (`sendSuccess`, `packages/protocol/src/session/case/CaseServer.ts:341`, `saveResumptionRecord` `:366-367`, `saveResumptionRecord` `packages/protocol/src/session/SessionManager.ts:996-1014` at `2fc8945be`). The cost is one full CASE. Route: one ordering of the row that every writer shares, the turn taken before the Success of a full handshake or the Sigma2_Resume goes out, by an initiator before its Sigma3 or its Success of a resume, and given back on every return; `handshake.ResumptionStore` or `CASEServerConfig` may need a seam for it.
- **F-2fc8945be-3: a message sent after the standalone acknowledgement of the request carries no acknowledgement.** `client/exchange` forgets the received message when the standalone acknowledgement leaves, 200 ms after it (`ackTimeout`, `client/exchange/exchange.go:1156-1165`), and a later message has the A flag only while one is owed (`transmitLocked`, `:667-674`). As matter.js (`#receivedMessageAckTimer`, `packages/protocol/src/protocol/MessageExchange.ts:274-283`, `ackedMessageId` `:725-732` at `2fc8945be`). connectedhomeip keeps the counter and sets the flag (`SetAckMessageCounter`, `src/messaging/ExchangeMessageDispatch.cpp:46-52`, `HasPiggybackAckPending` `src/messaging/ReliableMessageContext.h:74-79` at `043d5633`), as Matter Core §4.12.5.1.1 and §4.12.5.2.2 ask: a counter acknowledged on its own is still owed to the next message. Consequence: when the network swaps the acknowledgement and the answer behind it, the receiver drops the answer, because its own message is still unacknowledged, and has recorded the counter, so every retransmission is a duplicate; the handshake or interaction ends at its timeout and its caller begins again. It takes an answer later than 200 ms and two datagrams sent back to back that arrive swapped. matter.js as the receiver does the same (`sentMessageIdToAck`, `MessageExchange.ts:534-538`), connectedhomeip too (`IsWaitingForAck`, `src/messaging/ExchangeContext.cpp:585-595`). Recommended: keep the counter of the last reliable message after its standalone acknowledgement left and set the flag with it on the next message that is no standalone acknowledgement; a deliberate divergence from matter.js, with its row, on the node's own paths that send while an acknowledgement is owed as well (`bridge/ota_provider_link.go`, `bridge/subscribe_report.go`, `bridge/ackpump.go`). The wire form of CASE and PASE messages changes with it, so it is a decision first.
- **F-2fc8945be-4: a first transmission the socket refuses is not sent again.** The exchange returns `exchange.ErrNetwork` and retransmits nothing. As matter.js (`channel.send`, `packages/protocol/src/protocol/MessageExchange.ts:830-832`, `#retransmissionTimer` `:844-846` at `2fc8945be`). connectedhomeip counts one refused with ENOBUFS or ENETDOWN as sent, so MRP sends it again (`MapSendError`, `src/messaging/ReliableMessageMgr.cpp:508-536`, `MapSendError` `src/messaging/ExchangeMessageDispatch.cpp:70-75` at `043d5633`); any other error goes to its caller. An improvement not taken: a refused UDP send on a bound socket is rare.
- **F-2fc8945be-5: a received value of another TLV type is kept where matter.js drops it.** matter.js leaves an attribute or an event it cannot decode out of the report, with a warning (`UnexpectedDataError.accept`, `packages/protocol/src/action/client/InputChunk.ts:321-329`, `UnexpectedDataError.accept` `:469-477` at `2fc8945be`), and a response of the wrong type raises `UnexpectedDataError` out of its loop (`packages/protocol/src/action/client/ClientInteraction.ts:565-580`). Here the typed decode fails and the raw node stays: in the image, with the event (a warning, `Node.deliverEvent`), and in the result's `Fields`. Open: what the caller of matter.js's `invoke` sees is unverified, and whether the image should keep such a value is not decided.
- **F-2fc8945be-6: an integer of the other signedness and out of the field's bounds, in a report.** matter.js throws `ValidationOutOfBoundsError` (`packages/types/src/tlv/TlvNumber.ts:136`, `validateBoundaries` `:151-156` at `2fc8945be`), which its report reader rethrows (`UnexpectedDataError.accept`, `packages/general/src/MatterError.ts:87-92`). Here the decoder refuses the one value (`spec.Received`). Open: how far matter.js's error travels, the one attribute or the whole report, is unverified.
- **F-2fc8945be-7: a request is not held to the model before it is sent.** matter.js validates an invoke's fields against the schema of the command when it builds the message, unless `skipValidation` is set (`requestSchema.validate`, `packages/protocol/src/action/request/Invoke.ts:241-243` at `2fc8945be`). That schema carries the model's bounds (`generateString`, `packages/types/src/tlv/TlvOfModel.ts:320-326`, `generateInteger` `:328-340`), and its check covers the range of a number (`validateBoundaries`, `packages/types/src/tlv/TlvNumber.ts:145-156`), the length of a string (`validate`, `packages/types/src/tlv/TlvString.ts:83-101`) and a missing mandatory field (`ValidationMandatoryFieldMissingError`, `packages/types/src/tlv/TlvObject.ts:253-263`); the policy for values of a remote node names the check too (`ConstraintError`, `packages/node/src/behavior/state/validation/remote-validation.ts:33-53`). Here `spec.CheckRequest` (`client/interaction`) holds the fields to one element and to strings without IS1 only. So a request out of its constraint is refused locally in matter.js, and here it is sent and the device refuses it. No security property: the device judges either way. Open, a candidate to align: the generated decoder of the request, unmarked, is the check, as the ported tests of the vendor clusters use it (BD-matterjs-server-CustomClusters).
- **F-2fc8945be-8: a DNS-SD question leaves on one interface.** Without `controller.Config.Interfaces` the querier joins the groups on every interface but sends each question once per address family, on the socket's multicast interface: the first joined one that qualifies (`multicastQueryConn.Send`, `mdns/query_conn_multicast.go`; `bindMcast4`, `bindMcast6`, `mdns/socket.go`). matter.js sends it on every interface of the host (`send`, `packages/general/src/net/udp/UdpMulticastServer.ts:196-225` at `2fc8945be`). Who would see it: a controller on a host with two networks and a device on the second, which is found by its own announcements only, or not at all while it is silent. No run was made (unverified). Way out today: name both interfaces, which sends on each. Fix: the default querier sends on every joined interface as the named one does; decide with it whether container bridges are left out.

- **F-2fc8945be-9: candidate, not judged: a bound of power-mW and energy-mWh at Matter 1.7 is one above its text.** The definition of DeviceEnergyManagement has `Text: "max 4611686018427387903"` beside `Max: Int 4611686018427387904` (ten places in `cluster/spec/deviceenergymanagement/definition_gen.go`: MinPower and MaxPower of PowerRangeAdjustStruct and of the request, EnergyUse of PowerRangeAdjustEnd, the constraint and its decoder each); `parity/preview/1.7.json` has the number of the text, and the generator reads the number of a bound as a float64 (`boundExprOf`, `script/clustergen/gen.go`), which has no value between the two. The XML's lower bound, `min="0xC000000000000000"`, is not carried (`PowerRangeAdjustRequest`, `device-energy-management-cluster.xml:208-209` of connectedhomeip at `043d5633`). At 1.6 no power-mW has the bound. Open: whether a value at the edge matters to anyone; the server holds a request to AbsMinPower and AbsMaxPower besides.

- **F-2fc8945be-10: a measured local temperature reaches no change listener, and no subscription unless the host fires its own notifier.** matter.js assigns `state.localTemperature` (`#handleMeasuredTemperatureChange`, `packages/node/src/behaviors/thermostat/ThermostatServer.ts:990-993` at `2fc8945be`), an attribute of the quality X only (`LocalTemperature`, `packages/model/src/standard/elements/thermostat-cluster.element.ts:37`), so the commit advances the version (`advanceVersion`, `packages/node/src/behavior/state/managed/Datasource.ts:1672-1673`), broadcasts the change (`onChange`, `:1527`) and emits `localTemperature$Changed`, which its own reactor needs (`#handleLocalTemperatureChange`, `ThermostatServer.ts:2183`). Here `ThermostatServer.SetLocalTemperature`, and `SetMeasuredTemperature` through it, stores the value and queues its event alone (`cluster/thermo/thermostat_server.go`): no change is told, the version does not advance and no path is marked. A subscriber hears the value only where the endpoint's source is a `contract.ChangeNotifier` the host fires (`bridge/subscribe_wiring.go:81-110`, for the description's `Reportable` list; with the facade `device.WithChangeNotifier`); without one nothing is reported until the next read (read from the wiring, no run was made). `SetAttributes` with LocalTemperature does tell (`applyHeld`, `cluster/thermo/thermostat_typed.go`), so the two ways in differ. The behaviour is documented as intended (the comment of `SetLocalTemperature`, `docs/guides/thermostat.md`). Fix: the setter queues a change of LocalTemperature in its hold as every inbound setter does, and none with LTNE. Open: whether LocalTemperature then leaves `Reportable`, so that a host with a notifier does not report twice; the bridge's settling of such a change (`settlerFor`, `bridge/subscribe_wiring.go`) has to be read for it. The change is visible on the wire — more reports, a further advance of the version —, so it is one of its own; the change of `SetAttributes`, which states LocalTemperature without the value before, states it with the fix.


## matterjs-server pin 9df552b — open items (2026-12)

- **F-9df552b-2: the controller has no atomic write.** The thermostat's `Presets` and `Schedules` have the Atomic quality and are written between a BeginWrite and a CommitWrite of the cluster's AtomicRequest. matterjs-server runs that sequence for its client as one command (`packages/ws-controller/src/controller/ControllerCommandHandler.ts:1965-2023`, `handleWriteAtomicAttribute`, `:2026`, `#atomicWrite`, at `9df552b`): a failed write is rolled back, and a second atomic write or an ordinary write to an Atomic attribute of the same cluster is answered BUSY meanwhile. `controller/` and `client/` have no counterpart; an embedder sends the three requests itself. matter.js at `2fc8945be` has none either: outside the generated cluster definitions and the model's resource files its sources name AtomicRequest only in the thermostat server (`packages/node/src/behaviors/thermostat/ThermostatServer.ts:3067`, `atomicRequest`, with `AtomicWriteHandler.ts` and `AtomicWriteState.ts`). matterjs-server is therefore the source to follow. Fix: an atomic write on the controller's node, with its data version, the timeout and the rollback rules, and the cases of `packages/ws-controller/test/WriteAtomicAttributeTest.ts`. The same holds for `ApplePresetParticipationList`, which go-fabric-server registers as an addition to Thermostat and whose attribute has the quality as well.

## Tier 3 — LOW

### A scalar written to a list attribute is refused on its path, not as undecodable

- **Where:** `bridge/attribute_value_reader.go` `scalarOfAnotherType` judges scalar attributes only, so a number, string, boolean or null written to a list attribute (Acl, Extension, GroupKeyMap, Binding) goes on as the Go scalar, and the definition's check answers CONSTRAINT_ERROR for the path before the server runs (`writtenHeld`, `endpoint/dispatcher.go`). The rest of the write goes on.
- **matter.js at 2fc8945be:** the attribute's `ArraySchema` throws `UnexpectedDataError` for a value that is no array (`packages/types/src/tlv/TlvArray.ts:79-81`), which carries no status, so `writeValue` rethrows it (`packages/protocol/src/action/server/AttributeWriteResponse.ts:463-471`) and the write ends as for a scalar of another type.
- **Pinned as it is** by `bridge:TestNoWrongTypeFromTheWireReachesACoreServer`; no server gets such a value on either side. Fix: judge KindList and KindStruct in `scalarOfAnotherType` too.

### T3-DF-1 — one operational socket where both references open an IPv6-only and an IPv4 socket

- **Where:** `transport/udp/listener.go` binds one socket, `udp` on `[::]:5540` (or `udp4` with `PreferIPv4`); whether IPv4 reaches it depends on the host's `net.ipv6.bindv6only`.
- **References:** matter.js opens `udp6` with `ipv6Only` (`NodeJsUdpSocket.ts:119-122` at `db91886c`) and `udp4` on the port the IPv6 socket got (`ServerNetworkRuntime.ts:183-190`); connectedhomeip opens the IPv6 transport `IPV6_V6ONLY` and a second IPv4 transport on the same port (`src/app/server/Server.cpp:373-383`, `src/inet/UDPEndPointImplSockets.cpp:526-533` at `6170af84`).
- **Effect:** on a host with `bindv6only=1` the node is not reachable over IPv4; the startup report records the default (`StartListen.V6Only`). No failure code.
- **Open:** whether to open the two sockets as the references do is a decision for a transport wave; not judged here.

---

## Certification harness — open certifiability findings

- **The reference daemon's camera simulation holds a solicited session's streams until
  EndSession; chip releases them at a 30 s connection timer.**
  `examples/reference-bridge/camera.go` `SolicitOffer` acquires the session's streams (#596
  C) and keeps them until EndSession or the session's removal. chip's camera app starts a 30
  s connection timer for the solicited session
  (`examples/camera-app/linux/src/clusters/webrtc-provider/webrtc-provider-manager.cpp:306`,
  `kConnectionTimeoutSeconds = 30` `:40` at 6170af84) whose expiry is `CleanupSession`
  (`:1408-1420`), which releases the streams (`:1032`) and calls no `RemoveSession`; whether
  the CurrentSessions entry then leaves through the peer connection's Closed callback
  (`:1041` → `:1183`) is inferred, not read
  (`BD-chip-Camera-EndRemovesSessionWhenUnreachable`). No Python case at the pin waits 30 s
  and then deallocates without EndSession: TC_WEBRTCP_2_18, 2_19 and 2_24 end the session
  first. Route: model the timer in the next
  camera-simulation change that a case needs.

Class (a) gaps the CHIP certification families
(`internal/chiptool`, [ADR 0011](../../docs/adr/0011-certifiability-is-a-goal.md),
[`docs/certifiability.md`](../../docs/certifiability.md)) still report. Each
is excluded in `internal/chiptool/families_table_test.go` with class (a) and
a pointer here; fixing one means removing that exclusion, re-running the
family, and deleting the entry.

The group-messaging cases are not findings: they are skipped on a host
whose LAN interface has no IPv6, with the command that enables it, and run
wherever it has. TC-SC-4.1 and TC-SC-4.3 were wrongly listed here as such an
environment matter; they failed on an IPv6-capable runner because the node
did not answer an AAAA query for its own host name, and run unconditionally
since that was fixed.

### CHIP data model cross-check — class (ii)

Differences between the snapshot and connectedhomeip's data model, the model
the Python certification cases judge a device by, that class (i) does not
explain
(`internal/chipdm/acknowledged.go`, class `ii`;
[`docs/chip-datamodel-crosscheck.md`](../../docs/chip-datamodel-crosscheck.md)).
A bullet names the behaviour that depends on its entry or says that none does; where it says neither, the entry's reason in the table does. Each entry leaves the table, and this list, when the snapshot is corrected.

- `GroupKeyManagement.GroupKeySetStruct.GroupKeyMulticastPolicy` (conformance, CHIP `d`, ours `o`) — see `internal/chipdm/acknowledged.go`.
- `semtag.Label` (conformance, CHIP `mfgcode!=null,o`, ours `o`; the Descriptor refuses such a tag whatever the snapshot says, BD-Spec-Descriptor-ManufacturerTagLabel) — see `internal/chipdm/acknowledged.go`.
- `*.cluster.0x0201.response.0x01` (level cross-check, presence at levels 1.4, 1.4.1, 1.4.2: CHIP absent, ours present; Thermostat GetRelayStatusLogResponse without its request in matter.js's model at v0.13.0, v0.14.0 and v0.16.0, dropped at v0.17.0; nothing served depends on it) — see `internal/chipdm/levels_acknowledged.go`.

### Device type validation — open departures

What `endpoint.ValidateDeviceTypes`
([ADR 0016](../../docs/adr/0016-device-type-validation.md)) finds in what
the module builds itself (`endpoint/devicetype_module_test.go` pins each).

## Verified sound (no action)

- **A peer that establishes a new CASE session does not end the controller's older sessions with it.** They go by the node layer (StartUp, ShutDown, an armed peer) or by failing traffic. As matter.js: `#evictExcessSessionsFor` counts only the sessions the peer established against `MAX_SESSIONS_PER_PEER` = 5 and closes the least recently used of those (`packages/protocol/src/session/SessionManager.ts:697-725`, `:703-708` at `db021da0`), so a new CASE session of the peer closes an older one only as the sixth; connectedhomeip evicts only when the session table is full (`src/transport/SecureSessionTable.cpp:73-80` at `6170af84`). Held by `fabrictest:TestControllerRecoversFromASilentRestart/subscription/device_resumes` (the session from before the restart is neither lost nor closed).
- **GroupcastTesting keeps one FabricUnderTest for the node.** Any fabric's command replaces or clears it, as matter.js (`packages/node/src/behaviors/groupcast/GroupcastServer.ts:455-475` at `2fc8945be`). Mirrored; no `by_design` entry. The removal of the fabric under test ends the test, ahead of matter.js: BD-Matter-FabricEndsItsWork.
- **The BTP idle timer runs on the central only.** A peripheral session whose central completed the handshake and then sends nothing has no idle timer (`transport/btp/session.go`), as in matter.js, whose "Central Device Idle Timer" (`packages/protocol/src/ble/BtpSessionHandler.ts:48` at `db91886c`) is restarted only for the central role (`:495-500`). A silent central is bounded by `bridge/ble.go` `watchBLEPASE` until a secure session exists, then by the commissioning window and its fail-safe.
- **Bitmap bit conformance is judged for a host value only.** A controller's write is not held to it (`cluster/specserver/write.go`), as matter.js enforces bit conformance only for a local actor (`packages/node/src/behavior/state/validation/ValueValidator.ts:286-300`, the gate `hasLocalActor` at `:295`, at `db021da0`). Mirrored; no `by_design` entry.
- **A repeated context tag in a decoded payload: the last one wins; a NaN float decodes.** Both are matter.js's shape: a repeat throws only with `preserveDataOrdering` (`packages/types/src/tlv/TlvObject.ts:229-232` at `db91886c`), and `TlvNumber.ts` has no NaN check (`cluster/spec/codec.go` `DecodeFields`, `DecodeFloat64`).
- **The controller's untyped JSON keys parse with a base prefix, and a repeated tag is encoded twice.** As chip-tool: `std::stoul(id, nullptr, 0)` and no repeated-tag check (`examples/chip-tool/commands/clusters/CustomArgument.h:133-138` at `6170af84`; `cluster/spec/json.go` `encodeAny`).
- **A decoded TLV payload's container nesting has no depth bound.** `cluster/spec/codec.go` `ReadContainer` recurses per level and `tlv/` has no depth limit; neither reference bounds it — no depth in connectedhomeip's `TLVReader.h/.cpp`, `TLVCommon.h` at `6170af84`, nor in matter.js's `TlvAny.ts`, `TlvCodec.ts`, `TlvObject.ts`, `TlvArray.ts` at `db021da0` (grep). The message size bounds it.
- **An emitted event's payload is not validated before it is recorded.** `cluster/specserver/server.go` `EmitEvent`, as matter.js: `OnlineEvent`'s trigger hands the payload as given to `occurrenceManager.add` (`packages/node/src/behavior/Events.ts:203-208` at `db91886c`) and broadcasts it (`:219-228`); the only check is the TLV encoder's mandatory-field check at report time (`packages/types/src/tlv/TlvObject.ts:128-134`). A payload check would be ahead of matter.js.
- **RvcRunMode refuses a mode with two or more of Idle, Cleaning and Mapping.** `cluster/modebase` `checkRvcRun` (`n > 1`), as matter.js `packages/node/src/behaviors/rvc-run-mode/RvcRunModeServer.ts:39-46` (`exclusiveModeCounter > 1`, `:45` at `db91886c`); the error text "…together in one mode" is matter.js's own (`:49`). No defect.
- **Door lock schedule commands do not compare the accessing fabric with the user's creator.** As matter.js (`packages/node/src/behaviors/door-lock/DoorLockServer.ts:653-692` set, `:734-745` clear, `#requireValidUser` `:1365-1373` at `db021da0`) and connectedhomeip's set handler, which checks that the user exists only (`src/app/clusters/door-lock-server/CodegenIntegration.cpp:1051-1135`, `userExists` `:1091` at `6170af84`).
- **The reference daemon's DEM test-event forecasts state values chip's trigger file does not.** The adjustment fields on slots other than 0 (ForecastAdjustment's 20 / 2000 / 120 / 240; chip sets them on slot 0 only, `examples/energy-management/energy-management-triggers/DEMTestEventTriggers.cpp:267-270` at `6170af84`), and on the two "clear" triggers `EarliestStartTime` null with `LatestEndTime = EndTime` under STA where chip clears both (`:218-219`, `:252-253`). Conforming, the daemon's own values (`examples/reference-bridge/fleet_evse.go` `demoDem.conform`); TC_DEM_2_5 reads `slots[0]` only; the other DEM Python cases were not read.
- **AwaitNextAction repeats without a bound.** As matter.js (`packages/node/src/behaviors/ota-software-update-requestor/OtaSoftwareUpdateRequestorServer.ts:801-814` at `db91886c`).
- **A SimpleAnnouncement schedules without a provider.** It resets the retry count and keeps a running timer, as matter.js: the announcement schedules with no provider (`packages/node/src/behaviors/ota-software-update-requestor/OtaSoftwareUpdateRequestorServer.ts:413-416` at `db91886c`), which resets the retry count (`:491-493`) and keeps a running timer (`:495-499`).
- **Any fabric's AnnounceOTAProvider chooses the next provider the node-wide requestor queries.** Mirrored, both references: matter.js builds the provider from the accessing fabric (`packages/node/src/behaviors/ota-software-update-requestor/OtaSoftwareUpdateRequestorServer.ts:384-391` at `db91886c`), adds it to the node-wide list with `previousQueryTimestamp: null` (`:423-438`, `:430`); a non-simple announcement schedules with it (`:408-412`) → `selectedProviderLocation` (`:486-487`) → used once (`:527-531`), else the oldest timestamp across all fabrics (`:535-540`); access "F A" (`ota-software-update-requestor.element.ts:65`). connectedhomeip takes the location from the accessing fabric (`src/app/clusters/ota-requestor/DefaultOTARequestor.cpp:332-334`) and hands it to the driver (`:347`), which, when idle, queries the announced provider (`DefaultOTARequestorDriver.cpp:323-329`) at `6170af84`. Preferring the fabric's own default would be ahead of both.
- **UnitLocalization refuses a duplicate SupportedTemperatureUnits entry at construction.** The model's text requires unique entries (`packages/model/src/standard/resources/unit-localization.resource.ts:43-45` at `db021da0`); neither matter.js's constraint (`unit-localization.element.ts:30-31`) nor connectedhomeip (`UnitLocalizationCluster.cpp:52-66` at `6170af84`) checks it. Host configuration only, ahead of both.
- **A secure session's exchanges end with it.** The bridge's BDX, OTA and Invoke exchanges are keyed by (session id, exchange id) and end when their session closes; they never pass to a later session given the same id, and a session keeps at most 30 exchanges, the least recently active ending — as matter.js, which keys its exchanges by the `Session` object (`packages/protocol/src/protocol/ExchangeManager.ts:569-576` at `db021da0`), so a later session finds none of an earlier one's, closes a force-closed session's exchanges (`packages/protocol/src/session/Session.ts:336-342`), and keeps at most 30 non-closed exchanges per secure session (`ExchangeManager.ts:63`, `:578-595`). One message per exchange awaits its acknowledgement, as matter.js: a reply or report of an interaction is refused while an earlier message of the exchange awaits its ack (`TrackOnExchange`, `f94b30a3`), as matter.js's `#send` throws "has not been acked yet, cannot send a new message" (`packages/protocol/src/protocol/MessageExchange.ts:701-705`) and a BDX message waits until its predecessor on the exchange is acknowledged, as matter.js's send does not return before its acknowledgement (`:786`, `:822-830`). On every exchange — interaction, BDX and the unsecured session's PASE and CASE handshakes — the receive side refuses a message that carries no ack while one is owed (`:521-525`) and one whose ack names another counter than the exchange's outstanding message, a standalone ack excepted, which is ignored (`:526-533`, `:528-529`); a refused message is neither acknowledged nor processed (`:553-562`; `ExchangeManager.ts:435-437`, `:538-549`). An acknowledgement clears the outstanding message of its own exchange only (`MessageExchange.ts:521-542`).
- **A null written to a non-nullable scalar attribute ends the write interaction with FAILURE.** As matter.js: the write decodes with the attribute's `TlvOfModel` schema, which wraps `TlvNullable` only for a nullable model (`packages/types/src/tlv/TlvOfModel.ts:234-236`, `:242-244`), before the value is assigned (`packages/protocol/src/action/server/AttributeWriteResponse.ts:429`, `:433-434` at `db021da0`); `packages/types/src/tlv/TlvNumber.ts:124-131` throws `UnexpectedDataError` for a TLV null (likewise `TlvBoolean.ts:22-23`, `TlvString.ts:57-58`), which is no `StatusResponseError`: the write's catch rethrows it (`AttributeWriteResponse.ts:452-460`, `:459`) and it ends as StatusResponse FAILURE (`packages/protocol/src/interaction/InteractionMessenger.ts:431`, `:458-460`) — read from the lines, not run. Here through `im.UndecodableValue` (`bridge/attribute_value_reader.go`, `126d4566`).

- **A subscription is persisted after its SubscribeResponse, so a Stop in the same instant loses it.** `bridge/subscribe.go:1062-1071` records the subscription once the response is sent; matter.js's `SubscriptionsServer.#addSubscription` fires on `subscriptionAdded`, which the InteractionServer emits after the SubscribeResponse (`SubscriptionsServer.ts:54`, `:133-140`). Same timing; a test waits until it is stored.

TLV element codes/widths, bool/null/float shapes, string/octet length forms, tag-encode thresholds; message/protocol header field order and presence rules; Sigma KDF salts/infos/nonces, TBE/TBS tag order, destinationId HMAC, RCAC/chain validation, AddNOC rollback + fail-safe-expiry revert, RemoveFabric teardown; SPAKE2 generators/point validation/Ke/transcript, PBKDF bounds; MRP max-transmissions = 5, nonce layout, standalone-ack delay, session-id collision avoidance; timed-invoke gate, keepSubscriptions purge, sendInterval formula, subscription death after 3 failures; EP0 cluster set, full-family PartsList, ServerList, empty-ACL fail-closed, CAT matching; OnOff toggle semantics, level scaling, thermostat limit-clamp + deadband, measurement null semantics, illuminance formula, cover inversion; mDNS operational instance-name + subtypes + TXT formats, multi-fabric boot re-announce, AddNOC-time publish, shutdown withdraw.
