// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package thread

import "net/netip"

// The diagnostics of a Thread node, after matter.js
// packages/thread-br-client/src/diagnostic/DiagnosticResponse.ts and the
// record types of packages/thread-br-client/src/tlv/diag/ at 2fc8945be. The
// record is whole. A border router's REST surface (thread/otbr) fills all of
// it but ChildIPv6Addresses, RouterNeighbors and Unknown, which only a MeshCoP
// query would; MeshCoP stays out of the module (ADR 0027 decision 5), and with
// it the TLV codecs of tlv/diag/. The one decoder here, [DecodeNetworkData],
// reads what the REST surface hands on as TLV bytes.

// DeviceRole is a Thread node's role: the string the border router's REST
// surface answers on /node/state and in /node (OtbrRestClient.ts:275-282,
// "router", "leader", "child", "disabled"). It is the otDeviceRole that
// connectedhomeip maps to the RoutingRole attribute
// (DirectThreadNetworkDiagnosticsProvider.cpp:104-145 at 043d5633).
type DeviceRole string

// The roles of otDeviceRole.
const (
	RoleDisabled DeviceRole = "disabled"
	RoleDetached DeviceRole = "detached"
	RoleChild    DeviceRole = "child"
	RoleRouter   DeviceRole = "router"
	RoleLeader   DeviceRole = "leader"
)

// Attached reports whether the role is one of an attached node: neither
// disabled nor detached — the completion an activation waits for (ADR
// 0027 decision 4; GenericThreadBorderRouterDelegate.cpp:151-163 at
// 043d5633 completes on kConnectivity_Established).
func (r DeviceRole) Attached() bool {
	switch r {
	case RoleChild, RoleRouter, RoleLeader:
		return true
	case RoleDisabled, RoleDetached:
		return false
	}
	return false
}

// Mode is the MLE Mode record (tlv/diag/Mode.ts:21-25).
type Mode struct {
	RxOnWhenIdle     bool
	FullThreadDevice bool
	FullNetworkData  bool
}

// LeaderData is the Leader Data record (tlv/diag/LeaderData.ts:21-27;
// OtbrRestClient.ts:13-19).
type LeaderData struct {
	PartitionID       uint32
	Weighting         uint8
	DataVersion       uint8
	StableDataVersion uint8
	LeaderRouterID    uint8
}

// Route64Entry is one router of a Route64 record
// (tlv/diag/Route64.ts:32-37).
type Route64Entry struct {
	RouterID       uint8
	LinkQualityIn  uint8
	LinkQualityOut uint8
	RouteCost      uint8
}

// Route64 is the Route64 record (tlv/diag/Route64.ts:39-42): the ID
// sequence and one entry per allocated router, in router-id order.
type Route64 struct {
	IDSequence uint8
	Entries    []Route64Entry
}

// ChildTableEntry is one child of a Child Table record
// (tlv/diag/ChildTable.ts:20-28).
type ChildTableEntry struct {
	TimeoutExponent     uint8
	TimeoutSeconds      uint32
	IncomingLinkQuality uint8
	ChildID             uint16
	Mode                Mode
}

// MacCounters is the MAC Counters record, the RFC 2863 interface counters
// (tlv/diag/MacCounters.ts:17-27).
type MacCounters struct {
	IfInUnknownProtos  uint32
	IfInErrors         uint32
	IfOutErrors        uint32
	IfInUcastPkts      uint32
	IfInBroadcastPkts  uint32
	IfInDiscards       uint32
	IfOutUcastPkts     uint32
	IfOutBroadcastPkts uint32
	IfOutDiscards      uint32
}

// MleCounters is the MLE Counters record (tlv/diag/MleCounters.ts:24-40):
// the role counts and the time in each role in milliseconds.
type MleCounters struct {
	DisabledRole                  uint16
	DetachedRole                  uint16
	ChildRole                     uint16
	RouterRole                    uint16
	LeaderRole                    uint16
	AttachAttempts                uint16
	PartitionIDChanges            uint16
	BetterPartitionAttachAttempts uint16
	ParentChanges                 uint16
	TrackedTime                   uint64
	DisabledTime                  uint64
	DetachedTime                  uint64
	ChildTime                     uint64
	RouterTime                    uint64
	LeaderTime                    uint64
}

// Connectivity is the Connectivity record (tlv/diag/Connectivity.ts).
type Connectivity struct {
	// ParentPriority is 1 for high, 0 for medium and -1 for low.
	ParentPriority int8
	// LinkQuality3, LinkQuality2 and LinkQuality1 count the neighbouring
	// routers by link quality.
	LinkQuality3, LinkQuality2, LinkQuality1 uint8
	LeaderCost                               uint8
	IDSequence                               uint8
	ActiveRouters                            uint8
	// SEDBufferSize and SEDDatagramCount are what the node buffers for one
	// sleepy child, in bytes and in datagrams.
	SEDBufferSize    uint16
	SEDDatagramCount uint8
}

// ChildIPv6Addresses is the Child IPv6 Address List record
// (tlv/diag/ChildIpv6AddressList.ts:18-21): the addresses a parent keeps for
// one child.
type ChildIPv6Addresses struct {
	Rloc16    uint16
	Addresses []netip.Addr
}

// RSSIUnknown is an RSSI the node has no value for
// (tlv/diag/RouterNeighbor.ts:36-39).
const RSSIUnknown int8 = 127

// RouterNeighbor is one neighbouring router of a Router Neighbor record
// (RouterNeighborEntry, tlv/diag/RouterNeighbor.ts:26-45).
type RouterNeighbor struct {
	Rloc16     uint16
	ExtAddress []byte
	Version    uint16
	// ConnectionTime is how long the link stands, in seconds.
	ConnectionTime uint32
	// LinkMargin is in dB; AverageRSSI and LastRSSI in dBm, [RSSIUnknown]
	// without a value.
	LinkMargin            uint8
	AverageRSSI, LastRSSI int8
	// SupportsErrorRate reports whether the node measures the error rates.
	// FrameErrorRate and MessageErrorRate mean something only then, 0xFFFF
	// being every frame or message.
	SupportsErrorRate                bool
	FrameErrorRate, MessageErrorRate uint16
}

// UnknownTLV is a network-diagnostic TLV of a type the record has no field
// for (diagnostic/DiagnosticResponse.ts:45).
type UnknownTLV struct {
	Type  uint8
	Value []byte
}

// DiagnosticResponse is one node's diagnostics record
// (matter.js `DiagnosticResponse`, diagnostic/DiagnosticResponse.ts:19-46): a nil field is a record the
// response did not carry.
type DiagnosticResponse struct {
	ExtMACAddress []byte
	Rloc16        *uint16
	Mode          *Mode
	// Timeout is a sleepy end device's poll timeout in seconds.
	Timeout       *uint32
	Connectivity  *Connectivity
	Route64       *Route64
	LeaderData    *LeaderData
	NetworkData   *NetworkData
	IPv6Addresses []netip.Addr
	MacCounters   *MacCounters
	// BatteryLevel is in percent, SupplyVoltage in millivolts.
	BatteryLevel       *uint8
	SupplyVoltage      *uint16
	ChildTable         []ChildTableEntry
	ChildIPv6Addresses *ChildIPv6Addresses
	RouterNeighbors    []RouterNeighbor
	ChannelPages       []uint8
	// MaxChildTimeout is the longest timeout among the node's children, in
	// seconds.
	MaxChildTimeout *uint32
	EUI64           []byte
	// Version is the Thread Version TLV (`version`, DiagnosticResponse.ts:38).
	Version            *uint16
	VendorName         *string
	VendorModel        *string
	VendorSwVersion    *string
	ThreadStackVersion *string
	VendorAppURL       *string
	MleCounters        *MleCounters
	Unknown            []UnknownTLV
}

// NodeDiagnostics is what a Thread Border Router reports about itself: its
// role, addresses and leader data (OTBR REST /node, OtbrRestClient.ts:
// 21-32), the diagnostics record it serves about itself (Self, nil when
// it serves none) and every record of the mesh it last collected (Mesh,
// Self among them), which names the extended addresses of the routers
// and children its own record lists by RLOC16.
type NodeDiagnostics struct {
	Role       DeviceRole
	ExtAddress []byte
	Rloc16     uint16
	LeaderData LeaderData
	Self       *DiagnosticResponse
	Mesh       []DiagnosticResponse
}
