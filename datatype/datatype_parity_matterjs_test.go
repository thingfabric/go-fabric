// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package datatype

import (
	"reflect"
	"testing"
)

// TestDatatypeWidthParityMatterJS holds each identifier type to the width of
// its matter.js TLV schema at effbe2151 (packages/types/src/datatype): a wider
// Go type would accept a value matter.js cannot put on the wire, a narrower
// one would truncate one it can.
func TestDatatypeWidthParityMatterJS(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name string
		v    any
		kind reflect.Kind
		cite string
	}{
		{"ClusterID", ClusterID(0), reflect.Uint32, "packages/types/src/datatype/ClusterId.ts:63 TlvUInt32"},
		{"AttributeID", AttributeID(0), reflect.Uint32, "packages/types/src/datatype/AttributeId.ts:46 TlvUInt32"},
		{"CommandID", CommandID(0), reflect.Uint32, "packages/types/src/datatype/CommandId.ts:46 TlvUInt32"},
		{"EventID", EventID(0), reflect.Uint32, "packages/types/src/datatype/EventId.ts:37 TlvUInt32"},
		{"EndpointNumber", EndpointNumber(0), reflect.Uint16, "packages/types/src/datatype/EndpointNumber.ts:32 TlvUInt16"},
		{"FabricIndex", FabricIndex(0), reflect.Uint8, "packages/types/src/datatype/FabricIndex.ts:44 TlvUInt8"},
		{"NodeID", NodeID(0), reflect.Uint64, "packages/types/src/datatype/NodeId.ts:127 TlvUInt64"},
		{"DeviceTypeID", DeviceTypeID(0), reflect.Uint32, "packages/types/src/datatype/DeviceTypeId.ts:37 TlvUInt32"},
		{"VendorID", VendorID(0), reflect.Uint16, "packages/types/src/datatype/VendorId.ts:49 TlvUInt16"},
		{"GroupID", GroupID(0), reflect.Uint16, "packages/types/src/datatype/GroupId.ts:79 TlvUInt16"},
		{"FabricID", FabricID(0), reflect.Uint64, "packages/types/src/datatype/FabricId.ts:28 TlvUInt64"},
		{"EventNumber", EventNumber(0), reflect.Uint64, "packages/types/src/datatype/EventNumber.ts:25 TlvUInt64"},
		{"DataVersion", DataVersion(0), reflect.Uint32, "packages/types/src/datatype/DataVersion.ts:25 TlvUInt32"},
		// The transport identifiers, which matter.js does not brand: the width
		// its message codec reads and writes.
		{"SessionID", SessionID(0), reflect.Uint16, "packages/protocol/src/codec/MessageCodec.ts:226 readUInt16, :509 writeUInt16"},
		{"ExchangeID", ExchangeID(0), reflect.Uint16, "packages/protocol/src/codec/MessageCodec.ts:467 readUInt16, :536"},
		{"MessageCounter", MessageCounter(0), reflect.Uint32, "packages/protocol/src/codec/MessageCodec.ts:276 readUInt32, :511; acked :470, :541"},
	} {
		if got := reflect.TypeOf(c.v).Kind(); got != c.kind {
			t.Errorf("%s is %v, want %v (%s)", c.name, got, c.kind, c.cite)
		}
	}
}

// TestDatatypeSpecialValuesParityMatterJS holds the constants of the
// identifier types to the values matter.js names at effbe2151.
func TestDatatypeSpecialValuesParityMatterJS(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name      string
		got, want uint64
		cite      string
	}{
		{"NoFabric", uint64(NoFabric), 0, "packages/types/src/datatype/FabricIndex.ts:28 NO_FABRIC"},
		{"UnspecifiedNodeID", uint64(UnspecifiedNodeID), 0, "packages/types/src/datatype/NodeId.ts:34 UNSPECIFIED_NODE_ID"},
		{"MinOperationalNodeID", uint64(MinOperationalNodeID), 0x1, "packages/types/src/datatype/NodeId.ts:27-28"},
		{"MaxOperationalNodeID", uint64(MaxOperationalNodeID), 0xFFFFFFEFFFFFFFFF, "packages/types/src/datatype/NodeId.ts:27-28"},
		{"NoGroupID", uint64(NoGroupID), 0, "packages/types/src/datatype/GroupId.ts:35 NO_GROUP_ID"},
		{"AllNodesGroupID", uint64(AllNodesGroupID), 0xffff, "packages/types/src/datatype/GroupId.ts:38 ALL_NODES"},
		{"AllNonICDNodesGroupID", uint64(AllNonICDNodesGroupID), 0xfffe, "packages/types/src/datatype/GroupId.ts:43 ALL_NON_ICD_NODES"},
		{"NoFabricID", uint64(NoFabricID), 0, "packages/types/src/datatype/FabricId.ts:23 NO_FABRIC"},
		{"UnsecuredSessionID", uint64(UnsecuredSessionID), 0, "packages/protocol/src/codec/MessageCodec.ts:33 UNICAST_UNSECURE_SESSION_ID"},
	} {
		if c.got != c.want {
			t.Errorf("%s = %#x, want %#x (%s)", c.name, c.got, c.want, c.cite)
		}
	}
}

// TestDatatypeBoundsParityMatterJS holds the predicates to the ranges matter.js
// checks at effbe2151, at both edges of each range.
func TestDatatypeBoundsParityMatterJS(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name string
		got  bool
		want bool
	}{
		// packages/types/src/datatype/EndpointNumber.ts:20: 0–0xfffe.
		{"EndpointNumber(0).IsValid", EndpointNumber(0).IsValid(), true},
		{"EndpointNumber(0xfffe).IsValid", EndpointNumber(0xfffe).IsValid(), true},
		{"EndpointNumber(0xffff).IsValid", EndpointNumber(0xffff).IsValid(), false},
		// packages/types/src/datatype/FabricIndex.ts:36-37: 1..254.
		{"FabricIndex(0).IsValid", FabricIndex(0).IsValid(), false},
		{"FabricIndex(1).IsValid", FabricIndex(1).IsValid(), true},
		{"FabricIndex(254).IsValid", FabricIndex(254).IsValid(), true},
		{"FabricIndex(255).IsValid", FabricIndex(255).IsValid(), false},
		// packages/types/src/datatype/NodeId.ts:27-28, :57.
		{"NodeID(0).IsOperational", NodeID(0).IsOperational(), false},
		{"NodeID(1).IsOperational", NodeID(1).IsOperational(), true},
		{"NodeID(0xFFFFFFEFFFFFFFFF).IsOperational", NodeID(0xFFFFFFEFFFFFFFFF).IsOperational(), true},
		{"NodeID(0xFFFFFFF000000000).IsOperational", NodeID(0xFFFFFFF000000000).IsOperational(), false},
		// packages/types/src/datatype/VendorId.ts:22: 0–0xfff4.
		{"VendorID(0).IsValid", VendorID(0).IsValid(), true},
		{"VendorID(0xfff4).IsValid", VendorID(0xfff4).IsValid(), true},
		{"VendorID(0xfff5).IsValid", VendorID(0xfff5).IsValid(), false},
		// packages/types/src/datatype/VendorId.ts:44: not 0.
		{"VendorID(0).IsOperational", VendorID(0).IsOperational(), false},
		{"VendorID(1).IsOperational", VendorID(1).IsOperational(), true},
		{"VendorID(0xFFF4).IsOperational", VendorID(0xFFF4).IsOperational(), true},
		{"VendorID(0xFFF5).IsOperational", VendorID(0xFFF5).IsOperational(), false},
		// packages/types/src/datatype/GroupId.ts:50-51: 0x0001–0xfeff.
		{"GroupID(0).IsApplication", GroupID(0).IsApplication(), false},
		{"GroupID(1).IsApplication", GroupID(1).IsApplication(), true},
		{"GroupID(0xfeff).IsApplication", GroupID(0xfeff).IsApplication(), true},
		{"GroupID(0xff00).IsApplication", GroupID(0xff00).IsApplication(), false},
	} {
		if c.got != c.want {
			t.Errorf("%s = %v, want %v", c.name, c.got, c.want)
		}
	}
}
