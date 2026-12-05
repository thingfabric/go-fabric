// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 SukramJ.

package spec

import (
	"math"
	"reflect"

	"thingfabric.dev/go-fabric/datatype"
)

// Stored returns v, a value of an element of type t that the definition's
// checks admitted, in its stored form: the form specserver.Server.MatterRead
// answers and specserver.WriteVeto.Check hands the host's veto — the Go type of
// the element's width (uint8 to uint64, int8 to int64, float32 or
// float64) — for a Matter identifier type its package datatype type, as
// the generated State declares it — nil for null. The uint64, int64 or float64
// specserver.Elements.ValidateWrite returns and a value of a named scalar type (a
// generated enum or bitmap) are narrowed to it; a string, []byte, struct
// or list is returned as given. It is the conversion specserver.Server.MatterWrite
// applies before its veto, for a self-held server that runs its veto
// itself (R2-P6-api-1505).
func Stored(t Type, v any) any { return stored(t, underlying(v)) }

// underlying turns a value of a named scalar type (a generated enum, a
// bitmap) into its underlying type, the form the checks read; a value of
// any other type is returned as given.
func underlying(v any) any {
	if v == nil {
		return nil
	}
	r := reflect.ValueOf(v)
	switch r.Kind() {
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		return r.Uint()
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		return r.Int()
	case reflect.Float32, reflect.Float64:
		return r.Float()
	case reflect.Bool:
		return r.Bool()
	case reflect.String:
		return r.String()
	default:
		return v
	}
}

// stored turns a checked value (uint64, int64, float64) into the Go type
// of the attribute's width, and an identifier into its datatype type
// ([identifier]).
func stored(t Type, v any) any { return identifier(t.Name, narrowed(t, v)) }

// identifier is v, narrowed to its width, as the package datatype type of
// the Matter identifier type named name — the mapping the generator
// declares the State fields with (script/clustergen identifierTypes) —
// and v unchanged for any other type or a value of another width.
func identifier(name string, v any) any {
	switch x := v.(type) {
	case uint8:
		if name == "fabric-idx" || name == "FabricIndex" {
			return datatype.FabricIndex(x)
		}
	case uint16:
		switch name {
		case "endpoint-no":
			return datatype.EndpointNumber(x)
		case "vendor-id":
			return datatype.VendorID(x)
		case "group-id":
			return datatype.GroupID(x)
		}
	case uint32:
		switch name {
		case "cluster-id":
			return datatype.ClusterID(x)
		case "attrib-id":
			return datatype.AttributeID(x)
		case "command-id":
			return datatype.CommandID(x)
		case "event-id":
			return datatype.EventID(x)
		case "devtype-id":
			return datatype.DeviceTypeID(x)
		case "data-ver":
			return datatype.DataVersion(x)
		}
	case uint64:
		switch name {
		case "node-id":
			return datatype.NodeID(x)
		case "fabric-id":
			return datatype.FabricID(x)
		case "event-no":
			return datatype.EventNumber(x)
		}
	}
	return v
}

// narrowed turns a checked value (uint64, int64, float64) into the Go type
// of the attribute's width.
func narrowed(t Type, v any) any {
	// The width check ran before (checkUnsigned / checkSigned), but the
	// bound is stated here again so the narrowing is correct on its own: a
	// value outside the width is returned unchanged, never truncated. Each
	// bound stands directly around its conversion.
	switch x := v.(type) {
	case uint64:
		switch {
		case t.Bits > 0 && t.Bits <= 8:
			if x <= math.MaxUint8 {
				return uint8(x)
			}
		case t.Bits > 8 && t.Bits <= 16:
			if x <= math.MaxUint16 {
				return uint16(x)
			}
		case t.Bits > 16 && t.Bits <= 32:
			if x <= math.MaxUint32 {
				return uint32(x)
			}
		}
	case int64:
		switch {
		case t.Bits > 0 && t.Bits <= 8:
			if x >= math.MinInt8 && x <= math.MaxInt8 {
				return int8(x)
			}
		case t.Bits > 8 && t.Bits <= 16:
			if x >= math.MinInt16 && x <= math.MaxInt16 {
				return int16(x)
			}
		case t.Bits > 16 && t.Bits <= 32:
			if x >= math.MinInt32 && x <= math.MaxInt32 {
				return int32(x)
			}
		}
	case float64:
		if t.Kind == KindFloat32 {
			return float32(x)
		}
	}
	return v
}
