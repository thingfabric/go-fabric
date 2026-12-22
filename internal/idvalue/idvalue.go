// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

// Package idvalue turns the Matter identifier types of package datatype
// back into the plain integers they are on the wire, for the code that
// dispatches on a value's dynamic Go type: the attribute value writers,
// the numeric coercions of a written value and the store's sealing.
//
// Those switches were written for the plain integer types; an
// identifier now arrives as its datatype type, and a switch that does not
// know it would take its default branch — encode null, refuse the
// value. [Plain] is called first, so each switch keeps its plain cases
// and its behaviour, byte for byte.
package idvalue

import "thingfabric.dev/go-fabric/datatype"

// Plain returns v with a datatype identifier, or a slice of one, as its
// underlying integer type ([]datatype.ClusterID as []uint32, and so on);
// any other value is returned as it is. A slice is copied; nil stays nil.
func Plain(v any) any {
	switch x := v.(type) {
	case datatype.ClusterID:
		return uint32(x)
	case datatype.AttributeID:
		return uint32(x)
	case datatype.CommandID:
		return uint32(x)
	case datatype.EventID:
		return uint32(x)
	case datatype.DeviceTypeID:
		return uint32(x)
	case datatype.DataVersion:
		return uint32(x)
	case datatype.EndpointNumber:
		return uint16(x)
	case datatype.VendorID:
		return uint16(x)
	case datatype.GroupID:
		return uint16(x)
	case datatype.FabricIndex:
		return uint8(x)
	case datatype.NodeID:
		return uint64(x)
	case datatype.FabricID:
		return uint64(x)
	case datatype.EventNumber:
		return uint64(x)
	case []datatype.ClusterID:
		return plainSlice[datatype.ClusterID, uint32](x)
	case []datatype.AttributeID:
		return plainSlice[datatype.AttributeID, uint32](x)
	case []datatype.CommandID:
		return plainSlice[datatype.CommandID, uint32](x)
	case []datatype.EventID:
		return plainSlice[datatype.EventID, uint32](x)
	case []datatype.DeviceTypeID:
		return plainSlice[datatype.DeviceTypeID, uint32](x)
	case []datatype.DataVersion:
		return plainSlice[datatype.DataVersion, uint32](x)
	case []datatype.EndpointNumber:
		return plainSlice[datatype.EndpointNumber, uint16](x)
	case []datatype.VendorID:
		return plainSlice[datatype.VendorID, uint16](x)
	case []datatype.GroupID:
		return plainSlice[datatype.GroupID, uint16](x)
	case []datatype.FabricIndex:
		return plainSlice[datatype.FabricIndex, uint8](x)
	case []datatype.NodeID:
		return plainSlice[datatype.NodeID, uint64](x)
	case []datatype.FabricID:
		return plainSlice[datatype.FabricID, uint64](x)
	case []datatype.EventNumber:
		return plainSlice[datatype.EventNumber, uint64](x)
	}
	return v
}

func plainSlice[T ~uint8 | ~uint16 | ~uint32 | ~uint64, R uint8 | uint16 | uint32 | uint64](ids []T) []R {
	if ids == nil {
		return nil
	}
	out := make([]R, len(ids))
	for i, id := range ids {
		out[i] = R(id)
	}
	return out
}
