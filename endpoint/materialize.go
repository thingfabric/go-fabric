// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package endpoint

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"log/slog"
	"slices"

	descdef "thingfabric.dev/go-fabric/cluster/spec/descriptor"
	groupsdef "thingfabric.dev/go-fabric/cluster/spec/groups"
	scenesdef "thingfabric.dev/go-fabric/cluster/spec/scenesmanagement"

	mattercore "thingfabric.dev/go-fabric/cluster/core"
	"thingfabric.dev/go-fabric/cluster/measurement"
	"thingfabric.dev/go-fabric/cluster/onoff"
	bdbidef "thingfabric.dev/go-fabric/cluster/spec/bridgeddevicebasicinformation"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/hostcall"
	"thingfabric.dev/go-fabric/schema"
)

// matterDeviceTypeBridgedNode is the Matter Device Type ID for the
// BridgedNode auxiliary type per Matter Device Library §2.5.
// Every bridged endpoint's DeviceTypeList must include this entry in
// addition to the device's primary type so Apple Home / Google Home
// recognise the endpoint as part of a Matter Bridge — without it,
// Apple's iCloud-Heim sync rejects the topology after Subscribe.
const matterDeviceTypeBridgedNode datatype.DeviceTypeID = 0x0013

// ClusterServers returns the dispatchable cluster servers for ep —
// the slice the bridge attaches to its TLV dispatcher for this
// endpoint. Three paths feed the result:
//
//  1. Custom-DP-backed endpoints (ep.Source != nil) ask the source
//     directly via [contract.EndpointSource.MatterClusterServers].
//  2. Sensor endpoints (ep.Measurement != nil, after the source's
//     clusters when both are set) consult the
//     [measurement.FromMeasurementClass] materializer, which looks the
//     measurement class up in the kind registry and runs the
//     materialiser registered for it against the source DP. A kind a
//     host added via [contract.RegisterMeasurementKind] takes this same
//     path, so its clusters mount exactly like a built-in's.
//
// This function names no measurement class: every one of them, built-in
// and host-registered alike, is a registry entry reached through path 2.
// The [contract.MeasurementContext] passed along carries the endpoint
// id, which is what a kind needs to be an event source (GenericSwitch
// captures it at construction) or to ride on the endpoint it powers
// (PowerSource's EndpointList names it). Both shapes were special cases
// here for exactly as long as the materialiser signature could not
// express them.
//
// The root endpoint (ep.IsRoot()) and the Aggregator (ep.IsAggregator())
// return the set the daemon published via
// [Endpoint.PublishClusterServers] — BasicInformation,
// GeneralCommissioning, OperationalCredentials, … on the root, Descriptor
// (+ optional Identify) on the Aggregator. Bridged endpoints without
// either field set return nil.
//
// Result is a fresh slice on every call; callers may mutate or
// append without affecting subsequent invocations.
func ClusterServers(ep *Endpoint) []contract.ClusterServer {
	if ep == nil {
		return nil
	}
	if ep.IsRoot() || ep.IsAggregator() {
		return ep.AttachedClusterServers()
	}
	if ep.IsBare() {
		// A bare endpoint: one its composer lists by hand with the servers
		// it publishes ([Endpoint.PublishClusterServers]) and no source —
		// the controller role's own endpoints (its camera controller, its
		// OTA provider), matter.js's plain Endpoint under its node, as
		// matterjs-server composes them
		// (packages/ws-controller/src/controller/ControllerNode.ts:140-147
		// at 0bd06f2). It carries no bridged-device identity.
		return ep.AttachedClusterServers()
	}
	inner, ok := ep.innerClusterServers()
	if !ok {
		return nil
	}
	// Group membership is stack state: the stack's Groups server goes
	// first, ahead of the source's own clusters (see mountGroups).
	inner = mountGroups(ep, ep.identifyServer(), inner)
	inner = mountScenes(ep, inner)
	inner = mountBinding(ep, inner)
	if ep.Part {
		return partClusterServers(ep, inner)
	}
	return bridgedClusterServers(ep, inner)
}

// innerClusterServers is the cluster surface the endpoint's source and its
// materialisers hand over, before the stack's clusters are mounted; false
// when the endpoint contributes no cluster surface at all.
func (ep *Endpoint) innerClusterServers() ([]contract.ClusterServer, bool) {
	// Source / measurement-driven cluster servers come first so the
	// dispatcher's wildcard read enumerates them in the same order
	// across calls.
	var inner []contract.ClusterServer
	if ep.Source != nil {
		// Clipped, so the append below copies instead of writing into
		// spare capacity the source keeps: the backing array is the
		// host's, and dispatches run concurrently (R3-conc-3401).
		inner = slices.Clip(ep.Source.MatterClusterServers())
	}
	// A measurement source's clusters follow the source's own: a sensor
	// endpoint has no source servers, a host's endpoint with both has its
	// other clusters there.
	inner = append(inner, ep.materializedServers()...)
	// Every server set the source and the materialisers hand over passes
	// dropNilServers once, the battery's and a host-registered measurement
	// kind's included (R2-C2-err-0450, the half of R2-P6-err-0403 its fix
	// did not reach).
	inner = ep.dropNilServers(inner)

	if len(inner) == 0 && ep.Source == nil {
		// Defensive: a bridged endpoint with neither source nor
		// measurement contributes no cluster surface. The assembler
		// refuses such a spec (R2-C2-err-0453); an endpoint built by hand
		// still must not panic mid-dispatch. A source that serves no
		// cluster of its own is a composed device whose device type
		// mandates none (an Oven: its cavity is a part) and still gets the
		// bridged node's surface (bridgedClusterServers).
		return nil, false
	}
	return inner, true
}

// bridgedClusterServers is the surface of a bridged endpoint that is no
// part: Identify, the inner servers, its Descriptor and its
// BridgedDeviceBasicInformation server.
//
//nolint:contextcheck // assembly-time: the availability probe is read and set with no request behind it
func bridgedClusterServers(ep *Endpoint, inner []contract.ClusterServer) []contract.ClusterServer {
	// Spec §9.5 + §9.13: every bridged endpoint MUST advertise both
	// the Descriptor cluster (DeviceTypeList containing BridgedNode +
	// the primary type, plus a populated ServerList) and the
	// BridgedDeviceBasicInformation cluster (NodeLabel + Reachable +
	// UniqueID). Apple Home's HMMTRAccessoryServerBrowser builds its
	// "topology dictionary" from these two clusters alone — without
	// them Subscribe still works but Apple aborts pairing with
	// HMMTRErrorDomain Code 9 ("no topology / no link layer") ~9 s
	// after CommissioningComplete.
	//
	// The cluster serves what the host stated of the device
	// ([Endpoint.BridgedBasicInformation], the typed declaration's
	// Initial; [Endpoint.VendorName]) and nothing the module derives:
	// VendorName, VendorID, ProductName, ProductID, ProductLabel and
	// SerialNumber are served only when the host stated them, so no host
	// identifier reaches the wire (review E17, finding 128, W2-D5a; review
	// II, R2-P5-apidev-02, decision 143). Mirrors matter.js, whose
	// bridged server backfills uniqueId alone
	// (BridgedDeviceBasicInformationServer.ts:39-45 at effbe2151), ProductName
	// and ProductLabel are optional ("O", bridged-device-basic-information.element.ts:28,
	// :39), and validateBasicInfoAttributes sets nothing
	// (basic-information-validators.ts:29-57).
	// It reads nothing of the root's BasicInformation either: the one
	// root access is the ConfigurationVersion bump
	// (BridgedDeviceBasicInformationServer.ts:80-87). Which
	// identifiers a bridged device states — VendorID, ProductID,
	// ProductName, ProductLabel, SerialNumber — is therefore the host's
	// decision, not a module default (issue 754, WB-754a). That Apple Home
	// needs any of them to build a bridged accessory's services is not
	// verified in this module: no Apple trace shows it. What
	// matter.js-based bridges state is in
	// docs/guides/embed-in-a-daemon.md §3.
	//
	// One server serves the device for as long as its key is part of the
	// topology and holds its state: Reachable, the NodeLabel, the
	// ConfigurationVersion (review E17, finding 133). Mirrors matter.js,
	// where reachable is the bridged server's state, default true
	// (BridgedDeviceBasicInformationServer.ts:129-132 at effbe2151). Reachable follows the
	// source's availability probe, read on every materialisation: a
	// change is set on the server, which emits ReachableChanged itself
	// (:37, :100-102), so a source that dies stops advertising
	// Reachable=true.
	bridged := ep.bridgedInfo()
	if bridged != nil {
		if ep.Availability != nil {
			// No request: the probe is read at assembly, and a change is
			// the host's statement ([Endpoint.SetReachable]); the bridge's
			// hook gives the host the run's values for it.
			bridged.SetReachable(hostcall.NoRequest(), ep.Availability())
		}
		// The endpoint id addresses the ReachableChanged event to the
		// right (endpoint, cluster, event) triple.
		bridged.SetEndpoint(ep.ID)
	}

	// Per-DeviceType revisions extracted from matter.js's
	// `packages/model/src/standard/elements/*.element.ts`. Apple Home's
	// HAP service mapper validates the revision against its internal
	// schema-version table; a mismatched revision (we previously
	// hard-coded 1 everywhere) makes Apple log "Attribute report
	// <private> is not parsed into a known struct" + "No Endpoints In
	// Use at endpoint 0" and abort with HAPErrorDomain Code=14.
	// BridgedNode revision is sourced from the codegen'd schema table
	// (matter.js HEAD `bridged-node.element.ts`, currently 3). Using the
	// lookup keeps the revision in lock-step with the next
	// schema regeneration; a hardcoded constant would
	// silently drift when matter.js bumps. Mirrors matter.js's
	// `BridgedNodeDt.revision` indirection via `@matter/model`.
	// DeviceTypeList order: PRIMARY device type FIRST, BridgedNode
	// SECONDARY. Apple Home's HAP-service mapper iterates the list and
	// keys its HMService lookup on the *first* entry — BridgedNode (19)
	// has no HAP-service mapping, so a list starting with BridgedNode
	// makes Apple drop the endpoint into the fallback "Other" category
	// and render the bridge as "not supported". matter.js's bridge
	// sample (`examples/device-bridge-onoff/src/BridgedDevicesNode.ts`
	// + decoder dump of a successful Apple pair) emits
	// `DeviceTypeList=[{OnOffLight(0x0100) rev3}, {BridgedNode(19) rev3}]`
	// — primary first, BridgedNode last. Mirror that order.
	deviceTypes := descriptorDeviceTypes(ep)

	// Identify (0x0003) is mounted on every bridged endpoint that is no
	// part, whatever its device type: Apple Home's HAP-service rebuild
	// step uses the cluster's presence as a structural gate — without
	// Identify in ServerList the pair fails with HAPErrorDomain Code=24
	// ("Failed to rebuild HAP services") regardless of how complete the
	// rest of the cluster surface is. This departs from the device types
	// that do not mandate Identify — ElectricalSensor (0x0510),
	// PowerSource (0x0011) — whose endpoint then serves a cluster the
	// device type does not list; a part mounts it only where its device
	// type mandates it (partClusterServers). The departure is deliberate
	// and recorded in notes/parity/by_design.md (R2-C2-par-0454).
	// Mounting Identify here, in front of the source / measurement
	// clusters, keeps it discoverable at the lowest cluster ID and ensures
	// the ServerList builder picks it up automatically.
	//
	// The instance comes from the endpoint, not from this call: Identify
	// is the one bridged cluster server that owns mutable state
	// (IdentifyTime plus its countdown), and this function returns a
	// freshly materialised set on EVERY dispatch. A per-call instance
	// would acknowledge the write and then be discarded, so IdentifyTime
	// would read 0 forever while a stray countdown goroutine ticked on.
	identify := ep.identifyServer()

	clusters := make([]contract.ClusterServer, 0, len(inner)+1)
	clusters = append(clusters, identify)
	clusters = append(clusters, inner...)

	// Pass nil serverList — the provider closure below derives it from
	// the final mounted set so the advertised ServerList cannot drift
	// from the clusters actually returned (mirrors the Root / Aggregator
	// pattern in daemon.go). A static buildServerList call here would
	// silently drift whenever clusters are added before or after the
	// Descriptor construction.
	descriptor, derr := mattercore.NewDescriptor(mattercore.DescriptorConfig{DeviceTypes: deviceTypes, ClientList: ep.ClientClusters, PartsList: ep.PartIDs})
	if derr != nil {
		if bridged == nil {
			return clusters
		}
		return append(clusters, bridged)
	}
	enableTags(descriptor, ep)

	out := make([]contract.ClusterServer, 0, len(clusters)+2)
	out = append(out, clusters...)
	out = append(out, descriptor)
	if bridged != nil {
		out = append(out, bridged)
	}
	installServerList(descriptor, out)
	return out
}

// materializedServers is what the endpoint's measurement and its battery
// materialise, in that order: the measurement's clusters follow the
// source's own, and the device's battery — riding on this endpoint when
// attachPowerSource picked it — follows them, so the primary function
// stays first in the ServerList. Nil entries are left in; the caller drops
// them. A [contract.ClusterDescription] among them is the instance the endpoint keeps
// ([Endpoint.keepStateful], R2-C2-store-1453).
func (ep *Endpoint) materializedServers() []contract.ClusterServer {
	measured, battery := ep.materialize()
	measured = ep.keepStateful(keptMeasurement, ep.Measurement, measured)
	battery = ep.keepStateful(keptPowerSource, ep.PowerSource, battery)
	return append(measured, battery...)
}

// materialize runs the measurement's and the battery's materialisers and
// keeps nothing.
func (ep *Endpoint) materialize() (measured, battery []contract.ClusterServer) {
	mc := contract.MeasurementContext{EndpointID: ep.ID}
	if ep.Measurement != nil {
		measured = measurement.FromMeasurementClass(ep.Measurement.MatterMeasurementClass(), ep.Measurement, mc)
	}
	if ep.PowerSource != nil {
		battery = measurement.FromMeasurementClass(contract.MeasurementBattery, ep.PowerSource, mc)
	}
	return measured, battery
}

// measuredServers is what the endpoint's measurement and battery
// materialise, without its nil entries and without touching the kept
// servers: what an endpoint without a source serves before the stack's
// clusters are added. The assembler asks it before the assembly is known to
// succeed, so it must leave the endpoint's shared state alone
// (R2-C2-fsm-0451).
func (ep *Endpoint) measuredServers() []contract.ClusterServer {
	measured, battery := ep.materialize()
	return ep.dropNilServers(append(measured, battery...))
}

// partClusterServers is the surface of a [Spec.Parts] endpoint: its own
// clusters, Identify when its device type mandates it, and a Descriptor
// listing its device type alone — a component is no bridged node (matter.js
// examples/device-smoke-co-alarm: the PowerSourceEndpoint part carries
// PowerSourceServer and its Descriptor only).
func partClusterServers(ep *Endpoint, inner []contract.ClusterServer) []contract.ClusterServer {
	out := make([]contract.ClusterServer, 0, len(inner)+2)
	if schema.DeviceTypeRequiresServerCluster(ep.DeviceType, identifyClusterID) {
		out = append(out, ep.identifyServer())
	}
	out = append(out, inner...)
	descriptor, err := mattercore.NewDescriptor(mattercore.DescriptorConfig{DeviceTypes: descriptorDeviceTypes(ep), ClientList: ep.ClientClusters, PartsList: ep.PartIDs})
	if err != nil {
		return out
	}
	enableTags(descriptor, ep)
	out = append(out, descriptor)
	installServerList(descriptor, out)
	return out
}

// installServerList derives the Descriptor's ServerList from the final
// mounted set, so the advertised list cannot drift from the clusters
// actually returned. Called once mounted is complete: the closure captures
// the final, immutable slice, and every ServerList read returns the IDs of
// the clusters mounted on the endpoint — no duplicates, deterministic order.
func installServerList(descriptor *mattercore.Descriptor, mounted []contract.ClusterServer) {
	descriptor.SetServerListProvider(func(context.Context) []datatype.ClusterID {
		ids := make([]datatype.ClusterID, 0, len(mounted))
		seen := make(map[datatype.ClusterID]struct{}, len(mounted))
		for _, srv := range mounted {
			if srv == nil {
				continue
			}
			id := srv.MatterDescribe().ID
			if _, dup := seen[id]; dup {
				continue
			}
			seen[id] = struct{}{}
			ids = append(ids, id)
		}
		return ids
	})
}

// bridgedUniqueID is the UniqueID a bridged endpoint serves: the one the host
// stated, salt or not, else the hash of its key.
func bridgedUniqueID(salt [16]byte, key SourceKey, stated *string) string {
	if stated != nil {
		return *stated
	}
	return uniqueIDSalted(salt, key)
}

// uniqueIDSalted derives a stable 32-character hex string from the
// endpoint's source key under salt: the first 16 bytes of SHA-256(salt ‖
// "|" ‖ the key's rendering), hex-encoded. Matter §9.13.5.3 requires a
// persistent, per-device identifier; Apple Home's HAP service mapper
// additionally requires distinct UniqueID values across bridged endpoints —
// duplicate fingerprints make the mapper collapse the topology into a
// single HMAccessory entry and abort pair after Subscribe-Initial.
//
// salt is [Config.UniqueIDSalt], all zero unless the host turned the
// development rotation on: a non-zero salt gives every endpoint another
// UniqueID, so a controller's cache sees new devices.
//
// The input is the owner's rendering of the key ([renderSourceKey]),
// used verbatim. A key that renders empty — nil, or a [SourceKey] whose
// String is "" — has nothing to keep it apart from another; the
// [Assembler] therefore refuses such a key (R2-C2-err-0452), and an
// endpoint built by hand with one hashes the empty rendering.
func uniqueIDSalted(salt [16]byte, key SourceKey) string {
	s := renderSourceKey(key)
	salted := append([]byte(nil), salt[:]...)
	salted = append(salted, '|')
	salted = append(salted, []byte(s)...)
	sum := sha256.Sum256(salted)
	return hex.EncodeToString(sum[:16])
}

// renderSourceKey is the persisted rendering of an endpoint identity: the
// owner's own String form, verbatim — the owner already rendered every
// coordinate of the source into it, and re-deriving anything here would
// change the fingerprint of an endpoint a controller has already cached.
// A nil key renders as "", the empty identity (review E17 #49: the
// Central()/Address() branch and the reflective fallback this had for
// keys of any type are gone with the any parameter; a [SourceKey] always
// took the String branch first, so no rendering changed).
func renderSourceKey(key SourceKey) string {
	if key == nil {
		return ""
	}
	return key.String()
}

// mountGroups places the stack's Groups server on a bridged endpoint that
// has the node's group state: on every endpoint whose device type
// mandates Groups, on one whose device type allows it and that opts into
// it ([Spec.OptIn]), and in place of any Groups server the source supplied
// itself. Group membership is stack state — matter.js mounts GroupsServer
// for every device type whose requirements make Groups mandatory
// (packages/node/src/devices/<name>.ts) and keeps the membership in the
// root's GroupKeyManagementServer — so a source has no say in it. The
// server sits first in the returned slice, right after Identify in the
// endpoint's cluster order. Without group state the source's set is
// returned unchanged.
//
//nolint:contextcheck // the Groups server's IdentifyTime getter is a local read with no request behind it: no accessing fabric may filter what it sees
func mountGroups(ep *Endpoint, identify *mattercore.Identify, inner []contract.ClusterServer) []contract.ClusterServer {
	if ep.groups == nil {
		return inner
	}
	supplied := false
	kept := make([]contract.ClusterServer, 0, len(inner)+1)
	for _, srv := range inner {
		if srv != nil && srv.MatterDescribe().ID == groupsdef.ClusterID {
			supplied = true
			continue
		}
		kept = append(kept, srv)
	}
	if !supplied && !stackClusterWanted(ep, groupsdef.ClusterID) {
		return inner
	}
	srv, err := mattercore.NewGroups(mattercore.GroupsConfig{Endpoint: ep.ID, Manager: ep.groups, IdentifyTime: func(ctx context.Context) uint16 {
		v, _ := identify.MatterRead(contract.WithSubject(ctx, contract.InternalSubject()), 0x0000) // IdentifyTime
		t, _ := v.(uint16)
		return t
	}})
	if err != nil {
		return inner
	}
	return append([]contract.ClusterServer{srv}, kept...)
}

// stackClusterWanted reports whether the endpoint's device type mandates
// the stack-mounted cluster id, or allows it and the endpoint opts into it
// ([Spec.OptIn]) — matter.js mounts an optional GroupsServer or
// ScenesManagementServer where the endpoint type is extended with it
// (packages/node/src/endpoint/type/MutableEndpoint.ts:95-112).
func stackClusterWanted(ep *Endpoint, id datatype.ClusterID) bool {
	dt := ep.DeviceType
	if schema.DeviceTypeRequiresServerCluster(dt, id) {
		return true
	}
	if !slices.Contains(ep.OptIn, id) {
		return false
	}
	allowed, _ := schema.DeviceTypeAllowsServerCluster(dt, id)
	return allowed
}

// mountScenes places the stack's ScenesManagement server on a bridged
// endpoint that has the node's group state, wherever the device type
// mandates ScenesManagement, allows it and the endpoint opts into it
// ([Spec.OptIn]), or the source supplied a server for it (which it
// replaces): scenes are stack state like groups — matter.js mounts
// ScenesManagementServer for the light device types
// (packages/node/src/devices/on-off-light.ts …) and keeps the table in the
// endpoint's nonvolatile state. The endpoint's Groups server is tied to the
// table so a removed group takes its scenes with it.
func mountScenes(ep *Endpoint, inner []contract.ClusterServer) []contract.ClusterServer {
	if ep.groups == nil {
		return inner
	}
	supplied := false
	kept := make([]contract.ClusterServer, 0, len(inner)+1)
	for _, srv := range inner {
		if srv != nil && srv.MatterDescribe().ID == scenesdef.ClusterID {
			supplied = true
			continue
		}
		kept = append(kept, srv)
	}
	if !supplied && !stackClusterWanted(ep, scenesdef.ClusterID) {
		return inner
	}
	state := ep.scenesState()
	siblings := append([]contract.ClusterServer(nil), kept...)
	gm := ep.groups
	srv, err := mattercore.NewScenesManagement(mattercore.ScenesConfig{
		State:    state,
		Siblings: func() []contract.ClusterServer { return siblings },
		GroupKnown: func(ctx context.Context, fabric datatype.FabricIndex, groupID datatype.GroupID) bool {
			ok, err := gm.HasKeyMapping(ctx, fabric, groupID)
			return err == nil && ok
		},
		// A store error while listing the fabrics is not a node without
		// fabrics: ListFabrics hands it on, and FabricSceneInfo answers
		// FAILURE (R2-C2-err-0455, decision 527).
		ListFabrics: func(ctx context.Context) ([]datatype.FabricIndex, error) {
			f, err := gm.StoredFabrics(ctx)
			if err != nil {
				ep.logger().Warn("endpoint: FabricSceneInfo: listing the fabrics failed; the read answers FAILURE",
					"endpoint", ep.ID, "err", err)
				return nil, err
			}
			return f, nil
		},
	})
	if err != nil {
		return inner
	}
	for _, s := range kept {
		switch c := s.(type) {
		case *mattercore.Groups:
			c.SetScenes(state)
		case onoff.ScenesSetter:
			// The OnOff server's scene paths (OnOffServer.ts:98-123,
			// :159-184) reach the endpoint's ScenesManagement, as
			// matter.js's agent.maybeGet(ScenesManagementServer) does.
			c.SetScenes(srv)
		}
	}
	return append(kept, srv)
}

// bridgedDescription is the BridgedDeviceBasicInformation description of
// an endpoint with key, the host's vendorName, what the host stated and its
// friendlyName, its written labels stored through save: the attributes the
// host stated, and of the module's own only a UniqueID where none is stated
// ([bridgedUniqueID]).
func bridgedDescription(salt [16]byte, key SourceKey, vendorName string, stated bdbidef.Patch, friendlyName string, save func(context.Context, string) error, logger *slog.Logger) mattercore.BridgedConfig {
	cfg := mattercore.BridgedConfig{
		Logger:          logger,
		VendorName:      vendorName,
		NodeLabel:       truncateLabel(friendlyName),
		NodeLabelStated: stated.NodeLabel != nil,
		SaveNodeLabel:   save,
		UniqueID:        bridgedUniqueID(salt, key, stated.UniqueId),
	}
	applyStatedBridgedInfo(&cfg, stated)
	return cfg
}

// applyStatedBridgedInfo copies the attributes the host stated onto cfg
// (R2-P5-apidev-02, W2-D5a).
func applyStatedBridgedInfo(cfg *mattercore.BridgedConfig, st bdbidef.Patch) {
	if st.VendorName != nil {
		// Served as stated, as every stated value is: device.New refuses
		// one beyond the attribute's constraint rather than the assembler
		// cutting it (R2-P6-wire-2502, decision 201).
		cfg.VendorName = *st.VendorName
	}
	if st.VendorId != nil {
		cfg.VendorID = *st.VendorId
	}
	if st.ProductName != nil {
		cfg.ProductName = *st.ProductName
	}
	if st.ProductId != nil {
		cfg.ProductID = *st.ProductId
	}
	if st.ProductLabel != nil {
		cfg.ProductLabel = *st.ProductLabel
	}
	if st.SerialNumber != nil {
		cfg.SerialNumber = *st.SerialNumber
	}
	if st.HardwareVersion != nil {
		cfg.HardwareVersion = *st.HardwareVersion
	}
	if st.HardwareVersionString != nil {
		cfg.HardwareVersionStr = *st.HardwareVersionString
	}
	if st.SoftwareVersion != nil {
		cfg.SoftwareVersion = *st.SoftwareVersion
	}
	if st.SoftwareVersionString != nil {
		cfg.SoftwareVersionStr = *st.SoftwareVersionString
	}
	if st.ManufacturingDate != nil {
		cfg.ManufacturingDate = *st.ManufacturingDate
	}
	if st.PartNumber != nil {
		cfg.PartNumber = *st.PartNumber
	}
	if st.ProductUrl != nil {
		cfg.ProductURL = *st.ProductUrl
	}
	if st.ProductAppearance != nil {
		cfg.ProductAppearance = st.ProductAppearance
	}
}

// identifyClusterID is the Identify cluster (identify.element.ts, 0x0003).
const identifyClusterID datatype.ClusterID = 0x0003

// enableTags opts the Descriptor into TagList with ep's [Endpoint.Tags]
// — matter.js DescriptorServer.with("TagList") and its tagList state
// (support/chip-testing/src/BridgeTestInstance.ts:310-317); without tags
// TagList stays off (Descriptor.EnableTagList).
func enableTags(descriptor *mattercore.Descriptor, ep *Endpoint) {
	if len(ep.Tags) > 0 {
		descriptor.EnableTagList(ep.Tags...)
	}
}

// descriptorDeviceTypes is ep's DeviceTypeList: [listedDeviceTypes], each
// with the revision [deviceTypeRevision] advertises for it.
func descriptorDeviceTypes(ep *Endpoint) []descdef.DeviceTypeStruct {
	ids := listedDeviceTypes(ep)
	out := make([]descdef.DeviceTypeStruct, 0, len(ids))
	for _, id := range ids {
		out = append(out, descdef.DeviceTypeStruct{DeviceType: id, Revision: deviceTypeRevision(id)})
	}
	return out
}
