// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package controller

import (
	"thingfabric.dev/go-fabric/bdx"
	"thingfabric.dev/go-fabric/client/discovery"
	"thingfabric.dev/go-fabric/client/peer"
	"thingfabric.dev/go-fabric/clock"
	"thingfabric.dev/go-fabric/cluster/camera"
	mattercore "thingfabric.dev/go-fabric/cluster/core"
	gencomm "thingfabric.dev/go-fabric/cluster/spec/generalcommissioning"
	"thingfabric.dev/go-fabric/controller/attestation"
	"thingfabric.dev/go-fabric/controller/ble"
	"thingfabric.dev/go-fabric/controller/commissioner"
	"thingfabric.dev/go-fabric/controller/link"
	"thingfabric.dev/go-fabric/controller/softwareupdate"
	"thingfabric.dev/go-fabric/controller/timesync"
	"thingfabric.dev/go-fabric/dcl"
	"thingfabric.dev/go-fabric/diag"
	"thingfabric.dev/go-fabric/diagevent"
	"thingfabric.dev/go-fabric/diagreport"
	"thingfabric.dev/go-fabric/groups"
	"thingfabric.dev/go-fabric/mdns"
	"thingfabric.dev/go-fabric/store"
	"thingfabric.dev/go-fabric/surface"
	"thingfabric.dev/go-fabric/thread/brdiscovery"
	"thingfabric.dev/go-fabric/thread/netdiag"
	"thingfabric.dev/go-fabric/transport/route"
	"thingfabric.dev/go-fabric/transport/udp"
)

// The lower packages' types a signature of this package names, under names
// the facade owns (ADR 0025 principle 3): each is the same type as the one
// in brackets, so a value moves between the facade and the seam without a
// conversion. script/archcheck holds every exported signature of
// controller to its own types, these aliases, controller/client and the
// facade packages.

// The Matter versions for [Config].Version ([surface.Matter16],
// [surface.Matter17]); [surface.Versions] lists what the module serves and
// which of it is a preview.
const (
	Matter16 Version = surface.Matter16
	Matter17 Version = surface.Matter17
)

// Version is the Matter version the controller speaks, [Config].Version
// ([surface.Version]).
type Version = surface.Version

// The seams [Controller] hands out.
type (
	// Commissioner commissions nodes onto the controller's fabric,
	// [Controller.Commissioner] ([commissioner.Commissioner]).
	Commissioner = commissioner.Commissioner
	// Fabric is the controller's side of its fabric, [Controller.Fabric]
	// ([commissioner.Fabric]).
	Fabric = commissioner.Fabric
	// PeerSet is the controller's peers and their operational connections,
	// [Controller.Peers] ([peer.Set]).
	PeerSet = peer.Set
	// BDXResponder serves the BDX exchanges peers open, [Controller.BDX]
	// ([bdx.Responder]).
	BDXResponder = bdx.Responder
	// Links is the controller's link operation, [Controller.Links]
	// ([link.Operator]).
	Links = link.Operator
	// GroupKeySet is one group key set of a fabric
	// ([store.GroupKeySet]).
	GroupKeySet = store.GroupKeySet
	// CameraRequestor is the controller's WebRTC Transport Requestor
	// server, [Controller.CameraRequestor] ([camera.Requestor]).
	CameraRequestor = camera.Requestor
	// VendorInfoService resolves vendor ids to vendor information,
	// [Controller.VendorInfo] ([dcl.VendorInfoService]).
	VendorInfoService = dcl.VendorInfoService
	// BorderRouterRegistry is the passive border-router registry,
	// [Controller.BorderRouters] ([brdiscovery.Registry]).
	BorderRouterRegistry = brdiscovery.Registry
	// BorderRouter is an entry of the [BorderRouterRegistry] ([brdiscovery.Entry]).
	BorderRouter = brdiscovery.Entry
	// ThreadDiagnostics collects the diagnostics of Thread networks,
	// [Controller.ThreadDiagnostics] ([netdiag.Service]).
	ThreadDiagnostics = netdiag.Service
	// ThreadDiagnosticsTransport is a way to ask a border router for them,
	// [ThreadDiagnosticsConfig] ([netdiag.Transport]).
	ThreadDiagnosticsTransport = netdiag.Transport
	// ThreadDiagnosticsBatch is what [ThreadDiagnostics] has of a network
	// ([netdiag.Batch]).
	ThreadDiagnosticsBatch = netdiag.Batch
)

// The collaborators [Config] takes.
type (
	// Clock is the controller's time source: the current time, one-shot
	// timers and tickers ([clock.Clock]).
	Clock = clock.Clock
	// UDPListener is the Matter UDP transport a host bound itself
	// ([udp.Listener]).
	UDPListener = udp.Listener
	// Transport is the kind of carrier a peer is reached over
	// ([route.Transport]).
	Transport = route.Transport
	// Advertiser is the DNS-SD advertiser the controller announces itself
	// through ([mdns.Advertiser]).
	Advertiser = mdns.Advertiser
	// DiscoveryNames is the record cache of DNS-SD names
	// ([discovery.Names]).
	DiscoveryNames = discovery.Names
	// NetworkProfiles overrides the peers' network profile templates
	// field-wise ([peer.ProfilesConfig]).
	NetworkProfiles = peer.ProfilesConfig
	// GroupTransport sends one datagram to an IPv6 multicast group
	// ([groups.MulticastTransport]).
	GroupTransport = groups.MulticastTransport
	// Sealer seals the secrets the controller's store keeps at rest
	// ([store.Sealer]).
	Sealer = store.Sealer
	// AESGCMSealer is the standard library's [Sealer]: AES-256-GCM under
	// the host's key ([store.AESGCMSealer]).
	AESGCMSealer = store.AESGCMSealer
	// PAAStore is the trust store attestation consults
	// ([attestation.PAAStore]).
	PAAStore = attestation.PAAStore
	// TrustMode is which roots the attestation check trusts
	// ([attestation.TrustMode]).
	TrustMode = attestation.TrustMode
	// TrustStore is the [PAAStore] [Trust] builds, to which a host adds
	// revocation sets and roots of its own ([attestation.TrustStore]).
	TrustStore = attestation.TrustStore
	// TrustOptions configures [Trust] and [ProductionTrust]
	// ([attestation.TrustOptions]).
	TrustOptions = attestation.TrustOptions
	// DCLStore keeps what the ledger answered across runs, the store of
	// [DCLConfig].VendorStore ([dcl.Store]).
	DCLStore = dcl.Store
	// CommissionedScanner is a scanner that forgets a commissioned device
	// ([commissioner.CommissionedScanner]).
	CommissionedScanner = commissioner.CommissionedScanner
	// Diagnostics configures the controller's diagnostic trace
	// ([diag.Diagnostics]).
	Diagnostics = diag.Diagnostics
)

// What [Controller.Pair] and its options name.
type (
	// CommissioningOptions configures one commissioning
	// ([commissioner.Options]).
	CommissioningOptions = commissioner.Options
	// RegulatoryLocation is the regulatory location type
	// [PairOptions].RegulatoryLocation names
	// ([gencomm.RegulatoryLocationTypeEnum]).
	RegulatoryLocation = gencomm.RegulatoryLocationTypeEnum
	// AttestationPolicy decides whether commissioning proceeds on an
	// attestation failure ([attestation.Policy]).
	AttestationPolicy = attestation.Policy
	// BLECentral is what a platform BLE stack offers the commissioner
	// ([ble.Central]).
	BLECentral = ble.Central
	// WiFiNetwork are the credentials of the Wi-Fi network the device is
	// to join ([commissioner.WiFiNetwork]).
	WiFiNetwork = commissioner.WiFiNetwork
	// ThreadNetwork is the Thread network the device is to join
	// ([commissioner.ThreadNetwork]).
	ThreadNetwork = commissioner.ThreadNetwork
	// TermsAndConditionsAcknowledgement is what the commissioner
	// acknowledges of a device's terms and conditions
	// ([commissioner.TermsAndConditionsAcknowledgement]).
	TermsAndConditionsAcknowledgement = commissioner.TermsAndConditionsAcknowledgement
	// JointFabricOptions turns on Joint Commissioning for a pairing
	// ([commissioner.JointFabricOptions], [PairOptions].JointFabric).
	JointFabricOptions = commissioner.JointFabricOptions
	// DiscoveryIdentifier selects the commissionable nodes a discovery
	// looks for ([discovery.Identifier]).
	DiscoveryIdentifier = discovery.Identifier
)

// The controller's diagnostics.
type (
	// DiagnosticEvent is one entry of the diagnostic trace
	// ([diagevent.Event]).
	DiagnosticEvent = diagevent.Event
	// SessionDiagnostics is a read-only snapshot of the controller's
	// sessions ([diag.SessionDiagnostics]).
	SessionDiagnostics = diag.SessionDiagnostics
	// MDNSFinding is one diagnosed condition of the advertised records
	// ([mdns.Finding]).
	MDNSFinding = mdns.Finding
	// DiagnosticReport is one recorded operation with its diagnosis
	// ([diagreport.Report]).
	DiagnosticReport = diagreport.Report
	// DiagnosticReportSummary is the head of a kept report
	// ([diagreport.Summary]).
	DiagnosticReportSummary = diagreport.Summary
	// DiagnosticReportKind is the operation a report records
	// ([diagreport.Kind]).
	DiagnosticReportKind = diagreport.Kind
	// DiagnosticSectionSource supplies a host's sections of a report
	// ([diagreport.SectionSource]).
	DiagnosticSectionSource = diagreport.SectionSource
)

// The time the nodes get ([TimeConfig], [Time]).
type (
	// TimeSource is the clock and the time zone a host vouches for
	// ([timesync.Source]).
	TimeSource = timesync.Source
	// TimeResult is what a node made of the time ([timesync.Result]).
	TimeResult = timesync.Result
)

// The software updates ([SoftwareUpdates], [OTAConfig]).
type (
	// OTAImages is the image store over blobs and the ledgers
	// ([softwareupdate.Images]).
	OTAImages = softwareupdate.Images
	// OTACheckPolicy says when the update manager checks for updates on
	// its own ([softwareupdate.CheckPolicy]).
	OTACheckPolicy = softwareupdate.CheckPolicy
	// OTAAvailableDetails is what the update manager offers a querying
	// node ([softwareupdate.AvailableDetails]).
	OTAAvailableDetails = softwareupdate.AvailableDetails
	// OTAConsentState is the answer of a consent request
	// ([mattercore.OTAConsentState]).
	OTAConsentState = mattercore.OTAConsentState
	// OTATarget is an update to consent to: the node's vendor and product, the
	// version, and the BDX options of its transfer ([softwareupdate.Target]).
	OTATarget = softwareupdate.Target
	// OTAPeerUpdate is a node with an update
	// ([softwareupdate.PeerUpdate]).
	OTAPeerUpdate = softwareupdate.PeerUpdate
	// OTAPendingUpdate is one queued update
	// ([softwareupdate.PendingUpdate]).
	OTAPendingUpdate = softwareupdate.PendingUpdate
	// OTAAvailableUpdate is an update a check found for a node, as the
	// update manager keeps it ([softwareupdate.AvailableUpdate]).
	OTAAvailableUpdate = softwareupdate.AvailableUpdate
	// OTAUpdateEvent is one report of the update manager
	// ([softwareupdate.UpdateEvent]).
	OTAUpdateEvent = softwareupdate.UpdateEvent
)
