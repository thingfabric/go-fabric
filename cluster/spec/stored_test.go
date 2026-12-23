// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package spec

import (
	"testing"

	"thingfabric.dev/go-fabric/datatype"
)

// TestStoredKeepsAnOutOfWidthValue: stored narrows only a value that fits
// the attribute's width; anything else comes back unchanged (the width
// check before it is what refuses the value), never truncated.
func TestStoredKeepsAnOutOfWidthValue(t *testing.T) {
	t.Parallel()
	u8 := Type{Kind: KindUint, Bits: 8}
	if got := stored(u8, uint64(200)); got != uint8(200) {
		t.Fatalf("200 in uint8: got %T %v", got, got)
	}
	if got := stored(u8, uint64(300)); got != uint64(300) {
		t.Fatalf("300 in uint8: got %T %v, want the uint64 unchanged", got, got)
	}
	i8 := Type{Kind: KindInt, Bits: 8}
	if got := stored(i8, int64(-128)); got != int8(-128) {
		t.Fatalf("-128 in int8: got %T %v", got, got)
	}
	if got := stored(i8, int64(128)); got != int64(128) {
		t.Fatalf("128 in int8: got %T %v, want the int64 unchanged", got, got)
	}
	if got := stored(i8, int64(-129)); got != int64(-129) {
		t.Fatalf("-129 in int8: got %T %v, want the int64 unchanged", got, got)
	}
}

// TestStoredTypesAnIdentifier: a value of a Matter identifier type is
// stored as its datatype type — the type the generated State declares
// for it (script/clustergen identifierTypes) — after the width narrowing;
// a plain integer of the same width, and an identifier value outside its
// width, stay as they are.
func TestStoredTypesAnIdentifier(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		bits int
		in   uint64
		want any
	}{
		{"fabric-idx", 8, 3, datatype.FabricIndex(3)},
		{"FabricIndex", 8, 3, datatype.FabricIndex(3)},
		{"endpoint-no", 16, 2, datatype.EndpointNumber(2)},
		{"vendor-id", 16, 0xFFF1, datatype.VendorID(0xFFF1)},
		{"group-id", 16, 0x0101, datatype.GroupID(0x0101)},
		{"cluster-id", 32, 6, datatype.ClusterID(6)},
		{"attrib-id", 32, 0xFFFB, datatype.AttributeID(0xFFFB)},
		{"command-id", 32, 1, datatype.CommandID(1)},
		{"event-id", 32, 2, datatype.EventID(2)},
		{"devtype-id", 32, 0x0100, datatype.DeviceTypeID(0x0100)},
		{"data-ver", 32, 7, datatype.DataVersion(7)},
		{"node-id", 64, 0x1122, datatype.NodeID(0x1122)},
		{"fabric-id", 64, 5, datatype.FabricID(5)},
		{"event-no", 64, 9, datatype.EventNumber(9)},
		{"uint8", 8, 3, uint8(3)},
		{"uint16", 16, 2, uint16(2)},
		{"uint32", 32, 6, uint32(6)},
		{"uint64", 64, 5, uint64(5)},
		{"fabric-idx", 8, 300, uint64(300)},
	} {
		if got := Stored(Type{Name: tc.name, Kind: KindUint, Bits: tc.bits}, tc.in); got != tc.want {
			t.Errorf("Stored(%s, %d) = %T %v, want %T %v", tc.name, tc.in, got, got, tc.want, tc.want)
		}
	}
}
