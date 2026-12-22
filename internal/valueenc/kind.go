// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package valueenc

import (
	"reflect"

	"thingfabric.dev/go-fabric/tlv"
)

// PutScalarKind writes v when its kind is a scalar — bool, a signed or
// unsigned integer, a float or a string — as the value of that kind, and
// reports whether it did. It is the attribute writers' rule for a named
// scalar type without EncodeTLV (an enum or bitmap a host declares,
// wave v0.36.0 A5): the integers at the smallest width that holds them,
// as the writers' integer rule and their scalar lists do, a float at its
// own width. Any other kind — a struct, a map, a pointer, a channel — is
// false, and the writer answers im.ErrUnencodableValue.
func PutScalarKind(enc *tlv.Encoder, tag tlv.Tag, v any) bool {
	rv := reflect.ValueOf(v)
	switch rv.Kind() {
	case reflect.Bool:
		enc.PutBool(tag, rv.Bool())
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		enc.PutInt(tag, rv.Int())
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		enc.PutUint(tag, rv.Uint())
	case reflect.Float32:
		enc.PutFloat32(tag, float32(rv.Float()))
	case reflect.Float64:
		enc.PutFloat64(tag, rv.Float())
	case reflect.String:
		enc.PutUTF8(tag, rv.String())
	default:
		return false
	}
	return true
}

// IsNilPointer reports whether v is a typed nil pointer — a nil *T in an
// interface, which a value-receiver EncodeTLV of T would panic on. The
// device's and the client stack's value writers both answer it as a null
// value, and their response writers as an absent response.
func IsNilPointer(v any) bool {
	rv := reflect.ValueOf(v)
	return rv.Kind() == reflect.Pointer && rv.IsNil()
}
