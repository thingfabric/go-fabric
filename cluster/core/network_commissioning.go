// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 SukramJ.

package core

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"sync"

	"thingfabric.dev/go-fabric/cluster"
	netcommdef "thingfabric.dev/go-fabric/cluster/spec/networkcommissioning"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/im"
)

// NetworkCommissioning implements the Matter NetworkCommissioning
// cluster (0x0031) per Matter Core Specification 1.5.1 §11.9.
// Mandatory on the Root endpoint.
//
// go-fabric ships an Ethernet-only bridge — Wi-Fi and Thread are
// outside scope. The cluster therefore advertises FeatureMap=ETH only
// and rejects every WiFi / Thread command with UnsupportedCommand.
//
// Static reporting:
//
//   - MaxNetworks = 1 (the bridge has one Ethernet interface).
//   - Networks contains a single NetworkInfoStruct entry naming the
//     local interface (default "eth0", configurable).
//   - LastNetworkingStatus is Success and LastNetworkID the interface:
//     the node is on its Ethernet network from boot; LastConnectErrorValue
//     stays null.
type NetworkCommissioning struct {
	// mu guards interfaceEnabled.
	mu sync.RWMutex

	// dataVersion tracks the per-cluster monotonic counter per Matter
	// §10.6.5. Bumped at construction so the initial version is a non-zero
	// sentinel (prevents DataVersionFilter=0 false-positive cache hits).
	// Satisfies [contract.ClusterDataVersion]. Mirrors matter.js
	// NetworkCommissioning behavior layer auto-tracking and chip
	// src/app/clusters/network-commissioning/NetworkCommissioningCluster.cpp
	// ember dirty-marking mechanism.
	dataVersion cluster.DataVersionTracker
	// changes reports Networks when a write of InterfaceEnabled moves its
	// Connected ([NetworkCommissioning.OnAttributeChange]).
	changes cluster.AttributeChanges

	interfaceID         []byte
	interfaceEnabled    bool
	lastNetworkingStat  *uint8 // nullable
	lastNetworkID       []byte // nullable
	lastConnectErrorVal *int32 // nullable
}

// FeatureMap bits per Matter §11.9.4.
const (
	NetworkCommFeatureWiFi     = uint32(netcommdef.FeatureWiFiNetworkInterface)
	NetworkCommFeatureThread   = uint32(netcommdef.FeatureThreadNetworkInterface)
	NetworkCommFeatureEthernet = uint32(netcommdef.FeatureEthernetNetworkInterface)
)

// NetworkCommissioningStatusEnum values per Matter §11.9.5.5.
const (
	NetworkingStatusSuccess                = uint8(netcommdef.NetworkCommissioningStatusSuccess)
	NetworkingStatusOutOfRange             = uint8(netcommdef.NetworkCommissioningStatusOutOfRange)
	NetworkingStatusBoundsExceeded         = uint8(netcommdef.NetworkCommissioningStatusBoundsExceeded)
	NetworkingStatusNetworkIDNotFound      = uint8(netcommdef.NetworkCommissioningStatusNetworkIdNotFound)
	NetworkingStatusDuplicateNetworkID     = uint8(netcommdef.NetworkCommissioningStatusDuplicateNetworkId)
	NetworkingStatusNetworkNotFound        = uint8(netcommdef.NetworkCommissioningStatusNetworkNotFound)
	NetworkingStatusRegulatoryError        = uint8(netcommdef.NetworkCommissioningStatusRegulatoryError)
	NetworkingStatusAuthFailure            = uint8(netcommdef.NetworkCommissioningStatusAuthFailure)
	NetworkingStatusUnsupportedSecurity    = uint8(netcommdef.NetworkCommissioningStatusUnsupportedSecurity)
	NetworkingStatusOtherConnectionFailure = uint8(netcommdef.NetworkCommissioningStatusOtherConnectionFailure)
	NetworkingStatusIPV6Failed             = uint8(netcommdef.NetworkCommissioningStatusIpv6Failed)
	NetworkingStatusIPBindFailed           = uint8(netcommdef.NetworkCommissioningStatusIpBindFailed)
	NetworkingStatusUnknownError           = uint8(netcommdef.NetworkCommissioningStatusUnknownError)
)

// Cluster ID + revision per Matter §11.9.
const (
	netcommClusterID       = netcommdef.ClusterID
	netcommClusterRevision = netcommdef.Revision

	netcommAttrMaxNetworks           = netcommdef.AttrMaxNetworks
	netcommAttrNetworks              = netcommdef.AttrNetworks
	netcommAttrScanMaxTimeSeconds    = netcommdef.AttrScanMaxTimeSeconds
	netcommAttrConnectMaxTimeSeconds = netcommdef.AttrConnectMaxTimeSeconds
	netcommAttrInterfaceEnabled      = netcommdef.AttrInterfaceEnabled
	netcommAttrLastNetworkingStatus  = netcommdef.AttrLastNetworkingStatus
	netcommAttrLastNetworkID         = netcommdef.AttrLastNetworkId
	netcommAttrLastConnectErrorValue = netcommdef.AttrLastConnectErrorValue
)

// netcommInst is the definition (cluster/spec/networkcommissioning, ADR
// 0013, from matter.js network-commissioning.element.ts) bound to the
// Ethernet feature: the six mandatory attributes, no command. The lists,
// the read and write privileges and the statuses of a refused write come
// from it.
var netcommInst = mustInstance(netcommdef.Definition, specserver.Selection{Features: NetworkCommFeatureEthernet})

// Command IDs (Matter §11.9.7), kept inline rather than as constants:
// go-fabric rejects every one (Ethernet-only). 0x00 ScanNetworks,
// 0x01 ScanNetworksResponse, 0x02 AddOrUpdateWiFiNetwork,
// 0x03 AddOrUpdateThreadNetwork, 0x04 RemoveNetwork,
// 0x05 NetworkConfigResponse, 0x06 ConnectNetwork,
// 0x07 ConnectNetworkResponse, 0x08 ReorderNetwork.

// NetworkInfoStruct mirrors Matter §11.9.5.4.
type NetworkInfoStruct struct {
	NetworkID []byte
	Connected bool
}

// NetworkCommissioningConfig drives [NewNetworkCommissioning].
type NetworkCommissioningConfig struct {
	// InterfaceID is the byte-encoded identifier of the local
	// Ethernet interface (typically the literal "eth0" / "en0" /
	// "enp3s0" string). Defaults to "eth0" when empty.
	InterfaceID []byte
}

// NewNetworkCommissioning constructs the cluster.
func NewNetworkCommissioning(cfg NetworkCommissioningConfig) *NetworkCommissioning {
	id := cfg.InterfaceID
	if len(id) == 0 {
		id = []byte("eth0")
	}
	// The node is on its Ethernet network from the start: the last
	// networking outcome is Success on that network, and there was no
	// connect error. TC-CNET-4.3 reads exactly that (steps 5-7); matter.js
	// configures its bridge test node the same way
	// (support/chip-testing/src/BridgeTestInstance.ts networkCommissioning:
	// lastNetworkingStatus Success, lastNetworkId the network id).
	success := NetworkingStatusSuccess
	n := &NetworkCommissioning{
		interfaceID:        append([]byte(nil), id...),
		interfaceEnabled:   true,
		lastNetworkingStat: &success,
		lastNetworkID:      append([]byte(nil), id...),
	}
	// Seed DataVersion at a non-zero sentinel so DataVersionFilter=0 from
	// controllers does not falsely suppress the initial cluster report.
	// A write that changes InterfaceEnabled bumps it again (MatterWrite).
	n.dataVersion.Bump()
	return n
}

// Compile-time assertions: NetworkCommissioning satisfies
// MatterClusterServer, the attribute-lister capability, and
// MatterClusterDataVersion.
var (
	_ contract.ClusterServer                  = (*NetworkCommissioning)(nil)
	_ contract.ClusterAttributeLister         = (*NetworkCommissioning)(nil)
	_ contract.ClusterDataVersion             = (*NetworkCommissioning)(nil)
	_ contract.ClusterAttributeReadPrivilege  = (*NetworkCommissioning)(nil)
	_ contract.ClusterAttributeWritePrivilege = (*NetworkCommissioning)(nil)
	_ contract.AttributeChangeNotifier        = (*NetworkCommissioning)(nil)
)

// OnAttributeChange implements [contract.AttributeChangeNotifier]: a
// write that changes InterfaceEnabled changes Networks with it (its one
// entry's Connected), which the bridge, reporting the written attribute,
// does not know of.
func (n *NetworkCommissioning) OnAttributeChange(cb func(change contract.Change)) (unsubscribe func()) {
	return n.changes.OnAttributeChange(cb)
}

// MatterDataVersion implements [contract.ClusterDataVersion].
// Returns the per-cluster monotonic counter seeded at construction.
// Mirrors matter.js NetworkCommissioning behavior layer DataVersion
// tracking and chip's ember dirty-marking mechanism
// (src/app/clusters/network-commissioning/NetworkCommissioningCluster.cpp).
func (n *NetworkCommissioning) MatterDataVersion() datatype.DataVersion {
	return n.dataVersion.Current()
}

// MatterClusterID implements [contract.ClusterServer].
func (n *NetworkCommissioning) MatterClusterID() datatype.ClusterID { return netcommClusterID }

// MinReadPrivilege implements [contract.ClusterAttributeReadPrivilege].
// MaxNetworks / Networks / LastNetworkingStatus / LastNetworkId /
// LastConnectErrorValue are all read-access "R A" (Administer) per Matter
// §11.9 — a merely-View subject must not read them, nor have them streamed
// via a wildcard subscribe. InterfaceEnabled is "RW VA" (View read); the
// WiFi/Thread-only ScanMaxTimeSeconds / ConnectMaxTimeSeconds are "R V".
// Mirrors matter.js
// packages/model/src/standard/elements/network-commissioning.element.ts:29-59.
func (n *NetworkCommissioning) MinReadPrivilege(attrID datatype.AttributeID) uint8 {
	return netcommInst.MinReadPrivilege(attrID)
}

// MinWritePrivilege implements [contract.ClusterAttributeWritePrivilege].
// InterfaceEnabled (0x0004) requires Administer (5) per Matter §11.9
// (access "RW VA"). Mirrors matter.js
// packages/model/src/standard/elements/network-commissioning.element.ts:47.
func (n *NetworkCommissioning) MinWritePrivilege(attrID datatype.AttributeID) uint8 {
	return netcommInst.MinWritePrivilege(attrID)
}

// MatterRead implements [contract.ClusterServer].
func (n *NetworkCommissioning) MatterRead(attrID datatype.AttributeID) (any, bool) {
	n.mu.RLock()
	defer n.mu.RUnlock()
	switch attrID {
	case netcommAttrMaxNetworks:
		return uint8(1), true
	case netcommAttrNetworks:
		return []NetworkInfoStruct{{
			NetworkID: append([]byte(nil), n.interfaceID...),
			Connected: n.interfaceEnabled,
		}}, true
	case netcommAttrInterfaceEnabled:
		return n.interfaceEnabled, true
	case netcommAttrLastNetworkingStatus:
		if n.lastNetworkingStat == nil {
			return nil, true
		}
		return *n.lastNetworkingStat, true
	case netcommAttrLastNetworkID:
		if n.lastNetworkID == nil {
			return nil, true
		}
		return append([]byte(nil), n.lastNetworkID...), true
	case netcommAttrLastConnectErrorValue:
		if n.lastConnectErrorVal == nil {
			return nil, true
		}
		return *n.lastConnectErrorVal, true
	case cluster.AttrGlobalFeatureMap, cluster.AttrGlobalClusterRevision:
		return netcommInst.ReadGlobal(attrID)
	}
	return nil, false
}

// writeChanged applies the write, changed when it moved
// InterfaceEnabled — the comparison that advances the server's own
// version.
func (n *NetworkCommissioning) writeChanged(ctx context.Context, attrID datatype.AttributeID, value any) (bool, error) {
	if attrID != netcommAttrInterfaceEnabled {
		_, err := netcommInst.ValidateWrite(attrID, value, nil)
		return false, refusedWrite{sentinel: fmt.Errorf("core: NetworkCommissioning attribute 0x%04X is read-only", attrID), status: err}
	}
	v, ok := value.(bool)
	if !ok {
		return false, fmt.Errorf("core: InterfaceEnabled write expected bool, got %T", value)
	}
	n.mu.Lock()
	changed := n.interfaceEnabled != v
	n.interfaceEnabled = v
	if changed {
		n.dataVersion.Bump()
	}
	n.mu.Unlock()
	if changed {
		n.changes.NotifyFrom(contract.OriginFrom(ctx), netcommAttrNetworks)
	}
	return changed, nil
}

// MatterWrite handles InterfaceEnabled writes (Matter §11.9.6.4).
// Other attributes are read-only. A write that changes the value advances
// the DataVersion — the server keeps its own, so the dispatcher does not —
// and reports Networks; an unchanged one does neither. Mirrors matter.js
// packages/node/src/behavior/state/managed/Datasource.ts:1672-1673 at
// db91886c (a commit that changed a value calls advanceVersion).
//
// It names the written attribute when [NetworkCommissioning.writeChanged] reports a change.
func (n *NetworkCommissioning) MatterWrite(ctx context.Context, attrID datatype.AttributeID, value any) ([]datatype.AttributeID, error) {
	changed, err := n.writeChanged(ctx, attrID, value)
	if err != nil || !changed {
		return nil, err
	}
	return []datatype.AttributeID{attrID}, nil
}

// SetAttributes implements [specserver.AttributeSetter] for the one attribute
// the server holds, InterfaceEnabled. It is the restore only — the node
// restores a controller's write of it through this after a restart
// (node/nonvolatile.go:583) — not a runtime set. Every other attribute is
// the interface's ([specserver.ErrNotHeld]); nothing is set unless every
// value is accepted.
func (n *NetworkCommissioning) SetAttributes(values map[datatype.AttributeID]any) error {
	enabled, set, err := netcommInterfaceEnabledOf(netcommInst, values)
	if err != nil || !set {
		return err
	}
	n.mu.Lock()
	n.interfaceEnabled = enabled
	n.mu.Unlock()
	return nil
}

// netcommInterfaceEnabledOf checks the values a NetworkCommissioning
// server is set with against inst: InterfaceEnabled is the one it holds.
func netcommInterfaceEnabledOf(inst *specserver.Elements, values map[datatype.AttributeID]any) (enabled, set bool, err error) {
	for _, id := range slices.Sorted(maps.Keys(values)) {
		v, err := inst.CheckSet(id, values[id], nil)
		if err != nil {
			return false, false, err
		}
		if id != netcommAttrInterfaceEnabled {
			return false, false, fmt.Errorf("%w: core: NetworkCommissioning attribute 0x%04X is the interface's", specserver.ErrNotHeld, id)
		}
		b, ok := v.(bool)
		if !ok {
			return false, false, fmt.Errorf("%w: core: InterfaceEnabled expects bool, got %T", specserver.ErrInvalidValue, v)
		}
		enabled, set = b, true
	}
	return enabled, set, nil
}

// MatterInvoke rejects every command — go-fabric ships Ethernet-only
// and Ethernet has no commissioning surface.
func (n *NetworkCommissioning) MatterInvoke(_ context.Context, cmdID datatype.CommandID, _ any) (any, error) {
	return nil, im.UnsupportedCommandf("core: NetworkCommissioning command 0x%02X not supported (Ethernet-only)", cmdID)
}

// MatterReportable lists the subscribe-able attributes.
func (n *NetworkCommissioning) MatterReportable() []datatype.AttributeID {
	return []datatype.AttributeID{
		netcommAttrNetworks,
		netcommAttrInterfaceEnabled,
		netcommAttrLastNetworkingStatus,
	}
}

// MatterAttributes lists the NetworkCommissioning (0x0031) attributes
// the server implements via MatterRead. Apple Home's HAP service rebuild
// reads the full attribute set; without this the dispatcher falls back
// to MatterReportable's three-attribute surface.
//
// ScanMaxTimeSeconds (0x0002) and ConnectMaxTimeSeconds (0x0003) have
// conformance WI|TH in Matter §11.9 — they apply only to Wi-Fi and
// Thread interfaces. go-fabric is Ethernet-only (FeatureMap=ETH)
// so these two attributes are excluded from the advertised set.
func (n *NetworkCommissioning) MatterAttributes() []datatype.AttributeID {
	return netcommInst.MatterAttributes()
}
