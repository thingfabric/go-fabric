// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

// Structure: parallel to packages/node/src/node/NodePhysicalProperties.ts (matter.js) — pin lifts are followed function by function.

package client

import (
	"log/slog"
	"maps"
	"math"
	"slices"
	"time"

	"thingfabric.dev/go-fabric/client/peer"
	"thingfabric.dev/go-fabric/cluster/spec"
	"thingfabric.dev/go-fabric/cluster/spec/basicinformation"
	"thingfabric.dev/go-fabric/cluster/spec/descriptor"
	"thingfabric.dev/go-fabric/cluster/spec/generaldiagnostics"
	"thingfabric.dev/go-fabric/cluster/spec/icdmanagement"
	"thingfabric.dev/go-fabric/cluster/spec/networkcommissioning"
	"thingfabric.dev/go-fabric/cluster/spec/powersource"
	"thingfabric.dev/go-fabric/cluster/spec/threadnetworkdiagnostics"
	"thingfabric.dev/go-fabric/cluster/spec/wifinetworkdiagnostics"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/tlv"
)

// Properties are a node's physical properties — matter.js
// PhysicalDeviceProperties (packages/protocol/src/peer/PhysicalDeviceProperties.ts:32-61
// at effbe2151) as NodePhysicalProperties computes them from the image
// (packages/node/src/node/NodePhysicalProperties.ts:30-194). A pointer
// field is nil while unknown.
type Properties struct {
	SupportsThread, SupportsWifi, SupportsEthernet bool
	// RootEndpointServerList is the root endpoint's ServerList.
	RootEndpointServerList []datatype.ClusterID
	MainsPowered           bool
	BatteryPowered         bool
	// IntermittentlyConnected: the root serves IcdManagement.
	IntermittentlyConnected bool
	// LongIdleTimeOperating: an ICD in Long Idle Time mode.
	LongIdleTimeOperating bool
	// IdleModeDuration is IcdManagement's IdleModeDuration.
	IdleModeDuration      *time.Duration
	ThreadSleepyEndDevice bool
	// SpecificationVersion is BasicInformation's SpecificationVersion.
	SpecificationVersion *uint32
	// DeviceTypes are the device types of every endpoint, in id order.
	DeviceTypes                              []datatype.DeviceTypeID
	ThreadActive, WifiActive, EthernetActive *bool
	ThreadPan                                *uint64
	ThreadChannel                            *uint16
}

// Medium is the part of the properties a peer's network profile is
// selected by (client/peer.NetworkProfiles.ForPeer, NetworkProfile.ts:184-221
// at effbe2151).
func (p Properties) Medium() peer.Medium {
	m := peer.Medium{
		Thread:              networkInterface(p.SupportsThread, p.ThreadActive),
		WiFi:                networkInterface(p.SupportsWifi, p.WifiActive),
		Ethernet:            networkInterface(p.SupportsEthernet, p.EthernetActive),
		RootEndpointServers: len(p.RootEndpointServerList),
	}
	if p.ThreadChannel != nil {
		m.ThreadChannel = *p.ThreadChannel
	}
	return m
}

func networkInterface(supported bool, active *bool) peer.NetworkInterface {
	ni := peer.NetworkInterface{Supported: supported}
	switch {
	case active == nil:
	case *active:
		ni.Link = peer.LinkUp
	default:
		ni.Link = peer.LinkDown
	}
	return ni
}

// Cluster and attribute ids the properties read: the generated
// definitions' (ADR 0013), so a regeneration carries them (review II,
// R2-P6-par-2360).
const (
	threadDiagnostics            = threadnetworkdiagnostics.ClusterID
	threadAttrChannel            = threadnetworkdiagnostics.AttrChannel
	threadAttrRoutingRole        = threadnetworkdiagnostics.AttrRoutingRole
	threadAttrNetworkName        = threadnetworkdiagnostics.AttrNetworkName
	threadAttrPanID              = threadnetworkdiagnostics.AttrPanId
	threadAttrExtendedPanID      = threadnetworkdiagnostics.AttrExtendedPanId
	threadRoutingSleepyEndDevice = uint64(threadnetworkdiagnostics.RoutingRoleSleepyEndDevice)
	wifiDiagnostics              = wifinetworkdiagnostics.ClusterID
	wifiAttrBssid                = wifinetworkdiagnostics.AttrBssid

	aggregatorDeviceType    datatype.DeviceTypeID = 0x000E
	genericSwitchDeviceType datatype.DeviceTypeID = 0x000F
)

// computeProperties is NodePhysicalProperties (NodePhysicalProperties.ts:30-59).
// The caller holds the node's lock.
func (s *structure) computeProperties() Properties {
	root := s.root
	var p Properties
	if d := readyCluster(root, descriptor.ClusterID); d != nil {
		if v, ok := d.cache.values[descriptor.AttrServerList]; ok {
			p.RootEndpointServerList = idListInOrder[datatype.ClusterID](v)
		}
	}
	icd := readyCluster(root, icdmanagement.ClusterID)
	p.IntermittentlyConnected = slices.Contains(p.RootEndpointServerList, icdmanagement.ClusterID)
	if icd != nil {
		// isLongIdleTimeOperating is IcdClient.litSupported — the LITS
		// feature and specification 1.4.0 or later — and OperatingMode LIT
		// (NodePhysicalProperties.ts:33-35, :45; IcdClient.ts:967-974).
		lits := icd.injected.featureMap&uint32(icdmanagement.FeatureLongIdleTimeSupport) != 0
		if bi := readyCluster(root, basicinformation.ClusterID); lits && bi != nil {
			v, ok := uintOf(bi, basicinformation.AttrSpecificationVersion)
			lits = ok && v >= uint64(MinLITSpecificationVersion)
		} else {
			lits = false
		}
		if mode, ok := uintOf(icd, icdmanagement.AttrOperatingMode); ok {
			p.LongIdleTimeOperating = lits && mode == uint64(icdmanagement.OperatingModeLit)
		}
		if idle, ok := uintWithin(icd, icdmanagement.AttrIdleModeDuration, math.MaxUint32); ok {
			d := time.Duration(idle) * time.Second //nolint:gosec // uintWithin bounds it to the attribute's uint32
			p.IdleModeDuration = &d
		}
	}
	if bi := readyCluster(root, basicinformation.ClusterID); bi != nil {
		if v, ok := uintOf(bi, basicinformation.AttrSpecificationVersion); ok && v <= math.MaxUint32 {
			sv := uint32(v)
			p.SpecificationVersion = &sv
		}
	}
	types := map[datatype.DeviceTypeID]bool{}
	s.inspectEndpoint(root, &p, types, false)
	p.DeviceTypes = slices.Sorted(maps.Keys(types))
	if !p.SupportsWifi && !p.SupportsThread && !p.SupportsEthernet {
		inferNetworkMediumFromDiagnostics(root, &p)
	}
	return p
}

// inspectEndpoint adds an endpoint and those below it to the properties.
// Bridged endpoints give their device types only: network, power and Thread
// are the bridge's own (NodePhysicalProperties.ts:108-194).
func (s *structure) inspectEndpoint(ep *Endpoint, p *Properties, types map[datatype.DeviceTypeID]bool, behindAggregator bool) {
	if d := readyCluster(ep, descriptor.ClusterID); d != nil {
		if v, ok := d.cache.values[descriptor.AttrDeviceTypeList]; ok && isList(v) {
			for _, dt := range deviceTypeEntries(v) {
				types[dt.DeviceType] = true
			}
		}
	}
	if !behindAggregator {
		inspectNetwork(ep, p)
		inspectPower(ep, p)
		inspectThread(ep, p)
	}
	for _, part := range ep.partsLocked() {
		s.inspectEndpoint(part, p, types, behindAggregator || (part.number != 0 && part.deviceType == aggregatorDeviceType))
	}
}

// inspectNetwork: NetworkCommissioning's features and the operational
// interfaces of GeneralDiagnostics (NodePhysicalProperties.ts:116-142 at
// effbe2151).
func inspectNetwork(ep *Endpoint, p *Properties) {
	if nc := readyCluster(ep, networkcommissioning.ClusterID); nc != nil {
		f := nc.injected.featureMap
		p.SupportsWifi = p.SupportsWifi || f&uint32(networkcommissioning.FeatureWiFiNetworkInterface) != 0
		p.SupportsThread = p.SupportsThread || f&uint32(networkcommissioning.FeatureThreadNetworkInterface) != 0
		p.SupportsEthernet = p.SupportsEthernet || f&uint32(networkcommissioning.FeatureEthernetNetworkInterface) != 0
	}
	gd := readyCluster(ep, generaldiagnostics.ClusterID)
	if gd == nil {
		return
	}
	v, ok := gd.cache.values[generaldiagnostics.AttrNetworkInterfaces]
	if !ok {
		return
	}
	decoded, err := generaldiagnostics.Definition.Attribute(generaldiagnostics.AttrNetworkInterfaces).Decode(v)
	if err != nil {
		return
	}
	list, _ := decoded.(spec.List[generaldiagnostics.NetworkInterface])
	for _, ni := range list {
		switch ni.Type {
		case generaldiagnostics.InterfaceTypeWiFi:
			p.WifiActive = orBool(p.WifiActive, ni.IsOperational)
		case generaldiagnostics.InterfaceTypeEthernet:
			p.EthernetActive = orBool(p.EthernetActive, ni.IsOperational)
		case generaldiagnostics.InterfaceTypeUnspecified, generaldiagnostics.InterfaceTypeCellular, generaldiagnostics.InterfaceTypeThread:
		}
	}
}

// orBool is (*b ?? false) || v.
func orBool(b *bool, v bool) *bool {
	r := v || (b != nil && *b)
	return &r
}

// inspectPower: PowerSource — wired and Active is mains; not wired, Active
// and Unspecified are battery (NodePhysicalProperties.ts:144-170 at
// effbe2151, whose further conditions hold for every source that is not
// wired).
func inspectPower(ep *Endpoint, p *Properties) {
	ps := readyCluster(ep, powersource.ClusterID)
	if ps == nil {
		return
	}
	status, ok := uintOf(ps, powersource.AttrStatus)
	if ps.injected.featureMap&uint32(powersource.FeatureWired) != 0 {
		if ok && status == uint64(powersource.PowerSourceStatusActive) {
			p.MainsPowered = true
		}
		return
	}
	if ok && (status == uint64(powersource.PowerSourceStatusActive) || status == uint64(powersource.PowerSourceStatusUnspecified)) {
		p.BatteryPowered = true
	}
}

// inspectThread: ThreadNetworkDiagnostics — a sleepy end device, and an
// active network with its PAN and channel (NodePhysicalProperties.ts:172-187
// at effbe2151).
func inspectThread(ep *Endpoint, p *Properties) {
	tnd := readyCluster(ep, threadDiagnostics)
	if tnd == nil {
		return
	}
	if role, ok := uintOf(tnd, threadAttrRoutingRole); ok && role == threadRoutingSleepyEndDevice {
		p.ThreadSleepyEndDevice = true
	}
	active := false
	if pan, ok := uintOf(tnd, threadAttrExtendedPanID); ok {
		active = true
		p.ThreadPan = &pan
		p.ThreadChannel = nil
		if ch, ok := uintOf(tnd, threadAttrChannel); ok && ch <= math.MaxUint16 {
			c := uint16(ch)
			p.ThreadChannel = &c
		}
	}
	p.ThreadActive = &active
}

// inferNetworkMediumFromDiagnostics is NodePhysicalProperties.ts:70-99: the
// root's WiFi diagnostics with a BSSID, or its Thread diagnostics with any
// network detail, name the medium; Thread as the only medium is active.
func inferNetworkMediumFromDiagnostics(root *Endpoint, p *Properties) {
	if w := readyCluster(root, wifiDiagnostics); w != nil && present(w, wifiAttrBssid) {
		p.SupportsWifi = true
	}
	tnd := readyCluster(root, threadDiagnostics)
	if tnd == nil {
		return
	}
	if !present(tnd, threadAttrExtendedPanID) && !present(tnd, threadAttrPanID) && !present(tnd, threadAttrChannel) && !present(tnd, threadAttrNetworkName) {
		return
	}
	p.SupportsThread = true
	if !p.SupportsWifi && p.WifiActive == nil && p.EthernetActive == nil {
		active := true
		p.ThreadActive = &active
		if p.ThreadChannel == nil {
			if ch, ok := uintOf(tnd, threadAttrChannel); ok && ch <= math.MaxUint16 {
				c := uint16(ch)
				p.ThreadChannel = &c
			}
		}
	}
}

// readyCluster is the endpoint's cluster when it has a shape — the
// behaviour maybeStateOf finds.
func readyCluster(ep *Endpoint, id datatype.ClusterID) *Cluster {
	if c := ep.clusters[id]; c != nil && c.injected != nil {
		return c
	}
	return nil
}

// present: the value is there and not null
// (NodePhysicalProperties.ts:101-103).
func present(c *Cluster, attr datatype.AttributeID) bool {
	v, ok := c.cache.values[attr]
	return ok && v.El.Type != tlv.TypeNull
}

// uintOf is an unsigned value of the cluster; null and other types are
// absent.
func uintOf(c *Cluster, attr datatype.AttributeID) (uint64, bool) {
	v, ok := c.cache.values[attr]
	if !ok || !isUint(v) {
		return 0, false
	}
	return v.El.Uint, true
}

// uintWithin is uintOf for an attribute of an unsigned type no wider than
// limit: a value beyond its type is absent. The ICD timings are multiplied
// into a time.Duration, and a peer's value wider than the attribute's type
// would overflow it — a negative idle window, a subscription ceiling of 0
// (review II, R2-P6-bound-2352).
func uintWithin(c *Cluster, attr datatype.AttributeID, limit uint64) (uint64, bool) {
	v, ok := uintOf(c, attr)
	if !ok || v > limit {
		return 0, false
	}
	return v, true
}

// idListInOrder is a list's numeric entries in list order.
func idListInOrder[T ~uint32](n spec.Node) []T {
	var out []T
	for _, e := range n.Children {
		if isUint(e) && e.El.Uint <= math.MaxUint32 {
			out = append(out, T(e.El.Uint))
		}
	}
	return out
}

// Subscription interval constants — PhysicalDeviceProperties.ts:13-30.
const (
	floorDefault        = 0               // DEFAULT_SUBSCRIPTION_FLOOR_DEFAULT = Instant
	floorThreadLegacy   = time.Second     // DEFAULT_SUBSCRIPTION_FLOOR_THREAD_LEGACY
	floorICD            = 0               // DEFAULT_SUBSCRIPTION_FLOOR_ICD = Instant
	specVersion13       = 0x0103_0000     // SPEC_VERSION_1_3
	ceilingWifi         = time.Minute     // DEFAULT_SUBSCRIPTION_CEILING_WIFI
	ceilingThread       = time.Minute     // DEFAULT_SUBSCRIPTION_CEILING_THREAD
	ceilingThreadSleepy = 3 * time.Minute // DEFAULT_SUBSCRIPTION_CEILING_THREAD_SLEEPY
	ceilingBattery      = 10 * time.Minute
	ceilingJitter       = 0.1              // SUBSCRIPTION_CEILING_JITTER
	ceilingJitterFloor  = 10 * time.Second // SUBSCRIPTION_CEILING_JITTER_MIN
	maxCeiling          = 65535 * time.Second
)

// intervalBounds fills in the reporting interval a subscription asks for; a
// bound the caller gave is kept, a ceiling at least at the floor. The default
// floor is 0, but 1 s for a Thread node older than Matter 1.3 without a
// Generic Switch. An ICD's floor is 0 in any case; replacing a floor the
// caller gave is logged. The default ceiling follows from how the node is powered
// and connected, or is an ICD's IdleModeDuration when that is no shorter; the
// former is spread by a random share, a tenth of it or 10 s if that is more,
// in whole seconds. No ceiling is above 65535 s. Mirrors matter.js
// PhysicalDeviceProperties.subscriptionIntervalBoundsFor
// (PhysicalDeviceProperties.ts:77-177 at effbe2151).
func intervalBounds(p Properties, reqFloor, reqCeiling peer.Setting[time.Duration], rand func() float64, log *slog.Logger) (floor, ceiling time.Duration) {
	floor, hasFloor := reqFloor.Get()
	if p.IntermittentlyConnected && (!hasFloor || floor != floorICD) {
		if hasFloor {
			log.Info("matter.controller.client.icd_floor", slog.Duration("floor", floorICD))
		}
		floor, hasFloor = floorICD, true
	}
	if !hasFloor {
		onThread := (p.ThreadActive != nil && *p.ThreadActive) || (p.ThreadActive == nil && (p.SupportsThread || p.ThreadSleepyEndDevice))
		preMatter13 := p.SpecificationVersion == nil || *p.SpecificationVersion < specVersion13
		floor = floorDefault
		if onThread && preMatter13 && !slices.Contains(p.DeviceTypes, genericSwitchDeviceType) {
			floor = floorThreadLegacy
		}
	}
	var deviceCeiling time.Duration
	switch {
	case p.BatteryPowered && !p.MainsPowered:
		deviceCeiling = ceilingBattery
	case p.ThreadSleepyEndDevice:
		deviceCeiling = ceilingThreadSleepy
	case p.SupportsThread:
		deviceCeiling = ceilingThread
	default:
		deviceCeiling = ceilingWifi
	}
	// Mirrors matter.js packages/protocol/src/peer/PhysicalDeviceProperties.ts:138-140
	// at effbe2151 (subscriptionIntervalBoundsFor, isIcdCeiling): an ICD's
	// IdleModeDuration below the device ceiling would only let it report more
	// often, so it gets the device ceiling instead.
	isICDCeiling := p.IntermittentlyConnected && p.IdleModeDuration != nil && *p.IdleModeDuration >= deviceCeiling
	def := deviceCeiling
	if isICDCeiling {
		def = min(*p.IdleModeDuration, maxCeiling)
	}
	ceiling = reqCeiling.Or(def)
	_, explicit := reqCeiling.Get()
	if !isICDCeiling && ceiling < def {
		log.Debug("matter.controller.client.ceiling_below_default", slog.Duration("ideal", def), slog.Duration("ceiling", ceiling))
	}
	if isICDCeiling || explicit {
		ceiling = max(floor, ceiling)
	} else {
		maxJitterMs := max(float64(ceiling.Milliseconds())*ceilingJitter, float64(ceilingJitterFloor.Milliseconds()))
		jitter := time.Duration(math.Round(maxJitterMs*rand())) * time.Millisecond
		ceiling = max(floor, (ceiling + jitter).Truncate(time.Second))
	}
	return floor, min(ceiling, maxCeiling)
}
