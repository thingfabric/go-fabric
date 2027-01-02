# Host ports

A host reaches the module through ports: interfaces it implements,
configuration fields it fills, and calls that attach a collaborator. This
page lists them by where they live. For each port it says what the port
does and what happens when you leave it out.

Two failure modes recur, and they are not interchangeable:

- **Fails closed**: the request is refused. A controller at least sees a
  denial.
- **Silent**: the reply looks well-formed, and the missing behaviour never
  shows up as an error anywhere.

A port's error is the answer of the request that called it: a
`contract.StatusError` answers its status (and cluster status), as does an
error carrying an IM status (`im.StatusCodeError`); any other error answers
`FAILURE`. Where a row below says "an error answers with its status", this
is what it means.

What stays public below the facade, and what going around it costs, is
on [Advanced seams](advanced-seams.md).

*Source: `bridge/bridge.go` (package doc).*

## `contract/`: what a device and a server implement

`contract/` imports the standard library and `datatype/` (the typed Matter
identifiers, a leaf package without imports) only. A host type that implements
these interfaces does not drag the host's dependencies into the module.

### Endpoints and cluster servers

| Interface | Implemented by | What it does | When absent |
| --- | --- | --- | --- |
| `EndpointSource` | a host device | device type and cluster servers of one bridged endpoint | the source is not an endpoint |
| `ClusterServer` | every server | describe; read with the reader's context (`contract.SubjectOf(ctx)`: on a request the requester with the FabricFiltered flag and the accessing fabric; the node's own read, `contract.InternalSubject()`, sees every fabric's entries whole, a read without a subject what a request without a fabric sees, and on a request `(nil, false)` for a fabric-scoped attribute answers `FAILURE`); write, naming the attributes the write changed (the written one when its value moved, any other it moved with it, none for the held value — a write that changed nothing advances no DataVersion and is reported to no subscriber; a write of Acl, Extension or GroupKeyMap by the node itself is the list of all fabrics, each entry under its own FabricIndex); invoke | required |
| `ClusterDescription` | the value `MatterDescribe` returns | the cluster id; the attributes (AttributeList and the wildcard expansion), accepted and generated commands, events; the reportable attributes and those an `AttributeChangeNotifier` reports only itself (quieter "Q" attributes, left out of the before/after comparison after a command); privileges above the data model's (read, write, invoke — they can only raise it); timed commands (they join the generated table `schema.VersionProfile.IsTimedInvoke`, never drop from it); the fabric scope of the attributes of a cluster outside the schema snapshot; a read condition of the server's own (`ReadAccess`); `FilteredRead` for a server whose read honours the fabric filter — a list-append write of a fabric-scoped list whose entries do not encode themselves takes its filtered read as the writer's entries, and answers `FAILURE` without it; `KeepInstance` for a materialised server that holds state | every list is the whole set: an attribute it leaves out answers `UNSUPPORTED_ATTRIBUTE` without the server being read, a command it leaves out `UNSUPPORTED_COMMAND`, an event path it leaves out `UNSUPPORTED_EVENT` (`endpoint/dispatcher.go`, `readOne`, `Invoke`, `EventPathStatus`) |
| `ServerBase` | a server without writable attributes or without commands, embedded | refuses every write (`UNSUPPORTED_WRITE`) and every command (`UNSUPPORTED_COMMAND`) | the server writes its own refusal |
| `ClusterDataVersion` | a server | the cluster's DataVersion on the root and the Aggregator | the endpoint keeps the cluster's DataVersion, on the root and the Aggregator too, and advances it on every change the stack sees; a bridged endpoint's DataVersion is the endpoint's own, kept per cluster, whatever the server implements (`endpoint/dispatcher.go`, `clusterDataVersionFor`) |
| `Lifecycle` | a server with its own timers or background work | `MatterStart(ctx)` when the bridge serves it (Start, every reassembly that carries it; idempotent), `MatterClose(ctx)` when it leaves the topology or the bridge stops: its timers stop, its background work is cancelled and waited for until ctx is done. A close error at `Stop` makes `Stop` return `ErrStopIncomplete` joined with it; a start or close error at a reassembly is logged | timers and background work outlive the server's use |
| `EventReceiver` | a server that emits events | receives the bridge's `EventEmitter` at assembly | the server cannot emit events |
| `IdentifyHandler` | a host device (an `EndpointSource`); the device layer's `Device` implements it for `HandleIdentify` and `HandleTriggerEffect` | `MatterIdentify` hears the Identify command, an IdentifyTime write and — with 0 — the end of the countdown; `MatterTriggerEffect` the TriggerEffect command — while the server identifies, the effect ends the countdown first: FinishEffect sets IdentifyTime to 1 without calling the host, StopEffect calls `MatterIdentify` with 0 instead of `MatterTriggerEffect`, any other effect calls `MatterIdentify` with 0 and then `MatterTriggerEffect` (matter.js and the CHIP SDK do the same). An error refuses the command or the write with its status and leaves IdentifyTime as it was. `MatterIdentify` and `MatterTriggerEffect` run with the server's IdentifyTime queue held (a request and the countdown's tick run one after the other): it must not set IdentifyTime on the same server from inside the call — a write or the Identify command there waits for the queue the call holds and never returns — and it should return promptly, because the countdown does not tick while it runs. Removing the endpoint does not wait for it: the server closes while a `MatterIdentify` is still running, so the handler may take a lock held across the removal | the assembler's Identify server counts IdentifyTime down and accepts both commands without telling the host |
| `DeviceGate` | a host function: `device.Options.DeviceGate`, or `endpoint.Spec.DeviceGate` without the device layer | asked before RecallScene, Identify, TriggerEffect and a write of IdentifyTime reach the device. An error refuses the request with its status (FAILURE for an error without one) and leaves the current scene and IdentifyTime as they were. It is called for each request, by several at once, and returns promptly; for Identify the IdentifyTime queue is held, so it does not set IdentifyTime on the same server | the requests are refused with FAILURE while the device is not reachable; a part takes the rule of the device it belongs to |

### Change reporting

| Interface | Implemented by | What it does | When absent |
| --- | --- | --- | --- |
| `AttributeChangeNotifier` | a server that holds its state | names exactly the attributes that changed; the bridge advances the DataVersion and reports only those | see `ChangeNotifier` |
| `ChangeNotifier` | a host source, or a cluster server that forwards its port's notifier | "something changed", without naming what: the bridge reads the reportable attributes of the notifier's own clusters on the endpoint again and compares each with the value it read last. Only the attributes whose value moved are reported, and each of their clusters advances its DataVersion once per notification; a quieter ("Q") attribute's change advances the version at once and its report goes through its throttle; a notification that moved nothing advances and reports nothing. A notification that arrives while a command runs against the cluster, or while a controller's write is applied to the endpoint, is held and counted with that command or write. A root server's notifier is not compared, and is held for a command only: its fire advances the cluster's version and marks every attribute the server lists as reportable (`bridge/subscribe_wiring.go`, `wireMeasurementNotifier`, `wireRootNotifiers`; `bridge/write_hold.go`) | **silent**: subscriptions carry only empty keep-alives, and Apple Home shows the sensor as not responding |

### Measurements and classification

| Interface | Implemented by | What it does | When absent |
| --- | --- | --- | --- |
| `MeasurementSource` | a host sensor | its measurement class; the assembler picks the cluster and the device type | the source is no measurement |
| `FloatMeasurementSource`, `BoolMeasurementSource` | a host sensor | the reading, and whether one was observed yet. A float reading is read on every read. A boolean reading (Contact, Leak, Occupancy) is stored into the server that holds the attribute — `measurement.HeldBooleanState`, `sensing.Occupancy` — when the server is built, when the bridge starts it and on every notification of a source that is a `ChangeNotifier` until the bridge closes it (`MatterStart` … `MatterClose`); a reading not observed is false (unoccupied), and the server's event follows the attribute. The endpoint keeps the instance; a new source under the same key gets a new one, and the bridge closes the replaced one | — |
| `ElectricalReadings` | a host meter | the consolidated electrical readings | — |
| `MeasurementMaterializer` | a host (with `RegisterMeasurementKind`) | the servers of a measurement kind the module does not ship | — |
| `EligibilitySource` | a host model | whether and how fully a data point maps to Matter | the classifier treats it as unmappable |
| `SwitchEventEmitter` | the module (`cluster/switch.Server`) | the press gestures a host narrates (InitialPress, ShortRelease, LongPress, LongRelease); handed to a source with `WireMatterSwitchHandler` | — |
| `SwitchPositionSink` | the module (`cluster/switch.Server`) | the positions a host reports (`SetRawPosition` debounced, `SetCurrentPosition`); the server derives every Switch event, multi press included, as matter.js `SwitchServer.ts` does; handed to a source with `WireMatterSwitchPositions` | a source without either method reports no press |

### Radios

A device-side host that commissions over Bluetooth LE and joins Wi-Fi
supplies its radios; what goes on the air — the BTP session, the
advertisement's bytes and schedule, when the node is on the radio — stays
in the module.

| Interface | Implemented by | What it does | When absent |
| --- | --- | --- | --- |
| `GATTPeripheral` (`GATTService`, `BLEAdvertisement`, `BLEConnection`) | the host's BLE stack: `bletest.Peripheral.Radio` in tests; `ble/bluez.NewPeripheral` on Linux | registers the Matter GATT service (C1, C2, C3) before the node advertises — a refusal is `StartBLE`'s error —, advertises the payload the node gives and hands each central's connection to the node | no BLE: the node is commissionable over IP only and its QR code says so |
| `WiFiDriver` | the host's Wi-Fi stack: `wifi/wpasupplicant.New` on Linux, the reference daemon's `--wifi-sim` in tests | scans and joins the network a commissioner provisions | NetworkCommissioning serves the Ethernet feature |
| `WiFiInterfaceSwitcher` (optional on a `WiFiDriver`) | a host Wi-Fi stack that can switch its interface on and off | switches the interface a controller's write of `InterfaceEnabled` names; the attribute takes the value once the driver switched | `InterfaceEnabled` stays true: a write of false answers `INVALID_ACTION` |

*Source: `contract/doc.go` (package doc), `contract/ble.go`, `contract/wifi.go`, `contract/description.go` (`ClusterDescription`, `ServerBase`), `contract/matter.go` (`EndpointSource`, `ClusterServer`, `MeasurementMaterializer`, `RegisterMeasurementKind`, `MeasurementSource`, `ChangeNotifier`, `AttributeChangeNotifier`), `contract/switchevents.go` (`SwitchEventEmitter`, `SwitchPositionSink`).*

## `node.Config`: the facade's ports

| Field | What it does | When nil or zero |
| --- | --- | --- |
| `Store` | one of three variants: `node.StorePath` (a SQLite file the node opens and closes), `node.StoreDB` (a database the host opened and keeps), `node.StorePorts` (the host's own credential and endpoint-number stores, both required); a `Sealer` excludes a `Credentials` override | `Config.Validate` refuses the configuration, as it refuses a variant without its required field |
| `Network.MDNS` | how the node publishes over DNS-SD, one of three variants: `node.MDNSResponder` (the module's responder, with `HostName` and `Interfaces`), `node.MDNSOff{}`, or `node.MDNSAdvertiser{Advertiser: …}` with the host's advertiser. An advertiser's its contract carries `Enabled`, the broadcast events matter.js drives — `ServiceConnected` (a CASE session ends the operational broadcast), `ServiceDisconnected` and `ServiceRetransmission` (a session teardown, a terminated subscription and an MRP retransmission resume it, for the session's fabric's operational service only) — `TriggerReannounce(ctx)` (`Node.TriggerReannounce`) and `Err`, the failure that stopped its network path (`Node.DiagnoseMDNS` reports it as `advertiser_failed`) | nil is the node's own `mdns.Responder` with its defaults; `node.MDNSOff{}` is `mdns.NewNoop()`, which implements the events empty: nothing is discoverable, and the bridge logs `matter.mdns.commissioning_not_advertised` |
| `Attestation` | DAC, PAI and Certification Declaration, one of three variants: `node.AttestationFromFiles` (a chain on disk `New` loads), `node.AttestationMaterial` (a chain whose DAC signer is a `crypto.Signer`, and a CD, in memory), `node.AttestationProvider` (asked on a commissioner's first request) | the CSA test chain and test CD: pairable everywhere, not shippable |
| `OperationalKeystore` | the node's operational key of each fabric (`contract.OperationalKeystore`): a host that keeps it in a secure element, an HSM or a key service brings one, and the key never enters the node — CSRRequest draws it there, CASE and SignVIDVerificationRequest sign through it ([ADR 0038](../adr/0038-operational-keystore-port.md)) | the keys stay in the store's identity rows, sealed when the store seals |
| `Health` | the listener probe on the node's clock; `Node.Health` returns the last verdict | no probe |
| `OTA` (`OTAConfig`) | mounts the OTA Software Update Requestor; `Applier`, mandatory, carries out an update and asks the user's consent; `CanConsent` declares that the node can ask; `TransferProtocols` adds the HTTPS download, whose GET goes through `HTTPClient` | no requestor. A nil `Applier` fails `node.New` (`node.ErrOTAApplierRequired`); the reference daemon's (`examples/reference-bridge/ota.go`) validates the image and keeps it under `Dir/applied`. `CanConsent` false ignores an update that needs consent. Empty `TransferProtocols` announces BDX alone, and a list without `OTADownloadBDXSynchronous` fails the build; a nil `HTTPClient` is the module's client, which connects to public addresses only (for images on the local network the host passes its own) and follows a redirect only to an `https://` target; a host's client keeps its own rule for both |
| `OTAProvider` | serves OTA images over BDX from an OtaProvider endpoint; `Manager` owns the requestors' update attempts and decides their queries and applies | no provider (also with a nil `ImageSource`). A nil `Consent` declines an image that needs consent; a nil `Manager` is the default manager the node builds (`core.NewOTAStandaloneManager` with the peers' session activity), which queues no update, applies after `ApplyDelay` (zero: at once) and delegates no consent unless `DelegateConsentToRequestor` is set |
| `CommissionerControl` | mounts CommissionerControl on the Aggregator; `Approver` and `Commissioner` are required | no server |
| `Network.OpenListener` | opens the node's UDP listener in place of binding `Network.Listen`: a socket the host bound itself, a userspace one, or an in-memory network's (`udp.NewFromConn` over a `udp.PacketConn`); UDP only — beside `Network.TCP.Incoming` `New` fails (`bridge.ErrOpenListenerWithTCP`) | the node binds `Network.Listen` |
| `Client.OpenListener`, `PeerClient` | `ClientConfig.OpenListener` opens a client stack's socket in place of binding its `Listen`; `PeerClient` configures the client stack the node builds for its own peer path without `Config.Client` — socket (`Listen`, `OpenListener`) and DNS-SD cache (`Names`) | an ephemeral socket on every address and a DNS-SD cache of the node's own |
| `Network.GATT` | the node's Bluetooth LE radio (`contract.GATTPeripheral`): while the node has no fabric its own window is advertised over BLE and PASE is served over BTP; the QR code carries the BLE discovery bit ([Operations](operations.md#ble-commissioning)) | no BLE; the node never touches a radio |
| `Network.WiFi.Driver` | the node's Wi-Fi radio (`contract.WiFiDriver`): mounts NetworkCommissioning with the Wi-Fi feature in place of the Ethernet one; the committed network is kept in the node's store and rejoined at `Start` and, with a backoff, whenever a join left the node off it, and a successful join re-announces the node's DNS-SD records at once ([Operations](operations.md#wi-fi-provisioning)) | NetworkCommissioning serves the Ethernet feature |
| `Network.WiFi.Reporter` | mounts WiFiNetworkDiagnostics and states the RootNode condition WiFi | no Wi-Fi diagnostics. EthernetNetworkDiagnostics is always mounted, with every link value null. A `Network.WiFi` with neither `Driver` nor `Reporter` is refused |
| `Client` | the node's client stack, which the Binding entries reach other nodes through | no client stack. A Binding entry that names a node is dropped |
| `TimeSynchronization` | `node.TimeSynchronizationOff{}` leaves the cluster off the root; `node.TimeSynchronizationFeatures` (`Features`, `PlatformTime`, `NTPClient`, `PeerReader`) mounts it with the features `Features` selects: the host clock as a time source, the NTP query the time client falls back to, the read of the trusted time source's node | nil mounts the cluster with UTCTime and Granularity alone; the host clock is the source (MixedNTP, milliseconds) while past the Matter epoch; no NTP fallback (TimeFailure); the node's own reader over `Client`, none without it ([Time synchronization](../getting-started/device.md#time-synchronization)) |
| `EndpointState` | scene tables and bridged NodeLabels, kept by the host; a refused save answers the controller FAILURE | the facade's own, in the settings table (`NewEndpointState`) |
| `Groups` | the group state, for a host with its own assembler | the facade builds one over the credential store |
| `Snapshotter` | the host's own `bridge.Snapshotter`. The topology it returns comes from an `endpoint.Assembler` over the host's `endpoint.Spec`s; `Endpoint` and `Topology` are read-only to a host | the facade's Aggregator under one scope |
| `AggregatorServers` | extra servers on the Aggregator (an Actions server, say) | none |
| `AggregatorIdentify` | the Aggregator's IdentifyType (`Type`) and the host's handler of its Identify server (`Handler`) | IdentifyType None, no handler; a `Type` outside the enum fails `Config.Validate` |
| `Observers` | the host's callbacks on fabric, commissioning and window events; `Node.Observe` (inline) and `Node.ObserveAsync` (queued) register more on a running node, each after these, in registration order, until its unsubscribe | nothing observes. An observer's panic is logged, never returned |
| `Metrics` | the node's named counters and gauges ([Observability](observability.md)); `node/metrics/expvar` publishes them on expvar | nothing recorded |
| `Diagnostics` | the capacity of the diagnostic trace (`Node.DiagnosticEvents`) | 256 events |
| `TestEventTriggers` | the GeneralDiagnostics TestEventTrigger enable key (`EnableKey`) and the host's own handlers (`Handlers`, `contract.TestEventTriggerHandler`): a trigger that passed the key check goes to every server of the topology that handles triggers, then to these | TestEventTrigger disabled |
| `RotateUniqueIDs` | the development rotation of the UniqueIDs, per node: a salt drawn at `node.New` mixes into the root's and the bridged endpoints' UniqueIDs, and the pinned UniqueID is neither read nor written | stable UniqueIDs |
| `Logger` | the node's logger; the attribute keys and event names are in [Observability](observability.md) | `slog.Default()` |

Ports the facade leaves to the host are reached through `Node.Root()` and
`Node.Bridge()`:

- the PowerSource endpoints of PowerSourceConfiguration;
- the bridge's `SetOnReassembled` hook.

A fabric's installation (AddNOC) reaches the host through
`Observers.OnFabricAdded`; the bridge has no hook for it.

Registering a callback on an event the facade observes itself, such as
`OperationalCredentials.OnFabricRemoved`, adds to the facade's handler,
which runs first; `Observers` is the facade's form of the same events.

*Source: `node/config.go` (`Config`, `Network`, `Store`, `StorePath`, `StoreDB`, `StorePorts`, `Attestation`, `TimeSynchronization`, `AggregatorIdentify`, `OTAConfig`), `node/mdns.go` (`MDNS`, `MDNSOff`, `MDNSAdvertiser`, `MDNSResponder`), `node/client.go` (`Client`), `node/ota_provider.go` (`OTAProviderConfig`), `node/commissioner_control.go` (`CommissionerControlConfig`), `node/observers.go` (`Observers`), `node/persist.go` (`NewEndpointState`), `node/root.go` (`buildRootOptional`, `unknownEthernet`), `node/doc.go` (package doc), `bridge/bridge.go` (`Bridge.Stop`).*

## `controller.Config`: the controller's ports added in v0.13.0

| Field | What it does | When nil or zero |
| --- | --- | --- |
| `OTA` (`controller.OTAConfig`) | the OTA push: the update manager (`Controller.SoftwareUpdates`) over an image store (`Images`, nil is an in-memory one without ledgers), with the OTA provider served at `controller.OTAProviderEndpoint` of the controller's own tree and its BDX responder (`Controller.BDX`) | no OTA push, no provider endpoint |
| `Camera` (`controller.CameraConfig`) | the controller side of Matter cameras: the Camera Controller endpoint (`controller.CameraControllerEndpoint`) with a WebRtcTransportRequestor the fabric's cameras reach (`Controller.CameraRequestor`, `Controller.OnCameraSignal`) | no camera endpoint |
| `GroupTransport` (`groups.MulticastTransport`) | the transport group messages leave on (`Controller.Groups`) | the controller's own UDP socket |
| `TCP` (`controller.TCPConfig{Incoming, Outgoing, MaxInboundConnections}`) | a TCP listener (`Controller.TCPAddr`), holding at most `MaxInboundConnections` connections (zero is 256), and the TCP initiator | UDP only |
| `TransportPreference` | the transport each peer prefers | UDP |
| `PeerTiming` (`*client.Timing`) | the peer set's connection timing, overriding the defaults field-wise (a zero field keeps its default; a negative `ProvenAddressRetention` retains nothing) | `client/peer.DefaultTiming` |
| `Networks`, `OwnNetworkProfile` | the network profiles' defaults and the profile our own MRP margin comes from | matter.js's defaults (`peer.DefaultTemplates`); `fast` |
| `Advertise`, `Advertiser` | the `_matterd._udp` commissioner record, and the advertiser publishing it and the controller's operational record (always) | no commissioner record; `mdns.NewResponder()` |
| `Diagnostics` (`diag.Diagnostics{Capacity}`) | the size of the diagnostic trace (`Controller.DiagnosticEvents`, `Controller.OnDiagnosticEvent`) | 256 events |
| `Metrics` (`contract.Metrics`) | the named counters and gauges (`controller.Metric…`) | nothing recorded |
| `MaxReportBytesPerSession` | the bound on the report chunks a session's interactions with a paired node (the commissioning steps' included) hold while the rest arrive (`interaction.ErrReportTooLarge` past it; [limits](limits.md)); negative is `controller.ErrConfiguration` | `interaction.DefaultMaxReportBytesPerSession` (16 MiB) |
| `MaxImageBytesPerNode` | the bound on what one paired node's reports leave in the controller's image of it and in `DB` — the image is charged its values' stored bytes and what each endpoint, cluster, attribute and TLV element holds in memory: a report that would raise the image above it is not applied, an image stored above it is cut back to what the node's structure names when it loads ([limits](limits.md)); negative is `controller.ErrConfiguration` | `client.DefaultMaxImageBytesPerNode` (32 MiB) |

`controller/commissioner.Context.Scanners` (`CommissionedScanner`) are the
scanners told to forget a device once it is commissioned; nil is none.

## `bridge`: the `Attach…` and `Set…` ports

The facade attaches all of these. A host that drives `bridge/` directly
attaches them itself, in this order. Each port is **required** — `Start`
fails without it, before it assembles the topology or binds a socket, with
the port's own error (each wraps `bridge.ErrPortMissing`, and every missing
port is named) — or **optional**, and then the table says what a skip
costs. From the moment `Start` begins the required ports are fixed: their
`Attach…` returns `bridge.ErrRequiredPortFixed` and changes nothing — a
replacement and a removal (nil) alike; a `Start` that failed gives them
back. `bridgetest.AttachRequiredPortsUnenforcedACL` attaches the required ones for a
test — with `endpoint.UnenforcedACL` as the ACL lister, as its name says, so
never as production wiring.

### Before `Start`

These are read once at `Start`, or feed a component `Start` builds.

| Port | Required | What it does, or what a skip costs |
| --- | --- | --- |
| `AttachACLLister` | yes, `ErrACLListerMissing` | the ACL the dispatcher grants operational (CASE) requests from, as `contract.ACLEntry` values. `core.StoredACL{Store: st}` reads a store's ACL in that form (what the node facade attaches); `endpoint.UnenforcedACL` is the explicit way to run without an ACL |
| `AttachSessionLookup` | yes, `ErrSessionLookupMissing` | turns a datagram's session id into its keys (`NewOperationalSessionLookup(sessions)` is the lookup over an `operational.Manager`; one without a manager is refused at the attach), states the peer's MRP schedule and transports, takes the marks of a session's activity, and describes the session: its auth mode (PASE, also after AddNOC adopted it onto a fabric, or CASE), fabric, peer node and CATs and this node's id on the fabric, from one read of the session, so a request's subject is one state the session had. A session it does not describe, or describes on no fabric it can name, has no subject, PASE or not, and every request on it is refused |
| `AttachCaseHandlerProvider` | yes, `ErrCaseHandlerProviderMissing` | a `bridge.CaseHandlerProvider` (`Resolve`, `OnEvict`): each exchange gets its own handler, so the parallel CASE sessions Apple Home opens and their resumptions do not share one. The attach registers `Bridge.ForgetSigma1Replied` as the provider's eviction observer; `Stop` removes it |
| `AttachAckTracker` | yes, `ErrAckTrackerMissing` | standalone ACKs and the retransmission of the bridge's own messages. A peer's acknowledgement never discharges an acknowledgement the bridge owes: it stops the retransmission of the bridge's message it acknowledges |
| `AttachSubscriptionManager` | yes, `ErrSubscriptionManagerMissing` | the attach is the manager's whole report wiring: it installs the bridge's report sender (`subscription.Manager.SetReportSender`); a manager without a sender refuses every subscription (`subscription.ErrNoReportSender`), which the bridge answers FAILURE |
| `AttachSessionRegistry` | yes, `ErrSessionRegistryMissing` | closes a session on CloseSession and sends the farewell at `Stop`. The attach registers `Bridge.SessionClosed` as an observer of every session close (`bridge.SessionCloseObservable`, in the registry's registration order: register the subscription manager's `CloseSession` before the attach) and makes the bridge the registry's owner (`Own`): the bridge sends the CloseSession of a session the registry ends, announces the node again when a PASE session closed or a peer has no session left, and keeps the idle sessions that carry a subscription. Two of its methods are the fabric-wide closes: `CloseFabric` ends a removed fabric's sessions, `CloseFabricExcept` a fabric's other sessions after UpdateNOC while the session that carries the command stays open to answer it. Three are commissioning's: `AttestationChallengeFor` (without a challenge AttestationRequest, CSRRequest and SignVIDVerificationRequest answer FAILURE), `AdoptFabricIndex` (moves the PASE session an AddNOC succeeded on onto its fabric) and `Sessions` (the PASE sessions the bridge clears when the root's GeneralCommissioning completes a CommissioningComplete, when that server's fail-safe ends without one — `AttachRootClusters` attaches the bridge's `contract.CommissioningSessions` port, which carries the two closers, through `contract.GeneralCommissioningServer`, and refuses a GeneralCommissioning server without the capability; the fail-safe's own consequences are its role's (`core.FailSafeContext`) — and when the attached commissioning window is revoked). `operational.Manager` is one |
| `AttachPaseHandlerProvider` | no, on purpose | a standing PASE acceptor, for a bridge whose window has no acceptor source: attached while a window is open, detached when it closes. A window with one (`CommissioningWindow.SetPaseAcceptorSource`; the facade sets it) attaches and detaches its acceptor itself, in one step with its state. A bridge has one of the two; the other is refused (`ErrWindowPaseAcceptor`, `ErrStandingPaseAcceptor`). Without either no commissioning begins |
| `AttachSubscriptionStore` | no | nothing survives a restart; controllers wait out their liveness timeout. `SetSubscriptionPersistence(false)` switches persistence off on purpose |

### Cluster surface

Attaching republishes onto the live topology immediately, as well as on
the next `Reassemble`.

| Port | Failure mode | What a skip costs |
| --- | --- | --- |
| `AttachRootClusters`, then `AttachAggregatorClusters` | silent for wildcards; both fail closed | a wildcard read skips the empty endpoint, so the bridge looks present and empty. `AttachRootClusters` returns an error and attaches nothing when a GeneralCommissioning server lacks `contract.GeneralCommissioningServer` or already holds another bridge's `contract.CommissioningSessions` port (`contract.ErrCommissioningSessionsAttached`), or when OperationalCredentials and AccessControl are both served and either lacks `contract.AdminEntrySource` / `contract.AdminEntryReporter`. A GeneralCommissioning server on the root must come through it: `Start` and `Reassemble` refuse a root that serves one the snapshot published (`ErrRootGeneralCommissioningUnattached`; a refused Reassemble keeps the served topology). On a running bridge the attach closes the root servers it replaces and starts the ones it attaches. Both attach calls return an error and attach nothing for a set whose cluster description requires a privilege other than View, Operate, Manage or Administer — ProxyView, 0 or above 5 (`endpoint.ErrPrivilegeNotRequirement`); `Start` and `Reassemble` refuse a topology any of whose endpoints serves such a set, and a refused `Reassemble` keeps the served topology |
| `AttachCommissioningWindow` | silent; fails open on ArmFailSafe | read live by the `contract.CommissioningSessions` port the bridge attaches to the root's GeneralCommissioning, whichever of it and `AttachRootClusters` comes second. Without it the window stays open after a commissioning completes, until its timeout; ArmFailSafe over CASE is not answered BusyWithOtherAdmin while a window is open; a revoke closes the PASE sessions only through a host-wired `PaseSessionCloser`; WindowStatus, AdminFabricIndex and AdminVendorId changes reach no subscriber. Attached once: the same window again is a no-op, another one or nil is refused, and from `Start` on the call returns `ErrRequiredPortFixed` |

### Group communication

| Port | Failure mode | What a skip costs |
| --- | --- | --- |
| `AttachGroupMessaging` | required once the assembled topology serves a Groups cluster (`ErrGroupMessagingMissing` from `Start`, and from a `Reassemble`, which then keeps the served topology) | every group message is dropped and no multicast group is joined |
| `AttachAuxiliaryACL` | fails closed, silently | auxiliary ACL entries are listed but not enforced, and group commands relying on them are dropped |

### Optional

| Port | What a skip costs |
| --- | --- |
| `AttachCaseInitiatorProvider`, `AttachOperationalResolver` (answers a `bridge.OperationalInstance`: the addresses and the TXT record's MRP intervals; `node` attaches its DNS-SD cache through an adapter) (+ `ReestablishFormerSubscriptions`) | former subscriptions are dropped at restart (silent) |
| `AttachBDXResponder` | BDX exchanges are dropped; an OTA download fails (fails closed) |
| `AttachDiagnosticEvents` | `Bridge.DiagnosticEvents` stays empty |
| `AttachMetrics` | silent: the named counters and gauges are recorded nowhere |
| `SetSubscriptionPersistence` | on by default; off, no subscription is recorded or re-established after a restart |
| `SetICDAdvertisement`, `SetLocalFixedMRPBackoff`, `SetOnInboundActivity` | an ICD only, silent: the ICD's record and MRP padding stay those of a non-ICD node, and inbound traffic does not extend its active window |
| `SetOnReassembled`, `SetOnFabricRemoved` | nil-safe observer hooks. A fabric's installation is observed on the node (`node.Observers.OnFabricAdded`) |
| `Config.BLE`, then `StartBLE` / `WithdrawBLE` / `StopBLE` | no BLE: StartBLE refuses and the bridge never touches a radio. The facade starts BLE with the own window of a node without a fabric, withdraws the advertisement when the window closes and stops BLE when the node is commissioned |
| `SetDeviceTypeValidation` | warn mode: each new violation is logged once; strict refuses what an addition causes; off judges only singleton placement |

Strict refuses only what an addition causes. Each `Start` and `Reassemble`
is judged as a set of changes to the topology validated before: an endpoint
number the last validation did not hold is an addition, and strict refuses a
new violation on the added endpoint, its descendants, its ancestors or its
siblings. A new violation that a change of an installed endpoint left behind —
a changed device type, a removed part — is logged and refuses nothing, as
matter.js refuses only at construction. A misplaced singleton is refused in
every mode; the refusal names one endpoint, the earliest in tree order. A mandatory
command a server leaves unimplemented is `endpoint.ViolationUnimplemented`:
logged in warn and off, refused in strict. A mode that is none of the three
fails `node.New`. A node that commissions over BLE (`node.Network.GATT`,
`endpoint.Topology.CommissionsOverBLE`) does not hold the CustomNetworkConfig
condition, so its RootNode requires NetworkCommissioning, as matter.js
derives the condition (`ServerEndpointFacts.ts:135-144` at `db021da0`).

*Source: the `bridge` package doc (`bridge/bridge.go`), `bridge/bridge_attach.go` (`AttachCommissioningWindow`), `bridge/pase_close.go` (`commissioningSessions`), `bridge/session_close.go` (`AttachSessionRegistry`), `bridge/ackpump.go`, `endpoint/devicetype_validation.go` (`assembledNodeConditions`).*

### Capabilities the bridge looks for on what is attached

Beside the ports, the bridge asks the session registry, a handshake
handler, a cluster server and an endpoint's measurement source for
optional methods. It finds them by type assertion against exported
interfaces — `bridge.PeerSessionLister`, `bridge.NewestPeerSessionFinder`,
`bridge.PeerActivityReader`, `bridge.PeerLossOrder`,
`bridge.SessionCounter`,
`bridge.PeerSessionParamsSource` and the contract's switch-source ports —
so a host with its own registry or source can assert its type against
them at compile time; without one the bridge does without, as the table
says. `secure/operational.Manager` has every registry method.

| On | Method | Without it |
| --- | --- | --- |
| the `AttachSessionRegistry` registry | `Active() int` | the `sessions.open` gauge of `AttachMetrics` is not recorded |
| the registry | `SessionIDsForPeer(fabricIndex datatype.FabricIndex, peerNodeID datatype.NodeID) []datatype.SessionID` | the bridge finds no live session to a peer it wants to reach and establishes a new one each time |
| the registry | `RegistrationCount() uint64` and `ClosePeerLostBefore(fabricIndex datatype.FabricIndex, peerNodeID datatype.NodeID, registeredBefore uint64) int` | when the bridge gives up on a message of an exchange it opened, only that session is closed, not the lost peer's other sessions (silent) |
| a host's own PASE or CASE handler | `PeerSessionParams() *sessionparams.Parameters` | the handshake's replies retransmit at the default MRP intervals, not at the ones the initiator stated |
| a host's own PASE or CASE handler | — | only the module's `PaseAdapter` and `CaseAdapter` name the session a handshake established; a host's handler cannot, so its session is bound to the connection or address it came over only with its first message, and the `sessions.open` gauge is not updated when the handshake ends. A PASE session that opened while its window closed is closed all the same |
| a cluster server that is a `contract.EventReceiver` | `SetEndpoint(datatype.EndpointNumber)` | the server is not told the endpoint it is mounted on, which its events carry |
| an endpoint's `Measurement` | `contract.SwitchGestureSource` (`WireMatterSwitchHandler(contract.SwitchEventEmitter) func()`) | the source's press gestures do not reach the Switch server |
| an endpoint's `Measurement` | `contract.SwitchPositionSource` (`WireMatterSwitchPositions(contract.SwitchPositionSink) func()`) | the source's positions do not reach the Switch server |

A cluster server's state of a removed fabric goes through one port,
`contract.FabricScopedState`: the node calls it on every server of every
endpoint; a host that runs the bridge without the node has the bridge's
fabric removal call it on the servers of the bridged endpoints only — the
endpoints present at the removal. The root's and the Aggregator's servers
(AccessControl, ICDManagement, TimeSynchronization,
OTASoftwareUpdateRequestor, Messages, Binding among them), an endpoint
absent at the removal, and the drop before a reused fabric index is
announced again are the node's (`node/fabric_state.go`); without the node
they are the host's.

*Source: `bridge/securechannel.go` (`PeerSessionParamsSource`), `bridge/session_close.go` (`SessionRegistry`, `SessionCloseObservable`, `AttachSessionRegistry`), `secure/operational/listeners.go` (`Owner`), `bridge/handshake_step.go`, `bridge/metrics.go` (`SessionCounter`), `bridge/case_initiator.go` (`PeerSessionLister`, `NewestPeerSessionFinder`), `bridge/ota_provider_link.go` (`PeerActivityReader`, `PeerLossOrder`), `bridge/bridge_attach.go` (`matterEndpointReceiver`, `matterSwitchSubscribable`, `matterSwitchPositionReporter`).*

## `<cluster>def.Host`: the kit server's host methods

A port is what the kit's server calls on the host. `Host` is the other
direction: the methods of the kit's server that the host calls and the
typed server's `Set`, `Get`, `OnChanged`, `OnWrite`, `MarkChanged`,
`Handle<Command>` and `Record<Event>` do not reach — a state machine's
input, a change with its own rule, state no attribute carries. The
cluster's typed server returns them: `d.EnergyEvse().Host()`. `Host()` is
nil when the mounted server does not implement the interface, as a host's
own server (`Declare.HostServer`) normally does not; the kit's server
does, also when the host mounts it itself. A cluster whose kit server has
no such method has no `Host`. A `Host` may embed a `contract` interface
the kit server implements for host inputs: the switch's.

| Cluster | `Host` |
| --- | --- |
| AmbientContextSensing | `AddDetection`, `SetObjectCount`, `Close` (stops the hold-time timer) — [Ambient context sensing](sensing.md) |
| Binding | `Entries`, `OnChange` (per fabric, the entries gained and lost), in `bindingdef.TargetStruct` |
| BooleanStateConfiguration | `SetSensorFault` (the event on every call, the attribute when served) |
| CameraAvSettingsUserLevelManagement | `AddMoveCapableVideoStream`, `UpdateMoveCapableVideoStream`, `UpdateMoveCapableVideoStreams`, `RemoveMoveCapableVideoStream`, `PhysicalMovementComplete` |
| CameraAvStreamManagement | `UpdateVideoStreamRefCount`, `UpdateAudioStreamRefCount`, `UpdateSnapshotStreamRefCount`, `ReusableVideoStreamID`, `ReusableSnapshotStreamID`, `ResourceAvailable` |
| Chime | `SoundsChanged` |
| CommodityTariff | `SyncTime` (the poll the server runs itself with a `SyncInterval`) |
| DeviceEnergyManagement | `Close` (stops its timers and waits for the hook that runs) |
| JointFabricAdministrator | `PeerAdministratorEndpoint`, `VIDVerifiedFabric` — [Joint Fabric](joint-fabric.md) |
| JointFabricDatastore | the anchor and status setters, `AnchorFabricIndex`, the node, key set, admin, group, endpoint, binding and ACL operations (each pushing through the `DatastoreSync` before it returns), `RefreshNode`, `ForceAddGroup`, `ForceAddNodeKeySetEntry`, `Wait` — [Joint Fabric](joint-fabric.md) |
| DishwasherAlarm, RefrigeratorAlarm, TemperatureAlarm | `ResetLatchedAlarms` |
| DoorLock | `SetDoorState` (DoorStateChange and the door counters), `Users` |
| EcosystemInformation | `DirectoryChanged` |
| EnergyEvse | `SetHardwareState`, `SetFault`, `SetMaxHardwareChargeCurrent`, `SetMaxHardwareDischargeCurrent`, `SetCableAssemblyLimit`, `SetNominalMainsVoltage`, `ReportRFID`, `DiagnosticsComplete`, their getters, `IsPluggedIn`, `Targets`, `Close` |
| PushAvStreamTransport | `TransportStarted`, `TransportStopped` (PushTransportBegin and PushTransportEnd) |
| ServiceArea | `RemoveSupportedAreasEntry`, `RemoveSupportedMapsEntry` (with what names the area or map) |
| SmokeCoAlarm | `Refresh` (for a `StateSource` that is no `contract.ChangeNotifier`) |
| Switch | `contract.SwitchPositionSink` (`SetRawPosition`, `SetCurrentPosition`) and `contract.SwitchEventEmitter` (`FireInitialPress` …), `RawPosition`, `SetDebounceDelay`, `SetLongPressDelay`, `SetMultiPressDelay`, `ResetState` |
| Thermostat | `SetMeasuredTemperature` (the host's measured temperature; LocalTemperatureCalibration applies before it is served as LocalTemperature), `SetOccupied` (OCC: the Occupancy attribute, and the setpoints in effect), `ActivatePreset` (PRES: the preset becomes ActivePresetHandle and its setpoints take effect, as the SetActivePresetRequest command) |
| ThreadBorderRouterManagement, ThreadNetworkDiagnostics | `Refresh` (the host schedules it) |
| ThreadNetworkDirectory | `ReloadNetworks` |
| TlsCertificateManagement | `RootCertificate`, `ClientCertificate`, `SetDependencyChecker` |
| TlsClientManagement | `ProvisionedEndpoint`, `MutateEndpointReferenceCount` (an endpoint in use is not removed: `INVALID_IN_STATE`), `HoldEndpoints` (the whole share of one holder, stored with the endpoints), `RootCertificateInUse`, `ClientCertificateInUse` |
| WebRtcTransportProvider | `UpsertSession`, `RemoveSession` (by the session id) |
| WebRtcTransportRequestor | `UpsertSession`, `RemoveSession` (by `webrtctransportrequestordef.SessionKey`) |
| WiFiNetworkManagement | `SetNetworkCredentials`, `ClearNetworkCredentials`, `Passphrase` |
| ZoneManagement | `ZoneTriggered`, `ZoneStopped` |

*Source: `script/clustergen/hosts.go`; the decision on every method of
every kit server is `device/host_methods_test.go`.*

## Optional interfaces of cluster ports

Some cluster servers take a host port and look for more capabilities on it
by type assertion.

| Interface | On | What it does | When absent |
| --- | --- | --- | --- |
| `levelcontroldef.NativeRamp` | the device declared as `levelcontroldef.Declare{Ramp: …}` (or behind `levelcontrol.NewNativeSource`) | ramps its level by itself; the source keeps Options and OnLevel and turns each command into one target and one duration. A MoveToLevel without a time and a Move without a rate take the cluster's OnOffTransitionTime and DefaultMoveRate where the declaration's `Initial` sets these optional attributes, and jump otherwise. For a "with On/Off" command `Ramp(level, d, true)` is the only call and switches the device too: it is on afterwards when the level lies above MinLevel (1 with Lighting, else 0), and off when a ramp to MinLevel has arrived; a `Stop` or a later `Ramp` that replaces that ramp takes the switch-off with it. A device with a power switch of its own turns it in that call. The OnOff cluster's `Sink` is not called for it; OnOff, GlobalSceneControl, OnTime and OffWaitTime follow by themselves. A scene that switches the device on at a level at once is the same one call. `withOnOff` false never switches the device; it is also what an endpoint without an OnOff cluster gets, and a source behind `NewNativeSource` with the host's own On/Off port, whose `SetOnOff` is called beside the ramp. From inside a call that switches the device on, as from inside a `Sink`, a command to the OnOff server is refused with `onoff.ErrInCommand`; under another context than the call's it never returns | — (it is the port) |
| `levelcontroldef.LevelSource` with `levelcontroldef.Declare.Transitions` | the device declared as `levelcontroldef.Declare{LevelSource: …, Transitions: true}` (or `levelcontrol.Transitions`) | gets every step of a transition as an immediate MoveToLevel. A "with On/Off" command switches the device on through the OnOff cluster's `Sink` before the first step, as matter.js does, and off after the last one. A device that comes on at its last or full brightness flashes there: let the `Sink` switch it on at the level the source holds, as one write, or declare a `NativeRamp` | the server hands the source each command whole |
| `levelcontroldef.LevelWriter` | `levelcontroldef.Declare{LevelWriter: …}`, `levelcontrol.HeldConfig.LevelWriter`: a server that holds the level itself | consents to a level of a command, a transition step or a scene before it is stored; an error answers with its status, FAILURE without one, and leaves the level and the colour temperature that follows it. Not called for the held level, nor for what the host sets ([below](#a-level-the-host-refuses)) | levels are stored without asking |
| `colorcontroldef.ColorWriter` | `colorcontroldef.Declare{ColorWriter: …}`, `light.ColorControlServer.SetColorWriter` | consents to a colour of a command, a transition step or a scene before it is stored; an error answers with its status, FAILURE without one, and leaves the colour. A transition that was running has ended by then ([below](#a-level-the-host-refuses)) | colours are stored without asking |
| `levelcontroldef.NativeMover` | a `NativeRamp` | replaces the Move logic; a device for which a jump to the bound means nothing (a speaker's volume) keeps its level | the source ramps to the bound |
| `levelcontroldef.NativeSwitcher` | a `NativeRamp` | writes On/Off and level together (`SwitchOn(level, d)`, `SwitchOff(d)`); the source then leaves the OnOff attribute to the host. For a device whose OnOff follows its own feedback | one `Ramp` with `withOnOff`, and the module sets OnOff |
| `levelcontroldef.NativePersister` | a `NativeRamp` | receives Options and OnLevel before a write takes effect (`PersistLevel`); an error refuses the write | the values live in memory |
| `webrtctransportrequestordef.RequestorPort` | `webrtctransportrequestordef.Declare{RequestorPort: …}`, `camera.RequestorConfig.Port` | receives the Offer, Answer, IceCandidates and End of a session the peer holds; `RequestorRefusals` hears of each NOT_FOUND ([Camera](camera.md#the-signalling-model)) | the commands are checked and answered, the signalling dropped |
| `chimedef.ChimePort` | `chimedef.Declare{ChimePort: …}`, `camera.ChimeConfig.Port` | lists the installed sounds and plays one; an error answers with its status, FAILURE without one ([Camera](camera.md#chime)) | the generated server |
| `cameraavsettingsuserlevelmanagementdef.MechanicalPTZ`, `MechanicalPresets`, `DigitalPTZ` | `cameraavsettingsuserlevelmanagementdef.Declare{MechanicalPTZ: …, DigitalPTZ: …}`, `camera.AvSettingsConfig` | start a validated movement (the host reports its end), store and remove presets, change a stream's viewport; an error answers with its status ([Camera](camera.md#pan-tilt-and-zoom)) | the generated server |
| `cameraavstreammanagementdef.VideoStreamPort`, `AudioStreamPort`, `SnapshotStreamPort`, `SnapshotCapturePort` | `cameraavstreammanagementdef.Declare{VideoStreamPort: …, AudioStreamPort: …, SnapshotStreamPort: …, SnapshotCapturePort: …}`, `camera.AvStreamConfig` | allocate, modify and release a validated stream and return its id, start a stream as allocated, take a snapshot; an error answers with its status ([Camera](camera.md#the-stream-model)) | the generated server |
| `jointfabricdatastoredef.DatastoreSync` | `jointfabricdatastoredef.Declare{Sync: …}`, `jointfabric.DatastoreConfig.Sync` | brings an entry, or a node's binding or ACL list, to the member node and fetches the node's lists; an error records the entry CommitFailed with the status it names ([Joint Fabric](joint-fabric.md)) | the generated server |
| `jointfabricdatastoredef.DatastoreStore` | `jointfabricdatastoredef.Declare{Store: …}` | persists the tables as one settings record under the StableKey; the node's store is one | the tables stay in memory |
| `jointfabricadministratordef.AdministratorPort` | `jointfabricadministratordef.Declare{AdministratorPort: …}`, `jointfabric.AdministratorConfig.Port` | the administrator key's ICAC CSR | the generated server |
| `jointfabricadministratordef.CommissionerReach` | `jointfabricadministratordef.Declare{CommissionerReach: …}` | reads the announcing commissioner's administrator data and has it sign the VID verification; every method takes the `jfadef.Peer` (the invoking session's fabric index and node id) | the node's own over its client stack with `node.Config.Client`; without one AnnounceJointFabricAdministrator fails |
| `zonemanagementdef.ZonePort` | `zonemanagementdef.Declare{ZonePort: …}`, `camera.ZonesConfig.Port` | store a validated zone (and return its id) or trigger, remove one; an error answers with its status ([Camera](camera.md#the-zone-model)) | the generated server |
| `webrtctransportproviderdef.ProviderPort` | `webrtctransportproviderdef.Declare{ProviderPort: …}`, `camera.ProviderConfig.Port` | answer a validated SolicitOffer or ProvideOffer with the session to store, take an answer, ICE candidates and the end of a session; an error answers with its status ([Camera](camera.md#the-transport-model)) | the generated server |
| `pushavstreamtransportdef.PushTransportPort` | `pushavstreamtransportdef.Declare{PushTransportPort: …}`, `camera.PushTransportConfig.Port` | allocate, modify, activate, trigger and release a validated push transport, report a busy one, the bandwidth and the CMAF session number ([Camera](camera.md#the-transport-model)) | the generated server |
| `pushavstreamtransportdef.TLSEndpoints`, `TLSCertificates` | `pushavstreamtransportdef.Declare{TLSEndpoints: …, TLSCertificates: …}` (the TLS servers' typed `Host`) | look up the TLS endpoint and its certificates a transport names | every allocation is InvalidTLSEndpoint; without certificates the transport has none |
| `tlscertificatemanagementdef.CertificatePort` | `tls.CertificateManagementConfig.Port` | make a client key and its CSR, judge a certificate's validity and key, drop a removed key ([Camera](camera.md#the-transport-model)) | — (required) |
| `tls.Store` (`tlscertificatemanagementdef.CertificateStore`, `tlsclientmanagementdef.EndpointStore`) | `tls.CertificateManagementConfig.Store`, `tls.ClientManagementConfig.Store` (any `store.Settings`) | persist the certificate and endpoint tables | the tables stay in memory |
| `core.MessagePresenter` | `core.MessagesConfig.Presenter` (the host builds the Messages server) | presents a queued message and takes one down. The host reports what becomes of a message with `Messages.Presented` and `Messages.Complete` — also from inside `PresentMessage` or a timer it armed: the server applies such a report once it queued the message, and drops it when the present queues nothing — except a refused re-present of an id still queued, whose report applies to the queued message the display keeps showing. It takes a message down at a CancelMessagesRequest, and for every queued message of a fabric after the fabric was removed. The removal's calls run after the removal, one after the other on a goroutine of the server's, so the fabric's teardown and the command's answer do not wait for them; until a call returned, no other fabric can present that id. Such a call must return — while it blocks, the ids of every later removal stay held — and it may reach the host after the node's `Stop` returned. A refusal is logged through `MessagesConfig.Logger` | — (required, `core.ErrNilPresenter`) |
| `closurecontroldef.StopObserver` | a `closurecontroldef.Mover` | hears of a Stop the server ignores because the closure is not in motion (`StopIgnored`); an error answers with its status, FAILURE without one | the idle Stop is a SUCCESS no-op |
| `onoff.Sink` | `onoff.Config.Sink` | consents to every OnOff change before it is stored; an error answers with its status, FAILURE without one | changes are stored without asking |
| `thermostatdef.SchedulePort` | `thermostatdef.Declare{SchedulePort: …}`, `thermo.ThermostatConfig.SchedulePort` | with MatterScheduleConfiguration: switches the device to the schedule a SetActiveScheduleRequest named, and stores the schedules an atomic write committed; an error answers with its status, FAILURE without one ([Thermostat](thermostat.md#week-programs-msch)) | schedules live in memory |
| `threadborderroutermanagementdef.BorderRouter` | `threadborderroutermanagementdef.Declare{BorderRouter: …}`, `threadbr.ManagementConfig.BorderRouter` | the Thread Border Router the ThreadBorderRouterManagement and ThreadNetworkDiagnostics servers manage and read: its name, agent id, Thread version and interface, the datasets, the activation that returns once attached, its commit and revert, the pending dataset, the diagnostics; `otbr.BorderRouter` adapts an OTBR's REST API ([Thread Border Router](thread-border-router.md)) | both clusters keep the generated server |
| `threadnetworkdirectorydef.ThreadNetworkStore` | `threadnetworkdirectorydef.Declare{ThreadNetworkStore: …}`, `netinfra.ThreadDirectoryConfig.Store` | persists the ThreadNetworkDirectory's operational datasets and its PreferredExtendedPanID: its capacity, the stored datasets, a save after AddNetwork and a removal after RemoveNetwork passed chip's checks, the preferred network loaded at start and saved on every change; an error answers FAILURE ([Network infrastructure](network-infrastructure.md#threadnetworkdirectory-the-datasets)) | datasets and the preferred network live in memory, 32 networks |
| `thermo.Sink` (`thermostatdef.Sink`) | `thermostatdef.Declare{Sink: …}`, `thermo.ThermostatConfig.Sink` | consents to every SystemMode, setpoint and — when the hold is served — TemperatureSetpointHold change a controller asks for, before it is stored; an error answers with its status, FAILURE without one ([Thermostat](thermostat.md)) | changes are stored without asking |

### A level the host refuses

A device whose level can fail to arrive, but which leaves the level to the
server, declares a `LevelWriter`:

```go
levelcontroldef.Declare{LevelWriter: dimmer}
```

A refused command leaves every attribute of the light as it was and a transition
that was running goes on. The same command sent again reaches the host again.
Three cases need a word:

- **A "with On/Off" command on a light that is off** asks the OnOff cluster's
  `Sink` for the On first, then the `LevelWriter`. When the level is refused, the
  `Sink` is asked to switch off again. OnOff turns true, and its observers are
  told, only once the level was accepted, unless the `Sink` confirms the On through
  `Set`: that is visible at once. A `Sink` that refuses to switch off, or has not
  done so after 5 seconds, when its context ends, leaves the light on, and OnOff
  says so: a device cannot be rolled back as a database can.
- **A "with On/Off" command that ends at the minimum level** switches the light
  off. The `Sink` decides on it and the `LevelWriter` is not called for that
  level, also on a light that is off already. A refused Off leaves the former level.
- **With `Transitions`** the `LevelWriter` is asked for every step. A command that
  takes time switches the light on and is answered before its first step, so a
  step refused later ends the transition at the level reached and leaves the
  light on.

A colour temperature coupled to the level is asked for after the level was
stored. Where a `ColorWriter` refuses it, the command answers that error and the
level stays at what the device took.

A refused ColorControl command is not undone as far as a refused level is: the
attributes stay, ColorMode among them, but a command ends the colour transition or
the colour loop's movement that runs before the writer is asked, and a refusal does
not start it again.

Either writer may confirm a change from inside its call by setting the value it was
given. That counts only when the call then succeeds: a refusal leaves the former
value, whatever was confirmed.

A device that owns its level, a `LevelSource` with `Transitions`, has no such
take-back: a "with On/Off" command switches the light on first, and a level the
source then refuses leaves it on.

A `LevelWriter` beside a `LevelSource` or a `Ramp`, which own the level, is
refused with `device.ErrConfiguration`.

*Source: `cluster/levelcontrol/transitions.go` (`handLevel`, `switchOnWith`), `cluster/onoff/server.go` (`setOnOff`), `device/defaults.go`.*

### What a port hears of a controller's write

A controller's write reaches the host only when it changes the value. The
setters of a FanControl, PumpConfigurationAndControl and SmokeCoAlarm
(SmokeSensitivityLevel) port and LevelControl's `SetOptions` and
`SetOnLevel` are called only for a value that differs from the one the
host's state reads (`FanState`, `PumpState`, `SmokeCOState`, `Options`,
`OnLevel`); a generated server's `Sink` (`specserver.Sink`) only for a value that
differs from the one the server holds; BridgedDeviceBasicInformation's
`SaveNodeLabel` only for a label that differs from the held one, in the
order the labels are held. A write of the held value is answered SUCCESS:
it calls nothing, the server stores nothing, no DataVersion advances and
no subscriber is told (`contract.ClusterServer`, above). A write
that reaches a setter counts as a change whether or not the host's state
shows the value when the setter returns, so a host that applies a write
later is judged by what was written. A generated server's own write rule
(`specserver.Config.WriteRule`) runs on every write, before the comparison
with the held value; the host's veto (`Server.SetBeforeWrite`, the typed
server's `OnWrite`) runs after the comparison, so a write of the held value
reaches no veto.

*Source: `contract/matter.go` (`MatterWrite`), `cluster/specserver/server.go` (`MatterWrite`, `holds`), `cluster/fan/fancontrol_server.go`, `cluster/pump/pump_server.go` and `cluster/alarm/smokecoalarm_server.go` (`MatterWrite`), `cluster/levelcontrol/levelcontrol_server.go` (`writeOptions`, `writeOnLevel`), `cluster/core/bridged_device_basic_information.go` (`MatterWrite`).*

Host ports of the root servers, reached through `node.Config` or
`Node.Root()`:

| Port | What it does |
| --- | --- |
| `core.WiFiReporter` | the Wi-Fi link values; the module ships no reporter |
| `core.OTAApplier` | the host's part of an OTA update. Before `ApplyUpdate` the requestor has checked the image's header syntax, that its payload has the size and the digest the header states, and its version (the offered one, or newer than the running one) — not the header's vendor and product IDs, and no signature. Those are the applier's, and the facade has none of its own (`node.ErrOTAApplierRequired`): the reference daemon's applier compares vendor and product with the node's (`examples/reference-bridge/ota.go`) |
| `core.OTAHTTPClient` | the GET of an HTTPS OTA download, to a URL the provider names; `*http.Client` implements it. Without one the module connects to public addresses only, so a host whose images are on the local network supplies its own, and with it its own rule for addresses and redirects |
| `core.OTAImageSource`, `core.OTAConsent`, `core.OTAUpdateManager` | the provider's catalogue, user consent, and the manager of the requestors' update attempts (`core.NewOTAStandaloneManager` is the default, configured by `core.OTAStandaloneManagerConfig`; the controller's update manager, `controller/internal/updates`, is one with an update queue) |
| `core.CommissioningApprover`, `core.ReverseCommissioner` | CommissionerControl's approval, and the commissioning of the approved node |
| `core.ActionsHost` | an Actions server's lists and commands |
| `core.LogProvider` | DiagnosticLogs content. The facade serves its diagnostic event ring |

Clusters the generated server serves with no hand-written logic — among
them WaterTankLevelMonitoring, as matter.js serves it with its generated
behaviour stub — have no port beyond their `Declare`: its command handler fields (`<cluster>def.Declare{…}`, or the
typed server's setters at run time) are the host's part, and a mandatory
command without a handler is unimplemented, absent from
AcceptedCommandList. AccessControl, OperationalCredentials and
GroupKeyManagement have a definition but no `Declare`: their servers are
the hand-written `cluster/core` ones the node mounts.

*Source: `cluster/levelcontrol/native.go` (`NativeRamp`, `NativeMover`, `NativeSwitcher`), `mdns/responder.go` (`TriggerReannounce`, `ServiceConnected`), `node/reannounce.go`, `cluster/onoff/server.go` (`Sink`), `cluster/thermo/thermostat_server.go` (`Sink`), `cluster/core/wifi_network_diagnostics.go` (`WiFiReporter`), `cluster/core/ota_software_update_requestor.go` (`OTAApplier`), `cluster/core/ota_provider.go` (`OTAImageSource`, `OTAConsent`), `cluster/core/ota_standalone.go` (`OTAUpdateManager`, `NewOTAStandaloneManager`, `OTAStandaloneManagerConfig`), `cluster/core/commissioner_control.go` (`CommissioningApprover`, `ReverseCommissioner`), `cluster/core/actions.go` (`ActionsHost`), `cluster/core/diagnostic_logs.go` (`LogProvider`), `node/node.go` (`ringLogs`).*
