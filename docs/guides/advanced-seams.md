# Advanced seams

The node facade (`node/`) is the configuration and observation surface a
host is meant to use: `node.Config`, `node.New`, `Start`, `Stop`, and the
accessors of `node.Node`. Together with `device/` (the device kit),
`contract/` (the port interfaces), `schema/` (the embedded matter.js
model), `eligibility/` (ecosystem knowledge for the host) and the
`cluster/…` servers a host adapts, it is the typed surface a host builds
on.

Every package below the facade stays public API (README §API stability),
and a host may need one of them. This page lists them: what each gives,
when a host needs it, and what it costs — what the facade no longer
guarantees once a host goes around it.

## What the facade covers

A host names none of the packages below for these:

| Need | Facade route |
| --- | --- |
| The store | `node.StorePath` (the node opens and closes the SQLite file), `node.StoreDB` for the host's own handle, or `node.StorePorts` for the host's own stores |
| DNS-SD | a nil `Network.MDNS`: the module's mDNS responder, shaped by `MDNSResponder` (`HostName`, `Interfaces`) or turned off by `MDNSOff`, and `Network.InterfaceCheck` (how often it and GeneralDiagnostics compare the host's interfaces; negative disables); `Node.MDNSEnabled`, `MDNSServices`, `DiagnoseMDNS`, `TriggerReannounce` |
| The socket | `Network.Listen`, or `Network.OpenListener` for a socket the host bound or an in-memory network's (`udp.NewFromConn`); `ClientConfig.OpenListener` and `Config.PeerClient` for the client stacks' sockets |
| Attestation | `node.AttestationFromFiles`; its `BlockCommissioningOnError` and `Node.AttestationError` for a host that keeps running on a broken chain |
| Credentials | `node.NewCommissioningCredentials`, `node.NewWindowCredentials(timeout)`, `Commissioning.WindowCredentials`, `node.ValidateSetupPIN`, `node.MaxDiscriminator`, `node.PBKDFIterationsMin`/`Max`, `node.PBKDFSaltMin`/`Max`; `Node.PairingCodesFor`, `Node.SetupPayload` (the configured passcode, discriminator, vendor and product id with both codes) |
| The commissioning window | `Node.Window()`: open, kind (`WindowOwn`, `WindowBasic`, `WindowEnhanced`, `WindowAdministratorBasic`), advertised discriminator and mode, opened-at, deadline and timeout on the node's clock — the value `OnWindowTransition` receives; `Node.OpenOwnWindow` (the configured credentials), `Node.OpenBasicWindow` (the host's), `Node.CloseWindow` (whoever opened it), `Node.SetCommissioningBlocked`. The bridge's window type with its `Set…` wiring is reached only through `Node.Bridge()`: its `OnTransition` adds a host callback, handed the `WindowState` the transition left, that runs after the facade's own |
| Health | `Config.Health{Interval}`, `Node.OnHealthSample` / `OnHealthSampleAsync`, `Node.Health`, `Node.LocalAddr` |
| Fabrics | `Node.FabricInfos`, `Node.RemoveFabric`, `Config.Observers`, and `Node.Observe` / `Node.ObserveAsync` for hooks registered on a running node |
| The served surface | `Node.Surface()`: the policies' digest, level, profiles, extensions, the effective surface, every decision, the withheld elements and the announced changes; `Observers.OnSurfaceChanged` for each change as it is announced |
| Sessions | `Node.SessionDiagnostics()`: each session's id, fabric, peer and local node id, PASE or CASE, subscription count, last activity and idle ages, the session intervals the peer reported in its handshake (`PeerIdleInterval`, `PeerActiveInterval`, `PeerActiveThreshold`), and the session table's occupancy (live sessions, ids a handshake reserved, ids held for the sessions the node opened itself) — read-only; `Node.Clock()` for ages a host computes itself; `Observers.OnSessionOpened`, `OnSessionClosed`, `OnSubscriptionsChanged` report each change with the session's `SessionInfo` (CASE sessions; matter.js `SessionsBehavior` events) |
| UniqueID | `Node.UniqueID`; `Config.RotateUniqueIDs` for the development rotation (per node; a host assembler sets `endpoint.Config.UniqueIDSalt` itself) |
| The served topology | `Node.Topology()`: the Aggregator's endpoint and each bridged device's key, endpoint, device type and its revision, name, reachability, mounted clusters (id, schema name, revision: `node.ClusterInfo`) and parts (`node.BridgeTopology`, `node.BridgedDevice`); `Node.Endpoints()`: every endpoint by number with its parent and its Descriptor's PartsList, DeviceTypeList and ServerList (`node.EndpointInfo`) — the controller's view of the same tree |
| A device's lifecycle | `Device.SetReachable`, `Device.Rename` (a persisted label, as a controller writes it), `Device.Update` (the host's statements: name, addresses — persisted nowhere, a written label wins), `Device.EndpointNumber`; `Aggregator.Add`, `Remove` (the key keeps its endpoint number for its return), `Replace`, `Forget` (frees it) |
| A bridged NodeLabel | `device.ComposeNodeLabel(base, suffix)`: the parameter suffix and the 32-byte cap of the generated definition; `device.New`, `Rename` and `Update` cap a name with it |
| Served values and events | `Node.ReadAttribute`, `Node.ReadCluster` (`node.AttributeValue` with its DataVersion and `JSON()`), `Node.Events(node.EventQuery)` (`node.Event`), `Observers.OnEvent` — the node's own read path and event log without `Bridge().Dispatcher()` or `Bridge().EventLog()`; see [Observability](observability.md#served-values-and-events) |
| Who changed an attribute | `contract.Change.Origin` in every `OnChanged` callback (`OriginHostSet`, `OriginControllerWrite`, `OriginCommand`) |
| What a change changed | `contract.Change.Value` and `Change.Old` in every `OnChanged` callback: the values captured where the change was stored, `false` when the server does not state them |
| Field and return types | the aliases `node.Groups` (`Config.Groups`, `Node.Groups`), `node.Advertiser` (`MDNSAdvertiser.Advertiser`), `node.Snapshotter`, `Topology`, `TCPConfig`, `DiagnosticEvent`, `HealthSample`, `MDNSFinding`, `MDNSService`, `AttestationFiles`, `AttestationChain`, `WindowStatus`, `DeviceTypeValidationMode`, `CapabilityMinimaStruct`, `GeneralDiagnosticsFeatures`; the host ports `node.OTAImageSource`, `OTAConsent`, `OTAConsentState`, `OTAUpdateManager`, `OTAUpdateAttempt`, `OTAPeer`, `OTAUpdateStatus`, `OTAApplier`, `WiFiReporter`, `CommissioningApprover`, `ReverseCommissioner`; `device.SourceKey` |
| The camera's signals to a requestor | `camera.Provider.Offer`, `Answer`, `IceCandidates`, `End`: the requestor's commands invoked on the session's peer node, fabric and endpoint over a CASE session the node initiates; the node attaches the route (`camera.PeerConnector`) to every provider it assembles |
| Peers (seam) | `Node.Peers()` returns the client stack's peer set, `*node.PeerSet` (`peer.Set`; nil without `Config.Client`); no facade route yet |
| Bindings (seam) | `Node.Bindings()` returns the `*node.BindingManager` (`binding.Manager`) that resolves the Binding servers' entries into peers; no facade route yet |
| The commissioner's collaborators (seam) | `controller/commissioner.Context` (what a `Commissioner` works with: the exchange manager, the peer set, the attestation trust store, the clock — matter.js ControllerCommissionerContext) and `commissioner.Channel` (the PASE carrier when it is not the UDP socket: a BLE connection's BTP session, `controller/ble.Channel`); a host that commissions through `controller/client` never builds either |
| A controller program | `controller.New(ctx, controller.Config{DB, Attestation, …})` builds the role's stack in one call and `Controller.Pair` commissions by pairing code (`controller.ByCode`), by discovery identifier and passcode (`ByPasscode`), or a device `Controller.Discover` found by its passcode (`Discovered`); `Controller.Registry()`, `Commissioner()`, `Fabric()` and `Peers()` are the role's seams, for a host that drives the registry, the commissioner's options, the fabric record or a peer it did not pair through the registry itself; `Config.CAKey` takes the CA root key out of the database |
| The controller's reads and writes | the role's own types in `controller/client` (`AttributePath`, `ReadRequest`, `SubscribeRequest`, `Report`, `WriteRequest`, `Result`, `StatusError`, `PeerAddress`, `Device`, `Timing`, …, with `AttributeAt`, `ClusterAt`, `EventAt`; an invoke takes the endpoint and a generated request or `CustomRequest`); a written scalar is a `spec.Value` (`spec.Int16(2250)`), a written null `spec.NullOf[uint16]()`; a typed read is the generated `<cluster>def.StateFrom` over a client cluster or `Report.Values` |
| What Matter and the ecosystems make of a source | `eligibility` (`Classify`, `DeriveMatterEligibility`, `EcosystemForVendor`, `VendorName`, `Compat`): a package of the typed surface beside `schema`, not a seam — it imports only `contract` and `schema` and reaches nothing below the facade, so it needs no route |
| OTA provider values and image files | `node.OTAImage`, `node.OTAFileDesignator`, `node.OTABlob` (what an `OTAImageSource` returns), `node.OTAConsentGranted` … `OTAConsentUnknown`; `node.CreateOTAImage(node.OTAImageOptions)` and `node.ReadOTAImage` (the image file format, `node.OTAImageHeader`) |
| The ledger's software versions | `node.NewDCLClient(node.DCLProductionURL)`, `node.DCLOTAVersions` (Lookup, CheckForUpdate, Download — a download stops at the type's `MaxImageSize`, 256 MiB when unset, with `dcl.ErrOTAImageTooLarge` as the error's cause; the facade has no route for that sentinel), `node.VerifyOTAImage`, `node.DCLSoftwareVersion` |
| Aggregator Actions, EcosystemInformation | `node.NewActions(node.ActionsConfig{Host})` for `Config.AggregatorServers` (`node.ActionsHost`, `ActionRequest`); `node.NewEcosystemInformation(dir)` over a `node.EcosystemDirectory`, declared with `ecosysteminformationdef.Declare{HostServer: …}` |
| Root servers a host drives after Start | `Node.Root()`'s fields, each named `node.<Cluster>Server` — `node.BasicInformationServer`, `node.OTARequestorServer`, `node.WiFiNetworkDiagnosticsServer`, `node.PowerSourceConfigurationServer` (its `SetSourcesProvider`), `node.AccessControlServer`, `node.GeneralCommissioningServer` and the rest, `node.TLSCertificateManagementServer`, `node.TLSClientManagementServer` — `RootClusters` itself stays the seam |
| FixedLabel and UserLabel on a device | `fixedlabeldef.Declare{Initial: fixedlabeldef.Patch{LabelList: &labels}}` and `userlabeldef.Declare{…}` on any device type: the clusters the Base device type allows on every endpoint; `Device.FixedLabel()` and `Device.UserLabel()` are their typed servers, and a node keeps a UserLabel list under the device's stable key |
| PowerSource on a bridged device | `powersourcedef.Declare{Features: …, Initial: …}` on any device type that does not list it: BridgedNode allows PowerSource under the condition `BridgedPowerSourceInfo`, which the device then states; `Device.PowerSource()` is the typed server, its EndpointList names the device's own endpoint, and a part refuses it |
| A PowerSource's EndpointList | a declared PowerSource names its own endpoint unless `powersourcedef.Declare{Initial: Patch{EndpointList: …}}` names others; Status, Description, BatChargeLevel, BatReplaceability and WiredCurrentType take matter.js's defaults |
| ContentControl | `contentcontroldef.Declare{ContentControl: port}` (Enable/Disable, each feature's commands a further interface of the port). With ScreenTime the port judges the PIN of AddBonusTime: a caller without Manage must give the PIN in force; `im.AuthorityAt` at `im.CommandPathFromContext` tells whether the caller has it. The module limits no wrong PIN |
| ClosureControl's host state | `closurecontroldef.Server.Set(Patch{MainState, CurrentErrorList, OverallCurrentState})`: the typed Set reaches the server's own setters (MainState Error with a list raises OperationalError, Disengaged the EngageStateChanged event); `closure.ControlServer`'s `SetCurrentPosition`, `SetMainState`, `SetErrorList` and `ReportError` stay its server methods, on the generated `closurecontroldef` types |
| The EV charger | the kit's `energy.EvseServer` is the EnergyEvse default: a state machine whose hardware inputs (`SetHardwareState`, `SetFault`, the hardware limits, `ReportRFID`, `DiagnosticsComplete`) and `Close` are `energyevsedef.Server.Host()`, the attributes it computes refused by `Set`; a charger with an `EvseHost` is `cluster/energy.NewEnergyEvse` mounted with `energyevsedef.Declare{HostServer: …}` (seam), and `Host()` reaches it too, since it is the kit's type |
| A kit server's own methods | `<cluster>def.Server.Host()`: the methods of the kit's server that `Set`, `Get` and the typed handlers do not reach, as the cluster's `Host` interface ([Host ports](ports.md#clusterdefhost-the-kit-servers-host-methods)); nil over a server that does not implement it |
| ContentAppObserver (seam) | CastingVideoClient serves it optionally, as matter.js's `casting-video-client.ts` lists it, through the generated `contentappobserverdef.Declare`; `cluster/media.NewContentAppObserver` through `device.HostServer` is the seam for the hand-written server (matter.js's ContentApp lists the cluster as a client, `ObserverClient`) |
| Lower-layer types on `Node` (seams) | `Node.SessionParameters()` (`node.SessionParameters`), `Node.OTAProvider()` (`node.OTAProviderServer`), `Node.BDX()` (`node.BDXResponder`), `Node.CommissionerControl()` (`node.CommissionerControlServer`), `ClientConfig.Names` (`node.DiscoveryNames`), `Node.Bridge()` (`node.Bridge`), `Node.Store()` (`node.StorePort`), `Node.Clock()` (`node.Clock`), `Node.Surface()` (`node.SurfaceReport`), `Network.OpenListener` (`node.UDPListener`), `StoreDB.Endpoints` (`node.EndpointStore`), `Endpoint.Spec` (`node.EndpointSpec`): the lower packages' types under names the facade owns — `script/archcheck` holds every exported signature of `node` and `controller` to them — for a host that drives the provider's transfers, the commissioner control or its own DNS-SD cache |
| Window errors | `node.ErrAdministratorWindowOpen`, `ErrCommissioningBlocked` (the bridge's values, for `errors.Is`) |

An alias is the type of the lower package under a second name, not a new
type: a host that names it does not import the package, and code written
against the original keeps compiling.

*Source: `node/facade.go`, `node/config.go`, `node/mdns.go`, `node/attestation.go`, `node/credentials.go`, `node/health.go`, `node/store_path.go`, `node/observers.go`, `node/lifecycle.go` (`Topology`), `device/lifecycle.go`, `contract/` (`Change`).*

## `Underlying()`

Every typed server's `Underlying()` returns the `contract.ClusterServer`
it wraps. It is a seam for two cases: a host that mounts its own server
type (`Declare.HostServer`, `device.HostServer`) and wants it back, and a
host or test that needs the contract value itself (`MatterRead`,
`MatterInvoke`). A host that stays on the facade does not type-assert it:
`Set`, `Get` and the typed handlers reach the server's state, and `Host()`
the kit server's own methods.

**Costs.** A type assertion names the kit's server package and its type,
which the facade does not keep stable: the assertion compiles against one
server and breaks when the device mounts another.

## `bridge`

**Gives.** `Node.Bridge()` returns the `*bridge.Bridge` the node runs on:
the `Attach…` and `Set…` ports, `Reassemble`, the event log
(`EventLog`; the facade reads it through `Node.Events`), the controller round-trip statistics (`ControllerRTT`) and
the hook the facade leaves to the host (`SetOnReassembled`; a fabric's
installation is `node.Observers.OnFabricAdded`).

**When.** A host that records controller round trips, or needs a port the
facade does not configure. The served topology and a device's reachability
have facade routes (`Node.Topology`, `Device.SetReachable`; see the table
above); the bridge's `Topology` stays for the whole endpoint tree with its
cluster servers; a host that assembles its own endpoints behind
`Config.Snapshotter` sets a device's reachability with
`endpoint.Endpoint.SetReachable` on each endpoint of `Topology.Device(key)`. The facade's own ports are listed in
[Host ports](ports.md); the bridge's package doc lists every port in call
order, required or optional, with what a skip of an optional one costs
([`bridge/bridge.go`](https://github.com/thingfabric/go-fabric/blob/main/bridge/bridge.go)).

**Costs.** The facade attaches every port in the documented order, at
`node.New`. Before `Node.Start` an `Attach…` call replaces what the facade
attached for that port, and with it the facade's wiring behind it — the
fabric fan-out, the window semantics, the persistence the facade threads
through. From `Node.Start` on the required ports and the commissioning
window are fixed: their `Attach…` returns `bridge.ErrRequiredPortFixed` and
changes nothing. Four events are
the exception: `OperationalCredentials.OnFabricRemoved` and
`OnFabricUpdated`, `GeneralCommissioning.OnCommissioningComplete` and the
window's `OnTransition` take any number of callbacks, in registration
order; the facade registers its own at construction, so a host's
callback runs after it and can neither remove nor replace it. The
session closes and the CASE evictions are observed the same way: the
session registry's `OnSessionClose` and the CASE provider's `OnEvict`
take any number of observers, the bridge registers its own when the port
is attached, and a host's observer registered after the facade's
construction runs after the bridge's. A host that drives `bridge.New`
itself instead of `node.New` takes over the whole order: `Bridge.Start`
refuses to run until every required port is attached (the error names
each missing one, and wraps `bridge.ErrPortMissing`).

*Source: `node/node.go` (`Node.Bridge`), `node/security.go` (`wireSecurity`: the close observers' order), `bridge/bridge_attach.go` (`AttachACLLister`: fixed from `Start` on, `ErrRequiredPortFixed`; `SetOnReassembled`), `bridge/bridge_lifecycle.go` (`Start`, `missingRequiredPorts`; `Reassemble`), `bridge/bridge.go` (`Topology`, `EventLog`, `ControllerRTT`), `bridge/securechannel.go` (`AttachCaseHandlerProvider`), `bridge/session_close.go` (`AttachSessionRegistry`), `endpoint/types.go` (`SetReachable`, `Device`).*

## `endpoint`

**Gives.** The Matter-near level: `endpoint.Assembler`, `endpoint.Spec`,
`endpoint.Topology`, the endpoint-number store (`endpoint.Store`,
`endpoint/sqlitestore`, `endpoint/memstore`; a store of the host's numbers
with `endpoint.AllocateNumber`, answers `endpoint.ErrEndpointsExhausted`
on a full range and is proved by `endpointtest.RunStore`). `ComposeNodeLabel` has the facade route `device.ComposeNodeLabel`.

**When.** A host that assembles its own topology from its own device model
— its own `Spec` producer feeding an `endpoint.Assembler` behind
`Config.Snapshotter` (a `node.Snapshotter`); the `Endpoint` and `Topology`
values the assembler returns are read-only to the host, and a hand-built
topology loses its DataVersions, Groups and Scenes state, and a written
NodeLabel, on every `Reassemble` — as
the existing layer stays for it beside the device kit
([ADR 0018](../adr/0018-device-layer-and-node-facade.md)). It hands the
facade's group state (`Node.Groups`) and endpoint persistence
(`node.NewEndpointState`, the facade's own over the node's store, or the
host's own `node.EndpointState` in `Config.EndpointState`) to that
assembler as `endpoint.Config.Persistence`.
A sensor built from a classified measurement source does not need the
seam: `device.Measurement(src)` mounts it on a device of the kit.

**Costs.** With `Config.Snapshotter` the node builds no assembler and no
`Aggregator` (`Node.Aggregator` is nil). Endpoint numbering, erasing
the numbers of devices that are gone (`Store.RemoveEndpoint`), device-type
validation of the bridged endpoints and the bridged NodeLabel and scene
persistence are the host assembler's to get right.

*Source: `node/config.go` (`Config.Snapshotter`, `Config.EndpointState`), `node/node.go` (`New`: the assembler only without `Topology`), `node/persist.go` (`NewEndpointState`).*

## `store`

**Gives.** The persistence port `store.Port` (`Node.Store`): fabrics,
credentials, ACL, groups, subscriptions, settings and the operational
counters, one interface per area. `*store.Store` implements it over the
schema `store.Apply` writes, `store/memstore` in memory.

**When.** A host that keeps its own values in the settings table (the
reference daemon keeps a blind's position there), a host that hands the
node a store it built on a shared handle or a backend of its own design
(`node.StorePorts.Credentials`, any `store.Port`, proved by
`store/storetest`), or a host whose migration tool applies the schema
itself (`store.Schema`). The port and its contract are in
[Persistence](persistence.md#the-persistence-port).

A host that carries the schema in its own migrations follows the
store's: since `v0.6.0` it gained `matter_thermostat_presets` (schema
version 5, `v0.8.3`, the Thermostat presets) and `matter_doorlock_users`,
`matter_doorlock_credentials` and `matter_doorlock_schedules` (version 6,
`v0.8.4`, the DoorLock server's users, credentials and schedules) and
`matter_icd_registrations` (version 7, `v0.12.0`, an ICD node's Check-In
clients), and version 8 added columns: to `matter_fabrics` the row's commit
state (`pending`), its VID verification statement and VVSC and the values a
pending UpdateNOC replaced, to `matter_node_identities` the NOC, ICAC and
private key a pending UpdateNOC replaced (a private key that is empty
when a host's `contract.OperationalKeystore` keeps it), and to
`matter_server_subscriptions` the save order (`save_seq`). Version 9
added `matter_resumption`'s session parameters and the table
`matter_owed_fabric_events`, version 10 the seal mark of every table that
holds a secret and the DoorLock records' source, version 11
`matter_group_key_map`'s `position` and `matter_resumption`'s
`write_seq`, version 12 `matter_resumption`'s `initiator`, and version 13
`matter_group_table`'s `group_name_absent`.
`store.Store` reads and writes on a database at the last
version only (v13); a host that runs `store.Migrations()` with its own
tool runs every step, through `v13`, and then calls `store.Upgrade` once,
which moves the per-fabric VID settings keys into their fabric's columns.
`store/migrations/v5.up.sql` to `v13.up.sql` hold the statements; the
tables per version are in [Persistence](persistence.md#tables-of-store-the-matter_-schema).

**Costs.** The node writes the same tables. A host that writes a fabric,
an ACL row or a group key directly bypasses the fan-out the node runs for
the command that writes it (the CASE identity, the operational record,
the sessions and subscriptions, the group routing). Read; write only
settings of the host's own.

*Source: `node/node.go` (`Node.Store`, `openStores`), `store/settings.go`, `store/migrations/` (`v5.up.sql` … `v13.up.sql`), `store/migrations.go` (`migrationVersions`), `examples/reference-bridge/persist.go`.*

## `mdns`

**Gives.** The advertisers (`mdns.Responder`, `mdns.Noop`) and
`mdns.Diagnose`; the `mdns.Advertiser` contract carries `Enabled`, the
broadcast events and `Err`.

**When.** A host with its own advertiser — another mDNS stack on the
machine, a test spy — sets `Network.MDNS` to `node.MDNSAdvertiser`.

**Costs.** A host's advertiser replaces the node's: the subtype records
(the `_L<discriminator>._sub` answers commissioners filtering by
discriminator need), the broadcast schedule and the clock the node hands it
(`SetClock`, which only `mdns.Responder` takes) are the host's. The
broadcast events are the contract's: the node calls `ServiceConnected` at
a CASE connection and `TriggerReannounce` on demand, the bridge's
session-teardown, subscription-end and retransmission events call
`ServiceDisconnected` and `ServiceRetransmission` for the session's
fabric's operational service only, and `Node.DiagnoseMDNS` reports a
non-nil `Err`. A wrapper that embeds the advertiser it decorates forwards
all of them. `Node.Stop` closes it either way.

*Source: `node/mdns.go` (`defaultAdvertiser`: `SetClock`; `DiagnoseMDNS`), `node/reannounce.go`, `mdns/advertiser.go`, `mdns/responder.go` (`NewResponder`, `ServiceConnected`), `bridge/reannounce.go` (`triggerSessionReannounce`), `bridge/ackpump.go` (`retransmissionBroadcast`), `bridge/subscribe.go` (`AttachSubscriptionManager`).*

## `secure/…`

**Gives.** `secure/attestation` (the chain types, `LoadChainFiles`,
`BuildTestChain`), `secure/setup` (the onboarding payload codecs),
`secure/spake2`, and below them the session, CASE and PASE machinery.

**When.** A host with a chain the files cannot express — a DAC key held
in an HSM — builds an `attestation.Chain` and sets
`node.AttestationMaterial.Chain` (or returns it from a `node.AttestationProvider`);
its DAC and PAI must name `Config.ProductDescription`'s vendor and product
id, as a chain `AttestationFromFiles` loads must — another product's fails
`node.New` (from the provider: that commissioner's request) with
`attestation.ErrProductMismatch`. A host that prints a payload for a node it
does not run encodes it with `secure/setup`.

A validator that runs without a node — a configuration package, a CLI
that checks a configuration file — imports the bounds from the two leaf
packages directly: `secure/setup` (`IsValidSetupPIN`, `MaxDiscriminator`)
and `secure/spake2` (`IterationsMin`, `IterationsMax`,
`PBKDFMinSaltSize`, `PBKDFMaxSaltSize`), which link no stack behind them
(`secure/sessionparams` and `tlv` only). `node`'s re-exports
(`node.ValidateSetupPIN`, `node.MaxDiscriminator`, `node.PBKDFIterationsMin`
and the rest) are for the host that builds the node: importing `node` for
them links the whole facade, which grew the reference consumer's CLI that
imports its configuration package but no Matter code from 18.4 MB to
32.4 MB (#223).

**Costs.** Everything else in `secure/` is the node's: the session table,
the CASE and PASE responders, the verifier of the commissioning window.
A host that touches them takes the security of the node's commissioning
and sessions into its own hands. Reading them is a facade route,
`Node.SessionDiagnostics`; the accessors `Node.Sessions` and
`Node.Subscriptions` (the aliases `node.SessionManager` and
`node.SubscriptionManager`) hand out the mutating managers and are the
seam, for a host that needs what the diagnostics leave out. Closing is
the node's.

*Source: `node/attestation.go`, `node/config.go` (`AttestationMaterial`), `node/root.go` (`checkProduct`), `node/node.go` (`Sessions`, `Subscriptions`), `node/facade.go` (the re-exports), `secure/setup/setup.go` (`MaxDiscriminator`, `IsValidSetupPIN`), `secure/spake2/spake2.go` (`IterationsMin`, `IterationsMax`), `secure/spake2/wire.go` (`PBKDFMinSaltSize`, `PBKDFMaxSaltSize`), `secure/attestation/files.go` (`LoadChainFiles`).*

## `groups`

**Gives.** `*groups.Manager`: the group table, the key sets, the group
sender.

**When.** A host with its own assembler mounts the Groups and
ScenesManagement servers over the node's manager (`Node.Groups`), or
hands the node a manager it built first (`Config.Groups`).

**Costs.** One manager must serve the endpoints' Groups servers, the
bridge's group routing and the root's GroupKeyManagement; two managers
over one store diverge in memory. A nil `Config.Groups` has the node build
the one manager.

*Source: `node/config.go` (`Config.Groups`), `node/node.go` (`New`: `groups.NewManager` when nil), `node/node.go` (`Node.Groups`).*

## `im/subscription`

**Gives.** `*subscription.Manager` (`Node.Subscriptions`, the alias
`node.SubscriptionManager`): `Active`, `CountBySession`, and `Snapshot`,
every active subscription as a copy (`node.SubscriptionInfo`).

**When.** Rarely: the subscriptions riding on each session are in
`Node.SessionDiagnostics` (`SessionInfo.Subscriptions` and
`SubscriptionIDs`); the manager is for a host that lists them with their
paths.

**Costs.** The manager's lifecycle is the node's; a host that closes
subscriptions itself ends a controller's view without the controller's
request.

*Source: `node/node.go` (`Subscriptions`), `im/subscription/manager.go` (`Snapshot`).*

## `diagevent`

**Gives.** The diagnostic trace's event type (`node.DiagnosticEvent`, an
alias of `diagevent.Event`): the moments that explain a failed pairing,
which the node also serves as DiagnosticLogs.

**When.** A host that shows the trace. Since v0.10.6 the ring is read
on the facade: `Node.DiagnosticEvents`, `Node.OnDiagnosticEvent` and
`Node.OnDiagnosticEventAsync`, sized by `Config.Diagnostics`
([Observability](observability.md)).

**Costs.** None beyond the type: the ring is the node's.

*Source: `node/facade.go`, `node/diagnostics.go`, `node/node.go` (`diagRing`, `ringLogs`), `diagevent/ring.go` (`Event`).*

## `controller/softwareupdate`

**Gives.** The values of the update manager the controller runs — the
image store `Images`, the targets, consents, queue entries and the
`UpdateEvent`s — below the controller's facade. The manager itself is the
controller's (`controller/internal/updates`): the controller builds it
from `controller.Config.OTA`, feeds it the nodes' events and serves its
provider at `controller.OTAProviderEndpoint` of its own tree, and a host
drives it through `Controller.SoftwareUpdates()` (`controller.SoftwareUpdates`:
consents, checks, the queue, `Observe`).

**When.** A host that stores images, reads the ledgers or shows the
update events.

**Identity.** A QueryImage whose vendor and product id are not the ids the
node's attestation validated when it was commissioned
(`client.Record.AttestedVendorID`/`AttestedProductID`) is logged as one
Warn line, `ota.manager.attested_identity_mismatch`, and answered as any
other query: nothing is refused on it. The ids are kept only when the
attestation verified the DAC chain against the trust store up to a
production root, the Certification Declaration is no test one
and no error finding stands; a node commissioned before the
record kept them, without a trust store, under a test root or a test-signed
declaration, or with a failed attestation or an error finding the policy
accepted, is not judged.

**Storage.** `ImagesConfig.Blobs` keeps the image files. A backend whose
own type also implements `softwareupdate.BlobStreamer` (`CreateBlob`,
`OpenBlob`) receives a ledger download as it arrives and is read in place
for every check and BDX transfer; one that does not, `MemoryBlobs`
included, passes each image through memory whole. Embedding a type that
implements `BlobStreamer` promotes it, and the embedding type's own `Put`
and `Get` are then bypassed for image files. A blob that implements
`io.Closer` is closed by the BDX server when its transfer ends.

*Source: `controller/ota.go`, `controller/ota_provider.go`, `controller/software_updates.go`, `controller/internal/updates/manager.go` (and its `manager_*.go`), `controller/internal/updates/provider.go`.*

## `controller/topology`

**Gives.** The network graph of the controller's commissioned nodes, a
port of matterjs-server's `NetworkTopologyService`: `topology.Build`, a
pure function over one `topology.Image` per node (the root endpoint's
NetworkCommissioning, GeneralDiagnostics, ThreadNetworkDiagnostics and
WiFiNetworkDiagnostics, read by `topology.ImageOf`), and `topology.Service`,
which keeps it current — a 2 s debounce after a node's change (a burst
of changes rebuilds at the latest five debounces after its first), a 60 s
periodic rebuild, `Refresh` re-reading the diagnostics of every online
Thread and Wi-Fi node (four at a time, 30 s at most, concurrent callers
sharing one run) — and calls `OnChanged` observers only when the graph
moved. Nodes carry matterjs-server's ids (`"<node id>"`, `br_<EXTADDR>`,
`unknown_<EXTADDR>`, `ap_<BSSID>`), kinds, roles and strengths, so a JSON
mapping is one field per field.

**Border routers.** The controller keeps a passive registry of the Thread
border routers on the LAN (`Controller.BorderRouters`, package
`thread/brdiscovery`, after matter.js's `BorderRouterRegistry`): its DNS-SD
cache admits `_meshcop._udp.local` and `_trel._udp.local`, and the registry
keys each border router by its extended address (TXT `xa`, or a TREL
instance's name). An entry (`brdiscovery.Entry`) has the extended PAN id,
the network, vendor, model and host names, the host's addresses and the
MeshCoP and TREL ports, the versions, the border-agent id, the state bitmap,
the active timestamp and the partition id, the kinds of instance that carry
it (`Sources`) and when it was last seen. Its addresses are `netip.Addr`s, a
link-local one zoned to the interface it was announced on; a changed address
or port is an `EventUpdated`, and when the records expire the entry keeps the
last ones. An entry no instance carries any more
is pruned 24 h later. The registry sends nothing to a border router;
`brdiscovery.Rank` orders the entries a request could be sent to, and
`Controller.ThreadDiagnostics` asks them for the diagnostics of their networks
when the host gives it a transport
([Thread Border Router](thread-border-router.md#diagnostics-of-the-networks-around)). `topology.New` builds with it — a neighbour the
registry knows is a `border_router` node with those fields, a Thread node
without a network name of its own takes the registry's for its extended
PAN id — and rebuilds on its events. `controller.Config.BorderRouters`
`{Disabled: true}` turns it off; `topology.Config.BorderRouters` names
another registry, and `topology.Build(images, entries, now)` takes the
entries directly.

**When.** A host that shows the mesh — the UI's topology page, a server's
`get_network_topology`:

```go
ctrl, err := controller.New(ctx, cfg)
// …
svc := topology.New(ctrl, topology.Config{Clock: cfg.Clock}) // observes ctrl.Registry()
defer svc.Close()
svc.OnChanged(func(ctx context.Context, t topology.Topology) { /* push it */ })
```

A host that answers a client's request for the graph does so with
`svc.Snapshot()`, not `svc.Topology()`: `Snapshot` tells the observers
when the graph moved and moves the change gate to what it returns, so a
node the client was shown and that is removed before the next debounced
rebuild is still told as removed. `Topology` is a pure read, as
matterjs-server's `getTopology` is.

**Costs.** A node's change event says that a report applied, not which
cluster: every report schedules a debounced rebuild (matterjs-server
filters to the four network clusters), so a burst is bounded at five
debounces, or a node that reports every second would hold every rebuild
off until the periodic one; the hash keeps an unchanged graph from the
observers. An extended address two nodes claim, or an RLOC16 two nodes
of one Thread network claim (an RLOC16 is unique only within a network,
so it is keyed by the extended PAN id), resolves to neither
(matterjs-server keeps the later claim): a neighbour naming it shows as
`unknown_<EXTADDR>`, and with `topology.Config.Logger` set the service
logs each such claim once (`matter.controller.topology.claim_collision`). The route-table edges of matterjs-server are not
built.

**Further sources.** Nodes the controller has not commissioned join the
graph through `Service.AddSource`, matterjs-server's `addNodeSource`: a
`topology.Source` lists its `Image`s, which the service builds from but
never reads on `Refresh`; a neighbour matched by RLOC16 links across
sources. go-fabric-server registers its imported test nodes
(`import_test_node`) this way, so the graph matches what `get_nodes`
serves, and calls `Service.Changed` when one is added or removed:

```go
remove := svc.AddSource(testNodes) // a pointer; registering it twice adds it once
defer remove()
// on import or removal of a test node:
svc.Changed() // a debounced rebuild
```

*Source: `controller/topology/build.go`, `controller/topology/thread.go`, `controller/topology/service.go`, `thread/brdiscovery/registry.go`, `client/discovery/watch.go`, `controller/controller.go` (`BorderRouters`).*

## `controller/refresh`

**Gives.** Attributes that a subscription does not keep current, read
again on a schedule. What the model gives the changes-omitted quality, a
node leaves out of its reports by design, and some products leave out
more. A `refresh.Rule` has a `Select`, which names the
attributes to read of a node by its image, an `Interval` (60 s at least)
and the time to the `First` round (30 s at least). `refresh.New` runs the
rules over a controller: one node after the other, two seconds apart, a
long-idle-time node when it wakes. The values land in the node's image
and reach its observers as reported ones do. Two rules rest on the
standard data model:

- `refresh.ThreadTables()` — the neighbour table, the route table and the
  network interfaces of every Thread node, once a day, so that a
  `topology.Service` over the same controller does not age.
- `refresh.ChangesOmitted(every, clusters...)` — the attributes with
  that quality, of the clusters named. There is no default set: every read
  costs a mesh airtime and a battery charge.

**When.** You draw a Thread graph over days, you show a diagnostics
counter, or a product keeps a value in a cluster of its vendor's and does
not report it. What a product needs is the host's knowledge, so go-fabric
has no rule for one; the host writes it over the definition of the
cluster it brings:

```go
svc := refresh.New(ctrl, refresh.Config{Rules: []refresh.Rule{
	refresh.ThreadTables(),
	{
		Name: "example plug", Interval: time.Minute, First: 45 * time.Second,
		Select: func(n *client.Node) (paths []client.AttributePath) {
			root := n.Endpoint(0)
			info, _ := basicinformation.StateFrom(root.Cluster(basicinformation.ClusterID))
			if info.VendorId != vendorID {
				return nil
			}
			for _, ep := range n.Endpoints() {
				if ep.Cluster(electricalpowermeasurement.ClusterID) != nil {
					return nil // its firmware has the standard cluster, which it reports
				}
				if _, ok := ep.Cluster(plug.ClusterID).Value(plug.AttrWatt); ok {
					paths = append(paths, client.AttributeAt(ep.Number(), plug.ClusterID, plug.AttrWatt))
				}
			}
			return paths
		},
	},
}})
defer svc.Close(context.Background()) // before the controller's
```

`Select` runs as a node connects, as its structure changes and before
each read, on any goroutine; it reads the image and nothing else.

A rule without a `Select` does not run, and an `Interval` or `First`
that is set below its minimum is raised to it; the log has a warning for
either. When the controller closes before the service, its nodes go
offline and the rounds stop with them.

*Source: `controller/refresh/refresh.go`, `controller/refresh/rules.go`, `controller/refresh/vendor_rule_test.go`.*
