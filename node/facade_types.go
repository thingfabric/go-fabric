// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package node

import (
	"thingfabric.dev/go-fabric/binding"
	"thingfabric.dev/go-fabric/bridge"
	"thingfabric.dev/go-fabric/client/peer"
	"thingfabric.dev/go-fabric/clock"
	mattercore "thingfabric.dev/go-fabric/cluster/core"
	"thingfabric.dev/go-fabric/cluster/tls"
	"thingfabric.dev/go-fabric/diagreport"
	"thingfabric.dev/go-fabric/endpoint"
	"thingfabric.dev/go-fabric/mdns"
	"thingfabric.dev/go-fabric/store"
	"thingfabric.dev/go-fabric/surface"
	"thingfabric.dev/go-fabric/transport/udp"
)

// The lower packages' types a signature of this package names, under names
// the facade owns (ADR 0025 principle 3): each is the same type as the one
// in brackets, so a value moves between the facade and the seam without a
// conversion. script/archcheck holds every exported signature of node to
// its own types, these aliases, and the facade packages.

// The seams [Node] hands out.
type (
	// Bridge is the role under the facade, [Node.Bridge]'s advanced seam
	// ([bridge.Bridge]).
	Bridge = bridge.Bridge
	// BindingManager resolves the Binding servers' entries into peers,
	// [Node.Bindings] ([binding.Manager]).
	BindingManager = binding.Manager
	// PeerSet is the client stack's peers and their operational
	// connections, [Node.Peers] ([peer.Set]).
	PeerSet = peer.Set
	// StorePort is the whole persistence port, every area
	// ([store.Port]): what [Node.Store] returns and the credentials store
	// of [StorePath], [StoreDB] and [StorePorts].
	StorePort = store.Port
	// Settings is the node's string settings and its counters
	// ([store.Settings]).
	Settings = store.Settings
	// AESGCMSealer is the standard library's [Sealer]: AES-256-GCM under
	// the host's key ([store.AESGCMSealer]).
	AESGCMSealer = store.AESGCMSealer
	// Clock is the node's time source: the current time, one-shot timers
	// and tickers ([clock.Clock]).
	Clock = clock.Clock
	// UDPListener is the Matter UDP transport a host bound itself
	// ([udp.Listener]).
	UDPListener = udp.Listener
	// PairingHints is the pairing hint bitmap of the commissionable
	// record ([mdns.PairingHints]).
	PairingHints = mdns.PairingHints
)

// The diagnostic reports [Node.DiagnosticReports] keeps.
type (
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

// The endpoint layer's types the device lifecycle names.
type (
	// EndpointSpec is one bridged endpoint as its owner describes it
	// ([endpoint.Spec]).
	EndpointSpec = endpoint.Spec
	// EndpointStore persists endpoint identity on the host's side
	// ([endpoint.Store]).
	EndpointStore = endpoint.Store
	// EndpointPersistence keeps a bridged endpoint's controller-written
	// state across restarts ([endpoint.Persistence]).
	EndpointPersistence = endpoint.Persistence
)

// The served surface ([Node.Surface], [Config].Surface).
type (
	// SurfacePolicies are the policies a node composes its devices under
	// ([surface.Policies]).
	SurfacePolicies = surface.Policies
	// Version is the Matter version the node is built at,
	// [Config].Surface.Version ([surface.Version]).
	Version = surface.Version
	// SurfaceReport is what the node states about its surface
	// ([surface.Report]).
	SurfaceReport = surface.Report
	// SurfaceChange is one announced change of an endpoint's served
	// surface ([surface.SurfaceChange]).
	SurfaceChange = surface.SurfaceChange
)

// The root servers [Node.Root] holds, named as [BasicInformationServer]
// and its siblings are: the same types as [RootClusters]' fields.
type (
	// AccessControlServer is the root AccessControl server
	// ([mattercore.AccessControl]).
	AccessControlServer = mattercore.AccessControl
	// AdministratorCommissioningServer is the root
	// AdministratorCommissioning server
	// ([mattercore.AdministratorCommissioning]).
	AdministratorCommissioningServer = mattercore.AdministratorCommissioning
	// DescriptorServer is the root Descriptor server
	// ([mattercore.Descriptor]).
	DescriptorServer = mattercore.Descriptor
	// DiagnosticLogsServer is the root DiagnosticLogs server
	// ([mattercore.DiagnosticLogs]).
	DiagnosticLogsServer = mattercore.DiagnosticLogs
	// GeneralCommissioningServer is the root GeneralCommissioning server
	// ([mattercore.GeneralCommissioning]).
	GeneralCommissioningServer = mattercore.GeneralCommissioning
	// GeneralDiagnosticsServer is the root GeneralDiagnostics server
	// ([mattercore.GeneralDiagnostics]).
	GeneralDiagnosticsServer = mattercore.GeneralDiagnostics
	// GroupKeyManagementServer is the root GroupKeyManagement server
	// ([mattercore.GroupKeyManagement]).
	GroupKeyManagementServer = mattercore.GroupKeyManagement
	// GroupcastServer is the root Groupcast server
	// ([mattercore.Groupcast]).
	GroupcastServer = mattercore.Groupcast
	// ICDManagementServer is the root ICDManagement server
	// ([mattercore.ICDManagement]).
	ICDManagementServer = mattercore.ICDManagement
	// NetworkCommissioningServer is the root NetworkCommissioning server
	// of a node on Ethernet ([mattercore.NetworkCommissioning]).
	NetworkCommissioningServer = mattercore.NetworkCommissioning
	// WiFiNetworkCommissioningServer is the root NetworkCommissioning
	// server of a node on Wi-Fi ([mattercore.WiFiNetworkCommissioning]).
	WiFiNetworkCommissioningServer = mattercore.WiFiNetworkCommissioning
	// OperationalCredentialsServer is the root OperationalCredentials
	// server ([mattercore.OperationalCredentials]).
	OperationalCredentialsServer = mattercore.OperationalCredentials
	// TimeSynchronizationServer is the root TimeSynchronization server
	// ([mattercore.TimeSynchronization]).
	TimeSynchronizationServer = mattercore.TimeSynchronization
	// TLSCertificateManagementServer is the root TLS Certificate
	// Management server ([tls.CertificateManagement]).
	TLSCertificateManagementServer = tls.CertificateManagement
	// TLSClientManagementServer is the root TLS Client Management server
	// ([tls.ClientManagement]).
	TLSClientManagementServer = tls.ClientManagement
	// TLSCertificateStore persists the two TLS servers' tables
	// ([tls.Store]).
	TLSCertificateStore = tls.Store
)
