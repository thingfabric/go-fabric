// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 SukramJ.

package endpoint

import (
	"context"
	"log/slog"
	"reflect"
	"sync"
	"sync/atomic"

	descdef "thingfabric.dev/go-fabric/cluster/spec/descriptor"
	scenesdef "thingfabric.dev/go-fabric/cluster/spec/scenesmanagement"

	"thingfabric.dev/go-fabric/clock"
	mattercore "thingfabric.dev/go-fabric/cluster/core"
	bdbidef "thingfabric.dev/go-fabric/cluster/spec/bridgeddevicebasicinformation"
	identifydef "thingfabric.dev/go-fabric/cluster/spec/identify"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/groups"
)

// Snapshot is one scope's contribution to a topology assembly: the
// endpoints it wants bridged, already described as flat
// [Spec] values. The caller walks its own model to produce
// them and passes the slice to [Assembler.Assemble].
type Snapshot struct {
	// Scope names the owner-side partition these endpoints come from —
	// one controller, one site, one upstream hub. The assembler treats
	// it as an opaque label and records it with each persisted
	// identity, so an owner lists or erases one partition's numbers at
	// a time. An owner with a single partition may use any non-empty
	// constant.
	Scope string
	// Endpoints describes every bridged endpoint this central
	// contributes. nil-safe — an empty slice produces zero endpoints.
	// A stored identity absent from every snapshot keeps its endpoint
	// number: the assembler collects nothing, as matter.js keeps every
	// stored number until its store is erased
	// (packages/node/src/storage/server/ServerEndpointStores.ts:33-45
	// load, :109-130 assignNumber;
	// packages/node/src/node/server/ServerEndpointInitializer.ts:59-65
	// eraseDescendant, :67-69 deactivateDescendant at db021da0). The
	// owner erases a number with [Store.RemoveEndpoint].
	Endpoints []Spec
}

// Endpoint describes one Matter endpoint in the assembled topology.
//
// Topology mirrors matter.js's bridge pattern
// (`examples/device-bridge-onoff/src/BridgedDevicesNode.ts`):
//
//   - ID 0 = RootNode endpoint (DeviceType 0x0016). Carries
//     BasicInformation, OperationalCredentials, GeneralCommissioning,
//     NetworkCommissioning, etc.; PartsList=[1].
//   - ID 1 = Aggregator endpoint (DeviceType 0x000E). Carries only
//     Descriptor (mandatory) + optional Identify; PartsList enumerates
//     every bridged endpoint.
//   - ID ≥ 2 = bridged endpoints (Source / Measurement set,
//     BridgedDeviceBasicInformation + per-device clusters).
//
// Apple Home iOS rejects the older "composed bridge" pattern where
// EP 0 carries both RootNode + Aggregator device types and lists
// bridged endpoints directly: HMMTRAccessoryServerBrowser fails to
// locate the Aggregator and renders the bridge as empty even though
// the pair lands. matter.js HEAD has never supported that layout —
// `ServerNode.create` always produces the three-tier shape above.
type Endpoint struct {
	// ID is the Matter endpoint identifier. 0 = root, 1 = aggregator,
	// 2..65534 = bridged.
	ID datatype.EndpointNumber
	// Aggregator marks the Aggregator endpoint: the one whose served
	// clusters are the published set ([Endpoint.PublishClusterServers])
	// and on which the bridge mounts the Aggregator's servers. The role is
	// a property of the endpoint, never of its number — the [Assembler]
	// sets it on the Aggregator it builds (endpoint 1), so a host
	// endpoint numbered 1 is never taken for it. Mirrors matter.js, which
	// assigns the Aggregator a number like any endpoint
	// (packages/node/src/storage/server/ServerEndpointStores.ts:109-130
	// assignNumber) and keys behaviour on the endpoint's type
	// (packages/node/src/behaviors/descriptor/DescriptorServer.ts:227-254).
	// Review 2026-11 W2-api-03.
	Aggregator bool
	// DeviceType is the Matter Device Type ID this endpoint
	// advertises (e.g. 0x010A OnOffPlugInUnit, 0x0301 Thermostat,
	// 0x000E AggregatorEndpoint for the root).
	DeviceType datatype.DeviceTypeID
	// Reachable mirrors the underlying device's availability. Maps
	// to BridgedDeviceBasicInformation.Reachable (Matter §9.13.3).
	// Always true for the root endpoint.
	Reachable bool
	// FriendlyName is the human-readable label used by
	// BridgedDeviceBasicInformation.NodeLabel. Empty for the root
	// endpoint (the root carries the bridge's NodeLabel directly,
	// supplied via Config).
	FriendlyName string
	// Availability probes the source's LIVE reachability, or is nil on
	// the root endpoint and on any endpoint with no live source. The
	// bridged cluster surface is rebuilt on every dispatch and re-reads
	// it there, so a source that dies after assembly stops advertising
	// Reachable=true instead of keeping the topology-time reading
	// forever. Reachable above carries that reading for callers that
	// only inspect the assembled topology.
	Availability AvailabilityProbe
	// ChannelAddress is the source's address in the owner's own
	// namespace, carried through from [Spec.ChannelAddress] for
	// diagnostics. Empty for the root endpoint.
	ChannelAddress string
	// Source is the rich-model implementation of the cluster
	// surface. nil for the root endpoint and for measurement-only
	// sub-endpoints (which use Measurement instead).
	Source contract.EndpointSource
	// Measurement is set on sensor endpoints assembled from
	// MatterMeasurementSource implementers. nil otherwise. With Source
	// also set, its clusters follow the source's ([ClusterServers]).
	Measurement contract.MeasurementSource
	// PowerSource carries the device's battery reading on exactly one of
	// the device's endpoints, so the PowerSource cluster (0x002F) is served
	// where BridgedNode (0x0013) specifies it rather than on an endpoint of
	// its own with no device type. nil on every other endpoint, and on
	// mains-powered devices. Set by [attachPowerSource].
	PowerSource contract.MeasurementSource
	// SourceKey is the persisted endpoint identity, rendered by the
	// owner. Empty for the root and aggregator endpoints.
	SourceKey SourceKey
	// Scope is the [Snapshot.Scope] the endpoint was assembled from.
	// Empty for the root and aggregator endpoints.
	Scope string
	// DeviceAddress is the address of the PHYSICAL device behind this
	// endpoint, in the owner's own namespace. Several endpoints of one
	// device share it, which is what lets a device-level signal —
	// reachability above all — be fanned out to all of them
	// ([Bridge.NotifyDeviceReachable]). Empty when the owner has no
	// such notion, and on the root and aggregator endpoints.
	DeviceAddress string

	// BridgeVendorID / BridgeProductID carry the bridge-wide VID/PID
	// the assembler copies from the topology. The bridged-endpoint
	// BridgedDeviceBasicInformation cluster server reports these so an
	// operator-supplied production VID/PID surfaces on every bridged
	// endpoint instead of the CSA test pair (0xFFF1/0x8001). Zero
	// values trigger the test-pair fallback for the dev workflow.
	BridgeVendorID  datatype.VendorID
	BridgeProductID uint16
	// BridgeVendorName is the node's own VendorName ([Config.VendorName]),
	// stamped like BridgeVendorID: the BridgedDeviceBasicInformation
	// VendorName of a bridged endpoint without one of its own.
	BridgeVendorName string
	// VendorName is the bridged device's own manufacturer
	// ([Spec.VendorName]); empty falls back to BridgeVendorName.
	VendorName string
	// BridgedBasicInformation is [Spec.BridgedBasicInformation]: what the
	// host states of the bridged device's BridgedDeviceBasicInformation.
	BridgedBasicInformation bdbidef.Patch
	// IdentifyType is [Spec.IdentifyType]: the IdentifyType the
	// endpoint's Identify server serves. The assembler hands it to the
	// endpoint's key state when the topology is committed; an endpoint
	// built without the assembler serves it from its first request. A
	// value outside IdentifyTypeEnum — which the assembler refuses —
	// serves None.
	IdentifyType identifydef.IdentifyTypeEnum
	// fabrics is the assembler's [Config.Fabrics], handed to the
	// endpoint's Binding servers (mountBinding).
	fabrics mattercore.FabricSource

	// ParentEndpointID is the Matter endpoint ID of the parent
	// endpoint in the bridge hierarchy. For bridged endpoints (ID ≥ 2)
	// the parent is always the Aggregator (ID 1). For the root (ID 0)
	// and Aggregator (ID 1) themselves it is 0 (no parent).
	//
	// chip bridge-app sets parentEndpointId = 1 for every bridged
	// endpoint via AddDeviceEndpoint(..., parentEndpointId). matter.js
	// establishes the same relationship via aggregator.add(child).
	// Per Matter §9.5.3, ParentEndpoint is optional for flat bridges
	// (all bridged directly under Aggregator) but chip populates it
	// for every bridged endpoint. We mirror chip's behaviour.
	// Mirrors chip examples/bridge-app/linux/main.cpp:261-276
	// AddDeviceEndpoint(..., parentEndpointId=1).
	ParentEndpointID datatype.EndpointNumber
	// HasParentEndpointID is true when ParentEndpointID carries a
	// meaningful value (i.e. for any bridged endpoint with ID ≥ 2).
	HasParentEndpointID bool

	// Part is true for an endpoint assembled from a [Spec.Parts] entry: a
	// component of the endpoint ParentEndpointID names, not a bridged node
	// of its own (no BridgedNode device type, no
	// BridgedDeviceBasicInformation).
	Part bool
	// PartIDs are the endpoint's Descriptor PartsList, ascending: every
	// descendant ([Spec.Parts], recursively) when one of its listed device
	// types composes its full family — a bridged node, BridgedNode being
	// full-family — and its direct parts otherwise. Mirrors matter.js
	// packages/node/src/behaviors/descriptor/DescriptorServer.ts:227-254
	// (#currentPartsListNumbers).
	PartIDs []datatype.EndpointNumber

	// DeviceConditions are the device-type conditions the host states for
	// this endpoint (Core § 9.2.6), as declared ("PhysicalInputs",
	// "LanguageLocale"): what describes the product rather than the
	// topology, so [ValidateDeviceTypes] cannot derive it. Stating one
	// makes it true, which can make a requirement mandatory; a name that
	// names no condition in the endpoint's scope is reported. Carried from
	// [Spec.DeviceConditions], and on the root from
	// [Config.RootDeviceConditions]. Mirrors matter.js
	// Endpoint.Options.deviceConditions.
	DeviceConditions []string

	// DeviceTypes are further device types the endpoint lists in its
	// Descriptor DeviceTypeList, after DeviceType and before BridgedNode,
	// each once and with the revision the schema advertises — matter.js
	// DescriptorServer.addDeviceTypes
	// (packages/node/src/behaviors/descriptor/DescriptorServer.ts:91-110),
	// as BridgeTestInstance.ts:323-335 lists Power Source on its composed
	// device. The device-type validator reads the composition from the
	// same list. Carried from [Spec.DeviceTypes].
	DeviceTypes []datatype.DeviceTypeID

	// Tags are the semantic tags the endpoint's Descriptor serves in
	// TagList; non-empty opts the Descriptor into the TagList feature
	// (matter.js DescriptorServer.with("TagList") with a tagList state,
	// BridgeTestInstance.ts:306-317). Nil leaves it off, the default
	// (cluster/core Descriptor.EnableTagList). Carried from [Spec.Tags].
	Tags []descdef.Semtag

	// ClientClusters are the client clusters the endpoint declares, served
	// as its Descriptor ClientList. Carried from [Spec.ClientClusters].
	ClientClusters []datatype.ClusterID

	// OptIn are the stack-mounted optional server clusters the endpoint
	// opts into (Groups, ScenesManagement). Carried from [Spec.OptIn].
	OptIn []datatype.ClusterID

	// attachedClusters holds the cluster servers that come from OUTSIDE
	// the assembler: the daemon builds them and hands them to the bridge,
	// which places them on the root endpoint (BasicInformation,
	// GeneralCommissioning, OperationalCredentials, NetworkCommissioning,
	// …) and on the Aggregator endpoint (Descriptor — mandatory — plus
	// optionally Identify, mirroring matter.js's AggregatorEndpoint
	// requirements in `packages/node/src/endpoints/aggregator.ts`). Every
	// bridged endpoint materialises its own surface from Source /
	// Measurement instead and leaves this unset.
	//
	// The set is PUBLISHED, never mutated in place, and is only ever read
	// back through [Endpoint.AttachedClusterServers]. The bridge is
	// already listening when the daemon attaches these servers, so an IM
	// dispatch triggered by an early commissioning read walks the very
	// endpoint the attach targets — assigning to a plain slice field
	// races on the slice header and hands the reader a torn cluster set.
	// matter.js has no counterpart because its endpoint owns its
	// behaviors on a single-threaded event loop (see the private
	// `#backings` record in
	// `packages/node/src/endpoint/properties/Behaviors.ts`); in Go the
	// hand-off between the attaching goroutine and the dispatch
	// goroutines has to be made explicit.
	attachedClusters atomic.Pointer[[]contract.ClusterServer]

	// state holds everything a BRIDGED endpoint must keep BETWEEN
	// dispatches: the per-cluster DataVersion trackers and the stateful
	// Identify cluster server. Bridged cluster servers are materialised
	// fresh on every dispatch (see [ClusterServers]) and the *Endpoint
	// struct itself is rebuilt on every [Assembler.Assemble], so
	// instance-embedded state is discarded the moment a dispatch returns:
	// an embedded DataVersion tracker would install a new random initial
	// version after every reassembly — controllers' DataVersionFilters
	// then never match and Apple re-transfers every endpoint on each
	// re-subscribe — and an embedded Identify would report IdentifyTime=0
	// on the read that follows its own successful write.
	//
	// The state is owned by the assembler's [endpointStateRegistry] and
	// keyed there by the endpoint's stable [Endpoint.SourceKey], so the
	// SAME (device, channel, dp) keeps ONE state across every reassembly
	// for as long as it stays in the topology and the host puts no new
	// instance behind the key ([Spec.Instance]): an already-paired
	// endpoint's DataVersion survives an UNRELATED topology change (a
	// sibling endpoint added / removed), and only a state change on the
	// endpoint itself bumps it. A new instance behind the key gets new
	// DataVersion trackers and keeps the key's controller-written state
	// ([keyState]). Mirrors matter.js
	// packages/node/src/behavior/state/managed/Datasource.ts:763 at
	// b25ed960 (version sampled once per Datasource, bound to the
	// behavior's lifetime) / :1672-1673 (increment per committed change,
	// advanceVersion :856-865). The root and
	// the Aggregator an [Assembler] builds carry its own root and
	// Aggregator state, for the clusters whose reattached instance-hosted
	// servers keep no tracker of their own. nil for bare
	// test-constructed endpoints — [Endpoint.endpointState] then lazily
	// installs a private state so the endpoint still behaves correctly
	// in isolation.
	stateMu sync.Mutex
	state   *endpointState

	// groups is the node's group state, set by the assembler on bridged
	// endpoints from [Config.Groups]. Non-nil makes [ClusterServers]
	// mount the stack's Groups server — see [Config.Groups].
	groups *groups.Manager
	// persistence is [Config.Persistence] (or the deprecated hooks it
	// adapts); nil keeps the label and the scene table in memory.
	persistence Persistence
	// log is the Assembler's logger for an endpoint it built; nil logs on
	// the process default ([Endpoint.logger]).
	log *slog.Logger
}

// PublishClusterServers publishes servers as this endpoint's attached
// cluster set, atomically replacing whatever was published before. The
// slice is copied first, so the caller may keep mutating its own and a
// dispatch that already loaded the previous set keeps serving that set to
// completion instead of observing a half-written one.
//
// Only the root (ID 0) and the Aggregator (ID 1) carry an attached set;
// see [Endpoint.attachedClusters].
//
// A nil entry is dropped and logged once for the endpoint (see
// [dropNilServers]).
func (e *Endpoint) PublishClusterServers(servers []contract.ClusterServer) {
	published := e.dropNilServers(servers)
	e.attachedClusters.Store(&published)
}

// dropNilServers returns a fresh copy of servers without its nil entries.
// A nil entry in a source's MatterClusterServers or in a published set is
// a host defect; the dispatcher's entry points ask every server for its
// cluster ID, so one nil entry would stop the process on the first
// request that walks the endpoint — some of them on a goroutine nothing
// recovers (R2-P6-err-0403). Dropping it here, the one place every
// server set passes, keeps the scattered entry points free of a nil
// guard. The first drop on an endpoint is logged at Warn; later ones are
// not, so a source that lists nil on every dispatch does not flood the
// log.
func (e *Endpoint) dropNilServers(servers []contract.ClusterServer) []contract.ClusterServer {
	out := make([]contract.ClusterServer, 0, len(servers))
	for _, s := range servers {
		if s != nil {
			out = append(out, s)
		}
	}
	if len(out) != len(servers) && e.endpointState().nilServerLogged.CompareAndSwap(false, true) {
		e.logger().Warn("endpoint: nil cluster server dropped from the endpoint's server list",
			"endpoint", e.ID, "dropped", len(servers)-len(out))
	}
	return out
}

// AttachedClusterServers returns the cluster set last published via
// [Endpoint.PublishClusterServers], or nil when nothing was published.
// The result is a fresh slice on every call — the published set itself is
// never handed out, so no caller can mutate what a concurrent dispatch is
// walking.
func (e *Endpoint) AttachedClusterServers() []contract.ClusterServer {
	published := e.attachedClusters.Load()
	if published == nil {
		return nil
	}
	return append([]contract.ClusterServer(nil), *published...)
}

// logger is the endpoint's logger: the Assembler's for an endpoint it
// built, the process default for one composed by hand.
func (e *Endpoint) logger() *slog.Logger {
	if e.log != nil {
		return e.log
	}
	return slog.Default()
}

// endpointState returns (lazily creating) the state bound to this
// endpoint. Safe for concurrent use.
func (e *Endpoint) endpointState() *endpointState {
	e.stateMu.Lock()
	defer e.stateMu.Unlock()
	if e.state == nil {
		e.state = newEndpointState(nil) // not the registry's: the system clock
		// A fresh state has no Identify server yet: its type is set, the
		// server is built of it on its first request.
		if e.IdentifyType <= identifydef.IdentifyTypeActuator {
			e.state.identifyType = e.IdentifyType
		}
	}
	return e.state
}

// SameInstance reports whether e serves the instance prev served: false
// when the assembler bound both to a key and the host put a new instance
// behind the key in between ([Spec.Instance]), or when they serve
// different keys. An endpoint the assembler did not bind to a key — the
// root, the Aggregator, a bare one — is never a new instance. The bridge
// announces an endpoint whose instance changed as it announces an added
// one (issue #589, decision 595).
func (e *Endpoint) SameInstance(prev *Endpoint) bool {
	if e == nil || prev == nil {
		return true
	}
	a, b := e.boundState(), prev.boundState()
	if a == nil || b == nil || !a.assembled || !b.assembled {
		return true
	}
	return a == b
}

// boundState returns the state the endpoint holds, without installing a
// private one.
func (e *Endpoint) boundState() *endpointState {
	e.stateMu.Lock()
	defer e.stateMu.Unlock()
	return e.state
}

// clusterTracker returns (lazily creating) the DataVersion tracker for
// clusterID. Assembler-built bridged endpoints share the state the
// [endpointStateRegistry] keyed by [Endpoint.SourceKey], so the version
// survives reassembly; a bare endpoint gets a private state. Safe for
// concurrent use.
func (e *Endpoint) clusterTracker(clusterID datatype.ClusterID) *contract.DataVersionTracker {
	return e.endpointState().tracker(clusterID)
}

// identifyServer returns the endpoint's Identify (0x0003) cluster server.
// Unlike the read-through cluster servers, Identify owns mutable state
// (IdentifyTime + its once-per-second countdown), so exactly ONE instance
// serves every dispatch for a given endpoint identity — a per-dispatch
// instance would answer the write with Success, be discarded, and let the
// follow-up read report 0 while its countdown goroutine ticked on in the
// background. Mirrors matter.js, where IdentifyServer is one behavior
// instance owned by the endpoint
// (packages/node/src/behaviors/identify/IdentifyServer.ts).
func (e *Endpoint) identifyServer() *mattercore.Identify {
	srv := e.endpointState().identifyServer()
	// The host's Identify and TriggerEffect handler, when its source
	// offers one (contract.IdentifyHandler); set on every materialisation,
	// so a reassembled source's handler replaces the former one.
	h, _ := e.Source.(contract.IdentifyHandler)
	srv.SetHandler(h)
	return srv
}

// endpointState is the concurrency-safe state bound to one stable
// endpoint identity and the host's instance behind it
// ([Spec.Instance]) for as long as both are part of the topology. The
// same state is handed to every *Endpoint the assembler rebuilds for that
// identity. Two *Endpoint instances — the outgoing topology still serving
// in-flight reads and the incoming one — may reference it concurrently,
// hence the internal mutexes.
//
// It holds what belongs to the instance — the DataVersion trackers and the
// kept stateful servers its sources built — and shares the key's
// [keyState] with every other instance the key had: a new instance behind
// the key starts with new trackers and serves the state a controller
// wrote under the key (issue #589, decisions 592, 594).
type endpointState struct {
	*keyState
	// instance is the [Spec.Instance] the state was bound for; assembled
	// is set on a state the registry bound (never on a bare endpoint's
	// private one). The registry's mu guards instance.
	instance  any
	assembled bool
	// instMu guards trackers and kept.
	instMu   sync.Mutex
	trackers map[datatype.ClusterID]*contract.DataVersionTracker
	// kept holds the [contract.ClusterDescription] instances the endpoint's
	// materialisers built, kept across materialisations
	// ([Endpoint.keepStateful]); it goes with the instance.
	kept map[keptKey]keptServer
}

// keyState is the part of an endpoint's state that stays with its stable
// key across the instances the host puts behind it: what a controller
// wrote (NodeLabel, the scene table, the Binding, a running Identify), the
// host's name and the ConfigurationVersion (decision 594).
type keyState struct {
	// mu guards configVersion, identify, nodeLabel, hostName, scenes and
	// binding.
	mu       sync.Mutex
	identify *mattercore.Identify
	// identifyType is the IdentifyType identify serves
	// (setIdentifyType).
	identifyType identifydef.IdentifyTypeEnum
	// clock is the Identify countdown's time source; nil is the system
	// clock.
	clock clock.Clock
	// nodeLabel is a BridgedDeviceBasicInformation NodeLabel a controller
	// wrote (or the host restored from its own storage, Spec.NodeLabel);
	// nil reads the FriendlyName. It lives here because the cluster
	// server is rebuilt on every dispatch — a label stored on the server
	// was lost the moment the write returned.
	nodeLabel *string
	// hostName is the host's current name (Endpoint.SetHostName), served
	// while nodeLabel is nil; never persisted.
	hostName *string
	// configVersion is the BridgedDeviceBasicInformation
	// ConfigurationVersion; 0 until set, served as 1.
	configVersion uint32
	// scenes is the ScenesManagement scene table, created on first use.
	scenes *mattercore.ScenesState
	// binding is the Binding server [mountBinding] mounts, created on first
	// use.
	binding *mattercore.Binding
	// nilServerLogged is set once [Endpoint.dropNilServers] logged a
	// dropped nil server for this endpoint.
	nilServerLogged atomic.Bool
	// labelMu serialises a NodeLabel's store and its set — the host's
	// [Endpoint.SetNodeLabel] and a controller's write alike — so the
	// label served is the label stored last (R2-P5-apidev-16, decision
	// 226). It is never taken with mu held.
	labelMu sync.Mutex
	// served is the instance state the key is served from: the state the
	// registry holds for the key, or a bare endpoint's private one. A
	// write of key-held state through a superseded instance advances its
	// version too ([endpointState.bumpWritten], R5-conc-5107).
	served atomic.Pointer[endpointState]
}

// holdsCluster reports whether the state of clusterID lives in the key
// state, so a change of it is served by whichever instance serves the
// key: Identify (identify), BridgedDeviceBasicInformation (nodeLabel,
// hostName, configVersion), ScenesManagement (scenes) and Binding
// (binding). TestKeyStateFieldsAreClassified holds this set to the
// struct's fields.
func holdsCluster(clusterID datatype.ClusterID) bool {
	switch clusterID {
	case identifyClusterID, mattercore.BridgedDeviceBasicInformationClusterID,
		scenesdef.ClusterID, bindingClusterID:
		return true
	}
	return false
}

// configurationVersion returns the version, 1 when never raised.
func (s *endpointState) configurationVersion() uint32 {
	s.mu.Lock()
	defer s.mu.Unlock()
	return max(s.configVersion, 1)
}

// increaseConfigurationVersion raises the version by one and returns it.
// Mirrors matter.js BasicInformationServer.nextConfigurationVersion: the
// uint32 wraps to 1, never to 0.
func (s *endpointState) increaseConfigurationVersion() uint32 {
	s.mu.Lock()
	defer s.mu.Unlock()
	next := max(s.configVersion, 1) + 1
	if next == 0 {
		next = 1
	}
	s.configVersion = next
	return next
}

// restoreConfigurationVersion installs a host-persisted version; it never
// lowers the current one.
func (s *endpointState) restoreConfigurationVersion(v uint32) {
	s.mu.Lock()
	s.configVersion = max(s.configVersion, v)
	s.mu.Unlock()
}

// label returns the written label, if any.
func (s *endpointState) label() (string, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.nodeLabel == nil {
		return "", false
	}
	return *s.nodeLabel, true
}

// setHostName stores the host's current name: what the endpoint serves
// as its NodeLabel until a label is written. It reports whether no label
// is written, so the served NodeLabel changed with it.
func (s *endpointState) setHostName(n string) (served bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.hostName = &n
	return s.nodeLabel == nil
}

// clearHostName drops the host's name, so FriendlyName is served again.
func (s *endpointState) clearHostName() {
	s.mu.Lock()
	s.hostName = nil
	s.mu.Unlock()
}

// name is the host's current name, false when the host set none since
// this state was created.
func (s *endpointState) name() (string, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.hostName == nil {
		return "", false
	}
	return *s.hostName, true
}

// setLabel stores a written label.
func (s *endpointState) setLabel(l string) {
	s.mu.Lock()
	s.nodeLabel = &l
	s.mu.Unlock()
}

// restoreLabel installs a host-restored label unless a controller has
// written one since this state was created.
func (s *endpointState) restoreLabel(l string) {
	s.mu.Lock()
	if s.nodeLabel == nil {
		s.nodeLabel = &l
	}
	s.mu.Unlock()
}

func newEndpointState(clk clock.Clock) *endpointState {
	s := &endpointState{keyState: &keyState{clock: clk}, trackers: make(map[datatype.ClusterID]*contract.DataVersionTracker)}
	s.served.Store(s)
	return s
}

// renewed returns a state for a new instance behind s's key: new
// DataVersion trackers, first read at a new random value (as matter.js
// samples a new version per Datasource, Datasource.ts:763 at db91886c),
// no kept servers, and s's key state.
func (s *endpointState) renewed(instance any) *endpointState {
	return &endpointState{keyState: s.keyState, instance: instance, assembled: true, trackers: make(map[datatype.ClusterID]*contract.DataVersionTracker)}
}

// bumpWritten advances s's version of clusterID after a write changed
// it and, when the cluster's state is the key's ([holdsCluster]) and s no
// longer serves the key, the version of the instance that does: the new
// instance serves what the write stored, so its version moves with it
// (R5-conc-5107, decision 640). The superseded instance's own version
// advances too; nothing reads it.
func (s *endpointState) bumpWritten(clusterID datatype.ClusterID) {
	s.tracker(clusterID).Bump()
	if !holdsCluster(clusterID) {
		return
	}
	if served := s.served.Load(); served != nil && served != s {
		served.tracker(clusterID).Bump()
	}
}

// tracker returns (lazily creating) the tracker for clusterID.
func (s *endpointState) tracker(clusterID datatype.ClusterID) *contract.DataVersionTracker {
	s.instMu.Lock()
	defer s.instMu.Unlock()
	t := s.trackers[clusterID]
	if t == nil {
		t = &contract.DataVersionTracker{}
		s.trackers[clusterID] = t
	}
	return t
}

// identifyServer returns (lazily creating) the Identify cluster server,
// serving the key's IdentifyType ([keyState.setIdentifyType]). The server
// is the key's: a running countdown survives a new instance under the key.
func (s *endpointState) identifyServer() *mattercore.Identify {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.identify == nil {
		identify, err := mattercore.NewIdentify(mattercore.IdentifyConfig{Type: s.identifyType, Clock: s.clock})
		if err != nil {
			panic("endpoint: " + err.Error()) // unreachable: setIdentifyType keeps an IdentifyTypeEnum value
		}
		s.identify = identify
	}
	return s.identify
}

// setIdentifyType makes typ the IdentifyType the key's Identify server
// serves. The assembler sets it when the topology that states it is
// committed ([Assembler] restoredState), so the outgoing and the incoming
// topology of a reassembly never set it in turn. A server of another type
// is replaced — the next request builds one of typ — and closed, which
// ends its countdown. A typ outside IdentifyTypeEnum, which the assembler
// refuses before ([checkIdentifyType]), serves None.
func (s *keyState) setIdentifyType(typ identifydef.IdentifyTypeEnum) {
	if typ > identifydef.IdentifyTypeActuator {
		typ = identifydef.IdentifyTypeNone
	}
	s.mu.Lock()
	if s.identifyType == typ {
		s.mu.Unlock()
		return
	}
	s.identifyType = typ
	stale := s.identify
	s.identify = nil
	s.mu.Unlock()
	if stale != nil {
		stale.Close()
	}
}

// close releases the key state's stateful cluster servers. Called when the
// endpoint identity leaves the topology so a running Identify countdown
// does not keep ticking on an endpoint nobody can address any more
// (IdentifyTime tops out at 65535 s).
func (s *keyState) close() {
	s.mu.Lock()
	identify := s.identify
	s.mu.Unlock()
	if identify != nil {
		identify.Close()
	}
}

// endpointStateRegistry maps a stable endpoint identity
// ([SourceKey]) to its [endpointState]. It is owned by the
// [Assembler] and lives across every [Assembler.Assemble], so a bridged
// endpoint that persists through a reassembly reuses its existing state
// (stable DataVersion, uninterrupted Identify) while a genuinely new
// endpoint gets a fresh one (fresh random-seeded version).
// [SourceKey] is the natural key: it is the owner's persisted endpoint
// identity — deterministic from the source (stable across reassembly
// for the same one) and unique per source (two sources never
// collide). In
// memory only; a full daemon restart re-randomizes, which matches
// matter.js re-seeding the Datasource version on reboot.
type endpointStateRegistry struct {
	// mu guards states.
	mu     sync.Mutex
	states map[SourceKey]*endpointState
	// clock is the assembler's (Config.Clock), handed to every state.
	clock clock.Clock
}

func newEndpointStateRegistry(clk clock.Clock) *endpointStateRegistry {
	return &endpointStateRegistry{states: make(map[SourceKey]*endpointState), clock: clk}
}

// stateFor returns the state for key, creating it on first use, and the
// instance the host put behind it ([Spec.Instance]). The returned pointer
// is stable for key across the registry's lifetime while the instance
// stays. For a new instance it returns a renewed state ([endpointState.renewed]).
// What the call would change in the registry — the first use's state, an
// instance adopted by a state served without one, a new instance's state —
// is install: the caller runs it at the topology's commit
// ([Topology.Commit]), so a failed or refused one leaves the registry as
// it was (issue #605). install is nil when nothing is to be installed.
// first reports the first use's state: no other topology reaches it
// before its install.
func (r *endpointStateRegistry) stateFor(key SourceKey, instance any) (st *endpointState, install func(), first bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	s := r.states[key]
	if s == nil {
		s = newEndpointState(r.clock)
		s.instance, s.assembled = instance, true
		return s, func() {
			r.mu.Lock()
			if r.states[key] == nil {
				r.states[key] = s
			}
			r.mu.Unlock()
		}, true
	}
	if !newInstance(s.instance, instance) {
		if s.instance != nil || instance == nil {
			return s, nil, false
		}
		return s, func() {
			r.mu.Lock()
			if r.states[key] == s && s.instance == nil {
				s.instance = instance
			}
			r.mu.Unlock()
		}, false
	}
	fresh := s.renewed(instance)
	return fresh, func() {
		r.mu.Lock()
		if r.states[key] == s {
			r.states[key] = fresh
			fresh.served.Store(fresh)
		}
		r.mu.Unlock()
	}, false
}

// newInstance reports whether next names another instance than prev
// ([Spec.Instance]): both set, comparable, and not equal. An instance that
// is not set, or a value that cannot be compared, names no new one.
func newInstance(prev, next any) bool {
	if prev == nil || next == nil {
		return false
	}
	vp, vn := reflect.ValueOf(prev), reflect.ValueOf(next)
	if !vp.Comparable() || !vn.Comparable() {
		return false
	}
	return vp.Type() != vn.Type() || prev != next
}

// retain drops every state whose key is absent from keep and returns the
// dropped states for the caller to close ([keyState.close]) once it holds
// no lock a listener of theirs may wait for (P10S-conc-7103).
// Called at each topology's commit ([Topology.Commit]) with the set of
// keys the assembly produced,
// so a removed / de-exposed endpoint releases its version — a later
// re-add then gets a fresh random-seeded one, matching matter.js
// destroying the Datasource on endpoint removal — and stops its Identify
// countdown, matching matter.js disposing the IdentifyServer behavior.
// Bounds registry growth to the live topology.
func (r *endpointStateRegistry) retain(keep map[SourceKey]struct{}) (dropped []*endpointState) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for k, s := range r.states {
		if _, ok := keep[k]; !ok {
			dropped = append(dropped, s)
			delete(r.states, k)
		}
	}
	return dropped
}

// ClusterDataVersion returns the stable per-(endpoint, cluster)
// DataVersion for a bridged endpoint. First access installs the
// random initial value, 0 included (see [contract.DataVersionTracker]).
func (e *Endpoint) ClusterDataVersion(clusterID datatype.ClusterID) datatype.DataVersion {
	return e.clusterTracker(clusterID).Current()
}

// BumpClusterDataVersion advances the per-(endpoint, cluster)
// DataVersion after a state change so DataVersionFilters miss and
// subscribers receive the fresh value. Mirrors matter.js
// Datasource.ts:690-699 at db021da0 (advanceVersion), which a commit that
// changed a property calls once (:1456-1457); past 0xFFFF_FFFF it wraps to
// 0 there (:696-698), and so does the tracker
// ([contract.DataVersionTracker.Bump]).
func (e *Endpoint) BumpClusterDataVersion(clusterID datatype.ClusterID) {
	e.clusterTracker(clusterID).Bump()
}

// BumpDataVersionOf advances the DataVersion the dispatcher reports for
// clusterID on e after a change of its state: the endpoint-held one
// ([Endpoint.BumpClusterDataVersion]), unless the cluster's server on the
// root or the Aggregator keeps a tracker of its own
// ([contract.ClusterDataVersion]) — that server advances it itself, so
// nothing is advanced twice and no cluster's version stays behind its
// data (review II, decision 46).
func (e *Endpoint) BumpDataVersionOf(clusterID datatype.ClusterID) {
	if e.IsRoot() || e.IsAggregator() {
		for _, srv := range ClusterServers(e) {
			if srv.MatterDescribe().ID != clusterID {
				continue
			}
			if _, own := ownDataVersion(e, srv); own {
				return
			}
			break
		}
	}
	e.BumpClusterDataVersion(clusterID)
}

// NodeLabel returns the endpoint's BridgedDeviceBasicInformation
// NodeLabel: the label a controller last wrote, else the FriendlyName.
func (e *Endpoint) NodeLabel() string {
	if l, ok := e.endpointState().label(); ok {
		return l
	}
	if n, ok := e.endpointState().name(); ok {
		return n
	}
	return e.FriendlyName
}

// SetHostName sets the name the host gives the endpoint (capped at the
// Matter maximum): the NodeLabel it serves as long as no label is written,
// in place of FriendlyName. It is a host statement, not a write: nothing
// is persisted, and a written label — a controller's, or the host's
// Rename — keeps winning. served reports whether the served NodeLabel is
// the new name; the caller marks the attribute changed for subscriptions
// then (bridge.Bridge.NotifyEndpointHostName).
func (e *Endpoint) SetHostName(name string) (served bool) {
	return e.endpointState().setHostName(truncateLabel(name))
}

// ConfigurationVersion returns the endpoint's
// BridgedDeviceBasicInformation ConfigurationVersion (1 until raised).
func (e *Endpoint) ConfigurationVersion() uint32 {
	return e.endpointState().configurationVersion()
}

// IncreaseConfigurationVersion raises the endpoint's
// BridgedDeviceBasicInformation ConfigurationVersion by one, bumps the
// cluster's DataVersion and returns the new version for the host to
// persist (hand it back as [Spec.ConfigurationVersion]). Call it when the
// bridged device's functionality changes — matter.js
// BridgedDeviceBasicInformationServer.increaseConfigurationVersion. To
// reach subscribers, go through bridge.Bridge.IncreaseConfigurationVersion,
// which also marks the attribute dirty.
func (e *Endpoint) IncreaseConfigurationVersion() uint32 {
	v := e.endpointState().increaseConfigurationVersion()
	e.BumpClusterDataVersion(mattercore.BridgedDeviceBasicInformationClusterID)
	return v
}

// stores reports whether the endpoint hands a written NodeLabel to a
// [Persistence]: it has one and a stable key.
func (e *Endpoint) stores() bool { return e.persistence != nil && e.SourceKey != nil }

// storeLabel stores label ([Persistence.SaveNodeLabel], when the endpoint
// [Endpoint.stores]) and then holds it in the endpoint's state, which
// outlives the per-dispatch server — both under the state's labelMu, so
// two writes cannot end served one label and stored the other. A refused
// store holds nothing and is returned.
func (e *Endpoint) storeLabel(ctx context.Context, label string) error {
	s := e.endpointState()
	s.labelMu.Lock()
	defer s.labelMu.Unlock()
	return e.storeLabelHeld(ctx, label)
}

// storeLabelHeld is [Endpoint.storeLabel] with the state's labelMu held
// by the caller — a controller's write, which holds it across its
// comparison ([Endpoint.holdNodeLabel]).
func (e *Endpoint) storeLabelHeld(ctx context.Context, label string) error {
	if e.stores() {
		if err := e.persistence.SaveNodeLabel(ctx, e.SourceKey, label); err != nil {
			return err
		}
	}
	e.endpointState().setLabel(label)
	return nil
}

// holdNodeLabel is the BridgedDeviceBasicInformation server's
// [mattercore.BridgedConfig.HoldNodeLabel]: the state's labelMu, which
// every server instance built for this endpoint and the host's rename
// share, and the NodeLabel the endpoint serves under it (F-db021da0-43).
func (e *Endpoint) holdNodeLabel() (label string, unlock func()) {
	s := e.endpointState()
	s.labelMu.Lock()
	return e.NodeLabel(), s.labelMu.Unlock
}

// nodeLabelSaver returns the hook a BridgedDeviceBasicInformation server
// calls with a controller's NodeLabel before it holds it, under
// [Endpoint.holdNodeLabel]: the label is stored and held
// ([Endpoint.storeLabelHeld]); the store's error refuses the write. Nil
// when the endpoint does not [Endpoint.stores].
func (e *Endpoint) nodeLabelSaver() func(context.Context, string) error {
	if !e.stores() {
		return nil
	}
	return e.storeLabelHeld
}

// nodeLabelWriter returns the hook a BridgedDeviceBasicInformation server
// calls with a written NodeLabel once it is stored, under
// [Endpoint.holdNodeLabel]: the label goes to the endpoint's state, which
// outlives the per-dispatch server. Nil when the endpoint
// [Endpoint.stores]: the saver already set it.
func (e *Endpoint) nodeLabelWriter() func(string) {
	if e.stores() {
		return nil
	}
	return func(label string) { e.endpointState().setLabel(label) }
}

// SetNodeLabel sets the endpoint's BridgedDeviceBasicInformation
// NodeLabel to label (capped at the Matter maximum): handed to
// [Persistence.SaveNodeLabel] first and then held in the endpoint's
// state, so every later read serves it — as a controller's write of it
// is. It is the host's rename (device.Device.Rename through the node). A
// refused store serves nothing and is returned; the store and the set
// are one step under the endpoint's lock, so concurrent renames and
// controller writes end served and stored alike (R2-P5-apidev-16,
// decision 226). The caller marks the attribute changed for
// subscriptions (bridge.Bridge.NotifyEndpointNodeLabel).
func (e *Endpoint) SetNodeLabel(label string) error {
	return e.storeLabel(context.Background(), truncateLabel(label))
}

// IsRoot reports whether this is the root bridge endpoint (ID 0).
func (e *Endpoint) IsRoot() bool { return e.ID == 0 }

// IsBare reports an endpoint that is neither the root, the Aggregator,
// a part nor sourced: a composer listed it by hand and published its
// servers ([Endpoint.PublishClusterServers]), as the controller role
// composes its own endpoints. Such an endpoint serves exactly what was
// published — no bridged-device identity, no kit defaults.
func (e *Endpoint) IsBare() bool {
	return e.ID != 0 && !e.Aggregator && !e.Part && e.Source == nil && e.Measurement == nil && e.PowerSource == nil &&
		e.attachedClusters.Load() != nil
}

// IsAggregator reports whether this is the Aggregator endpoint
// ([Endpoint.Aggregator]). The aggregator hosts only the Descriptor
// (mandatory) + optional Identify clusters; its PartsList enumerates every
// bridged endpoint.
func (e *Endpoint) IsAggregator() bool { return e.Aggregator }

// Topology is the assembled output: an ordered list of endpoints
// and the bridge metadata used to populate the BasicInformation
// cluster on the root endpoint.
type Topology struct {
	// Endpoints is the assembled list. Index 0 is always the root
	// bridge endpoint; the rest are bridged endpoints sorted by
	// endpoint_id ascending.
	Endpoints []*Endpoint
	// VendorID is the bridge's IANA-assigned vendor identifier
	// (BasicInformation.VendorID, Matter §11.1.5.2).
	VendorID datatype.VendorID
	// ProductID is the bridge's vendor-assigned product identifier
	// (BasicInformation.ProductID, Matter §11.1.5.4).
	ProductID uint16
	// VendorName is the node's BasicInformation VendorName
	// ([Config.VendorName]).
	VendorName string
	// CommissionsOverBLE states that the node commissions over Bluetooth
	// LE (a node with a BLE radio, node.Network.GATT): the node condition
	// CustomNetworkConfig does not hold for it, so RootNode requires
	// NetworkCommissioning ([ValidateDeviceTypes]). The bridge sets it from
	// its Config.GATT before it validates a topology.
	CommissionsOverBLE bool
	// Persister, when set, stores a controller's write of an attribute
	// whose value outlives a restart before the server takes it
	// ([WritePersister], [TopologyDispatcher.WriteAuthorized]); nil
	// dispatches every write straight to its server. The node sets it on
	// every topology it serves.
	Persister WritePersister
	// pending is the assembler's commit of this topology
	// ([Assembler.AssemblePending]); nil for a topology built otherwise.
	pending *pendingCommit
}

// pendingCommit runs an assembly's commit once.
type pendingCommit struct {
	once sync.Once
	run  func()
}

// Commit applies what the assembly of t changes in its assembler's
// per-key state ([Assembler.AssemblePending]). It is idempotent, does
// nothing for a topology [Assembler.Assemble] returned (committed
// already) or that no assembler built, and nothing once the assembler
// has begun its next assembly.
func (t *Topology) Commit() {
	if t == nil || t.pending == nil {
		return
	}
	t.pending.once.Do(t.pending.run)
}

// FindByID returns the endpoint with id ID, or nil when no such
// endpoint exists. The lookup is linear; topologies fit in cache so
// the cost is negligible.
func (t *Topology) FindByID(id datatype.EndpointNumber) *Endpoint {
	for _, ep := range t.Endpoints {
		if ep != nil && ep.ID == id {
			return ep
		}
	}
	return nil
}

// Aggregator returns the Aggregator endpoint ([Endpoint.Aggregator]), or
// nil when the topology has none.
func (t *Topology) Aggregator() *Endpoint {
	for _, ep := range t.Endpoints {
		if ep != nil && ep.Aggregator {
			return ep
		}
	}
	return nil
}

// Bridged returns the bridged endpoints: everything except the root, the
// aggregator and the parts of a bridged endpoint ([Endpoint.Part]), which
// are components of it rather than bridged devices. Apple's HAP service
// mapper iterates this set when it builds the per-device list; the
// aggregator itself is structural scaffolding and never surfaces as a
// HomeKit accessory. The Aggregator is a role ([Endpoint.Aggregator]),
// not endpoint 1: a topology of the root and one device has that device
// (review II, R2-P1-req2-08). A nil entry is skipped.
func (t *Topology) Bridged() []*Endpoint {
	var out []*Endpoint
	for _, ep := range t.Endpoints {
		if ep == nil || ep.IsRoot() || ep.IsAggregator() || ep.Part {
			continue
		}
		out = append(out, ep)
	}
	return out
}

// scenesState returns (creating, restoring from the store) the endpoint's
// scene table.
func (e *Endpoint) scenesState() *mattercore.ScenesState {
	st := e.endpointState()
	st.mu.Lock()
	defer st.mu.Unlock()
	if st.scenes != nil {
		return st.scenes
	}
	cfg := mattercore.ScenesStateConfig{}
	if e.persistence != nil && e.SourceKey != nil {
		p, key := e.persistence, e.SourceKey
		cfg.Load = func(ctx context.Context) ([]byte, error) { return p.LoadScenes(ctx, key) }
		cfg.Save = func(ctx context.Context, table []byte) error { return p.SaveScenes(ctx, key, table) }
	}
	scenes, err := mattercore.NewScenesState(cfg)
	if err != nil {
		panic("endpoint: " + err.Error()) // unreachable: Load and Save, or neither, is valid
	}
	st.scenes = scenes
	return st.scenes
}

// ForgetFabricScenes drops a removed fabric's scenes from the endpoint's
// scene table, if it has one: the entries are fabric-scoped state that
// matter.js removes with the fabric.
func (e *Endpoint) ForgetFabricScenes(fabricIndex datatype.FabricIndex) {
	st := e.endpointState()
	st.mu.Lock()
	loaded := st.scenes != nil
	st.mu.Unlock()
	if loaded || e.persistence != nil {
		// A persisted table that no dispatch has loaded yet is loaded now,
		// so the removed fabric's entries cannot survive in it.
		e.scenesState().RemoveScenesForFabric(fabricIndex)
	}
}

// invalidateSceneOnCommand ends the validity of the endpoint's current
// scene after a command on a scene-able cluster — matter.js OnOffServer,
// LevelControlServer and ColorControlServer call
// ScenesManagementServer.makeAllFabricSceneInfoEntriesInvalid from their
// state-changing commands. A recall applies its values through the
// servers directly and keeps the scene valid. A server that invalidates
// the scene from its own logic ([mattercore.SceneInvalidator]: the OnOff,
// LevelControl and ColorControl servers with their scenes port) is left
// to do so: matter.js's OnOffServer invalidates only when OnOff changes
// (OnOffServer.ts:97-100, :119-122), its LevelControlServer and
// ColorControlServer only past the ExecuteIfOff gate.
func (e *Endpoint) invalidateSceneOnCommand(srv contract.ClusterServer, clusterID datatype.ClusterID) {
	if clusterID != 0x0006 && clusterID != 0x0008 && clusterID != 0x0300 {
		return
	}
	if inv, ok := srv.(mattercore.SceneInvalidator); ok && inv.MatterInvalidatesScenes() {
		return
	}
	st := e.endpointState()
	st.mu.Lock()
	scenes := st.scenes
	st.mu.Unlock()
	if scenes != nil {
		scenes.InvalidateCurrentScene()
	}
}
