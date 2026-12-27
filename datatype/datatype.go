// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package datatype

// ClusterID identifies a cluster: a manufacturer-extensible identifier whose
// upper 16 bits are the vendor prefix (0 for a standard cluster). Mirrors
// matter.js packages/types/src/datatype/ClusterId.ts:20 (ClusterId), encoded
// as TlvUInt32 (:63).
type ClusterID uint32

// AttributeID identifies an attribute of a cluster. Mirrors matter.js
// packages/types/src/datatype/AttributeId.ts:18 (AttributeId), encoded as
// TlvUInt32 (:46).
type AttributeID uint32

// CommandID identifies a command of a cluster. Mirrors matter.js
// packages/types/src/datatype/CommandId.ts:19 (CommandId), encoded as
// TlvUInt32 (:46). matter.js's CommandId.NONE (:35) is -1, outside the wire
// width; Go spells "no command" as the absence of a CommandID.
type CommandID uint32

// EventID identifies an event of a cluster. Mirrors matter.js
// packages/types/src/datatype/EventId.ts:18 (EventId), encoded as TlvUInt32
// (:37).
type EventID uint32

// EndpointNumber identifies an endpoint of a node. Mirrors matter.js
// packages/types/src/datatype/EndpointNumber.ts:17 (EndpointNumber), encoded
// as TlvUInt16 (:32).
type EndpointNumber uint16

// IsValid reports whether e lies in 0–0xfffe, the range matter.js accepts when
// it constructs an EndpointNumber (packages/types/src/datatype/EndpointNumber.ts:20).
func (e EndpointNumber) IsValid() bool { return e <= 0xfffe }

// FabricIndex is a node's local index of one of its fabrics. Mirrors matter.js
// packages/types/src/datatype/FabricIndex.ts:21 (FabricIndex), encoded as
// TlvUInt8 bound to 0–254 (:44). matter.js's OMIT_FABRIC (:29) is -1, on the
// wire an absent field (:45, :48-49); Go spells it as the absence of a
// FabricIndex.
type FabricIndex uint8

// NoFabric is the fabric index that names no fabric. Mirrors matter.js
// packages/types/src/datatype/FabricIndex.ts:28 (NO_FABRIC = 0).
const NoFabric FabricIndex = 0

// IsValid reports whether f names a fabric: 1–254. Mirrors matter.js
// packages/types/src/datatype/FabricIndex.ts:36-37 (isValid).
func (f FabricIndex) IsValid() bool { return f >= 1 && f <= 254 }

// NodeID identifies a node on a fabric. Mirrors matter.js
// packages/types/src/datatype/NodeId.ts:20 (NodeId), encoded as TlvUInt64
// (:127).
type NodeID uint64

// UnspecifiedNodeID is the node id that names no node. Mirrors matter.js
// packages/types/src/datatype/NodeId.ts:34 (UNSPECIFIED_NODE_ID = 0).
const UnspecifiedNodeID NodeID = 0

// MinOperationalNodeID and MaxOperationalNodeID bound the operational node
// ids. Mirrors matter.js packages/types/src/datatype/NodeId.ts:27-28 (the
// operational range 0x1–0xFFFFFFEFFFFFFFFF, not exported there).
const (
	MinOperationalNodeID NodeID = 0x0000_0000_0000_0001
	MaxOperationalNodeID NodeID = 0xFFFF_FFEF_FFFF_FFFF
)

// IsOperational reports whether n is an operational node id. Mirrors matter.js
// packages/types/src/datatype/NodeId.ts:57 (isOperationalNodeId).
func (n NodeID) IsOperational() bool {
	return n >= MinOperationalNodeID && n <= MaxOperationalNodeID
}

// NodeIDClass is what a [NodeID] names, by the range it lies in.
type NodeIDClass uint8

// The classes of node ids. A request goes to a node ([NodeIDOperational]) or to
// a group ([NodeIDGroup]); the others name neither. Mirrors matter.js
// packages/types/src/datatype/NodeId.ts:27-28 (OPERATIONAL_NODE_MIN,
// OPERATIONAL_NODE_MAX), :34 (UNSPECIFIED_NODE_ID), :62-64 (fromGroupId),
// :71-76 (fromTemporaryLocalNodeId), :82-92 (fromCaseAuthenticatedTag,
// isCaseAuthenticatedTag) and :117-122 (getFromPakeKeyIdentifier) at 2fc8945be.
const (
	// NodeIDReserved is an id of no assigned range.
	NodeIDReserved NodeIDClass = iota
	// NodeIDUnspecified is [UnspecifiedNodeID].
	NodeIDUnspecified
	// NodeIDOperational is the id of one node ([NodeID.IsOperational]).
	NodeIDOperational
	// NodeIDGroup is the id of a group, 0xFFFF_FFFF_FFFF_xxxx
	// ([NodeID.GroupID]).
	NodeIDGroup
	// NodeIDNullGroup is 0xFFFF_FFFF_FFFF_0000, whose group is [NoGroupID].
	NodeIDNullGroup
	// NodeIDTemporaryLocal is an id a node uses within itself,
	// 0xFFFF_FFFE_xxxx_xxxx.
	NodeIDTemporaryLocal
	// NodeIDCASEAuthenticatedTag is an access control subject,
	// 0xFFFF_FFFD_xxxx_xxxx.
	NodeIDCASEAuthenticatedTag
	// NodeIDPAKEKey is an access control subject, 0xFFFF_FFFB_xxxx_xxxx.
	NodeIDPAKEKey
)

// String names the class.
func (c NodeIDClass) String() string {
	switch c {
	case NodeIDReserved:
		return "reserved"
	case NodeIDUnspecified:
		return "unspecified"
	case NodeIDOperational:
		return "operational"
	case NodeIDGroup:
		return "group"
	case NodeIDNullGroup:
		return "null group"
	case NodeIDTemporaryLocal:
		return "temporary local"
	case NodeIDCASEAuthenticatedTag:
		return "CASE Authenticated Tag"
	case NodeIDPAKEKey:
		return "PAKE key identifier"
	}
	return "unknown"
}

// Class reports what n names.
func (n NodeID) Class() NodeIDClass {
	switch {
	case n == UnspecifiedNodeID:
		return NodeIDUnspecified
	case n.IsOperational():
		return NodeIDOperational
	case n>>16 == 0xFFFF_FFFF_FFFF:
		if GroupID(n&0xFFFF) == NoGroupID {
			return NodeIDNullGroup
		}
		return NodeIDGroup
	}
	switch uint64(n >> 32) {
	case 0xFFFF_FFFE:
		return NodeIDTemporaryLocal
	case 0xFFFF_FFFD:
		return NodeIDCASEAuthenticatedTag
	case 0xFFFF_FFFB:
		return NodeIDPAKEKey
	}
	return NodeIDReserved
}

// GroupID is the group n names, and whether it names one ([NodeIDGroup]): the
// null group is none. Mirrors matter.js packages/types/src/datatype/GroupId.ts:60-68
// at 2fc8945be (fromNodeId), which answers 0 for it.
func (n NodeID) GroupID() (GroupID, bool) {
	if n.Class() != NodeIDGroup {
		return NoGroupID, false
	}
	return GroupID(n & 0xFFFF), true
}

// DeviceTypeID identifies a device type. Mirrors matter.js
// packages/types/src/datatype/DeviceTypeId.ts:18 (DeviceTypeId), encoded as
// TlvUInt32 (:37).
type DeviceTypeID uint32

// VendorID identifies a vendor. Mirrors matter.js
// packages/types/src/datatype/VendorId.ts:19 (VendorId), encoded as TlvUInt16
// (:49).
type VendorID uint16

// IsValid reports whether v lies in 0–0xfff4, the range matter.js accepts when
// it constructs a VendorId (packages/types/src/datatype/VendorId.ts:22).
func (v VendorID) IsValid() bool { return v <= 0xfff4 }

// IsOperational reports whether v is a valid vendor id other than 0.
// Mirrors matter.js packages/types/src/datatype/VendorId.ts:44
// (isOperational).
func (v VendorID) IsOperational() bool { return v != 0 && v.IsValid() }

// GroupID identifies a group. Mirrors matter.js
// packages/types/src/datatype/GroupId.ts:25 (GroupId), encoded as TlvUInt16
// (:79).
type GroupID uint16

// The group ids matter.js names (packages/types/src/datatype/GroupId.ts):
// NO_GROUP_ID (:35), ALL_NODES (:38) and ALL_NON_ICD_NODES (:43). matter.js
// leaves ALL_PROXIES commented out (:45), so it has no constant here.
const (
	NoGroupID             GroupID = 0
	AllNodesGroupID       GroupID = 0xffff
	AllNonICDNodesGroupID GroupID = 0xfffe
)

// IsApplication reports whether g is an application group id, 0x0001–0xfeff.
// Mirrors matter.js packages/types/src/datatype/GroupId.ts:50-51
// (isApplicationGroupId).
func (g GroupID) IsApplication() bool { return g >= 0x0001 && g <= 0xfeff }

// FabricID identifies a fabric across its nodes. Mirrors matter.js
// packages/types/src/datatype/FabricId.ts:16 (FabricId), encoded as TlvUInt64
// (:28).
type FabricID uint64

// NoFabricID is the fabric id that names no fabric. Mirrors matter.js
// packages/types/src/datatype/FabricId.ts:23 (NO_FABRIC = FabricId(0)); the
// Go name carries ID so that it does not read as the FabricIndex [NoFabric].
const NoFabricID FabricID = 0

// EventNumber is the number a node assigns an event record. Mirrors matter.js
// packages/types/src/datatype/EventNumber.ts:17 (EventNumber), encoded as
// TlvUInt64 (:25).
type EventNumber uint64

// DataVersion is a cluster instance's data version. Mirrors matter.js
// packages/types/src/datatype/DataVersion.ts:17 (DataVersion), encoded as
// TlvUInt32 (:25).
type DataVersion uint32
