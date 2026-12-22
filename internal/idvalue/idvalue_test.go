// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package idvalue

import (
	"reflect"
	"testing"

	"thingfabric.dev/go-fabric/datatype"
)

func TestPlain(t *testing.T) {
	for _, tc := range []struct {
		in, want any
	}{
		{datatype.ClusterID(6), uint32(6)},
		{datatype.AttributeID(0xFFFB), uint32(0xFFFB)},
		{datatype.CommandID(1), uint32(1)},
		{datatype.EventID(2), uint32(2)},
		{datatype.DeviceTypeID(0x0016), uint32(0x0016)},
		{datatype.DataVersion(7), uint32(7)},
		{datatype.EndpointNumber(3), uint16(3)},
		{datatype.VendorID(0xFFF1), uint16(0xFFF1)},
		{datatype.GroupID(0x0101), uint16(0x0101)},
		{datatype.FabricIndex(1), uint8(1)},
		{datatype.NodeID(0x1122), uint64(0x1122)},
		{datatype.FabricID(5), uint64(5)},
		{datatype.EventNumber(9), uint64(9)},
		{[]datatype.ClusterID{6, 0x1D}, []uint32{6, 0x1D}},
		{[]datatype.AttributeID{0, 0xFFFB}, []uint32{0, 0xFFFB}},
		{[]datatype.CommandID{1}, []uint32{1}},
		{[]datatype.EventID{2}, []uint32{2}},
		{[]datatype.DeviceTypeID{0x0016}, []uint32{0x0016}},
		{[]datatype.DataVersion{7}, []uint32{7}},
		{[]datatype.EndpointNumber{1, 2}, []uint16{1, 2}},
		{[]datatype.VendorID{0xFFF1}, []uint16{0xFFF1}},
		{[]datatype.GroupID{0x0101}, []uint16{0x0101}},
		{[]datatype.FabricIndex{1}, []uint8{1}},
		{[]datatype.NodeID{1}, []uint64{1}},
		{[]datatype.FabricID{5}, []uint64{5}},
		{[]datatype.EventNumber{9}, []uint64{9}},
		{[]datatype.ClusterID(nil), []uint32(nil)},
		{uint16(4), uint16(4)},
		{"x", "x"},
		{nil, nil},
	} {
		if got := Plain(tc.in); !reflect.DeepEqual(got, tc.want) {
			t.Errorf("Plain(%#v) = %#v, want %#v", tc.in, got, tc.want)
		}
	}
}
