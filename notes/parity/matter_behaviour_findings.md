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

## Tier 2 — MEDIUM

**Core clusters**
- SetRegulatoryConfig ignores CountryCode (Location stays "XX"). `cluster/core/general_commissioning.go:627` vs `GeneralCommissioningServer.ts:140-217`. **Still open (2026-10-13):** deferred by batch 1 with its reason (Apple Home sent RemoveFabric after a non-empty Location); `bridge/fields_definition.go` (`decodeSetRegulatoryConfigRequest`) reads the field as octets while a UTF-8 string lands in `el.String`, so CountryCode is always empty, and `general_commissioning.go` (`handleSetRegulatoryConfig`) checks only the length. Fix package: decode the string, store it as Location, and verify against Apple Home before it ships. Still true (the revert's reason is Apple Home, outside matter.js); `bridge/fields_definition.go` still reads `el.Octets` for the UTF-8 field, and `handleSetRegulatoryConfig` is `cluster/core/general_commissioning.go:1133-1173` at `1a0d8ba9`. The matter.js lines of the row were not re-read at the pin (unverified).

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
- **Groupcast's membership quota does not follow a raised `MaxGroupsPerFabric`.** At `db021da0` matter.js states `MaxMembershipCount` as a constant, `override maxMembershipCount = 44;` (`packages/node/src/behaviors/groupcast/GroupcastServer.ts:958`; the comment `:955` "Set to 2 * GKM.maxGroupsPerFabric (44)"; `GroupKeyManagementServer.ts:789` `maxGroupsPerFabric = 22`) — no derivation (the row's "derives … from `maxGroupsPerFabric × 2`" was wrong for this pin). What remains is the module's own coherence with a raised limit. The module's `groupcastMaxMembershipCount = 44` is a constant (`cluster/core/groupcast.go:52`); a host can set `node.Config.Limits.MaxGroupsPerFabric` above 22 and is then still held to Groupcast's quota of 22. Route: derive the Groupcast constants from the configured group limit when the Groupcast server is composed (the wave that next touches `groups/`; M5).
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

What the lift from `0ceb202d` to `862ad75f` showed (`pin-lifts.md`, first
section): upstream fixes this module lacks. Each closes with the wave that
ports the matter.js test named, or earlier when a consumer needs it.

Device side:

- **A "startup" advertisement is not turned into "retransmit" when the
  fabric holds a subscription.** matter.js's `#advertiseFabric` converts a
  "startup" event into "retransmit" — one broadcast instead of the full
  schedule — when any session of the fabric holds a subscription, and
  advertises nothing while the advertiser closes
  (`DeviceAdvertiser.ts:356-380` at `862ad75f`). `bridge.Bridge.AnnounceFabric`
  publishes the operational service, and the responder starts the full
  "startup" schedule on every publish (`mdns/responder.go`, `Publish`);
  `mdns.Advertiser.Publish` carries no event. Fix: an event on the publish
  (or a `Publish` variant the bridge calls with "retransmit" when the
  subscription manager holds a subscription of the fabric), with a parity
  case for a restart that re-establishes subscriptions (issue #362). Read again at `16a8f6e5`: still true as far as read — `Bridge.AnnounceFabric` publishes, and the responder has the retransmit event (`mdns/responder.go`) but the publish carries none. `DeviceAdvertiser.ts:356-380` was cited at `862ad75f` and not re-read at the pin (unverified).
- **A subscription that ends while the node runs stays persisted.**
  `im/subscription/manager.go` (`Manager.Release`, `finishClose`) keeps the former matter.js line: closed
  on session close = not terminated = re-established after a restart.
  matter.js #4742 drops the stored subscription whenever it ends while the
  node runs; only `closeForShutdown` leaves it for re-establishment
  (`Subscription.ts:21-40`, `ServerSubscription.ts:766-812`,
  SubscriptionsServerTest "drops the stored subscription when the peer closes
  its session while the node keeps running"). Fix: terminate on every close
  except the one `Stop` performs. Read again at `16a8f6e5`: still true — `Manager.CloseSession` closes without terminating (`im/subscription/manager.go`), called for a session that went away (`node/security.go`). matter.js at the pin: `close()` is `#close(true, …)` and marks terminated, only `closeForShutdown` does not (`packages/node/src/node/server/ServerSubscription.ts:768-774`, `:800-809` at `db021da0`); the store's drop on termination (`SubscriptionsServer.ts`) was not re-read (unverified).
- **Utility component on the composing endpoint is not a candidate.**
  `endpoint/devicetype_conformance.go:840-848` `candidatesOf` iterates the
  composition scope; matter.js #4745 prepends the composing endpoint when it
  lists the utility component itself (`DeviceTypeConformance.ts:596-614`,
  Core § 9.2.1; Heat Pump and Solar Power examples). A composed product that
  carries its Power Source on the composing endpoint is refused here.

Controller side:

- **A status the peer sent is not told from a local one.**
  `client/interaction/interaction.go:56` `StatusError`; matter.js #4750
  `ResultStatus.received` (`ResultStatus.ts:1-35`). Low.

Found by the port of `packages/protocol/test` (PR #164,
2026-10-18). Each closes with the fix named, or with the milestone in
brackets; the feature-sized ones carry an `until` in the test register.

Device side:

- **An empty ICAC is dropped from the CASE signed data.** `secure/sigma/sigma.go:811-822`
  `signedDataBytes` omits tag 2 when the ICAC is empty; matter.js re-encodes the field as received
  (`session/case/CaseServer.ts:302-307`, `TlvSignedData.encode` with `responderIcac`), so a peer
  that sends an empty ICAC (`300200`) signs a TBS this side does not rebuild.
- **The group sender keeps its node id after UpdateNOC.**
  `groups/sender.go:208,225` captures the fabric's node id when the sender
  is created; matter.js reads it per message from the current fabric
  (`session/GroupSession.ts:184-189`, `:204-206`).
- **A PASE session closed by the peer does not expire the fail-safe.**
  `ExpireFailSafe` is reached from RevokeCommissioning only
  (`bridge/commissioning_window.go:723-726`); matter.js expires the
  fail-safe when the PASE session that armed it is closed by the peer
  before CommissioningComplete (`common/FailsafeContext.ts:77-86`).
  Crosses `secure/channel` and `bridge`. Read again at `16a8f6e5`: still true as far as read — matter.js `packages/protocol/src/common/FailsafeContext.ts:77-86` at `db021da0` (`session.closedByPeer` → `#failSafeExpired`); here the PASE close hook is wired to the re-announce only (`bridge/securechannel.go`), and `ExpireFailSafeArmedOverPASE` has one caller, the revoke (`bridge/commissioning_window.go`; no other caller found by grep, inferred). **Pin lift b25ed960:** since a fail-safe's end counts as a failed commissioning attempt, this also delays and merges the count — matter.js counts an abandoned attempt at the peer's close (`FailsafeContext.ts:77-86`, `DeviceCommissioner.ts:167-172` at `db91886c`); here it counts when the fail-safe runs out, and PASE sessions established before that extend the same context and count once together. Undercount only; the path needs the passcode.
- **Session parameters: a local MaxPathsPerInvoke of 0 is not refused and
  an oversized wire value is masked.** `secure/sessionparams/sessionparams.go:180`
  keeps the low 16 bits; matter.js refuses the local value
  (`session/SessionManager.ts:368-374`) and takes the fallback for anything
  a uint16 cannot carry (`session/SessionParameters.ts:65-80`). Low.
- **The device CSR subject is CN=CSR.**
  `cluster/core/operational_credentials.go:1471-1473` uses commonName,
  `commissioning/csr.go:84` an empty subject; matter.js uses
  organizationName "CSR" (`certificate/kinds/Certificate.ts:264-267`). A
  NOCSR wire difference every controller so far accepted. Low.

Controller side:

- **A whitespace-only `issuer_name` in an installed revocation set matches
  every issuer.** `controller/dcl/revocation.go:686-699` decodes it to no
  issuer and `:166-173` then matches any; matter.js keeps the empty hex
  string, which matches nothing (`dcl/DclCertificateService.ts:97-109`,
  `:125-127`). Revokes more, never less. Low.
- **The close cause of a PASE session that lost the race.**
  `controller/commissioner/connection.go:249` `launch`; matter.js closes it
  with the composed signal's reason (`peer/CommissioningConnection.ts:140-151`).
  Low, no deterministic test.
- **PQC on the device side.** A device's own ML-DSA attestation chain files
  are refused by the 600-byte limit (`secure/attestation/files.go`; matter.js
  allows 10 240 bytes for a PQC chain, `certificate/kinds/common.ts:19`). The
  controller side is ported behind the forward-feature switch
  (`controller/attestation/pqc.go`).

Found by the port of `packages/node/test/node` (PR #168,
2026-10-19). Line numbers at `862ad75f`.

Device side:

- **A write path without cluster or attribute is answered per path.**
  `im/write.go:549-551` appends an AttributeStatus of INVALID_ACTION for
  the path and goes on; matter.js and chip refuse the whole interaction
  with a StatusResponse of INVALID_ACTION
  (`action/server/AttributeWriteResponse.ts:285-292`, `:312-319`; chip
  `WriteHandler.cpp` `GetConcreteAttributePath` → `SuccessOrExit`).
- **SetRegulatoryConfig's CountryCode never reaches Location.**
  `bridge/fields_definition.go` (`decodeSetRegulatoryConfigRequest`) drops the field on decode, a deliberate
  revert after an Apple Home regression; matter.js writes it to
  BasicInformation.Location (`GeneralCommissioningServer.ts:146-170`,
  `:206-208`). Open: the revert's reason is outside matter.js and needs a
  re-audit with Apple Home before it moves.

Controller side:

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

Found by the Binding port (PR #189, 2026-10-20). Line numbers at `862ad75f`.

- **A group write leaves no log line.** matter.js logs every write at
  info (`ClientInteraction.ts:335`); `groups.Sender.Write` logs nothing,
  where `Invoke` does since BQ (`matter.groups.invoke`). No case asks for
  it.

Found by the system-set port (PR #182, 2026-10-19). Line numbers at
`862ad75f`.

- **The groups manager holds no key set 0.** `KeySetsTest.ts` reads the
  only key of the default key set and the second-newest key of the IPK
  key set (§4.14.2.6); `groups/manager.go` loads key sets from 1 and the
  CASE IPK lives in `secure/`, so the two cases stay `missing`.

Found by the DoorLock port (PR #176, 2026-10-19). Line numbers at `862ad75f`.

- **An ExpiringUser provisioned without ExpiringUserTimeout logs no
  warning.** `#warnIfExpiryUnbounded` (`DoorLockServer.ts:1233-1240`, run
  by SetUser Add and Modify, `:291`, `:328`, `:480`) warns that the user's PIN is
  denied until the attribute is set; `cluster/lock/users.go`
  `setUserLocked` denies as matter.js does (`authorizeUserLocked`) but
  logs nothing.

Found by the Thermostat port (PR #175, 2026-10-19). Line numbers at `862ad75f`.

- **A staged Presets write bumps the DataVersion and is re-reported.** A
  controller's write of Presets inside an atomic write is staged in the
  write's state and answers SUCCESS (`cluster/thermo/atomic.go`
  `writeAtomicAttribute`); the dispatcher then treats it as a stored
  write, bumps the Thermostat's DataVersion and announces Presets, though
  the stored presets did not change. In matter.js the setter hands the
  value to the `AtomicWriteHandler` (`ThermostatServer.ts:3197-3211`,
  `AtomicWriteHandler.ts:251-274`) and the write's transaction has nothing
  to commit, so neither the version nor a report moves until CommitWrite.
  Fix: a cluster server's write reports "staged, not stored" and the
  dispatcher skips the bump.

Found by the Switch server (PR #171, 2026-10-19).

- **The materialised Switch server runs on the system clock.**
  `contract.MeasurementContext` carries `EndpointID` only
  (`contract/matter.go:332-338`), so the MomentarySwitch materialiser
  (`cluster/measurement/materializers.go` `switchConfig`) builds
  `cluster/switch` on `clock.System` even under `fabrictest`; matter.js's
  behaviors take `Time` from the node's environment. A bridged button's
  long-press and multi-press timers cannot be driven by a fake clock in an
  in-process test. Fix: the context carries the node's clock (an additive
  field).
- **TC-SWTCH-2.6 is not covered.** It needs ActionSwitch, which excludes
  MomentarySwitchRelease (`switch.element.ts:25-27` at `862ad75f`: MSR
  "[MS & !AS]", MSM "AS, [MS & MSR]"); the daemon's one button serves MSR.
  A second switch endpoint (MS, AS, MSL, MSM, matter.js's all-clusters
  `ep3`) would move the composition and the IDM goldens. Harness note, not
  a parity gap; `internal/chiptool/families_table_test.go` classifies it.
  (With the next CHIP image lift, if at all.)

Found by the port of the OnOff, LevelControl, ColorControl,
Identify, WindowCovering and ServiceArea tests (PR #170,
2026-10-19). Line numbers at `862ad75f`.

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

- **Wi-Fi NetworkCommissioning: the fail-safe check is not bound to the
  accessing fabric.** `core.WiFiNetworkCommissioning` gates its commands on
  `GeneralCommissioning.FailSafeArmed()` (any fabric), chip on
  `failSafeContext.IsFailSafeArmed(fabricIndex)`
  (`NetworkCommissioningCluster.cpp:157` at the harness pin). Fix: carry
  the accessing fabric into the invoke and expose `FailSafeArmedBy(fabric)`
  on `GeneralCommissioning` (it already keeps `failSafeFabricIndex`,
  `general_commissioning.go:50,533`). TESTING ONLY behind `--wifi-sim`
  today.

---.

- **A change listener that commands the server that tells it waits for ever
  (2026-12-23, by reading only, no test).** These servers tell their listeners
  while they hold the queue their commands take: Thermostat
  (`cluster/thermo`, `op`), the alarm servers (`cluster/alarmbase`, `cmd` and
  `op`; there the host's setters as well), the mode servers (`cluster/modebase`,
  `cmd`), DoorLock (`cluster/lock`, `op`), ClosureControl (`cluster/closure`,
  `op`), ServiceArea (`cluster/servicearea`, `op`), IcdManagement
  (`cluster/core/icd_management.go`, `cmdMu`), Groupcast
  (`cluster/core/groupcast.go`, `cmdMu`, through its AccessControl's telling),
  LevelControl with `Transitions` and ColorControl (`cmd`, and the lock of
  `cluster/transition` `Engine`, whose callbacks tell). ValveConfiguration and
  WindowCovering do so only when the device reports from inside `Open`,
  `Close` or the Mover's call. What a host sees: a function registered with
  `OnAttributeChange` that sends the same server a command, on the goroutine it
  is told on, never returns, and no later command of the server does either. A
  command sent from a goroutine of its own, or to another cluster's server that
  does not wait for this one, is not affected. The shape that cures it is
  OnOff's (`cluster/onoff`, `told`): each change goes into an
  `internal/outbox` `Queue` in the hold that stores it and is delivered once
  the queue is released, so the order told is the order stored; a reaction of
  another server that needs a change's value takes it at the store and does
  not read it when it is told. A write veto (`SetBeforeWrite`) that sends OnOff
  a command still waits for ever: it runs in the queue and its context does not
  name the write. LevelControl and ColorControl need the same of
  the engine, whose callbacks run under its lock.

- **On a bridged endpoint OnOff's DataVersion advances with the telling, not
  with the store (2026-12-23).** The endpoint keeps the version of a bridged
  server's clusters, and the bridge advances it from the change listener
  (`bridge/subscribe_wiring.go`, `BumpDataVersionOf`); OnOff's own version, which
  a root's or the Aggregator's server serves, advances with the store. While
  another goroutine's listener takes its time, a read of a bridged OnOff
  returns the new value under the old version, and the version moves when the
  change is told, so a controller that kept the pair reads it again after. A
  peer's own command answers after both. matter.js advances the version in the
  commit (`Datasource.ts:1672-1673` at `effbe2151`). Fix: the endpoint takes the
  version with the store, from the server, for every server that tells later —
  with the order of the changes in `cluster/specserver` itself.

## The general, model and types test roots (matter.js 862ad75f)

Cases of the six register roots (`notes/parity/matterjs_tests.md`)
the Go tests do not cover and no `by_design.md` entry explains. Each closes
with a port of the named case.

- **The TLV encoder writes an IS1 into a character string.** matter.js's
  `TlvString.validate` refuses a character string containing Information
  Separator 1 (0x1F) (`packages/types/src/tlv/TlvString.ts:78-81` at
  `862ad75f`); `tlv.Encoder.PutUTF8` writes it, and a peer reading the
  string cuts it there. Case:
  `TlvStringTest.ts` "throws an error if a character string contains
  Information Separator 1 (0x1F)". Route: refuse (or cut) the string in
  the encoder's checked path and decide what a host value with an IS1
  becomes.
- **A write keeps the FabricIndex its caller supplies.** matter.js encodes
  a fabric-scoped struct for a write interaction without its FabricIndex,
  even when the value carries one (`TlvObjectTest.ts` "strips fabricIndex
  for write interaction even when caller provided a value",
  `forWriteInteraction`); `spec.EncodeJSON` writes it when present. The server overwrites it with the accessing
  fabric, so the wire difference is the field's bytes. Route: strip field
  254 on the controller's write encoding.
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

- **F-db021da0-28: BridgedDeviceBasicInformation serves NodeLabel and SerialNumber whatever the host set.** Both are optional in the model (`packages/model/src/standard/elements/bridged-device-basic-information.element.ts:30`, `:40` at `db91886c`); that matter.js lists an optional attribute only when its state holds a value was the fix's reading of `ValidatedElements.ts:247-279` and was not repeated (unverified). Here NodeLabel is always served, empty when the host gave none (`cluster/core/bridged_device_basic_information.go:242`), and SerialNumber is filled from the UniqueID when the host gave none (`:176-178`) — the pair matter.js warns about, "uniqueId and serialNumber shall not be the same" (`basic-information-validators.ts:42-44`). A VendorID of 0 or above 0xFFF4 and a ProductID of 0 are warnings here (`:281-301`) where matter.js's validator, which the bridged server runs (`BridgedDeviceBasicInformationServer.ts:45`), throws (`basic-information-validators.ts:32-40`). The code gives Apple's HAP mapper as the reason for SerialNumber, as the root's `BD-Matter-BasicInfo-SerialNumberAlwaysServed`; for NodeLabel it gives none. Not decided: follow matter.js, or a `by_design` entry with the reason. The NodeLabel and SerialNumber half is closed — the bridged server lists an optional attribute only when its state holds a value, as matter.js (`packages/node/src/behavior/cluster/ValidatedElements.ts:252`, skip `:270-275`, add `:277-278` at `db91886c`), and backfills nothing but UniqueID (`BridgedDeviceBasicInformationServer.ts:39-43`) (`09c32c85`); the root serves SerialNumber only when stated (`5e97e2a1`). The VendorID / ProductID half was not part of the decision and stays open.
- **F-db021da0-44: a hand-off LevelControl whose port is also the endpoint's source notifier is told of a host change on two subscriptions whose order the host decides.** The bridge subscribes the endpoint's source notifier for the paths of the source's own cluster (`bridge/subscribe.go:2091-2120`), and a LevelControl server without the transition engine subscribes to its port's notifier itself once it has a change listener (`reconcileHost`, `cluster/levelcontrol/levelcontrol_server.go:611-635`), handing a notification to its forwarded callbacks before its listeners (`onHost`, `:586-607`). When port and source are one notifier, the bridge's callback and the server's are two callbacks of the host's notifier, in the order the host calls them. By the fix's reading the server's change, when it comes first, advances the version and takes the value into the notification's memory (`quieterChanged`, `bridge/subscribe.go:2472`; `settlerFor`, `:2495`), so the notification after it finds nothing moved and reports nothing; with the bridge's half of the fix alone that showed as an advance without a report in 7 of 60 runs of `bridge:TestHostChangeAdvancesOnceOnAHandOffServer`, in a wiring where the server forwards the notifier. For the wiring of this row nothing was run, and the reading was not repeated (unverified). matter.js has one datasource per behavior, whose commit advances and broadcasts together (`packages/node/src/behavior/state/managed/Datasource.ts:1456-1457`, `:1319` at `db021da0`). Who would see it: a subscriber of CurrentLevel on such a device misses a host change until the next one. Fix: one subscription per host notifier and endpoint, or the settlement told which callback comes last. Not reproduced — a run of exactly this wiring (a fifth sub-test of `bridge:TestHostChangeAdvancesOnceOnAHandOffServer`, the port's own notifier as the endpoint source's) passed 300 runs, 100 under `-race`: one advance, one report, and a notification that moved nothing advances nothing. Both callback orders are inferred from Go's random map iteration over the runs (the test notifier keeps its callbacks in a map, `bridge/write_notifier_version_test.go:29-57`), not instrumented; that both callbacks were registered when it fired was not asserted. The row stays as "not reproduced".
- **F-db021da0-46: the hand-off advance of LevelControl and ModeSelect moves a version no controller reads.** A note, not a wire gap. The dispatcher serves a server's own version only on the root and the Aggregator (`ownDataVersion`, `endpoint/dispatcher.go:39-45`); on every other endpoint the served version is the endpoint's (`clusterDataVersionFor`, `:55-63`), and `clusterDataVersion` (`:24-29`) has no caller outside tests. LevelControl and ModeSelect are mounted on neither, so the rule `53c68d85` gave their own trackers — a command handed to the host's port advances when the value it leaves differs from the one the last host notification read — and the tests that pin it hold `MatterDataVersion()`, which the wire does not carry. On the wire the bridge's command commit advances the endpoint's version once for the same case (`BD-Matter-Invoke-HoldsHostReports`). Fix: none for the wire; the tests say which version they hold, or the trackers of servers that are never served by them go. (`c1028573`) `spec.Server`'s `ServerConfig.DataVersion` and `MatterDataVersion` state that the wire carries a server's own version on the root endpoint and the Aggregator only; LevelControl's and ModeSelect's own trackers and the tests that hold their `MatterDataVersion()` say nothing of it yet (`cluster/levelcontrol/levelcontrol_server.go`, `cluster/modeselect/modeselect_server.go`). Every host-owned tracker is `Deprecated:` — LevelControl's, ModeSelect's and modebase's `Config.DataVersion`, `HeldConfig.DataVersion`, `MatterDataVersion`, `spec.ServerConfig.DataVersion` and the server `Config.DataVersion` fields that pass one in; the row closes when they are removed after the deprecation window.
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
- **R2-P6-par-0444: a fabric-scoped event that is not fabric-sensitive is not filtered by a fabric-filtered read.** matter.js filters a fabric-sensitive event to the accessing fabric whatever the read's FabricFiltered flag (`packages/protocol/src/action/server/EventReadResponse.ts:344-352` at `db91886c`), and a fabric-scoped event that is not fabric-sensitive only when the read is fabric-filtered (`:353-364`); the module has the first rule only (`im/read.go`). No effect at this pin — no such event in the snapshot; held by `im:TestEveryFabricScopedEventIsFabricSensitive`, which fails when one appears.
- **R2-P6-sec-1103 (follow-on): a requester a server's `contract.ClusterDescription.ReadAccess` refuses (`contract.ReadAccessDeclarer` before v0.36.0) is answered UNSUPPORTED_ACCESS for an attribute the server does not list, before its existence is known.** matter.js answers UNSUPPORTED_ATTRIBUTE before the attribute's read-level check (`packages/protocol/src/action/server/AttributeReadResponse.ts:263-266` before `:272` at `db021da0`). Fail-closed; the capability is the module's own (`BD-Matter-ReadAccessCapability`).
- **R2-P6-acl-0402 (follow-on): the accessing-fabric stamp of a written fabric-scoped entry finds the field by its Go name `FabricIndex`.** A host struct that names field 254 otherwise passes unstamped (`endpoint/dispatcher.go` `WriteAuthorized`), while `contract/matter.go`'s `MatterWrite` doc states the condition. matter.js injects the accessing fabric into every decoded write (`packages/protocol/src/action/server/AttributeWriteResponse.ts:466-473`, the comment `:471` at `db021da0`). No in-tree server is exposed.
- **R2-P6-wire-0442 (follow-on): a write to a cluster without a definition hands the server the bridge's undecoded value.** `writtenHeld` answers Success without a definition (`endpoint/dispatcher.go`), so a host server without one receives the bridge-private `undecodedValue`; the module does not refuse it.
- **The sealed store's v11 baseline is a hand list.** `store` `TestSecretsAddedAfterV11ShipAnUpgradeStep` holds `sealedAtBaseline` equal to the sealed lists at `fcfbcb3c`; that it is exactly v11's rests on v11 being unreleased with all of them (the canary `f4de428e`, the RI key `425207e1`, the same day), not on a tag. The guard proves an upgrade step by the name of a package test, not by what it does; adding a secret together with its baseline line passes — only review stops that.
- **R2-P6-fsm-2109: the controller takes a granted MaxInterval unchecked — not performable.** Missing input: the peer's IdleModeDuration, which the SubscribeResponse does not carry. Both references accept the granted value: matter.js decodes the response straight into its subscription (`packages/protocol/src/action/client/ClientInteraction.ts:1099`, `:1101-1109` at `db021da0`; the timeout `subscription/PeerSubscription.ts:38-39`), and connectedhomeip's client takes `GetMaxInterval(&mMaxInterval)` unchecked (`src/app/ReadClient.cpp:1122` at `6170af84`) and uses it for the liveness timeout (`:1032`). connectedhomeip's publisher may grant more than the ceiling by design: `src/app/ReadHandler.cpp:780` `maxIntervalCeiling = std::max(GetPublisherSelectedIntervalLimit(), mMaxInterval)`, the limit being 3600 s (`ReadHandler.h:58`) or, on an ICD, `max(IdleModeDuration, 3600)` (`ReadHandler.cpp:42-50`). A client clamp or refusal at `max(ceiling, 3600 s)` would refuse those devices (inferred). Register only.
- **R2-P6-par-2156: the status budget of a write chunk with a wildcard-endpoint path — not performable.** Missing input: the device's endpoint count, which is the number of statuses such a write is answered with. matter.js budgets one status per AttributeDataIB by the request path (`maxStatusSizeOf(path)`, `packages/protocol/src/interaction/InteractionMessenger.ts:103-105`, `:1344-1346`, `:1376-1381` at `db021da0`); connectedhomeip reserves for the MIC and the request's TLV overhead only (`src/app/WriteClient.cpp:183-204` at `6170af84`). The budget of `client/interaction`'s write chunking holds for concrete paths only. Register only.
- **R2-P6-fsm-1915: one OTA update at a time, and any progress of its transfer keeps the slot.** Any change of the BDX transfer counter counts as progress (`isTransferring`, `controller/internal/updates/manager_attempts.go`, and the queue loop, `manager_queue.go`); a commissioned node that negotiates a block size of 1 and queries a block every few minutes keeps the single slot. Not changed: an overall deadline or a minimum rate would be a decision. This module's own; whether matter.js behaves the same was not read (unverified).
- **N-fabric-2 (stored-subscriptions half): whether a removed fabric's stored server subscriptions are swept is not performable here.** The reconcile (`node/fabric_state.go`) does not sweep `matter_server_subscriptions`; whether a row of a gone fabric is loaded or re-established is decided by the bridge's load and re-establish path (`bridge/subscription_persistence.go`), the input this check did not have. Recorded.
- **Descriptor TagList: a host that enables it can serve a manufacturer tag without a label.** `EnableTagList` and `AddTags` (`cluster/core/descriptor.go`, off by default) take a tag with an `MfgCode` and no `Label` and do not refuse it. A manufacturer's tag needs a Label in CHIP's data model (SemanticTagStruct field 3), and matter.js relaxes it to O (under a TODO on a MfgCode that is not null, `support/models/src/local/semtag.ts:9-22` at `db91886c`) — the class (ii) entry `semtag.Label` below. Whether the served struct is held to the generated definition's conformance anywhere else was not read. Fix: the module refuses such a tag. 
- **R2-P6-doc-3084 (OTA requestor image): the OTA requestor keeps its downloaded image in a file, outside the persistence seam.** `cluster/core/ota_requestor_query.go` stats, opens and removes the image file directly (`os.Stat`, `os.Open`, `os.Remove`). ADR 0026 principle 7 named it one of two residues to move behind a seam; the seam landed (`store.Port`, `store/memstore`) and this one stayed. A host on a non-file store still needs a file system for the image.
- **R2-P6-doc-3084 (DCL snapshot fetch): the DCL snapshot is written to files, outside the persistence seam.** `internal/dclfetch/dclfetch.go` (moved there from the snapshot package by #175) writes with `os.MkdirAll` and `os.WriteFile`, the second residue ADR 0026 principle 7 names.
- **R2-P6-sec-2412 (follow-on, client stack): a handshake of an updated fabric that completes after the sweep's context ended is adopted and not closed.** On the client stack the sweep waits for a connection process only as long as its own context lives (`client/peer/connection.go:392-405`); a handshake of the fabric that completes after that is adopted (`:1463-1466`, `:1496-1505`) and not closed (`node/client.go:399-419`). Read, not run. The context is the UpdateNOC command's, or the owed-event delivery's at start; the window is the time the process needs to unwind after its cancel (inferred). Fix: wait on the process's end alone, or walk the sessions again after the wait.
- **R2-P6-sec-2401 (limit half): the node's own ACL entry can take a fabric's list past AccessControlEntriesPerFabric.** As matter.js: `packages/node/src/behaviors/web-rtc-transport-requestor/WebRtcTransportRequestorServer.ts:81-91` builds `[...acl, entry]` and sets it; the validation wired to `acl$Changing` (`packages/node/src/behaviors/access-control/AccessControlServer.ts:72`) returns at `:154-156` (`if (!hasRemoteActor(context)) return;`) before the limit check `:178-181` (at `db021da0`), so a local change is not held to the limit (inferred: that the node's own `setStateOf` carries no remote actor was not read), and a later controller write of a list longer than the limit is refused at `:179-180`. connectedhomeip refuses: `AccessControl::CreateEntry` checks `(count + 1) <= maxCount` (`src/access/AccessControl.cpp:252-257` at `6170af84`). The node's own Operate entry (WebRTC requestor, OTA provider) is appended the same way (`node/local_acl.go`); an administrator whose list is then full must drop an entry before any whole-list write succeeds (ResourceExhausted). Kept as matter.js. Candidate for a later unit (*Ahead*): serve AccessControlEntriesPerFabric with headroom for the node's own entries, so a controller's four are never used up — a separate decision.
- **R2-C2-store-1204: the OTA requestor keeps UpdateInProgressDetails.Location of a removed fabric.** `fabricRemoved` drops the removed fabric's defaults, active providers, selection and deferred announcements, not the update in progress: at the next start NotifyUpdateApplied and the Busy-retry query go to whichever node then holds that (fabric index, node id) (`cluster/core/ota_software_update_requestor.go`, `cluster/core/ota_requestor_query.go`). As matter.js: it keeps `updateInProgressDetails` until the next start and then uses its `location` for NotifyUpdateApplied and the Busy-retry query, and the file has no fabric-removal handling (`packages/node/src/behaviors/ota-software-update-requestor/OtaSoftwareUpdateRequestorServer.ts:241-244`, `:255-278`, `:292-302`, `:1246`, `:1278` at `db91886c`). A gap of matter.js's, mirrored; the row closes when matter.js drops the location with its fabric, and the mirror follows. Recorded.
- **R2-C2-wire-0551 (rest): `client/interaction` returns a command response without its mandated fields as Success.** `im.UnmarshalInvokeResponseTLV` discards such a response when the fields reader refuses the empty structure with a typed `StatusCodeError`, but `client/interaction`'s reader `readFields` (`client/interaction/invoke.go:355-360`) never refuses `{}`, so `Invoke` / `InvokeBatch` still answer Success without fields. matter.js decides by the response schema (`responseSchema !== TlvVoid`) and reports NoCommandResponse (`packages/protocol/src/action/client/ClientInteraction.ts:571-576`, `:636-664` at `b25ed960`). The Go trigger is also narrower (a typed reject of `{}` versus any non-void schema).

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

- **F-db91886c-13: a requester without read access learns whether an endpoint or a cluster exists.** matter.js checks the View privilege before it answers the existence statuses (`packages/protocol/src/action/server/AttributeReadResponse.ts:250-252` before `:255-267` at db91886c), connectedhomeip likewise (`src/app/reporting/Engine.cpp:159` before `:163` at 6170af84). `endpoint.TopologyDispatcher.AttributePathStatus` answers UNSUPPORTED_ENDPOINT and UNSUPPORTED_CLUSTER before the access check (`endpoint/dispatcher.go:345-350` before `:364` at a76c59c1f), so a requester the ACL refuses is told which endpoints and clusters exist. Unchanged (B6 did not move it); found as a side finding, not yet compared with R2-P6-sec-1103, whose attribute half is the same order question. Fix: the access check of the cluster before the endpoint and cluster existence statuses, with parity cases for a refused requester on a missing endpoint and a missing cluster. The check is per cluster: it asks for View at the path's endpoint and cluster — the cluster's own location, or the endpoint and cluster of the path where it does not resolve (`:240-247`, `#authorize`, `:463-484`) — once per concrete path, and no attribute enters it. A requester without View there is answered UNSUPPORTED_ACCESS whether or not the endpoint exists (`:472-472`; a missing endpoint is judged as one without device types, `packages/node/src/behavior/context/server/RemoteActorContext.ts:276-285`), one with View UNSUPPORTED_ENDPOINT (`:255-257`). So the fix is one View check on the endpoint and cluster ahead of both existence statuses; the attribute's own read level stays behind UNSUPPORTED_ATTRIBUTE (`:263-266` before `:272`), which is R2-P6-sec-1103's half.
- **F-db91886c-12: the accessing fabric is stamped by field name at the top level only, matter.js stamps field 254 at any depth.** Recorded 2026-12-06, not fixed. matter.js injects the accessing fabric into a written value by field id 254 in every struct it decodes, at any depth and through a nullable (`packages/protocol/src/action/server/AttributeWriteResponse.ts:477-484`, `packages/types/src/tlv/TlvObject.ts:299-319`, `TlvArray.ts:85-96`, `TlvNullable.ts:111-116` at db91886c). go-fabric stamps the field named `FabricIndex` of the written struct or of each list element, and nothing nested inside them (`stampAccessingFabric`, `stampable`, `stampedCopy`, `endpoint/dispatcher.go:2244-2308` at 4d2b16702). Unverified: whether any writable fabric-scoped attribute carries a nested struct with a field 254, the only case in which the two differ on the wire. Triage: the next write-path wave.
- **F-db91886c-20: a stated default the base gives without operational support keeps it, where matter.js takes the SelectDefaultValue fallback.** Found in the #822 citation read (block `device/defaults_fallback.go:20`, 2026-12-18); recorded, not fixed. At the pin matter.js's ClusterDerivation takes an explicitly given default first, then a known default when the base states none, and otherwise SelectDefaultValue not only when no base default states a value but also when one does and the scope has no operational support for the attribute (`packages/node/src/behavior/internal/ClusterDerivation.ts:166-180`, the choice `:176-179`, at db91886c). The kit's fallback gives SelectDefaultValue only to an attribute the generated server holds no value for (`fillSelectDefaults`, `device/defaults_fallback.go:98-117` at 1edae214a), so a default the definition states is kept whatever the scope's support. Unverified: which attributes a generated server lists without operational support in matter.js's sense, the only case in which the two differ. The note's second change at the pin — a nullable struct or bitmap without a stated default is null (`packages/model/src/logic/SelectDefaultValue.ts:144-152`) — the kit already follows (`selectDefault`, `:121-124`, null for every nullable attribute without a value). 

## matter.js pin effbe2151 — open items (2026-12) Gaps found with the certification cases. matter.js lines are
at effbe2151, Go lines at c69d2dfad. Closed entries move to
`matter_behaviour_findings_closed.md`, same section.

- **F-effbe2151-2: OTA requestor: a rejected HTTPS fetch ends the download without a DownloadError event.** The state is Downloading by then and returns to Idle with reason Failure, but no DownloadError is emitted (the `otaFetchRejected` branch of `cluster/core/ota_requestor_query.go`), as matter.js rethrows the error to the query's handler (`OtaSoftwareUpdateRequestorServer.ts:934`, `:641-646` at `effbe2151`). Core §11.20.7.7 asks for the event on an error during a download. No certification case that checks it was found (only TC-SU-2.2 was read), so ADR 0037 does not reach it. Found in the certification wave.
- **F-effbe2151-3: OTA requestor: DownloadProtocolNotSupported returns to Idle with reason Success.** As matter.js (`OtaSoftwareUpdateRequestorServer.ts:700-707` at `effbe2151`); connectedhomeip reports Failure (the default branch of its QueryImage response handler) and Core §11.20.3.2 names the status an error. No certification case that checks it was found (only TC-SU-2.2 was read), so ADR 0037 does not reach it and matter.js's answer stays. Found in the certification wave.
- **F-effbe2151-4: Joint Fabric Administrator: nobody receives the ICAC of an AddICAC.** `cluster/jointfabric.Administrator` checks the ICAC and answers OK, but `AdministratorPort` has the CSR alone, so a host cannot take the certificate from the server. connectedhomeip hands its delegate the ICAC, the materials for its commissioner (ICAC, root, IPK) and the announcing administrator's node id; a refused store answers InvalidICAC, a refused push FAILURE with AddICAC open again (`src/app/clusters/joint-fabric-administrator-server/joint-fabric-administrator-server.cpp:535-625`, `src/app/server/JointFabricAdministrator.h:41-62` at `043d5633`; the IPK it pushes is its test default). matter.js's server is the empty subclass (`BD-chip-JointFabricAdministrator-RulesInServer`). Fix: a port method that takes the ICAC and can refuse it, and the two answers. Found in the chip lift to `043d5633`.
- **F-effbe2151-5: AccountLogin: LoggedOut carries no FabricIndex.** matter.js's model declares the field Node alone (`packages/model/src/standard/elements/account-login.element.ts:21-24` at `effbe2151`), so the generated payload has no fabric and implements no `contract.FabricEvent`; connectedhomeip's payload is fabric-scoped and carries field 254 (`zzz_generated/app-common/clusters/AccountLogin/Events.h:49-66` at `043d5633`). The schema values are matter.js's; closed when its model gains the field.
- **F-effbe2151-9: the client writes FabricIndex 0 into a fabric-scoped struct.** A generated struct always encodes field 254 (`cluster/spec/accesscontrol/definition_gen.go`, `AccessControlEntryStruct.EncodeTLV`), so a value whose FabricIndex the caller left at zero goes out with 0 in a write. connectedhomeip encodes the field for reads alone: `EncodeForWrite` passes no accessing fabric and `DoEncode` then leaves it out (`zzz_generated/app-common/clusters/AccessControl/Structs.ipp:215-217` at `043d5633`; `kFabricIndex`, `:251-253`). Core §7.13.6 keeps the field out of a write, and §7.19.1.9 has the server ignore one that is there, so on a conforming server the entry is the writer's own fabric's either way; no device that refuses it is known. Fix: the client leaves field 254 out of a written fabric-scoped struct. The server side is right as it is: 0 is replaced by the session's fabric like any other index (`node:TestInteractionProtocolParityMatterJS`), and no fabric-scoped attribute keeps the bridge's stand-in (`endpoint:TestEveryFabricScopedAttributeIsStamped`).

## Tier 3 — LOW

### T3-P35-1 — a write value of the wrong Go type gets three different statuses

- **Where:** FAILURE from `cluster/core/access_control.go:668`, `bridged_device_basic_information.go:456`, `general_commissioning.go:402`, `network_commissioning.go:234`; CONSTRAINT_ERROR from BasicInformation and Binding through the convention `cluster/specserver/write.go:126-128`; INVALID_ACTION from `cluster/core/identify.go:451-455`.
- **matter.js at 862ad75f:** the node's write path validates through `ValueValidator`, whose `DatatypeError` extends `ValidateError` with the default `Status.InvalidDataType` (`packages/protocol/src/action/errors.ts:55-72`); the older TLV-schema path answers `ValidationDatatypeMismatchError` → `Status.InvalidAction` (`packages/types/src/common/ValidationError.ts:31-38`). Neither is FAILURE.
- **Unverified:** whether a wire write can reach a Go server with a value of a type the attribute does not hold — the bridge decodes by the attribute's schema, so these may be unit-level paths only. The status assertions pin today's answers (`TestBasicInfo_WriteNodeLabelWrongType` and siblings) so a change is visible; the rule — one status, matter.js's INVALID_DATA_TYPE on the node path — is open.
- **Measured 2026-11-05 (attempt reverted):** the "wrong Go type" convention of `cluster/specserver/write.go:122-128` also carries a wire case — `bridge.undecodedValue` (`bridge/attribute_value_reader.go:108-114`), the value the attribute's decoder refused (a label over its max, a string cut at an IS1), which the server's write check answers CONSTRAINT_ERROR because it is of no attribute type; matter.js answers a value its TlvSchema rejects with CONSTRAINT_ERROR too (`AttributeWriteResponse.ts` #decodeWithSchema, cited there), and the ported cases `bridge:TestNodeLabelWriteBoundsTheLengthBeforeIS1` (TlvString.ts:57-69), `bridge/attribute_value_reader_userlabel_test.go:87` and `cluster/spec:TestValueValidatorParityMatterJS/still_rejects_a_wrong-datatype_value_on_a_client_peer_write` (ValueValidatorTest.ts:478-480) assert CONSTRAINT_ERROR. Switching the convention to INVALID_DATA_TYPE therefore breaks three matter.js-asserted cases and 20 module tests; the write-path wave has to separate the undecoded wire value (CONSTRAINT_ERROR, as matter.js) from a host-side Go value of the wrong type before the statuses can be unified, and read what matter.js's node path answers a TLV element of another type on the wire (the decoder's error, not the validator's) at the pin.
- A controller's written value is held to the attribute's type, nullability and constraint by the cluster's definition in the dispatcher, before any server runs, and refused there with CONSTRAINT_ERROR (`spec.CheckWritten`, `cluster/specserver/written.go:100-114`; `writtenHeld`, `endpoint/dispatcher.go:520`); a value the definition did not decode is not judged there. For a cluster with a definition the servers' own statuses above are therefore a host-side matter; that no wire write reaches them any more was not measured (unverified). Of the lines under "Where", `bridged_device_basic_information.go:456` and `cluster/specserver/write.go:126-128` hold; the Breadcrumb refusal is `general_commissioning.go:528` and InterfaceEnabled's `network_commissioning.go:252` now; `access_control.go:668` and `identify.go:453-457` are other lines today and were not located again.
- GeneralCommissioning (Breadcrumb) and GroupKeyManagement (GroupKeyMap) answer an attribute write's value of the wrong Go type with INVALID_DATA_TYPE for the path, the status matter.js's write validation gives a value of the wrong datatype (`packages/protocol/src/action/errors.ts:55-57` at `db021da0`); a command payload of the wrong Go type keeps INVALID_COMMAND. Whether a wrong TLV type from the wire reaches these servers as a wrong Go type was not traced (unverified). The other sites under "Where" are unchanged.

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
- `semtag.Label` (conformance, CHIP `mfgcode!=null,o`, ours `o`; behaviour depends on it where a host enables the Descriptor TagList and lists a manufacturer tag without a label) — see `internal/chipdm/acknowledged.go`.
- `*.cluster.0x0201.response.0x01` (level cross-check, presence at levels 1.4, 1.4.1, 1.4.2: CHIP absent, ours present; Thermostat GetRelayStatusLogResponse without its request in matter.js's model at v0.13.0, v0.14.0 and v0.16.0, dropped at v0.17.0; nothing served depends on it) — see `internal/chipdm/levels_acknowledged.go`.

### Device type validation — open departures

What `endpoint.ValidateDeviceTypes`
([ADR 0016](../../docs/adr/0016-device-type-validation.md)) finds in what
the module builds itself (`endpoint/devicetype_module_test.go` pins each).

## Verified sound (no action)

- **A peer that establishes a new CASE session does not end the controller's older sessions with it.** They go by the node layer (StartUp, ShutDown, an armed peer) or by failing traffic. As matter.js: `#evictExcessSessionsFor` counts only the sessions the peer established against `MAX_SESSIONS_PER_PEER` = 5 and closes the least recently used of those (`packages/protocol/src/session/SessionManager.ts:697-725`, `:703-708` at `db021da0`), so a new CASE session of the peer closes an older one only as the sixth; connectedhomeip evicts only when the session table is full (`src/transport/SecureSessionTable.cpp:73-80` at `6170af84`). Held by `fabrictest:TestControllerRecoversFromASilentRestart/subscription/device_resumes` (the session from before the restart is neither lost nor closed).
- **GroupcastTesting keeps one FabricUnderTest for the node.** Any fabric's command replaces or clears it, as matter.js (`packages/node/src/behaviors/groupcast/GroupcastServer.ts:455-475` at `effbe2151`). Mirrored; no `by_design` entry. The removal of the fabric under test ends the test, ahead of matter.js: BD-Matter-FabricEndsItsWork.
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
