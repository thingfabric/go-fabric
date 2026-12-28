# Software map

Where each part of Matter is implemented in this module: first by subject,
then every package by its layer. Both parts are held to the tree by tests in
`script/archcheck`, so the map does not drift from the code.

- **Where is X** — a hand-written index from a subject (a protocol, a
  role, a cluster family) to the package, the entry symbol or file to start
  reading at, and its matter.js counterpart.
  `TestSoftwareMapTopics` resolves every package, symbol and file named in
  it and fails on a row that no longer does.
- **Packages by layer** — generated: every package of the repository, in
  the layer `script/archcheck/layers.json` gives it
  ([ADR 0026](../adr/0026-architecture-principles.md), principle 1), with
  the synopsis of its package doc, and the imports between the layers.
  `TestSoftwareMap` fails when a package is added, removed or moved between
  layers, or its package doc changes, until the block is regenerated:

  ```sh
  go test ./script/archcheck/ -run TestSoftwareMap$ -args -update-software-map
  ```

## Where is X

A package is named by its path in the repository (`cluster/core` is
`thingfabric.dev/go-fabric/cluster/core`). An entry `Type.Method` is a
method; an entry ending in `.go` is a file. Where a subject has a device
side and a controller side, each has its row. The matter.js counterpart is
a declaration line at the matter.js commit `parity/schema.json` records as
`matter.sourceCommit`; "none at pin" means a search of that commit found none.

<!-- BEGIN topic index: checked by script/archcheck TestSoftwareMapTopics -->
| Topic | Package | Entry | matter.js counterpart |
| --- | --- | --- | --- |
| TLV codec | `tlv` | `Encoder`, `Decoder` | `TlvCodec` (`packages/types/src/tlv/TlvCodec.ts:116`), `TlvSchema` (`packages/types/src/tlv/TlvSchema.ts:36`) |
| Interaction Model messages | `im` | `ReadRequest`, `WriteRequest`, `InvokeRequest`, `SubscribeRequest` | `TlvReadRequest` (`packages/types/src/protocol/messages/TlvReadRequest.ts:19`), `TlvWriteRequest` (`packages/types/src/protocol/messages/TlvWriteRequest.ts:16`), `TlvInvokeRequest` (`packages/types/src/protocol/messages/TlvInvokeRequest.ts:17`) |
| Interaction Model dispatch (path, ACL, privilege) | `endpoint` | `TopologyDispatcher`, `endpoint/dispatcher.go` | `ServerInteraction` (`packages/protocol/src/action/server/ServerInteraction.ts:33`), `AccessControl` (`packages/protocol/src/action/server/AccessControl.ts:92`), `ProtocolService` (`packages/node/src/node/integration/ProtocolService.ts:91`) |
| Interaction Model client (controller) | `client/interaction` | `Interaction`, `Interaction.Subscribe` | `ClientInteraction` (`packages/protocol/src/action/client/ClientInteraction.ts:240`), `InteractionClientMessenger` (`packages/protocol/src/interaction/InteractionMessenger.ts:1151`) |
| PASE: SPAKE2+ and its messages | `secure/spake2` | `Verifier`, `Prover`, `PBKDF` | `Spake2p` (`packages/general/src/crypto/Spake2p.ts:34`), `PbkdfParameters` (`packages/general/src/crypto/Spake2p.ts:29`), `TlvPasePake1` (`packages/protocol/src/session/pase/PaseMessages.ts:104`) |
| PASE responder (device side) | `bridge` | `NewPaseAdapter`, `bridge/pase_provider.go` | `PaseServer` (`packages/protocol/src/session/pase/PaseServer.ts:37`) |
| PASE initiator (controller) | `client/handshake` | `PASE` | `PaseClient` (`packages/protocol/src/session/pase/PaseClient.ts:43`) |
| CASE: the Sigma handshake | `secure/sigma` | `Responder`, `Initiator`, `Sigma2Resume` | `CaseServer` (`packages/protocol/src/session/case/CaseServer.ts:50`), `CaseClient` (`packages/protocol/src/session/case/CaseClient.ts:47`), `TlvCaseSigma2Resume` (`packages/protocol/src/session/case/CaseMessages.ts:51`) |
| CASE sessions | `secure/operational` | `Manager` | `SessionManager` (`packages/protocol/src/session/SessionManager.ts:263`), `SessionManager.getNextAvailableSessionId` (`packages/protocol/src/session/SessionManager.ts:635`) |
| CASE initiator (controller) | `client/handshake` | `CASE`, `CASEServer` | `CaseClient` (`packages/protocol/src/session/case/CaseClient.ts:47`), `CaseServer` (`packages/protocol/src/session/case/CaseServer.ts:50`) |
| Secure channel (session encryption) | `secure/channel` | `Session` | `NodeSession` (`packages/protocol/src/session/NodeSession.ts:57`), `SecureSession` (`packages/protocol/src/session/SecureSession.ts:20`) |
| MRP | `transport/mrp` | `AckTracker`, `BackoffDuration`, `Window` | `MRP` (`packages/protocol/src/protocol/MRP.ts:11`), `MessageExchange` (`packages/protocol/src/protocol/MessageExchange.ts:217`), `MessageReceptionState` (`packages/protocol/src/protocol/MessageReceptionState.ts:18`) |
| Exchanges and MRP (controller) | `client/exchange` | `Manager` | `ExchangeManager` (`packages/protocol/src/protocol/ExchangeManager.ts:90`), `MessageExchange` (`packages/protocol/src/protocol/MessageExchange.ts:217`) |
| UDP transport | `transport/udp` | `Listener` | `UdpTransport` (`packages/general/src/net/udp/UdpTransport.ts:15`), `UdpSocket` (`packages/general/src/net/udp/UdpSocket.ts:61`), `NodeJsUdpSocket` (`packages/nodejs/src/net/NodeJsUdpSocket.ts:85`) |
| Subscriptions (device side) | `im/subscription` | `Manager`, `NewManager`, `Subscription` | `ServerSubscription` (`packages/node/src/node/server/ServerSubscription.ts:129`), `SubscriptionsServer` (`packages/node/src/behavior/system/subscriptions/SubscriptionsServer.ts:47`), `InteractionServer.handleSubscribeRequest` (`packages/node/src/node/server/InteractionServer.ts:613`) |
| Subscriptions (controller) | `client/interaction` | `Interaction.Subscribe` | `ClientSubscriptions` (`packages/protocol/src/action/client/subscription/ClientSubscriptions.ts:34`), `SustainedSubscription` (`packages/protocol/src/action/client/subscription/SustainedSubscription.ts:58`), `PeerSubscription` (`packages/protocol/src/action/client/subscription/PeerSubscription.ts:16`) |
| ACL: the AccessControl cluster | `cluster/core` | `AccessControl`, `NewAccessControl` | `AccessControlServer` (`packages/node/src/behaviors/access-control/AccessControlServer.ts:51`) |
| ACL: the check on every request | `endpoint` | `TopologyDispatcher.CheckACL`, `ACLLister` | `FabricAccessControl` (`packages/protocol/src/interaction/FabricAccessControl.ts:69`), `authorityAt` (`packages/node/src/behavior/context/server/RemoteActorContext.ts:219`) |
| Fail-safe | `cluster/core` | `FailSafeContext`, `GeneralCommissioning`, `cluster/core/failsafe_context.go` | `FailsafeContext` (`packages/protocol/src/common/FailsafeContext.ts:39`), `FailsafeTimer` (`packages/protocol/src/common/FailsafeTimer.ts:19`), `GeneralCommissioningServer.armFailSafe` (`packages/node/src/behaviors/general-commissioning/GeneralCommissioningServer.ts:135`) |
| Commissioning window (device side) | `bridge` | `NewCommissioningWindow`, `bridge/commissioning_window.go` | `DeviceCommissioner` (`packages/protocol/src/protocol/DeviceCommissioner.ts:70`), `AdministratorCommissioningServer` (`packages/node/src/behaviors/administrator-commissioning/AdministratorCommissioningServer.ts:61`) |
| OTA provider (cluster server) | `cluster/core` | `OTAProvider`, `NewOTAProvider` | `OtaSoftwareUpdateProviderServer` (`packages/node/src/behaviors/ota-software-update-provider/OtaSoftwareUpdateProviderServer.ts:75`) |
| OTA provider (controller's update manager) | `controller/softwareupdate` | `Images`, `UpdateEvent` | `SoftwareUpdateManager` (`packages/node/src/behavior/system/software-update/SoftwareUpdateManager.ts:239`), `OtaAnnouncements` (`packages/node/src/behavior/system/software-update/OtaAnnouncements.ts:22`), `DclOtaUpdateService` (`packages/protocol/src/dcl/DclOtaUpdateService.ts:85`) |
| OTA requestor | `cluster/core` | `OTASoftwareUpdateRequestor`, `NewOTASoftwareUpdateRequestor` | `OtaSoftwareUpdateRequestorServer` (`packages/node/src/behaviors/ota-software-update-requestor/OtaSoftwareUpdateRequestorServer.ts:167`) |
| OTA image transfer (BDX) | `bdx` | `Messenger` | `BdxMessenger` (`packages/protocol/src/bdx/BdxMessenger.ts:41`), `BdxSession` (`packages/protocol/src/bdx/BdxSession.ts:35`), `BdxProtocol` (`packages/protocol/src/bdx/BdxProtocol.ts:48`) |
| BLE (device side): the host port | `contract` | `GATTPeripheral`, `BLEConnection` | `BlePeripheralInterface` (`packages/protocol/src/ble/Ble.ts:39`), `Ble` (`packages/protocol/src/ble/Ble.ts:33`), `BleChannel` (`packages/protocol/src/ble/Ble.ts:44`) |
| BLE (device side): serving the GATT service | `bridge` | `Bridge.StartBLE`, `bridge/ble.go` | `BlenoBleServer` (`packages/nodejs-ble/src/BlenoBleServer.ts:147`), `BlenoPeripheralInterface` (`packages/nodejs-ble/src/BlenoPeripheralInterface.ts:18`), `BleAdvertiser` (`packages/protocol/src/advertisement/ble/BleAdvertiser.ts:17`) |
| BLE transport protocol (BTP) | `transport/btp` | `Accept`, `Conn` | `BtpSessionHandler` (`packages/protocol/src/ble/BtpSessionHandler.ts:31`), `BtpCodec` (`packages/protocol/src/codec/BtpCodec.ts:71`) |
| BLE (commissioner) | `controller/ble` | `Scanner`, `Central`, `Transport` | `BleScanner` (`packages/protocol/src/common/BleScanner.ts:124`), `NobleBleCentralInterface` (`packages/nodejs-ble/src/NobleBleChannel.ts:91`), `NobleBleChannel` (`packages/nodejs-ble/src/NobleBleChannel.ts:672`) |
| Groups: keys and group messaging | `groups` | `Manager`, `OperationalKey` | `Groups` (`packages/protocol/src/groups/Groups.ts:19`), `KeySets` (`packages/protocol/src/groups/KeySets.ts:13`), `GroupSession` (`packages/protocol/src/session/GroupSession.ts:114`) |
| Groups: the cluster servers | `cluster/core` | `Groups`, `GroupKeyManagement`, `Groupcast` | `GroupsServer` (`packages/node/src/behaviors/groups/GroupsServer.ts:58`), `GroupKeyManagementServer` (`packages/node/src/behaviors/group-key-management/GroupKeyManagementServer.ts:211`), `GroupcastServer` (`packages/node/src/behaviors/groupcast/GroupcastServer.ts:156`) |
| DNS-SD (device side) | `mdns` | `Responder`, `Advertiser` | `MdnsServer` (`packages/protocol/src/mdns/MdnsServer.ts:51`), `MdnsAdvertiser` (`packages/protocol/src/advertisement/mdns/MdnsAdvertiser.ts:32`) |
| DNS-SD (controller) | `client/discovery` | `Discovery` | `DnssdNames` (`packages/general/src/net/dns-sd/DnssdNames.ts:34`), `DnssdSolicitor` (`packages/general/src/net/dns-sd/DnssdSolicitor.ts:24`), `CommissionableMdnsScanner` (`packages/protocol/src/mdns/CommissionableMdnsScanner.ts:76`) |
| Cluster servers: the contract | `contract` | `ClusterServer` | `ClusterBehavior` (`packages/node/src/behavior/cluster/ClusterBehavior.ts:38`), `Behavior` (`packages/node/src/behavior/Behavior.ts:57`) |
| Cluster servers: the system set | `cluster/core` | `cluster/core/general_commissioning.go`, `NewOperationalCredentials` | `GeneralCommissioningServer` (`packages/node/src/behaviors/general-commissioning/GeneralCommissioningServer.ts:32`), `OperationalCredentialsServer` (`packages/node/src/behaviors/operational-credentials/OperationalCredentialsServer.ts:82`) |
| Cluster servers: the generated runtime | `cluster/specserver` | `Server`, `New` | `ValidatedElements` (`packages/node/src/behavior/cluster/ValidatedElements.ts:60`), `ValueValidator` (`packages/node/src/behavior/state/validation/ValueValidator.ts:56`), `ClusterBehavior` (`packages/node/src/behavior/cluster/ClusterBehavior.ts:38`) |
| Persistence (device side) | `store` | `Port`, `Store` | `ServerNodeStore` (`packages/node/src/storage/server/ServerNodeStore.ts:36`), `StorageService` (`packages/general/src/storage/StorageService.ts:37`) |
| Persistence of endpoints | `endpoint/sqlitestore` | `Store` | `ServerEndpointStores.assignNumber` (`packages/node/src/storage/server/ServerEndpointStores.ts:109`) |
| Persistence (controller) | `controller/client/sqlstore` | `Store` | `ClientNodeStores` (`packages/node/src/storage/client/ClientNodeStores.ts:28`), `ClientNodeStore` (`packages/node/src/storage/client/ClientNodeStore.ts:22`), `ClientEndpointStore` (`packages/node/src/storage/client/ClientEndpointStore.ts:14`) |
| Diagnostics: the report | `diagreport` | `Report`, `Diagnosis` | none at pin (searched exported declarations named `*DiagnosticReport*`, `*Diagnosis*`, `*PairingReport*`, `*ReachabilityReport*` across `packages/`) |
| Diagnostics: the event trace | `diagevent` | `Ring`, `Event` | none at pin (searched exported declarations named `*EventTrace*`, `*TraceRing*`, `*RingBuffer*`, `*EventRing*` across `packages/`) |
| Diagnostics (node facade) | `node` | `Node.DiagnoseCommand`, `Node.DiagnosticReports` | none at pin (searched as for the report) |
| Controller role | `controller` | `New`, `Controller.Pair`, `ByCode`, `ByPasscode`, `Discovered`, `Controller.SoftwareUpdates` | `ControllerBehavior` (`packages/node/src/behavior/system/controller/ControllerBehavior.ts:50`), `ClientNode` (`packages/node/src/node/ClientNode.ts:59`), `Peers` (`packages/node/src/node/client/Peers.ts:99`) |
| Links: a Binding and its grant (controller) | `controller/link` | `PlanLinks`, `Evaluate`, `Operator.Apply` | none at pin (a search of `packages/*/src`, `packages/nodejs-shell` and `packages/examples` for code writing Binding and ACL together found none) |
| Commissioner | `controller/commissioner` | `Commissioner` | `ControllerCommissioner` (`packages/protocol/src/peer/ControllerCommissioner.ts:242`), `ControllerCommissioningFlow` (`packages/protocol/src/peer/ControllerCommissioningFlow.ts:334`) |
| Peers of a controller | `client/peer` | `Set` | `PeerSet` (`packages/protocol/src/peer/PeerSet.ts:56`), `Peer` (`packages/protocol/src/peer/Peer.ts:64`) |
| Time given to nodes (controller) | `controller/timesync` | `Push`, `PlanOf` | none at pin: commissioning step 8.2 is a stub (`packages/protocol/src/peer/ControllerCommissioningFlow.ts:1306`) |
| Time given to nodes: the controller's service | `controller` | `TimeConfig`, `Time.Sync`, `controller/time.go` | none at pin (searched `packages/protocol/src` and `packages/node/src` for a caller of `setUtcTime`) |
| Attributes read again on a schedule (controller) | `controller/refresh` | `New`, `Rule`, `ThreadTables`, `ChangesOmitted` | none at pin (searched `packages/node/src/node/client`, `packages/node/src/behavior/system` and `packages/protocol/src/peer` for a periodic timer that reads attributes) |
| Bridge composition | `bridge` | `New`, `Bridge.Start`, `bridge/bridge.go` | `ServerNetworkRuntime` (`packages/node/src/behavior/system/network/ServerNetworkRuntime.ts:68`) |
| Endpoint assembly | `endpoint` | `Assembler` | `AggregatorEndpointDefinition` (`packages/node/src/endpoints/aggregator.ts:122`), `BridgedNodeEndpointDefinition` (`packages/node/src/endpoints/bridged-node.ts:134`), `Endpoint` (`packages/node/src/endpoint/Endpoint.ts:65`) |
| Device layer | `device` | `New`, `Device` | `MutableEndpoint` (`packages/node/src/endpoint/type/MutableEndpoint.ts:50`), `OnOffLightDeviceDefinition` (`packages/node/src/devices/on-off-light.ts:120`) |
| Node facade | `node` | `New`, `Config`, `Node.Start` | `ServerNode` (`packages/node/src/node/ServerNode.ts:63`), `Node` (`packages/node/src/node/Node.ts:43`) |
<!-- END topic index -->

## Packages by layer

A layer may import only its own layer and the ones below it
(`script/archcheck`, `make archcheck`). The list covers every package the
layering guard loads: the root module's packages — public, `internal/`,
`examples/` and the `script/` guards and generators — and the nested
modules (`ble/bluez`, `ble/esphome`, `wifi/wpasupplicant`,
`examples/ble-wifi-light`), which are released on their own and marked
with their module. A package's synopsis is the first sentence of its
package doc; a package of test files only (the `script/` guards) takes it
from its test files.

<!-- BEGIN GENERATED by script/archcheck TestSoftwareMap; do not edit -->

### Layers and their imports

An arrow from layer A to layer B: packages of A import packages of B; the number counts the package-to-package imports. A dotted arrow points up, against the layer order: an exception `layers.json` names with its reason.

```mermaid
flowchart TD
  L8["support (68)"]
  L7["facade (3)"]
  L6["roles (30)"]
  L5["endpoints (6)"]
  L4["servers (64)"]
  L3["model-and-protocol (173)"]
  L2["security-and-storage (23)"]
  L1["transport (9)"]
  L0["foundation (34)"]
  L8 -->|7| L7
  L8 -->|36| L6
  L8 -->|10| L5
  L8 -->|12| L4
  L8 -->|189| L3
  L8 -->|17| L2
  L8 -->|17| L1
  L8 -->|38| L0
  L7 -->|4| L6
  L7 -->|4| L5
  L7 -->|8| L4
  L7 -->|60| L3
  L7 -->|13| L2
  L7 -->|6| L1
  L7 -->|14| L0
  L6 -->|6| L5
  L6 -->|12| L4
  L6 -->|276| L3
  L6 -->|40| L2
  L6 -->|22| L1
  L6 -->|95| L0
  L5 -->|33| L4
  L5 -->|155| L3
  L5 -->|1| L1
  L5 -->|17| L0
  L4 -->|321| L3
  L4 -->|14| L2
  L4 -->|198| L0
  L3 -->|26| L2
  L3 -->|13| L1
  L3 -->|485| L0
  L2 -->|5| L1
  L2 -->|40| L0
  L1 -->|15| L0
```

### support

68 packages.

| Package | Synopsis |
| --- | --- |
| `.` | Package fabric is Matter in pure Go: the device and bridge side and a full commissioner/controller, as an embeddable library. |
| `ble/bluez` (module `ble/bluez`) | Package bluez is the BlueZ platform of both BLE roles over the D-Bus system bus, without cgo (ADR 0024 decision 3): the commissioner's \[ble.Central\] and its \[ble.Connection\]s (\[Central\], from \[NewCentral\]), and the node's contract.GATTPeripheral (\[Peripheral\], from \[NewPeripheral\]). |
| `ble/bluez/cmd/reference-controller` (module `ble/bluez`) | Command reference-controller is the reference controller with BLE over BlueZ: examples/reference-controller's command line, plus pair --ble. |
| `ble/esphome` (module `ble/esphome`) | Package esphome is a platform of the commissioner's BLE seam that needs no Bluetooth adapter: a \[ble.Central\] whose radios are ESPHome Bluetooth proxies, reached over the ESPHome native API on TCP. |
| `ble/esphome/cmd/reference-controller` (module `ble/esphome`) | Command reference-controller is the reference controller with BLE through ESPHome Bluetooth proxies: examples/reference-controller's command line, plus pair --bluetooth-proxy host\[:port\]\[,key\] (repeatable) and --bluetooth-proxy-discover with --bluetooth-proxy-key name=key (repeatable) and --bluetooth-proxy-allow-plaintext. |
| `ble/esphome/esphometest` (module `ble/esphome`) | Package esphometest is an in-process ESPHome Bluetooth proxy for tests: the native API over a TCP listener, plaintext or with Noise when a key is set, in front of controller/ble/bletest's peripherals. |
| `ble/esphome/internal/wire` (module `ble/esphome`) | Package wire is the ESPHome native API as far as a Bluetooth proxy client needs it: the protobuf messages, hand-written, the plaintext framing and the Noise framing. |
| `bridge/bridgetest` | Package bridgetest provides the affordances a test outside package bridge needs to put a \[bridge.Bridge\] into a chosen state without sending anything over the wire — and, in \[Commissioner\], the controller a test needs to reach that state over the wire instead: a commissioner that commissions a device onto a fabric of its own and then reads, writes, invokes and subscribes over CASE. |
| `cluster/spec/spectest` | Package spectest holds the parity assertions every generated cluster definition, and every server built on one, is checked with: the definition against the matter.js snapshot it was generated from (\[CheckDefinition\]), a server's lists, globals, privileges and read-only writes against the definition's conformance (\[CheckServer\]), and the TLV round trip of generated payloads (\[RoundTrip\] & co). |
| `conformance` | Package conformance houses the Matter conformance suite for go-fabric — golden-vector regression tests and load tests. |
| `controller/ble/bletest` | Package bletest is an in-memory BLE stack for tests: a \[Central\] that implements ble.Central and the \[Peripheral\]s it reaches, each a GATT server of the Matter service whose BTP side is a transport/btp peripheral session. |
| `endpoint/endpointtest` | Package endpointtest provides the endpoint-level scaffolding a test needs to stand a bridge up: an in-memory \[endpoint.Store\] and a snapshotter over an empty fleet — \[AssertDeviceTypeConformance\], which holds a host's assembled topology to its device types, \[AssertClusterServerContract\], which holds a host's cluster server to the read contract, and \[RunStore\], which holds an \[endpoint.Store\] to its contract. |
| `examples` | Package examples\_test holds the guard of the three small examples: they teach the facade, so they import nothing below it. |
| `examples/ble-wifi-light` (module `examples/ble-wifi-light`) | Command ble-wifi-light is a Matter node on Linux that is commissioned over Bluetooth LE and joins the Wi-Fi network its commissioner provisions: one on/off light under the node's Aggregator, its state in one SQLite file. |
| `examples/host-view` | Command host-view is a Matter bridge as a host sees go-fabric: two devices declared once, a node, the changes a controller makes told apart from the host's own. |
| `examples/quickstart-controller` | Command quickstart-controller is the smallest Matter controller on go-fabric: it keeps one fabric in a SQLite file, pairs a node by its QR or manual code, reads its NodeLabel, toggles its endpoint 1 OnOff and prints the OnOff reports of a subscription until Ctrl-C. docs/getting-started/controller.md walks through it; the reference controller (examples/reference-controller) is the complete tool. |
| `examples/quickstart-device` | Command quickstart-device is the smallest Matter bridge on go-fabric: one on/off light under the node's Aggregator, its state in one SQLite file, advertised over DNS-SD. |
| `examples/reference-bridge` | Command reference-bridge is a runnable Matter bridge assembled from go-fabric's public API. |
| `examples/reference-controller` | Command reference-controller is the module's controller role as a command-line tool (package cli beside this file), built without BLE: pair --ble answers that this build has none. |
| `examples/reference-controller/cli` | Package cli is the reference controller's command line: the module's controller role as a tool that pairs Matter nodes over IP or BLE, reads, writes, invokes and subscribes, creates groups and bindings and serves an OTA image. |
| `fabrictest` | Package fabrictest runs Matter devices and controllers of this module in one test process, on an in-memory network and one test clock, so a test commissions a device and talks to it over the wire with no chip-tool, no radio and no socket. |
| `internal/changetest` | Package changetest is test support for one rule of the cluster servers: a value set to what it is is no change. |
| `internal/chipdm` | Package chipdm cross-checks the matter.js schema snapshot (parity/schema.json) against connectedhomeip's spec-derived data model (data\_model/&lt;version&gt;/clusters/\*.xml, device\_types/\*.xml) — the model the CSA's Python certification cases judge a device against. |
| `internal/chiptool` | Package chiptool is this module's real-controller guard: it drives the CSA reference commissioner (chip-tool) and the CSA certification test harness (the YAML runner and the Python TC\_\* cases) against the reference daemon in examples/reference-bridge. |
| `internal/failsafetest` | Package failsafetest is test support for the fail-safe role of the root's GeneralCommissioning server (\[core.FailSafeContext\]): a role whose hooks a test sets, and the servers built with it. |
| `internal/paritytest` | Package paritytest is the shared support of the cluster packages' \*\_parity\_matterjs\_test.go files: the cluster entries of parity/schema.json, the matter.js HEAD pin, and one evaluator for the matter.js conformance expressions those tests check a server's attribute, command and event lists against. |
| `internal/storeimage` | Package storeimage is test support: databases that begin with their schema. |
| `internal/tracing/tracetest` | Package tracetest is a test's \[contract.Tracer\]: a \[Recorder\] that keeps every span with its parent, links, attributes, events and outcome, and fails the test on anything the port forbids — a span name, an event name or an attribute key outside contract's named sets, a span ended twice, an attribute after the end, a nil failure. |
| `script/aheadcheck` | Package main implements the Ahead-of-matter.js marker check (issue #274, \`make ahead-check\`). |
| `script/apidiff` | Command apidiff is the API-break guard (ADR 0025 principle 9): it compares the public packages of the module with the last release tag and prints the incompatible changes; with -check it fails when one of them is not named under \[Unreleased\] in CHANGELOG.md — in its Changed, Removed or Deprecated section — the README's rule "a break that is not in the changelog does not ship". |
| `script/archcheck` | Package archcheck holds the module's layering as a test. |
| `script/assertcheck` | Package assertcheck guards the syntactic part of one rule (a public port's capability is part of its contract, not found by a type assertion that a wrapper silently loses; ADR 0026 principle 11). |
| `script/citecheck` | Package main implements the matter.js citation guard (\`make cite-check\`). |
| `script/closecheck` | Package closecheck guards the part of ADR 0026 principle 5 a syntax tree can see beyond script/quiescecheck: a type that starts goroutines and has a Close takes a context in it, so its owner bounds the wait for that work (ADR 0036 decision 4). |
| `script/clustergen` | Command clustergen generates cluster definitions from the resolved layer of parity/schema.json (the matter.js model extract): one package per cluster under cluster/spec/, holding the cluster's ids, typed enums, bitmaps and structs with their TLV codecs, the command and event payloads, the spec.Cluster definition the cluster/spec runtime works from, and a generated test that holds the definition against the snapshot and round-trips every codec. |
| `script/coverfloor` | Package main implements the per-package statement-coverage floor for go-fabric. |
| `script/customsnapshot` | Command customsnapshot writes parity/custom.json, the snapshot of the cluster definitions the module ships for clusters outside the Matter model (cluster/custom), and schema/custom\_provenance\_gen.go with its digest. |
| `script/dclsnapshot` | Command dclsnapshot refreshes controller/dcl/snapshot/data from the CSA Distributed Compliance Ledger: \`make update-dcl-snapshot\`. |
| `script/devicegen` | Command devicegen generates the device layer's device types from the resolved layer of parity/schema.json (the matter.js model extract): one file per device type in scope under device/, holding the type's id and revision, its \[device.Type\] with the cluster requirements matter.js's generator derives, a constructor and the typed accessors of its default servers — plus device/types\_gen.go, the registry of every generated type, device/types\_gen\_test.go, which calls every constructor and accessor, device/doc\_gen.go, the package doc with the lists of typed cluster packages and device types, docs/reference/device-types.md, the requirement tables of every type (docs.go). |
| `script/docscheck` | Package docscheck holds the guards of the developer documentation that a reader on GitHub, on the published site and in \`go doc\` relies on: the programs a page walks through are shown inline and equal the files the build compiles, and every in-repository file:line citation resolves. |
| `script/errprefix` | Package errprefix guards the error-text convention of ADR 0026 principle 11: an error built with errors.New or fmt.Errorf from a string literal starts with "&lt;prefix&gt;:" where prefix is the name of the package the file belongs to (or of its directory), so a message read in a log names the layer it came from. |
| `script/fabricscopecheck` | Package fabricscopecheck guards two rules of fabric-scoped data: the removal of a fabric's state, and its scoping on a read. |
| `script/fixtures` | Command fixtures takes the fixtures a CI run rewrote into the working tree (\`make chiptool-fixtures-apply\`). |
| `script/headercheck` | Package main keeps the copyright line of the module's files: the module's own, followed by the projects the file has portions of (matter.js, connectedhomeip, matterjs-server). |
| `script/headercheck/fileheader` | Package fileheader states the two lines every source file of the module opens with, and decides from what a file says which copyright line it carries: the module's own, or the module's own followed by the projects the file has portions of. |
| `script/headercheck/structure` | Package structure measures how much of the structure of a source file a Go file has: which of its functions it holds. |
| `script/levelgen` | Command levelgen generates the specification-level table from parity/levels/\*.json: schema/levels\_gen.go, then the generated block of docs/reference/spec-levels.md. |
| `script/levelgen/leveltable` | Package leveltable reads the specification level files (parity/levels/&lt;level&gt;.json, extracted from matter.js's release tags by script/extract-levels-from-matter-js.ts) and renders what is generated from them: schema/levels\_gen.go and the generated block of docs/reference/spec-levels.md. |
| `script/loggercheck` | Package loggercheck guards the passing half of ADR 0026 principle 9: a component that holds a logger hands it to what it builds. |
| `script/mutate` | Package main is a mutation sampler: it measures whether the tests notice a small, deliberate change to a production file. |
| `script/profilegen` | Command profilegen generates the controller profiles from the evidence register notes/parity/controller\_profiles.md: surface/profiles\_gen.go. |
| `script/quiescecheck` | Package quiescecheck guards that a cluster server type which runs timers can stop them (per receiver type). |
| `script/reachability` | Package main implements the exported-API reachability analyzer for go-fabric. |
| `script/refusalcheck` | Package refusalcheck guards how a test asserts that a cluster server refuses a write or a command: by the status it answers, not by "some error". |
| `script/requiredchecks` | Package requiredchecks holds the workflows' job list against the list of status checks a pull request needs before it merges, so a guard job cannot be added without a decision about it. |
| `script/schemaconst` | Package schemaconst reads the named constants of package schema from its source, so the generators that state a snapshot value as one of them (script/generate\_matter\_schema.go, script/devicegen, script/clustergen) keep no table of their own: the constants in schema are the one list, and a snapshot value none of them carries fails the generation. |
| `script/slogcheck` | Package slogcheck guards the injected-logger half of ADR 0026 principle 9: every component takes a \*slog.Logger, and slog.Default() is only the default of one left nil. |
| `script/slogkeys` | Package slogkeys guards the attribute-key convention of ADR 0026 principle 9 (docs/guides/observability.md): a log attribute built with slog.&lt;Type&gt;("&lt;key&gt;", …) uses a key of the table below, \`err\` is always slog.Any (the error value, not its text), and one call states a key once. |
| `script/sqlitedsn` | Package sqlitedsn guards the one way a SQLite \`file:\` URI is built in this module: by store.OpenSQLite (store/sqlite.go), which assembles it with net/url. |
| `script/statuscheck` | Package statuscheck guards ADR 0026 principle 8: a server spells its wire status through cluster/spec's one typed status error, and wraps the error it reports with %w. |
| `script/surfacecheck` | Command surfacecheck regenerates the surface snapshot: what a controller sees of the reference daemon (examples/reference-bridge), composed with its default flags and the zero-value surface policies (ADR 0030). |
| `script/testparity` | Package main is the matter.js test-porting register: which of matter.js's test files at the schema pin this module has ported to Go tests, which it has in part, which are still to do, and which it leaves out on purpose. |
| `script/testquality` | Package testquality guards two habits that let a test pass without testing anything. |
| `store/storetest` | Package storetest is the contract test of the persistence port \[store.Port\]. |
| `surface/surfacetest` | Package surfacetest has the policies the tests of a surface policy chain use: one that removes, one that refuses and one that keeps the elements it matches. |
| `thread/otbr` | Package otbr reaches an OpenThread Border Router (ot-br-posix) over its REST API and adapts it to the Thread Border Router port of the cluster servers (cluster/threadbr BorderRouter, ADR 0027 decision 4). |
| `thread/otbr/otbrtest` | Package otbrtest is an OpenThread Border Router's REST surface in process, for the tests of thread/otbr and of the Thread Border Router servers on it: an httptest server that answers the endpoints thread/otbr reads and writes, after the recorded responses of matter.js packages/thread-br-client/test/fixtures/otbr-rest/ at 2fc8945be (fixtures.go) and the routing mock of OtbrRestClientTest.ts (MockOtbrServer, :51-94), with the behaviour of an ot-br-posix agent the writes need: a Thread interface that attaches after an enable, a 409 for a dataset replaced or deleted while it is up. |
| `wifi/wpasupplicant` (module `wifi/wpasupplicant`) | Package wpasupplicant is a node's Wi-Fi driver on Linux: a contract.WiFiDriver (\[Driver\]) over wpa\_supplicant's D-Bus interface (fi.w1.wpa\_supplicant1 on the system bus), without cgo. |

### facade

3 packages.

| Package | Synopsis |
| --- | --- |
| `node` | Package node is the facade over the bridge's bring-up: one \[Config\], one \[New\], \[Node.Start\] / \[Node.Stop\] / \[Node.Run\], and an \[Aggregator\] the host adds its bridged endpoints to (ADR 0018 decision 5). |
| `node/metrics/expvar` | Package expvarmetrics implements the node's metrics port (\[contract.Metrics\], node.Config.Metrics) on the standard library's expvar, so a daemon that serves net/http's /debug/vars (expvar's handler) shows the named set without code of its own and without a dependency beyond the standard library (ADR 0025 principle 12). |
| `node/tracing/logtrace` | Package logtrace implements the node's tracing port (\[contract.Tracer\], node.Config.Tracer) on the standard library's log/slog: each span ends as one record carrying its name, kind, duration, parent and attributes, each span event is a record of its own. |

### roles

30 packages.

| Package | Synopsis |
| --- | --- |
| `bridge` | Package bridge orchestrates the Matter bridge runtime: endpoint topology assembly, IM dispatcher wiring, UDP listener, and mDNS advertisement. |
| `controller` | Package controller is the controller role's composition root: one call, \[New\], builds what a controller program otherwise wires from nine packages — the database schemas, the certificate authority, our fabric, the UDP socket and its exchanges, the DNS-SD browser, the peers, the client subscriptions, the commissioner and the registry of client nodes — in the order the reference controller builds them, and \[Controller.Close\] tears them down in reverse. |
| `controller/attestation` | Package attestation is the commissioner's device attestation check, with the behaviour of matter.js packages/protocol/src/certificate/DeviceAttestationValidator.ts (DeviceAttestationValidator.validate, :283-293, and the validateCollecting it wraps, :295-694) at effbe2151, ADR 0020 stage 2, with a static trust store (\[PAAStore\], \[StaticStore\], \[TestStore\]) where matter.js consults its DclCertificateService. |
| `controller/ble` | Package ble is the commissioner's seam to Bluetooth LE (ADR 0024, decision 2): the interfaces a platform BLE stack implements (\[Central\], \[Connection\]), the scanner that turns Matter advertisements into commissionable devices (\[Scanner\]) and the commissioning channel that runs PASE over a BTP session to one peripheral (\[Dial\], \[Channel\]). |
| `controller/ca` | Package ca is the controller's certificate authority: the root of trust of a fabric the controller owns (its RCAC, optionally an ICAC), which issues the controller's own NOC and the NOC of every node it commissions. |
| `controller/ca/keyfile` | Package keyfile keeps a P-256 key in a passphrase-encrypted file and signs with it as a crypto.Signer — the alternative to the SQLite record for \[ca.Config.RootSigner\], \[ca.Config.ICACSigner\] and commissioner.FabricConfig.OperationalSigner. |
| `controller/camera` | Package camera is the controller side of Matter camera streaming: how the controller picks, allocates, reuses and frees a camera's streams and keeps the WebRTC sessions it opens on them. |
| `controller/camera/cameratest` | Package cameratest is a test camera for a host's in-process tests of controller/camera: a \[Camera\] device to bridge into a fabrictest site, and the scripted \[Port\] it serves its WebRTC transport and its streams on. |
| `controller/client` | Package client is the controller's image of a remote node (ADR 0020, stage 4, first half): what the node reports, kept as endpoints and clusters, cached and persisted, and kept live by one sustained subscription. |
| `controller/client/sqlstore` | Package sqlstore is a durable \[client.Store\] on SQLite (ADR 0020, stage 4): the images, settings and commissioning records of a controller's client nodes: the images in the tables matter\_client\_values and matter\_client\_versions, the nodes' own entries in matter\_client\_entries. |
| `controller/commissioner` | Package commissioner commissions Matter nodes onto a fabric the controller owns (ADR 0020, stage 2), with the behaviour of matter.js packages/protocol/src/peer/ControllerCommissioner.ts, CommissioningConnection.ts and ControllerCommissioningFlow.ts at 0ceb202d, for nodes on an IP network and, over \[Options\].Channel, over BLE (ADR 0024). |
| `controller/dcl` | Package dcl is the controller's use of the CSA Distributed Compliance Ledger, with the behaviour of matter.js packages/protocol/src/dcl/ at 0ceb202d (ADR 0020 stage 6) — \[CertificateStore\] the parts of DclCertificateService.ts the attestation check consults (the PAA and CD signer trust store, refreshed daily, and the CRL revocation check of Matter Core §6.2.4.1). |
| `controller/dcl/snapshot` | Package snapshot is the controller's offline DCL trust set: the production PAAs and Certification Declaration signers of the CSA Distributed Compliance Ledger as DER files with a SOURCE manifest, embedded from data/ and refreshed by \`make update-dcl-snapshot\` — a review step like the schema refresh, never automatic. |
| `controller/internal/clientseam` | Package clientseam carries the one-way seam through which the tests of the controller's other packages load a client node as a store holds it, without the registry a node otherwise exists only in (go-fabric#169). |
| `controller/internal/nodecycle` | Package nodecycle runs a piece of work on every registered node over and over: node after node with a pause between two, so that a cycle does not reach a mesh as a burst, and long-idle-time nodes beside it, because one of them can hold an interaction for hours. |
| `controller/internal/timekeeper` | Package timekeeper decides when a controller gives its nodes the time: once after the start, then daily and after a change of the zone's offset, when a node connects and when it reports that it has none. |
| `controller/internal/updates` | Package updates is the controller's software-update manager: the consents, the update queue, the announcements and the OTA provider's update attempts. |
| `controller/internal/updateseam` | Package updateseam carries the one-way seam through which the update manager, controller/internal/updates, reaches the unexported helpers of the value package it serves, controller/softwareupdate: the period of a check policy, the check of a policy, and the stored images applicable to a node. |
| `controller/link` | Package link is the controller's link operation: a unicast Binding on a source endpoint together with the Operate grant on the target node that lets the bound client reach it, planned, checked and removed as one operation (go-fabric#834). |
| `controller/refresh` | Package refresh reads attributes again that a subscription does not keep current. |
| `controller/softwareupdate` | Package softwareupdate is the controller's OTA push: matter.js's SoftwareUpdateManager and OtaAnnouncements (packages/node/src/behavior/system/software-update/ at 2fc8945be) and the storage half of its DclOtaUpdateService (packages/protocol/src/dcl/DclOtaUpdateService.ts). |
| `controller/timesync` | Package timesync gives a node the time: the commands SetUTCTime, SetTimeZone and SetDSTOffset of its TimeSynchronization cluster, in the order and under the conditions matterjs-server sends them (\[Push\]), and the split of a time zone into what the last two carry (\[PlanOf\]). |
| `controller/topology` | Package topology is the network graph of the controller's commissioned nodes, with the behaviour of matterjs-server's NetworkTopologyService at 9df552b (github.com/matter-js/matterjs-server, packages/ws-controller/src/controller/NetworkTopologyService.ts) and the derivation it shares with its dashboard (packages/ws-client/src/topology/topology-utils.ts), whose wire types (packages/ws-client/src/models/model.ts) name this package's. |
| `internal/bridgeseam` | Package bridgeseam carries the one-way seams through which packages of this module reach bridge internals that are not public API: the bridge/bridgetest support package (test support) and node's internal tests. |
| `internal/controllerseam` | Package controllerseam carries the controller's test seams: the scripted OTA provider a certification harness drives (UseOTAScript), and the stack below the role's API and the edit of the node registry's composition that fabrictest's controller is built with (StackOf, EditRegistry), and the keeper a camera report is kept in (KeepReport). |
| `internal/dclcert` | Package dclcert is the X.509 side of the DCL trust store, shared by the commissioner's online store (controller/dcl) and the offline snapshot (controller/dcl/snapshot, its loader, and its refresh in internal/dclfetch): what matter.js Paa.fromAsn1, Pai.fromAsn1 and Certificate.parseAsn1Certificate (packages/protocol/src/certificate/ kinds/AttestationCertificates.ts:83-89, :207-214 (parseAttestationCertificate :51-63), Certificate.ts at effbe2151) read of a trust-store certificate, a PAA or a CD signer, on crypto/x509, and Pem.asDer for the PEM the ledger returns. |
| `internal/dclfetch` | Package dclfetch refreshes the offline DCL trust set of controller/dcl/snapshot from the ledger: the work of \`make update-dcl-snapshot\` (script/dclsnapshot). |
| `internal/diagrecord` | Package diagrecord is what the controller's and the node's diagnostic recorders share: the log capture that copies a running operation's records at debug level whatever the host's level, the bounded lists, the secret attribute keys, the host's environment, and the keeper that holds the newest reports per kind in memory and in the store. |
| `internal/nodeseam` | Package nodeseam carries the one-way seam to a node's configuration that is not public API: the module's tests set the TESTING ONLY SpecificationVersion a node reports. |
| `internal/revocation` | Package revocation holds what a host itself knows to be revoked, beside the ledger: the revocation set connectedhomeip's generate\_revocation\_set.py writes (ParseSet), the entries installed from it (Installed) and the match of a certificate against an entry (Entry, SameName), which the entries of a CRL share. |

### endpoints

6 packages.

| Package | Synopsis |
| --- | --- |
| `device` | Package device is the device layer: one Go type per Matter device type in scope, generated from parity/schema.json by script/devicegen, and the hand-written runtime they share — matter.js's packages/node/src/devices and packages/node/src/endpoints (ADR 0018). |
| `endpoint` | Package endpoint turns flat endpoint descriptions into the Matter endpoint topology the bridge advertises to commissioners. |
| `endpoint/memstore` | Package memstore is an in-memory \[endpoint.Store\]: endpoint/sqlitestore's allocation rules, held in a map under a mutex. |
| `endpoint/sqlitestore` | Package sqlitestore is a persistent \[endpoint.Store\] over SQLite. |
| `internal/deviceseam` | Package deviceseam carries the one-way seam through which a node binds the devices its Aggregator holds: the lifecycle of device.Device (endpoint number, reachable, rename, the device's queue and clock) reaches the node without a second exported way to add a device. |
| `internal/fabrictestseam` | Package fabrictestseam carries the one-way seams into a fabrictest site that are not public API: the client machinery a site's controller runs on, the layers below a site's device, and a pair's transport. |

### servers

64 packages.

| Package | Synopsis |
| --- | --- |
| `binding` | Package binding resolves the entries of the node's Binding servers into the peers they direct: matter.js's BindingManager (packages/node/src/behaviors/binding/BindingManager.ts at effbe2151), the node-scoped service its BindingServer registers every entry with. |
| `cluster/alarm` | Package alarm contains the Matter SmokeCoAlarm cluster server (0x005C), the one mandatory application cluster of the SmokeCoAlarm device type (0x0076). |
| `cluster/alarmbase` | Package alarmbase contains one server for the Matter AlarmBase cluster family, instantiated for its three derivations: DishwasherAlarm (0x005D), RefrigeratorAlarm (0x0057) and TemperatureAlarm (0x0064). |
| `cluster/appliance` | Package appliance contains the servers of the appliance control clusters a device of the laundry, kitchen or oven families carries beside its OperationalState and ModeBase servers: MicrowaveOvenControl (0x005F), LaundryWasherControls (0x0053) and LaundryDryerControls (0x004A). |
| `cluster/boolcfg` | Package boolcfg contains the server for the Matter BooleanStateConfiguration cluster (0x0080), the optional companion of BooleanState on ContactSensor, WaterLeakDetector, RainSensor and WaterFreezeDetector: a sensitivity level, visual / audible alarms that a controller enables, disables and suppresses, and sensor faults. |
| `cluster/camera` | Package camera contains the servers of the camera surface: the signalling side of a WebRTC stream, the chime, the camera's pan, tilt and zoom, its streams, its zones and its transports. |
| `cluster/closure` | Package closure contains the Matter ClosureControl cluster server (0x0104) for the Positioning + Ventilation feature profile. |
| `cluster/core` | Package core hosts the Matter cluster servers of the system and utility clusters: the ones a root node, a bridged endpoint or any device type mandates or offers whatever the device does, per Matter 1.6.1. |
| `cluster/cover` | Package cover contains the Matter WindowCovering cluster server (0x0102) for the position-aware lift and tilt feature profiles. |
| `cluster/custom` | Package custom lists the cluster definitions generated from matterjs-server's packages/custom-clusters, one package each below this one: clusters outside the Matter model, most of them a vendor's. |
| `cluster/custom/aqaraambientsensingconfiguration` | Package aqaraambientsensingconfiguration is the generated definition of the custom cluster AqaraAmbientSensingConfigurationCluster (0x115FFC0A, revision 2), from matterjs-server (packages/custom-clusters/src/clusters/aqara.ts:369-691 at 9df552b). |
| `cluster/custom/aqaraambientsensingunion` | Package aqaraambientsensingunion is the generated definition of the custom cluster AqaraAmbientSensingUnionCluster (0x115FFC0B, revision 2), from matterjs-server (packages/custom-clusters/src/clusters/aqara.ts:698-740 at 9df552b). |
| `cluster/custom/aqaralighting` | Package aqaralighting is the generated definition of the custom cluster AqaraLightingCluster (0x115FFC0F, revision 10), from matterjs-server (packages/custom-clusters/src/clusters/aqara.ts:1186-1419 at 9df552b). |
| `cluster/custom/aqaraoccupantlocation` | Package aqaraoccupantlocation is the generated definition of the custom cluster AqaraOccupantLocationCluster (0x115FFC0C, revision 2), from matterjs-server (packages/custom-clusters/src/clusters/aqara.ts:747-806 at 9df552b). |
| `cluster/custom/draftelectricalmeasurement` | Package draftelectricalmeasurement is the generated definition of the custom cluster DraftElectricalMeasurementCluster (0x00000B04, without a stated revision), from matterjs-server (packages/custom-clusters/src/clusters/draft-electrical-measurement.ts:9-37 at 9df552b). |
| `cluster/custom/eve` | Package eve is the generated definition of the custom cluster EveCluster (0x130AFC01, without a stated revision), from matterjs-server (packages/custom-clusters/src/clusters/eve.ts:10-73 at 9df552b). |
| `cluster/custom/heiman` | Package heiman is the generated definition of the custom cluster HeimanCluster (0x120BFC01, without a stated revision), from matterjs-server (packages/custom-clusters/src/clusters/heiman.ts:62-99 at 9df552b). |
| `cluster/custom/heimansmokeco` | Package heimansmokeco is the generated definition of the custom cluster HeimanSmokeCoCluster (0x120BFE91, revision 1), from matterjs-server (packages/custom-clusters/src/clusters/heiman.ts:194-209 at 9df552b). |
| `cluster/custom/heimansound` | Package heimansound is the generated definition of the custom cluster HeimanSoundCluster (0x120BFE93, revision 1), from matterjs-server (packages/custom-clusters/src/clusters/heiman.ts:268-294 at 9df552b). |
| `cluster/custom/heimansystemsettings` | Package heimansystemsettings is the generated definition of the custom cluster HeimanSystemSettingsCluster (0x120BFEFF, revision 1), from matterjs-server (packages/custom-clusters/src/clusters/heiman.ts:320-337 at 9df552b). |
| `cluster/custom/heimantemperaturehumidity` | Package heimantemperaturehumidity is the generated definition of the custom cluster HeimanTemperatureHumidityCluster (0x120BFE90, revision 1), from matterjs-server (packages/custom-clusters/src/clusters/heiman.ts:105-183 at 9df552b). |
| `cluster/custom/heimanvisualindicator` | Package heimanvisualindicator is the generated definition of the custom cluster HeimanVisualIndicatorCluster (0x120BFE92, revision 1), from matterjs-server (packages/custom-clusters/src/clusters/heiman.ts:212-222 at 9df552b). |
| `cluster/custom/ikeavalvecalibration` | Package ikeavalvecalibration is the generated definition of the custom cluster IkeaValveCalibrationCluster (0x117CFC01, without a stated revision), from matterjs-server (packages/custom-clusters/src/clusters/ikea.ts:24-36 at 9df552b). |
| `cluster/custom/inovelli` | Package inovelli is the generated definition of the custom cluster InovelliCluster (0x122FFC31, without a stated revision), from matterjs-server (packages/custom-clusters/src/clusters/inovelli.ts:9-19 at 9df552b). |
| `cluster/custom/neo` | Package neo is the generated definition of the custom cluster NeoCluster (0x125DFC11, without a stated revision), from matterjs-server (packages/custom-clusters/src/clusters/neo.ts:9-22 at 9df552b). |
| `cluster/custom/tcldehumidifier` | Package tcldehumidifier is the generated definition of the custom cluster TclDehumidifierCluster (0x1334FC03, without a stated revision), from matterjs-server (packages/custom-clusters/src/clusters/tcl.ts:35-84 at 9df552b). |
| `cluster/custom/thermostatextension` | Package thermostatextension is the generated form of what matterjs-server adds to the standard Thermostat cluster (0x0201): elements with a vendor's ids (clusterExtension, packages/custom-clusters/src/extensions/thermostat.ts:21-164 at 9df552b). |
| `cluster/custom/thirdrealitymetering` | Package thirdrealitymetering is the generated definition of the custom cluster ThirdRealityMeteringCluster (0x130DFC02, without a stated revision), from matterjs-server (packages/custom-clusters/src/clusters/thirdreality.ts:9-22 at 9df552b). |
| `cluster/custom/unittesting` | Package unittesting is the UnitTesting cluster (0xFFF1FC05), connectedhomeip's cluster for tests, as far as matter.js states it: four writable attributes with data types absent from the standard clusters. |
| `cluster/custom/wago` | Package wago is the generated definition of the custom cluster WagoCluster (0x1534FC00, without a stated revision), from matterjs-server (packages/custom-clusters/src/clusters/wago.ts:9-25 at 9df552b). |
| `cluster/custom/windowcoveringextension` | Package windowcoveringextension is the generated form of what matterjs-server adds to the standard WindowCovering cluster (0x0102): elements with a vendor's ids (clusterExtension, packages/custom-clusters/src/extensions/window-covering.ts:20-56 at 9df552b). |
| `cluster/custom/yeelightbasic` | Package yeelightbasic is the generated definition of the custom cluster YeelightBasicCluster (0x1312FC00, without a stated revision), from matterjs-server (packages/custom-clusters/src/clusters/yeelight.ts:85-96 at 9df552b). |
| `cluster/custom/yeelightbasicconfig` | Package yeelightbasicconfig is the generated definition of the custom cluster YeelightBasicConfigCluster (0x1312FC01, without a stated revision), from matterjs-server (packages/custom-clusters/src/clusters/yeelight.ts:114-131 at 9df552b). |
| `cluster/custom/yeelightcubecontrol` | Package yeelightcubecontrol is the generated definition of the custom cluster YeelightCubeControlCluster (0x1312FC02, without a stated revision), from matterjs-server (packages/custom-clusters/src/clusters/yeelight.ts:142-157 at 9df552b). |
| `cluster/custom/yeelightenhancedcoloreffectconfigv2` | Package yeelightenhancedcoloreffectconfigv2 is the generated definition of the custom cluster YeelightEnhancedColorEffectConfigV2Cluster (0x1312FC05, without a stated revision), from matterjs-server (packages/custom-clusters/src/clusters/yeelight.ts:317-377 at 9df552b). |
| `cluster/custom/yeelightovertheair` | Package yeelightovertheair is the generated definition of the custom cluster YeelightOverTheAirCluster (0x1312FC11, without a stated revision), from matterjs-server (packages/custom-clusters/src/clusters/yeelight.ts:380-387 at 9df552b). |
| `cluster/custom/zimisenoa` | Package zimisenoa is the generated definition of the custom cluster ZimiSenoaCluster (0x1522FC00, without a stated revision), from matterjs-server (packages/custom-clusters/src/clusters/zimi.ts:24-59 at 9df552b). |
| `cluster/custom/zimiswitch` | Package zimiswitch is the generated definition of the custom cluster ZimiSwitchCluster (0x1522FC01, without a stated revision), from matterjs-server (packages/custom-clusters/src/clusters/zimi.ts:65-90 at 9df552b). |
| `cluster/energy` | Package energy holds the servers of the Matter energy-management clusters a bridged appliance offers: WaterHeaterManagement (0x0094) for the WaterHeater device type, and EnergyPreference (0x009B), optional on the Thermostat device type. |
| `cluster/fan` | Package fan contains the Matter FanControl cluster server (0x0202), the mandatory application cluster of the Fan (0x002B), AirPurifier (0x002D) and ExtractorHood (0x007A) device types. |
| `cluster/filter` | Package filter contains one server for the Matter ResourceMonitoring cluster family, instantiated for the two derivations the AirPurifier and ExtractorHood device types offer: HepaFilterMonitoring (0x0071) and ActivatedCarbonFilterMonitoring (0x0072). |
| `cluster/jointfabric` | Package jointfabric serves the two clusters of a Joint Fabric administrator (device type 0x0130): JointFabricDatastore (0x0752), the fabric's registry of nodes, administrators, groups, key sets, endpoints, bindings and ACLs that the administrator keeps in step with the nodes, and JointFabricAdministrator (0x0753), the administrator's joint commissioning window, its ICAC and its trust verification of a commissioner that announces itself (the JCMCommissionee). |
| `cluster/levelcontrol` | Package levelcontrol contains the Matter LevelControl cluster server (0x0008) — the cluster Matter offers for a characteristic that moves along a continuous scale, as against the labelled choices of ModeSelect. |
| `cluster/light` | Package light provides standalone Matter cluster-server implementations for light device types (OnOffLight, DimmableLight, ColorTemperatureLight, ExtendedColorLight). |
| `cluster/lock` | Package lock contains the DoorLock cluster server (0x0101), with the behaviour of matter.js DoorLockBaseServer (packages/node/src/behaviors/ door-lock/DoorLockServer.ts, LockAuth.ts and LockSchedule.ts at 2fc8945be). |
| `cluster/measurement` | Package measurement contains generic, Source-driven cluster server implementations for the read-only Matter measurement clusters (Temperature, Humidity, Illuminance, Pressure, Flow, BooleanState, OccupancySensing, AirQuality). |
| `cluster/media` | Package media holds the servers of the media and content clusters (ADR 0022): MediaPlayback, KeypadInput, ContentLauncher, ApplicationLauncher, ApplicationBasic, AccountLogin, AudioOutput, Channel, TargetNavigator, MediaInput, LowPower, WakeOnLan, ContentControl and ContentAppObserver. |
| `cluster/modebase` | Package modebase contains one server for the Matter ModeBase cluster family, instantiated for the derivations the appliance device types use: LaundryWasherMode (0x0051, LaundryWasher and LaundryDryer), RvcRunMode (0x0054, mandatory on RoboticVacuumCleaner), RvcCleanMode (0x0055), DishwasherMode (0x0059), OvenMode, MicrowaveOvenMode, RefrigeratorAndTemperatureControlledCabinetMode, EnergyEvseMode, WaterHeaterMode and DeviceEnergyManagementMode (ids from their generated definitions). |
| `cluster/modeselect` | Package modeselect contains the Matter ModeSelect cluster server (0x0050) — the cluster Matter offers for a characteristic that is set to one of several predefined, labelled values rather than to a number on a continuous scale. |
| `cluster/netinfra` | Package netinfra holds the network-infrastructure servers of a Network Infrastructure Manager or a Thread Border Router: WiFiNetworkManagement (0x0451) and ThreadNetworkDirectory (0x0453). |
| `cluster/onoff` | Package onoff carries the OnOff cluster's Matter identity for every projection that exposes it. |
| `cluster/opstate` | Package opstate contains the Matter OperationalState cluster server (0x0060) and its derivations RvcOperationalState (0x0061) and OvenCavityOperationalState (0x0048): the state machine of a laundry washer, laundry dryer, dishwasher or microwave oven, of a robotic vacuum cleaner, and of an oven's heating cabinet. |
| `cluster/pump` | Package pump contains the Matter PumpConfigurationAndControl cluster server (0x0200), the cluster the Pump device type (0x0303) mandates next to OnOff. |
| `cluster/sensing` | Package sensing contains the server of the AmbientContextSensing cluster (0x0431): a sensor that reports detected human activity, identified objects and sounds, an object count against a threshold, and predicted activity. |
| `cluster/servicearea` | Package servicearea contains the Matter ServiceArea cluster server (0x0150): the areas a robotic vacuum cleaner (or any device that serves areas) knows, the maps they lie on, which of them a controller selected, where the device is now and how far it got. |
| `cluster/switch` | Package switchserver is the Matter Switch cluster server (0x003B), with the behaviour of matter.js SwitchBaseServer (packages/node/src/behaviors/switch/SwitchServer.ts at 2fc8945be), the server that derives every Switch event from one stream of switch positions. |
| `cluster/thermo` | Package thermo provides the Matter Thermostat cluster server (0x0201). |
| `cluster/threadbr` | Package threadbr holds the servers of a Thread Border Router endpoint (device type 0x0091, ADR 0027): ThreadBorderRouterManagement (0x0452) and ThreadNetworkDiagnostics (0x0035), both over one \[tbrm.BorderRouter\] — the existing OpenThread Border Router the host manages, which thread/otbr reaches over its REST API. |
| `cluster/tls` | Package tls holds the kit's servers of the two TLS clusters a camera's push transport depends on: TlsCertificateManagement (\[CertificateManagement\]) keeps the root certificates and the client certificates of every fabric, TlsClientManagement (\[ClientManagement\]) the TLS endpoints they provision. |
| `cluster/transition` | Package transition is the module's port of matter.js's attribute transition engine (packages/node/src/behavior/Transitions.ts at 2fc8945be): it moves one or more numeric attributes of one cluster instance towards a target over time, in steps, and computes the RemainingTime the LevelControl and ColorControl clusters report while it does. |
| `cluster/valve` | Package valve contains the Matter ValveConfigurationAndControl cluster server (0x0081): a valve that opens and closes, with the Level (LVL) and TimeSync (TS) features where the host selects them. |
| `internal/coreseam` | Package coreseam carries the one-way seams through which the module's tests reach what a cluster/core server does without a public knob: the SpecificationVersion a BasicInformation server reports — a test stands in for a node of an older release with it, as matter.js's IcdClientTest sets basicInformation.specificationVersion (IcdClientTest.ts:567-582 at 2fc8945be); a release node always reports the release the module implements. |
| `internal/facadeseam` | Package facadeseam carries the one-way seam through which the node facade reaches into the root servers and the bridge where no public method serves it: it lets the node deliver the owed fabric events OperationalCredentials' run-time rollback lands (\[SetOwedFabricEvent\]), tells the node of a fabric that stays after it was told to be leaving (\[SetFabricStays\]) and tells the bridge that the node drops a removed fabric's state (\[OwnFabricState\]). |
| `internal/onoffseam` | Package onoffseam joins a level command that also switches the device to one call of the host. |

### model-and-protocol

173 packages.

| Package | Synopsis |
| --- | --- |
| `client/discovery` | Package discovery is the controller's DNS-SD browser: it finds commissionable nodes on the network and follows the operational instance of a commissioned one (ADR 0020, stage 1). |
| `client/exchange` | Package exchange is the controller's message layer: the sessions and the exchanges of the initiator role over one UDP socket, with the Message Reliability Protocol (MRP) on every exchange. |
| `client/handshake` | Package handshake is the controller's side of session establishment: \[PASE\], the client of the passcode-authenticated handshake a commissioner opens to a node in its commissioning window, and \[CASE\], the client of the certificate-authenticated handshake a controller opens to a node on its fabric, with session resumption. |
| `client/interaction` | Package interaction is the controller's Interaction Model client (ADR 0020, stages 2 and 3), with the behaviour of matter.js packages/protocol/src/action/client/ (ClientInteraction.ts, InputChunk.ts, subscription/) and the client half of interaction/InteractionMessenger.ts at 2fc8945be: Invoke (one command), Read with events and filters, Write, Subscribe with the registry of subscriptions and their liveness, the handler of the reports a peer pushes, and sustained subscriptions. |
| `client/jcm` | Package jcm is the trust verification of Joint Commissioning (JCM), as far as both of its roles need it. |
| `client/peer` | Package peer is the controller's view of the nodes on its fabrics: a \[Set\] of \[Peer\]s, each with its \[Descriptor\], its sessions, the connection process that establishes a CASE session when none is live, and the address monitor that follows the node's operational address (ADR 0020, stage 1). |
| `cluster` | Package cluster contains Matter cluster server implementations that the bridge attaches to assembled endpoints. |
| `cluster/spec` | Package spec is the model vocabulary of the generated cluster definitions: the types a generated definition is made of, their conformance (package schema's), the TLV and JSON codecs built from them, the value forms and the status a server spells a wire status with. |
| `cluster/spec/accesscontrol` | Package accesscontrol is the generated definition of the Matter AccessControl cluster (0x001F, revision 3), from the matter.js model at 2fc8945 (Matter 1.6.1). |
| `cluster/spec/accountlogin` | Package accountlogin is the generated definition of the Matter AccountLogin cluster (0x050E, revision 2), from the matter.js model at 2fc8945 (Matter 1.6.1). |
| `cluster/spec/actions` | Package actions is the generated definition of the Matter Actions cluster (0x0025, revision 1), from the matter.js model at 2fc8945 (Matter 1.6.1). |
| `cluster/spec/activatedcarbonfiltermonitoring` | Package activatedcarbonfiltermonitoring is the generated definition of the Matter ActivatedCarbonFilterMonitoring cluster (0x0072, revision 1, derived from ResourceMonitoring), from the matter.js model at 2fc8945 (Matter 1.6.1). |
| `cluster/spec/administratorcommissioning` | Package administratorcommissioning is the generated definition of the Matter AdministratorCommissioning cluster (0x003C, revision 1), from the matter.js model at 2fc8945 (Matter 1.6.1). |
| `cluster/spec/airquality` | Package airquality is the generated definition of the Matter AirQuality cluster (0x005B, revision 1), from the matter.js model at 2fc8945 (Matter 1.6.1). |
| `cluster/spec/ambientcontextsensing` | Package ambientcontextsensing is the generated definition of the Matter AmbientContextSensing cluster (0x0431, revision 1), from the matter.js model at 2fc8945 (Matter 1.6.1). |
| `cluster/spec/applicationbasic` | Package applicationbasic is the generated definition of the Matter ApplicationBasic cluster (0x050D, revision 1), from the matter.js model at 2fc8945 (Matter 1.6.1). |
| `cluster/spec/applicationlauncher` | Package applicationlauncher is the generated definition of the Matter ApplicationLauncher cluster (0x050C, revision 2), from the matter.js model at 2fc8945 (Matter 1.6.1). |
| `cluster/spec/audiooutput` | Package audiooutput is the generated definition of the Matter AudioOutput cluster (0x050B, revision 1), from the matter.js model at 2fc8945 (Matter 1.6.1). |
| `cluster/spec/basicinformation` | Package basicinformation is the generated definition of the Matter BasicInformation cluster (0x0028, revision 6), from the matter.js model at 2fc8945 (Matter 1.6.1). |
| `cluster/spec/binding` | Package binding is the generated definition of the Matter Binding cluster (0x001E, revision 1), from the matter.js model at 2fc8945 (Matter 1.6.1). |
| `cluster/spec/booleanstate` | Package booleanstate is the generated definition of the Matter BooleanState cluster (0x0045, revision 3), from the matter.js model at 2fc8945 (Matter 1.6.1). |
| `cluster/spec/booleanstateconfiguration` | Package booleanstateconfiguration is the generated definition of the Matter BooleanStateConfiguration cluster (0x0080, revision 2), from the matter.js model at 2fc8945 (Matter 1.6.1). |
| `cluster/spec/bridgeddevicebasicinformation` | Package bridgeddevicebasicinformation is the generated definition of the Matter BridgedDeviceBasicInformation cluster (0x0039, revision 6, derived from BasicInformation), from the matter.js model at 2fc8945 (Matter 1.6.1). |
| `cluster/spec/cameraavsettingsuserlevelmanagement` | Package cameraavsettingsuserlevelmanagement is the generated definition of the Matter CameraAvSettingsUserLevelManagement cluster (0x0552, revision 1), from the matter.js model at 2fc8945 (Matter 1.6.1). |
| `cluster/spec/cameraavstreammanagement` | Package cameraavstreammanagement is the generated definition of the Matter CameraAvStreamManagement cluster (0x0551, revision 2), from the matter.js model at 2fc8945 (Matter 1.6.1). |
| `cluster/spec/carbondioxideconcentrationmeasurement` | Package carbondioxideconcentrationmeasurement is the generated definition of the Matter CarbonDioxideConcentrationMeasurement cluster (0x040D, revision 5, derived from ConcentrationMeasurement), from the matter.js model at 2fc8945 (Matter 1.6.1). |
| `cluster/spec/carbonmonoxideconcentrationmeasurement` | Package carbonmonoxideconcentrationmeasurement is the generated definition of the Matter CarbonMonoxideConcentrationMeasurement cluster (0x040C, revision 5, derived from ConcentrationMeasurement), from the matter.js model at 2fc8945 (Matter 1.6.1). |
| `cluster/spec/channel` | Package channel is the generated definition of the Matter Channel cluster (0x0504, revision 2), from the matter.js model at 2fc8945 (Matter 1.6.1). |
| `cluster/spec/chime` | Package chime is the generated definition of the Matter Chime cluster (0x0556, revision 2), from the matter.js model at 2fc8945 (Matter 1.6.1). |
| `cluster/spec/closurecontrol` | Package closurecontrol is the generated definition of the Matter ClosureControl cluster (0x0104, revision 1), from the matter.js model at 2fc8945 (Matter 1.6.1). |
| `cluster/spec/closuredimension` | Package closuredimension is the generated definition of the Matter ClosureDimension cluster (0x0105, revision 1), from the matter.js model at 2fc8945 (Matter 1.6.1). |
| `cluster/spec/colorcontrol` | Package colorcontrol is the generated definition of the Matter ColorControl cluster (0x0300, revision 9), from the matter.js model at 2fc8945 (Matter 1.6.1). |
| `cluster/spec/commissionercontrol` | Package commissionercontrol is the generated definition of the Matter CommissionerControl cluster (0x0751, revision 1), from the matter.js model at 2fc8945 (Matter 1.6.1). |
| `cluster/spec/commoditymetering` | Package commoditymetering is the generated definition of the Matter CommodityMetering cluster (0x0B07, revision 1), from the matter.js model at 2fc8945 (Matter 1.6.1). |
| `cluster/spec/commodityprice` | Package commodityprice is the generated definition of the Matter CommodityPrice cluster (0x0095, revision 4), from the matter.js model at 2fc8945 (Matter 1.6.1). |
| `cluster/spec/commoditytariff` | Package commoditytariff is the generated definition of the Matter CommodityTariff cluster (0x0700, revision 1), from the matter.js model at 2fc8945 (Matter 1.6.1). |
| `cluster/spec/contentappobserver` | Package contentappobserver is the generated definition of the Matter ContentAppObserver cluster (0x0510, revision 1), from the matter.js model at 2fc8945 (Matter 1.6.1). |
| `cluster/spec/contentcontrol` | Package contentcontrol is the generated definition of the Matter ContentControl cluster (0x050F, revision 1), from the matter.js model at 2fc8945 (Matter 1.6.1). |
| `cluster/spec/contentlauncher` | Package contentlauncher is the generated definition of the Matter ContentLauncher cluster (0x050A, revision 2), from the matter.js model at 2fc8945 (Matter 1.6.1). |
| `cluster/spec/descriptor` | Package descriptor is the generated definition of the Matter Descriptor cluster (0x001D, revision 3), from the matter.js model at 2fc8945 (Matter 1.6.1). |
| `cluster/spec/deviceenergymanagement` | Package deviceenergymanagement is the generated definition of the Matter DeviceEnergyManagement cluster (0x0098, revision 4), from the matter.js model at 2fc8945 (Matter 1.6.1). |
| `cluster/spec/deviceenergymanagementmode` | Package deviceenergymanagementmode is the generated definition of the Matter DeviceEnergyManagementMode cluster (0x009F, revision 2, derived from ModeBase), from the matter.js model at 2fc8945 (Matter 1.6.1). |
| `cluster/spec/diagnosticlogs` | Package diagnosticlogs is the generated definition of the Matter DiagnosticLogs cluster (0x0032, revision 1), from the matter.js model at 2fc8945 (Matter 1.6.1). |
| `cluster/spec/dishwasheralarm` | Package dishwasheralarm is the generated definition of the Matter DishwasherAlarm cluster (0x005D, revision 1, derived from AlarmBase), from the matter.js model at 2fc8945 (Matter 1.6.1). |
| `cluster/spec/dishwashermode` | Package dishwashermode is the generated definition of the Matter DishwasherMode cluster (0x0059, revision 3, derived from ModeBase), from the matter.js model at 2fc8945 (Matter 1.6.1). |
| `cluster/spec/doorlock` | Package doorlock is the generated definition of the Matter DoorLock cluster (0x0101, revision 10), from the matter.js model at 2fc8945 (Matter 1.6.1). |
| `cluster/spec/ecosysteminformation` | Package ecosysteminformation is the generated definition of the Matter EcosystemInformation cluster (0x0750, revision 1), from the matter.js model at 2fc8945 (Matter 1.6.1). |
| `cluster/spec/electricalenergymeasurement` | Package electricalenergymeasurement is the generated definition of the Matter ElectricalEnergyMeasurement cluster (0x0091, revision 2), from the matter.js model at 2fc8945 (Matter 1.6.1). |
| `cluster/spec/electricalgridconditions` | Package electricalgridconditions is the generated definition of the Matter ElectricalGridConditions cluster (0x00A0, revision 1), from the matter.js model at 2fc8945 (Matter 1.6.1). |
| `cluster/spec/electricalpowermeasurement` | Package electricalpowermeasurement is the generated definition of the Matter ElectricalPowerMeasurement cluster (0x0090, revision 3), from the matter.js model at 2fc8945 (Matter 1.6.1). |
| `cluster/spec/energyevse` | Package energyevse is the generated definition of the Matter EnergyEvse cluster (0x0099, revision 4), from the matter.js model at 2fc8945 (Matter 1.6.1). |
| `cluster/spec/energyevsemode` | Package energyevsemode is the generated definition of the Matter EnergyEvseMode cluster (0x009D, revision 2, derived from ModeBase), from the matter.js model at 2fc8945 (Matter 1.6.1). |
| `cluster/spec/energypreference` | Package energypreference is the generated definition of the Matter EnergyPreference cluster (0x009B, revision 1), from the matter.js model at 2fc8945 (Matter 1.6.1). |
| `cluster/spec/ethernetnetworkdiagnostics` | Package ethernetnetworkdiagnostics is the generated definition of the Matter EthernetNetworkDiagnostics cluster (0x0037, revision 1), from the matter.js model at 2fc8945 (Matter 1.6.1). |
| `cluster/spec/fancontrol` | Package fancontrol is the generated definition of the Matter FanControl cluster (0x0202, revision 6), from the matter.js model at 2fc8945 (Matter 1.6.1). |
| `cluster/spec/fixedlabel` | Package fixedlabel is the generated definition of the Matter FixedLabel cluster (0x0040, revision 1, derived from Label), from the matter.js model at 2fc8945 (Matter 1.6.1). |
| `cluster/spec/flowmeasurement` | Package flowmeasurement is the generated definition of the Matter FlowMeasurement cluster (0x0404, revision 5), from the matter.js model at 2fc8945 (Matter 1.6.1). |
| `cluster/spec/formaldehydeconcentrationmeasurement` | Package formaldehydeconcentrationmeasurement is the generated definition of the Matter FormaldehydeConcentrationMeasurement cluster (0x042B, revision 5, derived from ConcentrationMeasurement), from the matter.js model at 2fc8945 (Matter 1.6.1). |
| `cluster/spec/generalcommissioning` | Package generalcommissioning is the generated definition of the Matter GeneralCommissioning cluster (0x0030, revision 2), from the matter.js model at 2fc8945 (Matter 1.6.1). |
| `cluster/spec/generaldiagnostics` | Package generaldiagnostics is the generated definition of the Matter GeneralDiagnostics cluster (0x0033, revision 3), from the matter.js model at 2fc8945 (Matter 1.6.1). |
| `cluster/spec/groupcast` | Package groupcast is the generated definition of the Matter Groupcast cluster (0x0065, revision 1), from the matter.js model at 2fc8945 (Matter 1.6.1). |
| `cluster/spec/groupkeymanagement` | Package groupkeymanagement is the generated definition of the Matter GroupKeyManagement cluster (0x003F, revision 4), from the matter.js model at 2fc8945 (Matter 1.6.1). |
| `cluster/spec/groups` | Package groups is the generated definition of the Matter Groups cluster (0x0004, revision 4), from the matter.js model at 2fc8945 (Matter 1.6.1). |
| `cluster/spec/hepafiltermonitoring` | Package hepafiltermonitoring is the generated definition of the Matter HepaFilterMonitoring cluster (0x0071, revision 1, derived from ResourceMonitoring), from the matter.js model at 2fc8945 (Matter 1.6.1). |
| `cluster/spec/icdmanagement` | Package icdmanagement is the generated definition of the Matter IcdManagement cluster (0x0046, revision 3), from the matter.js model at 2fc8945 (Matter 1.6.1). |
| `cluster/spec/identify` | Package identify is the generated definition of the Matter Identify cluster (0x0003, revision 6), from the matter.js model at 2fc8945 (Matter 1.6.1). |
| `cluster/spec/illuminancemeasurement` | Package illuminancemeasurement is the generated definition of the Matter IlluminanceMeasurement cluster (0x0400, revision 5), from the matter.js model at 2fc8945 (Matter 1.6.1). |
| `cluster/spec/jointfabricadministrator` | Package jointfabricadministrator is the generated definition of the Matter JointFabricAdministrator cluster (0x0753, revision 1), from the matter.js model at 2fc8945 (Matter 1.6.1). |
| `cluster/spec/jointfabricdatastore` | Package jointfabricdatastore is the generated definition of the Matter JointFabricDatastore cluster (0x0752, revision 1), from the matter.js model at 2fc8945 (Matter 1.6.1). |
| `cluster/spec/keypadinput` | Package keypadinput is the generated definition of the Matter KeypadInput cluster (0x0509, revision 1), from the matter.js model at 2fc8945 (Matter 1.6.1). |
| `cluster/spec/laundrydryercontrols` | Package laundrydryercontrols is the generated definition of the Matter LaundryDryerControls cluster (0x004A, revision 1), from the matter.js model at 2fc8945 (Matter 1.6.1). |
| `cluster/spec/laundrywashercontrols` | Package laundrywashercontrols is the generated definition of the Matter LaundryWasherControls cluster (0x0053, revision 2), from the matter.js model at 2fc8945 (Matter 1.6.1). |
| `cluster/spec/laundrywashermode` | Package laundrywashermode is the generated definition of the Matter LaundryWasherMode cluster (0x0051, revision 3, derived from ModeBase), from the matter.js model at 2fc8945 (Matter 1.6.1). |
| `cluster/spec/levelcontrol` | Package levelcontrol is the generated definition of the Matter LevelControl cluster (0x0008, revision 7), from the matter.js model at 2fc8945 (Matter 1.6.1). |
| `cluster/spec/localizationconfiguration` | Package localizationconfiguration is the generated definition of the Matter LocalizationConfiguration cluster (0x002B, revision 1), from the matter.js model at 2fc8945 (Matter 1.6.1). |
| `cluster/spec/lowpower` | Package lowpower is the generated definition of the Matter LowPower cluster (0x0508, revision 1), from the matter.js model at 2fc8945 (Matter 1.6.1). |
| `cluster/spec/mediainput` | Package mediainput is the generated definition of the Matter MediaInput cluster (0x0507, revision 1), from the matter.js model at 2fc8945 (Matter 1.6.1). |
| `cluster/spec/mediaplayback` | Package mediaplayback is the generated definition of the Matter MediaPlayback cluster (0x0506, revision 2), from the matter.js model at 2fc8945 (Matter 1.6.1). |
| `cluster/spec/messages` | Package messages is the generated definition of the Matter Messages cluster (0x0097, revision 3), from the matter.js model at 2fc8945 (Matter 1.6.1). |
| `cluster/spec/meteridentification` | Package meteridentification is the generated definition of the Matter MeterIdentification cluster (0x0B06, revision 1), from the matter.js model at 2fc8945 (Matter 1.6.1). |
| `cluster/spec/microwaveovencontrol` | Package microwaveovencontrol is the generated definition of the Matter MicrowaveOvenControl cluster (0x005F, revision 1), from the matter.js model at 2fc8945 (Matter 1.6.1). |
| `cluster/spec/microwaveovenmode` | Package microwaveovenmode is the generated definition of the Matter MicrowaveOvenMode cluster (0x005E, revision 2, derived from ModeBase), from the matter.js model at 2fc8945 (Matter 1.6.1). |
| `cluster/spec/modeselect` | Package modeselect is the generated definition of the Matter ModeSelect cluster (0x0050, revision 2), from the matter.js model at 2fc8945 (Matter 1.6.1). |
| `cluster/spec/networkcommissioning` | Package networkcommissioning is the generated definition of the Matter NetworkCommissioning cluster (0x0031, revision 2), from the matter.js model at 2fc8945 (Matter 1.6.1). |
| `cluster/spec/nitrogendioxideconcentrationmeasurement` | Package nitrogendioxideconcentrationmeasurement is the generated definition of the Matter NitrogenDioxideConcentrationMeasurement cluster (0x0413, revision 5, derived from ConcentrationMeasurement), from the matter.js model at 2fc8945 (Matter 1.6.1). |
| `cluster/spec/occupancysensing` | Package occupancysensing is the generated definition of the Matter OccupancySensing cluster (0x0406, revision 7), from the matter.js model at 2fc8945 (Matter 1.6.1). |
| `cluster/spec/onoff` | Package onoff is the generated definition of the Matter OnOff cluster (0x0006, revision 6), from the matter.js model at 2fc8945 (Matter 1.6.1). |
| `cluster/spec/operationalcredentials` | Package operationalcredentials is the generated definition of the Matter OperationalCredentials cluster (0x003E, revision 2), from the matter.js model at 2fc8945 (Matter 1.6.1). |
| `cluster/spec/operationalstate` | Package operationalstate is the generated definition of the Matter OperationalState cluster (0x0060, revision 3), from the matter.js model at 2fc8945 (Matter 1.6.1). |
| `cluster/spec/otasoftwareupdateprovider` | Package otasoftwareupdateprovider is the generated definition of the Matter OtaSoftwareUpdateProvider cluster (0x0029, revision 1), from the matter.js model at 2fc8945 (Matter 1.6.1). |
| `cluster/spec/otasoftwareupdaterequestor` | Package otasoftwareupdaterequestor is the generated definition of the Matter OtaSoftwareUpdateRequestor cluster (0x002A, revision 1), from the matter.js model at 2fc8945 (Matter 1.6.1). |
| `cluster/spec/ovencavityoperationalstate` | Package ovencavityoperationalstate is the generated definition of the Matter OvenCavityOperationalState cluster (0x0048, revision 2, derived from OperationalState), from the matter.js model at 2fc8945 (Matter 1.6.1). |
| `cluster/spec/ovenmode` | Package ovenmode is the generated definition of the Matter OvenMode cluster (0x0049, revision 2, derived from ModeBase), from the matter.js model at 2fc8945 (Matter 1.6.1). |
| `cluster/spec/ozoneconcentrationmeasurement` | Package ozoneconcentrationmeasurement is the generated definition of the Matter OzoneConcentrationMeasurement cluster (0x0415, revision 5, derived from ConcentrationMeasurement), from the matter.js model at 2fc8945 (Matter 1.6.1). |
| `cluster/spec/pm10concentrationmeasurement` | Package pm10concentrationmeasurement is the generated definition of the Matter Pm10ConcentrationMeasurement cluster (0x042D, revision 5, derived from ConcentrationMeasurement), from the matter.js model at 2fc8945 (Matter 1.6.1). |
| `cluster/spec/pm1concentrationmeasurement` | Package pm1concentrationmeasurement is the generated definition of the Matter Pm1ConcentrationMeasurement cluster (0x042C, revision 5, derived from ConcentrationMeasurement), from the matter.js model at 2fc8945 (Matter 1.6.1). |
| `cluster/spec/pm25concentrationmeasurement` | Package pm25concentrationmeasurement is the generated definition of the Matter Pm25ConcentrationMeasurement cluster (0x042A, revision 5, derived from ConcentrationMeasurement), from the matter.js model at 2fc8945 (Matter 1.6.1). |
| `cluster/spec/powersource` | Package powersource is the generated definition of the Matter PowerSource cluster (0x002F, revision 3), from the matter.js model at 2fc8945 (Matter 1.6.1). |
| `cluster/spec/powersourceconfiguration` | Package powersourceconfiguration is the generated definition of the Matter PowerSourceConfiguration cluster (0x002E, revision 1), from the matter.js model at 2fc8945 (Matter 1.6.1). |
| `cluster/spec/powertopology` | Package powertopology is the generated definition of the Matter PowerTopology cluster (0x009C, revision 1), from the matter.js model at 2fc8945 (Matter 1.6.1). |
| `cluster/spec/pressuremeasurement` | Package pressuremeasurement is the generated definition of the Matter PressureMeasurement cluster (0x0403, revision 5), from the matter.js model at 2fc8945 (Matter 1.6.1). |
| `cluster/spec/pumpconfigurationandcontrol` | Package pumpconfigurationandcontrol is the generated definition of the Matter PumpConfigurationAndControl cluster (0x0200, revision 5), from the matter.js model at 2fc8945 (Matter 1.6.1). |
| `cluster/spec/pushavstreamtransport` | Package pushavstreamtransport is the generated definition of the Matter PushAvStreamTransport cluster (0x0555, revision 2), from the matter.js model at 2fc8945 (Matter 1.6.1). |
| `cluster/spec/radonconcentrationmeasurement` | Package radonconcentrationmeasurement is the generated definition of the Matter RadonConcentrationMeasurement cluster (0x042F, revision 5, derived from ConcentrationMeasurement), from the matter.js model at 2fc8945 (Matter 1.6.1). |
| `cluster/spec/refrigeratoralarm` | Package refrigeratoralarm is the generated definition of the Matter RefrigeratorAlarm cluster (0x0057, revision 1, derived from AlarmBase), from the matter.js model at 2fc8945 (Matter 1.6.1). |
| `cluster/spec/refrigeratorandtemperaturecontrolledcabinetmode` | Package refrigeratorandtemperaturecontrolledcabinetmode is the generated definition of the Matter RefrigeratorAndTemperatureControlledCabinetMode cluster (0x0052, revision 3, derived from ModeBase), from the matter.js model at 2fc8945 (Matter 1.6.1). |
| `cluster/spec/relativehumiditymeasurement` | Package relativehumiditymeasurement is the generated definition of the Matter RelativeHumidityMeasurement cluster (0x0405, revision 5), from the matter.js model at 2fc8945 (Matter 1.6.1). |
| `cluster/spec/rvccleanmode` | Package rvccleanmode is the generated definition of the Matter RvcCleanMode cluster (0x0055, revision 5, derived from ModeBase), from the matter.js model at 2fc8945 (Matter 1.6.1). |
| `cluster/spec/rvcoperationalstate` | Package rvcoperationalstate is the generated definition of the Matter RvcOperationalState cluster (0x0061, revision 3, derived from OperationalState), from the matter.js model at 2fc8945 (Matter 1.6.1). |
| `cluster/spec/rvcrunmode` | Package rvcrunmode is the generated definition of the Matter RvcRunMode cluster (0x0054, revision 4, derived from ModeBase), from the matter.js model at 2fc8945 (Matter 1.6.1). |
| `cluster/spec/scenesmanagement` | Package scenesmanagement is the generated definition of the Matter ScenesManagement cluster (0x0062, revision 1), from the matter.js model at 2fc8945 (Matter 1.6.1). |
| `cluster/spec/servicearea` | Package servicearea is the generated definition of the Matter ServiceArea cluster (0x0150, revision 2), from the matter.js model at 2fc8945 (Matter 1.6.1). |
| `cluster/spec/smokecoalarm` | Package smokecoalarm is the generated definition of the Matter SmokeCoAlarm cluster (0x005C, revision 2), from the matter.js model at 2fc8945 (Matter 1.6.1). |
| `cluster/spec/softwarediagnostics` | Package softwarediagnostics is the generated definition of the Matter SoftwareDiagnostics cluster (0x0034, revision 1), from the matter.js model at 2fc8945 (Matter 1.6.1). |
| `cluster/spec/soilmeasurement` | Package soilmeasurement is the generated definition of the Matter SoilMeasurement cluster (0x0430, revision 1), from the matter.js model at 2fc8945 (Matter 1.6.1). |
| `cluster/spec/specjson` | Package specjson is the JSON form of a value of the generated cluster definitions (cluster/spec/&lt;cluster&gt;): a request or response command's payload, a struct, an event's data or an attribute's value, driven by the \[spec.Field\] the definition gives it — spec.CommandField, spec.AttributeField, spec.EventField — so that the snapshot's qualities, not the Go types, decide nullable and optional members: |
| `cluster/spec/switchcluster` | Package switchcluster is the generated definition of the Matter Switch cluster (0x003B, revision 2), from the matter.js model at 2fc8945 (Matter 1.6.1). |
| `cluster/spec/targetnavigator` | Package targetnavigator is the generated definition of the Matter TargetNavigator cluster (0x0505, revision 2), from the matter.js model at 2fc8945 (Matter 1.6.1). |
| `cluster/spec/temperaturealarm` | Package temperaturealarm is the generated definition of the Matter TemperatureAlarm cluster (0x0064, revision 1, derived from AlarmBase), from the matter.js model at 2fc8945 (Matter 1.6.1). |
| `cluster/spec/temperaturecontrol` | Package temperaturecontrol is the generated definition of the Matter TemperatureControl cluster (0x0056, revision 1), from the matter.js model at 2fc8945 (Matter 1.6.1). |
| `cluster/spec/temperaturemeasurement` | Package temperaturemeasurement is the generated definition of the Matter TemperatureMeasurement cluster (0x0402, revision 6), from the matter.js model at 2fc8945 (Matter 1.6.1). |
| `cluster/spec/thermostat` | Package thermostat is the generated definition of the Matter Thermostat cluster (0x0201, revision 11), from the matter.js model at 2fc8945 (Matter 1.6.1). |
| `cluster/spec/thermostatuserinterfaceconfiguration` | Package thermostatuserinterfaceconfiguration is the generated definition of the Matter ThermostatUserInterfaceConfiguration cluster (0x0204, revision 2), from the matter.js model at 2fc8945 (Matter 1.6.1). |
| `cluster/spec/threadborderroutermanagement` | Package threadborderroutermanagement is the generated definition of the Matter ThreadBorderRouterManagement cluster (0x0452, revision 1), from the matter.js model at 2fc8945 (Matter 1.6.1). |
| `cluster/spec/threadnetworkdiagnostics` | Package threadnetworkdiagnostics is the generated definition of the Matter ThreadNetworkDiagnostics cluster (0x0035, revision 3), from the matter.js model at 2fc8945 (Matter 1.6.1). |
| `cluster/spec/threadnetworkdirectory` | Package threadnetworkdirectory is the generated definition of the Matter ThreadNetworkDirectory cluster (0x0453, revision 1), from the matter.js model at 2fc8945 (Matter 1.6.1). |
| `cluster/spec/timeformatlocalization` | Package timeformatlocalization is the generated definition of the Matter TimeFormatLocalization cluster (0x002C, revision 1), from the matter.js model at 2fc8945 (Matter 1.6.1). |
| `cluster/spec/timesynchronization` | Package timesynchronization is the generated definition of the Matter TimeSynchronization cluster (0x0038, revision 2), from the matter.js model at 2fc8945 (Matter 1.6.1). |
| `cluster/spec/tlscertificatemanagement` | Package tlscertificatemanagement is the generated definition of the Matter TlsCertificateManagement cluster (0x0801, revision 1), from the matter.js model at 2fc8945 (Matter 1.6.1). |
| `cluster/spec/tlsclientmanagement` | Package tlsclientmanagement is the generated definition of the Matter TlsClientManagement cluster (0x0802, revision 1), from the matter.js model at 2fc8945 (Matter 1.6.1). |
| `cluster/spec/totalvolatileorganiccompoundsconcentrationmeasurement` | Package totalvolatileorganiccompoundsconcentrationmeasurement is the generated definition of the Matter TotalVolatileOrganicCompoundsConcentrationMeasurement cluster (0x042E, revision 5, derived from ConcentrationMeasurement), from the matter.js model at 2fc8945 (Matter 1.6.1). |
| `cluster/spec/unitlocalization` | Package unitlocalization is the generated definition of the Matter UnitLocalization cluster (0x002D, revision 2), from the matter.js model at 2fc8945 (Matter 1.6.1). |
| `cluster/spec/userlabel` | Package userlabel is the generated definition of the Matter UserLabel cluster (0x0041, revision 1, derived from Label), from the matter.js model at 2fc8945 (Matter 1.6.1). |
| `cluster/spec/valveconfigurationandcontrol` | Package valveconfigurationandcontrol is the generated definition of the Matter ValveConfigurationAndControl cluster (0x0081, revision 1), from the matter.js model at 2fc8945 (Matter 1.6.1). |
| `cluster/spec/wakeonlan` | Package wakeonlan is the generated definition of the Matter WakeOnLan cluster (0x0503, revision 1), from the matter.js model at 2fc8945 (Matter 1.6.1). |
| `cluster/spec/waterheatermanagement` | Package waterheatermanagement is the generated definition of the Matter WaterHeaterManagement cluster (0x0094, revision 2), from the matter.js model at 2fc8945 (Matter 1.6.1). |
| `cluster/spec/waterheatermode` | Package waterheatermode is the generated definition of the Matter WaterHeaterMode cluster (0x009E, revision 1, derived from ModeBase), from the matter.js model at 2fc8945 (Matter 1.6.1). |
| `cluster/spec/watertanklevelmonitoring` | Package watertanklevelmonitoring is the generated definition of the Matter WaterTankLevelMonitoring cluster (0x0079, revision 1, derived from ResourceMonitoring), from the matter.js model at 2fc8945 (Matter 1.6.1). |
| `cluster/spec/webrtctransportprovider` | Package webrtctransportprovider is the generated definition of the Matter WebRtcTransportProvider cluster (0x0553, revision 2), from the matter.js model at 2fc8945 (Matter 1.6.1). |
| `cluster/spec/webrtctransportrequestor` | Package webrtctransportrequestor is the generated definition of the Matter WebRtcTransportRequestor cluster (0x0554, revision 2), from the matter.js model at 2fc8945 (Matter 1.6.1). |
| `cluster/spec/wifinetworkdiagnostics` | Package wifinetworkdiagnostics is the generated definition of the Matter WiFiNetworkDiagnostics cluster (0x0036, revision 1), from the matter.js model at 2fc8945 (Matter 1.6.1). |
| `cluster/spec/wifinetworkmanagement` | Package wifinetworkmanagement is the generated definition of the Matter WiFiNetworkManagement cluster (0x0451, revision 1), from the matter.js model at 2fc8945 (Matter 1.6.1). |
| `cluster/spec/windowcovering` | Package windowcovering is the generated definition of the Matter WindowCovering cluster (0x0102, revision 8), from the matter.js model at 2fc8945 (Matter 1.6.1). |
| `cluster/spec/zonemanagement` | Package zonemanagement is the generated definition of the Matter ZoneManagement cluster (0x0550, revision 1), from the matter.js model at 2fc8945 (Matter 1.6.1). |
| `cluster/specserver` | Package specserver is the server runtime of the generated cluster definitions: what a cluster server derives from one definition of package cluster/spec plus the host's declared features and optional elements, the generic server built on it, its parts and the typed adapters the generated servers wrap (ADR 0033). |
| `cluster/wire` | Package wire holds the codec glue between the Interaction Model and the cluster servers (appcodec.go: the attribute-value and command-fields writers and readers a client or a bridge plugs into im). |
| `contract` | Package contract holds the port contracts between a host's domain model and the Matter bridge: the interfaces a data point implements to materialise as a bridged endpoint, the cluster-server surface the bridge dispatches through, and the measurement / eligibility classifications the host computes once and the bridge consumes. |
| `dcl` | Package dcl is the client of the CSA Distributed Compliance Ledger, with the behaviour of matter.js packages/protocol/src/dcl/ at 0ceb202d (ADR 0020 stage 6) — \[Client\] is DclClient.ts, \[OTAVersions\] the parts of DclOtaUpdateService.ts that answer whether a software version is in the ledger and with which checksum, \[VendorInfoService\] the vendor and product information, and \[Store\] the store a trust store is kept in between runs. |
| `eligibility` | Package eligibility answers two Matter-side questions that every host bridging to Matter has to answer the same way: what will Matter make of this source, and what will the ecosystem on the other end of the fabric make of the result. |
| `groups` | Package groups is the node's operational view of group communication: for every fabric, the group key sets in derived form (operational group keys, privacy keys, group session ids), the GroupKeyMap that binds a group to a key set, the group table that names the local endpoints of each group, the Groupcast cluster's per-group properties (multicast address policy, auxiliary-ACL flag), and the replay-protection state of received group messages. |
| `im` | Package im implements the Matter Interaction Model per Matter Core Specification §8, encoded as its §10. |
| `im/subscription` | Package subscription implements the Matter subscription state machine layered on top of the \[im\] message codecs. |
| `internal/aclrule` | Package aclrule is the access-control covering rule: whether an access-control entry's subjects name a requester, whether its targets cover an (endpoint, cluster) and which privileges its privilege grants. |
| `internal/caseauth` | Package caseauth tells a request that arrived over a CASE session apart, for the cluster servers that answer a command over CASE only (the connectedhomeip servers' \`authMode == Access::AuthMode::kCase\`). |
| `internal/changetx` | Package changetx is the call-scoped collector of one host set: the notifications a cluster server's SetAttributes makes while it applies one host set are collected in a \[Tx\] the call created on its own stack and passed to the setters it calls, and told once when the call closes it — one \[contract.Change\] to the change listeners, then one to the report listeners — so the bridge, which advances a cluster's DataVersion once per Change, advances it once for the set. |
| `internal/commissionbound` | Package commissionbound is the bound on a commissioning that controller.PairOptions.CommissionTimeout and client.CommissionOptions.CommissionTimeout set (go-fabric#554, #675): one implementation for both. |
| `internal/dclseam` | Package dclseam carries the one-way seam through which the commissioner's ledger machinery in controller/dcl reaches the internals of the ledger client in package dcl: the guarded client of a ledger-named download, the client of a host-configured request and, for the tests of the CRL and GitHub downloads, the test seam of the destination guard. |
| `internal/exchangeseam` | Package exchangeseam carries the one-way seams into client/exchange that are not public API. |
| `internal/interactionseam` | Package interactionseam carries the one-way seams into client/interaction that are not public API. |
| `internal/keysetrule` | Package keysetrule is the one rule of which epochs a group key set has: what a member takes of a KeySetWrite (cluster/core) is what a controller keeps to send with (controller.Groups). |
| `internal/metriclabel` | Package metriclabel holds the module's side of the metric attributes (contract.MetricAttributeKeys): the precomputed attribute sets the record sites pass to a contract.Metrics, the bookkeeping of a gauge kept per attribute set, the canonical key of a set and the check that a call carries exactly its name's keys. |
| `internal/moved` | Package moved tells which attributes of a cluster server a change moved: the server takes its \[State\] before and after, and reports and counts in its DataVersion what \[State.Since\] answers — nothing for a value that was set to what it was. |
| `internal/reportchunk` | Package reportchunk splits a ReportData interaction into messages, generated one report at a time: the chunker the device side (bridge) and the client stack's served reads (client/interaction) share ("generated chunk by chunk, as matter.js"). |
| `internal/subscriptionseam` | Package subscriptionseam carries the one-way seam through which the module's tests reach a subscription manager's engine tick, which is not public API: a test drives one tick at a time and waits for the reports it started, where production runs the manager's own ticker. |
| `internal/surfaceseam` | Package surfaceseam carries the one-way seam through which the surface/surfacetest support package gives a surface.Policies value a controller profile the register (notes/parity/controller\_profiles.md) does not list. |
| `internal/thobserve` | Package thobserve lets a certification test harness see the commands a node serves with their fields, as the Interaction Model decoded and answered them. |
| `internal/tracing` | Package tracing is the module's side of the tracing port (\[contract.Tracer\]): a \[Port\] each component holds, which costs a nil check and nothing else when no tracer is attached (rule T5), and the context rule of every span it begins (rule T2): of the context the tracer hands back only the values count, and a module request value is always the module's (\[hostcall.WithHostValues\]). |
| `internal/valuejson` | Package valuejson renders a decoded TLV value as JSON in matterjs-server's forms — the decode half of controller/client's JSON codec (client.DecodeJSON), shared with the node facade (node.AttributeValue.JSON, node.Event.JSON) so a node and a controller render one value alike. |
| `internal/vocabseam` | Package vocabseam carries the one-way seam through which the server runtime, cluster/specserver, reaches the unexported helpers of the model vocabulary, cluster/spec, that it shares with it (ADR 0033 decision 6): the held type of a relaxed constraint, the stored form of a value, the element-id check of a definition, the features-only view of a context and the probe of a Nullable. |
| `internal/wrapseam` | Package wrapseam carries the one-way seam through which a typed server — the generated &lt;cluster&gt;def.Server — is bound to the cluster server it types: by the device's typed accessors (device.ServerOf and the accessor of each declared cluster), by a generated declaration's hooks, and by this module's tests. |
| `surface` | Package surface holds the served surface of a node as a value, and the policies that decide it (ADR 0030 "The served surface is a value under policies"). |
| `thread/brdiscovery` | Package brdiscovery is a passive registry of the Thread border routers on the LAN, discovered over DNS-SD: a port of matter.js packages/thread-br-client/src/discovery/BorderRouterRegistry.ts at 2fc8945be. |
| `thread/netdiag` | Package netdiag collects the diagnostics of the Thread networks around: a \[Service\] finds each network's border routers in the registry of thread/brdiscovery, asks one of them for the network's nodes, keeps the result and tells it to its observers. |

### security-and-storage

23 packages.

| Package | Synopsis |
| --- | --- |
| `bdx` | Package bdx is the Bulk Data Exchange protocol (Matter Core §11.22): the message codecs, a \[Messenger\] over one exchange, and the transfer roles — the initiating receiver an OTA Software Update Requestor runs to download an image (\[Receive\]), the initiating sender a DiagnosticLogs server runs to hand over its logs (\[Send\], \[StartSend\]), and the responder an OTA Software Update Provider serves its images with (\[Responder\], \[Serve\]). |
| `bdx/otaimage` | Package otaimage reads and writes Matter OTA software image files (Matter Core §11.21.2): a fixed little-endian prefix — file identifier 0x1BEEF11E (uint32), total size (uint64), header size (uint32) — then the header as an anonymous TLV structure, then the payload. |
| `diag` | Package diag holds the diagnostic shapes both roles serve: the session snapshot (\[SessionDiagnostics\]), the trace's event (thingfabric.dev/go-fabric/diagevent.Event) and the trace's configuration (\[Diagnostics\]). |
| `diagevent` | Package diagevent keeps a bounded, in-memory trace of the Matter events that explain a failed pairing. |
| `icd` | Package icd holds the parts of the Intermittently Connected Device protocol both roles share and each role's runtime state: the Check-In counter, the device's active/idle mode machine, the Check-In back-off, the suppression of a Check-In a subscription covers, the device's registration table and its Check-In sender; and, for a client, the peer table that trial-decrypts a received Check-In, the schedule of a peer's active mode and the peer's wakefulness a held interaction or a parked subscription waits on. |
| `icd/checkin` | Package checkin is the Check-In Protocol message codec and its counter validation (Matter Core §4.22.3), the payload an intermittently connected device sends unsecured as Secure Channel opcode 0x50 and a registered client decrypts with the key it registered. |
| `internal/attestseam` | Package attestseam carries the one-way seam through which fabrictest makes attestation material under an authority of a test's own: secure/attestation makes it public for the CSA's test authority and test signer alone. |
| `internal/sealseam` | Package sealseam carries the one-way seams through which the controller reaches the seal of the two stores it keeps on one database — store's and its node registry's (controller/client/sqlstore) — where one operation must span both: the factory reset drops the registry's seal mark once the registry is empty, and controller.Reseal moves both stores to a new sealer in one transaction. |
| `internal/sessionseam` | Package sessionseam carries the one-way seam into the session table of secure/operational that is not public API: the install of a session under a chosen id, which only a test fixture may ask for. |
| `internal/storeseam` | Package storeseam opens a SQLite store that tells of its calls under way. |
| `internal/writetx` | Package writetx runs a schema upgrade step under SQLite's write lock: a step that looks before it writes looks again there, so of two upgrades of one database the later one finds the work done. |
| `secure` | Package secure is the root of the module's security packages and holds no code of its own: the Matter Secure Channel and its handshakes live in the packages below it. |
| `secure/aesccm` | Package aesccm implements AES-CCM-128 with a 13-byte nonce and a 16-byte tag — the AEAD primitive Matter uses for Secure Channel frame encryption per Matter Core Specification §4.8.1. |
| `secure/attestation` | Package attestation builds the Device Attestation chain (PAA → PAI → DAC) and the Certification Declaration (CD) the bridge presents to commissioners. |
| `secure/channel` | Package channel implements the Matter Secure Channel session wrapper per Matter Core Specification §4.8.1. |
| `secure/mattercert` | Package mattercert decodes and verifies Matter Operational Certificates (NOC, ICAC, RCAC) per Matter Core Specification §6.5. |
| `secure/operational` | Package operational wires the CASE handshake (Sigma) into the secure-channel session layer. |
| `secure/sessionparams` | Package sessionparams is the Matter SessionParameters structure the secure-channel handshakes exchange: Sigma1's initiatorSessionParams, Sigma2's and Sigma2\_Resume's responderSessionParams, and the PASE PBKDFParamRequest / PBKDFParamResponse fields of the same tag (5). |
| `secure/setup` | Package setup encodes Matter Onboarding Payloads per Matter Core Specification 1.6.1 §5.1.4 (Manual Pairing Code) and §5.1.3 (QR Code). |
| `secure/sigma` | Package sigma implements Matter CASE (Certificate-Authenticated Session Establishment) per Matter Core Specification §4.14.2. |
| `secure/spake2` | Package spake2 implements SPAKE2+ over P-256 per Matter Core Specification §3.10 (which itself profiles RFC 9383). |
| `store` | Package store persists the Matter bridge's operational state: fabrics, node identities (NOC chain + private key + IPK), group keys, and access-control lists. |
| `store/memstore` | Package memstore is the in-memory implementation of the persistence port \[store.Port\]: the second implementation beside SQLite's \[store.Store\], held to the same contract by store/storetest. |

### transport

9 packages.

| Package | Synopsis |
| --- | --- |
| `internal/memnet` | Package memnet is the module's in-memory datagram network: sockets addressed like UDP whose datagrams travel over channels, so a reader blocks on a channel and nothing else. |
| `mdns` | Package mdns advertises the Matter bridge over mDNS / DNS-SD per Matter Core Spec §4.3. |
| `transport` | Package transport names what the layers above the wire need from a Matter transport, independent of which one carried a message: the connection a request arrived on, so the reply goes back on it. |
| `transport/btp` | Package btp implements the Bluetooth Transport Protocol (Matter Core Specification §4.19): the codec of the handshake and the data segments, and the session that fragments Matter messages into segments, reassembles them, numbers and acknowledges them inside a receive window and closes the session on a protocol violation or a missed acknowledgement. |
| `transport/message` | Package message implements the Matter Message Header and Protocol Header framing per Matter Core Specification §4.4. |
| `transport/mrp` | Package mrp implements the Matter Message Reliability Protocol per Matter Core Specification §4.12. |
| `transport/route` | Package route names the carrier a Matter session runs on: its transport, the peer's address on it and, for a connection, which connection. |
| `transport/tcp` | Package tcp implements the Matter TCP transport: the length-framed stream Matter uses for large payloads (Matter Core Specification §4.15). |
| `transport/udp` | Package udp implements the Matter UDP transport per Matter Core Specification §4.1.1.2. |

### foundation

34 packages.

| Package | Synopsis |
| --- | --- |
| `clock` | Package clock is the module's one time port: the current time, one-shot timers and tickers behind an interface, so that a test can drive every interval of the stack — MRP retransmission, the acknowledgement pump, the subscription reporting loop, commissioning windows, cluster timers — by hand instead of waiting for the wall clock. |
| `clock/clocktest` | Package clocktest is the test clock of the module: \[Fake\], a \[clock.Clock\] whose time moves only when the test moves it. |
| `datatype` | Package datatype holds the Matter identifier types: one named Go type per identifier that crosses the Interaction Model, a report or a cluster field — \[ClusterID\], \[AttributeID\], \[CommandID\], \[EventID\], \[EndpointNumber\], \[FabricIndex\], \[NodeID\], \[DeviceTypeID\], \[VendorID\], \[GroupID\], \[FabricID\], \[EventNumber\] and \[DataVersion\] — and one per transport identifier of the message and protocol headers: \[SessionID\], \[ExchangeID\] and \[MessageCounter\]. |
| `diagreport` | Package diagreport is the diagnostic report: one versioned record per operation (schema \[SchemaID\]), the diagnosis read from it, and its two renderings — the full report a host keeps locally or hands to an assistant, and the public one fit for an issue tracker. |
| `internal/aclsubject` | Package aclsubject is the match of one access-control subject against a requester: a node id, or a CASE Authenticated Tag (CAT) written as a subject id. |
| `internal/attestcert` | Package attestcert parses an attestation certificate by its role: a DAC, a PAI, a PAA or a CD signer, each with the extensions and the profile matter.js asks of it (Certificate.parseAsn1Certificate and Paa/Pai/Dac.fromAsn1, packages/protocol/src/certificate/kinds/Certificate.ts and AttestationCertificates.ts at effbe2151), on top of crypto/x509's parser. |
| `internal/attestids` | Package attestids reads the Matter vendor and product id of an attestation certificate's distinguished name — the one implementation of that rule. |
| `internal/clockvar` | Package clockvar holds a \[clock.Clock\] that a component's SetClock may replace while its goroutines read it: an atomic pointer, so a reader never needs the component's own lock (some read it while holding that lock, which a mutex-guarded clock would deadlock on). |
| `internal/dclguard` | Package dclguard holds what the ledger client in package dcl and the commissioner's downloads in controller/dcl share about the destination guard of a ledger-named download and the bound on an answer: plain values both import, so neither reads them through a seam (the CRL download and the GitHub fallback stayed with the commissioner, the guard with dcl). |
| `internal/deepcopy` | Package deepcopy holds the one list copy the cluster servers share: a list of generated values copied entry by entry through each entry's generated Clone (clustergen), so a list a server hands out or takes in shares no list, octet string or pointer with the state it serves. |
| `internal/der` | Package der is the module's one decoder of DER as a tree of nodes, for input nobody vouches for: a device's attestation certificates and Certification Declaration (controller/attestation) and a CRL from the network (controller/dcl). |
| `internal/forward` | Package forward has the switches of behaviour that is written before the specification revision it belongs to is out. |
| `internal/hostcall` | Package hostcall is the entry of a host call: the context a host hands a method that changes module state — a generated typed server's Set, MarkChanged and Record&lt;Event&gt;, a kit server's host mutator, specserver's SetAttributes and EmitEvent — passes \[Enter\] before any of the call's work sees it (issue #811). |
| `internal/idvalue` | Package idvalue turns the Matter identifier types of package datatype back into the plain integers they are on the wire, for the code that dispatches on a value's dynamic Go type: the attribute value writers, the numeric coercions of a written value and the store's sealing. |
| `internal/inflight` | Package inflight counts the work a host's stack has in hand, so a test site that paces the stack on a fake clock moves the clock only while the stack has none: a datagram read and not yet handled, a message an exchange took and its reader has not finished with, a report queued and not yet sent, a host callback queued, a node's start in progress. |
| `internal/logattrs` | Package logattrs states the peer, the session, the exchange and the request a log line is about, under the keys of docs/guides/observability.md: the client stack, the BDX responder and the cluster servers name one exchange with the same attributes, so a reader can correlate their lines. |
| `internal/netiface` | Package netiface holds a role to network interfaces the host names: which names are valid, which interfaces they are now, and which addresses may be dialled. |
| `internal/netwatch` | Package netwatch notices changes of the host's network interfaces by comparing a snapshot of them at an interval — matter.js Network.interfacesChanged (packages/general/src/net/Network.ts:142-215 at 2fc8945be). |
| `internal/observe` | Package observe is the one observer form of the module: the host callbacks of one event, registered with an \`On…(fn) (stop func())\` method and run in registration order, each guarded so that a panicking callback is logged and the others still run (ADR 0025 principles 8 and 10). |
| `internal/ordered` | Package ordered is the module's map that iterates in the order its keys were added, for the tables whose order is seen: on the wire, in a list a host reads, or in the order callbacks run. |
| `internal/outbox` | Package outbox tells what an owner decided under its lock once the lock is released, in the order it was decided. |
| `internal/pairsignal` | Package pairsignal carries the device side's diagnostic signals from where they happen — the bridge's PASE responder and invoke path, the root's GeneralCommissioning fail-safe, the Wi-Fi NetworkCommissioning server, the CASE responder, the subscription reporter, the fabric teardown and the operational advertisement — to the node's diagnostic recorders: the pairing recorder (node/diagreport.go) and the reachability recorder (node/diagreport\_reach.go), which share one sink — and the OTA signals of both roles (cluster/core's provider and requestor, the controller's update manager) to the ota recorders (internal/diagrecord/ota.go). |
| `internal/portbind` | Package portbind classifies a listen error for the UDP/TCP port pair the bridge and the controller bind: \[Taken\] reports whether the TCP listener failed because its port cannot be bound while another port might be, the condition on which an auto-assigned pair is bound again (bridge openTransports, controller bindTransports). |
| `internal/restticker` | Package restticker is the ticker of a loop that polls while it has work and rests while it knows when the next work is due: the subscription engine's and the bridge's acknowledgement pump's. |
| `internal/serialqueue` | Package serialqueue is the serial callback goroutine of the facade's \`…Async\` callbacks: a device's (device) and the node's own (node's OnDiagnosticEventAsync). |
| `internal/serverlife` | Package serverlife is the background work one cluster server owns: a context of the server's own, which the work a command starts after its answer runs under, and the goroutines that run it. |
| `internal/sessionturn` | Package sessionturn carries the turn of a session's message through the context its handler runs under: of a session's messages the bridge handles one after the other (bridge/session\_order.go), and a handler that waits for something other than the session's next message — the peer's answer on the same session, a held WebRTC signal — hands the turn on first, so the message it waits for is not queued behind it. |
| `internal/specbase` | Package specbase holds the helpers the cluster vocabulary (cluster/spec) and the server runtime (cluster/specserver) share that name no cluster/spec type: plain functions and a constant both packages import, so the runtime reads them without the vocabulary's seam (internal/vocabseam), which keeps only the helpers whose signature or body needs a cluster/spec type (ADR 0033 decision 6). |
| `internal/valueenc` | Package valueenc runs one value encoder in isolation: on an encoder of its own, under a recover, and judged by what it wrote. |
| `logring` | Package logring keeps the newest log records of a process in memory so a host can show them, for example in a diagnostics page of its own UI. |
| `parity` | Package parity provides the matter.js HEAD schema snapshot to all matter-side parity tests in one embed location. |
| `schema` | Package schema exposes typed Go lookups for Matter cluster and device-type metadata extracted from matter.js HEAD. |
| `thread` | Package thread is the module's codec for the Thread operational dataset and the MeshCoP TLV stream it is written in (Thread spec §8.10), and the data model of a Thread node's diagnostics: the dataset a controller hands a Thread device in AddOrUpdateThreadNetwork, and the dataset a Thread Border Router serves and is given (ADR 0027). |
| `tlv` | Package tlv implements the Matter TLV (Type-Length-Value) codec per Matter Core Specification Appendix A. |

<!-- END GENERATED -->
