# Inventory: the optional capabilities of `contract.ClusterServer` (B6 step 0)

Measured at `433723880` (branch `bc-w4-b6`) by `grep -n '^type .* interface' contract/*.go` and
`grep -rn 'contract\.<Name>\b'` over the tree without `_test.go`; no reference read (B6 is a pure Go form,
`plan-pr-b.md` §1.6). One row per interface a cluster server may implement beside `ClusterServer`, with
its declaration, the readers that assert it, and the class it goes to:

- **(a) value** — a property of the server's shape: goes into the description
  (`contract.ClusterDescription`, returned by `MatterDescribe()`); the readers read the value.
- **(b) contract** — its absence changes behaviour silently (E21): becomes a method of `ClusterServer`.
- **(c) behaviour** — stays a named interface: its absence is a legitimate shape, or it fails visibly.

## Rows

| Interface | Declared | Asserted by (production) | Class | Why |
| --- | --- | --- | --- | --- |
| `MatterClusterID()` (a method of the contract) | `contract/matter.go:47` | 293 call sites | (a) `ID` | the server's identity is part of what it is |
| `MatterReportable()` (a method of the contract) | `matter.go:139` | `bridge/subscribe.go` | (a) `Reportable` | a list, static per configuration |
| `StatefulServer` | `matter.go:160` | `endpoint/kept_servers.go:46` | (a) `KeepInstance` | a marker method that is never called |
| `FabricScopedReader` | `matter.go:196` | `endpoint/dispatcher.go:1098`, `:2150`, `device/initial.go:234`, `endpoint/endpointtest/cluster_server_contract.go:77` | (b) `MatterRead(ctx, attrID)` (B-O2) | a wrapper that loses it serves the unfiltered read; the dispatcher's scope still applies, the server's own filter is lost silently |
| `ClusterAttributeLister` | `matter.go:225` | `endpoint/dispatcher.go:353`, `:1038`, `:1200`, `:1245`, `:1311`; `device/options.go:412`, `device/defaults.go:649`, `defaults_fallback.go:96`, `initial.go:215`; `endpointtest/cluster_server_contract.go:37` | (a) `Attributes` | without it a wildcard read serves the globals alone and a concrete read is the server's to refuse — a silent change; in the value it is always stated |
| `ClusterCommandLister` | `matter.go:238` | `endpoint/dispatcher.go:805`, `:912`, `:1264`, `:1269`, `:1401`, `:1426`, `:1664`; `device/options.go:417`, `defaults.go:654` | (a) `AcceptedCommands`, `GeneratedCommands` | without it every command reached `MatterInvoke` (no existence gate) |
| `ClusterDataVersion` | `matter.go:263` | `endpoint/dispatcher.go:32`, `:50` | (c) | without it the endpoint versions the cluster — a stated alternative, not a loss |
| `ChangeReportingWriter` | `matter.go:307` | `endpoint/dispatcher.go:1458-1477` (`writeOne`) | (b) `MatterWrite … (changed, error)` (B-O3) | without it every write counted as a change; a wrapper lost the verdict silently |
| `ChangeNamingWriter` | `change_naming.go:33` | `endpoint/dispatcher.go:1473`; the embedding trap `change_naming.go:30-32` | (b) `MatterWrite … (changed []AttributeID, error)` | as above; the three-way split in `writeOne` ends |
| `ClusterEventLister` | `matter.go:336` | `endpoint/dispatcher.go:835`, `endpoint/surface.go:93`, `endpoint/devicetype_validation.go:290`, `device/options.go:422`, `defaults.go:659` | (a) `Events` | a list |
| `ClusterAttributeReadPrivilege` | `matter.go:373` | `endpoint/dispatcher.go:1577` | (a) `ReadPrivilege` map | raises the model's floor only; a value |
| `ClusterAttributeWritePrivilege` | `matter.go:398` | `endpoint/dispatcher.go:1628` | (a) `WritePrivilege` map | as above |
| `ClusterCommandInvokePrivilege` | `matter.go:423` | `endpoint/dispatcher.go:1667` | (a) `InvokePrivilege` map | as above |
| `TimedCommander` | `matter.go:442` | `endpoint/dispatcher.go:1688` | (a) `TimedCommands` | a list; joins the generated table instead of replacing it (only adds) |
| `ChangeNotifier` | `matter.go:1019` | `bridge/subscribe.go:2384`, `:2387`, `:2433`, `:2630`, `:2707`; `device/defaults_declared.go:349` | (c) | a push hook of a source whose values move outside writes; a server without one is static or reported by the write path |
| `AttributeChangeNotifier` | `matter.go:1052` | `bridge/subscribe.go:2703`, `device/defaults.go:616` | (c) | as above |
| `AttributeReportNotifier` | `matter.go:1083` | `bridge/subscribe.go:2711`, `internal/paritytest/onecommit.go:83` | (c) | refinement of the change notifier |
| `SelfReportedAttributeLister` | `matter.go:1102` | `bridge/receive_dispatch.go:1308` | (a) `SelfReported` | a list |
| `ClusterQuiescer` | `matter.go:1127` | `bridge/bridge.go:3018`, `:3072`, `:3087` | (c) `contract.Lifecycle` (E3) | a server with timers of its own; one without has nothing to end |
| `EventReceiver` | `matter.go:1183` | `bridge/bridge.go:1715`, `:3017`, `:3073` | (c) | a server that emits nothing needs no emitter |
| `EndpointReceiver` | `endpoint_receiver.go:14` | `bridge/bridge.go:2043` (`matterEndpointReceiver`) | (c) | as above |
| `FabricScopeDeclarer` | `fabric_scope.go:49` | `endpoint/dispatcher.go:1166` | (a) `FabricScopes` map | consulted only for an attribute the snapshot does not hold; a value |
| `FabricScopedState` | `fabric.go:31` | `bridge/bridge.go:2331`, `node/jointfabric.go:56`, `node/fabric_state.go:25` | (c) | a server that holds no per-fabric state has nothing to drop |
| `ReadAccessDeclarer` | `read_access.go:36` | `endpoint/dispatcher.go:393` | (a) `ReadAccess` func | a request-time condition, but its absence opens the read: a wrapper must carry it — in the value it does |
| `IdentifyHandler`, `FaultSource` | `identify.go:44`, `faults.go:36` | `endpoint/types.go:420`, `node/config.go:221` | — | host sources, not cluster servers |
| `GeneralCommissioningServer`, `ConfigurationVersionServer` | `commissioning.go:81`, `:93` | `bridge/receive.go:1329`, `:1362`, `bridge/pase_close.go:104` | — | module wiring between `cluster/core` and `bridge`, not a host capability |
| `SwitchEventEmitter`, `SwitchPositionSink` | `switchevents.go:25`, `:54` | `bridge/bridge.go:1729`, `:1737` | (c) | the switch server's inputs; E7 gives them `error` (#150) |

## Counts at the HEAD

Implementations (`func (…) <method>(`, production / `_test.go`): `MatterClusterID` 48/75, `MatterRead` 85/76,
`MatterReadFiltered` 18/3, `MatterWrite` 87/70, `MatterWriteChanged` 84/1, `MatterWriteCommit` 4/2,
`MatterQuiesce` 21/4, `MatterAttributes` 47/25, `MinReadPrivilege` 7/0, `MinWritePrivilege` 16/2,
`MinInvokePrivilege` 15/3, `MatterReportable` 50/68, `MatterFabricScope` 1/2, `MatterReadAllowed` 1/2,
`IsTimedCommand` 3/3, `MatterKeepInstance` 1/0, `MatterSelfReportedAttributes` 2/1,
`MatterAcceptedCommands` 32/9, `MatterEvents` 19/6. Calls (`.<method>(`): `MatterRead` 1585,
`MatterWrite` 777, `MatterClusterID` 293, `MatterAttributes` 242.

## Ports without `ctx` in `contract` and `device` (E7 rule: blocks, does I/O, calls the host or persists)

`read-ports-ctx-inventory.md` (named in the brief) does not exist in the tree; this list replaces it for
`contract`/`device`.

| Method | Declared | Verdict |
| --- | --- | --- |
| `ClusterServer.MatterRead` | `matter.go:92` | ctx (B-O2): a kit server reads a host port; `FabricScopedReader` goes into it |
| `device.New`, the generated `device.New<Type>`, `device.FromSpec` | `device/device.go:173`, `device/fromspec.go` | ctx (#120): New reads every server through `MatterRead`, which calls host ports |
| `SwitchEventEmitter.Fire*` | `switchevents.go:25-34` | `error` (#150), no ctx: records an event, does not block |
| `SwitchPositionSink.Set*Position` | `switchevents.go:54-59` | already `error`; no ctx: stores a position and starts a debounce timer |
| `BLEConnection.Disconnect` | `ble.go:100` | ctx: tears a link down over the radio stack (BlueZ D-Bus) |
| `CommissioningSession.AdoptFabric` | `commissioning.go:30` | no ctx: marks the in-memory session (`bridge/receive_dispatch.go:1515`) |
| `ConfigurationVersionServer.IncreaseConfigurationVersion` | `commissioning.go:94` | module wiring; not a host port |
| `GeneralCommissioningServer.Set*` | `commissioning.go:82-86` | setters, no I/O |
| `FaultSource.MatterActiveFaults`, measurement-source getters, `EndpointSource.*` | `faults.go:37`, `matter.go:740-986`, `:21-31` | description getters, answer from memory |
| `EventEmitter.MatterEmitEvent` | `matter.go:1173` | records and returns (doc), no ctx |
| `Metrics.Counter`, `Gauge` | `metrics.go:24-26` | no ctx |
| `WiFi*`, `GATTPeripheral`, `GATTService`, `IdentifyHandler`, `FabricScopedState.MatterDropFabric` | `wifi.go`, `ble.go:33-58`, `identify.go:49-53`, `fabric.go:38` | already ctx |
