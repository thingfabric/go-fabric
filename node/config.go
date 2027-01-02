// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package node

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"time"

	"thingfabric.dev/go-fabric/cluster/spec"
	gendiagdef "thingfabric.dev/go-fabric/cluster/spec/generaldiagnostics"
	"thingfabric.dev/go-fabric/internal/versiondef"

	gencommdef "thingfabric.dev/go-fabric/cluster/spec/generalcommissioning"

	mattercore "thingfabric.dev/go-fabric/cluster/core"
	basicdef "thingfabric.dev/go-fabric/cluster/spec/basicinformation"
	fixedlabeldef "thingfabric.dev/go-fabric/cluster/spec/fixedlabel"
	identifydef "thingfabric.dev/go-fabric/cluster/spec/identify"
	opcredsdef "thingfabric.dev/go-fabric/cluster/spec/operationalcredentials"
	tfldef "thingfabric.dev/go-fabric/cluster/spec/timeformatlocalization"
	wifidiagdef "thingfabric.dev/go-fabric/cluster/spec/wifinetworkdiagnostics"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/endpoint"
	"thingfabric.dev/go-fabric/groups"
	"thingfabric.dev/go-fabric/mdns"
	"thingfabric.dev/go-fabric/schema"
	"thingfabric.dev/go-fabric/secure/setup"
)

// Advertiser is the type of [MDNSAdvertiser].Advertiser: what publishes the node
// over DNS-SD ([mdns.Advertiser]). An owned name for the seam; the two
// names are one type, so a value of either is the other.
type Advertiser = mdns.Advertiser

// Groups is the type of [Config].Groups and of what [Node.Groups]
// returns: the group state one node shares between its Groups,
// GroupKeyManagement and Groupcast servers and its group messaging
// ([groups.Manager]). An owned name for the seam, as [Advertiser] is.
type Groups = groups.Manager

// Config is the node's configuration, code-first (ADR 0018 decision 5).
// Its groups are the behaviour ids matter.js's ServerNode.create takes its
// options by (Node.Configuration, packages/node/src/node/ServerNode.ts:118-121
// at 2fc8945be; the root's behaviours, :284-291) — `network`,
// `commissioning`, `productDescription`, `basicInformation` — for
// the subset the reference daemon uses; the rest is what the daemon's
// bring-up needs beyond them (examples/reference-bridge/main.go:76-500 at b4ea1f96^).
type Config struct {
	// Network mirrors matter.js `network` (NetworkServer.ts:208-229 at
	// 2fc8945be).
	Network Network
	// Commissioning mirrors matter.js `commissioning`
	// (CommissioningServer.ts:409-419 at 2fc8945be). An uncommissioned
	// node's own window closes after 48 h and nothing reopens it: the node
	// is then not commissionable until the host calls [Node.OpenOwnWindow]
	// ([Observers].OnWindowTransition reports the close).
	Commissioning Commissioning
	// ProductDescription mirrors matter.js `productDescription`
	// (ProductDescriptionServer.ts:70-90): the identity the commissionable
	// advertisement carries.
	ProductDescription ProductDescription
	// BasicInformation mirrors matter.js `basicInformation`
	// (examples/device-bridge-onoff/src/BridgedDevicesNode.ts:29-65).
	BasicInformation BasicInformation
	// RotateUniqueIDs is a development aid: the node draws a fresh random
	// salt at every [New] and mixes it into every UniqueID it serves — its
	// root BasicInformation UniqueID and every bridged endpoint's its own
	// assembler builds — so a controller sees a new bridge on every start.
	// The salt is this node's: another node in the process keeps its own
	// setting. A boot with rotation neither reads nor writes the UniqueID
	// the store pins ([BasicInformation].UniqueID), so the next boot
	// without it serves the value pinned before. A host's own
	// [BasicInformation].UniqueID and the UniqueID a bridged device states
	// are served as they are, rotation or not, and a host that assembles
	// its endpoints itself ([Config].Snapshotter) sets
	// endpoint.Config.UniqueIDSalt on its own assembler. Never set it in
	// production: Apple Home was observed to recognise a bridge's accessories
	// by their UniqueIDs across restarts
	// (docs/matter-ecosystem-observations.md).
	RotateUniqueIDs bool
	// Store is where the node keeps its fabrics, credentials, ACL, groups,
	// subscriptions, settings and endpoint numbers; required.
	Store Store
	// DeviceTypeValidation is the bridge's device-type judgement mode
	// (bridge.SetDeviceTypeValidation); the zero value is matter.js's
	// warn mode.
	DeviceTypeValidation DeviceTypeValidationMode
	// Attestation is the device attestation material ([Attestation]); nil
	// is the CSA test chain and test Certification Declaration for the
	// configured vendor and product (attestation.BuildTestChain,
	// attestation.BuildTestCertificationDeclaration) — pairable with every
	// commissioner's test PAA, and not shippable.
	Attestation Attestation
	// OperationalKeystore holds the node's operational keys, one per
	// fabric ([contract.OperationalKeystore]): a host that keeps them in a
	// secure element, an HSM or a key service brings one, and the key never
	// enters the node — CSRRequest draws it there, CASE and
	// SignVIDVerificationRequest sign through it. nil keeps the keys in
	// Store's identity rows, sealed when Store seals.
	OperationalKeystore contract.OperationalKeystore
	// OTA mounts the OTA Software Update Requestor on the root when set;
	// nil leaves it out (and the OtaRequestor device type with it).
	OTA *OTAConfig
	// BootReason is the GeneralDiagnostics BootReason this start reports
	// (the BootReason event [Node.Start] emits, [Node.BootReason]): a
	// generated BootReasonEnum value (gendiagdef.BootReasonUnspecified …
	// BootReasonSoftwareReset). The zero value is Unspecified, matter.js's
	// default (GeneralDiagnosticsServer.ts:417-420 at 2fc8945be, `bootReason
	// ?? BootReason.Unspecified`). A start into the version an update of
	// the node's own OTA requestor installed is SoftwareUpdateCompleted
	// whatever this states: the requestor's record of the update in
	// progress names the version that now runs, the record the requestor
	// reports VersionApplied on (OtaSoftwareUpdateRequestorServer.ts:264-289
	// at 2fc8945be).
	BootReason gendiagdef.BootReasonEnum
	// ICD makes the node an intermittently connected device: ICD
	// Management on the root, Check-Ins to its registered clients, the
	// ICD advertisement ([ICDConfig], [Node.ICD]). nil, the default, is a
	// node that is no ICD: nothing mounts and nothing changes.
	ICD *ICDConfig
	// TLS mounts TlsCertificateManagement and TlsClientManagement on the
	// root and hands them to the topology's PushAvStreamTransport servers
	// ([TLSConfig], [RootClusters].TLSCertificateManagement); nil mounts
	// neither. Under [Config].Surface policies whose level does not have
	// both clusters (below 1.5.1), or one that refuses them, it is a
	// configuration error ([Config.Validate], [New]). A policy cannot
	// remove them: both are judged mandatory on the root, so the policies
	// keep them against a Remove.
	TLS *TLSConfig
	// OTAProvider serves OTA images: the OTA Software Update Provider on an
	// endpoint of device type OtaProvider beside the Aggregator, its images
	// over BDX (ADR 0021). nil, or no ImageSource, mounts none. With
	// [Config].Snapshotter set the node builds the provider
	// ([Node.OTAProvider]) and the host mounts it.
	OTAProvider *OTAProviderConfig
	// WebRTCRequestor is the node's part of the WebRtcTransportRequestor
	// servers its topology mounts (camera.Requestor, the default of
	// device.NewCameraController): the fabrics whose ACL gets the entry
	// that lets a camera of the fabric invoke them
	// ([WebRTCRequestorConfig].GrantFabric). nil grants none.
	WebRTCRequestor *WebRTCRequestorConfig
	// CommissionerControl mounts the CommissionerControl server on the
	// Aggregator (ADR 0020 stage 6); nil mounts none.
	CommissionerControl *CommissionerControlConfig
	// FixedLabels is the root FixedLabel list; nil serves an empty list.
	FixedLabels []fixedlabeldef.LabelStruct
	// Locales are the root LocalizationConfiguration's SupportedLocales,
	// the first of them its ActiveLocale; nil is en-US alone. matter.js
	// detects the active locale and lists it alone when the host states
	// neither (LocalizationConfigurationServer.ts:15-21 initialize); a host
	// states its own, as the reference daemon does (en-US, de-DE).
	Locales []string
	// TimeFormat is the root TimeFormatLocalization's start: its hour
	// format, its calendar and the calendars a controller may choose, or
	// the server without the CalendarFormat feature ([TimeFormatConfig]).
	// nil starts at 24-hour and Gregorian, Gregorian the only calendar
	// listed. matter.js detects the hour format and the calendar when the
	// host states neither (TimeFormatLocalizationServer.ts:17-42 at
	// 2fc8945be, initialize); detection is the host's here, so a host that
	// knows its user's formats states them. A configuration the server
	// refuses fails [New] with [mattercore.ErrLocalizationConfig]. A value
	// a controller wrote and the node stored is restored over the start,
	// as for Locales; a stored calendar the list no longer holds is not,
	// and the start stands, with a warning.
	TimeFormat *TimeFormatConfig
	// Groups, when set, is the group state the node runs on, for a host
	// whose own assembler ([Config].Snapshotter) mounts the stack's Groups and
	// ScenesManagement servers over it (endpoint.Config.Groups): one
	// manager serves the endpoints' servers, the bridge's group-message
	// routing and the root's GroupKeyManagement and Groupcast, as matter.js
	// has one GroupKeyManagementServer the GroupsServers of every endpoint
	// write (GroupsServer.ts). The facade loads it (groups.Manager.Load)
	// and attaches it; nil builds one over the credential store, which
	// [Node.Groups] returns for a host that binds its assembler after New.
	// An advanced seam (docs/guides/advanced-seams.md): a host with the
	// facade's own assembler leaves it nil.
	Groups *Groups
	// Snapshotter, when set, is the host's own topology — a host that
	// assembles its endpoints itself (its own endpoint.Assembler over its
	// own device model, one endpoint.Snapshot per scope, its own label and
	// scene persistence) hands the bridge its Snapshotter here, as the
	// reference daemon did before the facade (main.go:208 at b4ea1f96^, bridge.New's
	// first argument). The facade then builds no assembler and no
	// [Aggregator] ([Node.Aggregator] is nil); the root and Aggregator
	// endpoints' servers, the PartsList providers and every port stay the
	// facade's. nil is the facade's [Aggregator] under one scope.
	Snapshotter Snapshotter
	// EndpointState, when set, replaces the facade's own scene and
	// bridged-NodeLabel persistence ([NewEndpointState] over the node's
	// store) in the facade's assembler and [Aggregator], for a host that
	// keeps that state itself. nil is the facade's own.
	EndpointState EndpointState
	// AggregatorServers are mounted on the Aggregator endpoint after
	// Identify, Descriptor, FixedLabel and UserLabel — an Actions server,
	// say (the daemon's buildAggregatorClusters extra, wiring.go:359-375 at b4ea1f96^).
	AggregatorServers []contract.ClusterServer
	// AggregatorIdentify is how the Aggregator endpoint identifies the
	// node: the IdentifyType its Identify server serves and the host's
	// handler of the Identify command, the TriggerEffect command and an
	// IdentifyTime write ([contract.IdentifyHandler]), as a bridged
	// device states both (device.New, endpoint.Spec.IdentifyType). The
	// zero value serves None and runs no handler, matter.js's default
	// (IdentifyServer.ts:36-39 at 2fc8945be).
	AggregatorIdentify AggregatorIdentify
	// RootServers are mounted on the root endpoint after the root's own
	// servers — a PowerSource on a battery node's root, say: matter.js's
	// ServerNode.RootEndpoint.with(...) (ClientNodeTest.ts:3373-3386 at
	// 2fc8945be puts PowerSourceServer.with("Battery") there). A cluster
	// the root already serves is refused.
	RootServers []contract.ClusterServer
	// specificationVersion is the SpecificationVersion the node reports,
	// 0 its own. TESTING ONLY, set through
	// internal/nodeseam.UseSpecificationVersion: a test stands in for a
	// node of an older release.
	specificationVersion uint32
	// withoutFailSafeHooks leaves the named fail-safe hooks between
	// GeneralCommissioning and OperationalCredentials unwired. TESTING
	// ONLY, set through export_test.go: a test sees each path that clears
	// the pending credential state on its own.
	withoutFailSafeHooks failSafeHooks
	// Surface are the surface policies the node's devices are composed
	// under (package surface, ADR 0030), and with them the Matter version
	// the node is built at: Surface.Version is required, one of
	// [surface.Versions] ([surface.ErrNoVersion], [surface.ErrUnsupportedVersion]). The rest
	// is optional. A device carries the digest of the policies it was built
	// with (device.Options.Surface), its version included, and
	// [Aggregator.Add] refuses one whose digest is not this one's
	// ([ErrPolicyMismatch]). A node started at another version than the
	// store's last one keeps its state and raises its ConfigurationVersion.
	Surface SurfacePolicies
	// TimeSynchronization is the root TimeSynchronization cluster
	// (0x0038), mounted by default ([TimeSynchronization]);
	// [TimeSynchronizationOff] leaves it off the root.
	TimeSynchronization TimeSynchronization
	// GeneralDiagnosticsFeatures selects the root GeneralDiagnostics'
	// features (mattercore.GeneralDiagnosticsConfig.Features); nil keeps
	// matter.js's default selection, DataModelTest
	// (GeneralDiagnosticsServer.ts:52-53). Without DataModelTest a
	// Limits.MaxPathsPerInvoke above one fails [Node.Start]
	// (mattercore.GeneralDiagnostics.CheckDataModelTest).
	GeneralDiagnosticsFeatures *GeneralDiagnosticsFeatures
	// Faults is the host's port of the faults the device detects
	// (contract.FaultSource): the root GeneralDiagnostics serves
	// ActiveHardwareFaults, ActiveRadioFaults and ActiveNetworkFaults
	// from it and emits HardwareFaultChange, RadioFaultChange and
	// NetworkFaultChange with the current and the previous list when one
	// changes, as matter.js GeneralDiagnosticsServer's register…Fault and
	// clear…Fault do (GeneralDiagnosticsServer.ts:296-411 at 2fc8945be).
	// nil serves neither the lists nor the events.
	Faults contract.FaultSource
	// HeapWatermarks serves the root SoftwareDiagnostics' Watermarks
	// feature (WTRMRK): CurrentHeapHighWatermark and the ResetWatermarks
	// command beside CurrentHeapFree and CurrentHeapUsed. The node
	// measures all three on the same reading of the Go heap
	// (runtime.MemStats HeapAlloc, at most one reading a second, taken
	// when a controller reads a heap attribute), so the watermark is the
	// highest use of those readings since the start or the last
	// ResetWatermarks and never below the CurrentHeapUsed it serves; a
	// peak between two readings is not seen. ResetWatermarks restarts it
	// at the current reading. false, the default, serves the cluster
	// without features.
	HeapWatermarks bool
	// TestEventTriggers arms the root GeneralDiagnostics' TestEventTrigger
	// command ([TestEventTriggers]); the zero value arms none.
	TestEventTriggers TestEventTriggers
	// Sessions are the MRP intervals the node reports in its session
	// parameters and its operational DNS-SD record ([SessionIntervals]);
	// nil is the Matter defaults, 500 ms idle, 300 ms active and a 4000 ms
	// active threshold. An ICD's operational record carries the ICD's
	// active threshold and, while LIT, no idle interval
	// (IcdManagementServer.ts:482-495); its session parameters keep these.
	Sessions *SessionIntervals
	// CapabilityMinima is the root BasicInformation's CapabilityMinima:
	// a zero field takes matter.js's default (the Matter floor of 3 for
	// CaseSessionsPerFabric and SubscriptionsPerFabric, 20 for the four
	// revision-6 fields, BasicInformationServer.ts initialize), a value
	// the host sets wins (CapabilityMinimaTest.ts "preserves
	// caller-provided values over the derived defaults").
	CapabilityMinima CapabilityMinimaStruct
	// Limits are the capacity limits a host may set ([Limits]); the zero
	// value keeps every default.
	Limits Limits
	// Client is the node's client stack ([ClientConfig]): the socket,
	// exchanges and peers its Binding entries reach other nodes through.
	// nil runs without one ([Node.Peers] is nil, a node Binding entry is
	// dropped).
	Client *ClientConfig
	// PeerClient configures the client stack the node builds for its own
	// peer path when Client is nil — the OTA requestor's provider, a
	// subscription's re-establishment, an ICD check-in's client (ADR
	// 0032): its socket (Listen, OpenListener) and DNS-SD cache (Names).
	// The stack is built at its first use and closed with the node. The
	// zero value is an ephemeral socket and a cache of the node's own.
	// Ignored when Client is set: the peer path uses that stack.
	PeerClient ClientConfig
	// Health runs the node's health probe ([Health], [Node.Health]); nil
	// runs none.
	Health *Health
	// Observers are the host's callbacks on fabric and commissioning
	// events, each chained after the facade's own handler (observers.go);
	// the zero value observes nothing.
	Observers Observers
	// Metrics receives the node's named counters and gauges ([Metrics],
	// the Metric… constants); nil records nothing. node/metrics/expvar
	// publishes them on expvar.
	Metrics Metrics
	// Tracer receives the node's spans ([Tracer], the contract.Span…
	// names): the Interaction Model requests it serves and the cluster
	// calls under them, the subscription reports it pushes, the PASE and
	// CASE handshakes it answers, and on every client stack it builds the
	// requests, handshakes and reliable sends it initiates. Every host
	// callback of the work — an OnChanged observer, a sink, a Set's own
	// observers — runs under the span's context. nil traces nothing, at
	// the cost of a nil check. node/tracing/logtrace writes spans to a
	// slog logger. Tracing is observation only: the node sends the same
	// bytes and keeps the same state with a tracer and without.
	Tracer Tracer
	// Diagnostics sizes the node's diagnostic trace ([Diagnostics],
	// [Node.DiagnosticEvents]); the zero value keeps 256 events.
	Diagnostics Diagnostics
	// Logger is the node's logger; nil is slog.Default().
	// docs/guides/observability.md names the attribute keys and event
	// prefixes the module logs with.
	Logger *slog.Logger
	// Clock is the node's time source; nil is [clock.System]. The node
	// hands it to the bridge (every device-side interval: the ack pump,
	// MRP, subscriptions' timers, the commissioning window, PASE lockout),
	// the session table, the subscription engine, the PASE and CASE
	// providers, the operational resolver, an advertiser that takes a
	// clock ([mdns.Responder]), the group sender, the root's cluster
	// servers, OTA, the store's persist loop and the reopen poll. A test
	// passes a [thingfabric.dev/go-fabric/clock/clocktest.Fake].
	Clock Clock
	// HandlerContext, when set, derives the context the node's handlers
	// run under from the base the node would use without it
	// (context.Background()) — net/http's Server.BaseContext for Matter.
	// Every Invoke and Write a controller sends reaches its cluster
	// server, and through it the host's sink, under a context that
	// carries the values the hook added; so does a sink call a cluster
	// timer makes for a command (an OnWithTimedOff expiry, a scene's
	// delayed apply), which runs under the arming request's values. A
	// host stamps request-scoped values here (which surface a write came
	// from, a logger, a trace root) instead of in every handler it
	// registers. It is called once, by [New], before anything is
	// served; every run of the node and every client stack it builds
	// (SubscriptionsConfig.BaseContext: a report a peer pushes on the
	// node's client stack reaches its observer with these values) uses
	// that one result, as the controller's hook. A host callback no
	// request caused (an owed fabric event, a re-established session)
	// gets it too. Only its values count: the node derives its own
	// cancellation and deadlines from context.WithoutCancel of the
	// result, so a hook cannot end serving. nil keeps
	// context.Background(); a hook that returns nil fails New with
	// [ErrInvalidConfig]. See [thingfabric.dev/go-fabric/bridge.Config].HandlerContext.
	HandlerContext func(context.Context) context.Context
}

// Network is matter.js `network` for the keys the daemon uses
// (NetworkServer.ts:208-229 at 2fc8945be: listening address, ipv4, tcp;
// NetworkBehavior.ts:44: port).
type Network struct {
	// Listen is the UDP listen address; empty is ":5540".
	Listen string
	// PreferIPv4 forces an IPv4-only socket.
	PreferIPv4 bool
	// OpenListener, when set, opens the node's UDP listener in place of
	// binding Listen: a socket the host bound itself, a userspace one, or
	// an in-memory network's (udp.NewFromConn). [Node.Start] calls it, and
	// the node again whenever that socket failed for good: the former one
	// is closed then, and the new one must have the same port. [Node.Stop]
	// closes what it returned last. It carries UDP only:
	// with TCP.Incoming [New] fails (bridge.ErrOpenListenerWithTCP).
	OpenListener func() (*UDPListener, error)
	// TCP selects the Matter TCP transport; the zero value is TCP off. A
	// TCP role is also what the node's PASE and CASE responders advertise
	// in their session parameters (SupportedTransports: tcpServer for
	// Incoming, tcpClient for Outgoing), so a peer learns it during the
	// handshake and may open TCP to us — matter.js
	// ServerNetworkRuntime.ts:204-210 at 2fc8945be.
	TCP TCPConfig
	// GATT is the host's Bluetooth LE radio in the peripheral role
	// ([contract.GATTPeripheral]): with
	// it an uncommissioned node is commissionable over BLE, and the
	// onboarding payload says so (the QR code's BLE discovery bit) —
	// matter.js `network.ble` and `discoveryCapabilities.ble`
	// (NetworkServer.ts:34-57 at 2fc8945be). While the node has no fabric,
	// its own window (and a [Node.OpenBasicWindow] window) advertises over
	// BLE as well as over DNS-SD and serves PASE over BTP. The window's end
	// (its timeout, [Node.CloseWindow]) stops only the BLE advertisement
	// (BleAdvertisement.ts:69-71): the GATT service and a central stay, so a
	// commissioning over BLE completes over the same link. The node leaves
	// the radio once it is commissioned — the fail-safe committed at
	// CommissioningComplete (ServerNetworkRuntime.ts:294-308) — and at
	// [Node.Stop]. A commissioned node never touches the radio, not even
	// for a window an administrator opens (:255-275); when its last fabric
	// is removed, the own window that reopens is on BLE again. The node
	// registers the Matter GATT service before it advertises; a
	// registration the platform refuses leaves the node off the air,
	// logged as commissioning.ble.start. nil is no BLE.
	GATT contract.GATTPeripheral
	// WiFi is the node's Wi-Fi interface: its Driver joins the network a
	// commissioner hands it (NetworkCommissioning with the Wi-Fi feature),
	// its Reporter answers WiFiNetworkDiagnostics (0x0036). Either or both;
	// a non-nil WiFi with neither is a configuration error. The node states
	// the RootNode device-type condition WiFi, under which RootNode lists
	// WiFiNetworkDiagnostics ("[WiFi]", device/root_node_gen.go), through
	// the assembler's RootDeviceConditions — with [Config].Snapshotter the
	// host's own assembler states it. EthernetNetworkDiagnostics stays
	// mounted beside it. nil is an Ethernet-attached node:
	// NetworkCommissioning with the Ethernet feature, no Wi-Fi cluster.
	WiFi *WiFi
	// MDNS is how the node advertises over DNS-SD ([MDNS]); nil is the
	// module's mDNS responder, which announces on matter.js's broadcast
	// schedule.
	MDNS MDNS
	// InterfaceCheck is how often the node compares the host's network
	// interfaces: the mDNS responder while it publishes, to say goodbye to
	// a lost address and announce the current ones, and GeneralDiagnostics
	// while NetworkInterfaces is observed, to report the change. Zero is
	// matter.js's 60 s (INTERFACE_CHECK_INTERVAL, Network.ts:91-95 at
	// 2fc8945be); negative disables the periodic check — a host that
	// learns of changes itself calls [Node.TriggerReannounce], which
	// re-announces the mDNS records; GeneralDiagnostics' NetworkInterfaces
	// is then current on each read and reports no change of its own.
	InterfaceCheck time.Duration
}

// interfaceCheck is the interval [Network.InterfaceCheck] selects: the
// 60 s default for zero, a disabled check (0) for a negative value.
func (n Network) interfaceCheck() time.Duration {
	switch {
	case n.InterfaceCheck < 0:
		return 0
	case n.InterfaceCheck == 0:
		return netwatchDefaultInterval
	}
	return n.InterfaceCheck
}

// TimeSynchronization is the root TimeSynchronization cluster (0x0038),
// mounted by default as the facade always did; RootNode carries it under
// an optional conformance (device/root_node_gen.go, generated from the
// snapshot). A default-on sub-system: nil mounts it with UTCTime and
// Granularity alone, [TimeSynchronizationOff] leaves it off and
// [TimeSynchronizationFeatures] selects features — the variants exclude
// each other by type (ADR 0025 principle 2).
type TimeSynchronization interface {
	// resolve is the variant as the node reads it: off, or the feature
	// configuration (nil for none).
	resolve() (off bool, cfg *TimeSynchronizationConfig)
}

// TimeSynchronizationOff leaves the cluster off the root. Without it
// GeneralDiagnostics has no UTC clock: TimeSnapshot answers SystemTimeMs
// alone and PosixTimeMs null, as matter.js
// GeneralDiagnosticsServer.timeSnapshot does without a
// TimeSynchronizationBehavior (GeneralDiagnosticsServer.ts:235-251 at
// 2fc8945be).
type TimeSynchronizationOff struct{}

// TimeSynchronizationFeatures mounts the cluster with the features TZ,
// NTPC, NTPS and TSC its selection names, after connectedhomeip
// ([TimeSynchronizationConfig]). The node persists their state in its store
// and clears a removed fabric's trusted time source; the config's
// Store is the node's.
//
// The node's UTC — UTCTime, and GeneralDiagnostics' TimeSnapshot — is
// [Config].Clock plus an offset, with or without features: SetUTCTime
// sets the offset, and so does the time client, which runs from Start
// while the host clock is no time source (PlatformTime): it
// reads the trusted time source's node over the client stack
// ([Config].Client) and falls back to NTPClient asking
// DefaultNTP, emitting TimeFailure when neither answers. The host
// clock is never set, and the offset is not persisted: a restart
// serves the host clock again.
type TimeSynchronizationFeatures TimeSynchronizationConfig

func (TimeSynchronizationOff) resolve() (off bool, cfg *TimeSynchronizationConfig) { return true, nil }

func (f TimeSynchronizationFeatures) resolve() (off bool, cfg *TimeSynchronizationConfig) {
	c := TimeSynchronizationConfig(f)
	return false, &c
}

// timeSynchronizationOf resolves t; nil mounts the cluster with no feature.
func timeSynchronizationOf(t TimeSynchronization) (off bool, cfg *TimeSynchronizationConfig) {
	if t == nil {
		return false, nil
	}
	return t.resolve()
}

// WiFi is a Wi-Fi node's interface: its commissioning driver and its
// WiFiNetworkDiagnostics.
type WiFi struct {
	// Driver scans and joins the Wi-Fi networks a commissioner configures:
	// non-nil mounts NetworkCommissioning with the Wi-Fi feature in place
	// of the Ethernet one — the network list of one, the 10 s scan and
	// 30 s connect maxima of connectedhomeip's Linux driver
	// (Linux/NetworkCommissioningDriver.h:61, :88-90 at 043d5633). The cluster keeps
	// the committed network in the node's store and rejoins it inside
	// [Node.Start], before the fabrics' operational records are published:
	// a network out of range holds Start for up to the connect timeout.
	// After a successful ConnectNetwork command the node re-announces its
	// DNS-SD records at once ([Node.TriggerReannounce]), as matter.js's
	// example does after its connect
	// (DummyWifiNetworkCommissioningServer.ts:132-133 at 2fc8945be); after
	// the rejoin at Start the trigger finds nothing published yet, and the
	// start sequence publishes the records right after it.
	// [Node.FactoryReset] has a driver that can leave the network it joined
	// (contract.WiFiDisconnector).
	// wifi/wpasupplicant is the Linux driver; nil mounts the Ethernet
	// server.
	Driver contract.WiFiDriver
	// Reporter answers WiFiNetworkDiagnostics' reads and ResetCounts
	// (WiFiReporter); nil mounts no cluster.
	Reporter WiFiReporter
	// Features is the cluster's FeatureMap: wifidiagdef.FeaturePacketCounts
	// (PKTCNT) and wifidiagdef.FeatureErrorCounts (ERRCNT, which brings
	// ResetCounts).
	Features wifidiagdef.Feature
	// Attributes are the optional attributes served
	// (wifidiagdef.AttrCurrentMaxRate).
	Attributes []datatype.AttributeID
}

// conditionWiFi is the RootNode device-type condition a Wi-Fi node states
// (the Base condition "WiFi", schema/devicetype_requirements_gen.go).
const (
	conditionWiFi     = "WiFi"
	conditionEthernet = "Ethernet"
)

// rootDeviceConditions are the device-type conditions the node states for
// its root endpoint: WiFi when it has a Wi-Fi interface.
func (c *Config) rootDeviceConditions() []string {
	// The root always carries EthernetNetworkDiagnostics (buildRootOptional,
	// unknownEthernet), so it states the Base condition "Ethernet" its
	// `[Ethernet]` requirement names; a Wi-Fi interface adds "WiFi".
	out := []string{conditionEthernet}
	if c.Network.WiFi != nil {
		out = append(out, conditionWiFi)
	}
	// An ICD states the condition RootNode's IcdManagement requirement
	// names ("Sit | Lit", root-node.element.ts:91): LIT for a LIT-capable
	// ICD, SIT otherwise.
	if c.ICD != nil {
		if c.ICD.Mode == ICDModeLIT {
			out = append(out, conditionLIT)
		} else {
			out = append(out, conditionSIT)
		}
	}
	return out
}

// Commissioning is matter.js `commissioning` (the State of
// CommissioningServer.ts:409-419 at 2fc8945be: passcode, discriminator)
// plus the SPAKE2+ PBKDF parameters the daemon configures
// (main.go:84-85 at b4ea1f96^).
type Commissioning struct {
	// Passcode is the setup passcode; it must pass setup.IsValidSetupPIN.
	Passcode uint32
	// Discriminator is the 12-bit commissioning discriminator.
	Discriminator uint16
	// PBKDFIterations is the SPAKE2+ PBKDF2 iteration count, within
	// [spake2.IterationsMin, spake2.IterationsMax].
	PBKDFIterations uint32
	// Salt is a SPAKE2+ salt, spake2.PBKDFMinSaltSize to
	// spake2.PBKDFMaxSaltSize bytes, still validated by [Config.Validate].
	// The node no longer answers a window with it: its own window and an
	// administrator's basic window each draw a fresh 32-byte salt when
	// they open, as matter.js does. A window the host opens with
	// [Node.OpenBasicWindow] takes the salt of its [WindowCredentials].
	Salt []byte
	// LocationCapability is GeneralCommissioning's LocationCapability
	// (Matter §11.10.6.4), the regulatory locations the node supports and
	// SetRegulatoryConfig admits (GeneralCommissioningServer.ts:173-192),
	// and the RegulatoryConfig the node starts with: [RegulatoryOutdoor] or
	// [RegulatoryIndoorOutdoor]. The zero value is IndoorOutdoor, matter.js's
	// default (packages/model/src/standard/elements/
	// general-commissioning.element.ts:31-38 at 2fc8945be, LocationCapability
	// `default: 2`, RegulatoryConfig defaulting to it) — so
	// [RegulatoryIndoor], which is 0, reads as the default here; a node
	// that supports indoor operation alone sets [Commissioning].IndoorOnly.
	LocationCapability gencommdef.RegulatoryLocationTypeEnum
	// IndoorOnly states LocationCapability Indoor: SetRegulatoryConfig then
	// admits Indoor alone. It excludes a non-zero LocationCapability.
	IndoorOnly bool
	// RefuseCountryCodeChange keeps a commissioner from setting the node's
	// Location: SetRegulatoryConfig answers ValueOutsideRange to a country
	// code other than the Location held and "XX". The zero value stores
	// the commissioner's code as BasicInformation's Location, matter.js's
	// default allowCountryCodeChange = true (GeneralCommissioningServer.ts:279
	// at 2fc8945be). A commissioner that sends a real code to a node that
	// refuses it may end the commissioning there.
	RefuseCountryCodeChange bool
	// CountryCodeWhitelist, when not empty, holds the two-character country
	// codes a commissioner may set; SetRegulatoryConfig answers
	// ValueOutsideRange to any other but the Location held, matter.js's
	// countryCodeWhitelist (GeneralCommissioningServer.ts:159-167 at
	// 2fc8945be). "XX", which a commissioner without a country sends, is
	// refused too on a node with another Location unless the list names it.
	CountryCodeWhitelist []string
	// BasicCommissioning serves AdministratorCommissioning's Basic feature
	// (BC): an administrator's OpenBasicCommissioningWindow opens a
	// commissioning window against this Passcode under this Discriminator,
	// WindowStatus BasicWindowOpen, where the enhanced command carries its
	// own verifier. Off by default, as matter.js serves the feature only
	// through AdministratorCommissioningServer.with("Basic")
	// (AdministratorCommissioningServer.ts:55-61, :115-127 at 2fc8945be);
	// a host that turns it on offers the weaker method knowingly (the
	// window's PASE runs against the fixed setup passcode).
	BasicCommissioning bool
	// TermsAndConditions serves GeneralCommissioning's TermsAndConditions
	// feature (TC): the terms a commissioner has to acknowledge with
	// SetTCAcknowledgements before CommissioningComplete succeeds, after
	// connectedhomeip (register row
	// BD-chip-GeneralCommissioning-TermsAndConditions; matter.js serves no
	// terms, GeneralCommissioningServer.ts:32 at 2fc8945be). nil leaves the
	// feature off. The node keeps the acceptance in its store, reverts a
	// tentative one with the fail-safe and resets it with the last fabric.
	// The row is served behind [Config].Surface's Extensions (ADR 0030).
	TermsAndConditions *TermsAndConditions
	// WindowOnDemand leaves the node's own commissioning window to the
	// host: the node opens none by itself — not at [Node.Start] while it
	// has no fabric, not after its last fabric is removed, not when a
	// [Node.OpenBasicWindow] window closes, not when the lockout after too
	// many failed attempts ends and not when
	// [Node.SetCommissioningBlocked] lifts. Until the host calls
	// [Node.OpenOwnWindow] (or [Node.OpenBasicWindow]) the node accepts
	// no PASE and publishes no commissionable record, over DNS-SD or BLE;
	// a commissioned node is unaffected. It is the start of a User-Intent
	// product (a button opens the window). The zero value opens the
	// window as before. Mirrors matter.js `commissioning.enabled: false`
	// (packages/node/src/behavior/system/commissioning/
	// CommissioningServer.ts:266-273, the field :410 at 2fc8945be).
	WindowOnDemand bool
	// RotatingDeviceID advertises the Rotating Device Identifier (TXT key
	// RI) in the commissionable record: a random 16-byte unique id the
	// node draws once and keeps in its store, and a lifetime counter the
	// store keeps too, advanced each time a commissioning window is
	// advertised, so the identifier changes with every window and across
	// restarts, and is not computable from the node's public identity.
	// Off by default, as connectedhomeip's build default
	// (src/setup_payload/BUILD.gn:19-22 at 043d5633,
	// chip_enable_rotating_device_id = false); matter.js emits no RI
	// (packages/protocol/src/advertisement/mdns/
	// CommissionableMdnsAdvertisement.ts:85-97 at 2fc8945be). A store
	// failure leaves RI out of that window's record rather than advertise
	// a value that does not rotate.
	RotatingDeviceID bool
	// Flow is the commissioning flow the onboarding payload states
	// ([FlowStandard], [FlowUserIntent], [FlowCustom]): the QR code's
	// flow field and, for a flow other than Standard, the long manual
	// code with the vendor and product id ([Node.SetupPayload],
	// [Node.PairingCodesFor]). It states the flow only; whether the node
	// opens its window by itself is WindowOnDemand. Mirrors matter.js
	// `commissioning.flowType` (CommissioningServer.ts:415, the QR code
	// :438, the manual code :446-454 at 2fc8945be).
	Flow CommissioningFlow
	// PairingHints is the commissionable record's pairing hint (the `PH`
	// key): how a user puts the device into commissioning mode, every
	// bit of [mdns.PairingHints]. Zero sends powerCycle | deviceManual
	// ([mdns.PairingHintsDefault]). A commissioner built on
	// connectedhomeip reads a hint with any of bits 16 to 22 set as no
	// hint at all (see [mdns.PairingHints]).
	PairingHints PairingHints
	// PairingInstruction is the record's `PI` key, the number or text a
	// hint that needs one refers to. A hint and an instruction that do
	// not belong together fail [Config.Validate] with
	// [mdns.ErrInvalidService]: at most one hint that needs an
	// instruction, that hint with an instruction, an instruction only
	// with such a hint ([mdns.CommissionableServiceConfig.Validate]).
	PairingInstruction string
}

// CommissioningFlow is the commissioning flow an onboarding payload
// states ([Commissioning].Flow): the QR code's two-bit flow field.
type CommissioningFlow uint8

const (
	// FlowStandard is the standard flow: the device is commissionable when
	// powered.
	FlowStandard CommissioningFlow = iota
	// FlowUserIntent is the user-intent flow: the user acts on the device
	// (a button) before it is commissionable — commonly with
	// [Commissioning].WindowOnDemand.
	FlowUserIntent
	// FlowCustom is the custom flow: the vendor's own steps, looked up by
	// vendor and product id.
	FlowCustom
)

// locationCapability is the LocationCapability the root's
// GeneralCommissioning serves: Indoor with IndoorOnly, IndoorOutdoor for the
// zero value (matter.js's model default,
// general-commissioning.element.ts:35-38 at 2fc8945be), else the value set.
func (c Commissioning) locationCapability() gencommdef.RegulatoryLocationTypeEnum {
	switch {
	case c.IndoorOnly:
		return gencommdef.RegulatoryLocationTypeIndoor
	case c.LocationCapability == gencommdef.RegulatoryLocationTypeIndoor:
		return gencommdef.RegulatoryLocationTypeIndoorOutdoor
	}
	return c.LocationCapability
}

// TermsAndConditions is the requirement [Commissioning].TermsAndConditions
// states: GeneralCommissioning's TCMinRequiredVersion, the acknowledgement
// bits every acceptance has to carry, and the optional TCUpdateDeadline
// (Matter epoch seconds; nil reads null).
type TermsAndConditions struct {
	Version          uint16
	Acknowledgements uint16
	UpdateDeadline   *uint32
}

// core converts the requirement to the server's configuration.
func (t *TermsAndConditions) core() *mattercore.TermsAndConditionsConfig {
	if t == nil {
		return nil
	}
	return &mattercore.TermsAndConditionsConfig{
		RequiredVersion: t.Version, RequiredAcknowledgements: t.Acknowledgements, UpdateDeadline: t.UpdateDeadline,
	}
}

// TimeFormatConfig is the start of the root's TimeFormatLocalization
// ([Config].TimeFormat). The node passes every field to the server
// unchanged and adds no default of its own: the rules are the server's
// ([mattercore.NewTimeFormatLocalization]).
type TimeFormatConfig struct {
	// HourFormat is the hour format the node starts with. Required: nil
	// is refused with [mattercore.ErrLocalizationConfig].
	HourFormat *tfldef.HourFormatEnum
	// ActiveCalendarType is the calendar the node starts with; nil is the
	// first of SupportedCalendarTypes. nil with an empty list is refused,
	// and so is a set calendar the list does not hold.
	ActiveCalendarType *tfldef.CalendarTypeEnum
	// SupportedCalendarTypes lists the calendars a controller may choose;
	// empty is ActiveCalendarType alone.
	SupportedCalendarTypes []tfldef.CalendarTypeEnum
	// NoFeatures serves the server without the CalendarFormat feature
	// (FeatureMap 0, HourFormat alone). A calendar beside it is refused.
	NoFeatures bool
}

// core converts the start to the server's configuration; nil is
// 24-hour and Gregorian.
func (t *TimeFormatConfig) core(version *schema.VersionProfile) mattercore.TimeFormatLocalizationConfig {
	if t == nil {
		return mattercore.TimeFormatLocalizationConfig{
			Version:            version,
			HourFormat:         new(tfldef.HourFormatV24Hr),
			ActiveCalendarType: new(tfldef.CalendarTypeGregorian),
		}
	}
	return mattercore.TimeFormatLocalizationConfig{
		Version:                version,
		HourFormat:             t.HourFormat,
		ActiveCalendarType:     t.ActiveCalendarType,
		SupportedCalendarTypes: slices.Clone(t.SupportedCalendarTypes),
		NoFeatures:             t.NoFeatures,
	}
}

// ProductDescription is matter.js `productDescription`
// (ProductDescriptionServer.ts:70-90).
type ProductDescription struct {
	// Name is the advertised device name; empty is
	// BasicInformation.NodeLabel, as the daemon advertises (main.go:327 at b4ea1f96^).
	// The name advertised — this one, or the NodeLabel standing in — is at
	// most 32 bytes; a longer one fails [Config.Validate].
	Name string
	// DeviceType is the device type the commissionable advertisement
	// carries (the DT key and the _T<id> subtype). 0 infers it from the
	// endpoints the node serves when it advertises, as matter.js's
	// ProductDescriptionServer does (ProductDescriptionServer.ts:43-63,
	// :93-126 at 2fc8945be): the first device type of the first endpoint of
	// a simple device type below the root and the Aggregator — a bridged
	// device's type. The first type found stays for the node's lifetime;
	// while no such endpoint is served the node advertises RootNode
	// (0x0016).
	DeviceType datatype.DeviceTypeID
	// VendorID and ProductID are the node's identity; both mandatory.
	VendorID  datatype.VendorID
	ProductID uint16
}

// BasicInformation is the root BasicInformation the daemon configures
// (examples/reference-bridge/wiring.go:103-114 at b4ea1f96^, buildRootClusters), plus
// ProductLabel from matter.js's example (BridgedDevicesNode.ts:29-65).
type BasicInformation struct {
	VendorName   string
	ProductName  string
	ProductLabel string
	// NodeLabel is the label the node serves on its first boot; empty is
	// the ProductName, as matter.js's BasicInformationServer.ts:68 at
	// 2fc8945be (setDefault("nodeLabel", state.productName)).
	NodeLabel    string
	SerialNumber string
	// UniqueID pins BasicInformation.UniqueID (quality F, Matter
	// §11.1.5.19) to a value the host persisted itself; at most 32 UTF-8
	// bytes. Empty, the facade pins it: the first boot of a store derives
	// one (mattercore.DeriveUniqueID over the vendor, product, NodeLabel
	// and SerialNumber) and keeps it under store.SettingUniqueID, every
	// later boot serves the stored value — matter.js creates uniqueId
	// once when the state has none and persists it
	// (BasicInformationServer.ts:89-91), so a later edit to NodeLabel does
	// not re-identify the node under a controller's cache. A boot with
	// [Config].RotateUniqueIDs serves a per-boot value and pins nothing,
	// so the next boot without rotation serves the value pinned before it.
	// Leave the field empty unless the host owns the node's identity: a
	// value here replaces the facade's pin, silently.
	UniqueID              string
	HardwareVersion       uint16
	HardwareVersionString string
	SoftwareVersion       uint32
	SoftwareVersionString string
	// ProductAppearance is the optional ProductAppearance attribute: the
	// product's finish and primary colour (a null PrimaryColor is served
	// as null). nil serves no ProductAppearance. A Finish or PrimaryColor
	// outside its enum fails [Config.Validate].
	ProductAppearance *basicdef.ProductAppearanceStruct
}

// basicInformationChecks holds a value to the generated BasicInformation
// definition's type and constraint (specserver.Elements.CheckValue): the
// constraints are the schema's, never stated here.
var basicInformationChecks = versiondef.Derive(basicdef.Definition, func(def *spec.Cluster) (*specserver.Elements, error) {
	return specserver.NewElements(def, specserver.Selection{})
})

// constraintErrors refuses each BasicInformation string beyond its
// attribute's constraint in the generated definition (VendorName,
// ProductName, ProductLabel, NodeLabel, SerialNumber and the two version
// strings), naming the attribute and the constraint: served as it is, an
// over-long value is a wrong answer to every controller. An empty string
// is the field's default (NodeLabel the ProductName, a version string the
// server's fallback) and is not checked here.
func (b BasicInformation) constraintErrors(version *schema.VersionProfile) []error {
	inst, err := basicInformationChecks.At(version)
	if err != nil {
		return []error{fmt.Errorf("node: the BasicInformation definition: %w", err)}
	}
	var errs []error
	for _, f := range []struct {
		attr  datatype.AttributeID
		value string
	}{
		{basicdef.AttrVendorName, b.VendorName},
		{basicdef.AttrProductName, b.ProductName},
		{basicdef.AttrProductLabel, b.ProductLabel},
		{basicdef.AttrNodeLabel, b.NodeLabel},
		{basicdef.AttrSerialNumber, b.SerialNumber},
		{basicdef.AttrHardwareVersionString, b.HardwareVersionString},
		{basicdef.AttrSoftwareVersionString, b.SoftwareVersionString},
	} {
		if f.value == "" {
			continue
		}
		if _, err := inst.CheckValue(f.attr, f.value, nil); err != nil {
			a := inst.Definition().Attribute(f.attr)
			errs = append(errs, fmt.Errorf("node: BasicInformation.%s (constraint %q): %w", a.Name, a.Constraint.Text, err))
		}
	}
	if b.ProductAppearance != nil {
		if _, err := inst.CheckValue(basicdef.AttrProductAppearance, *b.ProductAppearance, nil); err != nil {
			errs = append(errs, fmt.Errorf("node: BasicInformation.ProductAppearance: %w", err))
		}
	}
	return errs
}

// defaultNodeLabel sets an empty NodeLabel to the ProductName, before
// anything reads it: the root serves it, the commissionable record
// advertises it when ProductDescription.Name is empty, and the first
// boot derives UniqueID from it. Mirrors matter.js
// packages/node/src/behaviors/basic-information/BasicInformationServer.ts:68
// at 2fc8945be — setDefault("nodeLabel", state.productName).
func (b *BasicInformation) defaultNodeLabel() {
	if b.NodeLabel == "" {
		b.NodeLabel = b.ProductName
	}
}

// Store is where the node keeps its fabrics, credentials, ACL, groups,
// subscriptions, settings and endpoint numbers: a SQLite file the node
// opens ([StorePath]), a database the host opened ([StoreDB]), or the
// host's own two stores ([StorePorts]). The variants are the whole set;
// [Config].Store without one fails [Config.Validate].
type Store interface {
	// spec is the store the variant names, as the node resolves it.
	spec() storeSpec
}

// StorePath is a SQLite file the node opens (creating it on first use)
// with the pure-Go driver modernc.org/sqlite, foreign keys on, a 5 s
// busy timeout and the write-ahead log ([store.OpenSQLite]), and treats as
// [StoreDB]; [Node.Stop] closes it. A file an earlier release kept in the
// rollback journal is converted at its first open.
type StorePath struct {
	// Path is the file; required.
	Path string
	// MustExist refuses a file that is missing, empty or never held a store
	// with [store.ErrNoStore] ([StoreDB].MustExist), and creates none.
	MustExist bool
	// Sealer seals the credential store's secrets ([StoreDB].Sealer).
	Sealer Sealer
	// Credentials overrides the credential store built on the file
	// ([StoreDB].Credentials); it excludes Sealer.
	Credentials StorePort
	// Endpoints overrides the endpoint-number store built on the file
	// ([StoreDB].Endpoints).
	Endpoints EndpointStore
}

// StoreDB is a SQLite database the host opened and keeps. The node
// applies both schemas (store.Apply, sqlitestore.Apply) and opens the two
// stores on it, as the daemon's openDB does (persist.go:95-110); the
// caller picks the SQLite driver and owns the handle. [Node.FactoryReset]
// scrubs it ([store.Scrub]) after the erase. Every pooled connection needs
// PRAGMA foreign_keys(1) on its DSN (store.OpenSQLite sets it):
// store.Apply refuses a handle without it ([store.ErrForeignKeysOff]), and
// New returns that error.
type StoreDB struct {
	// DB is the database; required.
	DB *sql.DB
	// MustExist makes New refuse a database that holds no store of an
	// earlier start, with [store.ErrNoStore] and before anything is written
	// into it. Without it such a database starts a new node, without fabrics
	// and with new endpoint numbers, and New logs a warning
	// (matter.node.store.new), which a first start has too. A host that knows
	// it ran before sets it, so that a file that was lost, a volume that is
	// not mounted or a wrong path does not pass for a first start. A store
	// [Node.FactoryReset] erased holds one. A host whose own tool creates the
	// tables asks [store.Inspect] itself, before that tool runs.
	MustExist bool
	// Sealer seals the secrets of the credential store the node builds on
	// the database (opt-in): New applies the schema (store.Apply) and
	// opens the store with store.NewSealed, which seals the clear rows it
	// finds, marks the database with its seal canary and scrubs the file;
	// New returns its error. A scrub that cannot finish (a full disk, a
	// reader on the -wal) is no error: the node logs one warning and a
	// later start scrubs (store.Store.ScrubOwed). The key must live
	// outside the database (docs/security.md, "Sealing at rest");
	// [Reseal] moves the database to a new key while no node runs on it.
	// Every later start needs the same sealer: under another key New
	// fails with an error that wraps store.ErrUnseal (NewSealed opens the
	// canary first); a store without one reads a sealed secret as
	// store.ErrNoSealer and writes none. It excludes Credentials (an
	// override is sealed by the host that built it).
	Sealer Sealer
	// Credentials overrides the credential store built on the database.
	// [Node.FactoryReset] erases it through [store.Eraser]; the erase of a
	// SQLite store (store.New) scrubs the file it is on.
	Credentials StorePort
	// Endpoints overrides the endpoint-number store built on the
	// database. [Node.FactoryReset] erases its records row by row and does
	// not scrub the file they live in: on the host's own database the
	// deleted bytes may stay in it until the host runs [store.Scrub] on
	// that file.
	Endpoints EndpointStore
}

// StorePorts is the host's own two stores, with no database of the
// node's. [Node.FactoryReset] erases the credential store through
// [store.Eraser] and the endpoint records row by row.
type StorePorts struct {
	// Credentials is the credential store; required.
	Credentials StorePort
	// Endpoints is the endpoint-number store; required.
	Endpoints EndpointStore
}

func (s StorePath) spec() storeSpec {
	return storeSpec{Path: s.Path, MustExist: s.MustExist, Sealer: s.Sealer, Credentials: s.Credentials, Endpoints: s.Endpoints}
}

func (s StoreDB) spec() storeSpec {
	return storeSpec{DB: s.DB, MustExist: s.MustExist, Sealer: s.Sealer, Credentials: s.Credentials, Endpoints: s.Endpoints}
}

func (s StorePorts) spec() storeSpec {
	return storeSpec{Credentials: s.Credentials, Endpoints: s.Endpoints}
}

// storeSpec is a [Store] variant resolved: the file, the database or
// neither, the sealer and the overrides. The node fills DB (for a Path),
// Credentials and Endpoints as it opens the stores.
type storeSpec struct {
	Path        string
	DB          *sql.DB
	MustExist   bool
	Sealer      Sealer
	Credentials StorePort
	Endpoints   EndpointStore
}

// storeErrors checks what the variants' types do not express: a variant
// at all, its required field, and a sealer beside an override.
func storeErrors(s Store) error {
	switch v := s.(type) {
	case nil:
		return errors.New("node: Store is required: StorePath, StoreDB or StorePorts")
	case StorePath:
		if v.Path == "" {
			return errors.New("node: StorePath.Path is required")
		}
	case StoreDB:
		if v.DB == nil {
			return errors.New("node: StoreDB.DB is required")
		}
	case StorePorts:
		if v.Credentials == nil || v.Endpoints == nil {
			return errors.New("node: StorePorts needs both Credentials and Endpoints")
		}
		return nil
	default:
		return fmt.Errorf("node: Store %T is not StorePath, StoreDB or StorePorts", s)
	}
	if sp := s.spec(); sp.Sealer != nil && sp.Credentials != nil {
		return fmt.Errorf("node: %s.Sealer seals the credential store the node builds; it excludes Credentials", strings.TrimPrefix(fmt.Sprintf("%T", s), "node."))
	}
	return nil
}

// Attestation is the device attestation material: a vendor chain on disk
// ([AttestationFromFiles]), a chain and Certification Declaration in
// memory ([AttestationMaterial]), or a provider asked on the
// commissioner's first request ([AttestationProvider]). nil is the CSA
// test chain and test Certification Declaration for the configured vendor
// and product. The variants exclude each other by type.
type Attestation interface {
	isAttestation()
}

// AttestationFromFiles names a vendor chain on disk; [New] loads it. Files
// that name nothing keep the CSA test chain; a chain that does not load,
// or names another product than ProductDescription's, fails New.
type AttestationFromFiles struct {
	// Files names the chain's files.
	Files AttestationFiles
	// BlockCommissioningOnError keeps a node whose Files do not load
	// running: it serves the test chain, refuses every commissioning
	// ([Node.SetCommissioningBlocked] with the load error) and reports the
	// error in [Node.AttestationError]. Controllers already paired keep
	// working — attestation is checked only while a controller
	// commissions.
	BlockCommissioningOnError bool
}

// AttestationMaterial is a chain and Certification Declaration the host
// holds (an HSM-held key, say).
type AttestationMaterial struct {
	// Chain is the DAC, its signer and the PAI; nil is the CSA test chain.
	// Its DAC and PAI must name the ProductDescription's vendor and
	// product, as a chain AttestationFromFiles loads must: another
	// product's fails New with attestation.ErrProductMismatch.
	Chain *AttestationChain
	// CertificationDeclaration is the CMS-signed CD; nil is the CSA test
	// CD for the vendor and product.
	CertificationDeclaration []byte
}

// AttestationProvider supplies the chain and the CD when a commissioner
// first asks for them — the first AttestationRequest,
// CertificateChainRequest or CSRRequest — never at [New] or
// [Node.Start]; a nil chain or CD it returns is the CSA test material, as
// for [AttestationMaterial]. A failed call fails that request and is
// retried on the next; so does a chain of another product than
// ProductDescription's (attestation.ErrProductMismatch). Mirrors matter.js
// OperationalCredentialsServer.State.certification, which takes an async
// provider (packages/protocol/src/certificate/DeviceCertification.ts:185,
// built on first use by OperationalCredentialsServer.ts:561-573 at
// 2fc8945be).
type AttestationProvider func(ctx context.Context) (chain *AttestationChain, certificationDeclaration []byte, err error)

func (AttestationFromFiles) isAttestation() {}
func (AttestationMaterial) isAttestation()  {}
func (AttestationProvider) isAttestation()  {}

// OTAConfig mounts the OTA Software Update Requestor (ADR 0019).
type OTAConfig struct {
	// Dir receives the downloads; mandatory.
	Dir string
	// Applier carries out an update and asks the user's consent; mandatory
	// ([ErrOTAApplierRequired]): only the product knows how to install an
	// image and restart into it. matter.js has no installing default
	// either — its applyUpdate and requestUserConsent throw until a product
	// overrides them (OtaSoftwareUpdateRequestorServer.ts:1337-1339,
	// :1341-1348 at 2fc8945be). The reference daemon's (examples/reference-bridge/ota.go)
	// checks the image's digest, vendor and product and keeps it under
	// Dir/applied.
	//
	// The image comes from a provider any administrator can name. The node has
	// checked its header, its payload's size and digest and its version when it
	// hands it over; the vendor and product ids and the vendor's signature are
	// the Applier's to verify before it installs
	// ([mattercore.OTAApplier].ApplyUpdate).
	Applier OTAApplier
	// CanConsent declares that the node can ask its user for consent
	// (Applier.RequestUserConsent): the requestor then sends
	// RequestorCanConsent in its QueryImage, and an update that needs
	// consent is asked for. False, the default, ignores such an update and
	// marks the provider as having none. Mirrors matter.js's canConsent,
	// false by default (OtaSoftwareUpdateRequestorServer.ts:1420-1425;
	// :748-754 ignores the update, :864 sends requestorCanConsent only
	// with it; at 2fc8945be).
	CanConsent bool
	// AnnouncedUpdateQueryDelay is the wait between an UpdateAvailable or Urgent
	// announcement and the query it schedules; 0 is a random 1-600 s
	// (OtaSoftwareUpdateRequestorServer.ts:419, :1358-1367 at 2fc8945be).
	AnnouncedUpdateQueryDelay time.Duration
	// TransferProtocols are the download protocols the requestor announces
	// (mattercore.OTARequestorConfig.TransferProtocols); empty is BDX
	// alone. Add [OTADownloadHTTPS] only where the node reaches the image
	// hosts; a list without [OTADownloadBDXSynchronous] fails the build.
	TransferProtocols []OTADownloadProtocol
	// HTTPClient sends an HTTPS download's GET; nil is the module's client,
	// which connects to public addresses only and follows a redirect only to
	// an https:// target. Where the images are on the local network the host
	// passes its own, such as an *http.Client; which addresses and redirects
	// that one takes is the host's policy (mattercore.OTARequestorConfig).
	HTTPClient OTAHTTPClient
	// MaxDownloadSize is the largest OTA image in bytes a BDX or an HTTPS
	// download accepts; 0 is 102,400,000 bytes, matter.js's default
	// (mattercore.OTARequestorConfig). HTTPSIdleTimeout is the time an
	// HTTPS download may receive nothing; 0 is 60 seconds. A download may take
	// 24 hours in all, over BDX as over HTTPS.
	MaxDownloadSize  int64
	HTTPSIdleTimeout time.Duration
}

// ErrInvalidConfig wraps every [Config.Validate] failure.
var ErrInvalidConfig = errors.New("node: invalid configuration")

// ErrOTAApplierRequired is the [Config.Validate] failure, wrapped in
// [ErrInvalidConfig], of an [OTAConfig] without its Applier: [New] fails
// rather than mount a requestor that could download an image and never
// install it.
var ErrOTAApplierRequired = errors.New("node: OTA.Applier must be set")

// setupPasscodeMax is the Matter §5.1.1.6 upper bound the daemon checks
// (main.go:112-117 at b4ea1f96^).
const setupPasscodeMax = 99999998

// defaultSupportedFabrics is the facade's default of SupportedFabrics.
const defaultSupportedFabrics = 5

// supportedFabricsRange is the constraint of SupportedFabrics, 5 to 254 (Core
// §11.18.5; operational-credentials.element.ts:38-41 at 2fc8945be).
func supportedFabricsRange(version *schema.VersionProfile) spec.Constraint {
	return opcredsdef.Definition(version).Attribute(opcredsdef.AttrSupportedFabrics).Constraint
}

// maxDeviceNameBytes bounds the commissionable record's `DN` key, the
// advertised device name (mdns.CommissionableServiceConfig.DeviceName:
// at most 32 UTF-8 bytes).
const maxDeviceNameBytes = 32

// advertisedName is the device name the commissionable record carries:
// ProductDescription.Name, else the NodeLabel, which defaults to the
// ProductName (BasicInformation.defaultNodeLabel).
func (c *Config) advertisedName() string {
	switch {
	case c.ProductDescription.Name != "":
		return c.ProductDescription.Name
	case c.BasicInformation.NodeLabel != "":
		return c.BasicInformation.NodeLabel
	}
	return c.BasicInformation.ProductName
}

// maxUniqueIDBytes is the UniqueID attribute's length ceiling (Matter
// §11.1.5.19, 32 UTF-8 bytes), the bound mattercore.NewBasicInformation
// enforces too.
const maxUniqueIDBytes = 32

// validSetupPIN is the one passcode check: the Matter §5.1.1.6 range and
// the trivially-guessable list.
func validSetupPIN(pin uint32) bool { return pin <= setupPasscodeMax && setup.IsValidSetupPIN(pin) }

// errSetupPIN is the failure every passcode check reports. It names the
// rule and not the value: the text reaches the host's log, and a refused
// passcode is still the passcode of the device it was configured for —
// the rule secure/setup's errors follow.
var errSetupPIN = errors.New("node: the setup passcode is invalid: zero, above 99999998 or on the trivially-guessable list")

// The checks [Config.Validate] and [Node.OpenBasicWindow] share, against
// the bounds above.
func checkDiscriminator(d uint16) error {
	if d > MaxDiscriminator {
		return fmt.Errorf("node: discriminator %d exceeds the 12-bit maximum %d", d, MaxDiscriminator)
	}
	return nil
}

func checkPBKDF(iterations int64, saltLen int) []error {
	var errs []error
	if iterations < PBKDFIterationsMin || iterations > PBKDFIterationsMax {
		errs = append(errs, fmt.Errorf("node: PBKDF iterations %d not in [%d, %d]", iterations, PBKDFIterationsMin, PBKDFIterationsMax))
	}
	if saltLen < PBKDFSaltMin || saltLen > PBKDFSaltMax {
		errs = append(errs, fmt.Errorf("node: PBKDF salt is %d bytes, want %d to %d", saltLen, PBKDFSaltMin, PBKDFSaltMax))
	}
	return errs
}

// AggregatorIdentify is [Config].AggregatorIdentify: the Aggregator
// endpoint's IdentifyType and the host's handler of its Identify server.
type AggregatorIdentify struct {
	// Type is the IdentifyType the Aggregator's Identify server serves; the
	// zero value is None. A value outside IdentifyTypeEnum fails
	// [Config.Validate].
	Type identifydef.IdentifyTypeEnum
	// Handler is the host's handler of the Aggregator's Identify and
	// TriggerEffect commands and its IdentifyTime writes; nil runs none.
	Handler contract.IdentifyHandler
}

// Validate holds the surface policies' own check, the Matter version first
// ([surface.Policies.Validate]), and the checks the daemon applies to its flags
// (main.go:108-124 at b4ea1f96^): the discriminator's 12 bits, the passcode's range
// and the trivially-guessable list, the PBKDF iteration range and salt
// length the SPAKE2+ verifier needs, and the identity the bridge and the
// assembler refuse to start without. The bounds are this package's
// [MaxDiscriminator], [PBKDFIterationsMin], [PBKDFIterationsMax],
// [PBKDFSaltMin] and [PBKDFSaltMax]; the passcode check is
// [ValidateSetupPIN] — a host checks its own configuration against them
// before New.
//
// An empty BasicInformation.NodeLabel is valid: New serves the
// ProductName ([BasicInformation.defaultNodeLabel]).
func (c *Config) Validate() error {
	var errs []error
	if err := c.Surface.Validate(); err != nil {
		errs = append(errs, err)
	}
	if t := c.AggregatorIdentify.Type; t > identifydef.IdentifyTypeActuator {
		errs = append(errs, fmt.Errorf("node: AggregatorIdentify.Type %d is not an IdentifyTypeEnum value", t))
	}
	cm := c.Commissioning
	if err := checkDiscriminator(cm.Discriminator); err != nil {
		errs = append(errs, err)
	}
	if !validSetupPIN(cm.Passcode) {
		errs = append(errs, errSetupPIN)
	}
	errs = append(errs, checkPBKDF(int64(cm.PBKDFIterations), len(cm.Salt))...)
	if c.ProductDescription.VendorID == 0 || c.ProductDescription.ProductID == 0 {
		errs = append(errs, errors.New("node: ProductDescription.VendorID and ProductID must be non-zero"))
	}
	if err := storeErrors(c.Store); err != nil {
		errs = append(errs, err)
	}
	// A mode that is none of warn, strict and off fails the node's
	// construction. Mirrors matter.js
	// packages/node/src/node/server/DeviceTypeConformanceService.ts:681-692
	// at 2fc8945be (modeOf: an unknown endpoint.validation value throws).
	switch c.DeviceTypeValidation {
	case endpoint.DeviceTypeValidationWarn, endpoint.DeviceTypeValidationStrict, endpoint.DeviceTypeValidationOff:
	default:
		errs = append(errs, fmt.Errorf("node: DeviceTypeValidation %d is not a mode; it must be one of warn, strict, off", int(c.DeviceTypeValidation)))
	}
	if c.BootReason > gendiagdef.BootReasonSoftwareReset {
		errs = append(errs, fmt.Errorf("node: BootReason %d is not a BootReasonEnum value", c.BootReason))
	}
	if cm.LocationCapability > gencommdef.RegulatoryLocationTypeIndoorOutdoor {
		errs = append(errs, fmt.Errorf("node: LocationCapability %d is not a RegulatoryLocationTypeEnum value", cm.LocationCapability))
	}
	for _, code := range cm.CountryCodeWhitelist {
		if len(code) != 2 {
			errs = append(errs, fmt.Errorf("node: Commissioning.CountryCodeWhitelist: %q is not a two-character country code", code))
		}
	}
	if cm.IndoorOnly && cm.LocationCapability != gencommdef.RegulatoryLocationTypeIndoor {
		errs = append(errs, fmt.Errorf("node: Commissioning.IndoorOnly excludes LocationCapability %d", cm.LocationCapability))
	}
	errs = append(errs, cm.onboardingErrors()...)
	if len(c.BasicInformation.UniqueID) > maxUniqueIDBytes {
		errs = append(errs, fmt.Errorf("node: BasicInformation.UniqueID is %d bytes, at most %d", len(c.BasicInformation.UniqueID), maxUniqueIDBytes))
	}
	// Without a served version there is no definition to hold a value to; the
	// refused version is in errs already.
	version, versionErr := c.Surface.Version.Profile()
	if versionErr == nil {
		errs = append(errs, c.BasicInformation.constraintErrors(version)...)
		if f, r := int64(c.Limits.SupportedFabrics), supportedFabricsRange(version); f != 0 && (f < r.Min.Int || f > r.Max.Int) {
			errs = append(errs, fmt.Errorf("node: SupportedFabrics %d is not within %s", f, r.Text))
		}
	}
	errs = append(errs, c.advertisementErrors()...)
	errs = append(errs, c.tlsLevelErrors()...)
	errs = append(errs, c.Limits.validate()...)
	errs = append(errs, sessionsErrors(c.Sessions)...)
	errs = append(errs, c.timeSynchronizationErrors()...)
	switch at := c.Attestation.(type) {
	case nil, AttestationFromFiles, AttestationMaterial:
	case AttestationProvider:
		if at == nil {
			errs = append(errs, errors.New("node: AttestationProvider is nil; a nil Attestation is the test chain"))
		}
	default:
		errs = append(errs, fmt.Errorf("node: Attestation %T is not AttestationFromFiles, AttestationMaterial or AttestationProvider", c.Attestation))
	}
	errs = append(errs, c.optionalErrors()...)
	if err := errors.Join(errs...); err != nil {
		return fmt.Errorf("%w: %w", ErrInvalidConfig, err)
	}
	return nil
}

// onboardingErrors checks what the onboarding payload and the
// commissionable record state: a known flow, a pairing hint and
// instruction that belong together.
func (c Commissioning) onboardingErrors() []error {
	var errs []error
	if err := (mdns.CommissionableServiceConfig{Hints: c.PairingHints, PairingInstruction: c.PairingInstruction}).Validate(); err != nil {
		errs = append(errs, fmt.Errorf("node: Commissioning.PairingHints and PairingInstruction: %w", err))
	}
	if c.Flow > FlowCustom {
		errs = append(errs, fmt.Errorf("node: Commissioning.Flow %d is not a flow; it must be one of FlowStandard, FlowUserIntent, FlowCustom", c.Flow))
	}
	return errs
}

// advertisementErrors checks the advertiser's configuration: a variant of
// [MDNS], a host's advertiser where MDNSAdvertiser names one, and the
// advertised device name fits the record's `DN` key.
func (c *Config) advertisementErrors() []error {
	var errs []error
	switch m := c.Network.MDNS.(type) {
	case nil, MDNSOff, MDNSResponder:
	case MDNSAdvertiser:
		if m.Advertiser == nil {
			errs = append(errs, errors.New("node: MDNSAdvertiser.Advertiser is required"))
		}
	default:
		errs = append(errs, fmt.Errorf("node: Network.MDNS %T is not MDNSOff, MDNSResponder or MDNSAdvertiser", c.Network.MDNS))
	}
	if name := c.advertisedName(); len(name) > maxDeviceNameBytes {
		errs = append(errs, fmt.Errorf("node: the advertised device name %q is %d bytes, at most %d (ProductDescription.Name, else BasicInformation.NodeLabel)", name, len(name), maxDeviceNameBytes))
	}
	return errs
}

// optionalErrors checks the optional sub-systems a Config turns on: each
// one's own required fields.
func (c *Config) optionalErrors() []error {
	var errs []error
	if c.Health != nil && c.Health.Interval < 0 {
		errs = append(errs, fmt.Errorf("node: Health.Interval %v is negative", c.Health.Interval))
	}
	errs = append(errs, c.boundErrors()...)
	if n := c.Network.TCP.MaxInboundConnections; n < 0 {
		errs = append(errs, fmt.Errorf("node: Network.TCP.MaxInboundConnections %d is negative", n))
	}
	if w := c.Network.WiFi; w != nil && w.Driver == nil && w.Reporter == nil {
		errs = append(errs, errors.New("node: Network.WiFi needs its Driver, its Reporter or both"))
	}
	m, _ := responderOf(c.Network.MDNS)
	for i, name := range m.Interfaces {
		switch {
		case strings.TrimSpace(name) == "":
			errs = append(errs, fmt.Errorf("node: MDNSResponder.Interfaces[%d] is empty", i))
		case slices.Contains(m.Interfaces[:i], name):
			errs = append(errs, fmt.Errorf("node: MDNSResponder.Interfaces names %q twice", name))
		}
	}
	if c.TLS != nil && c.TLS.CertificatePort == nil {
		errs = append(errs, errNoCertificatePort)
	}
	if c.TLS != nil {
		errs = append(errs, c.TLS.capacityErrors()...)
	}
	if c.OTA != nil && c.OTA.Dir == "" {
		errs = append(errs, errors.New("node: OTA.Dir must be set"))
	}
	if c.OTA != nil && c.OTA.Applier == nil {
		errs = append(errs, ErrOTAApplierRequired)
	}
	if version, err := c.Surface.Version.Profile(); err == nil && c.ICD != nil {
		if err := c.ICD.validate(version); err != nil {
			errs = append(errs, err)
		}
	}
	return errs
}

// minPeriod is the shortest period Validate takes for the node's own
// periodic work — the health probe, the interface check: a period below
// it runs the work back to back for nothing a host can observe. A module
// rule.
const minPeriod = time.Second

// maxHostLabel is the longest mDNS host-name override, one DNS label
// before ".local": connectedhomeip's kHostNameMaxLength, 40 bytes
// (src/lib/dnssd/Constants.h:32-36 at 043d5633), below RFC 1035's 63 for a
// label.
const maxHostLabel = 40

// boundErrors refuses the Config values no other check bounds: a probe or
// interface-check period below [minPeriod] (a negative InterfaceCheck
// stays the documented "off"); a negative OTA HTTPS limit or
// announced-update delay, which would read as the default or as no wait;
// an advertised device type the schema does not define; and an mDNS host
// name that is not one DNS label.
func (c *Config) boundErrors() []error {
	var errs []error
	if c.Health != nil && c.Health.Interval > 0 && c.Health.Interval < minPeriod {
		errs = append(errs, fmt.Errorf("node: Health.Interval %v is below %v", c.Health.Interval, minPeriod))
	}
	if d := c.Network.InterfaceCheck; d > 0 && d < minPeriod {
		errs = append(errs, fmt.Errorf("node: Network.InterfaceCheck %v is below %v (negative turns the check off)", d, minPeriod))
	}
	if o := c.OTA; o != nil {
		if o.MaxDownloadSize < 0 {
			errs = append(errs, fmt.Errorf("node: OTA.MaxDownloadSize %d is negative", o.MaxDownloadSize))
		}
		if o.HTTPSIdleTimeout < 0 {
			errs = append(errs, fmt.Errorf("node: OTA.HTTPSIdleTimeout %v is negative", o.HTTPSIdleTimeout))
		}
		if o.AnnouncedUpdateQueryDelay < 0 {
			errs = append(errs, fmt.Errorf("node: OTA.AnnouncedUpdateQueryDelay %v is negative", o.AnnouncedUpdateQueryDelay))
		}
	}
	if dt := c.ProductDescription.DeviceType; dt != 0 {
		// A Version that resolves to none is an error of its own.
		if p, err := c.Surface.Version.Profile(); err == nil {
			if _, ok := p.DeviceTypeRevision(dt); !ok {
				errs = append(errs, fmt.Errorf("node: ProductDescription.DeviceType 0x%04X is not a device type of Matter %s", dt, p.Line()))
			}
		}
	}
	if m, _ := responderOf(c.Network.MDNS); m.HostName != "" && (strings.ContainsAny(m.HostName, ". \t") || len(m.HostName) > maxHostLabel) {
		errs = append(errs, fmt.Errorf("node: MDNSResponder.HostName %q is not one DNS label of at most %d bytes (without \".local\")", m.HostName, maxHostLabel))
	}
	return errs
}

// timeSynchronizationErrors refuses a TimeSynchronization that is none of
// the variants (a pointer to one, say).
func (c *Config) timeSynchronizationErrors() []error {
	switch c.TimeSynchronization.(type) {
	case nil, TimeSynchronizationOff, TimeSynchronizationFeatures:
		return nil
	}
	return []error{fmt.Errorf("node: TimeSynchronization %T is not TimeSynchronizationOff or TimeSynchronizationFeatures", c.TimeSynchronization)}
}

// hasBLE reports whether the node has a Bluetooth LE peripheral
// ([Network].GATT).
func (n Network) hasBLE() bool {
	return n.GATT != nil
}
