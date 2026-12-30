# Migrating to the facade

For a host that imports packages below `node/` today. The worked example is
[OpenCCU-Loom](https://github.com/SukramJ/openccu-loom); its locations are
given as `file:line` in that repository, taken when loom pinned go-fabric
`v0.6.0` (`go.mod:36`), and the table was checked against that pin. Loom
migrated from `v0.7.3` (SukramJ/openccu-loom#998), and the cited lines
still held there. Each row names the facade route, or the section of
[Advanced seams](advanced-seams.md) when the symbol stays below the facade.

## Symbol → route

| Package | Symbol (loom) | Route |
| --- | --- | --- |
| `bridge` | `StartHealthProbe`, `DefaultProbeInterval` (`cmd/openccu-loom/daemon_matter.go:571`) | `Config.Health{Interval}` with `Node.OnHealthSample`; `node.DefaultProbeInterval` |
| `bridge` | `HealthSample` (`daemon_matter.go:1433`, `:1437`) | `node.HealthSample`; `Node.Health` returns the last one. `Node.OnHealthSample` gets every verdict; an unhealthy one is what `RecordUnhealthy` received |
| `bridge` | `RandomPasscode`, `RandomSalt` (`daemon_matter.go:282`, `:297`; `matter_window_adapter.go:153`, `:157`), `RandomDiscriminator` (`matter_window_adapter.go:149`) | `node.NewCommissioningCredentials`; `Commissioning.WindowCredentials(timeout)` for the ephemeral window (`matter_window_adapter.go:165-171`) |
| `bridge` | `ErrAdministratorWindowOpen`, `ErrCommissioningWindowAlreadyOpen` (`matter_window_adapter.go:208`), `ErrCommissioningWindowNotConfigured` (`matter_status_adapter.go:105`) | `node.ErrAdministratorWindowOpen` (the same value), `node.ErrCommissioningBlocked`; the other two went with the bridge's window opener (`Node.OpenBasicWindow`) |
| `bridge` | `Snapshotter` (`daemon_matter.go:915`), `TCPConfig` (`daemon_matter.go:56`) | `node.Snapshotter`, `node.TCPConfig` |
| `bridge` | `*CommissioningWindow` (`matter_status_adapter.go:33`, `matter_window_adapter.go:71`) | `Node.Window()` to read it, `Node.OpenOwnWindow`, `Node.OpenBasicWindow`, `Node.CloseWindow`, `Node.SetCommissioningBlocked` to act on it |
| `bridge` | `LocalAddr` (`daemon_matter.go:562`, `matter_status_adapter.go:47`) | `Node.LocalAddr` |
| `bridge` | `*Bridge` with `Topology` (`daemon_matter.go:1315`, `matter_window_adapter.go:98`), `NotifyDeviceReachable` (`daemon_matter.go:974`), `ControllerRTT` (`daemon_matter.go:584`) | stays: [`bridge`](advanced-seams.md#bridge) through `Node.Bridge`; `NotifyDeviceReachable` is removed — `SetReachable` on each endpoint of `Topology.Device(key)`, or `device.Device.SetReachable` in the facade |
| `store` | `New`, `*Store` (`daemon_matter.go:373`, `:137`) | `node.StorePath` for a file the node opens; a shared handle stays [`store`](advanced-seams.md#store) (`node.StoreDB.Credentials`, `node.StorePorts`) |
| `store` | `FabricRecord` (`internal/north/rest/handlers/matter.go:231`) | `Node.FabricInfos`: `FabricInfo` carries index, fabric and node id, root public key, compressed fabric id, `VendorID` and `Label` |
| `store` | `SettingUniqueID` (`daemon_matter.go:520`, a comment) | `Node.UniqueID` |
| `secure/setup` | `IsValidSetupPIN` (`daemon_matter.go:277`, `internal/config/validate.go:167`), `MaxDiscriminator` (`validate.go:158`) | `node.ValidateSetupPIN`, `node.MaxDiscriminator`; `Config.Validate` checks both. A validator that runs without a node (a configuration package, a CLI) stays on `secure/setup`: [`secure/…`](advanced-seams.md#secure) |
| `secure/setup` | `Payload`, `QRCode`, `ManualCode`, `DiscoveryOnIP` (`matter_window_adapter.go:176-187`) | `Node.PairingCodesFor(WindowCredentials)` for a window opened with the host's credentials; `Node.SetupPayload()` (`.QR`, `.Manual`) for the configured ones |
| `secure/setup` | the same (`internal/north/rest/handlers/matter.go:60-72`, without a node) | stays: [`secure/…`](advanced-seams.md#secure) |
| `secure/spake2` | `PBKDFMinSaltSize`, `PBKDFMaxSaltSize` (`daemon_matter.go:289`), `IterationsMin`, `IterationsMax` (`internal/config/validate.go:163`, `internal/config/config.go:1087`) | `node.PBKDFSaltMin`, `node.PBKDFSaltMax`, `node.PBKDFIterationsMin`, `node.PBKDFIterationsMax`; a validator that runs without a node stays on `secure/spake2`: [`secure/…`](advanced-seams.md#secure) |
| `secure/operational` | `Manager` (`daemon_matter.go:153`, `:1193`) | `node.SessionManager` (the same type) |
| `im/subscription` | `Manager` (`daemon_matter.go:154`, `:1194`) | `node.SubscriptionManager` (the same type); [`im/subscription`](advanced-seams.md#imsubscription) |
| `secure/attestation` | `LoadChainFiles`, `ChainFiles`, `ErrNoChainConfigured` (`daemon_matter.go:318`, `:329`) | `node.AttestationFromFiles{Files: …}` in `Config.Attestation` (`node.AttestationFiles`); loom starts on a chain that does not load and blocks commissioning (`daemon_matter.go:480-491`, `:552-554`): `AttestationFromFiles.BlockCommissioningOnError`, the error in `Node.AttestationError`. Files naming nothing keep the test chain, so `ErrNoChainConfigured` has no counterpart |
| `mdns` | `NewZeroconf`, `NewSubtypeResponder`, `NewNoop`, `Advertiser` (`daemon_matter.go:81-121`) | a nil `Network.MDNS`; `node.MDNSOff{}` for loom's `noop`; a host that builds the advertiser itself calls `mdns.NewResponder()` and hands it over as `node.MDNSAdvertiser{Advertiser: …}` ([the mDNS responder](#removed-or-changed-in-v0170-the-mdns-responder)) |
| `mdns` | `IsEnabled` (`daemon_matter.go:1263`), `Diagnose` (`:1289`), `Advertiser.Active` (`:1265`) | `Node.MDNSEnabled`, `Node.DiagnoseMDNS`, `Node.MDNSServices` (`node.MDNSFinding`, `node.MDNSService`) |
| `endpoint` | `SourceKey` (`internal/store/matterendpoint/sourcekey.go:68`), `Topology` (`daemon_matter.go:916`) | `device.SourceKey`, `node.Topology`; a source's availability (`assembler.go:861`) is `Device.SetReachable` |
| `endpoint` | `Assembler`, `New`, `Spec` (`assembler.go:155`, `:184`, `:627`); `endpoint/sqlitestore` (`internal/store/matterendpoint/store.go:10`) | the node's Aggregator with partitions (`Aggregator.Partition`, `Batch`) and the device kit; a host with an assembler of its own stays on [`endpoint`](advanced-seams.md#endpoint) |
| `endpoint` | `ComposeNodeLabel` (`assembler.go:641`) | `device.ComposeNodeLabel(base, suffix)` (#239); `device.New`, `Device.Rename` and `Device.Update` cap a name at the NodeLabel maximum themselves |
| a type with a `Spec()` of its own, replaced under the same key when the host's name changed (loom's step 2) | `Device.Update(ctx, func(*device.HostStatement){…})`: the host's name and addresses change on the bound device (reachability is `Device.SetReachable`); the name is served at once and persisted nowhere, a controller-written label wins (#238) |
| `groups` | `NewManager` (`daemon_matter.go:388`, `Config.Groups` at `:534`) | a nil `Config.Groups` builds the manager; `Node.Groups` returns it. With an own assembler it stays [`groups`](advanced-seams.md#groups) |
| `bootid` | `EnableRotation` (`daemon_matter.go:409`) | `node.Config.RotateUniqueIDs`, per node (the package is removed) |
| `diagevent` | `Event` (`internal/north/rest/handlers/matter.go:556`) | `node.DiagnosticEvent`; [`diagevent`](advanced-seams.md#diagevent) |
| `cluster/core` | `SoftwareVersionFromString` (`daemon_matter.go:527`) | `node.SoftwareVersionFromString` |
| `cluster/core` | `RegulatoryIndoorOutdoor` (`daemon_matter.go:506`) | `node.RegulatoryIndoorOutdoor` for `Commissioning.LocationCapability` |

## Changed after v0.48.0: `Controller.Pair` takes a target

`Controller.Pair` takes a `controller.PairTarget` in the place of the
pairing code, and `Controller.PairDiscovered` is gone. The options are the
same, with another default for one of them: with `PairOptions.PASETimeout` at 0
a device found by a search has the search's bound for its PASE
(`PairOptions.SearchTimeout`, three minutes by default), where it had 30 s; a
device at a known address keeps the 30 s. A host that wants them for every
device sets `PASETimeout`. A device that is found and whose attempt has not
started when the search ends is `discovery.ErrDiscoveryIncomplete`; it was
`controller.ErrNoDevice`, which is now the error when no device answered.

| Before | Now |
| --- | --- |
| `c.Pair(ctx, code, opts)` | `c.Pair(ctx, controller.ByCode(code), opts)` |
| `c.PairDiscovered(ctx, dev, passcode, opts)` | `c.Pair(ctx, controller.Discovered(dev, passcode), opts)` |
| `c.Discover` for a discriminator, then `c.PairDiscovered` of the first device found | `c.Pair(ctx, controller.ByPasscode(id, passcode), opts)`: it tries every device `id` selects and commissions the one that takes the passcode |
| an interface of the host's with `Pair(ctx, string, controller.PairOptions)` and `PairDiscovered` | one method `Pair(ctx, controller.PairTarget, controller.PairOptions)`. A target does not show its code or passcode, so a test double that checks them stands in front of the place that makes the target |

## Changed after v0.45.0: the group table's GroupName (schema v13)

A group table entry records whether it carries a GroupName: nil is a group
without a name. A group Groupcast JoinGroup creates has no name, and its
GroupTable entry leaves GroupName out (was `""`), as matter.js does;
JoinGroup on a group the Groups cluster named keeps the name, and ViewGroup
answers `""` for an unnamed group (TC-SC-5.1 step 12b).

| Before | Now |
| --- | --- |
| `store.GroupTableEntry.GroupName`, `groups.TableEntry.GroupName`, `core.GroupInfoMapStruct.GroupName` are `string` | they are `*string`; a caller that read the name checks for nil |
| `groups.Manager.AddEndpointForGroup` takes the name as `string` | takes it as `*string`; a caller that passed a name passes `&name` (or `new("…")`) |
| a host that carries the schema in its own migrations | applies `store/migrations/v13.up.sql` (`matter_group_table.group_name_absent`); `store.Migrations()` has 13 steps; the schema fingerprint after `store.Apply` is `bf16827a9dfeb74d7ba041e749ab5798211529d5a47d18c23940d2c4ec7daf23`; an entry stored before v13 keeps its name |
| a host's own `store.Port` implementation | stores the difference between no name and `""` (storetest `groups`) |

## Changed after v0.35.0: typed identifiers, one transport seam, the generated vocabulary

The wave released as v0.36.0 breaks signatures across the module; the
`[Unreleased]` section of the [CHANGELOG](../../CHANGELOG.md) names every
break with its migration, and
[ADR 0034](../adr/0034-one-transport-seam.md) and the amendment of
2026-12-06 to [ADR 0013](../adr/0013-generated-cluster-definitions.md)
give the reasons. The routes a host meets most:

| Before | Now |
| --- | --- |
| a cluster, attribute, command or event id, an endpoint number, fabric index, node id, device type id, vendor id, group id, fabric id, event number or data version as a bare integer | its `datatype` type (`datatype.ClusterID`, `datatype.EndpointNumber`, …); a constant fits as it is, a variable converts once where it enters |
| a session id, exchange id or message counter as `uint16` / `uint32` | `datatype.SessionID`, `datatype.ExchangeID`, `datatype.MessageCounter` |
| `im.AttributeValueWriter` / `im.EventDataWriter` without a result | they return `error`; `im.ErrUnencodableValue` for a value with no encoding |
| `exchange.StatusReport`, `bdx.StatusReport`, `mrp.EncodeStatusReport` | `mrp.StatusReport{…}.Encode()`, `mrp.DecodeStatusReport` |
| a `bridge.PaseHandler` / `CaseHandler` method returning `(uint8, []byte, error)` | `(mrp.HandshakeReply, error)` |
| `node.SessionIntervals`, `controller.SessionIntervals` with their own checks | aliases of `sessionparams.Intervals`; `Validate` names the reason |
| `mdns.OperationalResolver` on a bare bridge | `br.AttachOperationalResolver(r)` with a resolver that answers a `bridge.OperationalInstance` — a `*discovery.Names` wrapped, its addresses and TXT `SII` / `SAI` / `SAT` translated; a node attaches its own |
| `exchange.Session.Addr`, `SetAddr`, `exchange.TransportTCP`, `Manager.HandleDatagram`, an `AddressOverride` `*net.UDPAddr` | `Session.Route`, `SetRoute`, `route.TransportTCP`, `Manager.HandleMessage(buf, route)`, `route.FromUDPAddr(addr)` |
| `message.Header.Marshal()` | `MarshalPacket()` (`ProtocolHeader.MarshalPayload()`), with its error |
| a `cluster/wire` identifier or request type, a second name of a generated identifier in a `cluster/` server package (`onoff.FeatureLT`, `energy.EvseState`, `camera.ZonePort`, `levelcontrol.LevelSource`, …) | the identifier of `cluster/spec/<cluster>` (`onoffdef.FeatureLighting`, `energyevsedef.StateEnum`, `zonemanagementdef.ZonePort`, `levelcontroldef.LevelSource`; the CHANGELOG lists every name); a server takes the generated request (`lvldef.MoveToLevelRequest{…}`), not a tag map |
| `wire.NewAdministratorCommissioning`, `wire.WindowController`, `wire.OpenWindowParams` … | the same names in `cluster/core` |
| `core.ArmFailSafeRequest`, `core.AddNOCRequest`, `core.KeySetWriteRequest` and the other `cluster/core` request structs | the generated requests (`gencommdef.ArmFailSafeRequest`, `opcredsdef.AddNocRequest`, `gkmdef.KeySetWriteRequest`, …) |
| `bridge.Bridge.FailSafeExpired`, a host GeneralCommissioning server the bridge asserted on | the server implements `contract.GeneralCommissioningServer` (the fail-safe's and the completion's PASE session closers, the attempt tracker, the window's end and state); `AttachRootClusters` refuses one that does not, and attaches nothing |

## Changed after v0.35.0: the server contract, the subject, the ports and one shape per form

The second half of the wave released as v0.36.0 settles how a server, a
port and a constructor look. The `[Unreleased]` section of the
[CHANGELOG](../../CHANGELOG.md) names every break with its migration and
the four known consumers' sites;
[ADR 0036](../adr/0036-the-server-contract.md) gives the reasons for the
server contract, [ADR 0035](../adr/0035-module-private-seams.md) for the
seams that left `internal/`. The routes a host meets most:

| Before | Now |
| --- | --- |
| `MatterClusterID()`, `MatterReportable()` and the optional capabilities a server implemented beside them (`MatterAttributes`, `MatterAcceptedCommands`, `MinWritePrivilege`, `TimedCommander`, …, each found by a type assertion) | `MatterDescribe() contract.ClusterDescription`, one value: the lists are the whole set (a left-out attribute answers `UNSUPPORTED_ATTRIBUTE` without a read), privileges can only be raised; `contract.ServerBase` embedded refuses writes and commands |
| `MatterRead(attrID)`, and a fabric-filtered read through `contract.FabricScopedReader` (`MatterReadFiltered`) | `MatterRead(ctx, attrID)`: `contract.SubjectOf(ctx)` is the reader; a host's own read of a fabric-scoped attribute stamps `contract.WithSubject(ctx, contract.InternalSubject())`, without it it sees what a request without a fabric sees |
| `MatterWrite(…) error` with `MatterWriteChanged(…) (bool, error)` (`contract.ChangeReportingWriter`) or `contract.ChangeNamingWriter` | `MatterWrite(ctx, attrID, value) (changed []datatype.AttributeID, err error)`: the attributes the write changed, none for the held value |
| `contract.ClusterQuiescer` (`MatterQuiesce()`) | `contract.Lifecycle`: `MatterStart(ctx) error`, `MatterClose(ctx) error`; a close error at `Stop` is `ErrStopIncomplete` joined with it |
| the accessing fabric, the FabricFiltered flag and the PASE state read from context stamps (`im.FabricFilterFromContext`, …) | one `contract.Subject` (`SubjectOf`, `AccessingFabric`, `IsPASE`, `FabricView`); the zero value is no one and every gate refuses it |
| a bare `bridge.Bridge` that started without a port | `Start` refuses a missing required port (ACL lister or `endpoint.UnenforcedACL`, session lookup, session registry, ack tracker, subscription manager, CASE handler provider; group messaging with a Groups server), each error wrapping `bridge.ErrPortMissing`; the `Attach…` methods return `error`, `bridge.ErrRequiredPortFixed` from `Start` on; `bridgetest.AttachRequiredPortsUnenforcedACL` in a test |
| `Node.Start` / `Node.Stop` that logged a failed step | `errors.Is(err, node.ErrStartIncomplete)` — the node runs —, `errors.Is(err, node.ErrStopIncomplete)` — the node is stopped, the next `Stop` closes its store |
| `GeneralCommissioningConfig.OnCommissioningComplete`, `OpcredsConfig.OnFabricRemoved` / `OnFabricUpdated`, the replacing `Set…` hooks of the root servers | `GeneralCommissioning.OnCommissioningComplete(fn)`, `OperationalCredentials.OnFabricRemoved(fn)`, `OnFabricUpdated(fn)`, `OnFabricLeaving(fn)`, `OnAdminEntryInstalled(fn)`, each returning `stop`; the facade's own registration runs first. The fail-safe's consequences are a role, `GeneralCommissioningConfig.FailSafeContext` (`core.FailSafeContext`, `core.FailSafeControl`) |
| `client.Hooks`, `controller.Config.HooksFor`, `topology.Changes` | `Registry.OnNode…` and `Node.On…` registrations, each returning `stop` |
| `softwareupdate.New`, `softwareupdate.Manager` | `controller.Config.OTA` and `Controller.SoftwareUpdates()` (`controller.SoftwareUpdates`); the manager is `controller/internal/updates` |
| `sigma.Identity.PrivateKey`, `attestation.Chain.DACKey`, `OpcredsConfig.DACPrivateKey` | `Identity.Signer`, `Chain.DACSigner`, `OpcredsConfig.DACSigner`, each a `crypto.Signer` (an `*ecdsa.PrivateKey` is one); `attestation.CheckSigner` refuses a key that is not P-256 |
| the three NOC extractors and `VerifyAndExtractPubKey` | `sigma.PeerVerifier.Verify(noc, icac) (sigma.PeerIdentity, error)`: a NOC whose CATs do not decode fails the handshake |
| `attestation.PAAStore` without a context, `Revocations` by assertion | `PAAStore` ctx-first with `IsRevoked`; embed `attestation.NoRevocationCheck` to say "no revocation check" |
| `node.Store{Path}`, `{DB}`, `{Credentials, Endpoints}`; `Config.Advertiser`, `node.MDNS{Off}`; `node.Attestation{Files}`, `{Chain, CertificationDeclaration}`, `{Provider}`; `node.TimeSynchronization{Off}`, `{Config}` | the variants `node.StorePath`, `StoreDB`, `StorePorts`; `Network.MDNS` with `node.MDNSResponder`, `MDNSOff`, `MDNSAdvertiser`; `node.AttestationFromFiles`, `AttestationMaterial`, `AttestationProvider`; `node.TimeSynchronizationOff`, `TimeSynchronizationFeatures` |
| a nil `OTAConfig.Applier` that installed in place | `node.ErrOTAApplierRequired`: the host's applier is required; `OTAConfig.CanConsent` (default false) says whether it can ask the user |
| `NewServer`, `New…Server`, a panicking twin, positional parameters, `SetLogger` / `SetClock` after construction | `New<Cluster>(<Cluster>Config) (*T, error)` in every server package (`thermo.NewThermostat`, `core.NewIdentify(core.IdentifyConfig{…})`, …) |
| `SetAttributes(map[datatype.AttributeID]any)` on a server | the typed server's `Set(patch)`; on a `specserver.Server` `SetAttributes(patch)`, `SetAttributesFrom(origin, patch)`, `SetAttributesKept(origin, patch, keep)` and the transaction `Begin()` (`Tx`); a wrapper that saves or emits around every store path sets `specserver.Config.AroundStore` |
| an alias of a lower layer's type outside the facade (`fabrictest.ReadRequest`, `fabrictest.Privilege`, `handshake.PeerAddress`, `cluster.DataVersionTracker`, `cluster.AttrGlobal…`, `endpointtest.FakeStore`, …) | the type itself (`client.ReadRequest`, `datatype.Privilege`, `exchange.PeerAddress`, `contract.DataVersionTracker`, `spec.Attr…`, `endpoint/memstore.Store`); aliases remain in `node`, `controller`, `device` and `controller/client` only |

## Moved after v0.33.0: the server runtime to `cluster/specserver`

`cluster/spec` is the model vocabulary alone; the server runtime — what a
server derives from a definition, the generic server, its parts and the
typed adapters — is `thingfabric.dev/go-fabric/cluster/specserver`
([ADR 0033](../adr/0033-cluster-spec-split-vocabulary-and-server-runtime.md),
issue 683). One move, no forwarder: import `cluster/specserver` beside
`cluster/spec` and rename as below. The generated packages
`cluster/spec/<cluster>` keep their shape; a host that only declares
devices, reads values or uses a client is not affected.

| Before (`cluster/spec`) | Now (`cluster/specserver`) |
| --- | --- |
| `spec.New(def, opts)` / `spec.NewServer(def, opts, cfg)` | `specserver.NewElements(def, sel)` / `specserver.New(def, sel, cfg)` — `New` changes meaning: it returns the `*Server` |
| `spec.Instance`, `spec.Options`, `spec.ServerConfig` | `specserver.Elements`, `specserver.Selection`, `specserver.Config` |
| `spec.Peers`, `spec.PatchValuer` | `specserver.Siblings`, `specserver.Patch` |
| `spec.OnChangedOf`, `spec.OnChangedAsyncOf`, `spec.OnWriteOf`, `spec.HandleOn`, `spec.ChangesOf`, `spec.MarkChangedOf` | `specserver.OnChanged`, `specserver.OnChangedAsync`, `specserver.OnWrite`, `specserver.Handle`, `specserver.Changes`, `specserver.MarkChanged` |
| `spec.AdmitRequest`, `spec.CheckWritten` | `specserver.CheckRequest`, `specserver.CheckWrite` |
| the promoted field `srv.Instance` of a server embedding `*spec.Instance` (`Instance:` in a composite literal) | `srv.Elements` (`Elements:`); promoted methods are unaffected |
| `spec.StatusOf`, `spec.CarriesStatus` | `specserver.StatusOf`, `specserver.CarriesStatus` (they recognise a host's `contract.StatusError`) |
| every other runtime identifier — `Server`, `Source`, `Sink`, `CommandHandler`, `SelfHeld`, `NewSelfHeld`, `InvokeHeld`, `RequestOf`, `HostHandlers`, `Events`, `WriteVeto`, `Wrapper`, `NewWrapper`, `NewWrapperOn`, `Queue`, `SetPatch`, `StateOf`, `HandlerOf`, `AttributeSetter`, `BeforeWriteSetter`, `ChangeMarker`, `CommandRegistrar`, `EventEmitting`, `CheckResponse`, `CheckResponseAsWritten`, `HandForm`, `SplitHandForm`, `MapFields`, `FieldMap`, `VerifyFieldMaps`, `DefinitionFormer`, `ClusterDeclaration`, `HookError` and the 20 `Err…` of the server, the element set, the typed forms and field conformance | the same name in `specserver` |
| an error text starting `"spec: "` from one of those | `"specserver: "`; match the error with `errors.Is`, not by its text |

What stays in `cluster/spec`: the definition types, conformance
(`Context`, `CheckFeatures`, `EnumSupported`, `ErrUnknownFeature`,
`ErrFeatureSelection`), the codecs, `Attr…`, the value forms (`Stored`,
`Convert`, `Assign`, `DecodeAttribute`, `StateReader`, `EmptyListDefault`)
and the status type (`StatusError`, `Errorf`).

## Removed after v0.33.0: every deprecated identifier

The cleanup wave (issue 682) removed every identifier that carried a
`Deprecated:` paragraph, without an alias or a forwarding name: before
`v1.0.0` a replaced name goes in the release that replaces it. The
`[Unreleased]` section of the [CHANGELOG](../../CHANGELOG.md) lists each
removed group under `### Removed` with its migration, the route its
`Deprecated:` paragraph named; the sections below that announced a
deprecation keep their tables as the route.

## Retired in v0.29.0, removed in v0.36.0: the extension `BD-chip-Thermostat-Schedules`

matter.js released MatterScheduleConfiguration (#5044, pin `db91886c`), so
the Thermostat's MSCH is no longer ahead of matter.js: the device layer
composes it when the declaration sets
`thermostatdef.FeatureMatterScheduleConfiguration` (or
`ThermostatConfig.Features` has it), under any
policies. From v0.29.0 to v0.35.0 the register ID was retired
(`surface.RetiredExtensions`, `surface.ExtensionRetired`): still accepted,
selecting nothing. v0.36.0 removes both functions and the ID with them:

- `node.AheadRows()` no longer lists it, so a host that validates its
  configuration against that list refuses it as an unknown extension.
- `surface.Policies.Extensions` treats it like any ID the module does not
  declare: it selects nothing, but it now counts in
  `surface.Policies.Digest()` and appears in `surface.Report.Extensions`.
  Drop it from the policies.
- `thermo.Ahead` has no key for it.

| Before | Route |
| --- | --- |
| `surface.NewExtensions("BD-chip-Thermostat-Schedules")` beside a Thermostat that declares MSCH | drop the ID; declaring the feature is enough |
| a host flag that enabled the ID *and* made the device request MSCH | keep the flag on the device's feature; the policies need nothing |
| a test asserting `ErrExtensionNotEnabled` for MSCH, or `Reference.Ahead == "BD-chip-Thermostat-Schedules"` | MSCH composes under the zero-value policies and no decision names a row |
| a test asserting the ID in `Report.Extensions` | drop the ID from the policies |
| `surface.RetiredExtensions()`, `surface.ExtensionRetired(id)` | removed; `node.AheadRows()` lists the open rows only |

The reference daemon's `--thermostat-schedules` keeps its meaning (MSCH on
the demo thermostat, off by default); `--extensions
BD-chip-Thermostat-Schedules` stops it with the unknown-extension error.

## Deprecated in v0.24.0, removed after v0.33.0: the OTA provider's hooks

The OTA provider's requestors now have update attempts, owned by the
provider's manager: `OTAProviderConfig.Manager` (`cluster/core`, `node`,
`controller/softwareupdate.ProviderConfig`), an `OTAUpdateManager`. A
provider without one runs the default manager
(`core.NewOTAStandaloneManager`), which queues no update. The hooks that
stood in for the manager are removed; the default manager takes the
peers' session activity at construction
(`core.OTAStandaloneManagerConfig.SessionActivity`), which a node supplies
itself.

| Symbol | Route |
| --- | --- |
| `OTAApplyPolicy`, `OTAProviderConfig.ApplyPolicy` (`cluster/core`, `node`, `softwareupdate.ProviderConfig`) | `OTAProviderConfig.ApplyDelay` for the delay the policy answered with Proceed; a refusal of one's own goes into an `OTAUpdateManager` |
| `core.OTAProviderConfig.OnStatusChange` | `OTAProviderConfig.OnAttemptStatus`, fed for every manager; on a `Node`, `Node.OnOTAProviderStatus` |
| `OTAProviderConfig.RebootQuery`, `.TransferBlockSize`, `core.OTAProviderConfig.SessionActivity`, `softwareupdate.ProviderConfig.OnStatusChange` | the manager's `AdmitQuery` and `BDXTransferOptionsFor` |
| `softwareupdate.Manager.OnStatusChange`, `Manager.SuppressNextStartUp` | `ProviderConfig.Manager`: the provider reports to the manager's attempts, and the manager judges a restart query itself |

A host with its own OTA update logic implements `OTAUpdateManager`
(embedding `OTAUpdateAttempts` keeps the Matter rules) and sets
`OTAProviderConfig.Manager`; the removed provider hooks go,
`ApplyPolicy`'s delay becomes `ApplyDelay`, and `OnAttemptStatus` (or the
node's `OnOTAProviderStatus`) observes the statuses. A host without one
sets nothing: the default manager runs the rules; it delegates consent
only with `DelegateConsentToRequestor`.

A host that serves `softwareupdate.Manager`'s updates builds the provider
from `Manager.ProviderConfig()` and copies `Manager` and `ApplyDelay`:
only then does `Manager.RemoveConsent` take the apply right of the node's
offers. A provider built without `Manager` runs the default manager,
whose attempts `softwareupdate.Manager` does not see — `RemoveConsent`
then closes the gap only for the manager's queued update, not for an
offer the default manager made — and `ProviderConfig()` no longer fills
the hooks such a host copied.

## Changed in v0.24.0: the update queue's phases and the NOC rotation

`controller/softwareupdate.Manager` follows matter.js's update
phases. No signature changed; what a host observes did:

| Call | Before | Now |
| --- | --- | --- |
| `AddUpdateConsent` for an address no node has | the consent was stored, `false` | `ErrNoNode` (also an `ErrNotApplicable`); nothing stored |
| `AddUpdateConsent` for a version no newer than the node's own | stored | `false, nil`, nothing stored |
| `ForceUpdate` for an address no node has | `ErrNotApplicable`, the consent stored | `ErrNoNode` (`errors.Is(err, ErrNotApplicable)` still holds) |
| `QueuedUpdates` | a failed update listed until it left the queue | a failed update is not listed for 24 hours unless the node retries it; an update whose announcement runs is `in-progress` |
| `Observe` (`UpdateFailed`) | on a node's deletion and on each failure | once per consent; none on a node's deletion or a failed consent's 24-hour expiry |
| `Observe` (`UpdateConsentChanged`) | on a consent change | also on a failed consent's expiry and when a node is deleted or found gone by the update check |

A host that maps the manager's errors to its own answers maps `ErrNoNode`
to "node not found" with `errors.Is(err, softwareupdate.ErrNoNode)` before
it tests `ErrNotApplicable`. go-fabric-ui (`792d15b`) meets this in
`fabricui/gofabric/updates.go`: `:204` (`AddUpdateConsent`, which tests
`ErrMismatch` only, so `ErrNoNode` would surface as a 500 — map it to
`fabricui.ErrNodeNotFound`), `:62` (`QueuedUpdates`) and `:172` (the
`Observe` events it passes through: fewer `failed`, `consent_changed` also
on expiry and node deletion).

`client/interaction.Interaction.Close` closes only the subscriptions that
interaction established, as matter.js's `ClientInteraction.close`; a caller
that relied on it ending every subscription of the peer calls
`CloseSubscriptions` first. `controller/client.Registry.UpdateOperationalCertificate`
is new and additive; while it runs, a `Commission` or `Decommission` of the
same node answers `ErrFabricOperationInProgress`, whose text now names the
certificate update — a caller that tests it with `errors.Is` is unaffected.

## Deprecated in v0.23.0, removed after v0.33.0: `Bridge.ConnectPeer` and `Bridge.ConnectOtaProvider`

A node reaches the peers its device-side servers talk to — the OTA
requestor's provider, the camera's WebRTC requestor — over its own peer
path ([ADR 0032](../adr/0032-the-device-sides-peer-path.md)): a live session
of either of its stacks that carries the command (TCP for a Large Message
command), else one its client stack establishes. The node wires it; a host
calls nothing.

| Symbol | Route |
| --- | --- |
| `Bridge.ConnectPeer(ctx, fabricIndex, nodeID)` | inside a node: nothing, the node attaches its peer path to every `camera.Provider`; a live session without a handshake: `Bridge.LivePeerSession(fabricIndex, nodeID, bridge.PeerSessionRequirement{LargeMessage: …})` |
| `Bridge.ConnectOtaProvider(ctx, fabricIndex, nodeID)` | inside a node: nothing, the OTA requestor uses the peer path; a bridge run without a node attaches its own `core.OtaProviderConnector` |
| a camera signal over UDP | refused before sending with `camera.ErrNoLargeMessageTransport`: give the node the TCP client role (`Network.TCP.Outgoing`) |

## Removed in v0.22.0: `fabrictest.UseWiFiCommissioning`

Wi-Fi commissioning is part of the facade: `node.Network.WiFi` is the
node's Wi-Fi interface, and its `Driver` mounts NetworkCommissioning
with the Wi-Fi feature in place of the Ethernet one.

| Symbol | Route |
| --- | --- |
| `fabrictest.UseWiFiCommissioning(cfg, driver)` | `cfg.Network.WiFi = &node.WiFi{Driver: driver}`; a test that also has a reporter sets both fields of the one `WiFi` |
| a `node.Network.WiFi` with only a `Reporter` | unchanged; a `WiFi` with neither `Driver` nor `Reporter` is `ErrInvalidConfig` |

A Linux host uses `thingfabric.dev/go-fabric/wifi/wpasupplicant` as the
driver ([Operations](operations.md#wi-fi-provisioning)).

## Removed in v0.23.0: `SetAttestationChallenge`

AttestationRequest, CSRRequest and SignVIDVerificationRequest sign over
the attestation challenge of the session the invoke arrived on and no
other. The server no longer holds a challenge of its own: the one a PASE
establishment installed was the latest session's, whichever session the
request came from.

| Symbol | Route |
| --- | --- |
| `(*core.OperationalCredentials).SetAttestationChallenge(challenge)` | nothing to call: the bridge stamps the invoking session's challenge on every invoke (`core.WithInvokeAttestationChallenge`), read from a session table that has `AttestationChallengeFor(sessionID uint16) ([]byte, bool)`, as `operational.Manager` does ([ports](ports.md)) |
| a direct `MatterInvoke` of one of the three commands (a host's own test) | `core.WithInvokeAttestationChallenge(ctx, challenge)` on the context; without it the command answers FAILURE |

## Removed in v0.18.0: the controller's own node

The release (issue 410) serves the OTA provider, the group sender and the
camera controller's requestor from the controller's one operational
identity. What a host changes:

| Symbol | Route |
| --- | --- |
| `node/controllernode` (`Config`, `Start`, `Observe`, `Wrap`, `Node`) | gone: the controller composes the provider itself (`controller/ota_provider.go`) |
| `controller.OTAConfig.StartNode`, `.Listen`, `.Advertiser`, `.ProductID` | drop them; `controller.Config.Advertiser` publishes the controller's records |
| `controller.OwnNodeSpec`, `controller.OwnNode`, `Controller.OwnNode()` | `Controller.Fabric().RootNodeID` is the provider's node id, `controller.OTAProviderEndpoint` its endpoint, `Controller.BDX()` its transfers |
| a `node.Node` reached through `controllernode.Node(own)` for group sending | `Controller.Groups()`: `Set` with key set and address policy, `Invoke`, `Write` |

The database migrates itself at the first start (CHANGELOG "Changed"); a
start whose erase of the former own node fails in the database logs
`controller.ota.own_node.forget`, keeps the record and migrates at the
next start.

## Removed or changed in v0.16.0: the facade review

The review of 2026-11 made the facade one shape. Each row names what
a host writes now.

| Symbol | Route |
| --- | --- |
| `subscription.EventFiring.Timestamp`, `subscription.EventFiring.Data` | drop them: the report reads the timestamp and payload from the `EventSource` by `Number` |
| `Node.CommissioningWindow()`, `node.CommissioningWindow` | `Node.OpenOwnWindow(ctx, timeout)`, `Node.CloseWindow(ctx)`, `Node.Window()`; the bridge type stays behind `Node.Bridge().CommissioningWindow()` |
| `device.Options.Reachable`, `device.HostStatement.Reachable`, `device.AvailabilityProbe` | `Device.SetReachable(ctx, reachable)` on every change of the source's availability |
| `node.New(cfg)` | `node.New(ctx, cfg)`: ctx bounds the store work; nothing runs before `Start` |
| `node.Health.OnSample`, `node.OTAProviderConfig.OnStatusChange`, the `error` result of every `node.Observers` hook | `Node.OnHealthSample` / `OnHealthSampleAsync`, `Node.OnOTAProviderStatus` / `OnOTAProviderStatusAsync`; hooks return nothing; `Node.ObserveAsync` for the queued form |
| `device.Logger` | `device.Options.Logger` per device (nil is `slog.Default()`) |
| `device.WithServer`, `device.Option`, `device.TypeByID` | `device.HostServer(srv)`; `device.Declaration`; `device.Lookup(p, id)` |
| `Node.PairingCodes`, `Aggregator.IncreaseConfigurationVersion`, `WindowCredentials.Iterations`, `Commissioning.PBKDFIterations int` | `Node.SetupPayload()` (`.QR`, `.Manual`); `Aggregator.IncreaseConfigurationVersions(ctx, keys...)` (`node.ErrNotStarted` before `Start`); `WindowCredentials.PBKDFIterations`; `Commissioning.PBKDFIterations uint32` |
| `node.Client` (`Enabled`), `Config.DisableTimeSynchronization`, `Config.TimeSynchronization *TimeSynchronizationConfig`, `Network.ReannounceInterval`, `Network.DisableReannounce`, `MDNS.Disabled`, `Config.Health Health`, `Network.WiFi WiFi` | `Config.Client *ClientConfig` (nil off); `Config.TimeSynchronization{Off, Config}`; drop the re-announce settings (`Network.Reannounce` is gone too, [the mDNS responder](#removed-or-changed-in-v0170-the-mdns-responder)); `MDNS.Off`; `Config.Health *Health` (nil off); `Network.WiFi *WiFi` (nil off) |
| `node.OTAConfig.Harness`, `node.Network.WiFiCommissioning`, `node.WiFiCommissioning`, `node.Config.BootID`, `node.BootID` | `node.OTAConfig.CanConsent` and `node.OTAConfig.AnnouncedUpdateQueryDelay` (the harness mode is gone since v0.36.0); `node.Network.WiFi.Driver` ([above](#removed-in-v0220-fabrictestusewificommissioning)); `bootid.EnableRotation()` before `node.New` |
| `contract.InitialDataVersion`, `contract.SetMeasurementMaterializer` | none: unexported; a host kind is `contract.RegisterMeasurementKind` |
| `device.AheadRows` | `node.AheadRows()` (the root's and the devices' rows) |
| `contract.DeviceTypeName` | `schema.VersionProfile.DeviceTypeName(datatype.DeviceTypeID(id))`; operator labels are the host's |
| `node.Config.Topology`, `node.OtaConfig`, `surface.Origin` (`OriginClusterMandatory`, `OriginDeviceType`, `OriginHostDeclared`, `OriginKitDefault`, `Element.Origin`) | `node.Config.Snapshotter`, `node.OTAConfig`, `surface.Provenance` (`Provenance…`, `Element.Provenance`) |
| `device.<Name>Type` (the 91 generated variables) | `device.<Name>Type()`, a `*device.Type`; copy with `*` before modifying |
| `device.Options.Surface *surface.Policies` | `device.Options.Surface surface.Policies` (the zero value is no policy) |
| `fabrictest.Device.Bridge`, `.Store`, `.Peers`, `.Advertiser`, `.Endpoints`; `fabrictest.Controller.Exchanges`, `.Names`, `.Peers`, `.Resumption`, `.Subscriptions`; the fields `fabrictest.Pair.Peer`, `.Interaction`, `.PASESession`; `fabrictest.Connect`, `fabrictest.Exchange`; the aliases `fabrictest.Peer`, `Interaction`, `Session`, `Message` | a host's test drives the facade: `pair.Device.Node()` (its `Bridge()`, `Store()` and `Peers()` are the node's own seams), the wire helpers (`fabrictest.Read`, `Write`, `Invoke`, `Subscribe`, `Send`) and the pair's client node `pair.Node()`; the client machinery below `controller/client` and a pair's transport have no public route — they are the module's own test seam (`internal/fabrictestseam`) |
| `otbr.Probe(ctx, host, port, timeout, httpClient)`, `esphome.Discover(ctx, browser, keys, timeout)` | `otbr.Probe(ctx, otbr.Config{Host, Port, Timeout, HTTPClient, Clock})`; `esphome.Discover(ctx, esphome.Options{Logger, Clock, Discover: &esphome.DiscoverOptions{Browser, Keys, Timeout}})` |

## Removed or changed in v0.17.0: the mDNS responder

The module answers DNS-SD with its own responder, modelled on matter.js's
`MdnsServer`, in place of `github.com/grandcat/zeroconf` (issue #362). Every
record carries 120 s; the records are announced on matter.js's broadcast
schedule instead of a periodic re-announce loop.

| Symbol | Route |
| --- | --- |
| `mdns.NewZeroconf()`, `mdns.Zeroconf` (`HostName`, `InterfaceFilter`, `SetLogger`, `SetClock`) | `mdns.NewResponder()`, `mdns.Responder` with the same fields and setters |
| `mdns.NewSubtypeResponder`, `mdns.SubtypeResponder`, `Zeroconf.AttachSubtypeResponder` | drop them: the responder publishes and answers the subtype records itself |
| `node.Network.Reannounce` (`Interval`, `Off`), `node.Reannounce`, `node.DefaultReannounceInterval` | drop them: the responder announces on matter.js's broadcast schedule (1 s doubling to 90 s, until a CASE connection or two days) |
| `mdns.Reannouncer`, `Zeroconf.StartReannounceLoop` | drop them; `Node.TriggerReannounce(ctx)` and `Responder.TriggerReannounce(ctx)` stay, one announcement of every service now |
| `bridge.Bridge.AnnounceFabric(ctx, compressedFabricID, nodeID)`, `bridge.Bridge.WithdrawFabric(ctx, compressedFabricID, nodeID)` | `AnnounceFabric(ctx, fabricIndex, compressedFabricID, nodeID)`, `WithdrawFabric(ctx, fabricIndex, compressedFabricID, nodeID)`: the fabric the identity belongs to, so the broadcast events reach its service only |
| `operational.Manager.SetReannounceTrigger(func())` | `Reannounce func(fabricIndex datatype.FabricIndex)` of the `operational.Owner` given to `Manager.Own`: fired once per (fabric, peer) pair a sweep leaves without a session, 0 for a PASE session |
| `subscription.Manager.SetOnSubscriptionTerminated(func(subID uint32))` | `SetOnSubscriptionTerminated(func(subID uint32, fabricIndex datatype.FabricIndex))`: the subscription's fabric |

## Changed in v0.13.12: `CommissionerReach` takes the peer

Every method of `jfadef.CommissionerReach` (`jointfabric.CommissionerReach`)
takes the commissioner as its second argument, a `jfadef.Peer{FabricIndex,
NodeID}` (`jointfabric.CommissionerPeer`): the invoking session's fabric
index and node id, which an implementation read from the context before
(the subject's fabric and node id). Add the argument:

```go
func (r myReach) ReadFabrics(ctx context.Context, peer jfadef.Peer) ([]opcreds.FabricDescriptorStruct, error)
```

A node with `Config.Client` on needs no reach of its own: it mounts one
over its client stack where the declaration names none.

## Changed in v0.24.0: the resumption record's role (schema v12)

The per-fabric cap of 16 resumption records counts only the CASE
responder's records; the records the CASE client writes have a per-fabric
bound of their own, 1024, and each role evicts only its own.

| Before | Now |
| --- | --- |
| a host that carries the schema in its own migrations | applies `store/migrations/v12.up.sql` (`matter_resumption.initiator`); `store.Migrations()` has 12 steps |
| a host's own `store.Port` implementation | stores `store.ResumptionRecord.Initiator` and reads it back; the cap of 16 per fabric counts and evicts only the records with `Initiator` false, the cap of 1024 only those with it true, a write evicting only its own role's (storetest `resumption/cap-counts-responders-only`, `resumption/cap-per-role`) |
| a host's own `handshake.ResumptionStore` | keeps `handshake.ResumptionRecord.Initiator` as saved; `handshake.CASE` saves with it true, `handshake.CASEServer` with it false |

## Added after v0.13.6: `<cluster>def.Server.Host()`

A host that type-asserts a typed server's `Underlying()` to reach the
kit server's own methods calls `Host()` instead. `Underlying()` stays, so
nothing breaks.

| Before | After |
| --- | --- |
| `d.WiFiNetworkManagement().Underlying().(*netinfra.WiFiManagementServer).SetNetworkCredentials(…)` | `d.WiFiNetworkManagement().Host().SetNetworkCredentials(…)` |
| `d.ThreadNetworkDirectory().Underlying().(*netinfra.ThreadDirectoryServer).ReloadNetworks(ctx)` | `d.ThreadNetworkDirectory().Host().ReloadNetworks(ctx)` |
| `….Underlying().(*energy.EvseServer).SetHardwareState(…)`, `.Close()` | `d.EnergyEvse().Host().SetHardwareState(…)`, `.Close()` |
| `….Underlying().(*energy.DeviceEnergyManagementServer).Close()` | `d.DeviceEnergyManagement().Host().Close()` |
| a kit server's setter the typed `Set` reaches (`thermo.ThermostatServer.SetPresets`, `appliance.MicrowaveServer.SetCookTime`, …) | `Set(Patch{…})` |
| `….Underlying().(*core.Binding).Entries()` | `d.Binding().Host().Entries()` |
| `….Underlying().(*camera.Provider).Sessions()`, `.Answer(…)`, `.End(…)` | `d.WebRtcTransportProvider().Host().Sessions()`, `.Answer(…)`, `.End(…)` |
| `….Underlying().(*camera.AvStream).PrivacyModes()` | `d.CameraAvStreamManagement().Host().PrivacyModes()` |
| `….Underlying().(contract.SwitchPositionSink).SetRawPosition(p)` | `d.Switch().Host().SetRawPosition(p)` |

Two signatures change with it (breaks):

| Symbol | Route |
| --- | --- |
| `core.Binding.Entries() []core.TargetStruct` | returns `[]bindingdef.TargetStruct` (pointer fields: nil is absent); `core.TargetFromDef(t)` gives the presence-flag form with `Key`, `HasNode`, … |
| `core.Binding.OnChange(func(uint8, added, removed []core.TargetStruct))` | `OnChange(func(uint8, added, removed []bindingdef.TargetStruct))` |
| `camera.SessionKey`, `camera.KeyOf` | `webrtctransportrequestordef.SessionKey`, `webrtctransportrequestordef.KeyOf`; `Requestor.RemoveSession` takes the def type |

The [Host ports](ports.md#clusterdefhost-the-kit-servers-host-methods)
guide lists every `Host`.

## Removed in v0.13.7: `controller/thread`

| Symbol | Route |
| --- | --- |
| `controller/thread` (every identifier: `DecodeDataset`, `DecodeDatasetHex`, `OperationalDataset`, `WalkTLVs`, `EncodeTLVs`, `TLV`, `TLVType` and its constants, `SecurityPolicy`, `DecodeSecurityPolicy`, `ErrThreadTLV`, `ErrThreadDataset`, `ErrInvalidTLV`) | the same identifiers in `thingfabric.dev/go-fabric/thread`: change the import path, nothing else (ADR 0027 decision 2; removed at once) |

## Changed in v0.13.4: the WebRTC transport structs

| Symbol | Route |
| --- | --- |
| `webrtctransportrequestordef.CurrentSessionsEntry`, `webrtctransportproviderdef.CurrentSessionsEntry` (empty structs) | `WebRTCSessionStruct` of the same package, with the session's fields |
| `webrtctransportrequestordef.IceCandidatesRequestIceCandidatesEntry`, `webrtctransportproviderdef.ProvideIceCandidatesRequestIceCandidatesEntry` | `ICECandidateStruct` |
| `webrtctransportrequestordef.OfferRequestIceServersEntry`, `webrtctransportproviderdef.SolicitOfferRequestIceServersEntry`, `webrtctransportproviderdef.ProvideOfferRequestIceServersEntry` | `ICEServerStruct` |
| a host's own handlers of the requestor's four commands (`Declare.HandleOffer` …) | still run in place of the kit's server; or drop them and implement `RequestorPort` ([Camera](camera.md)) |

## Changed in v0.13.3: the Thermostat `Sink`

| Symbol | Route |
| --- | --- |
| `thermo.Sink`, `thermostatdef.Sink` (a host's own implementation) | add `SetTemperatureSetpointHold(ctx context.Context, hold uint8) error`; the server calls it only when it serves TemperatureSetpointHold (`thermo.ThermostatConfig.TemperatureSetpointHold`, or the declaration's `Initial` setting it), so a host that serves no hold returns `nil` |

## Removed or changed in v0.13.0: `MarkComplete`, `Priority`, `SubscribeRequest`

| Symbol | Route |
| --- | --- |
| `node.Aggregator.MarkComplete`, `node.Partition.MarkComplete`, `node.Batch.MarkComplete` | drop the call: a stored endpoint number is kept until `Forget` (or `RetirePartition` for a whole source) erases it, whether or not the device is in the set; `Forget` a device that is gone for good |
| `endpoint.Snapshot.ModelComplete`, `endpoint.Snapshot.Retain` (a host with its own assembler) | drop the fields: the assembler collects no stored identity absent from its snapshots; erase one with `endpoint.Store.RemoveEndpoint` |
| `client/peer.ConnectOptions.Priority`, `client/interaction.ExchangeOptions.Priority` | `Network: peer.NetworkICDLit`, the unthrottled profile matter.js routes an await-mode LIT ICD through |
| `controller/client.SubscribeRequest` as an alias of `interaction.SubscribeRequest` | a struct now, as `client.ReadRequest` is: `client.SubscribeRequest{SubscribeRequest: client.SubscribePaths{…}, IncludeKnownVersions: …}`, or set the promoted fields on a `var req client.SubscribeRequest`; `client.SubscribePaths` is the old alias; `fabrictest.SubscribeRequest` is `client.SubscribePaths`. Since the release after v0.37.0 it is one type again: `client.SubscribeRequest` is `interaction.SubscribeRequest`, which carries `IncludeKnownVersions`, and `client.SubscribePaths` is removed — write `client.SubscribeRequest{…, IncludeKnownVersions: …}` (the `[Unreleased]` section of the [CHANGELOG](../../CHANGELOG.md) has the migration) |

## The node features in v0.10.4

Nothing was removed; each route is an alias of the type it replaces or a
one-line function over it.

| Before | Route |
| --- | --- |
| `mattercore.OTAImage`, `OTAConsentGranted`, `OTAConsentDenied`, `bdx.FileDesignator`, `bdx.Blob` | `node.OTAImage`, `node.OTAConsentGranted`, `node.OTAConsentDenied`, `node.OTAFileDesignator`, `node.OTABlob` |
| `otaimage.Create`, `otaimage.CreateOptions`, `otaimage.ExtractPayload`, `otaimage.Header` | `node.CreateOTAImage`, `node.OTAImageOptions`, `node.ReadOTAImage`, `node.OTAImageHeader` |
| `dcl.NewClient`, `dcl.ProductionURL`, `dcl.TestNetURL`, `dcl.OTAVersions`, `dcl.VerifyImage` | `node.NewDCLClient`, `node.DCLProductionURL`, `node.DCLTestNetURL`, `node.DCLOTAVersions`, `node.VerifyOTAImage` |
| `mattercore.NewActions`, `ActionsConfig`, `ActionsHost`, `ActionRequest` | `node.NewActions`, `node.ActionsConfig`, `node.ActionsHost`, `node.ActionRequest` |
| `mattercore.EcosystemDirectory`, `NewEcosystemInformation` | `node.EcosystemDirectory`, `node.NewEcosystemInformation` |
| `*mattercore.BasicInformation`, `*mattercore.OTASoftwareUpdateRequestor`, `*mattercore.WiFiNetworkDiagnostics`, `*mattercore.PowerSourceConfiguration` (`Node.Root()`'s fields) | `node.BasicInformationServer`, `node.OTARequestorServer`, `node.WiFiNetworkDiagnosticsServer`, `node.PowerSourceConfigurationServer` |
| `mattercore.NewFixedLabel(labels)` with `fixedlabeldef.Declare{HostServer: …}` | `device.FixedLabel(labels...)` (removed in v0.10.6: the declaration below) |
| `media.NewContentControl` with `device.HostServer` | `contentcontroldef.Declare{ContentControl: port}` |
| a PowerSource's EndpointList filled by the host | a declared PowerSource names its own endpoint; `Initial.EndpointList` names others |

## The persistence port in v0.10.5

The node takes a port instead of SQLite's type (`docs/guides/persistence.md`,
the persistence port). A host that sets `Store.Path` or `Store.DB` changes
nothing.

| Before | Now |
| --- | --- |
| `node.Config.Store.Credentials` of type `*store.Store` | `store.Port`; `store.New(db)` still is one, `memstore.New()` (`store/memstore`) another |
| `Node.Store()` returning `*store.Store` | `store.Port`: the same methods, no `*sql.DB` behind it guaranteed |
| `fabrictest.Device.Store()` returning `*store.Store` | `store.Port` |
| `(*store.Store).ThermostatPresets(key)` | `store.NewThermostatPresetStore(st, key)` over any `store.ThermostatPresets` (removed) |
| a fabrictest device on a SQLite file | in memory by default; `fabrictest.Options{StoreOnDisk: true}` keeps the file |

## The ICD store area in v0.12.0

ICD Management is a real server now ([ICD guide](icd.md)). A host that
uses `store.Store`, `store/memstore` or `Store.Path` changes nothing.

| Before | Now |
| --- | --- |
| a host's own `store.Port` implementation | adds `store.ICD`: `ListICDRegistrations`, `ReplaceICDRegistrations` (a removed fabric takes its registrations along), `LoadICDCounter`, `SaveICDCounter`; `store/storetest` checks them |
| a host that carries the schema in its own migrations | applies `store/migrations/v7.up.sql` (`matter_icd_registrations`) |
| `core.NewICDManagement()` | `node.Config.ICD` mounts the server; by hand, `core.NewICDManagement(cfg)` returns the server and the configuration's error |

## Observability and the Base device type's clusters in v0.10.6

The keys, the metrics port and the trace are in the
[Observability](observability.md) guide:

| Before | Now |
| --- | --- |
| `device.FixedLabel(labels...)` | `fixedlabeldef.Declare{Initial: fixedlabeldef.Patch{LabelList: &labels}}` on any device type (removed); `userlabeldef.Declare{}` mounts UserLabel the same way |
| `diagevent.Event` imported for the node's trace, read through `Node.Bridge().DiagnosticEvents()` | `node.DiagnosticEvent` and `Node.DiagnosticEvents()`; `Node.OnDiagnosticEvent` and `OnDiagnosticEventAsync` observe it |
| a log query on `session`, `exchange`, `fabric`, `subscription`, `group`, `peer_node`, `endpoint_id`, or an `err` holding the error's text | the keys of the observability guide's table: `session_id`, `exchange_id`, `fabric_index`, `subscription_id`, `group_id`, `node_id`, `endpoint`; `err` holds the error value |
| a nil logger on a `client/*` component (handshake, exchange, interaction, peer) discarded its lines | it is `slog.Default()`, as everywhere else in the module; pass `slog.New(slog.DiscardHandler)` to keep it quiet |

## The controller side in v0.10.3

Nothing was removed: the old spellings compile, since the new names are
aliases of the same types. A controller program or a `fabrictest` test
stops importing `client/interaction`, `im` and `tlv` this way:

| Before | Route |
| --- | --- |
| `interaction.ReadRequest`, `SubscribeRequest`, `WriteRequest`, `WriteOptions`, `InvokeOptions`, `Report`, `AttributeData`, `EventData`, `Subscription`, `Result`, `StatusError` | `client.ReadRequest` and `client.SubscribeRequest` (each one type with `IncludeKnownVersions`), … — the same names in `controller/client`; in a test the same names in `fabrictest` (`fabrictest.ReadWith` takes a `client.ReadRequest`) |
| `im.ConcreteAttributePath{…, HasEndpoint: true, HasCluster: true, HasAttribute: true}`, `im.ConcreteCommandPath`, `im.ConcreteEventPath` | `client.AttributeAt(ep, cluster, attr)`, `client.ClusterAt(ep, cluster)`, `client.EventAt`; the types are `client.AttributePath`, `EventPath`; a command is the endpoint and its generated request (`n.Invoke(ctx, ep, onoffdef.ToggleRequest{}, opts)`) |
| `handshake.PeerAddress`, `discovery.Device`, `discovery.SupportedTransports`, `peer.Timing`, `sessionparams.Parameters` | `client.PeerAddress`, `client.Device`, `client.SupportedTransports`, `client.Timing`, `client.SessionParameters` |
| a hand-written `spec.Encodable` over `tlv.Encoder` for a scalar write | `spec.Uint8(20)`, `spec.Int16(2250)`, `spec.Uint(onoffdef.StartUpOnOffToggle)`, `spec.String("x")`, `spec.NullOf[uint16]()` |
| `Cluster.Decoded(attr)` compared with a widened integer (`== uint64(20)`) | `<cluster>def.StateFrom(ep.Cluster(<cluster>def.ClusterID))`: the generated `State`, every field in its own type, and the attributes the image lacks; `StateFrom(report.Values(ep, cluster))` for one report |
| `got.Value.El.Bool` on `fabrictest.Read` | `fabrictest.ReadCluster(ctx, pair, ep, cluster)` and the generated `StateFrom` |
| the nine-package controller stack (`store`, `ca`, `commissioner`, `transport/udp`, `client/exchange`, `client/discovery`, `client/peer`, `client/interaction`, `controller/client`) | `controller.New(ctx, controller.Config{DB, Attestation, …})`, `Controller.Pair(ctx, controller.ByCode(code), …)`, `Controller.Nodes`, `Controller.Close` |
| `store.Privilege` for `Pair.Grant` | `datatype.Privilege` and `datatype.PrivilegeView` … `PrivilegeAdminister` |

One value changed: `Cluster.Decoded` of a nullable struct attribute
returns the generated struct now, as it does for a non-nullable one,
where it returned a `map[uint32]any` by field id.

## Changed in v0.23.0: the facade review

New fields and ports replace older ones; every older one keeps its
behaviour until its removal, permissible in `v0.25.0`. The behaviour
changes are the rows marked *changed*.

| Before | Now |
| --- | --- |
| an uncommissioned node always opens its own window | `Commissioning.WindowOnDemand`: the node opens none by itself; the host calls `Node.OpenOwnWindow` (a User-Intent product). `Commissioning.Flow` (`node.FlowStandard`, `FlowUserIntent`, `FlowCustom`) states the flow in the QR code and selects the long manual code |
| `mdns.CommissionableServiceConfig.PairingHint`, `bridge.CommissioningAdvertisement.PairingHint` (16 bits) | `Hints` (`mdns.PairingHints`, every bit of the bitmap); both set is `mdns.ErrInvalidService`, and so is a bit above 22. A commissioner built on connectedhomeip reads a hint with any of bits 16 to 22 set as no hint at all. On the facade: `Commissioning.PairingHints`, `Commissioning.PairingInstruction` |
| *changed:* `Node.OpenOwnWindow`, `OpenBasicWindow`, `CloseWindow` before `Start` | return `node.ErrNotStarted` and open nothing; call them after `Start` |
| *changed:* `Config.Advertiser` beside a `Network.MDNS` with `Off`, `HostName` or `Interfaces` | `Config.Validate` refuses the pair: `Network.MDNS` configures the node's own advertiser only — leave it zero beside a host advertiser |
| *changed:* an advertised device name (`ProductDescription.Name`, else `BasicInformation.NodeLabel`) over 32 bytes | `Config.Validate` refuses it; shorten it |
| `Config.SupportedFabrics`, `Config.MaxPathsPerInvoke` | `Config.Limits.SupportedFabrics`, `Config.Limits.MaxPathsPerInvoke`; both set and different is `ErrInvalidConfig` |
| `node.ErrCommissioningWindowAlreadyOpen`, `node.ErrCommissioningWindowNotConfigured` | none: no method returns them, and `bridge.CommissioningWindowOpener`, which did, is removed (`Node.OpenBasicWindow`) |
| `store.ErrScrubIncomplete`, `store.ErrFabricNotFound`, `dcl.ErrOTAImageTooLarge`, `dcl.DefaultMaxImageSize` compared from a node host | `node.ErrScrubIncomplete`, `node.ErrFabricNotFound`, `node.ErrOTAImageTooLarge`, `node.DCLDefaultMaxImageSize` (the same values) |
| a host's `SetOnFabricRemoved`, `SetOnFabricUpdated`, `SetOnCommissioningComplete` or the window's `SetTransitionHook` replaced the facade's handler | *changed:* it adds a handler that runs after the facade's |
| a host's `GeneralCommissioning.SetOnFailSafeArmed`, `SetOnFailSafeStarting`, `SetOnFailSafeExpiry`, `SetFailSafeCommit` or `OperationalCredentials.SetFailSafe` replaced the facade's fail-safe | none: the rollback is the node's `core.FailSafeContext`, given at construction, and its `core.FailSafeControl` is the node's; a host reads `FailSafeArmed`/`FailSafeFabric` |
| a host called `OperationalCredentials.PrepareFreshFailSafe`, `CommitFailSafe`, `OnFailSafeExpiry` or `ClearPendingState`, `GeneralCommissioning.Close`, `AdministratorCommissioning.SetController`/`SetIsFailSafeArmed`/`SetFabricCounter`/`SetVendorIDResolver`, or `CommissioningWindow.SetFailSafeChecker`/`SetFailSafeExpirer` | none: these are the control's (`FailSafeControl.PrepareCredentials`, `CommitCredentials`, `RollBackCredentials`, `Close`), AdministratorCommissioning's configuration and its once-attached window controller, and the window's construction (`bridge.CommissioningWindowConfig`); `Bridge.AttachCommissioningWindow` is fixed from `Start` |
| `OperationalCredentials.SetOnFabricLeaving`, `SetOnFabricChanged`, `SetOnAdminEntryInstalled` | `OnFabricLeaving`, `OnFabricChanged`, `OnAdminEntryInstalled`: each adds a callback after the facade's and returns its stop |
| *changed:* a server built with `spec.NewServer` and an optional command in `Options.Commands` without a handler | `NewServer` refuses it (`spec.ErrMissingHandler`): pass the handler in `ServerConfig.Handlers`, or set `Unimplemented` to register it later with `Handle` |
| *changed:* a `Declare{Commands: Commands{…}}` on a cluster the device serves with its generated default server, without the command's `Handle<Command>` field | `device.New` refuses it (`ErrConfiguration`); set the handler — on a kit server, the declared port carries it |
| `bridge.Bridge.AttachRootPartsListProvider`, `AttachAggregatorPartsListProvider` | removed: `Bridge.Start` and every cluster attach install the live PartsList of both itself |
| a host attached and detached its PASE acceptor with `bridge.Bridge.AttachPaseHandlerProvider` as the window opened and closed | none beside the facade: the window attaches its acceptor itself, and the call is refused (`bridge.ErrWindowPaseAcceptor`). `Node.OpenBasicWindow` opens a window with credentials of its own |
| `bridge.Bridge.AttachPaseHandler`, `AttachCaseHandler` | `AttachPaseHandlerProvider`, `AttachCaseHandlerProvider` with a provider that returns the one handler for every handshake |
| `bridge.Bridge.SubscriptionPersistenceEnabled`, `FormerSubscriptionCount` | `bridgetest.SubscriptionPersistence(b)` in a test |
| `contract.BLEPeripheral`, `node.Network.BLE`, `bridge.Config.BLE` | `contract.GATTPeripheral` (`RegisterService` returns a `contract.GATTService`, whose `Serve` takes the centrals), `node.Network.GATT`, `bridge.Config.GATT`: a refused registration is `StartBLE`'s error and nothing is advertised; both set is refused |
| `cluster/core.GeneralCommissioning.SetOnFailSafeExpired(func(ctx, fabricIndex))` | the role's `FailSafeExpired(ctx, core.FailSafeExpiry)` (`core.FailSafeContext`, given in `GeneralCommissioningConfig.FailSafeContext`): `ArmedFabric`, `AddedFabric`, `OverPASE` |
| `GeneralCommissioning.SetOnFailSafeRolledBack(func(ctx))` | `contract.CommissioningSessions.CloseFailSafeSessions(ctx) []datatype.SessionID` on the port the bridge attaches, which names the PASE sessions it closed |
| `GeneralCommissioning.ArmOnPaseEstablished(ctx)` | `core.FailSafeControl.ArmOnPaseSession(ctx, sessionID)` on the control the role receives: refused only when a rollback closed that session |
| `device.NewRootNode` | none: the root endpoint is the node's (`Node.Root`); `device.RootNodeType` stays for `device.Lookup` |
| *changed:* the `*device.Type` of `<Name>Type()`, `device.Lookup`, `device.Types`, `Device.Type` was the registry's own value | each is a copy, and `device.New` copies the `Type` it is given: compare types by `ID`, not by pointer |
| a composite (FloodlightCamera, VideoDoorbell) or a composed device only in code | `device.Spec.Parts`: `FromSpec` builds the parts; a composite missing a mandatory component is refused with the constructor's `ErrComposition` |
| *breaking:* a device whose kit server lists an attribute without a value — 21 types built bare: AirPurifier, AirQualitySensor, BasicVideoPlayer, Camera, CastingVideoPlayer, Chime, ContentApp, Dishwasher, EnergyEvse, ExtractorHood, Fan, Intercom, JointFabricAdministrator, LaundryDryer, LaundryWasher, ModeSelect, NetworkInfrastructureManager, RoboticVacuumCleaner, SoilSensor, ThreadBorderRouter, WaterHeater; the composites FloodlightCamera and VideoDoorbell through their Camera; and with a feature selection AudioDoorbell, Closure, ClosurePanel, DeviceEnergyManagement, ElectricalMeter, ElectricalSensor, MicrowaveOven, Pump, SecondaryNetworkInterface, PowerSource (Rechargeable, Replaceable) | `device.New` refuses it with `ErrConfiguration` naming the cluster, the attribute and the `<cluster>def.Declare{Initial: <cluster>def.Patch{<Field>: …}}` that states it, as matter.js refuses the server at initialisation (confirmed as built: 21 types built bare, 36 attributes; `TestRequiredInitialSetIsPinned` holds the count). `(*device.Type).RequiredInitial()` lists them before a build |
| `ThermostatServer.SetLocalTemperature` for a sensor's reading | `SetMeasuredTemperature`, which applies `LocalTemperatureCalibration`; `SetLocalTemperature` stays the uncalibrated setter |
| `im.FabricFilterFromContext` / `im.LookupFabricFilter` in a host's server | `contract.SubjectOf(ctx)` (`.Fabric`, `.FabricFiltered`, `.IsInternal()`) |
| a host switch source's `WireMatterSwitchHandler` / `WireMatterSwitchPositions` matched by name | `contract.SwitchGestureSource`, `contract.SwitchPositionSource` |
| a host Wi-Fi driver | may implement `contract.WiFiLinkWatcher` (link changes) and `contract.WiFiDisconnector` (leave the network at the fail-safe's expiry) |

## Changed in v0.23.0: the store port and the endpoint state

The persistence port grows by six methods, which a host's own backend
adds; `store.Store` and `store/memstore` implement them and
`store/storetest` holds each. A host that only uses those two changes
nothing in its code; one that carries the schema in its own migrations
applies step `v9`.

| Before | Now |
| --- | --- |
| a host's own `store.Port` implementation | adds `Settings.DeleteSettings(ctx, keys...)` and `Settings.DeleteSettingsWithPrefix(ctx, prefix)` (atomic; a prefix ends in `.`), `GroupKeys.ReplaceGroupKeyMappings(ctx, fabricIndex, mappings)` (atomic, as `ReplaceACL`), `Fabrics.UpdateFabricVendorVerification(ctx, fabricIndex, store.FabricVendorUpdate)` (the vendor id and the VID data in one write), `Fabrics.OwedFabricEvents(ctx)` and `Fabrics.AckOwedFabricEvent(ctx, id)`; its `RollbackFabric` records the owed event (`store.OwedFabricEvent`) and, for a pending update, deletes the fabric's resumption records in the same write; its `RemoveFabric` keeps the owed events (they are not the fabric's rows: do not cascade them); `ResumptionRecord.SessionParameters` round-trips |
| a host's own `cluster/core.StoreFacade` / `GroupStoreFacade` | adds `UpdateFabricVendorVerification`, `OwedFabricEvents`, `AckOwedFabricEvent` / `ReplaceGroupKeyMappings` |
| a host that carries the schema in its own migrations | applies `store/migrations/v9.up.sql` (`matter_owed_fabric_events`, the resumption record's session-parameter columns) |
| `(*store.Store).DeleteSetting(ctx, key)` | `DeleteSettings(ctx, key)` |
| `OnFabricRemoved` / `OnFabricUpdated` heard once per rollback | heard at least once: a rollback's hook a crash interrupted runs again at the next `Start`, so a host may hear it twice |
| `endpoint.Config{OnNodeLabelWritten: f, Scenes: s}` | `endpoint.Config{Persistence: p}` with an `endpoint.Persistence` (`SaveNodeLabel`, `LoadScenes`, `SaveScenes`, each with ctx and error): a refused save answers the controller FAILURE |
| `node.Config.EndpointPersistence`, `node.NewEndpointPersistence(st, logger)` | `node.Config.EndpointState`, `node.NewEndpointState(st, logger)`; a host's own state implements `node.EndpointState` (`endpoint.Persistence` and `LoadNodeLabel`) |
| `Node.Persistence()` | `Node.EndpointState()`: the host's `EndpointState` or the facade's own, as `endpoint.Config.Persistence` for a host's own assembler |
| a store upgraded from a release before schema v8 that went down inside a fail-safe window | the removal of that window's AddNOC is owed in memory only: `OnFabricRemoved` reaches the host only if the first process on the upgraded store starts |
| a host that carries the schema in its own migrations | applies `store/migrations/v10.up.sql` (the seal marks, the DoorLock records' source); a DoorLock record stored before v10 counts as made through Matter |
| a host's own `store.Port` implementation | round-trips `DoorLockUser` / `DoorLockCredential` `CreatedThroughMatter` and `ModifiedThroughMatter` (storetest door-locks) and refuses the key lengths storetest `key-lengths` names |
| `store.New(db)` with the keys in clear | optionally `store.Apply`, then `store.NewSealed(ctx, db, sealer)` and `node.Store{DB: db, Credentials: sealed}`; every store of the database then needs the sealer |
| a host or test that stores an IPK or epoch key of another length | stores 16-byte keys: the store refuses another length on write and on read. An empty private key, refused from v0.23.0, is accepted again since the operational keystore port of the release after v0.36.1 (a host's `contract.OperationalKeystore` keeps the key); the default keystore fails closed on a row without one — it loads no key and signs nothing for that fabric |
| `dcl.OTAVersions.Download` with an `http:` URL or a URL of the host's own | `dcl.OTAVersions.DownloadHostURL` |
| a lab whose ledger names hosts on the local network | sets `dcl.Client.AllowPrivateDestinations` on that ledger's client (the TestClient for the test net), or passes its own `HTTPClient` |
| prod and test OTA images stored before the upgrade | not served until a ledger update that carries the checksum re-binds them (no new download), or until `softwareupdate.ImagesConfig.AllowUnverifiedLedgerImages` is set; storing them again with `Images.Store` makes them host-supplied. A test ledger whose records carry no checksum needs the option too |

## Changed in v0.23.0: the generated server's write hooks and events

| Before | Now |
| --- | --- |
| a server's own write rule in `spec.ServerConfig.BeforeWrite` | `ServerConfig.WriteRule`: it runs on every write, before the comparison with the held value, and no `SetBeforeWrite` / `OnWrite` replaces it |
| a host veto in `spec.ServerConfig.BeforeWrite` at construction | `srv.SetBeforeWrite(fn)` (the typed `OnWrite`) after construction |
| a host veto (`OnWrite`, `SetBeforeWrite`) that heard a write of the held value | not called for it: the veto runs behind the comparison, a write of the held value changes nothing |
| `srv.Notify(ids…)`, `NotifyFrom`, `ChangedFrom`, `ReportFrom` on a `*spec.Server` | `srv.Set(id, v)` for a value the server holds; `srv.MarkChanged(ids…)` for one the host's `Source` answers, `srv.MarkQuietChanged(id)` for a quieter one |
| `srv.Emit(endpoint, eventID, data)`, `spec.EmitOn(srv, endpoint, …)` | `srv.EmitEvent(eventID, data)`; the bridge tells the server its endpoint (`contract.EndpointReceiver`), `spec.ErrNotMounted` before it does |
| `<cluster>def.Server.Emit<Event>(endpoint, data)` | `Record<Event>(data)` |
| a host's `endpointOf` lookup before every emit | none: an event of a server that left the topology reaches no event log (the bridge withdraws its emitter) |
| `cluster/wire.ScenesManagement{}` | `core.NewScenesManagement(core.ScenesConfig{…})` |
| `cluster/wire.NewSchedulesServer(src)` and its types | the Thermostat server's schedules ([thermostat](thermostat.md)) |
| `<cluster>def.Declare{Features: 0}` to select no feature (it kept the device type's default) | `Declare{NoFeatures: true}`; beside a non-zero `Features` it is `device.ErrConfiguration` |
| a host handler (`Handle`, typed `Handle<Command>`) on LevelControl after which the server ended the current scene | the handler is the whole command: the server ends no scene for it, runs no gate and no transition; a scene recall reaches the server's logic, never the handler |

## Changed in v0.23.0: the write verdict

A write's verdict — which attributes it changed — travels in its result,
not in the context.

| Before | Now |
| --- | --- |
| `endpoint.WithWriteChanges(ctx, changes)` around `im.HandleWriteRequest` (removed), then `changes.Unchanged(path)`, `Changed`, `ChangedAttributes()` | `out := im.HandleWrite(ctx, d, req)`; `out.Response` is the WriteResponse, each of `out.Results` carries `Commit` (`im.WriteCommit`): the ids of the attributes the write changed, empty for none, nil when the dispatcher gave no verdict |
| a server whose write moves another attribute answering `MatterWriteChanged` true for the cluster (the written attribute is reported too) | name the attributes that changed (`contract.ChangeNamingWriter`'s `MatterWriteCommit` then; `MatterWrite` returns them); only those are reported. `spec.Server` names its own |

## Changed in v0.23.0: fabric-scoped reads

The dispatcher scopes every fabric-scoped attribute of the model on a
request, whatever the server returns ([ports](ports.md)).

| Before | Now |
| --- | --- |
| a server that withheld another fabric's fabric-sensitive fields itself (a `Redacted` entry, a field left nil, an entry reduced to its `FabricIndex`) | returns every fabric's entries whole from `MatterRead` without a request and on an unfiltered one, the reading fabric's alone on a filtered one; the `Redacted` fields of `cluster/core` are deprecated and still honoured by the bridge's writer |
| a list-append write of a fabric-scoped list handed the server's whole list with the new element | handed the writing fabric's entries with the new element: the dispatcher keeps an entry that encodes itself (`EncodeTLV`) by its `FabricIndex`; an entry that does not is taken from the server's filtered `MatterRead` when its description sets `FilteredRead`, and the append answers `FAILURE` otherwise |
| a server of a vendor cluster with a fabric-scoped list | states the scope in its description (`contract.ClusterDescription.FabricScopes`); a server built on a `spec.Instance` states its definition's |
| an entry of a fabric-scoped list without a `FabricIndex`, or with one outside 1 to 254 | the request is answered `FAILURE` for the attribute's path: give every entry its owning fabric |
| fabric-sensitive events gated per cluster | gated per event from the generated table (`schema.VersionProfile.EventReadScope`), with the event's own read privilege |

## Changed in v0.23.0: store sealing, the RI and the core security servers

Every deprecated identifier keeps its behaviour until its removal,
permissible in `v0.25.0`; the behaviour changes are the rows marked
*changed* or *breaking*.

| Before | Now |
| --- | --- |
| *breaking:* a handle given to `store.Apply`, `store.Upgrade` or `node.Store.DB` without `PRAGMA foreign_keys` on | `_pragma=foreign_keys(1)` in its DSN (`store.OpenSQLite` sets it); without it they return `store.ErrForeignKeysOff`. A host that runs `store.Migrations()` with its own tool and then `store.Upgrade` opens that handle with the pragma too |
| a host that carries the schema in its own migrations | applies `store/migrations/v11.up.sql` (`matter_group_key_map.position`, `matter_resumption.write_seq`) |
| a host's own `store.Port` implementation | lists the GroupKeyMap in the order it was written (storetest `group-keys/map-order`) and keeps at most 16 resumption records per fabric, the one written longest ago evicted first (storetest `resumption/cap-per-fabric`) |
| *changed:* `store.New` on a database a `store.NewSealed` has marked | refuses to write a secret (`store.ErrNoSealer`): open it with `NewSealed` and its sealer; `store.Reseal` rotates the key |
| `mdns.DeriveUniqueIDFromIdentity` | `node.Commissioning.RotatingDeviceID`; a host that builds the record itself draws 16 random bytes once, persists them and passes them to `mdns.GenerateRotatingID` with a persisted lifetime counter |
| *changed:* the commissionable record's RI, carried by default | carried only with `node.Commissioning.RotatingDeviceID` |
| `commissioning` (the package) | nothing to wire: the node serves PASE through its commissioning window (`node.Node.OpenBasicWindow`, `OpenOwnWindow`) and attestation and CSR through `cluster/core.OperationalCredentials`; a host that needs the pieces uses `secure/spake2`, `secure/mattercert.CreateCSR` and, as a commissioner, `controller/attestation.Validate` |
| `(*core.OperationalCredentials).SetCurrentFabric`, `(*core.GroupKeyManagement).SetCurrentFabric`, `(*core.AccessControl).SetCurrentFabric` | drop the call; pass the fabric in the context with `im.WithFabricFilter` |
| *changed:* a direct `MatterInvoke` of UpdateNOC, UpdateFabricLabel or a GroupKeyManagement command without an accessing fabric | answers UnsupportedAccess: pass the fabric with `im.WithFabricFilter` |
| *changed:* a `jointfabric.Datastore` wired outside the node | calls `Datastore.AttachNode` with the node's fabric table and forwards every fabric removal and install to it (`MatterDropFabric`); without a table every peer is refused. A datastore without a JointFabricAdministrator serves peers after `SetAnchorFabricIndex` |
| *changed:* `spec.Register` of a different definition under a cluster id already registered (it replaced the first) | panics: register a vendor cluster under its own id; registering the held definition again is a no-op |
| *changed:* `cluster.AsUint8`, `cluster.AsInt16` wrapping a value outside their width | refuse it (`false`), and a non-whole float too |

## Changed in v0.23.0: the session stake, self-held servers and the wire ids

Every deprecated identifier keeps its behaviour until its
removal, permissible in `v0.25.0`.

| Before | Now |
| --- | --- |
| `id, _ := m.AllocateID(); m.OpenFromSigmaWithID(id, …)` (and `OpenFromSigmaAsInitiatorWithID`) | `s, _ := m.AllocateStake(); e, _ := m.OpenEstablishing(s, …)`, then `m.CompleteEstablishment(e)` once the handshake completed (`m.OpenFromSigmaAsInitiator(s, …)` for an initiator; the names), `ReleaseStake(s)` on abort; handle `operational.ErrStakeLost` as a failed handshake |
| `id, _ := m.AllocateID(); m.OpenFromPaseWithID(id, …)` | `s, _ := m.AllocateStake(); m.OpenFromPase(s, …)`; `s.ID` where the id is announced |
| a self-held server on `spec.Hooks` | a `spec.Server` over the server's state — `ServerConfig.Source` answering its reads, a handler per request command — with MatterInvoke routed through `spec.InvokeHeld` over `spec.NewSelfHeld`; events through `spec.Events`, the veto through `spec.WriteVeto` |
| `closure.ControlServer.Hooks.Handle`, `.Emit`, `.EmitEvent`, `.SetBeforeWrite` | the same methods on `ControlServer`. The field keeps its behaviour until it is removed: `Handle` and `SetBeforeWrite` are mirrored into it, and a handler registered on the field answers its command when `Handle` registered none |
| `modebase.Server.Hooks`, `Init`, `Invoke`, `CheckWrite` | `Server.Handle` (host handler), `Server.MatterInvoke` (the checked command path); the server needs no `Init`. A handler registered on the field answers ChangeToMode through `MatterInvoke` when `Handle` registered none |
| a `cluster/wire` id that duplicates a generated one (`wire.ColorCtrlCmdMoveToHue`, `wire.WindowCoveringClusterID`, …) | the constant of `cluster/spec/<cluster>` (`colorcontrol.CmdMoveToHue`, `windowcovering.ClusterID`, …) |

One change needs wiring rather than a rename: a host that assembles endpoints with
`bridge/` and `endpoint/` but without the node sets `endpoint.Config.Fabrics` to
its fabric store. A Binding without that source refuses every write, where it used
to store an entry for any fabric index. The node sets it.

## Changed in v0.23.0: subscription reports, access and the wire

Every deprecated identifier keeps its behaviour until its
removal, permissible in `v0.25.0`; the behaviour changes are the rows
marked *changed*.

| Before | Now |
| --- | --- |
| `subscription.NewManager(cfg, br.SubscriptionReporter(), log)`, then `m.SetEventReporter(br.SubscriptionEventReporter())` and `m.SetFlushReporter(br.SubscriptionFlushReporter())` | `subscription.NewManager(cfg, nil, log)`, then `br.AttachSubscriptionManager(m)`, which installs the bridge's report sender; a host without the bridge sets its own with `m.SetReportSender(func(ctx context.Context, sub *subscription.Subscription, r subscription.Report) { … })` |
| *changed:* a `subscription.Manager` with no reporter that admitted subscriptions and sent nothing | refuses `Subscribe` and `Restore` with `subscription.ErrNoReportSender` until a sender is set: attach it (or call `SetReportSender`) before the first `Subscribe` or `Restore`; a test that wants silence sets a sender that does nothing |
| `Subscription.TakeDuePaths`, `Subscription.NothingSent` in a host's own reporter | `Report.Paths`; a report with nothing left for the subscriber goes out empty |
| *changed:* `Subscription.RequeueAttributes`, `RequeueEvents` asked for the next report | they owe what they are given: it leaves with the next report another cause starts |
| *changed:* a host's own `im.Dispatcher` without `CheckACL`, or an `im.EventReadAuthorizer` without a `Checker`, that let every request through | denies every request of a session that is not PASE: implement `im.ACLChecker`, or dispatch through `endpoint.TopologyDispatcher` with `SetACLLister(endpoint.UnenforcedACL{})` to run without access control on purpose |
| *changed:* a `contract.DataVersionTracker` whose 0 meant "no version" | 0 is an ordinary version, and `Bump` wraps to it |
| `bridgetest.EstablishSubscriptionTarget(b, subID, target)` in a test | subscribe through a commissioned `bridgetest.Session` (`Session.Subscribe`): the real SubscribeRequest sets the route and anchors the peer's counter window |
| `bridge.ErrAckWaitTimeout` compared from a host | nothing: no function returns it |

## Changed in v0.23.0: the controller, the client stack and the radio kits

Every deprecated identifier keeps its behaviour until its
removal, permissible in `v0.25.0`; the behaviour changes are the rows
marked *changed* or *breaking*.

| Before | Now |
| --- | --- |
| *breaking:* `JointFabricOptions.Consent: func(info commissioner.TrustInfo) bool { … }` | `func(_ context.Context, info commissioner.TrustInfo) (bool, error) { return …, nil }`: the context is Commission's and ends the wait; an error fails the step |
| *changed:* `sqlstore.New` on a registry a `sqlstore.NewSealed` has marked | refuses to write a secret value (`store.ErrNoSealer`): open it with `NewSealed` and its sealer; `sqlstore.Reseal` / `controller.Reseal` rotate the key |
| `peer.Descriptor.DataModelRevision` | `Descriptor.ReportedSessionParameters.DataModelRevision`, the revision the peer's session parameters report |

## Changed in v0.23.0: the node, the device and the controller

Every deprecated identifier keeps its behaviour until its
removal, permissible in `v0.25.0`; the behaviour changes are the rows
marked *changed* or *breaking*.

| Before | Now |
| --- | --- |
| *breaking:* `dev.SetReachable(ctx, ok)`, `dev.Rename(ctx, name)`, `dev.Update(ctx, fn)` as statements | each returns `error`: `device.ErrNotBridged` on a part (call it on the bridged device that owns the part), and from `Rename` the store's refusal — the label was not served and the device keeps its name; retry or report it |
| *changed:* `node.New` with a `BasicInformation` string beyond its attribute's constraint, such as a `SerialNumber` longer than 32 (counted in UTF-16 code units: 32 characters of ASCII) | refused with `node.ErrInvalidConfig`, naming the attribute and its constraint: shorten the value before it reaches the `Config` |
| *changed:* `node.Config.Network.MDNS.HostName` over 40 bytes, or holding a dot, a space or a tab | refused with `node.ErrInvalidConfig`: one DNS label of at most 40 bytes, without `.local` |
| *changed:* the other values `node.Config.Validate` now bounds — `Health.Interval` or `Network.InterfaceCheck` below 1 s, a negative `OTA.HTTPSMaxImageSize`, `HTTPSIdleTimeout` or `AnnouncedUpdateQueryDelay`, a `ProductDescription.DeviceType` the schema does not define, `EndpointState` beside `EndpointPersistence`, a `TLS` capacity outside 5–254 | refused with `node.ErrInvalidConfig`: set a value in range, or drop `EndpointPersistence` |
| `cluster/lock.StateSource` named in a type switch or by reflection | it is the generated `cluster/spec/doorlock.StateSource` (an alias); an implementation of its methods compiles unchanged |
| *changed:* `client.Node.PingAddress(ctx, addr)` with an address that is not one of the node's record addresses | refused with `client.ErrConfig`, nothing sent: pass one of `n.Record().Addresses` |
| `topology.Config{…}` without a logger | optional `Logger`: the service logs, once each, a Thread address two nodes claim (`matter.controller.topology.claim_collision`); nil logs nothing |
| `schema.ClusterCommandLevels(c, id)` | `schema.ClusterRequestCommandLevels(c, id)` for an accepted command, `schema.ClusterResponseCommandLevels(c, id)` for a generated one |

## Changed after v0.18.0: the exchange receive notifier

`exchange.Options.OnReceive` in `client/exchange` takes the message the
exchange took and whether it is a duplicate:
`func(msg *exchange.Message, duplicate bool)`, was `func()`. It is matter.js's
receive notifier, which gets both, and it lets a protocol act on a message
when it arrives rather than when its reader dequeues it — the BDX flow marks
a transfer finished at its `BlockAckEOF` that way. A notifier that only
counted receipts ignores both parameters:

```go
exchange.Options{OnReceive: func(*exchange.Message, bool) { receipts.Add(1) }}
```

An exchange the peer opened carries no options; `(*Exchange).SetReceiveNotifier`
installs its notifier, and leaves one already in place. The notifier still
runs on the receive path before the acknowledgement bookkeeping: it must not
block and must not call back into the exchange or its manager.

## Changed after v0.18.0: the topology's border routers

`controller/topology.Build(images, now)` is `Build(images, borderRouters,
now)`: the third input is the border-router registry's entries
(`[]brdiscovery.Entry`, package `thread/brdiscovery`), nil for none. A
caller that built without a registry passes nil and gets the graph it got
before; one that has the controller's passes
`ctrl.BorderRouters().List()` — which returns nil, without a panic, when the
controller's registry is disabled — and a neighbour the registry knows becomes a
`border_router` node (`topology.KindBorderRouter`, id `br_<EXTADDR>`, with
`HostName`, `VendorName`, `ModelName` and `LastSeen`). `topology.New`
builds with the controller's registry without a change on the caller's
side; `topology.Config.BorderRouters` names another.

## Changed after v0.18.0: the camera bounds

`controller/camera.VideoBounds`' `MinFrameRate`, `MaxFrameRate`
(`*uint16`), `MinBitRate`, `MaxBitRate` (`*uint32`) and `AudioBounds`'
`ChannelCount` (`*uint8`), `SampleRate` and `BitRate` (`*uint32`) are
pointers now: nil is unstated, and a stated value is held to its field's
range, so a stated 0 is refused with `ErrInvalidArgument` where the
model's floor is 1 — as matterjs-server refuses it. A 0 used to read as
unstated. A host that maps an optional JSON number sets the field only
when the number is present (`v := uint16(n); b.MaxFrameRate = &v`); one
that wrote 0 for "unstated" leaves the field nil.

## Changed after v0.18.0: the endpoint store erases

`endpoint.Store` has a fifth method, `EraseEndpoints(ctx) error`: delete
every record in every scope and restart the allocation counter at the first
bridged number (2), atomically. `Node.FactoryReset` calls it instead of
listing and removing the records, so the node that comes back on the erased
store numbers its endpoints from 2 as a fresh install, as matter.js's erase
restarts its counter. A host that implements the port adds the method; a
SQL store deletes its rows and sets its counter back in one transaction
rather than dropping the counter's row. `endpoint/sqlitestore` and
`endpoint/memstore` implement it (`endpoint/endpointtest.FakeStore`, the wrapper over the latter, is gone since v0.36.0).
`RemoveEndpoint` keeps the never-reissue rule.

## Changed after v0.18.0: the BasicInformation restores

`mattercore.BasicInformation.SetNodeLabel(string) error` and
`SetLocation(string) error` were the boot-time restores of a persisted
label and location; they are `RestoreNodeLabel` and `RestoreLocation` now,
named as `RestoreConfigurationVersion` is, and neither persists nor reports.
`SetNodeLabel(ctx, label) error` is the host's run-time write instead: a
controller's write semantics (at most 32 bytes, `CONSTRAINT_ERROR`
otherwise), persisted and reported with `contract.OriginHostSet`. A host
that restored a value it stored itself renames the call; a host that meant a
rename passes a context, or calls `Node.SetNodeLabel`, the facade's route
([The node's own name](../getting-started/device.md#the-nodes-own-name)).
`SetOnPersistentWrite` takes a hook that returns an error: return the
store's, and the write fails with nothing served changed; return nil when
the values are stored.

## Changed after v0.17.0: the attestation checks

`attestation.CdSignerVerificationSkipped` is removed: the validator no
longer skips a Certification Declaration's signature. A CD whose signer
is neither built in (`attestation.KnownCDSigner`: the CSA's five, 001–005, and the
one for tests) nor in the trust store with a certificate of the CSA's fails with the error `attestation.CdSignerUnknown`. A policy
(`attestation.Policy.Decide`) or a test that looked for
`CdSignerVerificationSkipped` looks for `CdSignerUnknown`; a
`StaticStore` whose CD signers were only the test CD signer can drop the
entry. New refusals a policy may see: `DacFormatInvalid`,
`PaiFormatInvalid`, `CertificationDeclarationFormatInvalid` and
`OfficialCdSignedByTestSigner`.

## Changed after v0.17.0: the client stack's CASE options

`handshake.CASEOptions.CaseAuthenticatedTags` is removed: a CASE session
the client stack initiates carries the peer's CASE Authenticated Tags from
its NOC, as matter.js's does since db021da0, and a configured set is not
applied — delete the field from the literal. `handshake.ResumptionRecord`
loses `PeerCATs`; its `CaseAuthenticatedTags` are the peer's CATs on both
sides of the handshake — a `ResumptionStore` that persisted both keeps one.
The configured set itself is removed as well — see "Changed after v0.17.0:
the configured CATs" below.

## Changed after v0.17.0: the TCP message limit

`tcp.Config.MaxPayloadSize` and `tcp.Dialer.MaxPayloadSize` are the
largest message a connection sends or receives, the 4-byte length prefix
not counted — MAX_TCP_MESSAGE_SIZE as the specification and matter.js
define it. A value that was raised by four to make room for the prefix
drops the four; `Conn.MaxMessageSize` returns the value itself. A host
that matched `tcp.ErrReceiveBufferExceeded` drops the match: the received
bytes have no cap of their own any more, a length header above the limit
still closes the connection with `tcp.ErrFrameTooLarge`. A session's
sends over TCP are capped at the peer's announced size as well
(`exchange.Session.PeerMaxTCPMessageSize`); a message above it fails with
`exchange.ErrMessageTooLarge`.

## Changed after v0.17.0: the configured CATs

`peer.Descriptor.CaseAuthenticatedTags`, `client.CommissionOptions.CaseAuthenticatedTags`
and `client.Record.CaseAuthenticatedTags` are removed. Since the CASE
options above, a session's CATs are the peer's NOC's and the configured set
reached nothing; delete the field from the literal. A node record a
registry stored before carries the set at its field 1: it is read with the
field ignored, and the record's next save drops it. matter.js has the option
`caseAuthenticatedTags` still and ignores it (`CaseClient.ts:399-404` at
db021da0).

## Changed after v0.17.0: `DatastoreSync.SyncEndpointBindings`

`jointfabricdatastore.DatastoreSync` (`jointfabric.DatastoreSync`) gains
the required method `SyncEndpointBindings(ctx, nodeID, endpointID,
entries) error`. A host that implements the port adds it: write the
`Binding` attribute of endpoint `endpointID` on node `nodeID` with the
entries' `Binding` targets as the list, an empty list included — chip's
jf-admin-app writes exactly that. The datastore now carries a binding's
add or removal through it as the endpoint's merged list (fetched with the
host's `FetchEndpointBindingList`, the entry appended or the matching
targets removed), so the host no longer merges a single entry:
`DatastoreSync.SyncBinding` is removed from the port — delete the method.
See the [Joint Fabric guide](joint-fabric.md).

## Moved in v0.10.2: value helpers and the native-ramp ports

A host that declares its devices (`<cluster>def.Declare`) reaches these
without a server package now. Each moved export left its old home in the
same release, without an alias: a host that imports one changes the
import; a host that uses none of them changes nothing.

| Removed | Route |
| --- | --- |
| `measurement.CelsiusToInt16` | `thermostatdef.CelsiusToInt16` (`cluster/spec/thermostat`) |
| `levelcontrol.LevelFromUnit`, `UnitFromLevel` | `levelcontroldef.LevelFromUnit`, `UnitFromLevel` (`cluster/spec/levelcontrol`) |
| `levelcontrol.LevelMin`, `LevelMax`, `LightingLevelMin` | `levelcontroldef.LevelMin`, `LevelMax`, `LightingLevelMin` |
| `light.HSVToXY`, `XYToHSV`, `HSVToMireds`, `MiredsToHSV`, `HSVToRGB`, `RGBToHSV`, `RGBToXY`, `XYToRGB`, `MiredsToKelvin`, `KelvinToMireds`, `XYToMireds`, `MiredsToXY` | the same names in `colorcontroldef` (`cluster/spec/colorcontrol`) |
| `light.SaturationPercentToAttr`, `AttrToSaturationPercent`, `CropMireds` | the same names in `colorcontroldef`; `light.HueDegreesToAttr` and `AttrToHueDegrees` stay |
| `modeselect.LabelMaxBytes`, `SemanticTagsMaxEntries`, `SupportedModesMaxEntries` | the generated definition's constraints in `modeselectdef` (`cluster/spec/modeselect`): `Definition.Attribute(AttrSupportedModes).Constraint.Max.Int` (255), `ModeOptionStructDef` field `Label` (64 bytes) and `SemanticTags` (64 entries), `Constraint.Max.Int`; `modeselect.DescriptionMaxBytes` stayed until v0.36.0, which removed it (the definition's `AttrDescription` constraint; see [Changed after v0.35.0](#changed-after-v0350-typed-identifiers-one-transport-seam-the-generated-vocabulary)) |
| `levelcontrol.NativeRamp`, `NativeMover`, `NativeSwitcher` | `levelcontroldef.NativeRamp`, `NativeMover`, `NativeSwitcher`; `levelcontrol.NewNativeSource` stays for the seam route and takes a `levelcontroldef.NativeRamp` |
| `levelcontrol.NewNativeSource(ramp, onOff, NativeConfig{…})` on a device the kit builds | `levelcontroldef.Declare{Ramp: ramp}`: the kit builds the source, couples it under the OO feature to the device's OnOff server (no `levelcontrol.OnOff` to implement), takes Options and OnLevel from `Initial`, MinLevel from the Lighting feature, and `NativeConfig.Persist` from the ramp's optional `levelcontroldef.NativePersister` (`PersistLevel(ctx, options, onLevel)`). `Ramp` beside `LevelSource` or `Transitions` is `device.ErrConfiguration` |

### A fleet from several sources

A host whose devices come from several sources that load on their own
(two CCUs) gives each its partition: `agg.Partition("ccu1")` returns a
handle with `Add`, `Replace`, `Remove`, `Forget`, `Batch` and
`Endpoints`. Each partition is its own snapshot scope. A StableKey stays
unique across partitions. A source removed from
the configuration has no handle after a restart:
`agg.RetirePartition(ctx, "ccu2")` erases its stored numbers once. A
source's initial load is one `Batch`: every `Add` in it applies at once
and returns its own error, and the node reassembles once afterwards. The
Aggregator's own methods are the default partition (`node.Scope`), so a
host with one source changes nothing.

## Removed in v0.10.0: the declaration

The device kit has one form for what a host states about a cluster, its
declaration `<cluster>def.Declare` (the generated package
`thingfabric.dev/go-fabric/cluster/spec/<cluster>`, imported as
`<cluster>def`); the per-cluster options it replaces are gone, not
deprecated, while loom is the only consumer.

| Removed | Route |
| --- | --- |
| `device.WithFeatures(id, f)` | `<cluster>def.Declare{Features: …}` — `wcdef.Declare{Features: wcdef.FeatureLift \| wcdef.FeaturePositionAwareLift}` |
| `device.WithInitial(id, map[uint32]any{…})` | `<cluster>def.Declare{Initial: <cluster>def.Patch{…}}` — `onoffdef.Declare{Initial: onoffdef.Patch{GlobalSceneControl: new(true)}}` |
| `device.WithElements(id, spec.Options{Attributes: …, Commands: …})` | an optional attribute is served by its value in `Initial`, an optional command by its `Handle<Command>` field |
| `device.WithServer(srv)` (a cluster with a generated package) | `<cluster>def.Declare{HostServer: srv}`; a host whose servers are a list (`[]contract.ClusterServer`) writes `device.HostServer(srv)` for each, which resolves the server's cluster id to its `Declare{HostServer: srv}` and mounts a cluster without a package (a manufacturer-specific one) after the type's clusters. `WithServer` itself is removed in the facade review (the section above) |
| `device.WithOptional(id)` | a cluster with a generated package: `<cluster>def.Declare{}` — `levelcontroldef.Declare{}`, `groupsdef.Declare{}` for the Groups opt-in; a cluster without one: `WithServer(srv)` alone, the one form, which mounts the host's server |
| `device.Options.Clock` | none: a device takes `node.Config.Clock` when the Aggregator adds it |
| `levelcontrol.LevelSource` over `cluster/wire` requests, `levelcontrol.MoveToLevelRequest`, `MoveRequest`, `StepRequest`, `StopRequest` | `levelcontrol.LevelSource` is `levelcontroldef.LevelSource`, over the generated requests: `MoveToLevel(ctx, req levelcontroldef.MoveToLevelRequest) error`, `MoveToLevelWithOnOff(ctx, req levelcontroldef.MoveToLevelWithOnOffRequest) error`, …, `Options() levelcontroldef.OptionsBitmap`; a nullable field is `spec.Nullable` (`req.TransitionTime.Null`, `.Value`); declared as `levelcontroldef.Declare{LevelSource: …}` |
| `levelcontrol.NativeMover.MoveLevel(ctx, req wire.MoveRequest, withOnOff)` (until `v0.10.1`) | `MoveLevel(ctx, req levelcontroldef.MoveRequest, withOnOff) error`, the request a `LevelSource`'s `Move` takes; `req.Rate` is a `spec.Nullable` |
| `fan.Stepper` over `wire.FanStepRequest` | `fan.Stepper` is `fancontroldef.Stepper`: `Step(ctx, req fancontroldef.StepRequest) error` |
| `contract.AttributeChangeNotifier.OnMatterAttributesChanged(func([]uint32))` | `OnAttributeChange(func(contract.Change))` — `cb(contract.Change{Attributes: ids, Origin: contract.OriginUnknown})` from a host server that cannot tell the origin |
| `OnMatterAttributesChanged(func([]uint32))` on every server that had it (`cluster.AttributeChanges`, `alarmbase.Server`, the `appliance` servers, `boolcfg.Server`, `core.ScenesManagement`, `cover.WindowCoveringServer`, the `energy` servers, `filter.Server`, `levelcontrol.Server`, `light.ColorControlServer`, `onoff.Server`, `thermo.ThermostatServer`) | `OnAttributeChange(func(contract.Change))` on the same server — `c.Attributes` are the ids |
| `OnChanged(func(State, []uint32))`, `Device.OnChanged(id, func([]uint32))` | `OnChanged(func(State, contract.Change))`, `Device.OnChanged(id, func(contract.Change))` — `c.Attributes` are the ids, `c.Origin` tells a host `Set` from a controller's write and a command |
| `device.WithMeasurement(src)` | the sensor's cluster declared and set: `tmdef.Declare{Initial: tmdef.Patch{MeasuredValue: &v, …}}` on `device.NewTemperatureSensor`, then the device's typed server `d.TemperatureMeasurement().Set(tmdef.Patch{MeasuredValue: &v})` on every reading (`examples/reference-bridge/fleet_sensors.go`); a BooleanState serves StateChange by default (ChangeEvent, as matter.js's BooleanStateServer selects it). A host whose sensors are classified data (a `contract.MeasurementSource` per data point) declares each with `device.Measurement(src)` on the class's device type (`contract.MeasurementClassDeviceType`, since `v0.10.1`): `cluster/measurement` materialises it once the device is added, the momentary switch and a battery (`contract.MeasurementBattery`, the device's PowerSource) included. A host that keeps `endpoint.Spec{Measurement: src}` on the endpoint seam instead keeps the wire, but loses what the kit adds: the construction-time checks of `device.New`, the type's mandatory client clusters and the device's lifecycle calls (`Device.SetReachable`, `Rename`, `EndpointNumber`) |
| `device.WithChangeNotifier(src)` beside a port | none for a pull server: the valve's, pump's, fan's, lock's, ModeSelect's and SmokeCoAlarm's server is a `contract.ChangeNotifier` over its port's, so a port that notifies reaches the subscriber |
| `fan.State`, `fan.Settings`, `fan.Setting`, `RockSetter`, `WindSetter`, `AirflowDirectionSetter`, `ErrAirflowDirection`, `fan.Config.Port` | `fancontroldef.State` and `fancontroldef.Patch`: the port is `fancontroldef.StateSource` (`FanState() State`, `ApplyFanSettings(ctx, Patch) error`) in `fan.Config.Source` or `fancontroldef.Declare{StateSource: …}` |
| `alarm.State` (`COState`, `InterconnectCOAlarm`, `Inoperative`) | `smokecoalarmdef.State` (`CoState`, `InterconnectCoAlarm`); Inoperative is `ExpressedState: smokecoalarmdef.ExpressedStateInoperative` in the source's state |
| `closure.MoveHandler`, `StopHandler`, `Config.Move`, `Config.Stop` | `closure.Mover` (= `closurecontroldef.Mover`: `MoveTo`, `Stop`) in `Config.Mover` or `closurecontroldef.Declare{Mover: …}` |
| `valve.OpenRequest.HasOpenDuration`, `OpenDuration *uint32` | `OpenDuration *spec.Nullable[uint32]`: nil is absent, `Null` the null the controller sent (`valvedef.OpenRequest`) |
| `media.PlaybackState.AvailableAudioTracks`, `AvailableTextTracks []TrackStruct` | `*[]TrackStruct`: nil is "not reported", the generated `mediaplaybackdef.State`'s form |
| the hand-written port and value types of `cluster/light` (`Color`, `ColorMode`, the writers), `cluster/media`, `cluster/pump`, `cluster/thermo`, `cluster/energy`, `cluster/valve`, `cluster/servicearea`, `cluster/lock`, `cluster/boolcfg`, `cluster/appliance`, `cluster/modeselect` | the same names, now aliases of the generated `<cluster>def` types with the same members: code that names them compiles; code that reflects on the type's package does not |

## Changed in v0.10.0: one shape (gate 2)

Gate 2 found one hook with three signatures, an option beside the
facade's own route and a device type id without a type; each has one
form now.

| Removed or changed | Route |
| --- | --- |
| `<cluster>def.Server.OnChangedAsync(fn) (unsubscribe, error)`, `spec.OnChangedAsyncOf(w, fn) (unsubscribe, error)`, `spec.ErrNoQueue` | `OnChangedAsync(fn) (unsubscribe func())`, as `OnChanged` and `Device.OnChangedAsync`: a server wrapped outside a device has no queue and delivers nothing, as a device not added delivers nothing |
| `device.Options.NodeLabel` | `Device.Rename(ctx, name)`: the node persists the label a controller or `Rename` set and restores it itself |
| `device.Spec.Type uint16`, the device-type constants (`device.DimmableLightID`, …) as `uint16`, `device.Type.ID uint16`, `device.TypeByID(uint16)` | `datatype.DeviceTypeID` (a named `uint32`, matter.js's `DeviceTypeId`) for all of them, `device.Lookup` in place of `TypeByID`; an untyped constant (`0x0101`) still fits, an integer variable converts: `datatype.DeviceTypeID(v)` |
| `schema.VersionProfile.DeviceTypeRevision`, `DeviceTypeName`, `DeviceTypeAllowsServerCluster`, `DeviceTypeRequiresServerCluster`, `DeviceTypeDefinitionOf`, `DeviceTypeConditions`, `DeviceTypeClusterRequirement`, `DeviceTypeElementRequirements` and the `DeviceType*` tables over `uint32` | the same over `datatype.DeviceTypeID`; a Descriptor's 32-bit devtype-id is one already (`DeviceTypeStruct.DeviceType`), no conversion |
| `spec.PatchValues(patch any)` | `Patch.AttributeValues()` (the generated `spec.PatchValuer`); `spec.SetPatch` takes a `spec.PatchValuer` |
| `spec.StateOf[S]`, `OnChangedOf`, `OnChangedAsyncOf`, `OnWriteOf` over any struct with `matter` tags | the same over a generated `State` (its `FromAttributeValues`, the `spec.StateReader` the generator writes per field); a call with a generated type compiles unchanged, a hand-written struct writes its own `FromAttributeValues`. The generated `State` and `Patch` carry no `matter` struct tags any more |
| `lock.New` and `device.NewDoorLock` with an empty feature selection, which served Unbolting | an empty selection is none, matter.js's DoorLockServer without features; a lock that relied on Unbolting states it: `lock.DoorLockConfig{Features: lock.FeatureUBOLT}`, on the device kit `doorlockdef.Declare{Features: lock.FeatureUBOLT}` (`lock.Feature` is `doorlockdef.Feature`, the bit `doorlockdef.FeatureUnbolting`); without it UnboltDoor is refused and FeatureMap lacks the bit |

Not a break: `node.Config.Groups` is `*node.Groups` and
`node.Config.Advertiser` is `node.Advertiser` — owned aliases of
`groups.Manager` and `mdns.Advertiser`, so a value of either name is the
other and code written against the old names compiles.

`fabrictest.Site.Eventually` and `Settle` on a context without a deadline
now end after `Options.Wait` (default `fabrictest.DefaultWait`, 30 s on the
wall clock) with `fabrictest.ErrWaited` instead of waiting forever.

## Changed in the release after v0.51.0: the Matter version is named

| Up to v0.51.0 | Now |
| --- | --- |
| `node.Config{…}` | `node.Config{Surface: policies, …}` with `policies := node.SurfacePolicies{Version: node.Matter16}` |
| `device.Options{StableKey: …}`, every constructor of a device or a part | `device.Options{StableKey: …, Surface: policies}`, the node's value |
| `controller.Config{…}` | `controller.Config{Version: controller.Matter16, …}` |
| `surface.PinLevel()` | the `Level` of the version's entry in `surface.Versions()`, or `schema.VersionProfile.Level` |
| `surface.ErrLevelAbovePin` | `surface.ErrLevelAboveVersion` |
| `im.MatterInteractionModelRevision`, `cluster.SpecificationVersion` | `InteractionModelRevision()`, `SpecificationVersion()` of the version's profile (`surface.Matter16.Profile()`) |
| an `im` encoder, `MarshalTLV(enc, …)` | `MarshalTLV(enc, rev, …)`, `rev` from the profile |
| `bridge.New`, `exchange.NewManager`, `endpoint.New`, `core.NewBasicInformation`, `ble.Dial` with their configuration | the same with its `Version`, the profile |
| `onoff.Definition`, `onoff.StartUpOnOffEnumDef`, `onoff.Revision` (packages under `cluster/spec`) | `onoff.Definition(p)`, `onoff.StartUpOnOffEnumDef(p)`, `onoff.Definition(p).Revision`; `p := policies.Version.Profile()` |
| `spec.Lookup(id)`, `spec.StateFrom[S](def, values)` | `spec.DefinitionsOf(p).Cluster(id)`, `spec.StateFrom[S](values)` |
| `schema.ClusterName(id)` and every other lookup of `schema` | `p.ClusterName(id)` |
| `device.OnOffLightType()`, `device.OnOffLightRevision`, `device.Lookup(id)`, `device.Types()` | `device.OnOffLightType(p)`, `device.OnOffLightType(p).Revision`, `device.Lookup(p, id)`, `device.Types(p)`; a `device.Type` of the host's own sets `Version` |
| a cluster server the host builds itself, `core.NewIdentify(core.IdentifyConfig{…})` | the same with `Version: p` |
| `subscription.Config`, `binding.Config`, `im.NewEventLog()` of a host without `node` | the same with `Version: p`, `im.NewEventLog(p)`; `p := bridge.Version()` |
| `client.AttributeField(cluster, id)`, `link.MatchClusters(clients, servers)` | `client.AttributeField(peer.Version(), cluster, id)`, `link.MatchClusters(p, clients, servers)` |
| `endpoint.ComposeNodeLabel(name, id)`, `device.ComposeNodeLabel(name, id)` | the same with `p` first |

What a host that leaves the choice to its user offers, and what the version
decides: [Matter versions](../reference/spec-levels.md#matter-version-and-level).

## Moved in v0.25.0: the module path

From `v0.25.0` on, the module is `thingfabric.dev/go-fabric`; the last version under `github.com/SukramJ/go-fabric` is `v0.24.1`, and `go get` and `go list -m -u` report it as deprecated. Only the prefix moves: every package keeps its name and its API, so rewriting the imports is the whole migration. The nested modules move with the root (`thingfabric.dev/go-fabric/ble/bluez`, `…/ble/esphome`, `…/wifi/wpasupplicant`).

Migrate in a consumer's module root (`perl` instead of `sed` so the one line runs on Linux and macOS; the lookahead leaves `go-fabric-ui` and `go-fabric-server` alone, which have not moved yet):

```sh
git ls-files -z '*.go' go.mod | xargs -0 perl -pi -e 's#github\.com/SukramJ/go-fabric(?![\w-])#thingfabric.dev/go-fabric#g'
go get thingfabric.dev/go-fabric@v0.25.0
go mod tidy
gofmt -w .   # the import blocks re-sort under the new path
```

A module that requires both paths at once builds two copies of the stack, with two sets of types that do not convert into each other. `go mod why -m github.com/SukramJ/go-fabric` names what still pulls in the old path.

## Removed in v0.10.0: the deprecated surface

While loom is the only consumer and migrates in one step, a replaced
identifier is removed in the next minor release; this section is the
condition — each removed identifier has its line here. The groups follow
the deprecation table the README carried until `v0.9.x`.

### `controller/…` forwarding packages

| Removed | Route |
| --- | --- |
| `controller/discovery`, `controller/exchange`, `controller/handshake`, `controller/interaction`, `controller/peer` | the same identifiers in `thingfabric.dev/go-fabric/client/<name>`: change the import path, nothing else |

### `cluster/wire` request types and the switch wrapper

| Removed | Route |
| --- | --- |
| `wire.MoveToHueRequest`, `MoveHueRequest`, `StepHueRequest`, `MoveToSaturationRequest`, `MoveSaturationRequest`, `StepSaturationRequest`, `MoveToHueAndSaturationRequest`, `MoveToColorTemperatureRequest` | `cluster/spec/colorcontrol`'s request of the same name (`ccdef.MoveToHueRequest{Hue: 5, Direction: ccdef.DirectionShortest}`) |
| `wire.GoToLiftPercentageRequest`, `GoToTiltPercentageRequest` | `cluster/spec/windowcovering`'s (`wcdef.GoToLiftPercentageRequest{LiftPercent100thsValue: 2500}`) |
| `wire.SetpointRaiseLowerRequest` | `cluster/spec/thermostat`'s: `tdef.SetpointRaiseLowerRequest{Mode: tdef.SetpointRaiseLowerModeEnum(mode), Amount: 5}` |
| `wire.MoveToRequest` | `cluster/spec/closurecontrol`'s: `closuredef.MoveToRequest{Position: (*closuredef.TargetPositionEnum)(&pos)}` |
| `wire.ChangeToModeRequest` | the mode derivation's `cluster/spec/<mode>.ChangeToModeRequest` |
| `wire.DecodeMoveToHue`, `DecodeMoveToSaturation`, `DecodeMoveToHueAndSaturation`, `DecodeMoveHue`, `DecodeStepHue`, `DecodeMoveSaturation`, `DecodeStepSaturation`, `DecodeMoveToColorTemperature`, `DecodeGoToLiftPercentage`, `DecodeGoToTiltPercentage`, `DecodeSetpointRaiseLower`, `DecodeClosureMoveTo`, and their errors `wire.ErrColorControlMalformed`, `wire.ErrThermostatMalformed` | the bridge decodes the payload through the generated definition; an in-process caller hands the server the generated request. ClosureControl's MoveTo and Thermostat's SetpointRaiseLower no longer take the raw TLV (`[]byte`) |
| `wire.GenericSwitch`, `wire.NewGenericSwitch` | `cluster/switch`: `switchserver.New(switchserver.Config{…})`, which the MomentarySwitch materialiser builds; `wire.GenericSwitchSource` and the `wire.Switch…Event` aliases stayed until v0.36.0, which moved the sources to `cluster/switch` and the events to `switchcluster` (see [Changed after v0.35.0](#changed-after-v0350-typed-identifiers-one-transport-seam-the-generated-vocabulary)) |

### Clock forms

| Removed | Route |
| --- | --- |
| `transport/btp.Clock`, `btp.Timer`, `btp.SystemClock`, `btp.Options.Clock` | `btp.Options.TimeSource` (a `clock.Clock`; nil is `clock.System`) |
| `cluster/onoff.Clock`, `onoff.Config.Clock` | `onoff.Config.TimeSource` |
| `cluster/core.OtaClock`, `core.OTARequestorConfig.Clock` | `core.OTARequestorConfig.TimeSource` |
| `core.OTAProviderConfig.Now`, `core.CommissionerControlConfig.Now`, `closure.DimensionConfig.Now`, `energy.CommodityTariffConfig.Now`, `energy.DeviceEnergyConfig.Now`, `energy.EvseConfig.Now`, `controller/ca.Config.Now` | the `Clock` field beside each; a host with its own reading wraps it: `type nowClock struct{ clock.System; now func() time.Time }` with `Now()` returning `c.now()` (`examples/reference-bridge/fleet_energy_market.go`) |
| `cluster.Quieter.Now`, `cluster.Quieter.AfterFunc` | `cluster.Quieter.Clock` |
| `secure/mattercert.SystemTime` | `clock.System` (the verifier reads no clock: `mattercert.TimeSource`, `FixedTime` and the constructors' clock parameter are removed too, see `CHANGELOG.md`) |

### Session parameters

| Removed | Route |
| --- | --- |
| `secure/spake2.MRPParameters` | `secure/sessionparams.Parameters` (the whole structure, tags 1-9; a zero field is "not stated") |
| `spake2.PBKDFParamRequest.InitiatorMRPParams` | `PBKDFParamRequest.InitiatorSessionParams` |
| `spake2.PBKDFParamResponse.ResponderMRPParams` | `PBKDFParamResponse.ResponderSessionParams` |
| `bridge.PaseAdapter.SetResponderMRPParams`, `PaseAdapter.PeerMRPParams` | `bridge.PaseConfig.SessionParameters`, `PaseAdapter.PeerSessionParams` (a session's callback: `PaseEstablished.PeerParameters`) |

### Others

| Removed | Route |
| --- | --- |
| `node.Node.Fabrics` (`[]store.FabricRecord`) | `Node.FabricInfos` (`[]node.FabricInfo`; the compressed fabric id is `CompressedFabricID`) |
| `controller/ble.ErrScannerClosed` | none needed: a discovery on a closed scanner returns the stored devices without an error, so nothing returned it |
| `store.SettingUniqueIDRotated` and the node's one-time migration of a flagged unique id (issue #122) | none: the migration ended. A store that never booted on v0.5.0 or later serves its salted unique id after this release; `Config.BasicInformation.UniqueID` pins another, `bootid.EnableRotation()` (once, before `node.New`) still rotates per boot |
| `store.DiagnosticsRecord`, `Store.LoadDiagnostics`, `Store.SaveDiagnostics` | the node facade keeps RebootCount and the operational hours in the settings table; the `matter_diagnostics` table stays, created and seeded, read by nothing |
| `transport/mrp.Retransmitter`, `NewRetransmitter`, `SendFunc`, `TickResult` | none in `mrp`: reliability is the bridge's per-session tracker (`bridge/outbound_reliable.go`); `mrp.BackoffDuration` and `MaxRetransmissions` give the schedule |
| `cluster/modeselect.ModeOptionFieldLabel`, `ModeOptionFieldMode`, `ModeOptionFieldSemanticTags`, `SemanticTagFieldMfgCode`, `SemanticTagFieldValue` | the generated codec, `msdef.ModeOptionStruct.EncodeTLV` / `msdef.SemanticTagStruct.EncodeTLV` in `cluster/spec/modeselect`, carries the field ids |

## What a migrating host meets

1. **`Node.Fabrics` is gone** ([Others](#others)): `Node.FabricInfos`
   returns `[]node.FabricInfo`.
2. **A nil `Config.Advertiser` advertises.** Up to `v0.9.0` it was
   `mdns.NewNoop()`; now the node builds its mDNS responder
   (`mdns.NewResponder`). A host that relied on the old default sets
   `Network.MDNS.Off`.
3. **Accessor return types** of the typed cluster layer change, landing in
   `v0.10.0`.
4. **A DoorLock without a feature selection has none** ([Changed](#changed-in-v0100-one-shape-gate-2)):
   up to `v0.9.x` an empty selection served Unbolting. A lock that
   relied on it declares `Features: lock.FeatureUBOLT`; without it the
   lock loses UnboltDoor and the FeatureMap bit.
5. **A store on the host's own handle** ([`store`](advanced-seams.md#store)):
   a host that carries the schema in its own migrations adds what the
   schema gained since `v0.6.0`: versions 5 to 8, the tables and columns
   and the `store.Upgrade` call after `v8` that
   [the store's seam](advanced-seams.md#store) lists.

## Verify

The import list of the host's binary, below the facade:

```sh
go list -deps ./cmd/openccu-loom | grep '^thingfabric.dev/go-fabric/'
```

`-deps` lists what the facade imports too; the host's own imports are the
packages its source names (`go list -f '{{join .Imports "\n"}}' ./...`).

The device mapping runs on `fabrictest`: a `fabrictest.NewSite`, a
`Site.CommissionedPair` whose `Topology.Bridged` holds the host's
endpoints (or `Topology.Snapshotter` for its own assembler, and
`Topology.Configure` for the rest of its `node.Config`), and the pair's
controller reading and writing them over CASE —
[Testing in process](testing-in-process.md).

*Source: `node/facade.go`, `node/health.go`, `node/credentials.go`, `node/attestation.go`, `node/mdns.go`, `node/observers.go`, `node/node.go`, `fabrictest/device.go` (`Topology`), `fabrictest/site.go` (`NewSite`), `fabrictest/controller.go` (`Site.CommissionedPair`).*
