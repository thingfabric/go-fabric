// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package core

import (
	"bytes"
	"context"
	"fmt"
	"maps"
	"slices"
	"sync"

	"thingfabric.dev/go-fabric/cluster"
	"thingfabric.dev/go-fabric/cluster/spec"
	netcommdef "thingfabric.dev/go-fabric/cluster/spec/networkcommissioning"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/internal/changetx"
	"thingfabric.dev/go-fabric/internal/versiondef"
	"thingfabric.dev/go-fabric/schema"
)

// NetworkCommissioning implements the Matter NetworkCommissioning
// cluster (0x0031) per Matter Core Specification 1.5.1 §11.9 for a node
// on Ethernet.
//
// It advertises FeatureMap=ETH only and rejects every Wi-Fi and Thread
// command with UnsupportedCommand; [WiFiNetworkCommissioning] and
// [ThreadNetworkCommissioning] serve those features.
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
	// inst is the definition of the version the server is built at, bound to
	// what it serves.
	inst *specserver.Elements

	// mu guards interfaceEnabled.
	mu sync.RWMutex

	// dataVersion tracks the per-cluster monotonic counter per Matter
	// §7.10.3. Bumped at construction so the initial version is a non-zero
	// sentinel (prevents DataVersionFilter=0 false-positive cache hits).
	// Satisfies [contract.ClusterDataVersion]. matter.js advances the
	// version when a commit changed the state (Datasource.ts:1672-1673 at
	// 2fc8945be), chip with NotifyAttributeChanged
	// (src/app/clusters/network-commissioning/NetworkCommissioningCluster.cpp:250-281
	// at 043d5633).
	dataVersion contract.DataVersionTracker
	// changes reports Networks when a write of InterfaceEnabled moves its
	// Connected ([NetworkCommissioning.OnAttributeChange]).
	changes cluster.AttributeChanges

	// interfaceID is the interface's id, the one network of the node.
	interfaceID      []byte
	interfaceEnabled bool
}

// FeatureMap bits per Matter §11.9.4.
const (
	NetworkCommFeatureWiFi     = uint32(netcommdef.FeatureWiFiNetworkInterface)
	NetworkCommFeatureThread   = uint32(netcommdef.FeatureThreadNetworkInterface)
	NetworkCommFeatureEthernet = uint32(netcommdef.FeatureEthernetNetworkInterface)
)

// Cluster ID + revision per Matter §11.9.
const (
	netcommClusterID = netcommdef.ClusterID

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
var netcommInst = derived(netcommdef.Definition, specserver.Selection{Features: NetworkCommFeatureEthernet})

// Command IDs (Matter §11.9.7), kept inline rather than as constants:
// [NetworkCommissioning] rejects every one (Ethernet-only). 0x00 ScanNetworks,
// 0x01 ScanNetworksResponse, 0x02 AddOrUpdateWiFiNetwork,
// 0x03 AddOrUpdateThreadNetwork, 0x04 RemoveNetwork,
// 0x05 NetworkConfigResponse, 0x06 ConnectNetwork,
// 0x07 ConnectNetworkResponse, 0x08 ReorderNetwork.

// NetworkCommissioningConfig drives [NewNetworkCommissioning].
type NetworkCommissioningConfig struct {
	// Version is the profile of the Matter version the server is built at;
	// required.
	Version *schema.VersionProfile
	// InterfaceID is the byte-encoded identifier of the local
	// Ethernet interface (typically the literal "eth0" / "en0" /
	// "enp3s0" string). Defaults to "eth0" when empty.
	InterfaceID []byte
}

// NewNetworkCommissioning constructs the cluster.
func NewNetworkCommissioning(cfg NetworkCommissioningConfig) (*NetworkCommissioning, error) {
	if err := versiondef.Check(cfg.Version, "core.NetworkCommissioningConfig"); err != nil {
		return nil, err
	}
	inst, err := netcommInst.At(cfg.Version)
	if err != nil {
		return nil, err
	}
	id := cfg.InterfaceID
	if len(id) == 0 {
		id = []byte("eth0")
	}
	n := &NetworkCommissioning{inst: inst, interfaceID: bytes.Clone(id), interfaceEnabled: true}
	// Seed DataVersion at a non-zero sentinel so DataVersionFilter=0 from
	// controllers does not falsely suppress the initial cluster report.
	// A write that changes InterfaceEnabled bumps it again (MatterWrite).
	n.dataVersion.Bump()
	return n, nil
}

// Compile-time assertions: NetworkCommissioning satisfies
// MatterClusterServer, the attribute-lister capability, and
// MatterClusterDataVersion.
var (
	_ contract.ClusterServer           = (*NetworkCommissioning)(nil)
	_ contract.ClusterDataVersion      = (*NetworkCommissioning)(nil)
	_ contract.AttributeChangeNotifier = (*NetworkCommissioning)(nil)
)

// OnAttributeChange implements [contract.AttributeChangeNotifier]: a
// write that changes InterfaceEnabled changes Networks with it (its one
// entry's Connected), which the bridge, reporting the written attribute,
// does not know of.
//
// cb gets the context of the change, without its cancellation.
func (n *NetworkCommissioning) OnAttributeChange(cb func(ctx context.Context, change contract.Change)) (unsubscribe func()) {
	return n.changes.OnAttributeChange(cb)
}

// SettleChanges implements [contract.ChangeSettler].
func (n *NetworkCommissioning) SettleChanges(ctx context.Context) { n.changes.SettleChanges(ctx) }

// MatterDataVersion implements [contract.ClusterDataVersion].
// Returns the per-cluster monotonic counter seeded at construction, which
// a write that changes InterfaceEnabled advances.
func (n *NetworkCommissioning) MatterDataVersion() datatype.DataVersion {
	return n.dataVersion.Current()
}

// MatterRead implements [contract.ClusterServer].
func (n *NetworkCommissioning) MatterRead(ctx context.Context, attrID datatype.AttributeID) (any, bool) {
	n.mu.RLock()
	defer n.mu.RUnlock()
	return n.readLocked(attrID)
}

// valueLocked is what a read answers for attrID; mu is held.
func (n *NetworkCommissioning) valueLocked(attrID datatype.AttributeID) any {
	v, _ := n.readLocked(attrID)
	return v
}

// readLocked is MatterRead with mu held.
func (n *NetworkCommissioning) readLocked(attrID datatype.AttributeID) (any, bool) {
	switch attrID {
	case netcommAttrMaxNetworks:
		return uint8(1), true
	case netcommAttrNetworks:
		return spec.List[netcommdef.NetworkInfoStruct]{{
			NetworkId: bytes.Clone(n.interfaceID),
			Connected: n.interfaceEnabled,
		}}, true
	case netcommAttrInterfaceEnabled:
		return n.interfaceEnabled, true
	// The node is on its Ethernet network from the start: the last
	// networking outcome is Success on that network, and there was no
	// connect error. TC-CNET-4.3 reads exactly that (steps 5-7); matter.js
	// configures its bridge test node the same way
	// (support/chip-testing/src/BridgeTestInstance.ts networkCommissioning:
	// lastNetworkingStatus Success, lastNetworkId the network id).
	case netcommAttrLastNetworkingStatus:
		return uint8(netcommdef.NetworkCommissioningStatusSuccess), true
	case netcommAttrLastNetworkID:
		return bytes.Clone(n.interfaceID), true
	case netcommAttrLastConnectErrorValue:
		return nil, true
	case spec.AttrFeatureMap, spec.AttrClusterRevision:
		return n.inst.ReadGlobal(attrID)
	}
	return nil, false
}

// writeChanged applies the write, changed when it moved
// InterfaceEnabled — the comparison that advances the server's own
// version.
func (n *NetworkCommissioning) writeChanged(ctx context.Context, attrID datatype.AttributeID, value any) (bool, error) {
	if attrID != netcommAttrInterfaceEnabled {
		_, err := n.inst.ValidateWrite(attrID, value, nil)
		return false, refusedWrite(fmt.Errorf("core: NetworkCommissioning attribute 0x%04X is read-only", attrID), err)
	}
	v, ok := value.(bool)
	if !ok {
		return false, wrongWrittenType("InterfaceEnabled", "bool", value)
	}
	st := n.changes.Lock(&n.mu)
	defer st.Unlock()
	if n.interfaceEnabled == v {
		return false, nil
	}
	before := changetx.Snapshot([]datatype.AttributeID{netcommAttrNetworks}, n.valueLocked)
	n.interfaceEnabled = v
	n.dataVersion.Bump()
	st.NotifyValues(ctx, contract.OriginFrom(ctx), changetx.Changed(before, n.valueLocked))
	return true, nil
}

// MatterWrite handles InterfaceEnabled writes (Matter §11.9.6.5).
// Other attributes are read-only. A write that changes the value advances
// the DataVersion — the server keeps its own, so the dispatcher does not —
// and reports Networks; an unchanged one does neither. Mirrors matter.js
// packages/node/src/behavior/state/managed/Datasource.ts:1672-1673 at
// 2fc8945be (a commit that changed a value calls advanceVersion).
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
// (node/nonvolatile.go:582) — not a runtime set. Every other attribute is
// the interface's ([specserver.ErrNotHeld]); nothing is set unless every
// value is accepted.
func (n *NetworkCommissioning) SetAttributes(_ context.Context, patch specserver.Patch) error {
	values := patch.AttributeValues()
	enabled, set, err := netcommInterfaceEnabledOf(n.inst, values)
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

// MatterInvoke rejects every command: the Wi-Fi and the Thread server have
// them, an Ethernet interface takes none.
func (n *NetworkCommissioning) MatterInvoke(_ context.Context, cmdID datatype.CommandID, _ any) (any, error) {
	return nil, im.UnsupportedCommandf("core: NetworkCommissioning command 0x%02X not supported (Ethernet-only)", cmdID)
}

// MatterDescribe implements [contract.ClusterServer].
//
// The description's Reportable lists the subscribe-able attributes.
func (n *NetworkCommissioning) MatterDescribe() contract.ClusterDescription {
	d := n.inst.MatterDescribe()
	d.ID = netcommClusterID
	d.Reportable = []datatype.AttributeID{
		netcommAttrNetworks,
		netcommAttrInterfaceEnabled,
		netcommAttrLastNetworkingStatus,
	}
	return d
}

var _ specserver.AttributeSetter = (*NetworkCommissioning)(nil)
