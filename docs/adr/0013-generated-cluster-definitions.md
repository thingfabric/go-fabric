# ADR 0013 — Cluster definitions generated from the matter.js model

- **Status**: Accepted. Note (2026-11-18, review II, R2-P6-doc-3076, -3081,
  -3314, -3315): the tables of "What stays as it was" and the migration
  list are as of the ADR's writing. Since then `schema/timed.go` and
  `schema/writable.go` are tables generated from the snapshot
  (`schema/timed_gen.go` lists all eleven timed DoorLock requests;
  `schema/attribute_access_gen.go`); `device.WithServer` was removed in
  v0.16.0 for `device.HostServer` (`device/options.go`); `wire.Groups` is
  removed, ScenesManagement's stub is the one left in `cluster/wire`; the
  DoorLock server serves PIN, RID, FGP, FACE, WDSCH, DPS, COTA, USR, YDSCH,
  HDSCH and UBOLT (`cluster/lock/doorlock_server.go`, `servedFeatures`);
  `cluster/onoff.Server` is a self-held OnOff server; LocalizationConfiguration,
  TimeFormatLocalization and UnitLocalization have servers in
  `cluster/core`; and `WebRtcTransportRequestorServer.ts`'s session logic
  is ported in `cluster/camera` (`requestor.go` cites it, with a parity
  test), and that sentence's matter.js half holds at `db021da0` as it
  did at `862ad75f`. Since the amendment of 2026-12-06 the migration list
  states the end state of wave v0.36.0, row by row.
- **Date**: 2026-10-06
- **Related**:
  [`../matterjs-comparison.md`](../matterjs-comparison.md) §6 ("Cluster
  servers generated from the model"),
  [`../matter-parity-contract.md`](../matter-parity-contract.md),
  [ADR 0011 — certifiability is a goal](./0011-certifiability-is-a-goal.md)

## Context

Writing the ten application servers of the Matter 1.6.1 pass (`cluster/alarm`,
`cluster/fan`, `cluster/pump`, `cluster/opstate`, `cluster/modebase`,
FlowMeasurement, …) showed that most of each server is transcription of the
matter.js model: id constants, revisions, name tables, attribute / command /
event lists driven by conformance and the declared features, FeatureMap and
ClusterRevision reads, the write checks (type width, nullable bounds, enum
membership including feature-gated values, numeric constraints, write
privilege), event priorities, the wire encoders of the structured payloads,
and the parity tests that hold all of that against the snapshot. Every one of
those is a place to mistype an id or a bound; none of it is a decision. What
is a decision — the host port and the cluster's rules (a coupling, a state
machine, which tags a mode list must carry) — is a small part of each file.

matter.js has the same split and draws the line in the same place: its
cluster types (`packages/types/src/clusters/*.ts`) are generated from the
model by `support/codegen`, and `ClusterType(model)` builds their runtime
metadata from the model at load; its behaviors
(`packages/node/src/behaviors/<name>/*Server.ts`) are written by hand and
inherit the rest — `ValidatedElements` decides which elements a feature
selection makes present, `ValueValidator` checks a written value,
`TlvOfModel` encodes a payload. For many clusters
(`HepaFilterMonitoringServer`, `PumpConfigurationAndControlServer`, …) the
hand-written part is empty.

The snapshot could not feed a generator: `parity/schema.json` carried the
element files' text only — no datatypes, no command or event fields, and a
derived cluster (the ModeBase, OperationalState, ConcentrationMeasurement,
ResourceMonitoring and AlarmBase families) listed its inherited elements
without their types and access.

## Decision

1. **The extract carries the resolved model.** The extractor reads matter.js's
   operational model (`Matter` from `@matter/model`) next to the element
   text and adds, without changing a byte of what was there, an `effective`
   object to every attribute, command, event and feature — type, metatype,
   primitive, conformance as matter.js's own AST, access, quality,
   constraint, default, command and event fields, response linkage,
   priority, feature title — with inheritance resolved through matter.js's
   `effective*` accessors; a `datatypes` list per cluster (enums with values
   and conformance, bitmaps with bit ranges, structs with fields), `base` for
   a derived cluster, `globalDatatypes`, and `definitions` — the datatypes of
   the id-less definition clusters other clusters reference by
   `Owner.Name` (WebRtcTransportDefinitions, added by brief 26-A1 on
   2026-10-27, so the WebRTC transport sessions and ICE candidates carry
   their fields). It refuses to emit when a raw
   element has no operational model. The snapshot grows from 525 KB to
   3.4 MB; it is test data and generator input, never linked into a host.
2. **One generated package per cluster** under `cluster/spec/<name>/`,
   written by `script/clustergen` into `definition_gen.go` (marked `Code
   generated … DO NOT EDIT.`, never mixed with hand-written code): the
   cluster's ids; typed enums and bitmaps with their value constants
   (feature-gated values keep their conformance); structs, command request /
   response and event payloads with TLV codecs; `Definition`, a
   `spec.Cluster` holding every element's type, conformance AST, access,
   quality, constraint and default; and an `init` that registers the
   definition. Only the clusters a server is built on are committed (the list
   is `script/clustergen/clusters.go`); every other cluster is generated and
   compiled by a test instead.
3. **A small hand-written runtime, `cluster/spec`**, is the matter.js
   machinery the definitions plug into:
   - `Conformance.Applicability` — matter.js's `computeApplicability`;
     `CheckFeatures` — the feature-selection check (`FeatureSelectionErrors`:
     choice groups such as "O.a+", disallowed and dependent features);
   - `New(def, Options{Features, Attributes, Commands, Events})` → an
     `Instance`: an element is present when its conformance is mandatory for
     the selection, or optional / conditional and declared by the host
     (`ValidatedElements`); declaring a disallowed or undefined element is an
     error. The instance answers AttributeList, AcceptedCommandList,
     GeneratedCommandList (responses of the accepted requests), EventList,
     FeatureMap, ClusterRevision, the reportable (non-fixed) attributes, the
     read / write / invoke privileges, timed commands, event priorities and
     enum membership, under the method names of the `contract` interfaces so
     a server can delegate or embed;
   - `Instance.ValidateWrite` — `AttributeWriteResponse` + `ValueValidator`:
     UNSUPPORTED_ATTRIBUTE, UNSUPPORTED_WRITE (access "R" or quality "F"),
     CONSTRAINT_ERROR for a value outside its width, its nullable range, its
     constraint (sibling references resolved through the server), its enum's
     conformant values or its bitmap's defined bits;
   - the TLV codec helpers a generated `EncodeTLV` / `DecodeTLV` is a
     straight sequence of, encoding as `TlvOfModel` does and rejecting what
     its schema rejects (INVALID_COMMAND for a missing mandatory field or a
     wrong TLV type, CONSTRAINT_ERROR for a value or length outside its
     bounds);
   - a registry the bridge decodes generated request payloads through, and
     the `spec.Encodable` / `spec.ResponsePayload` interfaces its value and
     response writers encode generated values through;
   - `cluster/spec/spectest`, the parity assertions as a reusable helper:
     `CheckDefinition` (definition against the snapshot), `CheckServer`
     (a server's lists, globals, privileges and read-only writes against
     the definition's conformance) and the codec round trips.
4. **A server author writes the host port and the rules — nothing else.**
   `cluster/filter` (HepaFilterMonitoring, ActivatedCarbonFilterMonitoring)
   is the first server written that way; `cluster/pump` and
   `cluster/modebase` were migrated onto their definitions without a change
   to their public API or their tests.
5. **Generation runs from `make generate-matter-schema`**, after the schema
   maps. Three tests guard it: golden files for representative clusters
   (`script/clustergen/testdata`), a test that the committed packages are
   what the generator makes of the committed snapshot, and a test that
   generates **every** cluster of the snapshot into a scratch module, vets it
   and round-trips every matter.js wire fixture
   (`bridge/testdata/application-wire-fixtures.json`) through the generated
   codecs byte for byte.

### What stays as it was

- `schema/` keeps its generated maps; the hand-written `writable.go`,
  `timed.go` and `invoke_privilege.go` tables stay — the definitions carry
  the same facts, and a server built on one answers them itself
  (`MinWritePrivilege`, `MinInvokePrivilege`, `ValidateWrite`), but the
  dispatcher's schema-side gates cover servers that are not, and replacing
  them is a change to every cluster at once. Diffing the three against
  tables computed from the snapshot's effective access over every cluster
  the module ships (2026-10) found them not identical, so they stay:
  `invoke_privilege.go` matches exactly; `timed.go` omits eight DoorLock
  requests matter.js marks "T" (Toggle, UnlockWithTimeout, SetUser,
  ClearUser, SetCredential, ClearCredential, SetAliroReaderConfig,
  ClearAliroReaderConfig — the server serves none of them, and a generated
  gate would answer NEEDS_TIMED_INTERACTION where the server answers
  UNSUPPORTED_COMMAND); `writable.go` matches on every cluster it lists
  except FeatureMap and ClusterRevision, which it leaves to the dispatcher
  on purpose, and lists no read-only attributes for fifteen shipped
  clusters (Binding, LocalizationConfiguration, DiagnosticLogs,
  BridgedDeviceBasicInformation, ModeSelect, the four ModeBase clusters,
  Groupcast, the two filter-monitoring clusters, ValveConfigurationAndControl,
  ClosureControl), whose servers answer such a write themselves — a
  generated gate would also skip their read-only attributes on a wildcard
  write, which today reach the server.
- *(Withdrawn by the amendment of 2026-12-06: the servers speak only their
  generated types.)* The migrated servers keep their hand-written wire types where the bridge
  and their tests already speak them (`cluster/wire.ChangeToModeRequest` /
  `Response`, `ModeOptionStruct`); a generated equivalent exists and round-
  trips the same matter.js fixtures, and moving the bridge onto it is a
  per-cluster follow-up, not a precondition.
- A write of a value whose Go type the attribute does not hold is
  CONSTRAINT_ERROR, as every server in the module answers it; matter.js's
  decoder rejects such a TLV before validation with an error that is not
  status-coded at all.

## Consequences

- An unimplemented cluster costs its rules. The two filter clusters are one
  373-line file (252 lines of code) with no hand-written id, list, codec or
  write check; the comparable hand-written family server, `cluster/modebase`,
  was 577 lines (395 code) before its migration, `cluster/pump` 689 (508).
- A transcription defect has nowhere to live in a generated element: an id,
  a bound or a conformance that drifts from matter.js fails
  `CheckDefinition` or the currency test.
- The snapshot is several times larger; parity tests read it through an index
  built once per test binary (`internal/paritytest`), not once per check.
- Each committed generated package is a package of its own with a coverage
  floor; its generated test round-trips every codec and holds the definition
  against the snapshot, which covers it fully.

## Amendment of 2026-10-25 — a definition for every snapshot cluster

Brief CL §1 (go-fabric-server S3 Q20; owner decision of 2026-10-25):
**every snapshot cluster has a definition and a generated server unless the
comparison names a hand-written one.** Decision 2's committed set was the
clusters a server is built on; it is now the whole snapshot, in two lists
of `script/clustergen/clusters.go`:

- `committed` — a definition and the generated server (`server_gen.go`:
  State, Patch, StateFrom, the typed Server and Declare). It gains the
  camera (CameraAvStreamManagement, CameraAvSettingsUserLevelManagement,
  WebRtcTransportProvider, WebRtcTransportRequestor, PushAvStreamTransport,
  ZoneManagement), Thread (ThreadNetworkDiagnostics,
  ThreadBorderRouterManagement, ThreadNetworkDirectory), Joint Fabric
  (JointFabricDatastore, JointFabricAdministrator) and TLS
  (TlsCertificateManagement, TlsClientManagement) clusters, which the
  generated server serves as matter.js serves them: each of their servers
  at the pin is the generated behaviour stub (`export class XServer
  extends XBehavior {}`, e.g.
  `packages/node/src/behaviors/thread-network-diagnostics/ThreadNetworkDiagnosticsServer.ts`
  at 862ad75f), except `WebRtcTransportRequestorServer.ts`, whose session
  logic is not ported yet (`docs/matterjs-comparison.md`).
  ThreadBorderRouterManagement's logic after chip's rules is milestone 6
  phase 26a ([ADR 0027](./0027-thread-border-router-over-otbr-rest.md)).
- `definitionOnly` — a definition and a typed state only (`state_gen.go`:
  State, Patch, StateFrom; no Server, Wrap or Declare) for AccessControl,
  OperationalCredentials and GroupKeyManagement, whose servers stay the
  hand-written `cluster/core` ones of the migration list below ("skipped").
  The definitions type the client role's JSON route and `StateFrom` for
  them; a hand-written `core_parity_test.go` in each package holds the
  server's cluster id, revision, FeatureMap, lists, privileges and exported
  wire constants against the definition
  (`spectest.CheckHandWrittenServer`). The bridge never decodes their
  requests through the definitions (`bridge/fields_definition.go`
  `handWrittenServers`), whether or not a binary links them, and a device
  declares them through nothing (`device.WithServer` mounts the
  hand-written server as before).

`TestEverySnapshotClusterIsCommitted` fails when a snapshot cluster is in
neither list; `TestCommittedPackagesAreCurrent` covers both;
`script/devicegen` treats only a package with `server_gen.go` as a typed
package of a device.

## Amendment of 2026-11-14 — the definition is the one check, and carries its server's relaxations

Review II, phase 4 (owner decision 64): **the fields of a request and of a
written value are held to the cluster's definition in one place each, in
front of the hand-written servers too, and a server that judges a value
the model's constraint would refuse says so in the definition.** matter.js
validates a request against the command's schema before the behavior runs
(`requestTlv.validate`,
`packages/protocol/src/action/server/CommandInvokeResponse.ts:474-487` at
`db021da0`) and relaxes a field by extending its server's schema
(`constraint: "none"`,
`packages/node/src/behaviors/icd-management/IcdManagementServer.ts:58-75`)
or skips the validation for a cluster with a supervised command
(`packages/node/src/node/integration/ProtocolService.ts:343-348`). Before
this amendment the generated decoders made that check for the requests
they decode, relaxed by two maps of the generator (ICDManagement's
VerificationKey, EnergyEvse's ChargingTargets); DoorLock's request rules
were code in the bridge, and each hand-written server checked its own
requests and written values.

- **Requests.** A request the bridge decodes through its definition passes
  `spec.Command.DecodeRequest`, which applies the check the command
  declares, before its server runs. The requests the bridge decodes by
  hand — GeneralCommissioning, OperationalCredentials,
  AdministratorCommissioning, Groups, GroupKeyManagement, Groupcast and
  ScenesManagement — are read into a node, held to their definition's
  request check and then handed to the hand-written reader
  (`bridge/fields_reader.go`, `heldByDefinition`). This narrows a sentence
  of the amendment of 2026-10-25: the requests of OperationalCredentials
  and GroupKeyManagement still never decode *into* the generated structs,
  but they are checked by the definitions.
- **Written values.** The dispatcher holds a controller's written value to
  the definition before any server runs (`spec.CheckWritten`, called from
  `endpoint.TopologyDispatcher`'s write entry), for every server whose
  cluster has a registered definition. A hand-written write form — the
  AccessControl Acl and Extension entries, a GroupKeyMap entry — is read
  through a declared field map (`spec.MapFields`), never by matching
  names; `spec.VerifyFieldMaps` fails for a definition field without a Go
  field.
- **Relaxations.** `script/clustergen/relaxed.go` is the one table: one
  section per server, each entry with its reference line — a request
  field, a struct field, an attribute's written value, a cluster whose
  request fields are not held to their constraints, or the status a refused
  request of a command answers. The generator writes each entry into the
  definition (`spec.Field.Relaxed`, `spec.Attribute.Relaxed`,
  `spec.Command.Check`) and drops the relaxed constraint from the
  generated decoder; the definition keeps the model's constraint verbatim
  beside it, and an entry that names nothing of its cluster fails the
  generation. The table holds ICDManagement, OperationalCredentials,
  AdministratorCommissioning, Groups, ScenesManagement, DoorLock and
  Thermostat after matter.js, and EnergyEvse, PushAvStreamTransport and
  LaundryWasherControls after connectedhomeip, each of the three under an
  owner decision the entry names.

What this changes about the decision above:

- Decision 2 called `Definition` the model's elements. It is now the model
  and, beside each relaxed element, this module's departure from the
  model's check with its reference. The model's values are still what the
  snapshot says; what a generated decoder refuses is the model less the
  table.
- Decision 4 — "a server author writes the host port and the rules,
  nothing else" — gains one duty: a rule that judges a value the model's
  constraint would refuse is a table entry as well, or the definition
  answers before the server does.
- "What stays as it was" said a server built on a definition answers its
  write check itself. The check of a written value now runs in the
  dispatcher too, for every server with a definition, the hand-written
  ones included; a server's own `ValidateWrite` is unchanged.

Not covered: a cluster without a definition — Schedules (0x0024) and a
host's vendor cluster — is checked by its server alone, and the response
side is not part of the check.

## Amendment of 2026-12-06 — the generated vocabulary is the one source

Wave v0.36.0 (review finding E8; issues #88, #96, #100, #121, #123, #136,
#176; owner decisions O4, O5, O6 of `notes/review/plan-pr-a2.md`): **a
cluster's identifiers, enums, request, response, attribute and event types
exist once, in its generated package, and every server takes and answers
those.**

- **"What stays as it was", paragraph 2, is withdrawn.** The servers of
  `cluster/levelcontrol`, `cover`, `light`, `fan`, `closure`, `thermo`,
  `valve`, `modeselect`, `modebase` and `opstate` take only the generated
  request, by value or by pointer (`specserver.RequestOf`), and answer with
  the generated response; the ModeBase derivations and OperationalState
  answer, serve and emit their own generated types. `cluster/wire` keeps
  `appcodec.go`, the codec glue between the Interaction Model and the
  servers; its vocabulary, raw decoders and helpers are removed
  (`notes/review/read-wire-inventory.md`), the GenericSwitch ports move to
  `cluster/switch`, and the AdministratorCommissioning server moves to
  `cluster/core` (O5). A second name of a generated identifier — an
  exported constant or type alias of a server package that only names it —
  is removed (#100, O6; every `cluster/` server package, `cluster/core`
  included, in R3 of 2026-12-06): a host names the identifier of
  `cluster/spec/<cluster>`. The ModeTag `uint16` names of
  `cluster/modebase` stay, as the one server serves the derivations'
  distinct tag types (#103). An exported limit is read from the definition
  (#176) — but for `cluster/opstate`'s `PhaseListMaxEntries`,
  `PhaseMaxBytes`, `LabelMaxBytes` and `CountdownTimeMax`, which stay
  exported: the server checks against them, and
  `TestLimitsMatchTheDefinition` holds each to the definition.
- **Requests of the `cluster/core` servers (O6).** The requests of
  GeneralCommissioning, OperationalCredentials, AdministratorCommissioning,
  AccessControl, Groups, GroupKeyManagement, Groupcast and ScenesManagement
  decode through their definitions into the generated structs, which each
  server converts into the struct its logic reads; every status is
  unchanged (`notes/review/read-core-readers-inventory.md`) but two the
  review of the wave aligned with matter.js: an AddScene pair that carries
  a value tag twice is accepted with its last value, and KeySetWrite checks
  its start times before the MAX_64BIT_TIME rule clears a disabled slot —
  a null EpochKey1 with an EpochStartTime1 of MAX_64BIT_TIME is refused,
  and an EpochStartTime0 of MAX_64BIT_TIME with EpochKey0 passes the checks
  and answers FAILURE with nothing stored, as matter.js's group manager
  refuses a key set without EpochKey0 and the invoke rolls back (matter.js
  at `db91886c`). Since the pin lift to `effbe2151` matter.js disables a
  slot first and checks the disabled key set, and so does `cluster/core`:
  the first case is accepted as a disabled slot 1, the second answers
  INVALID_COMMAND.
  This withdraws the Requests bullet of the amendment of 2026-11-14: no
  request is read by hand — ScenesManagement's AddScene, the last, decodes
  through its definition too (`BD-Matter-Commissioning-HandDecoders`,
  closed). The bridge's
  `handWrittenServers` list is gone; `script/clustergen`'s `definitionOnly`
  still names AccessControl, OperationalCredentials and GroupKeyManagement,
  whose packages carry the definition and the typed state but no generated
  server, because their servers are hand-written — the amendment of
  2026-10-25's "never decode into the generated structs" no longer holds
  for their requests.
- **Responses.** Every `cluster/core` command response implements
  `spec.ResponsePayload` (#121): it encodes itself and names its response
  command, and the bridge's per-type encode switch is gone.
  ProductAppearance is the generated struct (#123), KeySetWrite takes only
  the generated request (#136).
- **Decision 168 (O4).** E8 reverses owner decision 168 for the raw
  decoders only: `cluster/wire`'s `DecodeMoveToLevel`, `DecodeStep` and
  their siblings are removed, and LevelControl's leniency — an absent
  TransitionTime or Rate is null, absent options are 0 — stays in the one
  path (`bridge/fields_definition.go` `requestFallbacks`,
  `BD-Matter-LevelControl-LenientDecoders`). A command field of the wrong
  TLV type answers the definition's INVALID_COMMAND.

The migration list below states the end state of this wave.

## Amendment of 2026-12-11 — a written value is the generated struct

Review wave C, PR C-K (review finding #39; owner decision of 2026-12-10,
which supersedes the field-map part of owner decision 64): **a hand-written
server takes a written value in its cluster's generated struct, and the
dispatcher's check reads it by the generated names; the declared field map
is gone.**

- **The Written values bullet of the amendment of 2026-11-14 is amended.**
  The AccessControl Acl and Extension entries and a GroupKeyMap entry are
  the generated structs (`acldef.AccessControlEntryStruct`,
  `acldef.AccessControlExtensionStruct`, `gkmdef.GroupKeyMapStruct`): the
  bridge hands the list its generated decoder returns to the server as it
  is, and `specserver.MapFields`, `specserver.FieldMap` and
  `specserver.VerifyFieldMaps` are removed. The check itself is unchanged:
  the dispatcher holds every written value to the definition before the
  server runs (`specserver.CheckWrite`), reading its fields by the names
  the generator writes; a `specserver.DefinitionFormer` still gives the
  generated form of a value that is not one.
- **The hand-written second types are removed** — `core.AccessControlEntryStruct`,
  `core.ACLTargetStruct`, `core.AccessControlExtensionEntry`,
  `core.GroupKeyMapStruct`, and with them `core.AccessControlAuxiliaryEntryStruct`:
  AuxiliaryAcl serves `acldef.AccessControlEntryStruct` entries whose
  AuxiliaryType is set. The AccessControl server reads a written entry as
  the store keeps it — a null or an empty subject or target list matches
  every subject or target, a target's null field is absent — as the
  bridge's conversion read it before, and its read answers an empty list
  as null, as before. The wire bytes of every read, report and event are
  unchanged.
- **Why.** The rule of the amendment of 2026-12-06 — the generated
  definition is the one source — reaches the write forms: a mapping by
  name that does not exist can neither go stale nor be forgotten, and the
  server, the bridge and the check read one type.

Not covered: the name matching of `spec.Convert` (`cluster/spec/convert.go`,
`convertStruct`), which seven callers outside these forms still use; it is
counted again after the clustergen waves.

## Amendment of 2026-12-12 — the global status is contract.Status

Review wave C (WC-C6-GEN-1, after WC-31). A field the snapshot types with
the global datatype `status` (`globalDatatypes`, enum8, the Interaction
Model status codes; the field carries `"scope": "global"`) is a
`contract.Status`, and its field descriptor names `spec.StatusDef`. No
cluster package declares a `Status` type of its own for it any more — six
did (CommissionerControl, DoorLock, Groups, JointFabricDatastore,
ScenesManagement, Thermostat). The mapping is `moduleDatatypes` in
`script/clustergen/gen.go`; it applies only to the global datatype, never
to a cluster's own datatype of the same name. `spec.StatusDef` is written
by hand from the `contract.Status` constants and
`TestStatusDefIsTheSnapshotStatus` holds it to the snapshot value for
value, in its order; `script/statuscheck` `TestOneIMStatusType` holds the
module to the one type without exceptions. The "exist once, in its
generated package" of the amendment of 2026-12-06 reads, for this one
datatype, "exists once, in `contract`".

## Migration list

Every cluster server in the module, whether it is a candidate for its
generated definition, and what blocks it.

| Server | Package | Candidate | Note |
| --- | --- | --- | --- |
| PumpConfigurationAndControl | `cluster/pump` | **migrated** | host projection of state and limits stays |
| LaundryWasherMode, RvcRunMode, RvcCleanMode, DishwasherMode | `cluster/modebase` | **migrated** | the SupportedModes rules stay; ChangeToMode takes and answers each derivation's generated request and response, and a feature is the generated bit (`modebase.Feature(rvcrunmode.FeatureDirectModeChange)`) since wave v0.36.0 |
| HepaFilterMonitoring, ActivatedCarbonFilterMonitoring | `cluster/filter` | **generated from the start** | — |
| SmokeCoAlarm | `cluster/alarm` | **migrated** | ids, enums (aliased), lists, event priorities, write check and privileges from the definition; ExpressedState derivation, the SelfTestRequest gate and the event diffing stay |
| FanControl | `cluster/fan` | **migrated** | lists, enums and bitmaps (aliased), the FanModeSequence / Auto pairing and every write check but FanMode's from the definition (it refuses the deprecated On / Smart the server maps as connectedhomeip does); Step decodes through the definition since brief BX1 and reaches a `Stepper` host as the generated `StepRequest` since wave v0.36.0; the coupling rules stay |
| OperationalState, RvcOperationalState | `cluster/opstate` | **migrated** | ids, revisions, the state and error enums per derivation, lists, event priorities and write statuses from the two definitions; the reactors and command checks stay; the command response, the state and error structs and the events are the generated types since wave v0.36.0 |
| ModeSelect | `cluster/modeselect` | **migrated** | `ModeOptionStruct`, `SemanticTagStruct` and `ChangeToModeRequest` are aliases of the generated structs; ChangeToMode decodes through the definition; the SupportedModes rule stays |
| ValveConfigurationAndControl | `cluster/valve` | **migrated** | Open decodes through the definition and is carried over to the host's `OpenRequest` (absence and null kept apart) |
| ClosureControl | `cluster/closure` | **migrated** | the FeatureMap is derived from what the server serves (owner decision, 2026-10): Positioning always, plus Ventilation, Pedestrian, Protection and ManuallyOperable as the host selects them — each adds only a position, a MainState value or an event the server handles; any other `Config.FeatureMap` fails construction (`NewControl` → `ErrFeatureMap`). Lists, event priorities, write statuses and the TargetPositionEnum conformance from the definition; MoveTo decodes through it and the server takes the generated `MoveToRequest` (wave v0.36.0); three event payloads are aliases. AttributeList leaves FeatureMap and ClusterRevision to the dispatcher, which adds every global and answers a write to one with UNSUPPORTED_WRITE before the server (AttributeWriteResponse.ts), so `TestClosureControlNoAttributeIsWritable` held unchanged; the MoveTo / Stop rules, state and events stay |
| WindowCovering | `cluster/cover` | **migrated** | the FeatureMap is a selection the server serves: Lift with or without PositionAwareLift, Tilt likewise (`ServedFeatureMap` is the default Lift + PositionAwareLift; Lift alone since v0.12.1, brief CJ 1.22, `by_design` `BD-Matter-WindowCovering-LiftAlone`); a selection the server does not serve fails construction. Lists (CurrentPositionLiftPercentage and SafetyStatus declared), the Mode check and the write statuses from the definition — a read-only write is UNSUPPORTED_WRITE where it was a plain error; GoToLiftPercentage decodes through it; the lift arithmetic and the travel stay |
| DoorLock | `cluster/lock` | **migrated** | the server serves Unbolting only — no credential, user or schedule element, so there is nothing host-backed to move; ids, the enums it reports, lists, the LockOperation priority, the OperatingMode check and the privileges from the definition, the three requests decode through it. `LockOperationEvent` (pointer fields the bridge encodes) stays; `cluster/wire/doorlock.go` is removed in wave v0.36.0, the requests are the generated ones |
| Thermostat | `cluster/thermo` | **migrated** | lists (the setpoint limits per HEAT / COOL and LocalTemperatureCalibration without LTNE declared), the write statuses and type checks, the SystemMode / ControlSequenceOfOperation enum conformance (which carries #assertSystemModeChanging for the sequences the server derives), MinSetpointDeadBand's bound and the privileges from the definition; SetpointRaiseLower decodes through it, and the server takes only the generated request since wave v0.36.0. A selection without HEAT or COOL, or with a feature the server does not serve, fails construction. The setpoint, limit and deadband rules and SetpointRaiseLower's arithmetic stay; the generated package carries AtomicRequest / AtomicResponse, anonymous entry struct included |
| Temperature, Humidity, Illuminance, Pressure, Flow, BooleanState, OccupancySensing, AirQuality, CO₂, PM2.5, PM10, PowerSource, PowerTopology, ElectricalPower / EnergyMeasurement | `cluster/measurement` | **migrated** | ids, revisions, FeatureMaps, the attribute and event lists, the enum values reported and the write statuses from fifteen definitions, each server's fixed selection bound once (`definitions.go`); `EnergyMeasurementStruct` and `BooleanStateChangeEvent` are aliases of the generated types, the Accuracy values encode through the generated `MeasurementAccuracyStruct` codec (`AccuracyStruct` keeps its public shape and is converted). Two wire defects the codecs exposed were fixed: ElectricalEnergyMeasurement.Accuracy is one struct, not a list, and MeasurementType named RmsVoltage / RmsCurrent for ActivePower / ElectricalEnergy. The projection of a host reading onto Matter units stays |
| OnOff | `cluster/onoff` | **migrated** | identity only (the server is the host's — the reference daemon's): ids, revision and the two Lighting lists from the definition; linking it makes the bridge decode OnOff requests into the generated structs |
| ColorControl | `cluster/light` | **migrated** | the lists, write checks and the decoding of every request (the four moves that kept hand-written decoders until brief BX1 included); the transition, colour-mode and scene rules stay |
| LevelControl | `cluster/levelcontrol` | **migrated** | lists, Options bits, write checks and privileges from the definition; every request decodes through the definition, an omitted TransitionTime, Rate or Options taking its fallback (`BD-Matter-LevelControl-LenientDecoders`, brief BX1; no capture of a controller that omits it is on record); the server takes only the generated request, and the raw decoders are removed (wave v0.36.0, O4); the scene and transition rules stay |
| GenericSwitch | `cluster/switch` (was `cluster/wire`) | **migrated** | ids, revision, the two selections it serves (MS + MSR, + MSL), lists and write statuses from the definition; the press payloads are aliases of the generated events |
| AdministratorCommissioning | `cluster/core` (was `cluster/wire`, O5) | **migrated** | ids, revision, FeatureMap, lists, privileges and write statuses from the definition; OpenCommissioningWindow decodes through it, with matter.js's relaxed PAKE constraints, and the server converts the generated request into `OpenWindowParams`, the struct the `WindowController` port takes (`BD-Matter-AdminCommissioning-OpenWindowParams`); the window gates stay |
| Groups, ScenesManagement stubs | — | **removed** | the stubs are gone (`wire.Groups` first, ScenesManagement's later); the servers are `cluster/core`'s |
| Schedules | — | **removed** | 0x0024 is not in the matter.js model; the stub left with the deprecated surface, the Thermostat server serves schedules |
| Identify, Descriptor, BasicInformation, BridgedDeviceBasicInformation, GeneralDiagnostics, GeneralCommissioning, NetworkCommissioning, TimeSynchronization, DiagnosticLogs, Binding, IcdManagement, OtaSoftwareUpdateRequestor, Groups, ScenesManagement | `cluster/core` | **migrated** | ids, revisions, FeatureMaps, the attribute / command / event lists (BasicInformation's and BridgedDeviceBasicInformation's per the optional values the host set), event priorities, read / write / invoke privileges and the statuses of a refused write from the definitions (`definitions.go`). Revision-gated elements ("Rev >= v3") are declared, as the runtime leaves revision conditions to the server. Identify, GeneralDiagnostics, TimeSynchronization, DiagnosticLogs, OtaSoftwareUpdateRequestor and IcdManagement requests decode through the definitions; since wave v0.36.0 (O6) so do GeneralCommissioning's, Groups' and ScenesManagement's, AddScene's included since the review of the wave (R4; `BD-Matter-Commissioning-HandDecoders`, closed). The event payloads and the CapabilityMinima, ProductAppearance, NetworkInterface, TimeSnapshotResponse and RetrieveLogsResponse values encode through the generated codecs (RetrieveLogsResponse had no encoder and went out as an empty structure); DeviceTypeList encodes through the generated codec and BasicCommissioningInfo keeps a hand-written encoder, both at the smallest width since review finding #26 (`BD-Matter-FixedWidthStructs`, closed). Descriptor and Groups still list the globals in AttributeList themselves. OtaSoftwareUpdateRequestor lists and emits its three events since #49 (ADR 0019) |
| AccessControl, OperationalCredentials, GroupKeyManagement, Groupcast | `cluster/core` | **requests migrated** (wave v0.36.0, O6) | the requests decode through the definitions into the generated structs and the servers convert them, every status unchanged but KeySetWrite's MAX_64BIT_TIME order (the ACL, ACE, OPCREDS, GRPKEY and CGEN families hold them: chip-tool run 47657946577 on 39c399502); the servers stay hand-written (`definitionOnly`): their lists carry fabric-sensitive structures with their own encoders, and the NOC, ACL and key-set validation stays in them |
| LocalizationConfiguration, TimeFormatLocalization, UnitLocalization | — | — | no server in this module |
| AccessRestriction | `cluster/core` | no | constant and integration point only |
